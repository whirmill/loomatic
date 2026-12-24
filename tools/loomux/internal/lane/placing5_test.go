package lane

// Placement (#407, the review of PR 3's merge with develop): each holder's repository read from its own record (a
// relative cwd never reads the reader's directory; a placed pending pointer or remote flight keeps its origin), a
// branch here asked under the placement lock after its holder (placement keeps working after `lane fetch`), a settled
// holder's refusal naming its machine, a bounded .env listing, and a placement's flight kept while it is replaced.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

// anotherRepo is a repository of its own, whose branches of any name hold nothing of example-repo.
const anotherRepo = "github.com/other-user/other-repo"

// heldEntry holds an in-flight entry of lane (fields over a placed start's defaults) until the returned release.
func heldEntry(t *testing.T, lanes, lane string, fields map[string]any) func() {
	t.Helper()
	entry := map[string]any{"lane": lane, "pid": 1, "t": 1}
	for key, value := range fields {
		entry[key] = value
	}
	path := lanes + "/.admission/" + lane + ".1.beef.json"
	os.MkdirAll(filepath.Dir(path), 0o755)
	data, _ := json.Marshal(entry)
	os.WriteFile(path, data, 0o644)
	return lockFile(t, path)
}

// pendingOnBox2 writes lane's pending pointer on box2 for branch; origin nil records none (an explicit --machine
// start's).
func pendingOnBox2(t *testing.T, lanes, lane, branch string, origin any) {
	t.Helper()
	record := map[string]any{"machine": "box2", "nonce": "n-" + lane, "branch": branch, "cwd": "/there/" + lane,
		"pending": nowSeconds()}
	if origin != nil {
		record["origin"] = origin
	}
	path := lanes + "/" + lane + "/.meta/forward-pending.json"
	os.MkdirAll(filepath.Dir(path), 0o755)
	writeJSONFile(t, path, record)
}

// localOnlyCommit is a commit made only in repo (on no branch origin has).
func localOnlyCommit(t *testing.T, repo string) string {
	t.Helper()
	command := exec.Command("git", "-C", repo, "commit-tree", "HEAD^{tree}", "-p", "HEAD", "-m", "only here")
	command.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=t",
		"GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// Finding 1: a local placement reservation with a relative cwd ("." as given) is read by its recorded origin, never
// against the reading start's own working directory (the test's home, no repository): it holds its branch.
func TestAPlacementInFlightWithARelativeCwdHoldsItsBranch(t *testing.T) {
	p := newPlaced(t, placementTable)
	release := heldEntry(t, p.lanes, "rc-a", map[string]any{"machine": nil, "placing": "cafe", "branch": "feat/rc",
		"origin": placedOrigin, "cwd": "."})
	before := p.sshCalls()
	refused := p.start("rc-b", "feat/rc")
	release()
	if !p.refusedUnplaced(refused, "rc-b") || p.sshCalls() != before ||
		!strings.Contains(refused.stderr, "--wt-branch feat/rc is held by the start of rc-a in flight here") {
		t.Fatal("a placement in flight here holds its branch whatever directory its cwd is relative to", refused)
	}
}

func TestARexPlacementInFlightWithARelativeCwdHoldsItsBranch(t *testing.T) {
	r, here, env := newPlacedRex(t)
	release := heldEntry(t, r.lanes, "rr-a", map[string]any{"machine": nil, "placing": "cafe", "branch": "feat/rr",
		"origin": placedOrigin, "cwd": "."})
	refused := r.lane([]string{"start", "rr-b", "--role", "ops", "--cwd", here, "--wt-branch", "feat/rr"}, env...)
	release()
	if refused.code != 1 || strings.Contains(refused.stdout, "PLACEMENT:") ||
		!strings.Contains(refused.stderr, "--wt-branch feat/rr is held by the start of rr-a in flight here") ||
		exists(r.lanes+"/rr-b/.meta/forward.json") || exists(r.peerLanes+"/rr-b/.meta/lane.json") ||
		strings.Contains(fileText(r.sshLog), "ssh ") {
		t.Fatal("a placement in flight here holds its branch on the Rex host's side too", refused, fileText(r.sshLog))
	}
}

// Finding 1: the reservation here records its checkout absolute, as Start's own entry does (on either backend's fake).
func TestAPlacementReservationHereRecordsItsCheckoutAbsolute(t *testing.T) {
	for _, name := range []string{"rex", "herdr"} {
		t.Run(name, func(t *testing.T) {
			newEngine(t, name)
			resetCtx()
			LauncherBackend, placingToken = name, "ra"
			repo := t.TempDir()
			os.MkdirAll(repo+"/sub", 0o755)
			t.Chdir(repo)
			p := &placing{args: &StartArgs{Name: "ra-a", WtBranch: "feat/ra", Cwd: "./sub"}, origin: placedOrigin}
			t.Cleanup(p.release)
			if err := p.reserve(""); err != nil {
				t.Fatal(err)
			}
			if cwd := readJSON(p.flight.Path).Str("cwd"); cwd != realpath(repo+"/sub") {
				t.Fatal("a reservation here records its checkout absolute, never as given", cwd)
			}
		})
	}
	if origin, known := flightOrigin(jsonObject(map[string]any{"cwd": "sub", "origin": nil})); known {
		t.Fatal("a relative cwd with no origin recorded is unknown (fail closed), never this directory's", origin)
	}
}

// Finding 2: after `lane fetch` the branch is here too while its left-behind record holds it on box2: placement
// still follows the record there.
func TestAPlacementFollowsALeftBehindRecordAfterLaneFetch(t *testing.T) {
	p := newPlaced(t, placementTable)
	leftOnBox2(t, p.lanes, "lf-a", "feat/lf", placedOrigin, p.base+"/wt-feat-lf")
	gitIn(t, "-C", p.here, "branch", "-q", "feat/lf", "main") // what `lane fetch lf-a` leaves here
	done := p.start("lf-b", "feat/lf")
	machine, line := placedOn(done)
	if done.code != 0 || machine != "box2" || !strings.Contains(line, "the left-behind record of lane lf-a") ||
		exists(p.lanes+"/lf-b/.meta/lane.json") || p.pointer("lf-b")["machine"] != "box2" {
		t.Fatal("a branch fetched here still goes to its left-behind record's machine", done)
	}
}

func TestARexPlacementFollowsALeftBehindRecordAfterLaneFetch(t *testing.T) {
	r, here, env := newPlacedRex(t)
	leftOnBox2(t, r.lanes, "rf-a", "feat/rf", placedOrigin, r.tmp+"/wt-feat-rf")
	gitIn(t, "-C", here, "branch", "-q", "feat/rf", "main")
	done := r.lane([]string{"start", "rf-b", "--role", "ops", "--cwd", here, "--wt-branch", "feat/rf"}, env...)
	if machine, line := placedOn(done); done.code != 0 || machine != "box2" ||
		!strings.Contains(line, "the left-behind record of lane rf-a") || exists(r.lanes+"/rf-b/.meta/lane.json") ||
		!exists(r.peerLanes+"/rf-b/.meta/lane.json") {
		t.Fatal("a branch fetched here still goes to the Rex host its left-behind record names", done)
	}
}

// Finding 2: a start that must stay here (its --base only here) of a branch settled on box2 is refused naming box2,
// never told to wait for a start that has settled.
func TestAStartStayingHereOfABranchSettledElsewhereNamesItsMachine(t *testing.T) {
	p := newPlaced(t, placementTable)
	leftOnBox2(t, p.lanes, "lm-a", "feat/lm", placedOrigin, p.base+"/wt-feat-lm")
	refused := p.start("lm-b", "feat/lm", "--base", localOnlyCommit(t, p.here))
	if !p.refusedUnplaced(refused, "lm-b") ||
		!strings.Contains(refused.stderr, "is held by the left-behind record of lane lm-a: one holder per branch") ||
		!strings.Contains(refused.stderr, "it holds it on box2: start it there (--machine box2)") ||
		strings.Contains(refused.stderr, "once that start has settled") {
		t.Fatal("a settled holder's refusal names its machine", refused)
	}
}

// Finding 3: a placed pending pointer or a remote placement in flight of another repository holds nothing of this
// one; one that records no origin (an explicit --machine start's) still holds its branch name (fail closed).
func TestAPlacedHolderOnAnotherMachineIsToldByItsOrigin(t *testing.T) {
	p := newPlaced(t, placementTable)
	pendingOnBox2(t, p.lanes, "po-a", "feat/po", anotherRepo)
	if done := p.start("po-b", "feat/po"); done.code != 0 {
		t.Fatal(done)
	} else if machine, _ := placedOn(done); machine != "mac" {
		t.Fatal("another repository's pending pointer never moves a start", done)
	}
	release := heldEntry(t, p.lanes, "pf-a", map[string]any{"machine": "box2", "placing": "cafe",
		"branch": "feat/pf", "origin": anotherRepo, "cwd": "/there/pf-a"})
	done := p.start("pf-b", "feat/pf")
	release()
	if machine, _ := placedOn(done); done.code != 0 || machine != "mac" {
		t.Fatal("another repository's placement in flight on box2 never refuses a start", done)
	}
	// no origin recorded: it may be this repository's
	release = heldEntry(t, p.lanes, "pg-a", map[string]any{"machine": "box2", "branch": "feat/pg", "cwd": "/there"})
	refused := p.start("pg-b", "feat/pg")
	release()
	if !p.refusedUnplaced(refused, "pg-b") || !strings.Contains(refused.stderr, "the start of pg-a in flight") {
		t.Fatal("a start in flight on box2 with no origin recorded holds its branch", refused)
	}
	pendingOnBox2(t, p.lanes, "pn-a", "feat/pn", nil)
	unknown := p.start("pn-b", "feat/pn")
	if machine, _ := placedOn(unknown); unknown.code == 0 && machine != "box2" {
		t.Fatal("a pending pointer with no origin recorded holds its branch on box2: never a second holder here",
			unknown)
	}
}

func TestARexPlacedHolderOnTheHostIsToldByItsOrigin(t *testing.T) {
	r, here, env := newPlacedRex(t)
	pendingOnBox2(t, r.lanes, "ro-a", "feat/ro", anotherRepo)
	done := r.lane([]string{"start", "ro-b", "--role", "ops", "--cwd", here, "--wt-branch", "feat/ro"}, env...)
	if machine, _ := placedOn(done); done.code != 0 || machine != "mac" {
		t.Fatal("another repository's pending pointer on the Rex host never moves a start", done)
	}
	release := heldEntry(t, r.lanes, "rp-a", map[string]any{"machine": "box2", "placing": "cafe",
		"branch": "feat/rp", "origin": anotherRepo, "cwd": "/there/rp-a"})
	done = r.lane([]string{"start", "rp-b", "--role", "ops", "--cwd", here, "--wt-branch", "feat/rp"}, env...)
	release()
	if machine, _ := placedOn(done); done.code != 0 || machine != "mac" {
		t.Fatal("another repository's placement in flight to the Rex host never refuses a start", done)
	}
	release = heldEntry(t, r.lanes, "rq-a", map[string]any{"machine": "box2", "branch": "feat/rq", "cwd": "/there"})
	refused := r.lane([]string{"start", "rq-b", "--role", "ops", "--cwd", here, "--wt-branch", "feat/rq"}, env...)
	release()
	if refused.code != 1 || strings.Contains(refused.stdout, "PLACEMENT:") ||
		!strings.Contains(refused.stderr, "the start of rq-a in flight") || exists(r.lanes+"/rq-b/.meta/lane.json") {
		t.Fatal("a start in flight to the Rex host with no origin recorded holds its branch", refused)
	}
}

// Finding 4: the .env files' listing is bounded like every other git call: a wedged git fails, never hangs.
func TestTheEnvListingsGitIsBounded(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process")
	bin := t.TempDir()
	writeScript(t, bin+"/git", "#!/bin/sh\nexec sleep 30\n")
	t.Setenv("PATH", gokit.SystemPath(bin))
	saved := envGitTimeout
	envGitTimeout = 300 * time.Millisecond
	t.Cleanup(func() { envGitTimeout = saved })
	began := time.Now()
	_, _, err := envGit(t.TempDir(), "ls-files", "--others", "--ignored", "--exclude-standard")
	if took := time.Since(began); err == nil || took > 10*time.Second {
		t.Fatal("a wedged git of the .env listing fails within its bound", err, took)
	}
}

// Finding 5: a placement's reservation moves with its old flight held until the new one exists; a move that fails
// keeps the old one (never a moment with this start counted out).
func TestAMovingReservationKeepsItsFlightUntilTheNewOneExists(t *testing.T) {
	state := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", state)
	resetCtx()
	t.Cleanup(resetCtx)
	placingToken = "mv"
	t.Cleanup(func() { placingToken = "" })
	p := &placing{args: &StartArgs{Name: "mv-a", WtBranch: "feat/mv"}, origin: placedOrigin}
	t.Cleanup(p.release)
	if err := p.reserve("box2"); err != nil {
		t.Fatal(err)
	}
	old := p.flight.Path
	os.Chmod(FlightsDir(), 0o555) // no new entry can be made
	err := p.reserve("box3")
	os.Chmod(FlightsDir(), 0o755)
	if err == nil || !flightHeld(old) || p.flight == nil || p.flight.Path != old || p.at != "box2" {
		t.Fatal("a reservation that cannot move keeps the one it has", err, flightHeld(old))
	}
	if err := p.reserve("box3"); err != nil {
		t.Fatal(err)
	}
	if flightHeld(old) || exists(old) || len(InFlight("box3", "")) != 1 || len(InFlight("box2", "")) != 0 {
		t.Fatal("a moved reservation releases the old one once the new one exists", FlightEntries(false))
	}
}
