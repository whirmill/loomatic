package lane

// #470 PR 1 on a lane of another machine: `lane checkpoints` of a forwarded lane is read on its machine, and a start
// of role advisor forwarded there records its class there.

import (
	"strings"
	"testing"
)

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
