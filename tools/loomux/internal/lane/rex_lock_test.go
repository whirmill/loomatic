package lane

// tools/mux/tests/lane/test_lane_rex_lock.py: `lane` on Rex under a held state lock (the bounded lock, outcomes printed
// before their records), signal safety, the codex queue timeout and the stream's spawn.

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// stateLockHolder holds the lane state directory's lock (flock on the directory, as the engine takes it) until released.
type stateLockHolder struct{ fd int }

func holdLock(t *testing.T, lanes string) *stateLockHolder {
	t.Helper()
	os.MkdirAll(lanes, 0o755)
	fd, err := syscall.Open(lanes, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	holder := &stateLockHolder{fd}
	t.Cleanup(holder.release)
	return holder
}

func (h *stateLockHolder) release() {
	if h.fd >= 0 {
		syscall.Close(h.fd)
		h.fd = -1
	}
}

// assigned gives started lane name a task (its assignment record) whose result file is path.
func (f *rexFixture) assigned(name, path string, sent float64, sendID string) {
	record := f.record(name)
	record["result_file"] = path
	f.writeJSON(f.lanes+"/"+name+"/.meta/lane.json", record)
	assign(f.t, f.lanes, name, sent, path, sendID, map[string]any{"checkpoints": map[string]any{"lane": name,
		"file": nil, "pattern": "^CHECKPOINT", "log": 0, "lines": 0}})
}

func (f *rexFixture) sentRecord(name string) map[string]any {
	record := map[string]any{}
	if data, err := os.ReadFile(f.lanes + "/" + name + "/.meta/assignment.json"); err == nil {
		json.Unmarshal(data, &record)
	}
	return record
}

func (f *rexFixture) deliveries(name string) []*jsonvalue.Object {
	var rows []*jsonvalue.Object
	for _, row := range usageRowsOf(f.lanes, name) {
		if row.Value("ev") == "deliver" {
			rows = append(rows, row)
		}
	}
	return rows
}

func nowSeconds() float64 { return float64(time.Now().UnixNano()) / 1e9 }

func TestRexSendWithLockHeldErrorsCleanlyAndSubmitsNothing(t *testing.T) {
	f := newRexFixture(t)
	f.start("lane-rb", "claude", "idle")
	before := len(f.calls())
	holdLock(t, f.lanes)
	f.constants["mux_lane.config.LOCK_TIMEOUT_S"] = 0.3
	for _, extra := range []string{"--foreground", "--no-wait"} {
		began := time.Now()
		done := f.lane([]string{"send", "lane-rb", "hello", extra})
		if time.Since(began) > 5*time.Second || done.code != 1 || !strings.Contains(done.stderr,
			"state lock busy: nothing was sent") || !strings.Contains(done.stderr, "not a lane result") {
			t.Errorf("%s: %s after %v", extra, done, time.Since(began))
		}
	}
	if pastes := callsWhere(f.calls()[before:], func(c []string) bool { return prefixed(c, "api", "call", "block.event") }); len(pastes) != 0 ||
		len(f.sentRecord("lane-rb")) != 0 {
		t.Errorf("pastes %v record %v", pastes, f.sentRecord("lane-rb"))
	}
}

func TestRexThirtySecondLockHolderSendWaitWatchExitPromptlyAndTheNextWaitGivesItAgain(t *testing.T) {
	f := newRexFixture(t)
	bounded := 0.5
	sent := nowSeconds() - 5
	// 1) wait under a held lock
	f.start("lane-rw", "claude", "idle")
	resultW := f.tmp + "/rex-wait.md"
	f.assigned("lane-rw", resultW, sent, "")
	holder := holdLock(t, f.lanes)
	writeScript(t, resultW, "RESULT: done\n")
	began := time.Now()
	f.nameResult("lane-rw", resultW)
	f.constants["mux_lane.config.LOCK_TIMEOUT_S"] = bounded
	waited := f.lane([]string{"wait", "lane-rw", "--foreground"})
	if waited.code != 0 || !strings.Contains(waited.stdout, "RESULT: done") || time.Since(began) > 12*time.Second {
		t.Fatalf("%s after %v", waited, time.Since(began))
	}
	holder.release()
	delete(f.constants, "mux_lane.config.LOCK_TIMEOUT_S")
	if f.sentRecord("lane-rw")["delivered"] != nil {
		t.Fatal("the busy lock let the record be written")
	}
	if again := f.lane([]string{"wait", "lane-rw", "--foreground", "--timeout-min", "0.2"}); !strings.Contains(again.stdout,
		"RESULT: done") || f.sentRecord("lane-rw")["delivered"] != fileDigest(t, resultW) || len(f.deliveries("lane-rw")) != 1 {
		t.Fatal(again)
	}
	// 2) send, the holder starting before the result is written
	f.start("lane-rs", "claude", "idle")
	resultS := f.nameResult("lane-rs", f.tmp+"/rex-send.md")
	f.constants["mux_lane.config.LOCK_TIMEOUT_S"] = bounded
	proc := f.spawn([]string{"send", "lane-rs", "work:0.3:" + resultS + ":RESULT: done", "--foreground", "--timeout-min", "1"})
	if !waitUntil(15*time.Second, func() bool {
		found, _ := filepathGlob(f.lanes + "/lane-rs/.meta/wait-*.pid")
		return len(found) > 0
	}) {
		t.Fatal("the Rex send did not arm")
	}
	holder = holdLock(t, f.lanes)
	began = time.Now()
	done := proc.wait(t, 15*time.Second)
	if done.code != 0 || !strings.Contains(done.stdout, "RESULT: done") || time.Since(began) > 12*time.Second {
		t.Fatal(done)
	}
	holder.release()
	delete(f.constants, "mux_lane.config.LOCK_TIMEOUT_S")
	var sends []any
	for _, row := range usageRowsOf(f.lanes, "lane-rs") {
		if row.Value("ev") == "send" {
			sends = append(sends, row.Value("outcome"))
		}
	}
	if fmt.Sprint(sends) != "[working]" || len(f.deliveries("lane-rs")) != 0 {
		t.Fatalf("sends %v deliveries %v", sends, f.deliveries("lane-rs"))
	}
	if again := f.lane([]string{"wait", "lane-rs", "--foreground", "--timeout-min", "0.2"}); !strings.Contains(again.stdout,
		"RESULT: done") || len(f.deliveries("lane-rs")) != 1 {
		t.Fatal(again)
	}
	// 3) watch on two lanes, the holder starting before the results
	for _, name := range []string{"lane-ra", "lane-rb2"} {
		f.start(name, "claude", "idle")
		f.assigned(name, f.tmp+"/"+name+".md", sent, "")
		writeScript(t, f.tmp+"/"+name+".md", "RESULT: done\n")
	}
	holder = holdLock(t, f.lanes)
	began = time.Now()
	f.constants["mux_lane.config.LOCK_TIMEOUT_S"] = bounded
	watched := f.lane([]string{"watch", "lane-ra", "lane-rb2", "--foreground"})
	if watched.code != 0 || !strings.Contains(watched.stdout, "lane-ra") || !strings.Contains(watched.stdout, "lane-rb2") ||
		time.Since(began) > 12*time.Second {
		t.Fatal(watched)
	}
	holder.release()
	delete(f.constants, "mux_lane.config.LOCK_TIMEOUT_S")
	again := f.lane([]string{"watch", "lane-ra", "lane-rb2", "--foreground", "--timeout-min", "0.2"})
	if strings.Count(again.stdout, "ends with 'RESULT: done'") != 2 {
		t.Fatal(again)
	}
	for _, name := range []string{"lane-ra", "lane-rb2"} {
		if !jsonvalue.Truthy(f.sentRecord(name)["delivered"]) || len(f.deliveries(name)) != 1 {
			t.Errorf("%s: %v", name, f.deliveries(name))
		}
	}
}

func TestRexWatchOnThreeLanesWritesEachRecordOnce(t *testing.T) {
	f := newRexFixture(t)
	lanes := []string{"lane-r1", "lane-r2", "lane-r3"}
	sent := nowSeconds() - 5
	for _, name := range lanes {
		f.start(name, "claude", "idle")
		f.assigned(name, f.tmp+"/"+name+".md", sent, "")
		writeScript(t, f.tmp+"/"+name+".md", "RESULT: done\n")
	}
	trace := f.tmp + "/rex-watch-trace.jsonl"
	f.constants["mux_lane.state.LOCK_TRACE"] = trace
	if done := f.lane(append([]string{"watch"}, append(lanes, "--foreground")...)); done.code != 0 {
		t.Fatal(done)
	}
	writes := 0
	for _, line := range strings.Split(strings.TrimSpace(fileText(trace)), "\n") {
		if where := jsonvalue.Str(jsonvalue.DecodeObject(line).Value("where")); strings.HasPrefix(strings.ToLower(where),
			"assignments.deliver") {
			writes++
		}
	}
	if writes != len(lanes) {
		t.Errorf("%d writes: %s", writes, fileText(trace))
	}
	for _, name := range lanes {
		rows := f.deliveries(name)
		if !jsonvalue.Truthy(f.sentRecord(name)["delivered"]) || len(rows) != 1 || rows[0].Value("outcome") != "result" {
			t.Errorf("%s: %v", name, rows)
		}
	}
}

func TestRexSigtermMidFlushWaitAndWatchPreservesDeliveredAndNoEndedStopped(t *testing.T) {
	f := newRexFixture(t)
	sent := nowSeconds() - 5
	for _, mode := range []string{"wait", "watch"} {
		name := "lane-sig-" + mode
		f.start(name, "claude", "idle")
		path := f.tmp + "/" + name + ".md"
		f.assigned(name, path, sent, "")
		writeScript(t, path, "RESULT: done\n")
		holder := holdLock(t, f.lanes)
		f.nameResult(name, path)
		command := exec.Command(f.laneBin, mode, name, "--foreground")
		command.Env, command.Dir = f.env(), f.tmp
		out, _ := command.StdoutPipe()
		var errOut strings.Builder
		command.Stderr = &errOut
		if err := command.Start(); err != nil {
			t.Fatal(err)
		}
		reader := bufio.NewReader(out)
		line, _ := reader.ReadString('\n')
		if !strings.Contains(line, "RESULT: done") {
			t.Fatalf("%s: %q", mode, line)
		}
		command.Process.Signal(syscall.SIGTERM)
		// sleep unmarked: the SIGTERM reached the flush blocked on the lock: its handling writes nothing while the lock
		// is held, so no record can say it ran (a production marker would)
		time.Sleep(150 * time.Millisecond)
		holder.release()
		rest := new(strings.Builder)
		bufio.NewReader(reader).WriteTo(rest)
		err := command.Wait()
		if err != nil {
			t.Fatalf("%s: %v\n%s%s%s", mode, err, line, rest, errOut.String())
		}
		if !waitUntil(15*time.Second, func() bool { return jsonvalue.Truthy(f.sentRecord(name)["delivered"]) }) {
			t.Fatalf("%s: delivered missing after a SIGTERM while writing it\n%s%s%s\nlog:\n%s\nrecord %v", mode, line, rest,
				errOut.String(), fileText(f.lanes+"/"+name+"/.meta/log"), f.sentRecord(name))
		}
		rows := f.deliveries(name)
		logLines := strings.Split(strings.TrimSpace(fileText(f.lanes+"/"+name+"/.meta/log")), "\n")
		if len(rows) != 1 || rows[0].Value("outcome") != "result" || strings.Contains(logLines[len(logLines)-1], "stopped") {
			t.Errorf("%s: rows %v log %v", mode, rows, logLines)
		}
	}
}

func TestRexCodexQueueTimeoutRecordsNotDeliveredAndFallsBackToANotice(t *testing.T) {
	f := newRexFixture(t)
	f.start("lane-rcq", "claude", "idle")
	path := f.tmp + "/rex-cq.md"
	f.assigned("lane-rcq", path, nowSeconds()-5, "")
	writeScript(t, path, "RESULT: done\n")
	slow := f.tmp + "/slow-codex-bin"
	os.MkdirAll(slow, 0o755)
	writeScript(t, slow+"/codex", "#!/bin/sh\nsleep 10\n")
	f.nameResult("lane-rcq", path)
	f.constants["mux_lane.config.CODEX_QUEUE_TIMEOUT_S"] = 0.4
	began := time.Now()
	done := f.lane([]string{"wait", "lane-rcq", "--thread", "thread-rex", "--no-detach"}, "PATH="+systemPathWith(slow, f.bin),
		"CLAUDE_CODE_SESSION_ID=")
	if done.code != 0 || time.Since(began) > 5*time.Second {
		t.Fatalf("%s after %v", done, time.Since(began))
	}
	log := fileText(f.lanes + "/lane-rcq/.meta/log")
	if f.sentRecord("lane-rcq")["delivered"] != nil || len(f.deliveries("lane-rcq")) != 0 ||
		!strings.Contains(done.stderr, "notice: Lane lane-rcq needs its coordinator") || exists(f.lanes+"/notices.jsonl") ||
		!strings.Contains(log, "Rex notification not shown: no Rex terminal took it (stderr only)") ||
		strings.Contains(log, "fell back to a Rex notification") {
		t.Errorf("%s\n%s", done, log)
	}
}

// streamSpawnMain starts the rex events stream and stops this process with SIGTERM once the bare rex runs (the stop
// handler ends the running calls, as the lane's does).
func streamSpawnMain(pidFile string) {
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM)
	go func() {
		<-stop
		Current.Terminate()
		os.Exit(0)
	}()
	go func() {
		deadline := time.Now().Add(5 * time.Second)
		for !exists(pidFile) && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond) // sleep poll: until the pid file exists
		}
		syscall.Kill(os.Getpid(), syscall.SIGTERM)
	}()
	newRexStream([]string{"block:01"}, "")
	time.Sleep(10 * time.Second) // sleep fake: the stream's child lingers past the SIGTERM it sent itself
	os.Exit(3)
}

func TestRexStreamSigtermDuringSpawnLeavesZeroOrphans(t *testing.T) {
	f := newRexFixture(t)
	pidFile := f.tmp + "/bare-events.pid"
	bare := f.tmp + "/bare-rex"
	writeScript(t, bare, "#!/bin/sh\ncase \" $* \" in *\" events \"*) echo $$ > '"+pidFile+"'; exec sleep 600 ;; esac\n")
	done := runProgram(t, os.Args[0], nil, append(f.env("LANE_REX="+bare), streamSpawnEnv+"="+pidFile))
	if done.code != 0 {
		t.Fatal(done)
	}
	if !waitUntil(5*time.Second, func() bool { return exists(pidFile) }) {
		t.Fatal("the bare rex events did not write its pid")
	}
	var pid int
	fmt.Sscan(fileText(pidFile), &pid)
	t.Cleanup(func() { syscall.Kill(pid, syscall.SIGKILL) })
	if !waitUntil(5*time.Second, func() bool { return syscall.Kill(pid, 0) == syscall.ESRCH }) {
		t.Errorf("the stream left an orphan rex events %d after SIGTERM during its spawn", pid)
	}
}

func TestRexSigtermStorm20IterationsZeroOrphansAndNoLostDelivered(t *testing.T) {
	f := newRexFixture(t)
	f.start("lane-storm", "claude", "idle")
	path := f.tmp + "/storm-result.md"
	for index := range 20 {
		sendID := fmt.Sprintf("send-%d", index)
		f.assigned("lane-storm", path, nowSeconds()-1, sendID)
		writeScript(t, path, fmt.Sprintf("iteration %d\nRESULT: done\n", index))
		proc := f.spawn([]string{"wait", "lane-storm", "--foreground"})
		if delay := time.Duration(index%10) * 40 * time.Millisecond; delay > 0 {
			time.Sleep(delay) // sleep fake: the storm's spread, the SIGTERM landing at a different point of each wait
		}
		proc.command.Process.Signal(syscall.SIGTERM)
		done := proc.wait(t, 15*time.Second)
		if strings.Contains(done.stdout, "RESULT: done") {
			if !waitUntil(10*time.Second, func() bool { return jsonvalue.Truthy(f.sentRecord("lane-storm")["delivered"]) }) {
				t.Fatalf("iteration %d: printed RESULT: done but lost its delivered entry", index)
			}
			found := false
			for _, row := range f.deliveries("lane-storm") {
				found = found || row.Value("send_id") == sendID
			}
			if !found {
				t.Errorf("iteration %d: no delivery row", index)
			}
		}
	}
	if !waitUntil(5*time.Second, func() bool { return len(f.allEventStreams()) == 0 }) {
		t.Errorf("orphan rex events left after the storm: %v", f.allEventStreams())
	}
}
