package lane

// tools/mux/tests/lane/test_lane_forwarding.py, part 8: parentage over forwarding (ParentageTestCase,
// ForwardedParentageTests, RemotePauseParentageTests, ForwardedStatusScopeTests).

import (
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

type parentage struct {
	*forward
	subEnv []string
}

func newParentage(t *testing.T) *parentage {
	f := newForward(t)
	os.MkdirAll(f.lanes+"/sub/.meta", 0o755)
	writeJSONFile(t, f.lanes+"/sub/.meta/lane.json", map[string]any{"pane_id": "w9:p5", "tab_id": "w9:t5", "workspace_id": "w9", "kind": "claude", "cwd": f.worktree,
		"coordinator": "w9:p1", "started": nowSeconds(), "generation": "sub-gen", "role": "coordinator", "orchestrate": true, "depth": 1})
	return &parentage{f, []string{"LOOMATIC_LANE=sub", "LOOMATIC_LANE_GENERATION=sub-gen", "HERDR_PANE_ID=w9:p5"}}
}

func (p *parentage) child(name string, flags []string, extra ...string) laneRun {
	return p.lane(append([]string{"start", name, "--kind", "claude", "--cwd", p.worktree, "--machine", "box2"}, flags...), append(p.subEnv, extra...)...)
}

func TestAForwardedChildRecordsItsParentItsMachineAndItsDepthThere(t *testing.T) {
	p := newParentage(t)
	if started := p.child("child-x", nil); started.code != 0 {
		t.Fatal(started)
	}
	record := p.peerRecord("child-x")
	pointer := p.pointer("child-x")
	if record["parent"] != "sub" || record["depth"] != 2.0 || record["coordinator"] != "w9:p5" || record["parent_machine"] != "mac" ||
		record["parent_generation"] != "sub-gen" || record["coordinator_machine"] != "mac" || record["orchestrate"] != nil ||
		pointer["parent"] != "sub" || pointer["depth"] != 2.0 || pointer["coordinator"] != "w9:p5" {
		t.Error(record, pointer)
	}
}

func TestTheTargetsLaneMaxDepthBoundsAForwardedChild(t *testing.T) {
	p := newParentage(t)
	flags := []string{"--role", "coordinator", "--model", "m", "--effort", "high"}
	refused := p.child("child-c", flags, "LANE_MAX_DEPTH=2", "FAKE_PEER_LANE_MAX_DEPTH=1")
	if refused.code == 0 || !strings.Contains(refused.stderr, "a coordinator lane started by coordinator lane sub would be at depth 2, beyond LANE_MAX_DEPTH=1") ||
		!p.noTabThere() || exists(p.lanes+"/child-c/.meta/forward.json") {
		t.Fatal(refused)
	}
	allowed := p.child("child-c", flags, "LANE_MAX_DEPTH=2", "FAKE_PEER_LANE_MAX_DEPTH=2")
	if record := p.peerRecord("child-c"); allowed.code != 0 || record["depth"] != 2.0 || record["orchestrate"] != true {
		t.Error(allowed, record)
	}
}

func TestTheParentSeesWakesForAndCascadeClosesItsForwardedChild(t *testing.T) {
	p := newParentage(t)
	if started := p.child("child-x", nil); started.code != 0 {
		t.Fatal(started)
	}
	listed := p.lane([]string{"status", "--json"}, p.subEnv...)
	row := rowsByLane(t, listed.stdout)["child-x"]
	if listed.code != 0 || row["machine"] != "box2" || row["parent"] != "sub" || row["depth"] != 2.0 {
		t.Fatal(listed)
	}
	watch := exec.Command(p.laneBin, "watch", "child-x", "--foreground", "--timeout-min", "0.5")
	watch.Env = p.env(append(p.subEnv, "FAKE_STATE=working")...)
	var out strings.Builder
	watch.Stdout = &out
	watch.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := watch.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Kill(-watch.Process.Pid, syscall.SIGKILL) })
	if !waitUntil(15*time.Second, func() bool { return armedThere(p.peer, "child-x", "child-x") > 0 }) {
		t.Fatal("the watch on child-x never armed there")
	}
	child := p.peerRecord("child-x")
	asked := p.lane([]string{"checkpoint", "--kind", "question", "which base?"}, "XDG_STATE_HOME="+p.base+"/peer-state", "FAKE_ON_PEER=1",
		"LOOMATIC_LANE=child-x", "LOOMATIC_LANE_GENERATION="+child["generation"].(string), "HERDR_PANE_ID="+child["pane_id"].(string))
	if asked.code != 0 {
		t.Fatal(asked)
	}
	timer := time.AfterFunc(60*time.Second, func() { syscall.Kill(-watch.Process.Pid, syscall.SIGKILL) })
	watch.Wait()
	timer.Stop()
	if !strings.Contains(out.String(), "which base?") {
		t.Fatal(out.String())
	}
	if refused := p.lane([]string{"close", "sub"}); refused.code == 0 || !strings.Contains(refused.stdout, "child-x") || !strings.Contains(refused.stdout, "--cascade") {
		t.Fatal(refused)
	}
	closed := p.lane([]string{"close", "sub", "--cascade"})
	if !strings.Contains(closed.stdout, "child-x: pane w1:p2 closed and released") || exists(p.peer+"/child-x/.meta/lane.json") || exists(p.lanes+"/child-x/.meta/forward.json") {
		t.Error(closed)
	}
}

func TestACoordinatorLanesRemoteChildIsRefusedByAPauseHereOrThere(t *testing.T) {
	p := newParentage(t)
	if paused := p.lane([]string{"remote", "pause", "cutover"}, p.subEnv...); paused.code != 0 || readMap(t, p.lanes+"/.remote-pause/pause.json")["lane"] != "sub" {
		t.Fatal(paused)
	}
	if refused := p.child("child-x", nil); refused.code != 1 || !strings.Contains(refused.stderr, "by lane sub on mac: cutover") || len(p.sshArgvs()) != 0 {
		t.Fatal(refused)
	}
	if p.lane([]string{"remote", "resume"}, p.subEnv...).code != 0 {
		t.Fatal("resume here")
	}
	p.pause([]string{"syncing box2"}, true)
	refused := p.child("child-x", nil)
	if refused.code != 1 || !strings.Contains(refused.stderr, "this machine has remote starts paused") || !strings.Contains(refused.stderr, "a start forwarded from mac is refused before anything is made") ||
		len(p.sshArgvs()) != 1 || len(p.peerCalls()) != 0 || exists(p.peer+"/child-x/.meta/lane.json") || exists(p.lanes+"/child-x/.meta/forward.json") {
		t.Fatal(refused)
	}
	if resumed := p.lane([]string{"remote", "resume"}, "XDG_STATE_HOME="+p.base+"/peer-state"); resumed.code != 0 {
		t.Fatal(resumed)
	}
	if started := p.child("child-x", nil); started.code != 0 || p.peerRecord("child-x")["parent"] != "sub" {
		t.Error(started)
	}
}

func TestTheRootListsItsLocalSubCoordinatorsForwardedChild(t *testing.T) {
	p := newParentage(t)
	if started := p.child("child-x", nil); started.code != 0 {
		t.Fatal(started)
	}
	listed := p.lane([]string{"status", "--json"})
	rows := rowsByLane(t, listed.stdout)
	if listed.code != 0 || rows["sub"] == nil || rows["child-x"] == nil || rows["child-x"]["machine"] != "box2" || rows["child-x"]["parent"] != "sub" {
		t.Error(listed)
	}
}

func TestAWorkerLanesStatusNeverAsksAnotherMachine(t *testing.T) {
	p := newParentage(t)
	p.start("fix-x", nil)
	os.MkdirAll(p.lanes+"/worker/.meta", 0o755)
	writeJSONFile(t, p.lanes+"/worker/.meta/lane.json", map[string]any{"pane_id": "w9:p6", "tab_id": "w9:t6", "workspace_id": "w9", "kind": "claude", "cwd": p.worktree,
		"coordinator": "w9:p1", "started": nowSeconds(), "generation": "worker-gen", "role": "writer"})
	before := len(p.sshArgvs())
	for _, extra := range [][]string{nil, {"--all"}} {
		listed := p.lane(append([]string{"status", "--json"}, extra...), "LOOMATIC_LANE=worker", "LOOMATIC_LANE_GENERATION=worker-gen", "HERDR_PANE_ID=w9:p6")
		var rows []map[string]any
		json.Unmarshal([]byte(listed.stdout), &rows)
		if listed.code != 0 || len(rows) != 1 || rows[0]["lane"] != "worker" {
			t.Error(extra, listed)
		}
	}
	if len(p.sshArgvs()) != before {
		t.Error("a worker lane's status fanned out over SSH")
	}
}

func TestAMachineThatAnswersIsNeverReportedAsNotAnswering(t *testing.T) {
	p := newParentage(t)
	p.start("fix-x", nil)
	os.Remove(p.peer + "/fix-x/.meta/lane.json")
	pointer := p.pointer("fix-x")
	pointer["machine"], pointer["target"] = "aaa-gone", "me@gone"
	os.MkdirAll(p.lanes+"/gone-x/.meta", 0o755)
	writeJSONFile(t, p.lanes+"/gone-x/.meta/forward.json", pointer)
	listed := p.lane([]string{"status", "--json"})
	rows := rowsByLane(t, listed.stdout)
	if listed.code != 0 || rows["gone-x"]["state"] != "unknown: aaa-gone not answering" || !strings.HasPrefix(rows["fix-x"]["state"].(string), "unknown: not listed there") {
		t.Error(listed)
	}
}
