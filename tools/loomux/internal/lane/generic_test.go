package lane

// tools/mux/tests/lane/test_lane_generic.py: the lane engine in process against the in-memory fake provider, once
// per backend name: start, send, wait, watch, read, status, close and checkpoint.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
)

func (e *engine) work() string {
	work := e.base + "/work"
	os.MkdirAll(work, 0o755)
	return work
}

func TestGenericStartOpensTheLanesPaneStartsItsAgentAndRecordsItsBackend(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		work := e.work()
		code, out, errs := e.run("start", "lane-s", "--kind", "claude", "--cwd", work, "--workspace", "work")
		pane := e.fake.NamedAgent("lane-s")
		calls := e.calls("resolve_workspace", "open_lane", "start_agent")
		real, _ := filepath.EvalSymlinks(work)
		record := e.startRecord("lane-s")
		var backend any
		if e.name != "herdr" {
			backend = e.name
		}
		if code != 0 || pane == "" || strings.Join(calls, "|") != "resolve_workspace work|open_lane lane-s ws1|start_agent lane-s claude "+
			pane || !strings.Contains(out, "started lane-s: tab tab-"+pane+", pane "+pane+", claude in "+real) ||
			record.Value("pane_id") != pane || record.Value("workspace_id") != "ws1" || record.Value("backend") != backend ||
			deref(e.paneView(pane).Kind) != "claude" || e.paneView(pane).Argv[0] != "claude" {
			t.Fatalf("%d %s %s %v", code, out, errs, calls)
		}
	})
}

func TestGenericStartOnAStartupDialogExits3AndKeepsTheLaneToReadIt(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		e.fake.opened = func(pane *fakes.Pane) { pane.Agent, pane.Note = strPtr("blocked"), strPtr("trust?") }
		code, out, errs := e.run("start", "lane-s", "--kind", "claude", "--cwd", e.work(), "--workspace", "ws1")
		pane := e.fake.NamedAgent("lane-s")
		read := "lane read lane-s"
		if e.name == "herdr" {
			read = "herdr agent read lane-s --source recent-unwrapped"
		}
		if code != 3 || !strings.Contains(errs, "lane start: lane-s ("+pane+") stopped on a dialog at startup: read it in full with "+
			read) || e.paneView(pane) == nil || e.startRecord("lane-s").Value("pane_id") != pane {
			t.Fatalf("%d %s %s", code, out, errs)
		}
	})
}

func TestGenericSendSubmitsThePromptToTheLanesAgentAndRecordsIt(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		pane := e.lane("lane-a", "idle")
		code, out, errs := e.run("send", "lane-a", "do the task", "--no-wait")
		record, _ := e.assignment(pane, "lane-a")
		if code != 0 || strings.Join(e.paneView(pane).Prompts, "|") != "do the task" || !e.called("submit", "lane-a") ||
			record == nil || floatOf(record.Value("sent")) <= 0 || exists(e.statePath("lane-a", ".sent")) {
			t.Fatalf("%d %s %s", code, out, errs)
		}
	})
}

func TestGenericSendToAnAgentOnADialogSendsNothing(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		pane := e.lane("lane-a", "blocked", func(p *fakes.Pane) { p.Note = strPtr("trust this folder?") })
		code, out, errs := e.run("send", "lane-a", "do the task", "--no-wait")
		if code != 1 || !strings.Contains(errs, e.fake.label+" lane lane-a is waiting on a dialog, nothing was sent.") ||
			len(e.paneView(pane).Prompts) != 0 {
			t.Fatalf("%d %s %s", code, out, errs)
		}
	})
}

func TestGenericSendToAGoneLaneFailsNamingIt(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		e.fake.Vanish(e.lane("lane-a", "idle"))
		if code, out, errs := e.run("send", "lane-a", "do the task", "--no-wait"); code == 0 ||
			!strings.Contains(out+errs, "agent_not_found") {
			t.Fatalf("%d %s %s", code, out, errs)
		}
	})
}

func TestGenericWaitEndsWithTheResultOnceTheAgentSettles(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		pane := e.lane("lane-a", "working")
		e.setPane(pane, func(p *fakes.Pane) { p.Steps = []string{"idle"} })
		result := e.assign("lane-a", "")
		os.WriteFile(result, []byte("Done.\nRESULT: done\n"), 0o644)
		code, out, errs := e.run("wait", "lane-a", "--foreground", "--timeout-min", "0.05")
		if code != 0 || !strings.HasPrefix(out, e.fake.label+" lane lane-a: "+result+" ends with 'RESULT: done'. The lane is idle.") ||
			!e.called("wait_state", "lane-a", "idle,done,blocked,unknown") {
			t.Fatalf("%d %s %s %v", code, out, errs, e.calls("wait_state"))
		}
		if code, out, _ := e.run("result", "lane-a"); code != 0 || !strings.Contains(out, "RESULT: done") {
			t.Error(out)
		}
	})
}

func TestGenericWaitOnABlockedAgentEndsWithItsDialog(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		e.lane("lane-a", "blocked", func(p *fakes.Pane) { p.Note = strPtr("allow edits?") })
		if code, out, errs := e.run("wait", "lane-a", "--foreground", "--timeout-min", "0.05"); code != 0 ||
			!strings.HasPrefix(out, e.fake.label+" lane lane-a settled: blocked. The dialog says: 'allow edits?'.") {
			t.Fatalf("%d %s %s", code, out, errs)
		}
	})
}

func TestGenericWatchEndsOnTheFirstLaneWithAResultAndReArmsTheRest(t *testing.T) {
	for _, streams := range []bool{true, false} {
		eachBackendVirtual(t, func(t *testing.T, e *engine) {
			first, second := e.lane("lane-a", "idle"), e.lane("lane-b", "working")
			os.WriteFile(e.assign("lane-a", ""), []byte("RESULT: done\n"), 0o644)
			e.assign("lane-b", "")
			e.fake.Streams = streams
			e.fake.Pending = append(e.fake.Pending, &provider.Event{Kind: "state", Panes: []string{first}, State: "idle", HasState: true})
			code, out, errs := e.run("watch", "lane-a", "lane-b", "--timeout-min", "0.05", "--foreground")
			opened := e.calls("events")
			want := ""
			if streams {
				want = "events " + first + "," + second
			}
			if code != 0 || !strings.Contains(out, "lane-a: result 'RESULT: done' (lane idle): lane result lane-a") ||
				!strings.Contains(out, "Re-arm: lane watch lane-b --timeout-min 0.05") || strings.Join(opened, "|") != want {
				t.Fatalf("streams %v: %d %s %s %v", streams, code, out, errs, opened)
			}
		})
	}
}

func TestGenericReadPrintsTheLanesScreen(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		e.lane("lane-a", "idle", func(p *fakes.Pane) { p.Screen = "first line\nsecond line\nlast line\n" })
		if code, out, errs := e.run("read", "lane-a", "--lines", "2"); code != 0 || !strings.Contains(out, "second line") ||
			!strings.Contains(out, "last line") || strings.Contains(out, "first line") {
			t.Fatalf("%d %s %s", code, out, errs)
		}
	})
}

func TestGenericStatusListsTheLaneInItsAgentsState(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		e.lane("lane-a", "working")
		code, out, errs := e.run("status", "--json")
		rows := jsonRows(t, out)
		if code != 0 || len(rows) != 1 || rows[0]["lane"] != "lane-a" || rows[0]["state"] != "working" {
			t.Fatalf("%d %s %s", code, out, errs)
		}
	})
}

func TestGenericCloseClosesTheLanesPaneAndItsRecord(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		pane := e.lane("lane-a", "idle")
		os.WriteFile(e.result("lane-a"), []byte("RESULT: done\n"), 0o644)
		code, out, errs := e.run("close", "lane-a")
		if code != 0 || strings.TrimSpace(out) != "lane-a: pane "+pane+" closed and released" || e.paneView(pane) != nil ||
			!e.called("close_lane", pane) || e.startRecord("lane-a") != nil {
			t.Fatalf("%d %s %s", code, out, errs)
		}
	})
}

func TestGenericACheckpointOutsideAKnownPaneNamesTheProvidersPaneVariable(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		e.fake.paneEnv, e.fake.Own = "FAKE_PANE_ID", ""
		t.Setenv("FAKE_PANE_ID", "p-unknown")
		code, out, errs := e.run("checkpoint", "progress")
		label := e.fake.label
		if code != 1 || !strings.Contains(errs, "not run from a "+label+" pane this machine's "+label+" knows (FAKE_PANE_ID=p-unknown)") {
			t.Fatalf("%d %s %s", code, out, errs)
		}
	})
}

func TestGenericSendForegroundSubmitsAndWaitsForTheAgentToSettle(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		pane := e.lane("lane-a", "idle")
		e.assign("lane-a", "")
		e.fake.onLook = func(lane string, restore bool, record *jsonvalue.Object) Look {
			if deref(e.paneView(pane).Agent) != "idle" {
				// sleep virtual: the agent's reply after its prompt, on the bubble's clock
				time.Sleep(20 * time.Millisecond)
				os.WriteFile(e.result("lane-a"), []byte("answered\nRESULT: done\n"), 0o644)
				e.setPane(pane, func(p *fakes.Pane) { p.Agent = strPtr("idle") })
			}
			return e.fake.look(lane, restore, record)
		}
		code, out, errs := e.run("send", "lane-a", "quick prompt", "--foreground", "--timeout-min", "0.05")
		order := e.calls("submit", "look")
		if code != 0 || strings.Join(e.paneView(pane).Prompts, "|") != "quick prompt" || !strings.HasPrefix(out,
			e.fake.label+" lane lane-a: "+e.result("lane-a")+" ends with 'RESULT: done'.") || len(order) < 2 ||
			!strings.HasPrefix(order[0], "submit") || !strings.HasPrefix(order[1], "look") {
			t.Fatalf("%d %s %s %v", code, out, errs, order)
		}
	})
}

func TestGenericStatusNamesEachLanesPaneAndKindAndListsNoneOnceClosed(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		pane := e.lane("lane-a", "working")
		code, out, _ := e.run("status", "--json")
		rows := jsonRows(t, out)
		if code != 0 || len(rows) != 1 || rows[0]["lane"] != "lane-a" || rows[0]["pane_id"] != pane || rows[0]["kind"] != "claude" {
			t.Fatal(out)
		}
		e.setPane(pane, func(p *fakes.Pane) { p.Agent = strPtr("idle") })
		os.WriteFile(e.result("lane-a"), []byte("RESULT: done\n"), 0o644)
		if code, out, errs := e.run("close", "lane-a"); code != 0 {
			t.Fatal(out, errs)
		}
		if code, out, _ := e.run("status", "--json"); code != 0 || strings.TrimSpace(out) != "[]" {
			t.Error(out)
		}
	})
}

func TestGenericTheResultOfANamedFileIsShown(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		e.lane("lane-a", "idle")
		other := e.base + "/gamma-result.md"
		os.WriteFile(other, []byte("completed cleanly\nRESULT: done\n"), 0o644)
		if code, out, errs := e.run("result", "lane-a", "--file", other); code != 0 || !strings.Contains(out, "completed cleanly") ||
			!strings.Contains(out, "RESULT: done") {
			t.Fatalf("%d %s %s", code, out, errs)
		}
	})
}

func TestGenericADuplicateStartAndACloseOfAnUnknownLaneAreRefused(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		work := e.work()
		if code, out, errs := e.run("start", "dup", "--kind", "claude", "--cwd", work, "--workspace", "ws1"); code != 0 {
			t.Fatal(out, errs)
		}
		opened := len(e.calls("open_lane"))
		code, out, errs := e.run("start", "dup", "--kind", "claude", "--cwd", work, "--workspace", "ws1")
		if code == 0 || !strings.Contains(errs, "a lane named dup is already recorded") || len(e.calls("open_lane")) != opened {
			t.Fatalf("%d %s %s", code, out, errs)
		}
		if code, out, errs := e.run("close", "no-such-lane"); code == 0 {
			t.Error(out, errs)
		}
	})
}

var _ = json.Marshal
