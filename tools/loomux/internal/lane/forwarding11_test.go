package lane

// The review of #407's PR 1: a pending start's resolution holds the name's claim and never drops a start still
// running here or there; a local start admitted meanwhile does not record the name twice; two starts of one branch
// admit one; a connection that ran something is never "not run"; every --base refusal comes before anything is made;
// fresh main does not move a branch --base pins; and the gaps (a dialog's pointer, closing a confirmed pending start,
// Rex).

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// lockFile holds an flock on path (made with its directory) until the returned release, or the test's end.
func lockFile(t *testing.T, path string) func() {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	fd, err := syscall.Open(path, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_CLOEXEC, 0o644) // no child inherits the lock
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	released := false
	release := func() {
		if !released {
			released = true
			syscall.Close(fd)
		}
	}
	t.Cleanup(release)
	return release
}

// heldFlight is holdFlight until the returned release.
func heldFlight(t *testing.T, lanes, lane string) func() {
	t.Helper()
	path := lanes + "/.admission/" + lane + ".1.beef.json"
	os.MkdirAll(filepath.Dir(path), 0o755)
	os.WriteFile(path, []byte(`{"lane": "`+lane+`", "pid": 1, "machine": null, "t": 1}`), 0o644)
	return lockFile(t, path)
}

// logged is whether the fakes' call log has a line containing text.
func (f *forward) logged(text string) bool {
	for _, line := range f.lines() {
		if strings.Contains(line, text) {
			return true
		}
	}
	return false
}

// spawnThere is forwardedThere in the background: box2's `lane forwarded` of a start, its envelope on stdin.
func (f *forward) spawnThere(argv []string, start map[string]any) *spawned {
	f.t.Helper()
	envelope, _ := json.Marshal(map[string]any{"interface": ForwardInterface(), "nonce": strings.Repeat("ab", 16), "argv": argv, "backend": "herdr",
		"caller": map[string]any{"machine": "mac", "pane": "w9:p1", "target": "box2"}, "files": []any{}, "cursors": map[string]any{},
		"expect": map[string]any{}, "start": start, "held": false})
	var environ []string
	f.withConstants(map[string]any{"mux_lane.forwarding.MACHINE_LABEL": "box2"}, func() {
		for _, entry := range f.env("XDG_STATE_HOME="+filepath.Dir(f.peer), "HOME="+f.peerHome, "FAKE_ON_PEER=1") {
			if !strings.HasPrefix(entry, "HERDR_PANE_ID=") && !strings.HasPrefix(entry, "HERDR_SOCKET_PATH=") {
				environ = append(environ, entry)
			}
		}
	})
	s := &spawned{done: make(chan error, 1)}
	s.command = exec.Command(f.laneBin, "forwarded", "--interface", strconv.Itoa(ForwardInterface()))
	s.command.Env, s.command.Stdin = environ, strings.NewReader(string(envelope)+"\n")
	s.command.Stdout, s.command.Stderr = &s.out, &s.errOut
	if err := s.command.Start(); err != nil {
		f.t.Fatal(err)
	}
	go func() { s.done <- s.command.Wait() }()
	f.t.Cleanup(func() { s.command.Process.Kill() })
	return s
}

// Finding 1: the start still waiting here for box2 holds the name's claim; a status or close here resolves nothing
// under it (no call to box2, the pending pointer kept).
func TestAStatusOrCloseWhileItsForwardedStartStillRunsHereKeepsThePendingPointerAndAsksNothing(t *testing.T) {
	f := newForward(t)
	hung := f.spawn(startArgsOn("fix-x", f.worktree), "FAKE_HANG=1", "LANE_FORWARD_TIMEOUT_S=30")
	if !waitUntil(20*time.Second, func() bool { return exists(f.pendingPath("fix-x")) && len(f.sshArgvs()) == 1 }) {
		t.Fatal("the start never went out", hung.running())
	}
	status := f.lane([]string{"status"})
	if status.code != 0 || !strings.Contains(status.stdout+status.stderr, "still pending: a start or close of fix-x still runs here") {
		t.Error(status)
	}
	closed := f.lane([]string{"close", "fix-x"})
	if closed.code != 1 || !strings.Contains(closed.stdout, "its start forwarded to box2 is not confirmed and stays pending, nothing was closed: "+
		"a start or close of fix-x still runs here") {
		t.Error(closed)
	}
	if !exists(f.pendingPath("fix-x")) || len(f.sshArgvs()) != 1 || !hung.running() {
		t.Fatal("the pending start was resolved under its running start", f.sshArgvs())
	}
}

// Finding 1 on Rex.
func TestARexHostPendingStartStillRunningHereIsNotResolvedUnderIt(t *testing.T) {
	r := newRemoteRex(t)
	pending := r.lanes + "/fix-rx/.meta/forward-pending.json"
	calls := func() int { return strings.Count(fileText(r.sshLog), "\n") }
	hung := r.spawn([]string{"start", "fix-rx", "--kind", "claude", "--machine", "box2", "--cwd", r.cwd}, "FAKE_AGENT_MODE=idle", "FAKE_HANG=1",
		"LANE_FORWARD_TIMEOUT_S=30")
	if !waitUntil(20*time.Second, func() bool { return exists(pending) && calls() > 0 }) {
		t.Fatal("the start never went out", hung.running())
	}
	before := calls()
	status := r.lane([]string{"status"})
	closed := r.lane([]string{"close", "fix-rx"})
	if !strings.Contains(status.stdout+status.stderr, "still pending: a start or close of fix-rx still runs here") || closed.code != 1 ||
		!strings.Contains(closed.stdout, "stays pending, nothing was closed: a start or close of fix-rx still runs here") {
		t.Error(status, closed)
	}
	if !exists(pending) || calls() != before || !hung.running() {
		t.Fatal("the pending start was resolved under its running start", fileText(r.sshLog))
	}
}

// Finding 2: box2's start of the name, still before its admission entry (here: waiting for box2's admission lock),
// is in flight for a pending start's resolution; once it ends, a status confirms it.
func TestAForwardedStartThereStillBeforeItsAdmissionKeepsThePendingStartPending(t *testing.T) {
	f := newForward(t)
	if cut := f.lane(startArgsOn("fix-x", f.worktree), "FAKE_HANG=1", "LANE_FORWARD_TIMEOUT_S=1"); cut.code != 1 || !exists(f.pendingPath("fix-x")) {
		t.Fatal(cut)
	}
	nonce := textOf(readMap(t, f.pendingPath("fix-x"))["nonce"])
	release := lockFile(t, f.peer+"/.admission/lock")
	there := f.spawnThere([]string{"start", "fix-x", "--kind", "claude", "--cwd", f.worktree},
		map[string]any{"role": nil, "routed": nil, "explicit": []any{}, "nonce": nonce})
	if !waitUntil(20*time.Second, func() bool { return f.logged("box2: herdr agent get fix-x") }) {
		t.Fatal("the start there never ran", there.running())
	}
	status := f.lane([]string{"status"})
	if status.code != 0 || !strings.Contains(status.stdout+status.stderr, "still pending: a start of fix-x still runs on box2") ||
		!exists(f.pendingPath("fix-x")) || exists(f.peer+"/fix-x/.meta/lane.json") {
		t.Fatal("a start running there was taken for none", status)
	}
	release()
	if done := there.wait(t, 60*time.Second); done.code != 0 || textOf(f.peerRecord("fix-x")["start_nonce"]) != nonce {
		t.Fatal(done)
	}
	confirmed := f.lane([]string{"status"})
	if !strings.Contains(confirmed.stdout+confirmed.stderr, "fix-x: its start forwarded to box2 is confirmed: it runs there") ||
		exists(f.pendingPath("fix-x")) || f.pointer("fix-x")["pane_id"] != f.peerRecord("fix-x")["pane_id"] {
		t.Fatal(confirmed)
	}
}

// Finding 3: a record of this start there whose start is still in flight (it may yet roll back) is not confirmed.
func TestAStartStillInFlightThereIsNotConfirmedUntilItEnds(t *testing.T) {
	f := newForward(t)
	drop := f.base + "/drop-once"
	os.WriteFile(drop, nil, 0o644)
	if dropped := f.lane(startArgsOn("fix-x", f.worktree), "FAKE_SSH_DROP="+drop); dropped.code != 1 || !exists(f.pendingPath("fix-x")) {
		t.Fatal(dropped)
	}
	release := heldFlight(t, f.peer, "fix-x")
	status := f.lane([]string{"status"})
	if !strings.Contains(status.stdout+status.stderr, "still pending: a start of fix-x still runs on box2") || !exists(f.pendingPath("fix-x")) ||
		exists(f.lanes+"/fix-x/.meta/forward.json") {
		t.Fatal("confirmed while its start was in flight there", status)
	}
	release()
	if confirmed := f.lane([]string{"status"}); !strings.Contains(confirmed.stdout+confirmed.stderr, "fix-x: its start forwarded to box2 is confirmed") ||
		exists(f.pendingPath("fix-x")) {
		t.Fatal(confirmed)
	}
}

// Finding 4: a local start admitted (under this machine's admission lock) while a start of the name was forwarded
// (under box2's) does not record the name a second time.
func TestALocalStartAdmittedWhileTheNameWasForwardedDoesNotRecordItTwice(t *testing.T) {
	f := newForward(t)
	release := lockFile(t, f.lanes+"/.admission/lock")
	local := f.spawn([]string{"start", "fix-x", "--kind", "claude", "--cwd", f.worktree, "--share-cwd"})
	if !waitUntil(20*time.Second, func() bool { return f.logged("local: herdr agent get fix-x") }) {
		t.Fatal("the local start never ran", local.running())
	}
	f.start("fix-x", nil)
	release()
	refused := local.wait(t, 60*time.Second)
	if refused.code != 1 || !strings.Contains(refused.stderr, "a lane named fix-x is already recorded (pane w1:p2 on box2") ||
		exists(f.lanes+"/fix-x/.meta/lane.json") || !exists(f.lanes+"/fix-x/.meta/forward.json") {
		t.Fatal(refused)
	}
}

// Finding 5: of two forwarded starts of one branch there (one checkout, spelled with and without its trailing
// slash), the second is refused at its admission while the first, admitted, is still checking: never two in flight
// together (they could refuse each other), never both admitted.
func TestTwoForwardedStartsOfOneBranchAdmitTheFirstAndRefuseTheSecondAtItsAdmission(t *testing.T) {
	f := newForward(t)
	gate := f.base + "/gate"
	slow := []string{"FAKE_HANG=1", "LANE_FORWARD_TIMEOUT_S=30", "FAKE_AGENT_GET_GATE=" + gate}
	first := f.spawn(startArgsOn("fix-b", f.worktree+"/", "--wt-branch", "feat/y"), slow...)
	if !waitUntil(20*time.Second, func() bool {
		found, _ := filepath.Glob(globEscape(f.lanes) + "/.admission/fix-b.*.json")
		return len(found) == 1
	}) {
		t.Fatal("the first start was never admitted", first.running())
	}
	second := f.spawn(startArgsOn("fix-c", f.worktree, "--wt-branch", "feat/y"), slow...)
	refused := second.wait(t, 15*time.Second) // the first holds its admission entry at the gate meanwhile
	if refused.code != 1 || !strings.Contains(refused.stderr, "fix-c: --wt-branch feat/y in "+f.worktree+" on box2 is held by the start of fix-b in "+
		"flight here") {
		t.Fatal(refused)
	}
	os.WriteFile(gate, nil, 0o644)
	if !waitUntil(20*time.Second, func() bool { return exists(f.pendingPath("fix-b")) }) || !first.running() {
		t.Fatal("the first start did not go on", first.running())
	}
}

// Finding 6: a connection that ended after the command there wrote its output (ssh exit 255) ran it, whatever the
// lines on stderr: the pending pointer stays, and a status confirms the lane.
func TestAConnectionThatRanTheStartThereIsNeverTakenForOneThatDidNot(t *testing.T) {
	f := newForward(t)
	drop := f.base + "/noisy-drop"
	os.WriteFile(drop, nil, 0o644)
	dropped := f.lane(startArgsOn("fix-x", f.worktree), "FAKE_SSH_NOISY_DROP="+drop)
	if dropped.code != 1 || !strings.Contains(dropped.stderr, "is not reachable over SSH") || !exists(f.pendingPath("fix-x")) {
		t.Fatal("a start that ran there was dropped as never run", dropped)
	}
	if status := f.lane([]string{"status"}); !strings.Contains(status.stdout+status.stderr, "fix-x: its start forwarded to box2 is confirmed") {
		t.Fatal(status)
	}
}

func TestSSHNeverConnectedNeedsSSHsOwnLineAndNoRemoteOutput(t *testing.T) {
	for text, want := range map[string]bool{
		"ssh: connect to host box port 22: Connection refused\n":                                              true,
		"ssh: Could not resolve hostname box: nodename nor servname provided\n":                               true,
		"me@box: Permission denied (publickey,password).\n":                                                   true,
		"@@@@@\nWARNING: REMOTE HOST IDENTIFICATION HAS CHANGED!\nHost key verification failed.\n":            true,
		"kex_exchange_identification: read: Connection reset by peer\nConnection reset by 10.0.0.1 port 22\n": true,
		"Connection timed out during banner exchange\n":                                                       true,
		"cp: x: Permission denied (os error 13)\nConnection to box closed by remote host.\n":                  false,
		"note: ssh: connect to host box failed once\nConnection to box closed by remote host.\n":              false,
		"Connection to box closed by remote host.\n":                                                          false,
	} {
		if got := SSHNeverConnected(text); got != want {
			t.Errorf("SSHNeverConnected(%q) = %v", text, got)
		}
	}
	target := Target{"box2", "herdr", "me@box", false}
	for _, answer := range []*Answer{{Code: 255, Stdout: "admission: 1/4\n", Stderr: "me@box: Permission denied (publickey).\n"},
		{Code: 127, Stdout: "admission: 1/4\n", Stderr: "zsh:1: command not found: lane\n"}} {
		if failure := asLane(reachedNothing(target, []string{"true", "lane forwarded"}, answer)); failure == nil || failure.NotRun {
			t.Errorf("%+v: %+v", answer, failure)
		}
		answer.Stdout = ""
		if failure := asLane(reachedNothing(target, []string{"true", "lane forwarded"}, answer)); failure == nil || !failure.NotRun {
			t.Errorf("%+v: %+v", answer, failure)
		}
	}
}

// Finding 7: every --base refusal of a forwarded writer comes before anything is made there (created: false).
func TestAForwardedStartChecksEveryBaseBeforeItMakesAnything(t *testing.T) {
	w := newForwardWriter(t)
	origin, seed, clone := w.base+"/origin.git", w.base+"/seed", w.base+"/clone"
	gitIn(t, "init", "-q", "--bare", "-b", "main", origin)
	gitIn(t, "clone", "-q", origin, seed)
	gitIn(t, "-C", seed, "checkout", "-q", "-b", "main")
	commitIn(t, seed, "one")
	gitIn(t, "-C", seed, "push", "-q", "origin", "main")
	gitIn(t, "-C", seed, "push", "-q", "origin", "main:feat/on-origin", "main:feat/gone")
	gitIn(t, "clone", "-q", origin, clone)
	gitIn(t, "-C", seed, "push", "-q", "origin", "--delete", "feat/gone") // the clone keeps a stale origin/feat/gone
	if revOf(t, clone, "refs/remotes/origin/feat/gone") == "" {
		t.Fatal("no stale ref")
	}
	for lane, flags := range map[string][]string{
		"fix-a": {"--wt-branch", "feat/gone", "--base", "origin/feat/gone"},
		"fix-b": {"--wt-branch", "feat/on-origin", "--base", "origin/main"},
		"fix-c": {"--wt-branch", "feat/new", "--base", "nowhere"},
	} {
		before := len(w.lines())
		refused := w.lane(startArgsOn(lane, clone, flags...), "FAKE_WT_DIR="+w.base)
		if refused.code != 1 || !strings.Contains(refused.stderr, "nothing was created there") || exists(w.pendingPath(lane)) ||
			exists(w.lanes+"/"+lane+"/.meta/forward.json") {
			t.Error(lane, refused)
		}
		for _, line := range w.lines()[before:] {
			if strings.HasPrefix(line, "wt ") || strings.Contains(line, "tab create") || strings.Contains(line, "workspace create") {
				t.Error(lane, "something was made:", line)
			}
		}
	}
}

// Finding 9: a forwarded start that pins the primary checkout's own branch with --base skips fresh main, which would
// move that branch past the commit --base names.
func TestAForwardedStartPinningThePrimaryCheckoutsBranchSkipsFreshMain(t *testing.T) {
	w := newForwardWriter(t)
	origin, seed, clone := w.base+"/origin.git", w.base+"/seed", w.base+"/clone"
	gitIn(t, "init", "-q", "--bare", "-b", "main", origin)
	gitIn(t, "clone", "-q", origin, seed)
	gitIn(t, "-C", seed, "checkout", "-q", "-b", "main")
	old := commitIn(t, seed, "one")
	gitIn(t, "-C", seed, "push", "-q", "origin", "main")
	gitIn(t, "clone", "-q", origin, clone)
	commitIn(t, seed, "two")
	gitIn(t, "-C", seed, "push", "-q", "origin", "main")
	writeScript(t, w.bin+"/git-ff-default", "#!/bin/sh\ngit -C \"$1\" fetch -q origin && git -C \"$1\" merge -q --ff-only origin/main && "+
		"echo \"$1: main fast-forwarded\"\n")
	started := w.lane(startArgsOn("fix-x", clone, "--wt-branch", "main", "--base", old), "FAKE_WT_DIR="+w.base)
	if started.code != 0 || !strings.Contains(started.stdout, "fresh main skipped (--base pins main, the primary checkout's branch)") ||
		revOf(t, clone, "refs/heads/main") != old {
		t.Fatal(started, revOf(t, clone, "refs/heads/main"))
	}
	other := w.lane(startArgsOn("fix-y", clone, "--wt-branch", "feat/z"), "FAKE_WT_DIR="+w.base)
	if other.code != 0 || !strings.Contains(other.stdout, "main fast-forwarded") {
		t.Fatal("fresh main no longer runs for another start", other)
	}
}

// Finding 8: closing a pending start that ran there closes it there.
func TestClosingAPendingStartThatRanThereConfirmsAndClosesIt(t *testing.T) {
	f := newForward(t)
	drop := f.base + "/drop-once"
	os.WriteFile(drop, nil, 0o644)
	if dropped := f.lane(startArgsOn("fix-x", f.worktree), "FAKE_SSH_DROP="+drop); dropped.code != 1 || !exists(f.pendingPath("fix-x")) {
		t.Fatal(dropped)
	}
	closed := f.lane([]string{"close", "fix-x", "--force"})
	if closed.code != 0 || !strings.Contains(closed.stdout, "fix-x: its start forwarded to box2 is confirmed: it runs there") ||
		exists(f.pendingPath("fix-x")) || exists(f.lanes+"/fix-x/.meta/forward.json") || exists(f.peer+"/fix-x/.meta/lane.json") {
		t.Fatal(closed)
	}
}

// Finding 8 on Rex: an unreachable host drops the pending pointer; closing a pending start that ran there closes it.
func TestARexHostPendingStartIsDroppedWhenUnreachableAndClosedThereWhenItRan(t *testing.T) {
	r := newRemoteRex(t)
	pending := r.lanes + "/fix-rx/.meta/forward-pending.json"
	start := []string{"start", "fix-rx", "--kind", "claude", "--machine", "box2", "--cwd", r.cwd}
	if down := r.lane(start, "FAKE_AGENT_MODE=idle", "FAKE_SSH_DOWN=1"); down.code != 1 || exists(pending) {
		t.Fatal("ssh never connected, yet the name stays held", down)
	}
	drop := r.tmp + "/drop-once"
	os.WriteFile(drop, nil, 0o644)
	if dropped := r.lane(start, "FAKE_AGENT_MODE=idle", "FAKE_SSH_DROP="+drop); dropped.code != 1 || !exists(pending) {
		t.Fatal(dropped)
	}
	if unanswered := r.lane([]string{"close", "fix-rx"}, "FAKE_SSH_DOWN=1"); unanswered.code != 1 || !exists(pending) {
		t.Fatal(unanswered)
	}
	closed := r.lane([]string{"close", "fix-rx", "--force"})
	if closed.code != 0 || !strings.Contains(closed.stdout, "fix-rx: its start forwarded to box2 is confirmed") || exists(pending) ||
		exists(r.lanes+"/fix-rx/.meta/forward.json") || exists(r.peerLanes+"/fix-rx/.meta/lane.json") {
		t.Fatal(closed)
	}
}
