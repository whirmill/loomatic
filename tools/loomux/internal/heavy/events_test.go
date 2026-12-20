package heavy

// #148: a waiter wakes when a slot is released (a watch of the slot records), with a backstop for a holder killed by
// SIGKILL, and TERM still ends the wait at once.

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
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
	if took > 500*time.Millisecond {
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
	if took := within(t, got, time.Now(), 3*time.Second); took > 500*time.Millisecond {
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
