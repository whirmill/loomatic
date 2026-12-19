package lane

// tools/mux/tests/lane/test_lane_sub_coordinator_tree.py, RexSubCoordinatorTests: records, env hygiene, refusals,
// status tree, cascade close, another root, cross-multiplexer drive and start, F4 and F5 on Rex.

import (
	"os"
	"strings"
	"testing"
	"time"
)

func (s *rexSub) startSubLane(name string) map[string]any {
	s.t.Helper()
	if done := s.lane([]string{"start", name, "--role", "coordinator", "--cwd", s.cwd, "--force"}, "FAKE_AGENT_MODE=idle"); done.code != 0 {
		s.t.Fatalf("start %s: %s", name, done)
	}
	return s.record(name)
}

func (s *rexSub) startChildIn(sub map[string]any, subEnv []string, name string) map[string]any {
	s.t.Helper()
	if done := s.inBlock(sub["pane_id"].(string), []string{"start", name, "--kind", "claude", "--cwd", s.cwd, "--force"},
		append([]string{"FAKE_AGENT_MODE=idle"}, subEnv...)...); done.code != 0 {
		s.t.Fatalf("start %s: %s", name, done)
	}
	return s.record(name)
}

func TestRexSubCoordinatorRecordsDepthEnvHygieneAndRefusals(t *testing.T) {
	s := newRexSub(t)
	sub := s.startSubLane("sub-a")
	if !sameAny([]any{sub["role"], sub["orchestrate"], sub["depth"], sub["parent"], sub["coordinator"], sub["backend"]},
		"coordinator", true, 1, nil, rexCaller, "rex") {
		t.Fatal(sub)
	}
	subEnv := rexSubEnv("sub-a", sub, "LOOMATIC_LANE_DEPTH=1", "LOOMATIC_LANE_ORCHESTRATE=1")
	child := s.startChildIn(sub, subEnv, "child-1")
	if !sameAny([]any{child["depth"], child["parent"], child["coordinator"], child["backend"]}, 2, "sub-a", sub["pane_id"], "rex") ||
		child["orchestrate"] == true {
		t.Fatal(child)
	}
	seen := s.agentEnv(child["pane_id"].(string))
	if seen["LOOMATIC_LANE"] != "child-1" || seen["LOOMATIC_LANE_GENERATION"] != child["generation"] ||
		seen["LOOMATIC_LANE_GENERATION"] == sub["generation"] {
		t.Fatalf("%v", seen)
	}
	var window []string
	for _, call := range s.calls() {
		if len(call) > 1 && call[0] == "window" && call[1] == "new" && contains(call, "child-1") {
			window = call
		}
	}
	if window == nil {
		t.Fatal("no window new for child-1")
	}
	for index, word := range window[:len(window)-1] {
		if word == "--env" && (window[index+1] == "LOOMATIC_LANE_DEPTH=1" || window[index+1] == "LOOMATIC_LANE_ORCHESTRATE=1") {
			t.Errorf("%v", window)
		}
	}
	third := s.inBlock(sub["pane_id"].(string), []string{"start", "sub-2", "--role", "coordinator", "--cwd", s.cwd, "--force"}, subEnv...)
	refusedOneLineRoot(t, third, "rex sub starting --role coordinator")
	if exists(s.lanes + "/sub-2/.meta/lane.json") {
		t.Error("sub-2 created")
	}
	childEnv := rexSubEnv("child-1", child, "LOOMATIC_LANE_DEPTH=1", "LOOMATIC_LANE_ORCHESTRATE=1")
	refusedOneLineRoot(t, s.inBlock(child["pane_id"].(string), []string{"start", "grand", "--kind", "claude", "--cwd", s.cwd, "--force"},
		childEnv...), "rex depth-2 lane start")
}

func TestRexStatusTreeCascadeCloseAndAnotherRoot(t *testing.T) {
	s := newRexSub(t)
	s.editState(func(state map[string]any) {
		state["blocks"].(map[string]any)[otherRexBlock] = map[string]any{"window_id": "window:99", "session": state["session"],
			"label": "root2"}
	})
	os.WriteFile(s.configHome+"/loomux/config.toml", []byte("backend = \"rex\"\n"), 0o644)
	subA, subB := s.startSubLane("sub-a"), s.startSubLane("sub-b")
	subAEnv, subBEnv := rexSubEnv("sub-a", subA), rexSubEnv("sub-b", subB)
	s.startChildIn(subA, subAEnv, "child-a")
	childB := s.startChildIn(subB, subBEnv, "child-b")
	rows := rowsByLane(t, s.lane([]string{"status", "--json"}).stdout)
	if keysOf(rows) != "child-a,child-b,sub-a,sub-b" || !sameAny([]any{rows["child-a"]["depth"], rows["child-a"]["parent"]}, 2, "sub-a") {
		t.Fatalf("%v", keysOf(rows))
	}
	if subRows := rowsByLane(t, s.inBlock(subA["pane_id"].(string), []string{"status", "--json"}, subAEnv...).stdout); keysOf(subRows) != "child-a,sub-a" {
		t.Fatalf("%v", keysOf(subRows))
	}
	if refused := refusedClean(t, s.lane([]string{"close", "sub-b"}), "rex plain close sub-b"); !strings.Contains(refused, "--cascade") {
		t.Fatal(refused)
	}
	os.WriteFile(s.log, nil, 0o644)
	if cascaded := s.lane([]string{"close", "sub-b", "--cascade"}); cascaded.code != 0 {
		t.Fatal(cascaded)
	}
	closed := s.blockCloses()
	if at, sub := indexOf(closed, childB["pane_id"].(string)), indexOf(closed, subB["pane_id"].(string)); at < 0 || sub < 0 || at > sub ||
		exists(s.lanes+"/child-b/.meta/lane.json") || exists(s.lanes+"/sub-b/.meta/lane.json") {
		t.Fatalf("%v", closed)
	}
	coordinators := []any{s.record("sub-a")["coordinator"], s.record("child-a")["coordinator"]}
	for _, target := range []string{"sub-a", "child-a"} {
		if sent := s.lane([]string{"send", target, "from root2", "--no-wait"}, "REX_BLOCK="+otherRexBlock); sent.code != 0 {
			t.Fatal(sent)
		}
	}
	if !sameAny([]any{s.record("sub-a")["coordinator"], s.record("child-a")["coordinator"]}, coordinators...) {
		t.Error("moved")
	}
}

func TestRexSubDriveNeverDetachesOrRedepthsChildAcrossBackends(t *testing.T) {
	s := newRexSub(t)
	herdrEnv := s.herdrBesideRex()
	sub := s.startSubLane("sub-a")
	subEnv := rexSubEnv("sub-a", sub)
	s.startChildIn(sub, subEnv, "child-1")
	cross := joined(herdrEnv, subEnv, []string{"LOOMUX_BACKEND=herdr", "HERDR_PANE_ID=w1:p1", "CLAUDE_CODE_SESSION_ID=own-session"})
	for _, argv := range [][]string{{"send", "child-1", "hi", "--no-wait"}, {"brief", "child-1", "--task", s.task, "--read-only"},
		{"put", "child-1", s.payload, "--name", "to.txt"}} {
		s.inBlock(sub["pane_id"].(string), argv, cross...)
		after := s.record("child-1")
		if !sameAny([]any{after["coordinator"], after["parent"], after["depth"]}, sub["pane_id"], "sub-a", 2) {
			t.Fatalf("rex sub %s under LOOMUX_BACKEND=herdr detached or re-depthed child-1: %v", argv[0], after)
		}
	}
	refusedClean(t, s.lane([]string{"close", "sub-a"}, herdrEnv...), "plain close sub-a must still refuse while child-1 lives")
}

func TestRexSubCrossMuxStartPinsCoordinatorAndSubtreeOwnership(t *testing.T) {
	s := newRexSub(t)
	herdrEnv := s.herdrBesideRex()
	sub := s.startSubLane("sub-a")
	subEnv := rexSubEnv("sub-a", sub)
	cross := joined(herdrEnv, subEnv, []string{"LOOMUX_BACKEND=herdr", "HERDR_PANE_ID=w1:p1", "CLAUDE_CODE_SESSION_ID=own-session"})
	for _, test := range []struct {
		name string
		env  []string
	}{{"child-herdr", cross}, {"child-herdr-nopane", append(append([]string{}, cross...), "HERDR_PANE_ID=", "CLAUDE_CODE_SESSION_ID=")}} {
		started := s.inBlock(sub["pane_id"].(string), []string{"start", test.name, "--kind", "claude", "--workspace", "w1", "--cwd", s.cwd,
			"--force"}, test.env...)
		record := s.record(test.name)
		if started.code != 0 || !sameAny([]any{record["coordinator"], record["parent"], record["depth"]}, sub["pane_id"], "sub-a", 2) {
			t.Fatalf("%s: %s %v", test.name, started, record)
		}
	}
	inSub := joined(herdrEnv, subEnv)
	if sent := s.inBlock(sub["pane_id"].(string), []string{"send", "child-herdr", "hi", "--no-wait"}, inSub...); sent.code != 0 {
		t.Fatal(sent)
	}
	status := s.inBlock(sub["pane_id"].(string), []string{"status", "--json"}, inSub...)
	rows := rowsByLane(t, status.stdout)
	if status.code != 0 || rows["sub-a"] == nil || rows["child-herdr"] == nil || rows["child-herdr-nopane"] == nil ||
		rows["child-herdr"]["parent"] != "sub-a" {
		t.Fatal(status)
	}
	if refused := refusedClean(t, s.lane([]string{"close", "sub-a"}, herdrEnv...), "plain close rex sub-a with live Herdr children"); !strings.Contains(refused, "--cascade") ||
		!exists(s.lanes+"/sub-a/.meta/lane.json") || !exists(s.lanes+"/child-herdr/.meta/lane.json") {
		t.Fatal(refused)
	}
	if cascaded := s.lane([]string{"close", "sub-a", "--cascade"}, herdrEnv...); cascaded.code != 0 {
		t.Fatal(cascaded)
	}
	for _, name := range []string{"sub-a", "child-herdr", "child-herdr-nopane"} {
		if exists(s.lanes + "/" + name + "/.meta/lane.json") {
			t.Error(name)
		}
	}
}

func TestRexInvalidLoomaticLaneCannotHideChildren(t *testing.T) {
	s := newRexSub(t)
	subA := s.startSubLane("sub_a")
	subAEnv := rexSubEnv("sub_a", subA)
	for _, test := range [][3]string{{"slash sanitizing to underscore", "hidden-1", "sub/a"},
		{"colon sanitizing to underscore", "hidden-2", "sub:a"}, {"space sanitizing to underscore", "hidden-3", "sub a"}} {
		done := s.inBlock(subA["pane_id"].(string), []string{"start", test[1], "--kind", "claude", "--cwd", s.cwd, "--force"},
			append(append([]string{"FAKE_AGENT_MODE=idle"}, subAEnv...), "LOOMATIC_LANE="+test[2])...)
		refusedOneLineRoot(t, done, "rex F4 "+test[0])
		if exists(s.lanes + "/" + test[1] + "/.meta/lane.json") {
			t.Errorf("rex invalid LOOMATIC_LANE created hidden child record %s", test[1])
		}
	}
	s.startChildIn(subA, subAEnv, "legit-child")
	rows := rowsByLane(t, s.lane([]string{"status", "--json"}).stdout)
	if rows["legit-child"] == nil || rows["legit-child"]["parent"] != "sub_a" {
		t.Fatalf("%v", keysOf(rows))
	}
	refusedClean(t, s.lane([]string{"close", "sub_a"}), "rex plain close sub_a with legit-child")
	if done := s.lane([]string{"close", "sub_a", "--cascade"}); done.code != 0 || exists(s.lanes+"/legit-child/.meta/lane.json") ||
		exists(s.lanes+"/sub_a/.meta/lane.json") {
		t.Error(done)
	}
}

func TestRexCloseOnDoneNeverOrphansLiveChildren(t *testing.T) {
	s := newRexSub(t)
	sub := s.startSubLane("sub-a")
	subEnv := rexSubEnv("sub-a", sub)
	child := s.startChildIn(sub, subEnv, "child-1")
	result := s.cwd + "/rex-sub-a-result.md"
	os.WriteFile(result, []byte("RESULT: done\n"), 0o644)
	os.WriteFile(s.log, nil, 0o644)
	s.nameResult("sub-a", result)
	waited := s.lane([]string{"wait", "sub-a", "--foreground", "--close-on-done"})
	subAlive, childAlive := exists(s.lanes+"/sub-a/.meta/lane.json"), exists(s.lanes+"/child-1/.meta/lane.json")
	text := waited.stdout + waited.stderr
	if childAlive && !subAlive {
		t.Fatalf("rex wait --close-on-done orphaned live child-1:\n%s", text)
	}
	closed := s.blockCloses()
	if subAlive {
		if !childAlive || contains(closed, sub["pane_id"].(string)) || !strings.Contains(text, "--close-on-done") || !strings.Contains(text, "child-1") {
			t.Fatal(text)
		}
	} else if indexOf(closed, child["pane_id"].(string)) >= indexOf(closed, sub["pane_id"].(string)) {
		t.Fatalf("%v", closed)
	}
	subB := s.startSubLane("sub-b")
	subBEnv := rexSubEnv("sub-b", subB)
	s.startChildIn(subB, subBEnv, "child-w")
	ready, release, out := s.tmp+"/child-w-ready", s.tmp+"/child-w-release", s.tmp+"/child-w-result.md"
	t.Cleanup(func() { os.WriteFile(release, nil, 0o644) })
	if done := s.inBlock(subB["pane_id"].(string), []string{"send", "child-w", "hold:" + ready + ":" + release + ":" + out + ":RESULT: done",
		"--no-wait"}, subBEnv...); done.code != 0 {
		t.Fatal(done)
	}
	if !waitUntil(10*time.Second, func() bool { return exists(ready) }) {
		t.Fatal("child-w did not enter working state")
	}
	resultB := s.cwd + "/rex-sub-b-result.md"
	s.nameResult("sub-b", resultB)
	sent := s.lane([]string{"send", "sub-b", "work:0.1:" + resultB + ":RESULT: done", "--foreground", "--close-on-done"})
	if !exists(s.lanes+"/child-w/.meta/lane.json") || !exists(s.lanes+"/sub-b/.meta/lane.json") {
		t.Errorf("rex send --close-on-done closed sub-b while working child-w was live:\n%s", sent)
	}
}
