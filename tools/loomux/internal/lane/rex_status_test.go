package lane

// tools/mux/tests/lane/test_lane_rex_status.py: status (with its own-pane line), read, checkpoint, lanes across Rex and
// Herdr, cross-session scoping and moved blocks on Rex.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tools/loomux/internal/pyjson"
)

func TestTheCoordinatorPaneIsFoundFromEitherLauncher(t *testing.T) {
	saved := LauncherBackend
	t.Cleanup(func() { LauncherBackend = saved })
	for _, test := range []struct {
		launcher string
		env      map[string]string
		want     string
	}{
		{"herdr", map[string]string{"REX_BLOCK": rexCaller}, rexCaller},
		{"rex", map[string]string{"HERDR_PANE_ID": herdrCoordinator}, herdrCoordinator},
		{"herdr", map[string]string{"REX_BLOCK": rexCaller, "HERDR_PANE_ID": herdrCoordinator}, herdrCoordinator},
		{"rex", map[string]string{"REX_BLOCK": rexCaller, "HERDR_PANE_ID": herdrCoordinator}, rexCaller},
		{"rex", nil, ""},
	} {
		for _, key := range []string{"REX_BLOCK", "HERDR_PANE_ID"} {
			t.Setenv(key, "")
			os.Unsetenv(key)
		}
		for key, value := range test.env {
			t.Setenv(key, value)
		}
		LauncherBackend = test.launcher
		if got := CoordinatorPane(); got != test.want {
			t.Errorf("%s %v: %q", test.launcher, test.env, got)
		}
	}
}

func TestOneWatchFollowsARexLaneAndAHerdrBackendLaneByPolling(t *testing.T) {
	f := newRexFixture(t)
	block := f.start("lane-r", "claude", "idle")["pane_id"].(string)
	f.herdrLaneRecord("herdr-x", "w1:p2", rexCaller)
	herdr := f.withHerdr(true)
	before := len(f.calls())
	done := f.lane([]string{"watch", "lane-r", "herdr-x", "--foreground", "--timeout-min", "0.5"}, herdr...)
	if !strings.Contains(done.stdout, "Herdr lane herdr-x: no agent in its pane") ||
		!strings.Contains(done.stdout, "herdr-x: gone: lane close herdr-x") || !strings.Contains(done.stdout,
		"Re-arm: lane watch lane-r") {
		t.Fatal(done)
	}
	asked := false
	for _, call := range f.herdrCalls() {
		asked = asked || prefixed(call, "agent", "get", "herdr-x")
	}
	after := f.calls()[before:]
	if !asked || len(callsWhere(after, func(c []string) bool { return contains(c, block) })) == 0 ||
		len(callsWhere(after, func(c []string) bool { return contains(c, "herdr-x") })) != 0 {
		t.Errorf("herdr %v rex %v", f.herdrCalls(), after)
	}
}

func TestStatusReadOwnPaneAndCheckpoint(t *testing.T) {
	f := newRexFixture(t)
	block := f.start("lane-r", "claude", "idle")["pane_id"].(string)
	rows := jsonRows(t, f.lane([]string{"status", "--json"}).stdout)
	if len(rows) != 1 || rows[0]["lane"] != "lane-r" || rows[0]["state"] != "idle" {
		t.Fatalf("rows %v", rows)
	}
	if !strings.Contains(f.lane([]string{"read", "lane-r"}).stdout, "fake agent ready") {
		t.Error("read")
	}
	mine := strings.SplitN(f.lane([]string{"status"}).stdout, "\n", 2)[0]
	if mine != "own pane: "+rexCaller+"  tab window:00  workspace "+rexSession+"  label coordinator" {
		t.Errorf("%q", mine)
	}
	noted := f.lane([]string{"checkpoint", "need a decision"}, "REX_BLOCK="+block, "LOOMATIC_LANE=lane-r",
		"CLAUDE_CODE_SESSION_ID=lane-session")
	if noted.code != 0 || !strings.Contains(noted.stdout, "checkpoint recorded for lane lane-r") ||
		!strings.Contains(fileText(f.lanes+"/lane-r/.meta/checkpoints"), "need a decision") ||
		!strings.Contains(noted.stderr, "notice: Lane lane-r: checkpoint: need a decision") || exists(f.lanes+"/notices.jsonl") {
		t.Error(noted)
	}
	nested := f.lane([]string{"start", "lane-n", "--kind", "claude", "--cwd", f.cwd}, "REX_BLOCK="+block,
		"LOOMATIC_LANE=lane-r")
	if nested.code == 0 || !strings.Contains(nested.stderr, "refused inside lane lane-r") ||
		!strings.Contains(nested.stderr, "lane checkpoint") {
		t.Error(nested)
	}
}

func TestLaneDrivesARexLaneByItsRecord(t *testing.T) {
	f := newRexFixture(t)
	f.start("lane-h", "claude", "idle")
	done := f.lane([]string{"read", "lane-h"}, "LOOMUX_BACKEND=herdr", "REX_BLOCK=", "HERDR_ENV=1")
	if done.code != 0 || !strings.Contains(done.stdout, "fake agent ready") {
		t.Error(done)
	}
}

func TestAnExitedBlockRexKeepsOpenHasNoAgent(t *testing.T) {
	f := newRexFixture(t)
	block := f.start("lane-k", "claude", "idle")["pane_id"].(string)
	process := func() map[string]any {
		done := runProgram(t, f.bin+"/rex", []string{"block", "call", "-b", block, "process"}, f.env())
		seen := map[string]any{}
		json.Unmarshal([]byte(done.stdout), &seen)
		return seen
	}
	seen := process()
	for _, key := range []string{"child", "foreground"} {
		if pid, ok := seen[key].(map[string]any)["pid"].(float64); ok {
			syscall.Kill(-int(pid), syscall.SIGKILL)
		}
	}
	waitUntil(10*time.Second, func() bool { return process()["child"] == nil })
	if rows := jsonRows(t, f.lane([]string{"status", "--json"}).stdout); rows[0]["state"] != "no agent" {
		t.Errorf("rows %v", rows)
	}
}

func TestLaneStatusJudgesARexLaneOnRex(t *testing.T) {
	f := newRexFixture(t)
	f.start("lane-h", "claude", "idle")
	herdrLaunch := []string{"LOOMUX_BACKEND=herdr", "REX_BLOCK=", "HERDR_ENV=1"}
	rows := jsonRows(t, f.lane([]string{"status", "--all", "--json"}, herdrLaunch...).stdout)
	if len(rows) != 1 || rows[0]["lane"] != "lane-h" || rows[0]["state"] != "idle" || rows[0]["orphaned"] != false {
		t.Fatalf("rows %v", rows)
	}
	if sent := f.lane([]string{"send", "lane-h", "exit", "--no-wait"}); sent.code != 0 {
		t.Fatal(sent)
	}
	herdr := append(f.withHerdr(true), "LOOMUX_BACKEND=herdr", "REX_BLOCK=", "HERDR_PANE_ID="+herdrCoordinator)
	rows = jsonRows(t, f.lane([]string{"status", "--all", "--json"}, herdr...).stdout)
	if len(rows) != 1 || rows[0]["state"] != "no agent" || rows[0]["orphaned"] != false {
		t.Fatalf("rows %v", rows)
	}
	f.editState(func(state map[string]any) { delete(state["blocks"].(map[string]any), rexCaller) })
	if rows := jsonRows(t, f.lane([]string{"status", "--all", "--json"}, herdr...).stdout); rows[0]["orphaned"] != true {
		t.Errorf("rows %v", rows)
	}
}

func TestLaneOnRexStatusJudgesAHerdrBackendLaneOnHerdr(t *testing.T) {
	f := newRexFixture(t)
	f.herdrLaneRecord("herdr-x", "w1:p2", herdrCoordinator)
	herdr := f.withHerdr(true, "herdr-x")
	rows := jsonRows(t, f.lane([]string{"status", "--all", "--json"}, herdr...).stdout)
	if len(rows) != 1 || rows[0]["lane"] != "herdr-x" || rows[0]["state"] != "idle" || rows[0]["orphaned"] != false {
		t.Fatalf("rows %v", rows)
	}
	rows = jsonRows(t, f.lane([]string{"status", "--all", "--json"}, append(herdr, "FAKE_REX_STATE="+f.tmp+"/no-rex.json")...).stdout)
	if rows[0]["state"] != "idle" || rows[0]["orphaned"] != false {
		t.Fatalf("rex down: rows %v", rows)
	}
	herdr = f.withHerdr(false, "herdr-x")
	if rows := jsonRows(t, f.lane([]string{"status", "--all", "--json"}, herdr...).stdout); rows[0]["orphaned"] != true {
		t.Errorf("rows %v", rows)
	}
}

func TestWithNoBackendChosenRecordKeyedCommandsFollowTheirRecords(t *testing.T) {
	f := newRexFixture(t)
	record := f.start("lane-r", "claude", "idle")
	f.herdrLaneRecord("herdr-x", "w1:p2", herdrCoordinator)
	none := append(f.withHerdr(true, "herdr-x"), "REX_BLOCK=")
	if exists(f.home + "/.config/loomux/config.toml") {
		t.Fatal("a config")
	}
	var seen []string
	for _, row := range jsonRows(t, f.lane([]string{"status", "--json"}, none...).stdout) {
		seen = append(seen, row["lane"].(string)+"/"+row["state"].(string))
	}
	sort.Strings(seen)
	if !reflect.DeepEqual(seen, []string{"herdr-x/idle", "lane-r/idle"}) {
		t.Fatalf("rows %v", seen)
	}
	if !strings.Contains(f.lane([]string{"read", "lane-r"}, none...).stdout, "fake agent ready") {
		t.Error("read")
	}
	result := f.tmp + "/result.md"
	writeScript(t, result, "all good\nRESULT: done\n")
	if done := f.lane([]string{"result", "lane-r", "--file", result}, none...); done.code != 0 ||
		!strings.Contains(done.stdout, "RESULT: done") {
		t.Error(done)
	}
	sent := f.nameResult("lane-r", f.tmp+"/sent.md")
	if done := f.lane([]string{"send", "lane-r", "work:0.3:" + sent + ":RESULT: done", "--timeout-min", "1"}, none...); done.code != 0 ||
		!strings.Contains(done.stdout, "Rex lane lane-r") || !strings.Contains(done.stdout, "RESULT: done") {
		t.Fatal(done)
	}
	f.withHerdr(true)
	if done := f.lane([]string{"watch", "herdr-x", "--foreground", "--timeout-min", "0.5"}, none...); !strings.Contains(done.stdout,
		"Herdr lane herdr-x: no agent in its pane") {
		t.Error(done)
	}
	before := len(f.calls())
	refused := f.lane([]string{"start", "lane-new", "--kind", "claude", "--cwd", f.cwd}, none...)
	if refused.code != 2 || refused.stdout != "" || !strings.Contains(refused.stderr, "lane start: no backend chosen") ||
		!strings.Contains(refused.stderr, "run `loomux backend set rex|herdr`") || len(f.calls()) != before {
		t.Error(refused)
	}
	listed := f.lane([]string{"status"}, none...)
	first := strings.SplitN(listed.stdout, "\n", 2)[0]
	if listed.code != 0 || !strings.HasPrefix(first, "own pane: unknown (no backend chosen") ||
		!strings.Contains(first, "run `loomux backend set rex|herdr`") || exists(f.lanes+"/lane-new/.meta/lane.json") {
		t.Error(listed)
	}
	if refused := f.lane([]string{"read", "lane-none"}, none...); refused.code != 2 ||
		!strings.Contains(refused.stderr, "no lane record names one") {
		t.Error(refused)
	}
	for _, name := range []string{"lane-r", "herdr-x"} {
		if done := f.lane([]string{"close", name}, none...); done.code != 0 {
			t.Error(done)
		}
	}
	if f.hasBlock(record["pane_id"].(string)) || exists(f.lanes+"/herdr-x/.meta/lane.json") {
		t.Error("not closed")
	}
}

func TestCloseFromRexClosesALiveHerdrCoordinatorsLane(t *testing.T) {
	f := newRexFixture(t)
	f.herdrLaneRecord("herdr-x", "w1:p2", herdrCoordinator)
	if done := f.lane([]string{"close", "herdr-x"}, f.withHerdr(true, "herdr-x")...); done.code != 0 ||
		!strings.Contains(done.stdout, "closed and released") {
		t.Error(done)
	}
	f.herdrLaneRecord("herdr-y", "w1:p2", herdrCoordinator)
	if done := f.lane([]string{"close", "herdr-y"}, append(f.withHerdr(true, "herdr-y"),
		"HERDR_PANE_ID="+herdrCoordinator)...); done.code != 0 {
		t.Error(done)
	}
	f.herdrLaneRecord("herdr-z", "w1:p2", herdrCoordinator)
	if done := f.lane([]string{"close", "herdr-z"}, f.withHerdr(false, "herdr-z")...); done.code != 0 {
		t.Error(done)
	}
}

func TestLaneCloseFromHerdrClosesALiveRexCoordinatorsLane(t *testing.T) {
	f := newRexFixture(t)
	block := f.start("lane-h", "claude", "idle")["pane_id"].(string)
	done := f.lane([]string{"close", "lane-h"}, append(f.withHerdr(true), "LOOMUX_BACKEND=herdr", "REX_BLOCK=",
		"HERDR_PANE_ID="+herdrCoordinator)...)
	if done.code != 0 || f.hasBlock(block) {
		t.Error(done)
	}
}

func TestALaneWithoutItsMarkerCannotStartLanesThroughTheOtherLauncher(t *testing.T) {
	f := newRexFixture(t)
	block := f.start("lane-m", "claude", "idle")["pane_id"].(string)
	nested := f.lane([]string{"start", "nested-1", "--kind", "claude", "--cwd", f.cwd}, "LOOMUX_BACKEND=herdr",
		"REX_BLOCK="+block, "CLAUDE_CODE_SESSION_ID=lane-session")
	if nested.code == 0 || !strings.Contains(nested.stderr, "refused inside lane lane-m") {
		t.Error(nested)
	}
	f.herdrLaneRecord("herdr-x", "w1:p2", herdrCoordinator)
	nested = f.lane([]string{"start", "nested-2", "--kind", "claude", "--cwd", f.cwd}, append(f.withHerdr(true, "herdr-x"),
		"REX_BLOCK=", "HERDR_PANE_ID=w1:p2", "LOOMUX_BACKEND=rex", "CLAUDE_CODE_SESSION_ID=lane-session")...)
	if nested.code == 0 || !strings.Contains(nested.stderr, "refused inside lane herdr-x") ||
		exists(f.lanes+"/nested-1/.meta/lane.json") || exists(f.lanes+"/nested-2/.meta/lane.json") {
		t.Error(nested)
	}
}

func TestARexStartCountsLiveHerdrBackendLanes(t *testing.T) {
	f := newRexFixture(t)
	f.herdrLaneRecord("herdr-w", "w1:p2", herdrCoordinator)
	herdr := f.withHerdr(true, "herdr-w")
	heavy := f.tmp + "/lane-heavy"
	writeScript(t, heavy, "#!/bin/sh\necho '{\"load\": [0.1], \"cores\": 8, \"lane_budget\": 1, \"slots\": [], \"max\": 2}'\n")
	saved := f.constants["mux_lane.api.HEAVY_BIN"]
	f.constants["mux_lane.api.HEAVY_BIN"] = heavy
	done := f.lane([]string{"start", "lane-b", "--kind", "claude", "--cwd", f.cwd}, append(herdr, "FAKE_AGENT_MODE=idle")...)
	if done.code == 0 || !strings.Contains(done.stderr, "1 lane(s) reach the cap of 1") ||
		!strings.Contains(done.stderr, "herdr-w (idle") {
		t.Fatal(done)
	}
	f.constants["mux_lane.api.HEAVY_BIN"] = saved
	done = f.lane([]string{"start", "lane-w", "--kind", "claude", "--cwd", f.cwd}, append(herdr, "FAKE_AGENT_MODE=idle")...)
	real, _ := filepath.EvalSymlinks(f.cwd)
	if done.code != 0 || !strings.Contains(done.stdout, "warning: lane herdr-w already works in "+real+": one writer per worktree") {
		t.Error(done)
	}
}

func TestCrossSessionLookSendAndClose(t *testing.T) {
	f := newRexFixture(t)
	other := "session:02-other"
	f.editState(func(state map[string]any) {
		state["sessions"] = []any{map[string]any{"session_id": rexSession, "label": "test"},
			map[string]any{"session_id": other, "label": "other"}}
	})
	scoped := "REX_SESSION=" + rexSession
	if started := f.lane([]string{"start", "lane-other", "--kind", "claude", "--cwd", f.cwd, "--workspace", other},
		"FAKE_AGENT_MODE=idle", scoped); started.code != 0 {
		t.Fatal(started)
	}
	record := f.record("lane-other")
	block := record["pane_id"].(string)
	if record["workspace_id"] != other {
		t.Fatalf("record %v", record)
	}
	mine := strings.SplitN(f.lane([]string{"status"}, scoped).stdout, "\n", 2)[0]
	if !strings.HasPrefix(mine, "own pane: "+rexCaller+"  ") || !strings.Contains(mine, "  workspace "+rexSession+"  ") {
		t.Errorf("%q", mine)
	}
	rows := jsonRows(t, f.lane([]string{"status", "--json"}, scoped).stdout)
	if len(rows) != 1 || rows[0]["lane"] != "lane-other" || rows[0]["state"] != "idle" ||
		!strings.Contains(f.lane([]string{"read", "lane-other"}, scoped).stdout, "fake agent ready") {
		t.Fatalf("rows %v", rows)
	}
	result := f.nameResult("lane-other", f.tmp+"/cross-result.md")
	if sent := f.lane([]string{"send", "lane-other", "work:0.2:" + result + ":RESULT: done", "--timeout-min", "1"}, scoped); sent.code != 0 ||
		!strings.Contains(sent.stdout, "RESULT: done") {
		t.Fatal(sent)
	}
	if closed := f.lane([]string{"close", "lane-other"}, scoped); closed.code != 0 || f.hasBlock(block) ||
		exists(f.lanes+"/lane-other/.meta/lane.json") {
		t.Error(closed)
	}
}

func TestMovedBlockEventNotFoundInspectsAndRetries(t *testing.T) {
	f := newRexFixture(t)
	other := "session:02-other"
	record := f.start("lane-moved", "claude", "idle")
	block := record["pane_id"].(string)
	if record["workspace_id"] != rexSession {
		t.Fatalf("record %v", record)
	}
	f.editState(func(state map[string]any) {
		state["sessions"] = []any{map[string]any{"session_id": rexSession, "label": "test"},
			map[string]any{"session_id": other, "label": "other"}}
		state["blocks"].(map[string]any)[block].(map[string]any)["session"] = other
		for _, window := range anyList(state["windows"]) {
			if window.(map[string]any)["window_id"] == record["tab_id"] {
				window.(map[string]any)["session"] = other
			}
		}
	})
	before := len(f.calls())
	result := f.nameResult("lane-moved", f.tmp+"/moved-result.md")
	scoped := "REX_SESSION=" + rexSession
	if sent := f.lane([]string{"send", "lane-moved", "work:0.2:" + result + ":RESULT: done", "--timeout-min", "1"}, scoped); sent.code != 0 ||
		!strings.Contains(sent.stdout, "RESULT: done") {
		t.Fatal(sent)
	}
	calls := f.calls()[before:]
	var pastes []int
	for index, call := range calls {
		if prefixed(call, "api", "call", "block.event") {
			pastes = append(pastes, index)
		}
	}
	if len(pastes) != 2 || pyjson.LoadsObject(calls[pastes[0]][3]).Value("session_id") != rexSession ||
		pyjson.LoadsObject(calls[pastes[1]][3]).Value("session_id") != other ||
		!containsCall(calls[pastes[0]+1:pastes[1]], []string{"block", "inspect", block, "--json"}) {
		t.Fatalf("calls %v", calls)
	}
	if closed := f.lane([]string{"close", "lane-moved"}, scoped); closed.code != 0 || f.hasBlock(block) {
		t.Error(closed)
	}
}
