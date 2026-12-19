package lane

// tools/mux/tests/lane/test_lane_forwarding.py, part 4: the pointer (ForwardedPointerTests) and send failures
// (ForwardedSendFailureTests).

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// rebindThere replaces box2's record of lane by another lane's (another pane and generation).
func (f *forward) rebindThere(lane string) {
	record := f.peerRecord(lane)
	record["pane_id"], record["generation"] = "w1:p7", "another"
	writeJSONFile(f.t, f.peer+"/"+lane+"/.meta/lane.json", record)
}

func TestAReusedNameThereIsRefusedAndCloseDropsTheStalePointer(t *testing.T) {
	f := newForward(t)
	f.start("fix-x", nil)
	f.rebindThere("fix-x")
	before := len(f.peerCalls())
	attachment := f.base + "/attachment.txt"
	os.WriteFile(attachment, []byte("x\n"), 0o644)
	for _, args := range [][]string{{"read", "fix-x"}, {"result", "fix-x"}, {"put", "fix-x", attachment}, {"send", "fix-x", "go", "--no-wait"}} {
		if refused := f.lane(args); refused.code == 0 || !strings.Contains(refused.stdout+refused.stderr, "not the lane your pointer binds") {
			t.Error(args, refused)
		}
	}
	if len(f.peerCalls()) != before {
		t.Fatal(f.peerCalls()[before:])
	}
	closed := f.lane([]string{"close", "fix-x"})
	if closed.code != 1 || !strings.Contains(closed.stdout, "its pointer here was stale") || exists(f.lanes+"/fix-x/.meta/forward.json") ||
		f.peerRecord("fix-x")["pane_id"] != "w1:p7" {
		t.Error(closed)
	}
}

func TestANameWithAPointerCannotStartHereAndTheReverse(t *testing.T) {
	f := newForward(t)
	f.start("fix-x", nil)
	if again := f.lane([]string{"start", "fix-x", "--kind", "claude", "--cwd", f.worktree}); again.code == 0 ||
		!strings.Contains(again.stderr, "a lane named fix-x is already recorded (pane w1:p2 on box2") {
		t.Fatal(again)
	}
	if local := f.lane([]string{"start", "here-x", "--kind", "claude", "--cwd", f.worktree}); local.code != 0 {
		t.Fatal(local)
	}
	before := len(f.sshArgvs())
	forwarded := f.lane([]string{"start", "here-x", "--kind", "claude", "--cwd", f.worktree, "--machine", "box2"})
	if forwarded.code == 0 || !strings.Contains(forwarded.stderr, "a lane named here-x is already recorded") || len(f.sshArgvs()) != before ||
		exists(f.lanes+"/here-x/.meta/forward.json") || exists(f.peer+"/here-x/.meta/lane.json") {
		t.Error(forwarded)
	}
}

func TestAFlatRecordOfThePreviousLayoutRefusesAForwardedStartHereAndThere(t *testing.T) {
	f := newForward(t)
	os.MkdirAll(f.lanes, 0o755)
	os.WriteFile(f.lanes+"/old-x.lane", []byte(`{"pane_id": "w9:p5", "cwd": "`+f.worktree+`"}`), 0o644)
	os.WriteFile(f.lanes+"/far-x.forward", []byte(`{"machine": "box2", "pane_id": "w1:p6"}`), 0o644)
	for _, test := range [][2]string{{"old-x", "old-x.lane"}, {"far-x", "far-x.forward"}} {
		refused := f.lane([]string{"start", test[0], "--kind", "claude", "--cwd", f.worktree, "--machine", "box2"})
		if refused.code != 1 || !strings.Contains(refused.stderr, test[0]+": "+test[1]+" in "+f.lanes+": a lane record of the previous layout") ||
			len(f.sshArgvs()) != 0 || exists(f.lanes+"/"+test[0]) || exists(f.peer+"/"+test[0]) {
			t.Fatal(test, refused)
		}
	}
	os.MkdirAll(f.peer, 0o755)
	os.WriteFile(f.peer+"/there-x.lane", []byte(`{"pane_id": "w1:p5"}`), 0o644)
	before := len(f.peerCalls())
	there := f.lane([]string{"start", "there-x", "--kind", "claude", "--cwd", f.worktree, "--machine", "box2"})
	if there.code != 1 || !strings.Contains(there.stdout+there.stderr, "there-x: there-x.lane in ") || exists(f.peer+"/there-x") ||
		exists(f.lanes+"/there-x/.meta/forward.json") {
		t.Fatal(there)
	}
	for _, line := range f.peerCalls()[before:] {
		if strings.Contains(line, "tab create") || strings.Contains(line, "workspace create") {
			t.Error(line)
		}
	}
}

func TestARecordMirroredBeforeForwardingIsRefusedByEveryLaneCommand(t *testing.T) {
	f := newForward(t)
	record := f.lanes + "/old-x/.meta/lane.json"
	os.MkdirAll(f.lanes+"/old-x/.meta", 0o755)
	writeJSONFile(t, record, map[string]any{"pane_id": "w9:p1", "tab_id": "w9:t1", "workspace_id": "w9", "kind": "claude", "cwd": f.worktree, "machine": "box2",
		"coordinator": "w9:p1", "started": nowSeconds(), "generation": "old-gen", "result_file": f.base + "/old-result.md"})
	os.WriteFile(f.base+"/task.md", []byte("# Objective\nDo it.\n\n# Acceptance\nDone.\n"), 0o644)
	os.WriteFile(f.base+"/attachment.txt", []byte("x\n"), 0o644)
	for _, args := range [][]string{{"read", "old-x"}, {"result", "old-x"}, {"put", "old-x", f.base + "/attachment.txt"},
		{"brief", "old-x", "--task", f.base + "/task.md", "--read-only"}, {"send", "old-x", "go", "--no-wait"},
		{"send", "old-x", "go", "--foreground", "--timeout-min", "0.1"}, {"wait", "old-x", "--foreground", "--timeout-min", "0.1"}} {
		before := len(f.lines())
		refused := f.lane(args)
		if refused.code != 1 || !strings.Contains(refused.stderr, "old-x: started on box2 before remote lanes were forwarded (#220)") || strings.Contains(refused.stderr, "panic") {
			t.Error(args, refused)
		}
		for _, line := range f.lines()[before:] {
			if strings.Contains(line, "w9:p1") || strings.Contains(line, "old-x") {
				t.Error(args, line)
			}
		}
	}
	if _, ok := readMap(t, record)["brief"]; ok {
		t.Error("a brief was recorded")
	}
}

func TestAnUnreachableOrLaneLessMachineFailsSendAndWaitCleanly(t *testing.T) {
	f := newForward(t)
	f.start("fix-x", nil)
	for _, test := range [][2]string{{"FAKE_SSH_DOWN=1", "box2 (me@box) is not reachable over SSH"}, {"FAKE_NO_LANE=1", "no `lane` on box2's PATH"}} {
		for _, args := range [][]string{{"send", "fix-x", "go", "--no-wait"}, {"send", "fix-x", "go", "--foreground", "--timeout-min", "0.2"},
			{"send", "fix-x", "go", "--thread", "thread-1", "--timeout-min", "0.2"}} {
			if out := f.lane(args, test[0]); out.code != 1 || strings.Contains(out.stderr, "panic") || !strings.Contains(out.stderr, "lane send fix-x: "+test[1]) {
				t.Error(args, test[0], out)
			}
		}
		if out := f.lane([]string{"wait", "fix-x", "--foreground", "--timeout-min", "0.2"}, test[0]); out.code != 1 ||
			!strings.Contains(out.stdout+out.stderr, "lane wait fix-x on box2: "+test[1]) {
			t.Error(test[0], out)
		}
	}
	if exists(f.base + "/codex.log") {
		t.Error("a wait was armed")
	}
}

func TestANameBothHereAndForwardedFailsSendWaitAndWatchCleanly(t *testing.T) {
	f := newForward(t)
	f.start("fix-x", nil)
	started := len(f.lines())
	writeJSONFile(t, f.lanes+"/fix-x/.meta/lane.json", map[string]any{"pane_id": "w9:p3", "kind": "claude", "cwd": f.worktree})
	for _, args := range [][]string{{"send", "fix-x", "go", "--no-wait"}, {"wait", "fix-x", "--foreground", "--timeout-min", "0.1"},
		{"watch", "fix-x", "--foreground", "--timeout-min", "0.1"}} {
		if out := f.lane(args); out.code != 1 || !strings.Contains(out.stderr, "fix-x: both a lane here and a pointer to box2") {
			t.Error(args, out)
		}
		for _, line := range f.lines()[started:] {
			if strings.Contains(line, "ssh ") {
				t.Error(args, line)
			}
		}
	}
}

func countPrompts(calls []string, lane string) int {
	count := 0
	for _, line := range calls {
		if strings.Contains(line, "agent prompt "+lane) {
			count++
		}
	}
	return count
}

func TestAHerdrPeerThatTellsItsPaneKeepsTheRecordThereAndASecondBriefExits2Here(t *testing.T) {
	f := newForward(t)
	identity := fmt.Sprintf("FAKE_SHELL_PID=%d", os.Getpid())
	f.start("fix-x", nil, identity)
	if record := f.peerRecord("fix-x"); record["server"] == nil || record["instance"] == nil {
		t.Fatal(record)
	}
	os.WriteFile(f.base+"/task.md", []byte("# Objective\nDo it.\n\n# Acceptance\nDone.\n"), 0o644)
	if briefed := f.lane([]string{"brief", "fix-x", "--task", f.base + "/task.md", "--read-only"}, identity); briefed.code != 0 {
		t.Fatal(briefed)
	}
	result := f.peerRecord("fix-x")["brief_result"]
	if sent := f.lane([]string{"send", "fix-x", "--brief", "--no-wait"}, identity); sent.code != 0 {
		t.Fatal(sent)
	}
	assigned := fileText(f.peer + "/fix-x/.meta/assignment.json")
	if record := assignmentOf(f.peer, "fix-x"); record["target"] != "fix-x" || record["result_path"] != result {
		t.Fatal(record)
	}
	prompts := countPrompts(f.peerCalls(), "fix-x")
	for _, mode := range [][]string{{"--no-wait"}, {"--foreground", "--timeout-min", "0.2"}, {"--thread", "thread-1"}} {
		again := f.lane(append([]string{"send", "fix-x", "--brief"}, mode...), identity)
		if again.code != 2 || strings.Count(again.stderr, "--brief: the brief was sent already") != 1 || countPrompts(f.peerCalls(), "fix-x") != prompts {
			t.Error(mode, again)
		}
	}
	if fileText(f.peer+"/fix-x/.meta/assignment.json") != assigned || exists(f.base+"/codex.log") {
		t.Error("the record changed or a wait was armed")
	}
}

func TestAStalePointerRefusesAForegroundSendWithExit1(t *testing.T) {
	f := newForward(t)
	f.start("fix-x", nil)
	f.rebindThere("fix-x")
	if refused := f.lane([]string{"send", "fix-x", "go", "--foreground", "--timeout-min", "0.1"}); refused.code != 1 ||
		!strings.Contains(refused.stdout+refused.stderr, "not the lane your pointer binds") {
		t.Error(refused)
	}
}

func TestASendRefusedThereForItsAssignmentRecordExits1AlsoWithForeground(t *testing.T) {
	f := newForward(t)
	f.start("fix-x", nil, "FAKE_SHELL_PID=")
	for _, mode := range [][]string{{"--no-wait"}, {"--foreground", "--timeout-min", "0.1"}} {
		refused := f.lane(append([]string{"send", "fix-x", "go"}, mode...), "FAKE_SHELL_PID=")
		if told := refused.stdout + refused.stderr; refused.code != 1 || strings.Count(told, "lane fix-x: refused: its assignment record cannot be kept") != 1 ||
			countPrompts(f.peerCalls(), "fix-x") != 0 {
			t.Error(mode, refused)
		}
	}
	if exists(f.peer + "/fix-x/.meta/assignment.json") {
		t.Error("an assignment record there")
	}
}

// A forwarded brief without --writes or --read-only is the same usage error as a local one (argparse's required
// group), refused here before any SSH call (review B of PR #323).
func TestAForwardedBriefWithoutItsRequiredGroupExits2HereWithoutSSH(t *testing.T) {
	f := newForward(t)
	f.start("fix-x", nil)
	os.WriteFile(f.base+"/task.md", []byte("# Objective\nDo it.\n\n# Acceptance\nDone.\n"), 0o644)
	before := len(f.sshArgvs())
	briefed := f.lane([]string{"brief", "fix-x", "--task", f.base + "/task.md"})
	if briefed.code != 2 || !strings.Contains(briefed.stderr, "one of the arguments --writes --read-only is required") ||
		len(f.sshArgvs()) != before {
		t.Fatal(briefed, f.sshArgvs()[before:])
	}
}
