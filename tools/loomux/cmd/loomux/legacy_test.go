package main

// test_mux_herdr_provider.py's LegacyServicePaneTests: the Herdr service entry (loomux-service on Herdr) on the panes an
// older herdr-service started (their record keeps pane_shell): list, stop, start and the closed hook. The hooks those
// panes' shells typed (`herdr-service run|exited|shell`) are gone with the herdr-service command name (#334, v0.4.0).

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func args(words ...string) []string { return words }

// test_stop_interrupts_waits_closes_and_verifies
func TestStopInterruptsWaitsClosesAndVerifies(t *testing.T) {
	l := newLegacy(t)
	l.start("web", args("--cwd", "/tmp", "--", "sleep", "9"), nil)
	result := l.tool_(args("stop", "web", "other"))
	if result.code != 1 || !strings.Contains(result.stdout, "web: stopped, pane w1:p1 closed") ||
		!strings.Contains(result.stdout, "other: not started by loomux-service") ||
		!slices.Contains(l.calls(), "pane send-keys w1:p1 ctrl+c") {
		t.Fatalf("stop %+v %v", result, l.calls())
	}
	if listed := l.tool_(args("list")).stdout; listed != "web\tstopped\t-\tsleep 9\trestart: loomux-service restart web\n" {
		t.Fatalf("list %q", listed)
	}
	stopped, calls := l.record("web"), l.calls()
	if code := l.tool_(args("stop", "web")).code; code != 0 || !slices.Equal(l.calls(), calls) ||
		fmt.Sprint(l.record("web")) != fmt.Sprint(stopped) {
		t.Fatalf("a second stop: %d", code)
	}
}

// test_a_service_that_ignores_ctrl_c_is_reported_not_killed
func TestAServiceThatIgnoresCtrlCIsReportedNotKilled(t *testing.T) {
	l := newLegacy(t)
	l.start("stubborn", args("--cwd", "/tmp", "--", "./daemon"), nil)
	result := l.tool_(args("stop", "stubborn"), "FAKE_STUBBORN=1", "LOOMUX_SERVICE_STOP_S=1")
	if result.code != 1 || !strings.Contains(result.stdout, "still running in w1:p1 after Ctrl-C") ||
		slices.Contains(l.calls(), "pane close w1:p1") || !strings.Contains(l.tool_(args("list")).stdout, "running") {
		t.Fatalf("%+v", result)
	}
}

// test_replacement_during_stop_lookup_or_close_keeps_its_record
func TestReplacementDuringStopLookupOrCloseKeepsItsRecord(t *testing.T) {
	l := newLegacy(t)
	for _, call := range []string{"pane get", "pane close"} {
		t.Run(call, func(t *testing.T) {
			os.WriteFile(l.state, []byte(`{"panes": {}, "created": []}`), 0o644)
			os.Remove(l.recordPath("web"))
			l.start("web", args("--cwd", "/tmp", "--", "old"), nil)
			replacement := l.record("web")
			replacement["token"], replacement["stopping_at"] = "replacement", 7.0
			raw, _ := json.Marshal(replacement)
			calls := len(l.calls())
			result := l.tool_(args("stop", "web"), "FAKE_REPLACE_ON="+call, "FAKE_REPLACEMENT="+string(raw))
			if result.code != 1 || fmt.Sprint(l.record("web")) != fmt.Sprint(replacement) {
				t.Fatalf("%+v %v", result, l.record("web"))
			}
			if call == "pane get" {
				for _, made := range l.calls()[calls:] {
					if strings.HasPrefix(made, "pane send-keys") || strings.HasPrefix(made, "pane close") {
						t.Fatalf("acted on the replacement: %q", made)
					}
				}
			}
		})
	}
}

// test_closed_hook_cannot_mark_a_replacement_gone
func TestClosedHookCannotMarkAReplacementGone(t *testing.T) {
	l := newLegacy(t)
	l.start("web", args("--cwd", "/tmp", "--", "old"), nil)
	active := l.record("web")
	for _, token := range []string{"stale-token", active["token"].(string)} { // a live pane is never reported closed
		if code := l.tool_(args("closed", "w1:p1", "--name", "web", "--token", token)).code; code != 0 ||
			fmt.Sprint(l.record("web")) != fmt.Sprint(active) {
			t.Fatalf("%s: %d %v", token, code, l.record("web"))
		}
	}
	l.setState(func(state map[string]any) { delete(panesOf(state), "w1:p1") })
	replacement := l.record("web")
	replacement["token"] = "replacement"
	raw, _ := json.Marshal(replacement)
	if code := l.tool_(args("closed", "w1:p1", "--name", "web", "--token", active["token"].(string)),
		"FAKE_REPLACE_ON=pane list", "FAKE_REPLACEMENT="+string(raw)).code; code != 0 ||
		fmt.Sprint(l.record("web")) != fmt.Sprint(replacement) || len(l.notifications()) != 0 {
		t.Fatalf("%d %v %v", code, l.record("web"), l.notifications())
	}
}

// test_a_closed_pane_notifies_once_and_not_after_a_stop_or_a_told_exit
func TestAClosedPaneNotifiesOnceAndNotAfterAStopOrAToldExit(t *testing.T) {
	l := newLegacy(t)
	l.start("web", args("--cwd", "/tmp", "--", "sleep", "9"), nil)
	l.setState(func(state map[string]any) { delete(panesOf(state), "w1:p1") })
	if listed := l.tool_(args("list")).stdout; !strings.Contains(listed, "web\tgone\tw1:p1\t") {
		t.Fatalf("list %q", listed)
	}
	for range 2 { // pane.exited and pane.closed
		if code := l.tool_(args("closed", "w1:p1")).code; code != 0 {
			t.Fatalf("closed %d", code)
		}
	}
	if listed := l.tool_(args("list")).stdout; !regexp.MustCompile(
		`(?m)^web\tgone \(closed by hand at \d{4}-\d\d-\d\d \d\d:\d\d:\d\d\)\tw1:p1\t`).MatchString(listed) {
		t.Fatalf("list %q", listed)
	}
	shown := l.notifications()
	if len(shown) != 1 || !strings.Contains(shown[0], "Service web: its pane closed --body Pane w1:p1 closed while the service ran") ||
		!strings.Contains(shown[0], "Restart: loomux-service restart web") {
		t.Fatalf("notifications %v", shown)
	}
	if code := l.tool_(args("closed", "w9:p9")).code; code != 0 { // not a service pane
		t.Fatalf("closed w9:p9 %d", code)
	}
	l.start("api", args("--cwd", "/tmp", "--", "./serve"), nil)
	l.finish("w1:p2")
	l.editRecord("api", func(data map[string]any) { // its exit, recorded and told
		data["exit"], data["health"] = map[string]any{"code": 1.0, "at": nowS()}, "down"
	})
	l.setState(func(state map[string]any) { delete(panesOf(state), "w1:p2") })
	l.tool_(args("closed", "w1:p2"))
	if len(l.notifications()) != 1 { // not the close after the told exit
		t.Fatalf("notifications %v", l.notifications())
	}
	l.start("db", args("--cwd", "/tmp", "--", "./db"), nil)
	record := l.record("db")
	record["stopping_at"] = nowS()
	l.writeRecord("db", record)
	l.tool_(args("closed", "w1:p3"))
	if len(l.notifications()) != 1 {
		t.Fatalf("notifications %v", l.notifications())
	}
}

// test_a_moved_pane_is_followed_by_its_label
func TestAMovedPaneIsFollowedByItsLabel(t *testing.T) {
	l := newLegacy(t)
	l.start("web", args("--cwd", "/tmp", "--", "sleep", "9"), nil)
	l.setState(func(state map[string]any) { // move_web
		panes := panesOf(state)
		moved := panes["w1:p1"].(map[string]any)
		delete(panes, "w1:p1")
		moved["tab"] = "w2:t3"
		panes["w2:p5"] = moved
	})
	if listed := l.tool_(args("list")).stdout; !strings.Contains(listed, "web\trunning, not ready yet\tw2:p5\t") {
		t.Fatalf("list %q", listed)
	}
	if record := l.record("web"); record["pane_id"] != "w2:p5" || record["tab_id"] != "w2:t3" {
		t.Fatalf("record %v", record)
	}
	if code := l.tool_(args("closed", "w1:p1")).code; code != 0 || len(l.notifications()) != 0 { // the old ID's close
		t.Fatalf("closed %d %v", code, l.notifications())
	}
	again := l.tool_(args("start", "web", "--cwd", "/tmp", "--", "sleep", "9"))
	if again.code != 1 || !strings.Contains(again.stderr, "web already has pane w2:p5 (running, not ready yet)") {
		t.Fatalf("start again %+v", again)
	}
	stopped := l.tool_(args("stop", "web"))
	if !strings.Contains(stopped.stdout, "web: stopped, pane w2:p5 closed") || !slices.Contains(l.calls(), "pane send-keys w2:p5 ctrl+c") {
		t.Fatalf("stop %+v", stopped)
	}
	l.setState(func(state map[string]any) {
		panesOf(state)["w1:p1"] = map[string]any{"fg": []any{}, "label": "svc-web"}
		panesOf(state)["w3:p1"] = map[string]any{"fg": []any{}, "label": "svc-other"}
	})
	stray := l.tool_(args("start", "web", "--cwd", "/tmp", "--", "sleep", "9")) // labeled, but not recorded
	if stray.code != 1 || !strings.Contains(stray.stderr, "pane w1:p1 is labeled svc-web but loomux-service has no record of it") {
		t.Fatalf("stray %+v", stray)
	}
	for _, call := range l.calls() {
		if strings.HasPrefix(call, "tab create") && strings.Contains(call, "svc-web") && strings.Contains(call, "w1:p1") {
			t.Fatalf("created %q", call)
		}
	}
}

func noSignalOrClose(t *testing.T, calls []string) {
	t.Helper()
	for _, call := range calls {
		if strings.HasPrefix(call, "pane send-keys") || strings.HasPrefix(call, "pane close") {
			t.Fatalf("signalled or closed: %q", call)
		}
	}
}

// test_an_id_reused_by_another_pane_is_never_signalled_or_closed
func TestAnIDReusedByAnotherPaneIsNeverSignalledOrClosed(t *testing.T) {
	l := newLegacy(t)
	for _, c := range []struct {
		label any
		birth string
	}{{nil, ""}, {"someone-else", ""}, {"svc-web", "Mon Jan 2 00:00:00 2023"}} {
		t.Run(fmt.Sprint(c.label), func(t *testing.T) {
			os.WriteFile(l.state, []byte(`{"panes": {}, "created": []}`), 0o644)
			l.start("web", args("--cwd", "/tmp", "--", "sleep", "9"), nil)
			l.setState(func(state map[string]any) { panesOf(state)["w1:p1"].(map[string]any)["label"] = c.label })
			if listed := l.tool_(args("list"), "FAKE_SHELL_BIRTH="+c.birth).stdout; !strings.Contains(listed, "web\tgone\tw1:p1") {
				t.Fatalf("list %q", listed)
			}
			calls := len(l.calls())
			if code := l.tool_(args("stop", "web"), "FAKE_SHELL_BIRTH="+c.birth).code; code != 0 {
				t.Fatalf("stop %d", code)
			}
			noSignalOrClose(t, l.calls()[calls:])
			data, _ := os.ReadFile(l.state)
			if !strings.Contains(string(data), `"w1:p1"`) {
				t.Fatal("the other pane was closed")
			}
		})
	}
}

// test_stop_refuses_an_ambiguous_live_pane_at_its_stored_or_moved_id
func TestStopRefusesAnAmbiguousLivePaneAtItsStoredOrMovedID(t *testing.T) {
	l := newLegacy(t)
	l.start("web", args("--cwd", "/tmp", "--", "sleep", "9"), nil)
	l.editRecord("web", func(data map[string]any) {
		data["retry_spec"] = map[string]any{"command": []any{"old"}, "workspace_id": "w7", "workspace_override": true}
	})
	before := fmt.Sprint(l.record("web"))
	for _, pane := range []string{"w1:p1", "w2:p5"} {
		if pane != "w1:p1" {
			l.setState(func(state map[string]any) {
				panes := panesOf(state)
				panes[pane] = panes["w1:p1"]
				delete(panes, "w1:p1")
			})
		}
		for _, probe := range []string{"FAKE_NO_SHELL_PID=1", "FAKE_SHELL_BIRTH=", "FAKE_SHELL_BIRTH=not a timestamp"} {
			t.Run(pane+" "+probe, func(t *testing.T) {
				calls := len(l.calls())
				result := l.tool_(args("stop", "web"), probe)
				if result.code != 1 || !strings.Contains(result.stdout, "cannot verify shell identity for "+pane) ||
					fmt.Sprint(l.record("web")) != before {
					t.Fatalf("%+v", result)
				}
				noSignalOrClose(t, l.calls()[calls:])
				data, _ := os.ReadFile(l.state)
				if !strings.Contains(string(data), `"`+pane+`"`) {
					t.Fatal("the pane was closed")
				}
				if listed := l.tool_(args("list"), probe).stdout; !strings.Contains(listed, "web\tunknown (cannot verify shell identity") {
					t.Fatalf("list %q", listed)
				}
			})
		}
	}
}

// test_bad_usage
func TestLegacyBadUsage(t *testing.T) {
	l := newLegacy(t)
	for _, argv := range [][]string{
		{"start", "web", "--cwd", "/tmp"},
		{"start", "Web Server", "--cwd", "/tmp", "--", "x"},
		{"start", "web", "--cwd", "/tmp", "--respawn", "0", "--", "x"},
	} {
		if code := l.tool_(argv).code; code != 2 {
			t.Fatalf("%q: %d", argv, code)
		}
	}
	if help := l.tool_(args("--help")).stdout; strings.Contains(strings.SplitN(help, "\n\n", 2)[0], "exited") {
		t.Fatalf("help names the hook: %q", help)
	}
}
