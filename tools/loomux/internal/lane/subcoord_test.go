package lane

// tools/mux/tests/lane/test_lane_sub_coordinator.py: sub-coordinators (coordinator lanes, #159 D3) on Herdr: the
// grant, LANE_MAX_DEPTH, the status tree, close --cascade and question escalation.

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

const deeper = "LANE_MAX_DEPTH=2"

// startSubChild starts coordinator lane name from inside coordinator lane parentEnv, its pane bound to this process.
func (s *herdrSub) startSubChild(parentEnv []string, name string, env ...string) (map[string]any, []string) {
	s.t.Helper()
	done := s.start(name, []string{"--role", "coordinator", "--cwd", s.cwd, "--force"}, append(parentEnv, env...)...)
	if done.code != 0 {
		s.t.Fatalf("start coordinator child %s failed:\n%s", name, done)
	}
	record := s.record(name)
	setPanePid(s.t, s.panePids, record["pane_id"].(string), os.Getpid())
	return record, laneEnv(name, record)
}

func (s *herdrSub) statusRows(env ...string) map[string]map[string]any {
	s.t.Helper()
	done := s.lane([]string{"status", "--json"}, env...)
	if done.code != 0 {
		s.t.Fatal(done)
	}
	rows := map[string]map[string]any{}
	for _, row := range jsonRows(s.t, done.stdout) {
		rows[row["lane"].(string)] = row
	}
	return rows
}

func (s *herdrSub) refusedNothingCreated(done laneRun, name, context string) string {
	s.t.Helper()
	line := refusedOneLineRoot(s.t, done, context)
	if len(s.callsOf("tab create")) != 0 || exists(s.lanesDir+"/"+name+"/.meta/lane.json") {
		s.t.Errorf("%s: something was created", context)
	}
	return line
}

func keysOf(rows map[string]map[string]any) string {
	var names []string
	for name := range rows {
		names = append(names, name)
	}
	return strings.Join(sortedCopy(names), ",")
}

func sortedCopy(items []string) []string {
	out := append([]string{}, items...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

func TestCoordinatorLaneStartsAndDrivesALaneAndStatusShowsTheStarter(t *testing.T) {
	s := newHerdrSub(t)
	if plain := s.start("plain-1", []string{"--kind", "claude", "--cwd", s.cwd, "--force"}); plain.code != 0 {
		t.Fatal(plain)
	}
	if record := s.record("plain-1"); !sameAny([]any{record["depth"], record["parent"], record["orchestrate"]}, 1, nil, nil) {
		t.Fatal(record)
	}
	sub, subEnv := s.startSub("sub-a", nil)
	if !sameAny([]any{sub["role"], sub["orchestrate"], sub["depth"], sub["parent"], sub["coordinator"]}, "coordinator", true, 1, nil, "w1:p1") {
		t.Fatal(sub)
	}
	child, _ := s.startChild(subEnv, "child-1", nil)
	if !sameAny([]any{child["depth"], child["parent"], child["coordinator"], child["orchestrate"]}, 2, "sub-a", sub["pane_id"], nil) {
		t.Fatal(child)
	}
	result := s.cwd + "/child1-result.md"
	os.WriteFile(result, []byte("RESULT: done\n"), 0o644)
	s.nameResult("child-1", result)
	if sent := s.lane([]string{"send", "child-1", "work", "--no-wait"}, subEnv...); sent.code != 0 {
		t.Fatal(sent)
	}
	os.WriteFile(result, []byte("done now\nRESULT: done\n"), 0o644)
	future := time.Now().Add(5 * time.Second)
	os.Chtimes(result, future, future)
	if waited := s.lane([]string{"wait", "child-1", "--foreground"}, subEnv...); waited.code != 0 {
		t.Fatal(waited)
	}
	rows := s.statusRows()
	if rows["sub-a"]["coordinator"] != "w1:p1" || rows["child-1"]["coordinator"] != sub["pane_id"] || rows["child-1"]["parent"] != "sub-a" ||
		!strings.Contains(s.lane([]string{"status"}).stdout, "  parent: sub-a (depth 2)") {
		t.Fatalf("%v", rows)
	}
	otherRoot := []string{"CLAUDE_CODE_SESSION_ID=" + otherHerdrSession, "HERDR_PANE_ID=" + otherHerdrPane}
	_, otherEnv := s.startSub("other-sub", nil, otherRoot...)
	s.startChild(otherEnv, "other-child", nil)
	rows = s.statusRows()
	every := map[string]bool{}
	for _, row := range jsonRows(t, s.lane([]string{"status", "--all", "--json"}).stdout) {
		every[row["lane"].(string)] = true
	}
	if rows["other-sub"] != nil || rows["other-child"] != nil || !every["other-sub"] || !every["other-child"] {
		t.Fatalf("%v %v", keysOf(rows), every)
	}
	if closed := s.lane([]string{"close", "child-1"}, subEnv...); closed.code != 0 || exists(s.lanesDir+"/child-1/.meta/lane.json") {
		t.Error(closed)
	}
}

func TestALaneWithoutTheCoordinatorRoleStartsNoneWithNothingCreated(t *testing.T) {
	s := newHerdrSub(t)
	if plain := s.start("plain-1", []string{"--kind", "claude", "--cwd", s.cwd, "--force"}); plain.code != 0 {
		t.Fatal(plain)
	}
	_, subEnv := s.startSub("sub-a", nil)
	child, childEnv := s.startChild(subEnv, "child-1", nil)
	for _, record := range []map[string]any{s.record("plain-1"), child} {
		setPanePid(t, s.panePids, record["pane_id"].(string), os.Getpid())
	}
	os.Remove(s.calls)
	for _, test := range []struct {
		label string
		env   []string
	}{{"root's plain lane", laneEnv("plain-1", s.record("plain-1"))}, {"sub's plain lane", childEnv},
		{"sub's plain lane, raised limit", append(append([]string{}, childEnv...), deeper)}} {
		done := s.start("nope", []string{"--kind", "claude", "--cwd", s.cwd, "--force"}, test.env...)
		s.refusedNothingCreated(done, "nope", test.label)
	}
}

func TestALaneOfEveryHarnessWithoutTheRoleStartsNone(t *testing.T) {
	s := newHerdrSub(t)
	starts := map[string][]string{"claude": nil, "codex": nil, "agy": {"--model", "gemini-3.8-flash-high"},
		"pi": {"--model", "openai-codex/gpt-6.1-sol"}}
	kinds := []string{"claude", "codex", "agy", "pi"}
	for _, kind := range kinds {
		if started := s.start("plain-"+kind, append([]string{"--kind", kind, "--cwd", s.cwd, "--force"}, starts[kind]...)); started.code != 0 ||
			s.record("plain-" + kind)["kind"] != kind {
			t.Fatal(kind, started)
		}
	}
	os.Remove(s.calls)
	for _, kind := range kinds {
		done := s.start("nope-"+kind, []string{"--kind", "claude", "--cwd", s.cwd, "--force"}, laneEnv("plain-"+kind, s.record("plain-"+kind))...)
		s.refusedNothingCreated(done, "nope-"+kind, "a plain "+kind+" lane")
	}
}

func TestLaneMaxDepthBoundsTheStartDefaultOneLevelBelowTheRoot(t *testing.T) {
	s := newHerdrSub(t)
	_, subEnv := s.startSub("sub-a", nil)
	os.Remove(s.calls)
	refused := s.start("sub-b", []string{"--role", "coordinator", "--cwd", s.cwd, "--force"}, subEnv...)
	if line := s.refusedNothingCreated(refused, "sub-b", "default depth"); !strings.Contains(line, "LANE_MAX_DEPTH=1") {
		t.Error(line)
	}
	subB, subBEnv := s.startSubChild(subEnv, "sub-b", deeper)
	if !sameAny([]any{subB["depth"], subB["parent"], subB["orchestrate"], subB["role"]}, 2, "sub-a", true, "coordinator") {
		t.Fatal(subB)
	}
	os.Remove(s.calls)
	refused = s.start("grand-1", []string{"--kind", "claude", "--cwd", s.cwd, "--force"}, subBEnv...)
	if line := s.refusedNothingCreated(refused, "grand-1", "depth 2 at default"); !strings.Contains(line, "depth 2") {
		t.Error(line)
	}
	grand, _ := s.startChild(subBEnv, "grand-1", nil, deeper)
	if !sameAny([]any{grand["depth"], grand["parent"], grand["coordinator"]}, 3, "sub-b", subB["pane_id"]) {
		t.Fatal(grand)
	}
	os.Remove(s.calls)
	refused = s.start("sub-c", []string{"--role", "coordinator", "--cwd", s.cwd, "--force"}, append(append([]string{}, subBEnv...), deeper)...)
	s.refusedNothingCreated(refused, "sub-c", "coordinator at depth 3")
	for _, value := range []string{"0", "-1", "two"} {
		done := s.start("sub-z", []string{"--role", "coordinator", "--cwd", s.cwd, "--force"}, "LANE_MAX_DEPTH="+value)
		if done.code == 0 || !strings.Contains(done.stdout+done.stderr, "LANE_MAX_DEPTH") || exists(s.lanesDir+"/sub-z/.meta/lane.json") {
			t.Errorf("%s: %s", value, done)
		}
	}
}

func TestRaisedLimitSubtreeShowsInTheTreeAndClosesByCascade(t *testing.T) {
	s := newHerdrSub(t)
	subA, subEnv := s.startSub("sub-a", nil)
	s.startChild(subEnv, "child-a1", nil)
	subB, subBEnv := s.startSubChild(subEnv, "sub-b", deeper)
	grand, grandEnv := s.startChild(subBEnv, "grand-1", nil, deeper)
	s.startChild(subBEnv, "grand-2", nil, deeper)
	subtree := "child-a1,grand-1,grand-2,sub-a,sub-b"
	rows := s.statusRows()
	if keysOf(rows) != subtree || !sameAny([]any{rows["grand-1"]["depth"], rows["grand-1"]["parent"]}, 3, "sub-b") {
		t.Fatalf("%v", keysOf(rows))
	}
	text := s.lane([]string{"status"}).stdout
	if !(strings.Index(text, "sub-a ") < strings.Index(text, "sub-b ") && strings.Index(text, "sub-b ") < strings.Index(text, "grand-1 ")) ||
		!strings.Contains(text, "  parent: sub-b (depth 3)") {
		t.Fatal(text)
	}
	if keysOf(s.statusRows(subEnv...)) != subtree || keysOf(s.statusRows(subBEnv...)) != "grand-1,grand-2,sub-b" ||
		keysOf(s.statusRows(grandEnv...)) != "grand-1" {
		t.Fatal("the tree per caller")
	}
	if ancestor := s.lane([]string{"close", "grand-2"}); ancestor.code != 0 {
		t.Fatal(ancestor)
	}
	if refused := refusedClean(t, s.lane([]string{"close", "sub-a"}), "close sub-a with live lanes"); !strings.Contains(refused, "--cascade") {
		t.Fatal(refused)
	}
	os.Remove(s.calls)
	if cascaded := s.lane([]string{"close", "sub-a", "--cascade"}); cascaded.code != 0 {
		t.Fatal(cascaded)
	}
	closes := s.callsOf("pane close")
	last := -1
	for _, record := range []map[string]any{grand, subB, subA} {
		at := indexOf(closes, "herdr pane close "+record["pane_id"].(string))
		if at < 0 || at < last {
			t.Fatalf("%v", closes)
		}
		last = at
	}
	for _, name := range strings.Split(subtree, ",") {
		if exists(s.lanesDir + "/" + name + "/.meta/lane.json") {
			t.Error(name)
		}
	}
}

func TestCascadeLeavesACoordinatorOpenWhileALaneWorks(t *testing.T) {
	s := newHerdrSub(t)
	sub, subEnv := s.startSub("sub-a", nil)
	child, _ := s.startChild(subEnv, "child-1", nil)
	s.setStatus("child-1", "working")
	partial := s.lane([]string{"close", "sub-a", "--cascade"})
	if partial.code == 0 || !strings.Contains(partial.stdout+partial.stderr, "child-1") || !exists(s.lanesDir+"/child-1/.meta/lane.json") ||
		!exists(s.lanesDir+"/sub-a/.meta/lane.json") {
		t.Fatal(partial)
	}
	s.setStatus("child-1", "idle")
	os.Remove(s.calls)
	if cascaded := s.lane([]string{"close", "sub-a", "--cascade"}); cascaded.code != 0 {
		t.Fatal(cascaded)
	}
	closes := s.callsOf("pane close")
	if indexOf(closes, "herdr pane close "+child["pane_id"].(string)) >= indexOf(closes, "herdr pane close "+sub["pane_id"].(string)) {
		t.Fatalf("%v", closes)
	}
	forcedRecord, forcedEnv := s.startSub("sub-f", nil)
	working, _ := s.startChild(forcedEnv, "child-f", nil)
	s.setStatus("child-f", "working")
	refused := s.lane([]string{"close", "sub-f", "--cascade"})
	if refused.code == 0 || !strings.Contains(refused.stdout, "child-f: still working") || !strings.Contains(refused.stdout, "--force") ||
		!exists(s.lanesDir+"/sub-f/.meta/lane.json") {
		t.Fatal(refused)
	}
	os.Remove(s.calls)
	forced := s.lane([]string{"close", "sub-f", "--cascade", "--force"})
	closes = s.callsOf("pane close")
	rows := usageRowsOf(s.lanesDir, "child-f")
	last := rows[len(rows)-1]
	if forced.code != 0 || !strings.Contains(forced.stdout, "child-f: pane") || exists(s.lanesDir+"/child-f/.meta/lane.json") ||
		exists(s.lanesDir+"/sub-f/.meta/lane.json") || indexOf(closes, "herdr pane close "+working["pane_id"].(string)) >=
		indexOf(closes, "herdr pane close "+forcedRecord["pane_id"].(string)) || last.Value("ev") != "close" || last.Value("forced") != true {
		t.Errorf("%s %v", forced, closes)
	}
}

func TestALanesQuestionWakesItsCoordinatorLaneAtEachLevel(t *testing.T) {
	s := newHerdrSub(t)
	s.constants["mux_lane.config.WATCH_POLL_S"] = 0.2 // the Herdr watch's poll judges the question: a short one
	_, subEnv := s.startSub("sub-a", nil)
	_, subBEnv := s.startSubChild(subEnv, "sub-b", deeper)
	_, grandEnv := s.startChild(subBEnv, "grand-1", nil, deeper)
	for _, test := range []struct {
		parentEnv []string
		lane      string
		laneEnv   []string
		question  string
	}{{subBEnv, "grand-1", grandEnv, "which base, grand?"}, {subEnv, "sub-b", subBEnv, "which base, sub-b?"}} {
		watch := s.spawn([]string{"watch", test.lane, "--foreground", "--timeout-min", "0.5"}, test.parentEnv...)
		deadline := time.Now().Add(15 * time.Second)
		for !exists(watchMarkerPath(s.lanesDir, test.lane)) && watch.running() {
			if time.Now().After(deadline) {
				t.Fatalf("the watch on %s never armed", test.lane)
			}
			time.Sleep(30 * time.Millisecond) // sleep poll: until the watch armed
		}
		if asked := s.lane([]string{"checkpoint", "--kind", "question", test.question}, test.laneEnv...); asked.code != 0 {
			t.Fatal(asked)
		}
		done := watch.wait(t, 40*time.Second)
		if !strings.Contains(done.stdout+done.stderr, test.question) || strings.Contains(done.stdout+done.stderr, "timed out") {
			t.Errorf("%s: %s", test.lane, done)
		}
	}
}

var _ = fmt.Sprint
