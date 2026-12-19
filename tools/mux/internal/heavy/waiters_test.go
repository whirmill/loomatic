package heavy

// test_lane_heavy.py, HeavyTests: waiters (no FIFO queue, #234).

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// test_status_lists_live_waiters_oldest_first
func TestStatusListsLiveWaitersOldestFirst(t *testing.T) {
	h := newHeavy(t)
	os.MkdirAll(filepath.Join(h.dir, "waiting"), 0o700)
	start := now()
	for index, name := range []string{"middle", "oldest", "newest"} {
		sleeper := exec.Command("sleep", "30")
		sleeper.Start()
		t.Cleanup(func() { sleeper.Process.Kill(); sleeper.Wait() })
		age := []float64{20, 30, 10}[index]
		os.WriteFile(filepath.Join(h.dir, "waiting", fmt.Sprintf("%d.json", sleeper.Process.Pid)),
			[]byte(fmt.Sprintf(`{"pid": %d, "command": %q, "started": %f}`, sleeper.Process.Pid, name, start-age)),
			0o644)
	}
	order := []string{"oldest", "middle", "newest"}
	var listed []string
	for _, row := range rows(h.status(), "waiting") {
		listed = append(listed, row["command"].(string))
	}
	want(t, listed, order)
	text := h.run([]string{"status"}).stdout
	lines := strings.Split(text, "\n")
	at := -1
	for index, line := range lines {
		if line == "waiting: 3" {
			at = index
		}
	}
	if at < 0 {
		t.Fatal(text)
	}
	listed = nil
	for _, line := range lines[at+1 : at+4] {
		parts := strings.Split(line, "  ")
		listed = append(listed, parts[len(parts)-1])
	}
	want(t, listed, order)
}

// test_term_or_hup_while_waiting_removes_the_marker_and_dies_of_it
func TestTermOrHupWhileWaitingRemovesTheMarkerAndDiesOfIt(t *testing.T) {
	h := newHeavy(t)
	holder := h.hold(nil)
	for _, signum := range []syscall.Signal{syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(signum.String(), func(t *testing.T) {
			waiter, out, _ := h.start([]string{"echo", "never"})
			marker := filepath.Join(h.dir, "waiting", fmt.Sprintf("%d.json", waiter.Process.Pid))
			waitFor(t, "the marker", func() bool { return exists(marker) })
			waiter.Process.Signal(signum)
			waitDone(t, waiter, 10*time.Second)
			status, _ := waiter.ProcessState.Sys().(syscall.WaitStatus)
			want(t, []any{status.Signaled(), status.Signal(), out.String()}, []any{true, signum, ""})
			if exists(marker) {
				t.Fatal("the marker stayed")
			}
			want(t, len(rows(h.status(), "stale_waiting")), 0)
		})
	}
	if !running(holder) {
		t.Fatal("the holder ended")
	}
}

// test_a_waiter_that_ignores_hup_keeps_waiting
func TestAWaiterThatIgnoresHupKeepsWaiting(t *testing.T) {
	h := newHeavy(t)
	h.hold(nil)
	self, _ := os.Executable()
	waiter := h.command([]string{"-c", `trap "" HUP; exec "$@"`, "sh", self, "echo", "kept"})
	waiter.Path, waiter.Args = "/bin/sh", append([]string{"sh"}, waiter.Args[1:]...)
	var out, errs strings.Builder
	waiter.Stdout, waiter.Stderr = &out, &errs
	if err := waiter.Start(); err != nil {
		t.Fatal(err)
	}
	h.holders = append(h.holders, waiter)
	marker := filepath.Join(h.dir, "waiting", fmt.Sprintf("%d.json", waiter.Process.Pid))
	waitFor(t, "the marker", func() bool { return exists(marker) })
	waiter.Process.Signal(syscall.SIGHUP)
	time.Sleep(300 * time.Millisecond)
	if !exists(marker) || !running(waiter) {
		t.Fatal("the wait ended")
	}
	os.WriteFile(filepath.Join(h.base, "release"), nil, 0o644)
	waitDone(t, waiter, 10*time.Second)
	want(t, []any{waiter.ProcessState.ExitCode(), out.String()}, []any{0, "kept\n"})
	if exists(marker) {
		t.Fatal("the marker stayed")
	}
}

// test_every_run_removes_the_markers_of_dead_waiters
func TestEveryRunRemovesTheMarkersOfDeadWaiters(t *testing.T) {
	h := newHeavy(t)
	os.MkdirAll(filepath.Join(h.dir, "waiting"), 0o700)
	gone := deadPID()
	dead := filepath.Join(h.dir, "waiting", fmt.Sprintf("%d.json", gone))
	os.WriteFile(dead, []byte(fmt.Sprintf(`{"pid": %d, "command": "killed", "started": %f}`, gone, now())), 0o644)
	live := filepath.Join(h.dir, "waiting", fmt.Sprintf("%d.json", os.Getpid()))
	os.WriteFile(live, []byte(fmt.Sprintf(`{"pid": %d, "command": "waits", "started": %f}`, os.Getpid(), now())),
		0o644)
	want(t, h.run([]string{"--wait-min", "0", "true"}).code, 0)
	if exists(dead) || !exists(live) {
		t.Fatal("markers")
	}
	want(t, len(rows(h.status(), "stale_waiting")), 0)
}

// test_a_waiter_takes_whichever_of_two_busy_slots_frees
func TestAWaiterTakesWhicheverOfTwoBusySlotsFrees(t *testing.T) {
	h := newHeavy(t)
	releaseOne, releaseTwo := filepath.Join(h.base, "release-1"), filepath.Join(h.base, "release-2")
	first := h.hold(h.holdCommand(releaseOne), "LANE_HEAVY_MAX=2")
	second := h.hold(h.holdCommand(releaseTwo), "LANE_HEAVY_MAX=2")
	slotOf := map[float64]float64{}
	for _, row := range rows(h.status("LANE_HEAVY_MAX=2"), "slots") {
		slotOf[row["pid"].(float64)] = row["slot"].(float64)
	}
	waiter, out, errs := h.start([]string{"sh", "-c", "echo $LANE_HEAVY_SLOT"}, "LANE_HEAVY_MAX=2")
	waitFor(t, "a waiter", func() bool { return len(rows(h.status("LANE_HEAVY_MAX=2"), "waiting")) > 0 })
	os.WriteFile(releaseTwo, nil, 0o644)
	waitDone(t, second, 10*time.Second)
	waitDone(t, waiter, 10*time.Second)
	want(t, []any{waiter.ProcessState.ExitCode(), out.String()},
		[]any{0, fmt.Sprintf("%v\n", slotOf[float64(second.Process.Pid)])})
	has(t, errs.String(), "waiting up to")
	if !running(first) {
		t.Fatal("the other holder ended")
	}
	os.WriteFile(releaseOne, nil, 0o644)
}

// test_a_held_lock_without_a_record_is_not_probed
func TestAHeldLockWithoutARecordIsNotProbed(t *testing.T) {
	h := newHeavy(t)
	os.MkdirAll(h.dir, 0o700)
	fd, err := tryLock(filepath.Join(h.dir, "slot-1.lock"))
	if err != nil || fd < 0 {
		t.Fatal("no lock", err)
	}
	defer closeFd(fd)
	var slots [][]any
	for _, row := range rows(h.status(), "slots") {
		slots = append(slots, []any{row["slot"], row["busy"]})
	}
	want(t, slots, [][]any{{1, false}})
}
