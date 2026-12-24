package lane

// #470 PR 1 on a lane of another machine: `lane checkpoints` of a forwarded lane is read on its machine, and a start
// of role advisor forwarded there records its class there.

import (
	"os"
	"strings"
	"testing"
)

// localAdvisor records an advisor lane here (pane w9:p5) whose coordinator is the fixture's pane: the environment
// of a command run in its pane.
func localAdvisor(f *forward) []string {
	writeLaneJSON(f.t, f.lanes+"/adv-l/.meta/lane.json", map[string]any{"pane_id": "w9:p5", "tab_id": "w9:t5",
		"workspace_id": "w9", "kind": "claude", "cwd": f.base, "coordinator": "w9:p1", "started": 1.0,
		"generation": "gen-adv-l", "role": "advisor", "role_class": "advise", "depth": 1})
	return []string{"LOOMATIC_LANE=adv-l", "HERDR_PANE_ID=w9:p5"}
}

func TestAForwardedLanesCheckpointsAreReadOnItsMachine(t *testing.T) {
	f := newForward(t)
	f.start("adv-x", []string{"--role", "advisor", "--model", "claude-a", "--effort", "high"})
	if record := f.peerRecord("adv-x"); record["role"] != "advisor" || record["role_class"] != "advise" {
		t.Fatal(record)
	}
	log := f.peer + "/adv-x/.meta/checkpoints"
	appendLine(log, `{"time": "2026-12-24T07:00:00+0100", "pane": "w1:p2", "kind": "decision", "text": "the owner: \"B\""}`)
	appendLine(log, `{"time": "2026-12-24T07:05:00+0100", "pane": "w1:p2", "kind": "alert", "text": "the host is down"}`)
	shown := f.lane([]string{"checkpoints", "adv-x", "--kind", "decision"})
	if shown.code != 0 || shown.stdout != "== 1  2026-12-24T07:00:00+0100  decision\nthe owner: \"B\"\n" {
		t.Fatal(shown)
	}
	if all := f.lane([]string{"checkpoints", "adv-x", "--json"}); all.code != 0 || !strings.Contains(all.stdout, `"kind": "alert"`) ||
		!strings.Contains(all.stdout, `"n": 2`) {
		t.Error(all)
	}
}

func TestAnAdvisorLanesStatusListsItsCoordinatorsLanesOnAnotherMachine(t *testing.T) {
	f := newForward(t)
	f.start("fix-x", nil)
	if pointer := readMap(t, f.lanes+"/fix-x/.meta/forward.json"); pointer["coordinator"] != "w9:p1" {
		t.Fatal(pointer)
	}
	inPane := localAdvisor(f)
	// a pending start of the coordinator's: the advisor's status never resolves it (no write, no SSH for it)
	pending := f.lanes + "/pend-y/.meta/forward-pending.json"
	writeLaneJSON(t, pending, map[string]any{"machine": "box2", "backend": "herdr", "target": "box2",
		"nonce": "0123456789abcdef0123456789abcdef", "branch": nil, "cwd": f.worktree, "coordinator": "w9:p1",
		"pending": 1.0})
	before := fileText(pending)
	calls := len(f.sshArgvs())
	shown := f.lane([]string{"status"}, inPane...)
	if shown.code != 0 || !strings.Contains(shown.stdout, "\nfix-x  ") || !strings.Contains(shown.stdout, "  on box2  ") ||
		!strings.Contains(shown.stdout, "\nadv-l  ") || strings.Contains(shown.stdout, "warning:") ||
		strings.Contains(shown.stdout, "pend-y") {
		t.Fatal(shown)
	}
	if fileText(pending) != before {
		t.Error("the pending pointer changed")
	}
	for _, argv := range f.sshArgvs()[calls:] {
		if strings.Contains(strings.Join(argv, " "), "pend-y") {
			t.Errorf("an SSH call for the pending start: %v", argv)
		}
	}
	// the coordinator's own status resolves it (the test sees a resolution)
	if root := f.lane([]string{"status"}); root.code != 0 || exists(pending) {
		t.Errorf("the coordinator's status: %v; pending kept %v", root, exists(pending))
	}
}

func TestAnAdvisorsForwardedResultReadDeliversNothingThere(t *testing.T) {
	f := newForward(t)
	f.start("fix-x", nil)
	inPane := localAdvisor(f)
	result := f.base + "/peer-result.md"
	os.WriteFile(result, []byte("the census\nRESULT: done\n"), 0o644)
	f.nameResult("fix-x", result)
	read := f.lane([]string{"result", "fix-x"}, inPane...)
	if read.code != 0 || !strings.Contains(read.stdout, "complete: ends with 'RESULT: done'") {
		t.Fatal(read)
	}
	if delivered := assignmentOf(f.peer, "fix-x")["delivered"]; delivered != nil {
		t.Errorf("the advisor's read was delivered there: %v", delivered)
	}
	if coordinator := f.lane([]string{"result", "fix-x"}); coordinator.code != 0 || assignmentOf(f.peer, "fix-x")["delivered"] == nil {
		t.Errorf("the coordinator's read: %v %v", coordinator, assignmentOf(f.peer, "fix-x"))
	}
}
