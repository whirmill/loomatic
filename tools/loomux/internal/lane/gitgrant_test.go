package lane

// lane brief --git-grant (#478): the brief names the destructive git forms it grants and records them in the lane's
// start record (git_grant), where the lane guard reads them; a brief without one records an empty grant; an unknown
// form is a usage error; a forwarded lane's brief carries the grant to the record on the lane's machine.

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestBriefRecordsItsGitGrant(t *testing.T) {
	l := newLifecycle(t)
	l.started("lane-g")
	done := l.brief("lane-g", "", []string{"--read-only", "--git-grant", "force-push", "--git-grant", "reset-hard",
		"--git-grant", "force-push"})
	record := l.record("lane-g")
	if done.code != 0 || !reflect.DeepEqual(record["git_grant"], []any{"reset-hard", "force-push"}) {
		t.Fatal(done, record["git_grant"])
	}
	if text := fileText(record["brief"].(string)); !strings.Contains(text, "- Destructive git granted: reset-hard, force-push\n") {
		t.Error(text)
	}
	// A new brief without a grant replaces it with none, and names none.
	done = l.brief("lane-g", "", []string{"--read-only"})
	record = l.record("lane-g")
	if done.code != 0 || !reflect.DeepEqual(record["git_grant"], []any{}) ||
		strings.Contains(fileText(record["brief"].(string)), "Destructive git") {
		t.Fatal(done, record["git_grant"])
	}
	// An unknown form is a usage error, and changes nothing.
	if bad := l.brief("lane-g", "", []string{"--read-only", "--git-grant", "rebase"}); bad.code != 2 ||
		!strings.Contains(bad.stderr, "invalid choice") {
		t.Error(bad)
	}
	if record := l.record("lane-g"); !reflect.DeepEqual(record["git_grant"], []any{}) {
		t.Error(record["git_grant"])
	}
}

func TestAForwardedBriefCarriesItsGitGrantThere(t *testing.T) {
	f := newForward(t)
	f.tables(fallbackRoutes, peerRoutes)
	if started := f.roleStartThere(); started.code != 0 {
		t.Fatal(started)
	}
	os.WriteFile(f.base+"/task.md", []byte("# Objective\nDo it.\n\n# Acceptance\nDone.\n"), 0o644)
	if briefed := f.lane([]string{"brief", "fix-x", "--task", f.base + "/task.md", "--writes", "src", "--branch", "feat/x",
		"--git-grant", "clean"}); briefed.code != 0 {
		t.Fatal(briefed)
	}
	if there := f.peerRecord("fix-x"); !reflect.DeepEqual(there["git_grant"], []any{"clean"}) {
		t.Fatal(there["git_grant"])
	}
}
