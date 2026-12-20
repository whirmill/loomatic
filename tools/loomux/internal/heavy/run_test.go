package heavy

// test_lane_heavy.py, HeavyTests: running a command in a slot, waiting, signals.

import (
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tools/loomux/internal/pty"
)

// test_output_exit_code_and_nice_are_the_commands
func TestOutputExitCodeAndNiceAreTheCommands(t *testing.T) {
	h := newHeavy(t)
	done := h.run([]string{"--", "sh", "-c", "echo out; echo err >&2; exit 7"})
	want(t, []any{done.code, done.stdout, done.stderr}, []any{7, "out\n", "err\n"})
	own, _ := exec.Command("ps", "-o", "nice=", "-p", strconv.Itoa(os.Getpid())).Output()
	current, _ := strconv.Atoi(strings.TrimSpace(string(own)))
	nice := h.run([]string{"sh", "-c", `echo $(ps -o nice= -p $$) $LANE_HEAVY_SLOT`})
	highest := 19 // Linux's nice ceiling; macOS clamps at PRIO_MAX, 20 (a run under lane-heavy starts at 10)
	if runtime.GOOS == "darwin" {
		highest = 20
	}
	want(t, strings.Fields(nice.stdout), []string{strconv.Itoa(min(highest, current+10)), "1"})
	missing := h.run([]string{"no-such-command-lane-heavy"})
	want(t, missing.code, 127)
	has(t, missing.stderr, "command not found")
	want(t, h.run([]string{"--", "status"}).code, 127)
}

// test_death_by_signal_is_passed_on_and_the_slot_is_released
func TestDeathBySignalIsPassedOnAndTheSlotIsReleased(t *testing.T) {
	h := newHeavy(t)
	want(t, h.run([]string{"sh", "-c", "kill -TERM $$"}).signal, syscall.SIGTERM)
	holder := h.hold(nil)
	holder.Process.Signal(syscall.SIGTERM)
	waitDone(t, holder, 10*time.Second)
	status, _ := holder.ProcessState.Sys().(syscall.WaitStatus)
	want(t, status.Signal(), syscall.SIGTERM)
	want(t, h.busy(), 0)
}

// test_a_crashing_command_exits_128_plus_signal_without_crashing_lane_heavy
func TestACrashingCommandExits128PlusSignalWithoutCrashingLaneHeavy(t *testing.T) {
	h := newHeavy(t)
	holder := h.hold([]string{"sh", "-c", "sleep 0.5; kill -ABRT $$"})
	waitDone(t, holder, 10*time.Second)
	want(t, holder.ProcessState.ExitCode(), 128+int(syscall.SIGABRT))
	want(t, h.busy(), 0)
}

// test_a_queued_command_shows_in_its_herdr_pane_and_clears_it
func TestAQueuedCommandShowsInItsHerdrPaneAndClearsIt(t *testing.T) {
	h := newHeavy(t)
	herdr := filepath.Join(h.base, "bin/herdr")
	os.WriteFile(herdr, []byte("#!/bin/sh\necho \"herdr $*\" >> \"$FAKE_LOG\"\n"), 0o755)
	h.hold(nil)
	done := h.run([]string{"--wait-min", "0.005", "true"}, "HERDR_BIN_PATH="+herdr,
		"HERDR_SOCKET_PATH="+filepath.Join(h.base, "herdr.sock"))
	want(t, done.code, 75)
	data, _ := os.ReadFile(h.log)
	var calls []string
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "herdr ") {
			calls = append(calls, line)
		}
	}
	want(t, calls, []string{"herdr pane report-metadata w1:p7 --source lane-heavy --title heavy: queued (1 slots busy) " +
		"--state-label working=heavy: queued",
		"herdr pane report-metadata w1:p7 --source lane-heavy --clear-title --clear-state-labels"})
	os.WriteFile(h.log, nil, 0o644)
	h.run([]string{"--wait-min", "0.005", "true"}, "HERDR_BIN_PATH="+herdr)
	data, _ = os.ReadFile(h.log)
	lacks(t, string(data), "herdr ")
}

// test_on_rex_a_queued_command_is_a_child_record_and_its_block_holds_the_slot
func TestOnRexAQueuedCommandIsAChildRecordAndItsBlockHoldsTheSlot(t *testing.T) {
	h := newHeavy(t)
	rex := []string{"HERDR_PANE_ID=", "REX_BLOCK=block:01-holder"}
	holder := h.hold(nil, rex...)
	busy := rows(h.status(), "slots")[0]
	want(t, []any{busy["pid"], busy["pane"]}, []any{holder.Process.Pid, "block:01-holder"})
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	defer slave.Close()
	done := h.run([]string{"--wait-min", "0.005", "true"}, append(rex, "LOOMUX_NOTICE_TTY="+slave.Name())...)
	want(t, done.code, 75)
	var written []byte
	chunks := make(chan []byte, 16)
	go func() {
		buffer := make([]byte, 4096)
		for {
			n, err := master.Read(buffer)
			if n > 0 {
				chunks <- append([]byte{}, buffer[:n]...)
			}
			if err != nil {
				return
			}
		}
	}()
collect:
	for {
		select {
		case chunk := <-chunks:
			written = append(written, chunk...)
		case <-time.After(300 * time.Millisecond):
			break collect
		}
	}
	records := regexp.MustCompile("\x1b\\]7501;([^\x1b]*)\x1b\\\\").FindAllSubmatch(written, -1)
	want(t, len(records), 2)
	working := map[string]string{}
	for _, pair := range strings.Split(string(records[0][1]), ":") {
		key, value, _ := strings.Cut(pair, "=")
		working[key] = value
	}
	want(t, []string{working["state"], working["app"]}, []string{"working", "lane-heavy"})
	if !strings.HasPrefix(working["id"], "lane-heavy-") {
		t.Fatal(working)
	}
	message, _ := base64.StdEncoding.DecodeString(working["msg"])
	want(t, string(message), "heavy: queued (1 slots busy)")
	want(t, string(records[1][1]), "state=clear:id="+working["id"])
	has(t, done.stderr, "slot 1: pid")
	has(t, done.stderr, "block:01-holder")
}

// test_busy_slots_wait_then_time_out_without_running
func TestBusySlotsWaitThenTimeOutWithoutRunning(t *testing.T) {
	h := newHeavy(t)
	h.hold(nil)
	marker := filepath.Join(h.base, "ran")
	done := h.run([]string{"--wait-min", "0.005", "touch", marker})
	want(t, done.code, 75)
	if exists(marker) {
		t.Fatal("it ran")
	}
	has(t, done.stderr, "no free slot (1 busy); waiting up to 0.005 min")
	has(t, done.stderr, "the command did not run")
	has(t, done.stderr, fmt.Sprintf("slot 1: pid %d", h.holders[0].Process.Pid))
	has(t, done.stderr, "wait longer (--wait-min N)")
	report := h.status()
	want(t, []any{report["waiting"], report["stale_waiting"]}, []any{[]any{}, []any{}})
	left, _ := filepath.Glob(filepath.Join(h.dir, "waiting", "*.json"))
	want(t, len(left), 0)
	withWait, _ := gokitConstants(h.env, map[string]any{"mux_heavy.WAIT_MIN": 0})
	saved := h.env
	h.env = withWait
	want(t, h.run([]string{"touch", marker}).code, 75)
	h.env = saved
	nested := h.run([]string{"--wait-min", "0", "echo", "inner"}, "LANE_HEAVY_SLOT=1")
	want(t, []any{nested.code, nested.stdout}, []any{0, "inner\n"})
}

// test_a_waiter_runs_once_a_slot_frees_and_status_lists_it
func TestAWaiterRunsOnceASlotFreesAndStatusListsIt(t *testing.T) {
	h := newHeavy(t)
	holder := h.hold(nil)
	waiter, out, errs := h.start([]string{"echo", "after"})
	waitFor(t, "a waiter", func() bool { return len(rows(h.status(), "waiting")) > 0 })
	report := h.status()
	busy := rows(report, "slots")[0]
	want(t, []any{busy["slot"], busy["busy"], busy["pid"], busy["pane"], busy["cwd"]},
		[]any{1, true, holder.Process.Pid, "w1:p7", h.base})
	if !strings.HasPrefix(busy["command"].(string), "sh -c") || busy["elapsed_s"].(float64) < 0 {
		t.Fatal(busy)
	}
	want(t, rows(report, "waiting")[0]["command"], "echo after")
	text := h.run([]string{"status"}).stdout
	has(t, text, "slots: 1/1 busy")
	has(t, text, fmt.Sprintf("dir: %s (from LANE_HEAVY_DIR)", h.dir))
	has(t, text, fmt.Sprintf("slot 1  pid %d", holder.Process.Pid))
	has(t, text, "waiting: 1")
	has(t, text, fmt.Sprintf("on %v cores; setup budget about %v lanes", report["cores"], report["lane_budget"]))
	os.WriteFile(filepath.Join(h.base, "release"), nil, 0o644)
	waitDone(t, waiter, 10*time.Second)
	want(t, []any{waiter.ProcessState.ExitCode(), out.String()}, []any{0, "after\n"})
	has(t, errs.String(), "waiting up to 30 min")
	want(t, len(rows(h.status(), "waiting")), 0)
}

// test_a_waiter_takes_no_ticket_and_the_freed_slot_goes_to_a_live_waiter
func TestAWaiterTakesNoTicketAndTheFreedSlotGoesToALiveWaiter(t *testing.T) {
	h := newHeavy(t)
	os.MkdirAll(filepath.Join(h.dir, "waiting"), 0o700)
	gone := deadPID()
	dead := filepath.Join(h.dir, "waiting", fmt.Sprintf("%d.json", gone))
	os.WriteFile(dead, []byte(fmt.Sprintf(`{"pid": %d, "command": "killed", "started": %f, "seq": 1}`, gone,
		now()-60)), 0o644)
	holder := h.hold(nil)
	waiter, out, errs := h.start([]string{"echo", "freed"})
	marker := filepath.Join(h.dir, "waiting", fmt.Sprintf("%d.json", waiter.Process.Pid))
	waitFor(t, "the marker", func() bool { return exists(marker) })
	var info map[string]any
	data, _ := os.ReadFile(marker)
	jsonUnmarshal(data, &info)
	want(t, []any{info["pid"], info["command"]}, []any{waiter.Process.Pid, "echo freed"})
	if _, ok := info["seq"]; ok {
		t.Fatal("a ticket")
	}
	if flockHeld(marker) || exists(filepath.Join(h.dir, "queue.lock")) || exists(dead) {
		t.Fatal("a lock, a queue, or the dead marker")
	}
	want(t, rows(h.status(), "waiting")[0]["pid"], waiter.Process.Pid)
	os.WriteFile(filepath.Join(h.base, "release"), nil, 0o644)
	waitDone(t, holder, 10*time.Second)
	waitDone(t, waiter, 10*time.Second)
	want(t, []any{waiter.ProcessState.ExitCode(), out.String()}, []any{0, "freed\n"})
	lacks(t, errs.String(), "first come")
	if exists(marker) {
		t.Fatal("marker left")
	}
	want(t, len(rows(h.status(), "waiting")), 0)
}

// test_the_slot_of_a_killed_owner_is_free_at_once
func TestTheSlotOfAKilledOwnerIsFreeAtOnce(t *testing.T) {
	h := newHeavy(t)
	pidFile := filepath.Join(h.base, "command.pid")
	holder := h.hold([]string{"sh", "-c", fmt.Sprintf("echo $$ > '%s'; exec sleep 30", pidFile)})
	// The owner is killed once its command runs (holding the slot is not enough: the slot badge is set before the
	// command starts, and an owner killed then has no command left to outlive it).
	waitFor(t, "the pid file", func() bool { return exists(pidFile) })
	holder.Process.Kill()
	waitDone(t, holder, 10*time.Second)
	defer func() {
		data, _ := os.ReadFile(pidFile)
		if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
			syscall.Kill(pid, syscall.SIGKILL)
		}
	}()
	done := h.run([]string{"--wait-min", "0", "echo", "reclaimed"})
	want(t, []any{done.code, done.stdout}, []any{0, "reclaimed\n"})
	want(t, h.busy(), 0)
}
