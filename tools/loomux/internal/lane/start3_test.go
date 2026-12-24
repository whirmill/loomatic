package lane

// tools/mux/tests/lane/test_lane_start.py, part 3: a wedged herdr, taken names, the lane marker, lanes inside lanes,
// the lane cap, fresh main in use, restored names and Herdr's name rules.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAWedgedHerdrIsABoundedError(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process")
	slow := t.TempDir()
	writeScript(t, slow+"/herdr", "#!/bin/sh\nsleep 20\n")
	t.Setenv("LANE_CALL_S", "0.5")
	t.Setenv("PATH", slow+string(os.PathListSeparator)+os.Getenv("PATH"))
	resetCtx()
	if err := loadConfig(); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	if state, failure := herdrState("agent", "get", "x"); state != "" || failure != "herdr_unresponsive" {
		t.Errorf("%q %q", state, failure)
	}
	if _, err := HerdrJSON(nil, "pane", "list"); err == nil || !strings.Contains(err.Error(), "herdr_unresponsive") {
		t.Errorf("%v", err)
	}
	if time.Since(began) > 10*time.Second {
		t.Errorf("took %v", time.Since(began))
	}
	if bound := callBound([]string{"agent", "wait", "x", "--timeout", "20000"}); bound != 20.5 {
		t.Errorf("bound %v", bound)
	}
}

func TestARecordedNameIsRefusedAndItsRecordKept(t *testing.T) {
	l := newLifecycle(t)
	if done := l.start("lane-u", l.cwdArgs("claude")); done.code != 0 {
		t.Fatal(done)
	}
	before := fileText(l.lanes() + "/lane-u/.meta/lane.json")
	again := l.start("lane-u", l.cwdArgs("codex"))
	if again.code != 1 || !strings.Contains(again.stderr, "a lane named lane-u is already recorded (pane w1:p2, coordinator "+
		"w1:p1): pick another name") || fileText(l.lanes()+"/lane-u/.meta/lane.json") != before || len(l.callsOf("tab create")) != 1 {
		t.Error(again)
	}
}

func TestALiveAgentOfThatNameWithoutARecordIsRefusedAndNothingDeleted(t *testing.T) {
	l := newLifecycle(t)
	state := map[string]any{}
	json.Unmarshal([]byte(fileText(l.state)), &state)
	state["panes"] = append(anyList(state["panes"]), map[string]any{"pane_id": "w1:p7", "tab_id": "w1:t7", "workspace_id": "w1",
		"label": "x", "agent": "lane-x", "status": "idle"})
	writeJSONFile(t, l.state, state)
	done := l.start("lane-x", l.cwdArgs("claude"))
	if done.code != 1 || !strings.Contains(done.stderr, "an agent named lane-x already runs (pane w1:p7") ||
		exists(l.lanes()+"/lane-x/.meta/lane.json") || len(l.callsOf("tab create")) != 0 {
		t.Error(done)
	}
}

func TestTheLaneMarkerIsExportedBeforeTheRootStarts(t *testing.T) {
	l := newLifecycle(t)
	if done := l.start("lane-a", l.cwdArgs("claude")); done.code != 0 {
		t.Fatal(done)
	}
	typed := stringsOf(l.pane("lane-a")["typed"])
	want := " export LOOMATIC_LANE=lane-a LOOMATIC_LANE_GENERATION=" + l.record("lane-a")["generation"].(string) +
		" ENABLE_CLAUDEAI_MCP_SERVERS=false CLAUDE_CODE_DISABLE_ARTIFACT=1 CLAUDE_CODE_SEND_FEEDBACK=0"
	calls := strings.Split(fileText(l.calls), "\n")
	run, start := -1, -1
	for index, line := range calls {
		if strings.HasPrefix(line, "herdr pane run") && run < 0 {
			run = index
		}
		if strings.HasPrefix(line, "herdr agent start") && start < 0 {
			start = index
		}
	}
	if len(typed) != 1 || typed[0] != want || run >= start {
		t.Errorf("%q %d %d", typed, run, start)
	}
}

func TestEveryHarnessKindStartsWithItsLaneMarker(t *testing.T) {
	l := newLifecycle(t)
	for _, kind := range []string{"claude", "codex", "pi", "agy"} {
		args := l.cwdArgs(kind)
		var extra []string
		if kind == "pi" {
			args, extra = append(args, "--model", "openai-codex/gpt-6.1-sol"), []string{"FAKE_SCREEN=pi"}
		}
		done := l.start("lane-"+kind, args, extra...)
		typed := stringsOf(l.pane("lane-" + kind)["typed"])
		if done.code != 0 || len(typed) != 1 || !strings.HasPrefix(typed[0], " export LOOMATIC_LANE=lane-"+kind+" ") ||
			strings.Contains(typed[0], ";") {
			t.Errorf("%s: %s %q", kind, done, typed)
		}
	}
}

func TestALaneStartsNoLaneAndRunsEveryOtherCommand(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-a", l.cwdArgs("claude"))
	if refused := l.start("lane-n", l.cwdArgs("claude"), "LOOMATIC_LANE=lane-r"); refused.code != 1 ||
		!strings.Contains(refused.stderr, "lane start: refused inside lane lane-r") {
		t.Fatal(refused)
	}
	if refused := l.start("lane-n", l.cwdArgs("claude"), "DOTFILES_LANE=lane-s"); refused.code != 1 ||
		!strings.Contains(refused.stderr, "refused inside lane (unnamed)") {
		t.Fatal(refused)
	}
	if done := l.lane([]string{"status"}, "LOOMATIC_LANE=lane-a"); done.code != 0 {
		t.Fatal(done)
	}
	if rows := jsonRows(t, l.lane([]string{"status", "--json"}, "LOOMATIC_LANE=lane-a").stdout); len(rows) != 1 ||
		rows[0]["lane"] != "lane-a" {
		t.Fatalf("rows %v", rows)
	}
	state := map[string]any{}
	json.Unmarshal([]byte(fileText(l.state)), &state)
	for _, item := range anyList(state["panes"]) {
		if pane := item.(map[string]any); pane["label"] == "lane-a" {
			pane["agent_session"] = map[string]any{"value": "lane-session"}
		}
	}
	writeJSONFile(t, l.state, state)
	if refused := l.start("lane-n", l.cwdArgs("claude"), "CLAUDE_CODE_SESSION_ID=lane-session"); !strings.Contains(refused.stderr,
		"refused inside lane lane-a") || exists(l.lanes()+"/lane-n/.meta/lane.json") {
		t.Fatal(refused)
	}
	if sent := l.lane([]string{"send", "lane-a", "x", "--no-wait"}, "LOOMATIC_LANE=lane-r"); sent.code != 0 {
		t.Fatal(sent)
	}
	if pruned := l.lane([]string{"prune"}, "LOOMATIC_LANE=lane-r"); pruned.code != 0 {
		t.Fatal(pruned)
	}
	if closed := l.lane([]string{"close", "lane-a"}, "LOOMATIC_LANE=lane-r"); closed.code != 0 || contains(l.labels(), "lane-a") {
		t.Error(closed)
	}
}

func TestStartRefusesAMachineAtItsLaneCapUnlessForced(t *testing.T) {
	l := newLifecycle(t)
	if first := l.start("lane-l", l.cwdArgs("claude")); first.code != 0 || !strings.Contains(first.stdout,
		"lanes on this machine: 0 (starts in flight included) of its cap 5 (lane-heavy's lane budget)") {
		t.Fatal(first)
	}
	full := l.start("lane-m", l.cwdArgs("claude"), "FAKE_BUDGET=1")
	if full.code != 1 || !strings.Contains(full.stderr, "this machine is at its lane cap: 1 lane(s) reach the cap of 1") ||
		!strings.Contains(full.stderr, "start anyway with --force") || len(l.callsOf("tab create")) != 1 ||
		exists(l.lanes()+"/lane-m/.meta/lane.json") {
		t.Fatal(full)
	}
	if forced := l.start("lane-m", l.cwdArgs("claude", "--force"), "FAKE_BUDGET=1"); forced.code != 0 ||
		!strings.Contains(forced.stdout, "of its cap 1 (lane-heavy's lane budget); at the cap, started with --force") {
		t.Error(forced)
	}
}

func TestStartReadsNeitherTheLoadNorTheCPU(t *testing.T) {
	l := newLifecycle(t)
	busy := l.start("lane-c", l.cwdArgs("claude"), "FAKE_CPU=99", "FAKE_LOAD=12", "FAKE_LOAD5=4", "FAKE_BUDGET=2")
	if busy.code != 0 || !strings.Contains(busy.stdout, "lanes on this machine: 0 (starts in flight included) of its cap 2") ||
		strings.Contains(busy.stdout+busy.stderr, "busy") || strings.Contains(busy.stdout+busy.stderr, "load") {
		t.Error(busy)
	}
}

func TestStartKeepsItsCapWhenLaneHeavyCannotReport(t *testing.T) {
	l := newLifecycle(t)
	broken := l.base + "/broken-heavy"
	writeScript(t, broken, "#!/bin/sh\nexit 3\n")
	l.constants["mux_lane.api.HEAVY_BIN"] = broken
	if first := l.start("lane-a", l.cwdArgs("claude"), "LANE_HEAVY_LANE_BUDGET=1"); first.code != 0 ||
		!strings.Contains(first.stdout, "of its cap 1 (lane-heavy's lane budget from LANE_HEAVY_LANE_BUDGET)") {
		t.Fatal(first)
	}
	if refused := l.start("lane-b", l.cwdArgs("claude", "--share-cwd"), "LANE_HEAVY_LANE_BUDGET=1"); refused.code != 1 ||
		!strings.Contains(refused.stderr, "1 lane(s) reach the cap of 1") {
		t.Error(refused)
	}
}

func TestFreshMainIsSkippedWhileALaneWorksInThePrimaryCheckout(t *testing.T) {
	l := newLifecycle(t)
	primary := gitRepo(t, l.base+"/primary", "")
	gitIn(t, "-C", primary, "commit", "-q", "--allow-empty", "-m", "init")
	worktree := l.base + "/primary.wt"
	gitIn(t, "-C", primary, "worktree", "add", "-q", "--detach", worktree)
	l.fakeFF(`echo "repo: main already up to date"`)
	if done := l.start("reader", []string{"--kind", "claude", "--cwd", primary}); done.code != 0 {
		t.Fatal(done)
	}
	done := l.start("writer", []string{"--kind", "claude", "--cwd", worktree})
	realPrimary, _ := filepath.EvalSymlinks(primary)
	realWorktree, _ := filepath.EvalSymlinks(worktree)
	if !strings.Contains(done.stdout, "fresh main skipped ("+realPrimary+" is in use by lane reader)") ||
		strings.Contains(fileText(l.calls), "git-ff-default "+realWorktree) {
		t.Error(done)
	}
}

func TestARestartedHarnessGetsTheLaneNameBack(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-i", l.cwdArgs("claude"))
	state := map[string]any{}
	json.Unmarshal([]byte(fileText(l.state)), &state)
	for _, item := range anyList(state["panes"]) {
		if pane := item.(map[string]any); pane["label"] == "lane-i" {
			pane["unnamed"] = true
		}
	}
	writeJSONFile(t, l.state, state)
	l.lane([]string{"wait", "lane-i", "--timeout-min", "0.02"})
	for _, pane := range l.panes() {
		if _, ok := pane["unnamed"]; ok {
			t.Error("still unnamed")
		}
	}
	if !strings.Contains(fileText(l.calls), "herdr agent rename w1:p2 lane-i") || !strings.Contains(fileText(
		l.lanes()+"/lane-i/.meta/log"), "restored the agent name lane-i in pane w1:p2") {
		t.Error(fileText(l.calls))
	}
}

func TestNamesFollowHerdrRules(t *testing.T) {
	l := newLifecycle(t)
	if done := l.start("Bad Name", l.cwdArgs("pi")); done.code != 2 {
		t.Error(done)
	}
}
