package lane

// Placement (#407, PR 3 on develop): one holder rule for placement and for a start's own refusal (branchHolders, so
// placement follows a left-behind record too), and a branch made here while a placed start checked it is seen under
// the placement lock, on Herdr and on a Rex host.

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// leftOnBox2 writes a left-behind record of lane on box2 for branch of origin (known).
func leftOnBox2(t *testing.T, lanes, lane, branch, origin, path string) {
	t.Helper()
	os.MkdirAll(lanes+"/.left-behind", 0o755)
	writeJSONFile(t, lanes+"/.left-behind/"+lane+".json", map[string]any{"lane": lane, "machine": "box2",
		"branch": branch, "path": path, "origin": origin, "origin_known": true, "commit": nil, "left": 1.0})
}

func TestPlacementFollowsALeftBehindRecordOfItsBranch(t *testing.T) {
	p := newPlaced(t, placementTable)
	// this repository's branch left on box2: the start goes there (this machine, first, would refuse it), never here
	leftOnBox2(t, p.lanes, "lb-a", "feat/lb", placedOrigin, p.base+"/wt-feat-lb")
	done := p.start("lb-b", "feat/lb")
	machine, line := placedOn(done)
	if done.code != 0 || machine != "box2" || !strings.Contains(line, "the left-behind record of lane lb-a") ||
		exists(p.lanes+"/lb-b/.meta/lane.json") || p.pointer("lb-b")["machine"] != "box2" {
		t.Fatal("placement follows the branch's left-behind record, the holder a start here is refused by", done)
	}
	// another repository's branch of that name holds nothing of this one: this machine first again, as ever
	leftOnBox2(t, p.lanes, "lo-a", "feat/lo", "github.com/other-user/other-repo", p.base+"/wt-other")
	if other := p.start("lo-b", "feat/lo"); other.code != 0 {
		t.Fatal(other)
	} else if machine, _ := placedOn(other); machine != "mac" {
		t.Fatal("a record of another repository never moves a start", other)
	}
}

func TestARexPlacementFollowsALeftBehindRecordOfItsBranch(t *testing.T) {
	r, here, env := newPlacedRex(t)
	leftOnBox2(t, r.lanes, "rl-a", "feat/rl", placedOrigin, r.tmp+"/wt-feat-rl")
	done := r.lane([]string{"start", "rl-b", "--role", "ops", "--cwd", here, "--wt-branch", "feat/rl"}, env...)
	if machine, line := placedOn(done); done.code != 0 || machine != "box2" ||
		!strings.Contains(line, "the left-behind record of lane rl-a") || exists(r.lanes+"/rl-b/.meta/lane.json") ||
		!exists(r.peerLanes+"/rl-b/.meta/lane.json") {
		t.Fatal("placement follows the branch's left-behind record to the Rex host", done)
	}
}

// branchMakingGit makes branch in repo here (never on the peer) when placement asks whether origin has the --base
// commit: the moment a start here makes that branch and settles, between placement's first look and its lock.
func branchMakingGit(t *testing.T, bin, repo, branch string) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	writeScript(t, bin+"/git", "#!/bin/sh\nif [ -z \"$FAKE_ON_PEER\" ]; then\n  case \" $* \" in *\" for-each-ref \"*\" --contains \"*)\n"+
		"    "+real+" -C '"+repo+"' branch -q '"+branch+"' main 2>/dev/null ;;\n  esac\nfi\nexec "+real+" \"$@\"\n")
}

func TestABranchMadeHereWhileAPlacedStartChecksItKeepsItHere(t *testing.T) {
	p := newPlaced(t, placementTable)
	if first := p.start("tt-a", "feat/tt-a"); first.code != 0 { // one lane here: box2 comes first now
		t.Fatal(first)
	} else if machine, _ := placedOn(first); machine != "mac" {
		t.Fatal(first)
	}
	branchMakingGit(t, p.bin, p.here, "feat/tt")
	before := p.sshCalls()
	done := p.start("tt-b", "feat/tt", "--base", "main")
	machine, line := placedOn(done)
	if done.code != 0 || machine != "mac" || !strings.Contains(line, "branch feat/tt is here") ||
		exists(p.lanes+"/tt-b/.meta/forward.json") || exists(p.peer+"/tt-b/.meta/lane.json") ||
		p.sshCalls() != before {
		t.Fatal("a branch made here before the placement lock holds it here: never a second holder on box2", done,
			fileText(p.calls))
	}
}

func TestARexBranchMadeHereWhileAPlacedStartChecksItKeepsItHere(t *testing.T) {
	r, here, env := newPlacedRex(t)
	if first := r.lane([]string{"start", "rt-a", "--role", "ops", "--cwd", here, "--wt-branch", "feat/rt-a"}, env...); first.code != 0 {
		t.Fatal(first)
	} else if machine, _ := placedOn(first); machine != "mac" {
		t.Fatal(first)
	}
	branchMakingGit(t, r.bin, here, "feat/rt")
	done := r.lane([]string{"start", "rt-b", "--role", "ops", "--cwd", here, "--wt-branch", "feat/rt", "--base", "main"},
		env...)
	if machine, line := placedOn(done); done.code != 0 || machine != "mac" ||
		!strings.Contains(line, "branch feat/rt is here") || exists(r.lanes+"/rt-b/.meta/forward.json") ||
		exists(r.peerLanes+"/rt-b/.meta/lane.json") || strings.Contains(fileText(r.sshLog), "ssh ") {
		t.Fatal("a branch made here before the placement lock holds it here: never a second holder on the Rex host",
			done, fileText(r.sshLog))
	}
}
