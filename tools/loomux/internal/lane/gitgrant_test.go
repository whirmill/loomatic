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

// #478 review B1: only a root coordinator, or a coordinator lane for a lane it started, writes a grant. A worker lane, a
// self-grant and a grant to a lane the caller did not start are refused, with the target's lane.json unchanged.
func TestOnlyARootOrTheStartingCoordinatorLaneGrants(t *testing.T) {
	s := newHerdrSub(t)
	if plain := s.start("plain-1", []string{"--kind", "claude", "--cwd", s.cwd, "--force"}); plain.code != 0 {
		t.Fatal(plain)
	}
	_, subEnv := s.startSub("sub-a", nil)
	_, childEnv := s.startChild(subEnv, "child-1", nil)
	recordText := func(lane string) string { return fileText(s.lanesDir + "/" + lane + "/.meta/lane.json") }
	grant := func(target string, env ...string) laneRun {
		return s.lane([]string{"brief", target, "--task", s.task, "--read-only", "--git-grant", "reset-hard"}, env...)
	}
	for _, item := range []struct {
		name, target string
		env          []string
		why          string
	}{
		{"a worker lane granting itself", "child-1", childEnv, "a lane cannot grant itself"},
		{"a worker lane granting another lane", "plain-1", childEnv, "it is no coordinator lane"},
		{"a worker lane granting its coordinator", "sub-a", childEnv, "it is no coordinator lane"},
		{"a coordinator lane granting itself", "sub-a", subEnv, "a lane cannot grant itself"},
		{"a coordinator lane granting a lane it did not start", "plain-1", subEnv, "plain-1 is not a lane it started"},
		{"an unnamed lane", "plain-1", []string{"LOOMATIC_LANE_GENERATION=g9"}, "it is no coordinator lane"},
	} {
		before := recordText(item.target)
		done := grant(item.target, item.env...)
		if done.code == 0 || !strings.Contains(done.stderr, item.why) || !strings.Contains(done.stderr, "nothing was written") ||
			strings.Contains(done.stdout, "brief:") {
			t.Errorf("%s: %v", item.name, done)
		}
		if after := recordText(item.target); after != before {
			t.Errorf("%s: lane.json changed:\n%s\n%s", item.name, before, after)
		}
	}
	// The coordinator lane grants the lane it started, and the root any lane; a brief without a grant stays free.
	if done := grant("child-1", subEnv...); done.code != 0 || !reflect.DeepEqual(s.record("child-1")["git_grant"], []any{"reset-hard"}) {
		t.Fatal("coordinator lane, its own child:", done)
	}
	if done := grant("plain-1"); done.code != 0 || !reflect.DeepEqual(s.record("plain-1")["git_grant"], []any{"reset-hard"}) {
		t.Fatal("root:", done)
	}
	if done := s.lane([]string{"brief", "plain-1", "--task", s.task, "--read-only"}, childEnv...); done.code != 0 {
		t.Fatal("a worker lane's brief without a grant:", done)
	}
}

func TestAWorkerLaneCannotGrantALaneThereEither(t *testing.T) {
	f := newForward(t)
	f.tables(fallbackRoutes, peerRoutes)
	if started := f.roleStartThere(); started.code != 0 {
		t.Fatal(started)
	}
	os.WriteFile(f.base+"/task.md", []byte("# Objective\nDo it.\n\n# Acceptance\nDone.\n"), 0o644)
	before := f.peerRecord("fix-x")
	refused := f.lane([]string{"brief", "fix-x", "--task", f.base + "/task.md", "--read-only", "--git-grant", "clean"},
		"LOOMATIC_LANE=wrk-1")
	if refused.code == 0 || !strings.Contains(refused.stderr, "refused inside lane wrk-1") {
		t.Fatal(refused)
	}
	if after := f.peerRecord("fix-x"); !reflect.DeepEqual(after, before) {
		t.Fatal("the record there changed", before, after)
	}
}
