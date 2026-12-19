package lane

// tools/mux/tests/lane/test_lane_sub_coordinator_tree.py, HerdrSubCoordinatorTests: depth-2 refusals, env hygiene,
// another root, cross-multiplexer starts, close-on-done, status warnings, admission.

import (
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

func joined(groups ...[]string) []string {
	var out []string
	for _, group := range groups {
		out = append(out, group...)
	}
	return out
}

func rowsByLane(t *testing.T, text string) map[string]map[string]any {
	rows := map[string]map[string]any{}
	for _, row := range jsonRows(t, text) {
		rows[row["lane"].(string)] = row
	}
	return rows
}

// untilIdle waits until status (a `status --json` run) shows lane idle: a lane sent a prompt works ~200 ms in the
// fake agent, and a close --cascade right after refuses it as still working on a slow or busy machine (CI's runner).
func untilIdle(t *testing.T, lane string, status func() laneRun) {
	t.Helper()
	var last laneRun
	if !waitUntil(20*time.Second, func() bool {
		last = status()
		return last.code == 0 && rowsByLane(t, last.stdout)[lane]["state"] == "idle"
	}) {
		t.Fatalf("%s never idle: %v", lane, last)
	}
}

func TestThirdLevelAndDepth2OrchestrationRefusedFailClosed(t *testing.T) {
	s := newHerdrSub(t)
	_, subEnv := s.startSub("sub-a", nil)
	child, childEnv := s.startChild(subEnv, "child-1", nil)
	os.Remove(s.calls)
	third := s.start("sub-nested", []string{"--role", "coordinator", "--cwd", s.cwd, "--force"}, subEnv...)
	refusedOneLineRoot(t, third, "sub starting --role coordinator")
	if len(s.callsOf("tab create")) != 0 || exists(s.lanesDir+"/sub-nested/.meta/lane.json") {
		t.Fatal("created")
	}
	refusedOneLineRoot(t, s.start("grand", []string{"--kind", "claude", "--cwd", s.cwd, "--force"}, childEnv...), "depth-2 start")
	if len(s.callsOf("tab create")) != 0 || exists(s.lanesDir+"/grand/.meta/lane.json") {
		t.Fatal("created")
	}
	for _, argv := range [][]string{{"send", "sub-a", "hi", "--no-wait"}, {"brief", "sub-a", "--task", s.task, "--read-only"},
		{"put", "sub-a", s.payload}} {
		if done := s.lane(argv, childEnv...); done.code != 0 {
			t.Fatalf("depth-2 %s: %s", argv[0], done)
		}
	}
	if len(s.callsOf("tab create")) != 0 || len(s.callsOf("pane close")) != 0 || !exists(s.lanesDir+"/sub-a/.meta/lane.json") {
		t.Fatal("moved")
	}
	stripped := []string{"CLAUDE_CODE_SESSION_ID=", "HERDR_PANE_ID=" + child["pane_id"].(string)}
	refusedOneLineRoot(t, s.start("grand2", []string{"--kind", "claude", "--cwd", s.cwd, "--force"}, stripped...),
		"depth-2 stripped env start")
}

func TestInheritedEnvCannotForgeDepthOrLeakGrantIntoChild(t *testing.T) {
	s := newHerdrSub(t)
	sub, subEnv := s.startSub("sub-a", nil)
	child, childEnv := s.startChild(append(append([]string{}, subEnv...), "LOOMATIC_LANE_DEPTH=1", "LOOMATIC_LANE_ORCHESTRATE=1"),
		"child-1", nil)
	var pane map[string]any
	for _, item := range s.panes() {
		if item["pane_id"] == child["pane_id"] {
			pane = item
		}
	}
	export, _, _ := strings.Cut(stringsOf(pane["typed"])[0], ";")
	if pane["env"].(map[string]any)["LOOMATIC_LANE"] != "child-1" || !strings.Contains(export, "LOOMATIC_LANE=child-1") ||
		!strings.Contains(export, "LOOMATIC_LANE_GENERATION="+child["generation"].(string)) ||
		strings.Contains(export, "LOOMATIC_LANE=sub-a") || strings.Contains(export, "LOOMATIC_LANE_GENERATION="+sub["generation"].(string)) ||
		strings.Contains(export, "LOOMATIC_LANE_DEPTH=1") || strings.Contains(export, "LOOMATIC_LANE_ORCHESTRATE") {
		t.Fatalf("%q", export)
	}
	forged := append(append([]string{}, childEnv...), "LOOMATIC_LANE_DEPTH=1", "LOOMATIC_LANE_ORCHESTRATE=1")
	refusedOneLineRoot(t, s.start("forged-1", []string{"--kind", "claude", "--cwd", s.cwd, "--force"}, forged...),
		"child forging LOOMATIC_LANE_DEPTH=1")
	if exists(s.lanesDir + "/forged-1/.meta/lane.json") {
		t.Error("forged-1 created")
	}
}

func TestAnotherRootDrivesAndClosesASubAndItsChild(t *testing.T) {
	s := newHerdrSub(t)
	sub, subEnv := s.startSub("sub-a", nil)
	child, _ := s.startChild(subEnv, "child-a", nil)
	otherRoot := []string{"CLAUDE_CODE_SESSION_ID=" + otherHerdrSession, "HERDR_PANE_ID=" + otherHerdrPane}
	for _, target := range []string{"sub-a", "child-a"} {
		if sent := s.lane([]string{"send", target, "from root 2", "--no-wait"}, otherRoot...); sent.code != 0 ||
			strings.Contains(sent.stderr, "warning") {
			t.Fatal(sent)
		}
	}
	if s.record("sub-a")["coordinator"] != "w1:p1" || s.record("child-a")["coordinator"] != sub["pane_id"] ||
		s.record("child-a")["parent"] != "sub-a" {
		t.Fatal("moved")
	}
	if done := s.lane([]string{"send", "child-a", "still mine", "--no-wait"}, subEnv...); done.code != 0 {
		t.Fatal(done)
	}
	if closed := s.lane([]string{"close", "child-a"}, otherRoot...); closed.code != 0 || exists(s.lanesDir+"/child-a/.meta/lane.json") ||
		child["pane_id"] == sub["pane_id"] {
		t.Fatal(closed)
	}
	if closed := s.lane([]string{"close", "sub-a"}, otherRoot...); closed.code != 0 || exists(s.lanesDir+"/sub-a/.meta/lane.json") {
		t.Error(closed)
	}
}

func TestSubDriveNeverDetachesOrRedepthsChildAcrossBackends(t *testing.T) {
	s := newHerdrSub(t)
	_, rexEnv := s.rexBesideHerdr()
	sub, subEnv := s.startSub("sub-a", nil)
	s.startChild(subEnv, "child-1", nil)
	cross := joined(rexEnv, subEnv, []string{"LOOMUX_BACKEND=rex", "REX_BLOCK=" + rexCaller})
	for _, argv := range [][]string{{"send", "child-1", "hi", "--no-wait"}, {"brief", "child-1", "--task", s.task, "--read-only"},
		{"put", "child-1", s.payload, "--name", "to.txt"}} {
		s.runInPane(sub["pane_id"].(string), argv, cross...)
		after := s.record("child-1")
		if !sameAny([]any{after["coordinator"], after["parent"], after["depth"]}, sub["pane_id"], "sub-a", 2) {
			t.Fatalf("sub %s under LOOMUX_BACKEND=rex detached or re-depthed child-1: %v", argv[0], after)
		}
	}
	refusedClean(t, s.lane([]string{"close", "sub-a"}, rexEnv...), "plain close sub-a must still refuse while child-1 lives")
}

func TestSubCrossMuxStartPinsCoordinatorAndSubtreeOwnership(t *testing.T) {
	s := newHerdrSub(t)
	_, rexEnv := s.rexBesideHerdr()
	sub, subEnv := s.startSub("sub-a", nil)
	cross := joined(rexEnv, subEnv, []string{"LOOMUX_BACKEND=rex", "REX_BLOCK=" + rexCaller})
	for _, test := range []struct {
		name string
		env  []string
	}{{"child-rex", cross}, {"child-rex-noblock", append(append([]string{}, cross...), "REX_BLOCK=")}} {
		started := s.runInPane(sub["pane_id"].(string), []string{"start", test.name, "--kind", "claude", "--workspace", rexSession,
			"--cwd", s.cwd, "--force"}, test.env...)
		record := s.record(test.name)
		if started.code != 0 || !sameAny([]any{record["coordinator"], record["parent"], record["depth"], record["backend"]},
			sub["pane_id"], "sub-a", 2, "rex") {
			t.Fatalf("%s: %s %v", test.name, started, record)
		}
	}
	inSub := joined(rexEnv, subEnv)
	if sent := s.runInPane(sub["pane_id"].(string), []string{"send", "child-rex", "hi", "--no-wait"}, inSub...); sent.code != 0 {
		t.Fatal(sent)
	}
	status := s.runInPane(sub["pane_id"].(string), []string{"status", "--json"}, inSub...)
	rows := rowsByLane(t, status.stdout)
	if status.code != 0 || rows["sub-a"] == nil || rows["child-rex"] == nil || rows["child-rex-noblock"] == nil ||
		rows["child-rex"]["parent"] != "sub-a" {
		t.Fatal(status)
	}
	root := s.lane([]string{"status", "--json"}, rexEnv...)
	rows = rowsByLane(t, root.stdout)
	if root.code != 0 || rows["sub-a"] == nil || rows["child-rex"] == nil || rows["child-rex-noblock"] == nil {
		t.Fatal(root)
	}
	if refused := refusedClean(t, s.lane([]string{"close", "sub-a"}, rexEnv...), "plain close sub-a with live Rex children"); !strings.Contains(refused, "--cascade") ||
		!exists(s.lanesDir+"/sub-a/.meta/lane.json") || !exists(s.lanesDir+"/child-rex/.meta/lane.json") {
		t.Fatal(refused)
	}
	untilIdle(t, "child-rex", func() laneRun { return s.lane([]string{"status", "--json"}, rexEnv...) })
	if cascaded := s.lane([]string{"close", "sub-a", "--cascade"}, rexEnv...); cascaded.code != 0 {
		t.Fatal(cascaded)
	}
	for _, name := range []string{"sub-a", "child-rex", "child-rex-noblock"} {
		if exists(s.lanesDir + "/" + name + "/.meta/lane.json") {
			t.Error(name)
		}
	}
}

func TestInvalidLoomaticLaneCannotHideChildren(t *testing.T) {
	s := newHerdrSub(t)
	sub, subEnv := s.startSub("sub_a", nil)
	for _, test := range [][3]string{{"slash sanitizing to underscore", "hidden-1", "sub/a"},
		{"colon sanitizing to underscore", "hidden-2", "sub:a"}, {"space sanitizing to underscore", "hidden-3", "sub a"}} {
		done := s.runInPane(sub["pane_id"].(string), []string{"start", test[1], "--kind", "claude", "--cwd", s.cwd, "--force"},
			append(append([]string{}, subEnv...), "LOOMATIC_LANE="+test[2])...)
		refusedOneLineRoot(t, done, "herdr F4 "+test[0])
		if exists(s.lanesDir + "/" + test[1] + "/.meta/lane.json") {
			t.Errorf("invalid LOOMATIC_LANE created hidden child record %s", test[1])
		}
	}
	if ok := s.runInPane(sub["pane_id"].(string), []string{"start", "legit-child", "--kind", "claude", "--cwd", s.cwd, "--force"},
		subEnv...); ok.code != 0 {
		t.Fatal(ok)
	}
	rows := rowsByLane(t, s.lane([]string{"status", "--json"}).stdout)
	if rows["legit-child"] == nil || rows["legit-child"]["parent"] != "sub_a" {
		t.Fatalf("%v", rows)
	}
	refusedClean(t, s.lane([]string{"close", "sub_a"}), "plain close sub_a with legit-child")
	if done := s.lane([]string{"close", "sub_a", "--cascade"}); done.code != 0 || exists(s.lanesDir+"/legit-child/.meta/lane.json") ||
		exists(s.lanesDir+"/sub_a/.meta/lane.json") {
		t.Error(done)
	}
}

func TestCloseOnDoneNeverOrphansLiveChildren(t *testing.T) {
	s := newHerdrSub(t)
	sub, subEnv := s.startSub("sub-a", nil)
	child, _ := s.startChild(subEnv, "child-1", nil)
	result := s.cwd + "/sub-a-result.md"
	os.WriteFile(result, []byte("RESULT: done\n"), 0o644)
	os.Remove(s.calls)
	s.nameResult("sub-a", result)
	waited := s.lane([]string{"wait", "sub-a", "--foreground", "--close-on-done"})
	subAlive, childAlive := exists(s.lanesDir+"/sub-a/.meta/lane.json"), exists(s.lanesDir+"/child-1/.meta/lane.json")
	text := waited.stdout + waited.stderr
	if childAlive && !subAlive {
		t.Fatalf("wait --close-on-done orphaned live child-1:\n%s", text)
	}
	closes := s.callsOf("pane close")
	if subAlive {
		if !childAlive || contains(closes, "herdr pane close "+sub["pane_id"].(string)) || !strings.Contains(text, "--close-on-done") ||
			!strings.Contains(text, "child-1") || !strings.Contains(text, "--cascade") {
			t.Fatal(text)
		}
	} else if indexOf(closes, "herdr pane close "+child["pane_id"].(string)) >= indexOf(closes, "herdr pane close "+sub["pane_id"].(string)) {
		t.Fatalf("%v", closes)
	}
	subB, subBEnv := s.startSub("sub-b", nil)
	s.startChild(subBEnv, "child-w", nil)
	s.setStatus("child-w", "working")
	resultB := s.cwd + "/sub-b-result.md"
	marker := s.lanesDir + "/sub-b/.meta/assignment.json"
	os.Remove(s.calls)
	s.nameResult("sub-b", resultB)
	named := floatOf(jsonvalue.ReadObject(marker).Value("sent"))
	stop := make(chan struct{})
	var group sync.WaitGroup
	group.Add(1)
	go func() {
		defer group.Done()
		for {
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
			}
			record := jsonvalue.ReadObject(marker)
			if record == nil {
				continue
			}
			sent := floatOf(record.Value("sent"))
			if sent == named {
				continue
			}
			scratch := resultB + ".tmp"
			os.WriteFile(scratch, []byte("done\nRESULT: done\n"), 0o644)
			when := time.Now()
			if limit := time.Unix(0, int64((sent+1)*1e9)); limit.After(when) {
				when = limit
			}
			os.Chtimes(scratch, when, when)
			os.Rename(scratch, resultB)
			return
		}
	}()
	sent := s.lane([]string{"send", "sub-b", "finish", "--foreground", "--close-on-done"})
	close(stop)
	group.Wait()
	out := sent.stdout + sent.stderr
	if sent.code != 0 || !strings.Contains(out, "ends with 'RESULT: done'") || !strings.Contains(out, "--close-on-done") ||
		!strings.Contains(out, "child-w") || !strings.Contains(out, "--cascade") ||
		contains(s.callsOf("pane close"), "herdr pane close "+subB["pane_id"].(string)) || !exists(s.lanesDir+"/child-w/.meta/lane.json") ||
		!exists(s.lanesDir+"/sub-b/.meta/lane.json") || subB["pane_id"] == sub["pane_id"] {
		t.Error(out)
	}
}

func TestSubStatusSuppressesSelfWarnings(t *testing.T) {
	s := newHerdrSub(t)
	sub, subEnv := s.startSub("sub-a", nil)
	s.startChild(subEnv, "child-1", nil)
	if done := s.lane([]string{"send", "sub-a", "work", "--no-wait"}); done.code != 0 {
		t.Fatal(done)
	}
	if done := s.runInPane(sub["pane_id"].(string), []string{"send", "child-1", "work", "--no-wait"}, subEnv...); done.code != 0 {
		t.Fatal(done)
	}
	status := s.runInPane(sub["pane_id"].(string), []string{"status", "--json"}, subEnv...)
	rows := rowsByLane(t, status.stdout)
	if status.code != 0 || len(anyList(rows["sub-a"]["warnings"])) != 0 || len(anyList(rows["child-1"]["warnings"])) == 0 {
		t.Errorf("%s %v", status, rows)
	}
}

func TestAdmissionCountsLiveSubWithChildrenOnce(t *testing.T) {
	s := newHerdrSub(t)
	_, subEnv := s.startSub("sub-a", nil)
	s.startChild(subEnv, "child-1", nil)
	for _, entry := range s.env() {
		key, value, _ := strings.Cut(entry, "=")
		t.Setenv(key, value)
	}
	resetCtx()
	loadConfig()
	if fields := ReportFields(); jsonvalue.Dump(fields) != `{"lanes": 2}` {
		t.Errorf("admission.count() double-counted live sub-coordinator: %s", jsonvalue.Dump(fields))
	}
}
