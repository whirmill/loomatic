package lane

// tools/mux/tests/lane/test_lane_generic.py, part 3: the pane identity a send keys its record to (fail closed, #234
// B5), a moved lane, close of a bare pane.

import (
	"fmt"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

func TestGenericASendWhosePaneInstanceTheProviderCannotTellIsRefused(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		work := e.work()
		for n, failing := range []string{"server_id", "pane_instance"} {
			refuse := Fail("cannot tell (%s)", failing)
			e.fake.onServerID, e.fake.onPaneInstance = nil, nil
			if failing == "server_id" {
				e.fake.onServerID = func() (string, error) { return "", refuse }
			} else {
				e.fake.onPaneInstance = func(string) (string, error) { return "", refuse }
			}
			lane := fmt.Sprintf("lane-%d", n)
			if code, out, errs := e.run("start", lane, "--kind", "claude", "--cwd", work, "--workspace", "ws1"); code != 0 {
				t.Fatal(failing, out, errs)
			}
			if record := e.startRecord(lane); record.Has("server") || record.Has("instance") {
				t.Fatal(failing, record)
			}
			pane := e.fake.NamedAgent(lane)
			e.idle(pane)
			before := len(e.paneView(pane).Prompts)
			code, out, errs := e.run("send", lane, "task", "--no-wait")
			meta, _ := LaneMeta(lane)
			if code != 1 || len(e.paneView(pane).Prompts) != before || e.called("submit", lane) || !strings.Contains(errs,
				"lane "+lane+": refused: its assignment record cannot be kept (cannot tell ("+failing+")), so a wait could not "+
					"tell its result from an older one; nothing was sent.") || !strings.Contains(errs,
				"send again once it names the pane's instance") || exists(meta+"/"+RecordName) || !strings.Contains(
				fileText(e.statePath(lane, ".log")), "send refused: no assignment record: cannot tell ("+failing+")") {
				t.Fatalf("%s: %d %s %s", failing, code, out, errs)
			}
			bare := e.editor(fmt.Sprintf("editor-%d", n))
			code, out, errs = e.run("send", bare, "hello", "--no-wait")
			if code != 1 || len(e.paneView(bare).Prompts) != 0 || !strings.Contains(errs, "lane "+bare+
				": refused: its assignment record cannot be kept") {
				t.Fatalf("%s: %d %s %s", failing, code, out, errs)
			}
		}
		if exists(e.base + "/state/lane/" + Panes) {
			t.Error("a bare pane's record")
		}
	})
}

func TestGenericASendWithNoPaneInstanceToKeyIsRefusedBeforeAnythingIsTyped(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		lanePane := e.lane("lane-o", "idle")
		bare := e.editor("editor")
		e.fake.onPaneInstance = func(string) (string, error) { return "", nil }
		for _, test := range []struct{ target, pane, extra string }{{"lane-o", lanePane, "--no-wait"},
			{"lane-o", lanePane, "--foreground"}, {bare, bare, "--no-wait"}} {
			code, out, errs := e.run("send", test.target, "task", test.extra)
			if code != 1 || len(e.paneView(test.pane).Prompts) != 0 || e.called("submit", test.target) || !strings.Contains(errs,
				"lane "+test.target+": refused: no live pane to key its assignment record to (agent_not_found") ||
				!strings.Contains(errs, "nothing was sent") || !strings.Contains(fileText(e.statePath(test.target, ".log")),
				"send refused: no pane instance to key its assignment record to") {
				t.Fatalf("%v: %d %s %s", test, code, out, errs)
			}
		}
		meta, _ := LaneMeta("lane-o")
		if exists(meta+"/"+RecordName) || exists(e.base+"/state/lane/"+Panes) {
			t.Error("a record")
		}
	})
}

func TestGenericAMovedLaneWithAnUnkeyedStartRecordKeysItsRecordByItsAgent(t *testing.T) {
	e := newEngine(t, "herdr") // a Rex block keeps its ID when it moves, and Rex names no agents
	moved := e.fake.Move(e.lane("lane-m", "idle"))
	if code, out, errs := e.run("send", "lane-m", "task", "--no-wait"); code != 0 || strings.Join(e.paneView(moved).Prompts, "|") != "task" {
		t.Fatal(out, errs)
	}
	record, directory := e.assignment(moved, "lane-m")
	meta, _ := LaneMeta("lane-m")
	if directory != meta || record == nil || record.Value("target") != "lane-m" ||
		record.Value("instance") != fmt.Sprintf("fake-%d", e.paneView(moved).Instance) {
		t.Errorf("%v", record)
	}
}

func TestGenericCloseStillRefusesABarePane(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		pane := e.editor("editor")
		e.run("send", pane, "hello", "--no-wait")
		record, _ := e.assignment(pane, "")
		code, out, errs := e.run("close", pane)
		after, _ := e.assignment(pane, "")
		if record == nil || code != 1 || out != pane+": not started by lane start; close it yourself only if your task created it\n" ||
			e.paneView(pane) == nil || e.called("close_lane", pane) || jsonvalue.Dump(after) != jsonvalue.Dump(record) {
			t.Errorf("%d %q %s", code, out, errs)
		}
	})
}

func TestGenericALanesSendKeysItsRecordFromTheStartRecordWithNoIdentityCall(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		if code, out, errs := e.run("start", "lane-s", "--kind", "claude", "--cwd", e.work(), "--workspace", "ws1"); code != 0 {
			t.Fatal(out, errs)
		}
		pane := e.fake.NamedAgent("lane-s")
		record := e.startRecord("lane-s")
		if record.Value("server") != "fake:server-1" || record.Value("instance") != fmt.Sprintf("fake-%d", e.paneView(pane).Instance) {
			t.Fatal(record)
		}
		e.idle(pane)
		e.fake.resetCalls()
		if code, out, errs := e.run("send", "lane-s", "task", "--no-wait"); code != 0 {
			t.Fatal(out, errs)
		}
		if identity := e.calls("server_id", "pane_instance"); len(identity) != 0 {
			t.Errorf("%v", identity)
		}
		sent, _ := e.assignment(pane, "lane-s")
		if sent == nil || sent.Value("target") != "lane-s" || sent.Value("server") != record.Value("server") ||
			sent.Value("instance") != record.Value("instance") {
			t.Errorf("%v", sent)
		}
		older := e.lane("lane-o", "idle")
		e.fake.resetCalls()
		if code, _, _ := e.run("send", "lane-o", "task", "--no-wait"); code != 0 || !e.called("pane_instance", older) {
			t.Errorf("%v", e.fake.callList())
		}
		if record, _ := e.assignment(older, "lane-o"); record == nil {
			t.Error("no record")
		}
	})
}
