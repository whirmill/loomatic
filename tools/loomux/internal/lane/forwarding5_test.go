package lane

// tools/mux/tests/lane/test_lane_forwarding.py, part 5 (ForwardedWaitTests): a forwarded wait runs there against
// this machine's cursor; the cursor here advances only for a delivered outcome.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// forwardedChildren are this test's `lane forwarded` processes (here or there): their environment names its base.
func (f *forward) forwardedChildren() []string {
	out, _ := exec.Command("ps", "-ww", "-eo", "pid=,args=").Output()
	var found []string
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || !strings.Contains(line, "forwarded --interface") {
			continue
		}
		shown, err := exec.Command("ps", "eww", "-o", "args=", "-p", fields[0]).Output()
		if err == nil && strings.Contains(string(shown), f.base) {
			found = append(found, strings.TrimSpace(line))
		}
	}
	return found
}

// awaitForwardedChildren waits until this test's forwarded children are gone (forwardedChildren), up to 15 s, else the
// test fails naming them.
func (f *forward) awaitForwardedChildren() {
	f.t.Helper()
	if !waitUntil(15*time.Second, func() bool { return len(f.forwardedChildren()) == 0 }) {
		f.t.Errorf("forwarded children still run 15 s after their caller ended: %v", f.forwardedChildren())
	}
}

// heldRun is a lane wait or watch here on a forwarded lane, started in the background (startHeld): box2's `lane
// forwarded` child holds it there and ends on its own once its caller here is gone (its stdin's end), removing its
// .remote-pid markers and scratch in peer-state as it goes. A test's end before that child's raced TempDir's removal
// of peer-state ("directory not empty", #531), so every end of the run waits for its forwarded children too.
type heldRun struct {
	f       *forward
	command *exec.Cmd
	reaped  sync.Once
}

// startHeld starts command (a `lane wait` or `watch` of f's lane binary) in its own session. Its cleanup, registered
// after newForward's temporary directory and so run before that directory's removal, kills the run's group and waits
// for its forwarded children, for a test that never stopped it (a failed assertion).
func (f *forward) startHeld(command *exec.Cmd) *heldRun {
	f.t.Helper()
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := command.Start(); err != nil {
		f.t.Fatal(err)
	}
	h := &heldRun{f: f, command: command}
	f.t.Cleanup(func() { h.end(syscall.SIGKILL, 0) })
	return h
}

// stop ends the run (SIGTERM to its group, SIGKILL 20 s later) and waits until its forwarded children are gone.
func (h *heldRun) stop() { h.end(syscall.SIGTERM, 20*time.Second) }

// wait waits for the run to end on its own (its group killed past timeout), then for its forwarded children to go.
func (h *heldRun) wait(timeout time.Duration) { h.end(0, timeout) }

// end signals the run's group with sig (none for 0), reaps the run and waits for its forwarded children; once only,
// so a later end (the cleanup after a stop or wait) neither signals a pid that may be another's by then nor scans for
// the children again. A run not ended by SIGKILL has its group killed past grace (a positive one): that kill is made
// only while the run is not reaped yet, and end never returns while it may still run. The one window left is the
// grace's expiry at the very moment the run exits: an unreaped zombie's group, or one with members left, is still
// this run's; only a group gone whole may be another's, after a pid wraparound within that instant.
func (h *heldRun) end(sig syscall.Signal, grace time.Duration) {
	h.f.t.Helper()
	h.reaped.Do(func() {
		pid := h.command.Process.Pid
		if sig != 0 {
			syscall.Kill(-pid, sig)
		}
		var timer *time.Timer
		var reaped atomic.Bool
		fired := make(chan struct{})
		if sig != syscall.SIGKILL && grace > 0 {
			timer = time.AfterFunc(grace, func() {
				defer close(fired)
				if !reaped.Load() {
					syscall.Kill(-pid, syscall.SIGKILL)
				}
			})
		}
		h.command.Wait()
		reaped.Store(true)
		if timer != nil && !timer.Stop() {
			<-fired // it fired: its kill has run or is running; never return before it ends
		}
		h.f.awaitForwardedChildren()
	})
}

// waitForResult runs `lane args` while the result is written once the send's record there is new and armed says
// nothing is missing (the watch armed on each machine; nil: at once; else the test fails, saying what armed says), at
// least 1100 ms after that record (a later mtime than the send's).
func (f *forward) waitForResult(result string, args []string, armed func() string, extra ...string) laneRun {
	if assignmentOf(f.peer, "fix-x")["result_path"] != result {
		f.nameResult("fix-x", result)
	}
	var before any
	if args[0] == "send" {
		before = assignmentOf(f.peer, "fix-x")["sent"]
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		waitUntil(30*time.Second, func() bool {
			sent := assignmentOf(f.peer, "fix-x")["sent"]
			return sent != nil && sent != before
		})
		recorded := time.Now()
		if armed != nil {
			missing := ""
			if !waitUntil(30*time.Second, func() bool { missing = armed(); return missing == "" }) {
				f.t.Errorf("the watch never armed: %s", missing)
			}
		}
		time.Sleep(time.Until(recorded.Add(1100 * time.Millisecond))) // sleep mtime: a later mtime than the send's
		os.WriteFile(result, []byte("findings\nRESULT: done\n"), 0o644)
	}()
	out := f.lane(args, extra...)
	<-done
	return out
}

// watchArmedOn is what a watch over fix-x there and lanes here has not armed yet ("" once both armed): each machine's
// child of its fan-out, by its log's line on exactly its lanes (here, the parent watch's own line names fix-x too).
func (f *forward) watchArmedOn(lanes ...string) func() string {
	return func() string {
		for _, lane := range lanes {
			if armedThere(f.lanes, lane, lanes...) == 0 {
				return fmt.Sprintf("this machine's on %v; %s's log:\n%s", lanes, lane, fileText(f.lanes+"/"+lane+"/.meta/log"))
			}
		}
		if armedThere(f.peer, "fix-x", "fix-x") == 0 {
			return "box2's on fix-x; its log there:\n" + fileText(f.peer+"/fix-x/.meta/log")
		}
		return ""
	}
}

func TestAForwardedWaitNeverAdvancesTheTargetsCursorAndTheCallersOnlyOnceDelivered(t *testing.T) {
	f := newForward(t)
	f.start("fix-x", nil)
	result := f.base + "/result.md"
	out := f.waitForResult(result, []string{"send", "fix-x", "go", "--foreground", "--timeout-min", "0.5"}, nil)
	if out.code != 0 || !strings.Contains(out.stdout, result+" ends with 'RESULT: done'") {
		t.Fatal(out)
	}
	meta := f.peer + "/fix-x/.meta"
	waits, _ := filepath.Glob(globEscape(meta) + "/wait-*.pid")
	if exists(meta+"/pid") || len(waits) != 0 {
		t.Fatal(waits)
	}
	for _, root := range []string{f.peer, f.lanes} {
		for _, suffix := range []string{".sent", ".seen", ".events", ".announced"} {
			if exists(root + "/fix-x" + suffix) {
				t.Error(root, suffix)
			}
		}
	}
	sha := digestOf(t, result)
	rows := usageRowsOf(f.peer, "fix-x")
	var events []string
	for _, row := range rows {
		if row.Str("ev") != "arm" {
			events = append(events, row.Str("ev"))
		}
	}
	if assignmentOf(f.peer, "fix-x")["delivered"] != sha || readMap(t, f.lanes+"/fix-x/.meta/cursor-w9:p1")["result"] != sha ||
		exists(f.peer+"/fix-x/.meta/cursor-w9:p1") || strings.Join(events, ",") != "start,send,deliver" || rows[len(rows)-1].Str("caller") != "w9:p1" {
		t.Fatal(events)
	}
	if again := f.lane([]string{"wait", "fix-x", "--foreground", "--timeout-min", "0.05"}); strings.Contains(again.stdout, "RESULT: done") {
		t.Error(again)
	}
}

func TestAForwardedSendDropsEveryCallersCursorKeptHere(t *testing.T) {
	f := newForward(t)
	f.start("fix-x", nil)
	meta := f.lanes + "/fix-x/.meta"
	for _, who := range []string{"w9:p1", "default", "block:zz"} {
		writeJSONFile(t, meta+"/cursor-"+who, map[string]any{"send_id": "s-old", "result": strings.Repeat("a", 64), "sent": 1.0})
	}
	sent := f.lane([]string{"send", "fix-x", "next", "--no-wait", "--as", "other-caller"})
	cursors, _ := filepath.Glob(globEscape(meta) + "/cursor-*")
	if sent.code != 0 || len(cursors) != 0 || !exists(meta+"/forward.json") {
		t.Error(sent, cursors)
	}
}

func TestAForwardedAddendumKeepsTheResultThisCallerWasGiven(t *testing.T) {
	f := newForward(t)
	f.start("fix-x", nil)
	result := f.nameResult("fix-x", f.base+"/result.md")
	if sent := f.lane([]string{"send", "fix-x", "go", "--no-wait"}); sent.code != 0 {
		t.Fatal(sent)
	}
	os.WriteFile(result, []byte("findings\nRESULT: done\n"), 0o644)
	if told := f.lane([]string{"wait", "fix-x", "--foreground", "--timeout-min", "0.3"}); !strings.Contains(told.stdout, "ends with 'RESULT: done'") {
		t.Fatal(told)
	}
	if again := f.lane([]string{"send", "fix-x", "also this", "--no-wait"}); again.code != 0 {
		t.Fatal(again)
	}
	kept := f.lanes + "/fix-x/.meta/cursor-w9:p1"
	answered := digestOf(t, result)
	if cursor := readMap(t, kept); cursor["answered"] != answered || cursor["sent"] != nil {
		t.Fatal(cursor)
	}
	// the result is there before each wait starts, and a wait judges what is there before its deadline: the shortest
	// window rules out its second report
	if waited := f.lane([]string{"wait", "fix-x", "--foreground", "--timeout-min", "0.02"}, "FAKE_STATE=working"); strings.Contains(waited.stdout, "RESULT: done") ||
		!strings.Contains(waited.stdout, "timed out") {
		t.Fatal(waited)
	}
	time.Sleep(1100 * time.Millisecond) // sleep mtime: a later mtime than the result's for the checkpoint
	line, _ := json.Marshal(map[string]any{"time": time.Now().Format("2006-01-02T15:04:05-0700"), "pane": "p", "kind": "summary", "text": "halfway there"})
	appendLine(f.peer+"/fix-x/.meta/checkpoints", string(line))
	checked := f.lane([]string{"wait", "fix-x", "--foreground", "--timeout-min", "0.1"}, "FAKE_STATE=working")
	if cursor := readMap(t, kept); checked.code != 4 || !strings.Contains(checked.stdout, "halfway there") || cursor["kind"] != "checkpoint" || cursor["answered"] != answered {
		t.Fatal(checked, cursor)
	}
	if waited := f.lane([]string{"wait", "fix-x", "--foreground", "--timeout-min", "0.02"}, "FAKE_STATE=working"); strings.Contains(waited.stdout, "RESULT: done") {
		t.Fatal(waited)
	}
	os.WriteFile(result, []byte("findings, amended\nRESULT: done\n"), 0o644)
	if answer := f.lane([]string{"wait", "fix-x", "--foreground", "--timeout-min", "0.3"}); !strings.Contains(answer.stdout, "ends with 'RESULT: done'") {
		t.Error(answer)
	}
}

func TestAForwardedAddendumKeepsTheCursorWhenTheStartThereRecordedNoPaneIdentity(t *testing.T) {
	f := newForward(t)
	f.start("fix-x", nil)
	result := f.nameResult("fix-x", f.base+"/result.md")
	if sent := f.lane([]string{"send", "fix-x", "go", "--no-wait"}); sent.code != 0 {
		t.Fatal(sent)
	}
	os.WriteFile(result, []byte("findings\nRESULT: done\n"), 0o644)
	if told := f.lane([]string{"wait", "fix-x", "--foreground", "--timeout-min", "0.3"}); !strings.Contains(told.stdout, "ends with 'RESULT: done'") {
		t.Fatal(told)
	}
	record := f.peerRecord("fix-x")
	delete(record, "server")
	delete(record, "instance")
	writeJSONFile(t, f.peer+"/fix-x/.meta/lane.json", record)
	if again := f.lane([]string{"send", "fix-x", "also this", "--no-wait"}); again.code != 0 {
		t.Fatal(again)
	}
	kept := f.lanes + "/fix-x/.meta/cursor-w9:p1"
	if !exists(kept) || readMap(t, kept)["answered"] != digestOf(t, result) {
		t.Error("the addendum wiped the result this caller was given")
	}
}

func TestAnOutcomeThatWasNotDeliveredLeavesTheCursorHere(t *testing.T) {
	f := newForward(t)
	f.start("fix-x", nil)
	result := f.nameResult("fix-x", f.base+"/result.md")
	if sent := f.lane([]string{"send", "fix-x", "go", "--no-wait"}); sent.code != 0 {
		t.Fatal(sent)
	}
	before := assignmentOf(f.peer, "fix-x")
	os.WriteFile(result, []byte("findings\nRESULT: done\n"), 0o644)
	reader, writer, _ := os.Pipe()
	reader.Close() // nobody reads the outcome: it cannot be delivered
	wait := exec.Command(f.laneBin, "wait", "fix-x", "--foreground", "--timeout-min", "0.3")
	wait.Env, wait.Stdout = f.env(), writer
	held := f.startHeld(wait)
	writer.Close()
	held.wait(60 * time.Second)
	if status := wait.ProcessState.Sys().(syscall.WaitStatus); status.Signaled() || wait.ProcessState.ExitCode() != 0 {
		t.Fatalf("the wait whose outcome nobody read ended by %v (Python: BrokenPipeError caught, exit 0)", wait.ProcessState)
	}
	if assignmentOf(f.peer, "fix-x")["send_id"] != before["send_id"] || exists(f.lanes+"/fix-x/.meta/cursor-w9:p1") {
		t.Fatal("given to this caller")
	}
	if again := f.lane([]string{"wait", "fix-x", "--foreground", "--timeout-min", "0.3"}); !strings.Contains(again.stdout, "RESULT: done") {
		t.Error(again)
	}
}

func TestAWatchOverMachinesRearmsEveryNameWithoutAnOutcome(t *testing.T) {
	f := newForward(t)
	f.start("fix-x", nil)
	for _, name := range []string{"here-x", "here-y"} {
		if local := f.lane([]string{"start", name, "--kind", "claude", "--cwd", f.worktree, "--share-cwd"}); local.code != 0 {
			t.Fatal(local)
		}
	}
	result := f.nameResult("fix-x", f.base+"/result.md")
	if sent := f.lane([]string{"send", "fix-x", "go", "--no-wait"}); sent.code != 0 {
		t.Fatal(sent)
	}
	out := f.waitForResult(result, []string{"watch", "fix-x", "here-x", "here-y", "--foreground", "--timeout-min", "0.5"},
		f.watchArmedOn("here-x", "here-y"), "FAKE_STATE=idle")
	var rearm []string
	for _, line := range strings.Split(out.stdout, "\n") {
		if strings.HasPrefix(line, "Re-arm:") {
			rearm = append(rearm, line)
		}
	}
	if out.code != 0 || !strings.Contains(out.stdout, "ends with 'RESULT: done' (lane idle)") || strings.Contains(out.stdout, "nothing left to watch") ||
		strings.Join(rearm, "|") != "Re-arm: lane watch here-x here-y --timeout-min 0.5" {
		t.Error(out)
	}
}

func TestAWatchOverTwoMachinesEndsTheOtherOnTheFirstOutcome(t *testing.T) {
	f := newForward(t)
	f.start("fix-x", nil)
	if local := f.lane([]string{"start", "here-x", "--kind", "claude", "--cwd", f.worktree}); local.code != 0 {
		t.Fatal(local)
	}
	result := f.nameResult("fix-x", f.base+"/result.md")
	if sent := f.lane([]string{"send", "fix-x", "go", "--no-wait"}); sent.code != 0 {
		t.Fatal(sent)
	}
	out := f.waitForResult(result, []string{"watch", "fix-x", "here-x", "--foreground", "--timeout-min", "0.5"},
		f.watchArmedOn("here-x"), "FAKE_STATE=working")
	text := strings.TrimRight(out.stdout, "\n")
	cut := strings.LastIndex(text, "\n")
	if out.code != 0 || cut < 0 || !strings.Contains(out.stdout, "fix-x") || !strings.Contains(out.stdout, "RESULT: done") ||
		strings.Contains(text[:cut], "here-x") || text[cut+1:] != "Re-arm: lane watch fix-x here-x --timeout-min 0.5" {
		t.Fatal(out)
	}
	waitUntil(15*time.Second, func() bool { return len(f.forwardedChildren()) == 0 })
	if children := f.forwardedChildren(); len(children) != 0 {
		t.Fatal(children)
	}
	if assignmentOf(f.peer, "fix-x")["delivered"] != digestOf(t, result) || assignmentOf(f.lanes, "here-x")["delivered"] != nil {
		t.Error(assignmentOf(f.peer, "fix-x"), assignmentOf(f.lanes, "here-x"))
	}
}

func TestALocalLanesResultDeliveredByAWatchOverTwoMachinesIsSeenHere(t *testing.T) {
	f := newForward(t)
	f.start("fix-x", nil)
	if local := f.lane([]string{"start", "here-x", "--kind", "claude", "--cwd", f.worktree}); local.code != 0 {
		t.Fatal(local)
	}
	result := f.nameResult("here-x", f.base+"/here-result.md")
	if sent := f.lane([]string{"send", "here-x", "go", "--no-wait"}); sent.code != 0 {
		t.Fatal(sent)
	}
	time.Sleep(1100 * time.Millisecond) // sleep mtime: a later mtime than the send's
	os.WriteFile(result, []byte("findings\nRESULT: done\n"), 0o644)
	out := f.lane([]string{"watch", "fix-x", "here-x", "--foreground", "--timeout-min", "0.5"}, "FAKE_STATE=working")
	if out.code != 0 || !strings.Contains(out.stdout, "here-x") || !strings.Contains(out.stdout, "RESULT: done") ||
		assignmentOf(f.lanes, "here-x")["delivered"] != digestOf(t, result) || exists(f.lanes+"/fix-x/.meta/assignment.json") {
		t.Error(out, assignmentOf(f.lanes, "here-x"))
	}
}

func TestACodexThreadIsWokenHereNeverThere(t *testing.T) {
	f := newForward(t)
	f.start("fix-x", nil)
	result := f.nameResult("fix-x", f.base+"/result.md")
	armed := f.lane([]string{"send", "fix-x", "go", "--thread", "thread-1", "--timeout-min", "0.5"})
	if armed.code != 0 || !strings.Contains(armed.stdout, "wakes Codex thread thread-1") {
		t.Fatal(armed)
	}
	// The detached wait releases its pid marker before it wakes the thread and records the delivery in fix-x/.meta
	// (sending.go's waitArmed): the test waits for that process itself to end, or the removal of its temporary
	// directory races with those writes ("directory not empty", #425).
	var waitPID int
	armedLine := regexp.MustCompile(`armed lane=fix-x .*?pid=(\d+)`)
	waitUntil(30*time.Second, func() bool {
		if match := armedLine.FindStringSubmatch(fileText(f.lanes + "/fix-x/.meta/log")); match != nil {
			waitPID, _ = strconv.Atoi(match[1])
		}
		return waitPID != 0
	})
	if waitPID == 0 {
		t.Fatal("no detached wait armed")
	}
	t.Cleanup(func() {
		if !waitUntil(30*time.Second, func() bool { return !processAlive(waitPID) }) {
			syscall.Kill(waitPID, syscall.SIGKILL)
			waitUntil(10*time.Second, func() bool { return !processAlive(waitPID) })
		}
	})
	time.Sleep(time.Second) // sleep mtime: a later mtime than the send's
	os.WriteFile(result, []byte("findings\nRESULT: done\n"), 0o644)
	log := f.base + "/codex.log"
	waitUntil(40*time.Second, func() bool { return exists(log) })
	var rows []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(fileText(log)), "\n") {
		row := map[string]any{}
		json.Unmarshal([]byte(line), &row)
		rows = append(rows, row)
	}
	if len(rows) != 1 || rows[0]["peer"] != false {
		t.Fatal(rows)
	}
	argv := rows[0]["argv"].([]any)
	if len(argv) < 3 || argv[0] != "queue" || argv[1] != "--thread" || argv[2] != "thread-1" || !strings.Contains(argv[len(argv)-1].(string), "RESULT: done") {
		t.Fatal(argv)
	}
	for _, line := range f.peerCalls() {
		if strings.Contains(line, "--thread") {
			t.Error(line)
		}
	}
	waitUntil(30*time.Second, func() bool { return !exists(f.lanes + "/fix-x/.meta/pid") })
	if exists(f.lanes + "/fix-x/.meta/pid") {
		t.Error("the detached wait here never ended")
	}
	if !waitUntil(30*time.Second, func() bool { return !processAlive(waitPID) }) {
		t.Error("the detached wait here never exited")
	}
}

// heldWait is a foreground wait here on a lane that stays working, held there (startHeld).
func (f *forward) heldWait() *heldRun {
	wait := exec.Command(f.laneBin, "wait", "fix-x", "--foreground", "--timeout-min", "1")
	wait.Env = f.env("FAKE_STATE=working")
	return f.startHeld(wait)
}

func TestAHeldWaitThereEndsWithItsCaller(t *testing.T) {
	f := newForward(t)
	f.start("fix-x", nil)
	f.nameResult("fix-x", f.base+"/never.md")
	wait := f.heldWait()
	waitUntil(15*time.Second, func() bool { return len(f.forwardedChildren()) > 0 })
	marker := f.peer + "/fix-x/.meta/remote-pid"
	waitUntil(10*time.Second, func() bool { return exists(marker) })
	if !exists(marker) {
		t.Fatal("no remote-pid there names the held wait", f.forwardedChildren())
	}
	held := readMap(t, marker)
	var pids []string
	for _, line := range f.forwardedChildren() {
		pids = append(pids, strings.Fields(line)[0])
	}
	if held["lane"] != "fix-x" || !contains(pids, pyText(held["pid"])) {
		t.Fatal(held, pids)
	}
	wait.stop() // and waits until its forwarded children are gone
	scratch, _ := os.ReadDir(f.peer + "/.forwarded")
	if len(f.forwardedChildren()) != 0 || exists(marker) || len(scratch) != 0 {
		t.Error(f.forwardedChildren(), scratch)
	}
}

func TestAHeldWaitThereCountsAsArmedInStatusThereAndHere(t *testing.T) {
	f := newForward(t)
	f.start("fix-x", nil)
	f.nameResult("fix-x", f.base+"/never.md")
	defer f.heldWait().stop()
	marker := f.peer + "/fix-x/.meta/remote-pid"
	waitUntil(15*time.Second, func() bool { return exists(marker) })
	if !exists(marker) {
		t.Fatal("no remote-pid there names the held wait")
	}
	there := f.lane([]string{"status", "--json", "--all"}, "XDG_STATE_HOME="+filepath.Dir(f.peer), "FAKE_ON_PEER=1", "FAKE_STATE=working", "HERDR_PANE_ID=")
	here := f.lane([]string{"status", "--json"}, "FAKE_STATE=working")
	for label, out := range map[string]laneRun{"there": there, "here": here} {
		row := rowsByLane(t, out.stdout)["fix-x"]
		marks, _ := json.Marshal(row["marks"])
		warnings, _ := json.Marshal(row["warnings"])
		if out.code != 0 || row["wait_armed"] != true || strings.Contains(string(marks), "NO WAIT ARMED") || strings.Contains(string(warnings), "no wait is armed") {
			t.Error(label, out)
		}
	}
}
