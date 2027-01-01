package lane

// A retry-safe `lane start --machine` (#407, PR 1): the pending pointer, the name-keyed reservation, the target's
// `created: false`, its origin/<ref> fetch and its refusal of a --base other than an existing branch's commit, and the
// interface a start needs on both machines.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func (f *forward) pendingPath(lane string) string {
	return f.lanes + "/" + lane + "/.meta/forward-pending.json"
}

// startArgsOn is `lane start lane --kind claude --cwd cwd --machine box2` plus flags.
func startArgsOn(lane, cwd string, flags ...string) []string {
	return append([]string{"start", lane, "--kind", "claude", "--cwd", cwd, "--machine", "box2"}, flags...)
}

// trailerOf is the trailer a `lane forwarded` run printed (nil for none).
func trailerOf(out laneRun) map[string]any {
	for _, line := range strings.Split(out.stdout, "\n") {
		if rest, ok := strings.CutPrefix(line, Trailer); ok {
			found := map[string]any{}
			json.Unmarshal([]byte(rest), &found)
			return found
		}
	}
	return nil
}

func TestACutOffForwardedStartLeavesAPendingPointerThatHoldsItsNameUntilStatusResolvesIt(t *testing.T) {
	f := newForward(t)
	hung := f.lane(startArgsOn("fix-x", f.worktree), "FAKE_HANG=1", "LANE_FORWARD_TIMEOUT_S=1")
	if hung.code != 1 || !strings.Contains(hung.stderr, "did not finish within 1 s") ||
		!strings.Contains(hung.stderr, "The start of fix-x on box2 is not confirmed: its pending pointer here holds the name") ||
		exists(f.lanes+"/fix-x/.meta/forward.json") {
		t.Fatal(hung)
	}
	pending := readMap(t, f.pendingPath("fix-x"))
	if pending["machine"] != "box2" || pending["cwd"] != f.worktree || pending["coordinator"] != "w9:p1" ||
		!regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(textOf(pending["nonce"])) || pending["pending"] == nil {
		t.Fatal(pending)
	}
	calls := len(f.sshArgvs())
	for _, again := range [][]string{startArgsOn("fix-x", f.worktree), {"start", "fix-x", "--kind", "claude", "--cwd", f.worktree}} {
		refused := f.lane(again)
		if refused.code != 1 || !strings.Contains(refused.stderr, "fix-x: a start forwarded to box2 is not confirmed") ||
			!strings.Contains(refused.stderr, "lane status resolves it") {
			t.Error(again, refused)
		}
	}
	if len(f.sshArgvs()) != calls || exists(f.peer+"/fix-x/.meta/lane.json") {
		t.Fatal("a second start went out", f.sshArgvs())
	}
	status := f.lane([]string{"status"})
	if status.code != 0 || !strings.Contains(status.stdout+status.stderr,
		"fix-x: its start forwarded to box2 made no lane there: its pending pointer is dropped") || exists(f.pendingPath("fix-x")) {
		t.Fatal(status)
	}
	f.start("fix-x", nil)
	if !exists(f.lanes+"/fix-x/.meta/forward.json") || exists(f.pendingPath("fix-x")) {
		t.Fatal("no pointer after the start")
	}
}

func TestADroppedConnectionAfterTheStartRanThereIsConfirmedByStatusNotStartedAgain(t *testing.T) {
	f := newForward(t)
	drop := f.base + "/drop-once"
	os.WriteFile(drop, nil, 0o644)
	dropped := f.lane(startArgsOn("fix-x", f.worktree), "FAKE_SSH_DROP="+drop)
	if dropped.code != 1 || !strings.Contains(dropped.stderr, "is not reachable over SSH") ||
		!strings.Contains(dropped.stderr, "The start of fix-x on box2 is not confirmed") || exists(f.lanes+"/fix-x/.meta/forward.json") {
		t.Fatal(dropped)
	}
	pending, there := readMap(t, f.pendingPath("fix-x")), f.peerRecord("fix-x")
	if there["start_nonce"] == nil || there["start_nonce"] != pending["nonce"] {
		t.Fatal(pending, there)
	}
	if again := f.lane(startArgsOn("fix-x", f.worktree)); again.code != 1 || !strings.Contains(again.stderr, "is not confirmed") {
		t.Fatal(again)
	}
	status := f.lane([]string{"status"})
	if status.code != 0 || !strings.Contains(status.stdout+status.stderr, "fix-x: its start forwarded to box2 is confirmed: it runs there") ||
		!strings.Contains(status.stdout, "fix-x  "+textOf(there["pane_id"])+"  on box2  claude") || exists(f.pendingPath("fix-x")) {
		t.Fatal(status)
	}
	pointer := f.pointer("fix-x")
	if pointer["pane_id"] != there["pane_id"] || pointer["generation"] != there["generation"] || pointer["machine"] != "box2" {
		t.Fatal(pointer, there)
	}
	tabs := 0
	for _, line := range f.peerCalls() {
		if strings.Contains(line, "tab create") {
			tabs++
		}
	}
	if tabs != 1 {
		t.Fatal("started twice there", f.peerCalls())
	}
}

func TestAnUnreachableMachineDropsThePendingPointerAndClosingAPendingStartThatMadeNothingFreesTheName(t *testing.T) {
	f := newForward(t)
	if down := f.lane(startArgsOn("fix-x", f.worktree), "FAKE_SSH_DOWN=1"); down.code != 1 || exists(f.pendingPath("fix-x")) {
		t.Fatal("ssh never connected, yet the name stays held", down)
	}
	if hung := f.lane(startArgsOn("fix-x", f.worktree), "FAKE_HANG=1", "LANE_FORWARD_TIMEOUT_S=1"); hung.code != 1 || !exists(f.pendingPath("fix-x")) {
		t.Fatal(hung)
	}
	if unanswered := f.lane([]string{"close", "fix-x"}, "FAKE_SSH_DOWN=1"); unanswered.code != 1 ||
		!strings.Contains(unanswered.stdout, "its start forwarded to box2 is not confirmed and stays pending, nothing was closed") ||
		!exists(f.pendingPath("fix-x")) {
		t.Fatal(unanswered)
	}
	closed := f.lane([]string{"close", "fix-x"})
	if closed.code != 0 || !strings.Contains(closed.stdout, "fix-x: its start forwarded to box2 made no lane there: its pending pointer is dropped") ||
		exists(f.pendingPath("fix-x")) {
		t.Fatal(closed)
	}
}

// holdFlight is another start attempt of lane in flight here: its entry, flock-ed by this test until it ends.
func holdFlight(t *testing.T, lanes, lane string) {
	directory := lanes + "/.admission"
	os.MkdirAll(directory, 0o755)
	path := directory + "/" + lane + ".1.cafe.json"
	os.WriteFile(path, []byte(`{"lane": "`+lane+`", "pid": 1, "machine": null, "t": 1}`), 0o644)
	fd, err := syscall.Open(path, syscall.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Close(fd) })
}

func TestAForwardedStartReservesItsNameAndBranchAgainstEveryOtherStartHere(t *testing.T) {
	f := newForward(t)
	holdFlight(t, f.lanes, "fix-x")
	refused := f.lane(startArgsOn("fix-x", f.worktree))
	if refused.code != 1 || !strings.Contains(refused.stderr, "another lane start or close of fix-x is running or already recorded it") ||
		len(f.sshArgvs()) != 0 || exists(f.pendingPath("fix-x")) {
		t.Fatal(refused, f.sshArgvs())
	}
	hung := f.spawn(startArgsOn("fix-y", f.worktree, "--wt-branch", "feat/y"), "FAKE_HANG=1", "LANE_FORWARD_TIMEOUT_S=30")
	var entry map[string]any
	if !waitUntil(20*time.Second, func() bool {
		found, _ := filepath.Glob(globEscape(f.lanes) + "/.admission/fix-y.*.json")
		if len(found) == 1 {
			entry = map[string]any{}
			json.Unmarshal([]byte(fileText(found[0])), &entry)
		}
		return entry["lane"] == "fix-y" && exists(f.pendingPath("fix-y"))
	}) {
		t.Fatal("no in-flight entry", hung.running())
	}
	if entry["machine"] != "box2" || entry["branch"] != "feat/y" || entry["cwd"] != f.worktree {
		t.Fatal(entry)
	}
	other := f.lane(startArgsOn("fix-z", f.worktree, "--wt-branch", "feat/y"))
	if other.code != 1 || !strings.Contains(other.stderr, "fix-z: --wt-branch feat/y in "+f.worktree+" on box2 is held by") {
		t.Fatal(other)
	}
	if local := f.lane([]string{"start", "fix-y", "--kind", "claude", "--cwd", f.worktree}); local.code != 1 ||
		!strings.Contains(local.stderr, "fix-y") || exists(f.lanes+"/fix-y/.meta/lane.json") {
		t.Fatal(local)
	}
}

func TestATargetRefusalBeforeAnythingIsMadeCarriesCreatedFalseAndALaterFailureNever(t *testing.T) {
	f := newForward(t)
	route := map[string]any{"role": nil, "routed": nil, "explicit": []any{}, "nonce": strings.Repeat("cd", 16)}
	before := f.forwardedThere([]string{"start", "fix-x", "--kind", "claude", "--cwd", f.base + "/absent"}, route, nil)
	if trailer := trailerOf(before); before.code == 0 || trailer == nil || trailer["created"] != false {
		t.Fatal(trailer, before)
	}
	repo := gitRepo(t, f.base+"/repo", "") // no wt on box2's PATH: the start fails after its workspace step
	after := f.forwardedThere([]string{"start", "fix-y", "--kind", "claude", "--cwd", repo, "--wt-branch", "feat/y"}, route, nil)
	if trailer := trailerOf(after); after.code == 0 || trailer == nil || !strings.Contains(after.stderr, "wt (Worktrunk) is not installed") {
		t.Fatal(trailer, after)
	} else if _, said := trailer["created"]; said {
		t.Fatal("created said after the start made something", trailer)
	}
	caller := f.lane(startArgsOn("fix-x", f.base+"/absent"))
	if caller.code != 1 || !strings.Contains(caller.stderr, "is not a directory on this machine; nothing was created there") ||
		exists(f.pendingPath("fix-x")) {
		t.Fatal(caller)
	}
	if bad := f.forwardedThere([]string{"start", "fix-x", "--kind", "claude", "--cwd", f.worktree},
		map[string]any{"explicit": []any{}, "nonce": "not-hex"}, nil); bad.code == 0 || !strings.Contains(bad.stderr, "invalid start nonce") {
		t.Fatal(bad)
	}
}

// commitIn is a new commit in repo: its id.
func commitIn(t *testing.T, repo, message string) string {
	gitIn(t, "-C", repo, "commit", "-q", "--allow-empty", "-m", message)
	return revOf(t, repo, "HEAD")
}

func revOf(t *testing.T, repo, rev string) string {
	command := exec.Command("git", "-C", repo, "rev-parse", rev)
	command.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	out, err := command.Output()
	if err != nil {
		t.Fatal(rev, err)
	}
	return strings.TrimSpace(string(out))
}

func TestAForwardedStartFetchesItsOriginBaseThereBeforeTheWorktree(t *testing.T) {
	w := newForwardWriter(t)
	origin, seed, clone := w.base+"/origin.git", w.base+"/seed", w.base+"/clone"
	gitIn(t, "init", "-q", "--bare", "-b", "main", origin)
	gitIn(t, "clone", "-q", origin, seed)
	gitIn(t, "-C", seed, "checkout", "-q", "-b", "main")
	commitIn(t, seed, "one")
	gitIn(t, "-C", seed, "push", "-q", "origin", "main")
	gitIn(t, "clone", "-q", origin, clone)
	newer := commitIn(t, seed, "two")
	gitIn(t, "-C", seed, "push", "-q", "origin", "main")
	if revOf(t, clone, "refs/remotes/origin/main") == newer {
		t.Fatal("the clone is not behind")
	}
	started := w.lane(startArgsOn("fix-x", clone, "--wt-branch", "feat/y", "--base", "origin/main"), "FAKE_WT_DIR="+w.base)
	if started.code != 0 || revOf(t, clone, "refs/remotes/origin/main") != newer {
		t.Fatal(started, revOf(t, clone, "refs/remotes/origin/main"))
	}
	if !strings.Contains(fileText(w.calls), "--create feat/y --base origin/main") {
		t.Fatal(fileText(w.calls))
	}
	missing := w.lane(startArgsOn("fix-y", clone, "--wt-branch", "feat/z", "--base", "origin/nowhere"), "FAKE_WT_DIR="+w.base)
	if missing.code != 1 || !strings.Contains(missing.stderr, "--base origin/nowhere: origin has no branch nowhere") ||
		!strings.Contains(missing.stderr, "nothing was created there") || strings.Contains(fileText(w.calls), "feat/z") {
		t.Fatal(missing)
	}
}

func TestAForwardedStartRefusesABaseOtherThanItsExistingBranchsCommit(t *testing.T) {
	w := newForwardWriter(t)
	gitIn(t, "-C", w.repo, "checkout", "-q", "-b", "main")
	first := commitIn(t, w.repo, "one")
	gitIn(t, "-C", w.repo, "branch", "feat/x")
	second := commitIn(t, w.repo, "two")
	calls := len(w.lines())
	moved := w.lane(startArgsOn("fix-y", w.repo, "--wt-branch", "feat/x", "--base", "main"), "FAKE_WT_DIR="+w.base)
	if moved.code != 1 || !strings.Contains(moved.stderr, "--wt-branch feat/x already exists in "+w.repo+" at "+first[:12]+", and --base main is "+
		second[:12]+": a forwarded start neither moves the branch nor ignores --base") || !strings.Contains(moved.stderr, "nothing was created there") ||
		exists(w.lanes+"/fix-y/.meta/forward.json") || exists(w.pendingPath("fix-y")) {
		t.Fatal(moved)
	}
	for _, line := range w.lines()[calls:] {
		if strings.HasPrefix(line, "wt ") || strings.Contains(line, "tab create") {
			t.Fatal("something was made", line)
		}
	}
	same := w.lane(startArgsOn("fix-z", w.repo, "--wt-branch", "feat/x", "--base", first), "FAKE_WT_DIR="+w.base)
	if same.code != 0 || revOf(t, w.repo, "refs/heads/feat/x") != first {
		t.Fatal(same)
	}
}

func TestAStartNeedsTheNewInterfaceOnBothMachinesWhileOtherCommandsStillServeTheOld(t *testing.T) {
	f := newForward(t)
	f.start("fix-x", nil)
	old := strconv.Itoa(ForwardInterfaceFloor)
	f.withConstants(map[string]any{"mux_lane.forwarding.REMOTE_TOOL": "other-lane"}, func() {
		refused := f.lane(startArgsOn("fix-y", f.worktree), "FAKE_INTERFACE="+old)
		if refused.code != 1 || !strings.Contains(refused.stderr, "box2 speaks forwarding interface "+old+", this machine "+strconv.Itoa(ForwardInterface())+": sync the mux "+
			"component on box2") || exists(f.pendingPath("fix-y")) || exists(f.peer+"/fix-y") {
			t.Error(refused)
		}
		if read := f.lane([]string{"read", "fix-x"}, "FAKE_INTERFACE="+old); read.code != 0 {
			t.Error("an older target stopped answering for its lane", read)
		}
	})
	oldCaller := runProgram(t, f.bin+"/other-lane", startArgsOn("fix-y", f.worktree), f.env("FAKE_INTERFACE="+old))
	if oldCaller.code != 1 || !strings.Contains(oldCaller.stdout+oldCaller.stderr, "box2 speaks forwarding interface "+strconv.Itoa(ForwardInterface())+", this machine "+old+
		": sync the mux component on this machine") || exists(f.peer+"/fix-y") {
		t.Error(oldCaller)
	}
	if read := runProgram(t, f.bin+"/other-lane", []string{"read", "fix-x"}, f.env("FAKE_INTERFACE="+old)); read.code != 0 {
		t.Error("an older caller lost its lanes", read)
	}
}

func TestARexHostStartCutOffAfterItRanIsConfirmedByStatus(t *testing.T) {
	r := newRemoteRex(t)
	drop := r.tmp + "/drop-once"
	os.WriteFile(drop, nil, 0o644)
	dropped := r.lane([]string{"start", "fix-rx", "--kind", "claude", "--machine", "box2", "--cwd", r.cwd}, "FAKE_AGENT_MODE=idle",
		"FAKE_SSH_DROP="+drop)
	if dropped.code != 1 || !strings.Contains(dropped.stderr, "The start of fix-rx on box2 is not confirmed") ||
		exists(r.lanes+"/fix-rx/.meta/forward.json") || !exists(r.lanes+"/fix-rx/.meta/forward-pending.json") {
		t.Fatal(dropped)
	}
	there := readMap(t, r.peerLanes+"/fix-rx/.meta/lane.json")
	status := r.lane([]string{"status"})
	if status.code != 0 || !strings.Contains(status.stdout+status.stderr, "fix-rx: its start forwarded to box2 is confirmed") ||
		exists(r.lanes+"/fix-rx/.meta/forward-pending.json") {
		t.Fatal(status)
	}
	if pointer := readMap(t, r.lanes+"/fix-rx/.meta/forward.json"); pointer["pane_id"] != there["pane_id"] || pointer["backend"] != "rex" {
		t.Fatal(pointer, there)
	}
}
