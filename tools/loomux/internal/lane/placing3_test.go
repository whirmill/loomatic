package lane

// Placement (#407, PR 3's re-review): one holder per branch however the reservations move, a placement error that
// fails closed (never around the holder, cap and --force rules), and a name or branch refused under the lock before
// any PLACEMENT record, the stays-here path included.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// placedOrigin is example-repo's origin as placement records it.
const placedOrigin = "github.com/example-user/example-repo"

// heldPlacing holds a placed start's reservation of lane in flight on machine (nil: this one) for branch of
// example-repo, as another `lane start` holds it while it places, until the returned release.
func heldPlacing(t *testing.T, lanes, lane string, machine any, branch string) func() {
	t.Helper()
	path := lanes + "/.admission/" + lane + ".1.cafe.json"
	os.MkdirAll(filepath.Dir(path), 0o755)
	data, _ := json.Marshal(map[string]any{"lane": lane, "pid": 1, "machine": machine, "t": 1, "placing": "cafe",
		"branch": branch, "origin": placedOrigin})
	os.WriteFile(path, data, 0o644)
	return lockFile(t, path)
}

// refusedUnplaced is whether run was refused with no PLACEMENT line, nothing made of lane here or on box2.
func (p *placed) refusedUnplaced(run laneRun, lane string) bool {
	return run.code == 1 && !strings.Contains(run.stdout, "PLACEMENT:") && p.placeRows(lane) == 0 &&
		!exists(p.lanes+"/"+lane+"/.meta/lane.json") && !exists(p.lanes+"/"+lane+"/.meta/forward.json") &&
		!exists(p.lanes+"/"+lane+"/.meta/forward-pending.json") && !exists(p.peer+"/"+lane+"/.meta/lane.json")
}

func TestABranchAnotherPlacedStartHasInFlightIsRefusedWhereverThatOneIs(t *testing.T) {
	p := newPlaced(t, placementTable)
	p.health(false, healthJSON("arm64", 1, 2)) // this machine in distress: a placed start's reservation moves on
	held := "if-b: --wt-branch feat/if is held by the start of if-a in flight here: one holder per branch"
	for _, at := range []any{"box2", nil} { // reserved on box2, or here: neither is a place to send it to
		release := heldPlacing(t, p.lanes, "if-a", at, "feat/if")
		before := p.sshCalls()
		refused := p.start("if-b", "feat/if")
		release()
		if !p.refusedUnplaced(refused, "if-b") || p.sshCalls() != before || !strings.Contains(refused.stderr, held) {
			t.Fatal("of two starts of one branch, the second is refused wherever the first one's reservation is", at,
				refused)
		}
	}
	// a start placement never moves (--local) is refused too: never a second holder here
	release := heldPlacing(t, p.lanes, "if-a", "box2", "feat/if")
	local := p.start("if-c", "feat/if", "--local")
	release()
	if !p.refusedUnplaced(local, "if-c") || !strings.Contains(local.stderr, "--wt-branch feat/if is held by the start of if-a") {
		t.Fatal(local)
	}
	// once that start has settled (nothing held it), the branch is free
	if done := p.start("if-d", "feat/if"); done.code != 0 {
		t.Fatal(done)
	}
}

func TestARexPlacedStartOfABranchInFlightOnTheHostIsRefused(t *testing.T) {
	r, here, env := newPlacedRex(t)
	heldPlacing(t, r.lanes, "ri-a", "box2", "feat/ri")
	refused := r.lane([]string{"start", "ri-b", "--role", "ops", "--cwd", here, "--wt-branch", "feat/ri"}, env...)
	if refused.code != 1 || strings.Contains(refused.stdout, "PLACEMENT:") ||
		!strings.Contains(refused.stderr, "ri-b: --wt-branch feat/ri is held by the start of ri-a in flight here: one holder per branch") ||
		exists(r.lanes+"/ri-b/.meta/forward.json") || exists(r.peerLanes+"/ri-b/.meta/lane.json") ||
		exists(r.lanes+"/ri-b/.meta/lane.json") || strings.Contains(fileText(r.sshLog), "ssh ") {
		t.Fatal(refused, fileText(r.sshLog))
	}
}

func TestConcurrentPlacedStartsOfOneBranchNeverHoldItOnTwoMachines(t *testing.T) {
	p := newPlaced(t, placementTable)
	p.health(false, healthJSON("arm64", 1, 2)) // this machine in distress: each start's reservation moves to box2
	answers := parallel([]string{"tw-a", "tw-b"}, func(lane string) laneRun { return p.start(lane, "feat/tw") })
	machines := map[string]bool{}
	for lane, run := range answers {
		if run.code != 0 {
			continue
		}
		switch {
		case exists(p.lanes + "/" + lane + "/.meta/lane.json"):
			machines["mac"] = true
		case exists(p.lanes + "/" + lane + "/.meta/forward.json"):
			machines[p.pointer(lane)["machine"].(string)] = true
		}
	}
	if len(machines) != 1 {
		t.Fatal("one branch is held on one machine, never two", machines, answers)
	}
}

// TestAReservationChecksTheBranchAndTheNameAgain: every move of a placement's reservation asks again, under the lock,
// who holds its branch and whether its name was recorded meanwhile.
func TestAReservationChecksTheBranchAndTheNameAgain(t *testing.T) {
	osTest(t, "it takes a flock(2) lock (heldPlacing)")
	state := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", state)
	resetCtx()
	t.Cleanup(resetCtx)
	lanes := state + "/lane"
	pending := lanes + "/rk-b/.meta/forward-pending.json"
	os.MkdirAll(filepath.Dir(pending), 0o755)
	writeJSONFile(t, pending, map[string]any{"machine": "box2", "nonce": "n1", "branch": "feat/rk", "cwd": "/there",
		"origin": placedOrigin, "pending": nowSeconds()})
	placingToken = "rk"
	p := &placing{args: &StartArgs{Name: "rk-a", WtBranch: "feat/rk"}, origin: placedOrigin}
	t.Cleanup(p.release)
	for _, label := range []string{"box3", ""} {
		if err := p.reserve(label); err == nil ||
			!strings.Contains(errText(err), "is held by the unconfirmed start of rk-b: one holder per branch") {
			t.Fatal("a reservation never moves the start away from the branch's holder", label, err)
		}
	}
	if err := p.reserve("box2"); err != nil {
		t.Fatal("the holder's machine takes it", err)
	}
	release := heldPlacing(t, lanes, "rk-c", "box2", "feat/rk")
	if err := p.reserve("box2"); err == nil || !strings.Contains(errText(err), "the start of rk-c in flight here") {
		t.Fatal("a start in flight holds the branch on every machine", err)
	}
	release()
	pointer := lanes + "/rk-a/.meta/forward.json"
	os.MkdirAll(filepath.Dir(pointer), 0o755)
	writeJSONFile(t, pointer, map[string]any{"machine": "box9", "pane_id": "w5:p1", "branch": "feat/x", "cwd": "/x"})
	if err := p.reserve("box2"); err == nil || !strings.Contains(errText(err), "rk-a") {
		t.Fatal("a name recorded since the placement began is refused at its next reservation", err)
	}
}

// failingEnvListing makes this machine's git fail to list a checkout's ignored files (box2's lists them).
func (p *placed) failingEnvListing() {
	real, err := exec.LookPath("git")
	if err != nil {
		p.t.Fatal(err)
	}
	writeScript(p.t, p.bin+"/git", "#!/bin/sh\nif [ -z \"$FAKE_ON_PEER\" ] && [ -n \"$FAKE_GIT_LS_FAIL\" ]; then\n"+
		"  case \" $* \" in *\" ls-files \"*\" --ignored \"*) echo 'fatal: cannot list' >&2; exit 128 ;; esac\nfi\n"+
		"exec "+real+" \"$@\"\n")
}

func TestAnEnvListingErrorHereNeverBypassesTheHolderCapOrForceRules(t *testing.T) {
	p := newPlaced(t, placementTable)
	p.failingEnvListing()
	if first := p.start("ef-a", "feat/ef-a"); first.code != 0 {
		t.Fatal(first)
	}
	p.capHere()
	// this machine 1 lane at its cap of 1, box2 none: box2 first; --force lifts the first choice's cap only
	forced := p.lane([]string{"start", "ef-b", "--role", "ops", "--cwd", p.here, "--wt-branch", "feat/ef-b", "--force"},
		p.sealed("FAKE_HERE_BUDGET=1", "FAKE_GIT_LS_FAIL=1")...)
	if !p.refusedUnplaced(forced, "ef-b") || !strings.Contains(forced.stderr, "of its cap 1") ||
		!strings.Contains(forced.stderr, "box2: not compared: its .env files cannot be listed here") {
		t.Fatal("--force never lifts this machine's cap when it is not the first choice", forced)
	}
	for _, lane := range []string{"ef-x", "ef-y"} {
		if there := p.start(lane, "feat/"+lane); there.code != 0 {
			t.Fatal(there)
		} else if machine, _ := placedOn(there); machine != "box2" {
			t.Fatal(there)
		}
	}
	// here 1 lane (1/1), box2 2 (2/2): this machine first, at its cap, then box2: refused with no PLACEMENT record
	capped := p.lane([]string{"start", "ef-c", "--role", "ops", "--cwd", p.here, "--wt-branch", "feat/ef-c"},
		p.sealed("FAKE_HERE_BUDGET=1", "FAKE_GIT_LS_FAIL=1")...)
	if !p.refusedUnplaced(capped, "ef-c") || !strings.Contains(capped.stderr, "of its cap 1") {
		t.Fatal("a refusal at the cap records no placement", capped)
	}
	// with room here (in distress: box2 is asked first), the start runs here, saying why box2 did not take it
	p.health(false, healthJSON("arm64", 1, 2))
	stays := p.lane([]string{"start", "ef-d", "--role", "ops", "--cwd", p.here, "--wt-branch", "feat/ef-d"},
		p.sealed("FAKE_GIT_LS_FAIL=1")...)
	if machine, line := placedOn(stays); stays.code != 0 || machine != "mac" ||
		!strings.Contains(line, "box2 (not compared: its .env files cannot be listed here") {
		t.Fatal(stays)
	}
	// a branch held on box2: never started here
	pointer := p.lanes + "/eh-a/.meta/forward.json"
	os.MkdirAll(filepath.Dir(pointer), 0o755)
	writeJSONFile(t, pointer, map[string]any{"machine": "box2", "pane_id": "w5:p1", "branch": "feat/eh", "cwd": p.there,
		"origin": placedOrigin})
	held := p.lane([]string{"start", "eh-b", "--role", "ops", "--cwd", p.here, "--wt-branch", "feat/eh"},
		p.sealed("FAKE_GIT_LS_FAIL=1")...)
	if held.code != 1 || !strings.Contains(held.stderr, "eh-b: --wt-branch feat/eh is held on box2") ||
		!strings.Contains(held.stderr, "one holder per branch") || exists(p.lanes+"/eh-b/.meta/lane.json") ||
		exists(p.base+"/wt-feat-eh") {
		t.Fatal("the branch's holder is never bypassed", held)
	}
}

func TestAStaysHereStartOfALiveAgentsNameRecordsNoPlacement(t *testing.T) {
	p := newPlaced(t, placementTable)
	os.WriteFile(p.base+"/started-la-a", nil, 0o644) // an agent named la-a runs here, with no record of it
	refused := p.start("la-a", "feat/la-a", "--local")
	if !p.refusedUnplaced(refused, "la-a") || !strings.Contains(refused.stderr, "an agent named la-a already runs") {
		t.Fatal(refused)
	}
}
