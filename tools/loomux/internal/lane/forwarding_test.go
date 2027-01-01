package lane

// tools/mux/tests/lane/test_lane_forwarding.py, part 1 (ForwardedStartTests): `start --machine` forwards to the
// target's own lane over SSH.

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func usageEvs(lanes, lane string) []string {
	var events []string
	for _, row := range usageRowsOf(lanes, lane) {
		events = append(events, row.Str("ev"))
	}
	return events
}

func TestStartForwardsTheCoordinatorAsMetadataWithNoPaneVariablesThere(t *testing.T) {
	f := newForward(t)
	dump := f.base + "/peer-env.txt"
	started := f.start("fix-x", nil, "FAKE_PEER_ENV="+dump)
	if !strings.Contains(started.stdout, "forwarded to box2 (Herdr)") {
		t.Fatal(started)
	}
	for _, line := range strings.Split(fileText(dump), "\n") {
		key, _, _ := strings.Cut(line, "=")
		if contains([]string{"HERDR_PANE_ID", "REX_BLOCK", "LOOMATIC_LANE", "HERDR_ENV"}, key) {
			t.Error("there:", line)
		}
	}
	record := f.peerRecord("fix-x")
	pointer := f.pointer("fix-x")
	if record["coordinator"] != "w9:p1" || record["coordinator_machine"] != "mac" || record["cwd"] != f.worktree || record["workspace_id"] != "w1" ||
		exists(f.lanes+"/fix-x/.meta/lane.json") || pointer["machine"] != "box2" || pointer["target"] != "me@box" || pointer["pane_id"] != record["pane_id"] ||
		pointer["generation"] != record["generation"] {
		t.Fatal(record, pointer)
	}
	if strings.Join(usageEvs(f.peer, "fix-x"), ",") != "start" || len(usageEvs(f.lanes, "fix-x")) != 0 {
		t.Error(usageEvs(f.peer, "fix-x"), usageEvs(f.lanes, "fix-x"))
	}
}

func TestTheLabelIsNotTheHostNameAndOneFixedCommandCrossesSSH(t *testing.T) {
	f := newForward(t)
	f.start("fix-x", nil, "FAKE_SAVED_TARGET=me@box.example")
	argvs := f.sshArgvs()
	if len(argvs) != 1 || !contains(argvs[0], "me@box.example") || contains(argvs[0], "box2") || lastOf(argvs[0]) != "zsh -lc 'lane forwarded --interface "+strconv.Itoa(startInterface())+"'" {
		t.Fatal(argvs)
	}
	if status := f.lane([]string{"status"}); status.code != 0 || !strings.Contains(status.stdout, "fix-x  w1:p2  on box2  claude") {
		t.Error(status)
	}
}

func TestSpacesAndShellWordsArriveAsTyped(t *testing.T) {
	f := newForward(t)
	f.start("fix-x", nil)
	text := "it's  `touch pwned` $(touch pwned2) & \"quoted\"; done"
	if sent := f.lane([]string{"send", "fix-x", text, "--no-wait"}); sent.code != 0 {
		t.Fatal(sent)
	}
	found := false
	for _, line := range f.peerCalls() {
		if (strings.Contains(line, "agent prompt") || strings.Contains(line, "pane send") || strings.Contains(line, "agent send")) && strings.Contains(line, text) {
			found = true
		}
	}
	var pwned []string
	filepath.Walk(f.base, func(path string, _ os.FileInfo, _ error) error {
		if strings.HasPrefix(filepath.Base(path), "pwned") {
			pwned = append(pwned, path)
		}
		return nil
	})
	if !found || len(pwned) != 0 || f.peerRecord("fix-x")["cwd"] != f.worktree {
		t.Error(found, pwned, f.peerCalls())
	}
}

func TestLocalFilesTravelInTheEnvelopeNotAsPaths(t *testing.T) {
	f := newForward(t)
	f.start("fix-x", nil)
	local := f.base + "/here only"
	os.MkdirAll(local, 0o755)
	os.WriteFile(local+"/task.md", []byte("# Objective\nDo it.\n\n# Acceptance\nDone.\n"), 0o644)
	os.WriteFile(local+"/prompt.txt", []byte("from a local file\n"), 0o644)
	os.WriteFile(local+"/notes.bin", []byte("\x00\x01binary\xff"), 0o644)
	for _, args := range [][]string{{"brief", "fix-x", "--task", local + "/task.md", "--read-only"}, {"send", "fix-x", "--file", local + "/prompt.txt", "--no-wait"},
		{"put", "fix-x", local + "/notes.bin"}} {
		if done := f.lane(args); done.code != 0 {
			t.Fatal(args, done)
		}
	}
	record := f.peerRecord("fix-x")
	brief, _ := record["brief"].(string)
	travelled := false
	for _, line := range f.peerCalls() {
		travelled = travelled || strings.Contains(line, "from a local file")
	}
	if fileText(f.peer+"/fix-x/notes.bin") != "\x00\x01binary\xff" || !strings.Contains(fileText(brief), "Do it.") || !strings.HasPrefix(brief, f.peer+"/") || !travelled {
		t.Fatal(record, f.peerCalls())
	}
	for _, argv := range f.sshArgvs() {
		for _, word := range argv {
			if strings.Contains(word, local) {
				t.Error(argv)
			}
		}
	}
}

func TestAMissingLaneThereAndAnUnreachableHostAreToldApart(t *testing.T) {
	f := newForward(t)
	args := []string{"start", "fix-x", "--kind", "claude", "--cwd", f.worktree, "--machine", "box2"}
	if missing := f.lane(args, "FAKE_NO_LANE=1"); missing.code != 1 || !strings.Contains(missing.stderr, "no `lane` on box2's PATH") {
		t.Fatal(missing)
	}
	down := f.lane(args, "FAKE_SSH_DOWN=1")
	if down.code != 1 || !strings.Contains(down.stderr, "box2 (me@box) is not reachable over SSH") || strings.Contains(down.stderr, "PATH") ||
		exists(f.lanes+"/fix-x/.meta/forward.json") || len(f.peerCalls()) != 0 {
		t.Error(down)
	}
}

func TestAHungTargetIsABoundedFailure(t *testing.T) {
	f := newForward(t)
	hung := f.lane([]string{"start", "fix-x", "--kind", "claude", "--cwd", f.worktree, "--machine", "box2"}, "FAKE_HANG=1", "LANE_FORWARD_TIMEOUT_S=1")
	if hung.code != 1 || !strings.Contains(hung.stderr, "did not finish within 1 s") || exists(f.lanes+"/fix-x/.meta/forward.json") {
		t.Error(hung)
	}
}

func TestAnotherInterfaceThereRefusesBeforeAnythingAndNamesTheMachineToSync(t *testing.T) {
	f := newForward(t)
	args := []string{"start", "fix-x", "--kind", "claude", "--cwd", f.worktree, "--machine", "box2"}
	f.withConstants(map[string]any{"mux_lane.forwarding.REMOTE_TOOL": "other-lane"}, func() {
		refused := f.lane(args, "FAKE_INTERFACE=0")
		if refused.code != 1 || !strings.Contains(refused.stderr, "box2 speaks forwarding interface 0, this machine "+
			strconv.Itoa(ForwardInterface())+": sync the mux component on box2") {
			t.Error(refused)
		}
		if found, _ := filepath.Glob(globEscape(f.peer) + "/fix-x*"); len(f.peerCalls()) != 0 || len(found) != 0 {
			t.Fatal(f.peerCalls(), found)
		}
		// A newer target serves a start at every interface from the start's floor (#650: each content has its own
		// floor): a plain start, sent at 3, runs there.
		newer := []string{"start", "fix-n", "--kind", "claude", "--cwd", f.worktree, "--machine", "box2"}
		if served := f.lane(newer, "FAKE_INTERFACE=99"); served.code != 0 || !exists(f.peer+"/fix-n/.meta/lane.json") {
			t.Error("a newer target serves an older caller's plain start", served)
		}
	})
	f.withConstants(map[string]any{"mux_lane.forwarding.REMOTE_TOOL": "old-lane"}, func() {
		if old := f.lane(args); !strings.Contains(old.stderr, "the lane on box2 predates forwarding: sync the mux component there") {
			t.Error(old)
		}
	})
}

func TestAnInterface1MachineOnEitherSideRefusesAWaitNamingTheOneToSync(t *testing.T) {
	f := newForward(t)
	f.start("fix-x", nil)
	result := f.nameResult("fix-x", f.base+"/result.md")
	if sent := f.lane([]string{"send", "fix-x", "go", "--no-wait"}); sent.code != 0 {
		t.Fatal(sent)
	}
	os.WriteFile(result, []byte("findings\nRESULT: done\n"), 0o644)
	before := fileText(f.peer + "/fix-x/.meta/assignment.json")
	wait := []string{"wait", "fix-x", "--foreground", "--timeout-min", "0.2"}
	var there laneRun
	f.withConstants(map[string]any{"mux_lane.forwarding.REMOTE_TOOL": "other-lane"}, func() { there = f.lane(wait, "FAKE_INTERFACE=1") })
	here := runProgram(t, f.bin+"/other-lane", wait, f.env("FAKE_INTERFACE=1"))
	for _, test := range []struct {
		out              laneRun
		machine, numbers string
	}{{there, "box2", "interface 1, this machine " + strconv.Itoa(ForwardInterface())}, {here, "this machine", "interface " + strconv.Itoa(ForwardInterface()) + ", this machine 1"}} {
		shown := test.out.stdout + test.out.stderr
		if test.out.code != 1 || !strings.Contains(shown, "lane wait fix-x on box2: box2 speaks forwarding "+test.numbers+": sync the mux component on "+test.machine) ||
			strings.Contains(test.out.stdout, "RESULT: done") {
			t.Error(test.machine, test.out, fileText(f.calls))
		}
	}
	cursors, _ := filepath.Glob(globEscape(f.lanes) + "/fix-x/.meta/cursor-*")
	if fileText(f.peer+"/fix-x/.meta/assignment.json") != before || assignmentOf(f.peer, "fix-x")["delivered"] != nil || len(cursors) != 0 ||
		exists(f.peer+"/fix-x/.meta/remote-pid") {
		t.Error("something was armed or delivered", cursors)
	}
}

func TestARefusedStartThereLeavesNoPointerHere(t *testing.T) {
	f := newForward(t)
	refused := f.lane([]string{"start", "fix-x", "--kind", "claude", "--cwd", f.base + "/absent", "--machine", "box2"})
	if refused.code == 0 || !strings.Contains(refused.stderr, "is not a directory on this machine") || exists(f.lanes+"/fix-x/.meta/forward.json") {
		t.Fatal(refused)
	}
	for _, line := range f.peerCalls() {
		if strings.Contains(line, "tab create") || strings.Contains(line, "workspace create") {
			t.Error(line)
		}
	}
}

const peerBudgetHeavy = "#!/bin/sh\nif [ -n \"$FAKE_ON_PEER\" ]; then budget=\"$FAKE_PEER_BUDGET\"; else budget=0; fi\n" +
	"echo \"{\\\"max\\\": 4, \\\"slots\\\": [], \\\"cores\\\": 16, \\\"load\\\": [0.5, 0.5, 0.5], \\\"lane_budget\\\": $budget}\"\n"

func TestAStartIsAdmittedThereAgainstThatMachinesLanesNeverItsCallersCoordinator(t *testing.T) {
	f := newForward(t)
	writeScript(t, f.base+"/peer-heavy", peerBudgetHeavy)
	f.constants["mux_lane.api.HEAVY_BIN"] = f.base + "/peer-heavy"
	f.start("fix-a", nil, "FAKE_PEER_BUDGET=5", "FAKE_PEER_ALSO=w9:p1")
	if f.peerRecord("fix-a")["coordinator"] != "w9:p1" {
		t.Fatal(f.peerRecord("fix-a"))
	}
	args := []string{"start", "fix-b", "--kind", "claude", "--cwd", f.worktree, "--machine", "box2", "--share-cwd"}
	refused := f.lane(args, "FAKE_PEER_BUDGET=1", "FAKE_PEER_ALSO=w9:p1")
	if refused.code != 1 || !strings.Contains(refused.stdout+refused.stderr, "this machine is at its lane cap: 1 lane(s) reach the cap of 1") ||
		exists(f.lanes+"/fix-b/.meta/forward.json") || exists(f.peer+"/fix-b/.meta/lane.json") {
		t.Fatal(refused)
	}
	admitted := f.lane(args, "FAKE_PEER_BUDGET=2", "FAKE_PEER_ALSO=w9:p1")
	if admitted.code != 0 || !strings.Contains(admitted.stdout, "lanes on this machine: 1 (starts in flight included) of its cap 2") || !exists(f.lanes+"/fix-b/.meta/forward.json") {
		t.Error(admitted)
	}
}

func TestAForwardedAndALocalStartRacingForOneSlotThereGetOne(t *testing.T) {
	f := newForward(t)
	writeScript(t, f.base+"/peer-heavy", "#!/bin/sh\necho '{\"max\": 4, \"slots\": [], \"cores\": 16, \"load\": [99.0, 40.0, 20.0], \"cpu_busy_pct\": 99.0, "+
		"\"cpu_sample_s\": 1.0, \"cpu_max_pct\": 90.0, \"load_rise_pct\": 10.0, \"lane_budget\": 1}'\n")
	f.constants["mux_lane.api.HEAVY_BIN"] = f.base + "/peer-heavy"
	runs := map[string][]string{
		"forwarded": {"start", "fix-f", "--kind", "claude", "--cwd", f.worktree, "--share-cwd", "--machine", "box2"},
		"local":     {"start", "fix-l", "--kind", "claude", "--cwd", f.worktree, "--share-cwd", "--workspace", "w1"},
	}
	answers := parallel([]string{"forwarded", "local"}, func(key string) laneRun {
		extra := []string{"FAKE_CREATE_DELAY=4"}
		if key == "local" {
			extra = append(extra, "XDG_STATE_HOME="+filepath.Dir(f.peer), "HOME="+f.peerHome, "FAKE_ON_PEER=1", "HERDR_PANE_ID=")
		}
		return f.lane(runs[key], extra...)
	})
	var started []string
	for _, key := range []string{"forwarded", "local"} {
		if answers[key].code == 0 {
			started = append(started, key)
		}
	}
	if len(started) != 1 {
		t.Fatal(answers)
	}
	loser := "local"
	winner := "fix-f"
	if started[0] == "local" {
		loser, winner = "forwarded", "fix-l"
	}
	var recorded []string
	for _, lane := range []string{"fix-f", "fix-l"} {
		if exists(f.peer + "/" + lane + "/.meta/lane.json") {
			recorded = append(recorded, lane)
		}
	}
	entries, _ := filepath.Glob(f.peer + "/.admission/*.json")
	if !strings.Contains(answers[loser].stdout+answers[loser].stderr, "this machine is at its lane cap: 1 lane(s) reach the cap of 1") ||
		strings.Join(recorded, ",") != winner || exists(f.lanes+"/fix-f/.meta/forward.json") != (started[0] == "forwarded") || len(entries) != 0 {
		t.Error(answers, recorded, entries)
	}
}
