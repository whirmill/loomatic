package heavy

// #148: a waiter wakes when a slot is released (a watch of the slot records), with a backstop for a holder killed by
// SIGKILL, and TERM still ends the wait at once.

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// slow sets the poll and the backstop far beyond the test's limits: only a wake can hand the slot over in time.
func (h *heavyCase) slow(t *testing.T, backstop float64) {
	t.Helper()
	env, err := gokitConstants(h.env, map[string]any{"mux_heavy.POLL_S": 30, "mux_heavy.BACKSTOP_S": backstop})
	if err != nil {
		t.Fatal(err)
	}
	h.env = env
}

// noTerminal: no badge to show, so nothing but the wait sits between its marker and its first try.
var noTerminal = []string{"HERDR_PANE_ID=", "REX_BLOCK=", "HERDR_ENV="}

// waiting starts a waiter that touches got once it holds the slot, and returns once it waits (its marker written and
// its first tries done).
func (h *heavyCase) waiting(t *testing.T, got string) {
	t.Helper()
	waiter, _, _ := h.start([]string{"touch", got}, noTerminal...)
	marker := filepath.Join(h.dir, "waiting", fmt.Sprintf("%d.json", waiter.Process.Pid))
	waitFor(t, "the waiting marker", func() bool { return exists(marker) })
	time.Sleep(300 * time.Millisecond)
	if exists(got) {
		t.Fatal("the waiter took a busy slot")
	}
}

// afterWake bounds a handover by a wake: far above a loaded CI runner's delays (a retry backed off, the 0.25 s poll
// fallback, the command's start), far below the 30 s poll and backstop that are the only way without one.
const afterWake = 2 * time.Second

// within is how long after since got appeared, failing beyond limit.
func within(t *testing.T, got string, since time.Time, limit time.Duration) time.Duration {
	t.Helper()
	for !exists(got) {
		if time.Since(since) > limit {
			t.Fatalf("the waiter did not get the slot within %s", limit)
		}
		time.Sleep(5 * time.Millisecond)
	}
	return time.Since(since)
}

// test_a_waiter_gets_a_released_slot_at_once: the release removes the slot's record, then unlocks it (here 100 ms
// later, a descheduled holder): the waiter wakes on the record and holds the slot well before the 30 s backstop.
func TestAWaiterGetsAReleasedSlotAtOnce(t *testing.T) {
	h := newHeavy(t)
	h.slow(t, 30)
	os.MkdirAll(h.dir, 0o700)
	fd, err := tryLock(filepath.Join(h.dir, "slot-1.lock"))
	if err != nil || fd < 0 {
		t.Fatal("no lock", err)
	}
	record := filepath.Join(h.dir, "slot-1.json")
	os.WriteFile(record, []byte(fmt.Sprintf(`{"pid": %d, "command": "held", "started": %f}`, os.Getpid(), now())),
		0o644)
	got := filepath.Join(h.base, "got")
	h.waiting(t, got)
	os.Remove(record) // as run's release: the record first, while the lock is still held
	time.Sleep(100 * time.Millisecond)
	closeFd(fd)
	took := within(t, got, time.Now(), 3*time.Second)
	if took > afterWake {
		t.Fatalf("the waiter got the slot %s after its release", took)
	}
}

// test_a_waiter_gets_the_slot_a_lane_heavy_releases_at_once
func TestAWaiterGetsTheSlotALaneHeavyReleasesAtOnce(t *testing.T) {
	h := newHeavy(t)
	h.slow(t, 30)
	holder := h.hold(nil, noTerminal...)
	got := filepath.Join(h.base, "got")
	h.waiting(t, got)
	os.WriteFile(filepath.Join(h.base, "release"), nil, 0o644)
	waitDone(t, holder, 10*time.Second)
	if took := within(t, got, time.Now(), 3*time.Second); took > afterWake {
		t.Fatalf("the waiter got the slot %s after the holder ended", took)
	}
}

// test_a_slot_whose_holder_was_sigkilled_is_taken_at_the_backstop: no file event, so the 1 s backstop finds it.
func TestASlotWhoseHolderWasSigkilledIsTakenAtTheBackstop(t *testing.T) {
	h := newHeavy(t)
	h.slow(t, 1)
	holder := h.hold(nil, noTerminal...)
	got := filepath.Join(h.base, "got")
	h.waiting(t, got)
	holder.Process.Kill() // its command lives on: the slot's lock is not inherited (O_CLOEXEC)
	waitDone(t, holder, 10*time.Second)
	if !exists(filepath.Join(h.dir, "slot-1.json")) {
		t.Fatal("the killed holder removed its record")
	}
	within(t, got, time.Now(), 3*time.Second) // the 1 s backstop, with margin; the 30 s poll would miss it
}

// test_term_ends_a_wait_at_once_with_the_backstop_far_off
func TestTermEndsAWaitAtOnceWithTheBackstopFarOff(t *testing.T) {
	h := newHeavy(t)
	h.slow(t, 30)
	holder := h.hold(nil, noTerminal...)
	waiter, out, _ := h.start([]string{"echo", "never"}, noTerminal...)
	marker := filepath.Join(h.dir, "waiting", fmt.Sprintf("%d.json", waiter.Process.Pid))
	waitFor(t, "the waiting marker", func() bool { return exists(marker) })
	time.Sleep(300 * time.Millisecond)
	sent := time.Now()
	waiter.Process.Signal(syscall.SIGTERM)
	waitDone(t, waiter, 10*time.Second)
	if took := time.Since(sent); took > 2*time.Second { // dieOf's own wait is 1 s at most
		t.Fatalf("the wait ended %s after TERM", took)
	}
	status, _ := waiter.ProcessState.Sys().(syscall.WaitStatus)
	want(t, []any{status.Signaled(), status.Signal(), out.String(), exists(marker)},
		[]any{true, syscall.SIGTERM, "", false})
	if !running(holder) {
		t.Fatal("the holder ended")
	}
}

// #366 review: TERM or HUP caught while the queued notice is shown, the holder releasing meanwhile, still ends the
// wait: the try after the notice must not take the slot and drop the signal. The command never runs, the slot is
// free, the notice is cleared and lane-heavy dies of it.
func TestASignalWhileTheQueuedNoticeIsShownEndsTheWait(t *testing.T) {
	for _, signum := range []syscall.Signal{syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(signum.String(), func(t *testing.T) {
			h := newHeavy(t)
			env, calls, records := slotBadges(t, h)
			holder := h.hold(nil, noTerminal...)
			blocked, unblock := blockHerdr(t, h, "--title heavy: queued")
			started := filepath.Join(h.base, "started")
			heavy, out, errs := h.start([]string{"--", "sh", "-c", fmt.Sprintf("touch '%s'", started)}, env...)
			waitFor(t, "the queued notice being shown", func() bool { return exists(blocked) })
			heavy.Process.Signal(signum)
			time.Sleep(200 * time.Millisecond) // caught (buffered) while the notice is still being shown
			os.WriteFile(filepath.Join(h.base, "release"), nil, 0o644)
			waitDone(t, holder, 10*time.Second) // the slot is free before the notice returns
			os.WriteFile(unblock, nil, 0o644)
			waitDone(t, heavy, 10*time.Second)
			queuedEnded(t, h, heavy, finished(heavy, out, errs), signum, started, calls, records)
		})
	}
}

// #366 review: TERM or HUP caught once the wait took a slot, while it clears the queued notice, is not dropped either:
// the slot is released and the command never runs.
func TestASignalWhileTheQueuedNoticeIsClearedStopsTheCommand(t *testing.T) {
	for _, signum := range []syscall.Signal{syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(signum.String(), func(t *testing.T) {
			h := newHeavy(t)
			env, calls, records := slotBadges(t, h)
			holder := h.hold(nil, noTerminal...)
			blocked, unblock := blockHerdr(t, h, "--clear-title")
			started := filepath.Join(h.base, "started")
			heavy, out, errs := h.start([]string{"--", "sh", "-c", fmt.Sprintf("touch '%s'", started)}, env...)
			marker := filepath.Join(h.dir, "waiting", fmt.Sprintf("%d.json", heavy.Process.Pid))
			waitFor(t, "the waiting marker", func() bool { return exists(marker) })
			os.WriteFile(filepath.Join(h.base, "release"), nil, 0o644)
			waitDone(t, holder, 10*time.Second)
			waitFor(t, "the queued notice being cleared", func() bool { return exists(blocked) })
			heavy.Process.Signal(signum)
			time.Sleep(200 * time.Millisecond)
			os.WriteFile(unblock, nil, 0o644)
			waitDone(t, heavy, 10*time.Second)
			queuedEnded(t, h, heavy, finished(heavy, out, errs), signum, started, calls, records)
		})
	}
}

// queuedEnded checks a wait ended by signum: lane-heavy died of it, the command never ran, the queued notice was shown
// then cleared (no slot badge), the slot is free and the waiting marker gone.
func queuedEnded(t *testing.T, h *heavyCase, heavy *exec.Cmd, done result, signum syscall.Signal, started string,
	calls func() []string, records func() [][]string) {
	t.Helper()
	want(t, []any{done.signal, done.stdout}, []any{signum, ""})
	if exists(started) {
		t.Fatal("the command started")
	}
	want(t, calls(), []string{queuedSet, queuedClear})
	record := fmt.Sprintf("lane-heavy-%d", heavy.Process.Pid)
	want(t, records(), [][]string{{"working", "lane-heavy", record, "heavy: queued (1 slots busy)"},
		{"clear", "", record, ""}})
	want(t, h.busy(), 0)
	if exists(filepath.Join(h.dir, "waiting", fmt.Sprintf("%d.json", heavy.Process.Pid))) {
		t.Fatal("the waiting marker is left")
	}
}

const (
	queuedSet = "herdr pane report-metadata w1:p7 --source lane-heavy --title heavy: queued (1 slots busy) " +
		"--state-label working=heavy: queued"
	queuedClear = slotClear
)

// #366 review: once the watch breaks, the wait tries every POLL_S, not every BACKSTOP_S. The lock is released with no
// file event (its record stays), so only a try finds it: the 0.2 s poll, never the 30 s backstop.
func TestABrokenWatchFallsBackToThePoll(t *testing.T) {
	h := newHeavy(t)
	env, err := gokitConstants(h.env, map[string]any{"mux_heavy.POLL_S": 0.2, "mux_heavy.BACKSTOP_S": 30})
	if err != nil {
		t.Fatal(err)
	}
	h.env = env
	inBothTerminals(t, h)
	t.Setenv("REX_BLOCK", "")
	t.Setenv("HERDR_PANE_ID", "")
	original := newSlotWatcher
	newSlotWatcher = func(paths []string) *shared.FileWatcher {
		watcher := shared.NewFileWatcher(paths, true)
		watcher.Close() // a closed watcher answers broken
		return watcher
	}
	t.Cleanup(func() { newSlotWatcher = original })
	os.MkdirAll(h.dir, 0o700)
	fd, err := tryLock(filepath.Join(h.dir, "slot-1.lock"))
	if err != nil || fd < 0 {
		t.Fatal("no lock", err)
	}
	os.WriteFile(filepath.Join(h.dir, "slot-1.json"),
		[]byte(fmt.Sprintf(`{"pid": %d, "command": "held", "started": %f}`, os.Getpid(), now())), 0o644)
	got := filepath.Join(h.base, "got")
	code := make(chan int, 1)
	go func() {
		code <- Main([]string{"--wait-min", "1", "--", "touch", got}, Deps{Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}})
	}()
	waitFor(t, "the waiting marker", func() bool { return exists(filepath.Join(h.dir, "waiting", fmt.Sprintf("%d.json", os.Getpid()))) })
	time.Sleep(300 * time.Millisecond)
	if exists(got) {
		t.Fatal("the waiter took a busy slot")
	}
	closeFd(fd)
	if took := within(t, got, time.Now(), 3*time.Second); took > afterWake {
		t.Fatalf("the waiter got the slot %s after its release", took)
	}
	select {
	case c := <-code:
		want(t, c, 0)
	case <-time.After(10 * time.Second):
		t.Fatal("lane-heavy did not end")
	}
}
