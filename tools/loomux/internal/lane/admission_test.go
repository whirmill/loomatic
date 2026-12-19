package lane

// tools/mux/tests/lane/test_lane_start_admission.py, part 1 (HerdrAdmissionTests): the cap on Herdr counts live
// lanes only (forwarded and cross-backend ones included), never their coordinators.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/loomux/internal/fakecli"
	"github.com/whirmill/loomatic/tools/loomux/internal/pyjson"
)

type admission struct{ *lifecycle }

func newAdmission(t *testing.T) *admission {
	l := newLifecycle(t)
	os.MkdirAll(l.base+"/config", 0o755)
	l.fixed = append(l.fixed, "XDG_CONFIG_HOME="+l.base+"/config")
	return &admission{l}
}

func (a *admission) startArgs(name string, flags ...string) []string {
	return append([]string{"start", name, "--kind", "claude", "--cwd", a.cwd}, flags...)
}

func (a *admission) addPane(pane map[string]any) {
	state := map[string]any{}
	json.Unmarshal([]byte(fileText(a.state)), &state)
	state["panes"] = append(state["panes"].([]any), pane)
	writeJSONFile(a.t, a.state, state)
}

func (a *admission) writeRecord(name string, record map[string]any) {
	os.MkdirAll(a.lanes()+"/"+name+"/.meta", 0o755)
	writeJSONFile(a.t, a.lanes()+"/"+name+"/.meta/lane.json", record)
}

// writeForwarded is the start record of a lane another machine forwarded here (#220).
func (a *admission) writeForwarded(name, pane string) {
	a.writeRecord(name, map[string]any{"pane_id": pane, "tab_id": "w9:t50", "workspace_id": "w9", "kind": "claude", "cwd": a.cwd,
		"coordinator": "w1:p88", "coordinator_machine": "other-box", "allow": []any{}, "started": nowSeconds(), "generation": "gen-" + name})
}

func (a *admission) entries() []string {
	found, _ := filepath.Glob(a.lanes() + "/.admission/*.json")
	return found
}

// concurrency is install_concurrency_wrappers on Herdr: the barrier before `claude auth status`, the flock (and the
// delay and gates) around the fake Herdr.
func (a *admission) concurrency() {
	os.Rename(a.bin+"/claude", a.bin+"/claude-real")
	writeScript(a.t, a.bin+"/claude", fakeWrapper("claude-barrier"))
	writeScript(a.t, a.bin+"/herdr", fakeWrapper("herdr-locked"))
	a.fixed = append(a.fixed, "FAKE_CLAUDE_REAL="+a.bin+"/claude-real")
}

// laneCountText is assert_lane_count_text: the lane count shown, and no coordinator or mirror count.
func laneCountText(t *testing.T, text string, lanes int) {
	t.Helper()
	pattern := regexp.MustCompile(fmt.Sprintf(`(?:lanes on this machine: %d |live: %d lane\(s\))`, lanes, lanes))
	text = regexp.MustCompile(`\S*/Test\S*`).ReplaceAllString(text, "<tmp>") // Go's temporary paths name the test
	if !pattern.MatchString(text) || strings.Contains(strings.ToLower(text), "coordinator") || strings.Contains(strings.ToLower(text), "mirror") {
		t.Errorf("lane count %d not shown alone:\n%s", lanes, text)
	}
}

// laneCountJSON is assert_lane_count_json: `lane-heavy status --json`'s live object is the lane count alone.
func laneCountJSON(t *testing.T, text string, lanes int) {
	t.Helper()
	report := map[string]any{}
	json.Unmarshal([]byte(text), &report)
	if live, _ := report["live"].(map[string]any); len(live) != 1 || live["lanes"] != float64(lanes) {
		t.Errorf("live %v, want {lanes: %d}", report["live"], lanes)
	}
}

func (a *admission) heavyStatus(extra ...string) laneRun {
	return runProgram(a.t, a.bin+"/lane-heavy", []string{"status", "--json"}, a.env(extra...))
}

func TestTheCountIsLiveLanesOnlyNeverTheirCoordinators(t *testing.T) {
	a := newAdmission(t)
	first := a.lane(a.startArgs("lane-1"), "FAKE_BUDGET=1")
	if first.code != 0 {
		t.Fatal(first)
	}
	laneCountText(t, first.stdout, 0)
	a.addPane(map[string]any{"pane_id": "w1:p99", "tab_id": "w1:t99", "workspace_id": "w1", "label": "coordinator-2",
		"agent_session": map[string]any{"value": "coord-2-session"}})
	coord2 := a.lane(a.startArgs("lane-c2", "--share-cwd"), "FAKE_BUDGET=2", "CLAUDE_CODE_SESSION_ID=coord-2-session")
	if coord2.code != 0 {
		t.Fatal(coord2)
	}
	laneCountText(t, coord2.stdout, 1)
	a.addPane(map[string]any{"pane_id": "w1:p60", "tab_id": "w1:t60", "workspace_id": "w1", "label": "orphan-1", "agent": "orphan-1", "status": "idle"})
	a.writeRecord("orphan-1", map[string]any{"pane_id": "w1:p60", "tab_id": "w1:t60", "workspace_id": "w1", "kind": "claude", "cwd": a.cwd,
		"coordinator": "w1:p404", "coordinator_workspace": "w1", "allow": []any{}, "started": nowSeconds(), "generation": "gen-orphan"})
	a.addPane(map[string]any{"pane_id": "w1:p88", "tab_id": "w1:t88", "workspace_id": "w1", "label": "idle-coord",
		"agent_session": map[string]any{"value": "idle-coord-session"}})
	a.writeRecord("stale-1", map[string]any{"pane_id": "w1:p505", "tab_id": "w1:t505", "workspace_id": "w1", "kind": "claude", "cwd": a.cwd,
		"coordinator": "w1:p88", "coordinator_workspace": "w1", "allow": []any{}, "started": nowSeconds(), "generation": "gen-stale"})
	atThree := a.lane(a.startArgs("lane-at3", "--share-cwd"), "FAKE_BUDGET=3")
	if atThree.code != 1 || !strings.Contains(atThree.stderr, "this machine is at its lane cap: 3 lane(s) reach the cap of 3") ||
		!strings.Contains(atThree.stderr, "--force") || exists(a.lanes()+"/lane-at3/.meta/lane.json") {
		t.Fatal(atThree)
	}
	atFour := a.lane(a.startArgs("lane-at4", "--share-cwd"), "FAKE_BUDGET=4")
	if atFour.code != 0 {
		t.Fatal(atFour)
	}
	laneCountText(t, atFour.stdout, 3)
}

func TestForwardedLanesLiveVsStaleCountAsLanesNeverTheirCoordinator(t *testing.T) {
	a := newAdmission(t)
	if done := a.lane(a.startArgs("lane-1"), "FAKE_BUDGET=5"); done.code != 0 {
		t.Fatal(done)
	}
	a.addPane(map[string]any{"pane_id": "w1:p50", "tab_id": "w1:t50", "workspace_id": "w1", "label": "fwd-live", "agent": "fwd-live", "status": "idle"})
	a.addPane(map[string]any{"pane_id": "w1:p88", "tab_id": "w1:t88", "workspace_id": "w1", "label": "same-id-here"})
	a.writeForwarded("fwd-live", "w1:p50")
	a.writeForwarded("fwd-stale", "w1:p51")
	refused := a.lane(a.startArgs("lane-2", "--share-cwd"), "FAKE_BUDGET=2")
	if refused.code != 1 || !strings.Contains(refused.stderr, "2 lane(s) reach the cap of 2") || exists(a.lanes()+"/lane-2/.meta/lane.json") {
		t.Fatal(refused)
	}
	admitted := a.lane(a.startArgs("lane-ok", "--share-cwd"), "FAKE_BUDGET=3")
	if admitted.code != 0 {
		t.Fatal(admitted)
	}
	laneCountText(t, admitted.stdout, 2)
}

func TestHerdrCountsCrossBackendRexLanes(t *testing.T) {
	a := newAdmission(t)
	if err := fakecli.Install(a.bin, "rex"); err != nil {
		t.Fatal(err)
	}
	rexState, rexLog := a.base+"/rex-state.json", a.base+"/rex-calls.jsonl"
	os.WriteFile(rexLog, nil, 0o644)
	writeJSONFile(t, rexState, map[string]any{"session": rexSession, "serial": 0, "windows": []any{}, "pids": []any{}, "dir": a.base, "log": rexLog,
		"blocks": map[string]any{rexCaller: map[string]any{"window_id": "window:00", "session": rexSession, "label": "rex-coord"},
			"block:01-lane": map[string]any{"window_id": "window:01", "session": rexSession, "label": "rex-l1"},
			"block:02-mir":  map[string]any{"window_id": "window:02", "session": rexSession, "label": "rex-m1"}}})
	now := nowSeconds()
	a.writeRecord("rex-l1", map[string]any{"pane_id": "block:01-lane", "tab_id": "window:01", "workspace_id": rexSession, "kind": "claude", "cwd": a.cwd,
		"coordinator": rexCaller, "backend": "rex", "allow": []any{}, "started": now, "generation": "gen-rexl1"})
	a.writeRecord("rex-m1", map[string]any{"pane_id": "block:02-mir", "tab_id": "window:02", "workspace_id": rexSession, "kind": "claude", "cwd": a.cwd,
		"coordinator": "block:99-remote", "coordinator_machine": "other-box", "backend": "rex", "allow": []any{}, "started": now, "generation": "gen-rexm1"})
	rexEnv := []string{"FAKE_REX_STATE=" + rexState, "LANE_REX=" + a.bin + "/rex"}
	refused := a.lane(a.startArgs("herdr-new"), append(rexEnv, "FAKE_BUDGET=2")...)
	if refused.code != 1 || !strings.Contains(refused.stderr, "2 lane(s) reach the cap of 2") {
		t.Fatal(refused)
	}
	admitted := a.lane(a.startArgs("herdr-new"), append(rexEnv, "FAKE_BUDGET=3")...)
	if admitted.code != 0 {
		t.Fatal(admitted)
	}
	laneCountText(t, admitted.stdout, 2)
}

func TestAForcedStartRowRecordsForcedAndItsCaller(t *testing.T) {
	a := newAdmission(t)
	if done := a.lane(a.startArgs("lane-1"), "FAKE_BUDGET=5"); done.code != 0 {
		t.Fatal(done)
	}
	if within := a.lane(a.startArgs("lane-within", "--share-cwd"), "FAKE_BUDGET=5"); within.code != 0 {
		t.Fatal(within)
	}
	forced := a.lane(a.startArgs("lane-force", "--share-cwd", "--force"), "FAKE_BUDGET=2")
	if forced.code != 0 || !strings.Contains(forced.stdout, "at the cap, started with --force") {
		t.Fatal(forced)
	}
	startRow := func(lane string) map[string]any {
		var found []map[string]any
		for _, row := range usageRowsOf(a.lanes(), lane) {
			if row.Value("ev") == "start" {
				decoded := map[string]any{}
				json.Unmarshal([]byte(pyjson.Dump(row)), &decoded)
				found = append(found, decoded)
			}
		}
		if len(found) != 1 {
			t.Fatal(lane, found)
		}
		return found[0]
	}
	if plain := startRow("lane-within"); plain["forced"] != nil {
		t.Error(plain)
	}
	if row := startRow("lane-force"); row["forced"] != true || row["caller"] != "w1:p1" {
		t.Error(row)
	}
}

func (a *admission) seedRexRecords(lanes, forwarded int) {
	now := nowSeconds()
	for index := 1; index <= lanes; index++ {
		a.writeRecord(fmt.Sprintf("rex-l%d", index), map[string]any{"pane_id": fmt.Sprintf("block:lane-%02d", index), "tab_id": fmt.Sprintf("window:%02d", index),
			"workspace_id": rexSession, "kind": "claude", "cwd": a.cwd, "coordinator": fmt.Sprintf("block:coord-%02d", index), "backend": "rex",
			"allow": []any{}, "started": now, "generation": fmt.Sprintf("gen-rl%d", index)})
	}
	for index := 1; index <= forwarded; index++ {
		a.writeRecord(fmt.Sprintf("rex-m%d", index), map[string]any{"pane_id": fmt.Sprintf("block:mir-%02d", index), "tab_id": fmt.Sprintf("window:m%02d", index),
			"workspace_id": rexSession, "kind": "claude", "cwd": a.cwd, "coordinator": "block:remote-coord", "coordinator_machine": "other-box",
			"backend": "rex", "allow": []any{}, "started": now, "generation": fmt.Sprintf("gen-rm%d", index)})
	}
}

func lineCount(path string) int {
	text := strings.TrimSpace(fileText(path))
	if text == "" {
		return 0
	}
	return len(strings.Split(text, "\n"))
}

func TestRexDownOrMissingShortCircuitsAdmissionProbes(t *testing.T) {
	a := newAdmission(t)
	a.seedRexRecords(4, 2)
	down := a.base + "/rex-down"
	writeScript(t, down, fakeWrapper("rex-down"))
	calls := a.base + "/rex-down-calls.jsonl"
	os.WriteFile(calls, nil, 0o644)
	downEnv := []string{"LANE_REX=" + down, "FAKE_REX_CALLS=" + calls}
	heavyRun := a.heavyStatus(downEnv...)
	if heavyRun.code != 0 {
		t.Fatal(heavyRun)
	}
	laneCountJSON(t, heavyRun.stdout, 0)
	if n := lineCount(calls); n > 1 {
		t.Fatalf("%d failing rex calls: %s", n, fileText(calls))
	}
	os.WriteFile(calls, nil, 0o644)
	started := a.lane(a.startArgs("herdr-down"), append(downEnv, "FAKE_BUDGET=5")...)
	if started.code != 0 || !strings.Contains(started.stdout, "not asked: rex (failed, its lanes counted as gone)") || lineCount(calls) > 1 {
		t.Fatal(started, fileText(calls))
	}
	missingHeavy := a.heavyStatus()
	if missingHeavy.code != 0 {
		t.Fatal(missingHeavy)
	}
	laneCountJSON(t, missingHeavy.stdout, 1)
	if t.Failed() {
		t.Log(missingHeavy, a.lane([]string{"status", "--all"}))
	}
	missing := a.lane(a.startArgs("herdr-missing", "--share-cwd"), "FAKE_BUDGET=5")
	if missing.code != 0 || !strings.Contains(missing.stdout, "not asked: rex (failed, its lanes counted as gone)") {
		t.Error(missing)
	}
}

func TestTheStartsOwnMultiplexerDownInAdmissionIsAskedAgainForItsOneWriterCheck(t *testing.T) {
	a := newAdmission(t)
	if first := a.lane(a.startArgs("lane-1"), "FAKE_BUDGET=5"); first.code != 0 {
		t.Fatal(first)
	}
	a.wrapHerdr("if [ \"$1 $2\" = \"pane list\" ] && [ -n \"$FAKE_FAIL_ONCE\" ] && [ -e \"$FAKE_FAIL_ONCE\" ]; then\n" +
		"  rm -f \"$FAKE_FAIL_ONCE\"; echo '{\"error\": {\"code\": \"server_unreachable\"}}'; exit 1\nfi\n")
	writeScript(t, a.base+"/arming-heavy", fakeWrapper("heavy-arming"))
	a.constants["mux_lane.api.HEAVY_BIN"] = a.base + "/arming-heavy"
	flag := a.base + "/fail-once"
	second := a.lane(a.startArgs("lane-2"), "FAKE_BUDGET=5", "FAKE_FAIL_ONCE="+flag)
	if second.code != 0 || !exists(flag+".armed") || exists(flag) ||
		!strings.Contains(second.stdout, "warning: lane lane-1 already works in "+a.realCwd()+": one writer per worktree") {
		t.Error(second)
	}
}
