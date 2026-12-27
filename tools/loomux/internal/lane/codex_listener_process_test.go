package lane

// #554 with real processes, on the Rex and Herdr CLI fakes: `lane start` run by a stand-in Codex app-server ensures the
// supervised listener, detached; a fake `codex queue` gets an event told while it is free and two told while it is busy
// with another; a second start leaves the listener alone; killed, it is started again and tells what it missed; and it
// ends, its supervisor too, once the Codex in the pane does.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// fakeCodexQueue is `codex` for the scene: a queue call logs its thread and message, one line each, then waits while
// $FAKE_CODEX.hold is there, or $FAKE_CODEX.hold-<thread>; anything else is a login check.
const fakeCodexQueue = `#!/bin/sh
[ "$1" = queue ] || { echo "Logged in using ChatGPT"; exit 0; }
printf '%s|%s\n' "$3" "$(printf '%s' "$5" | tr '\n' ' ')" >> "$FAKE_CODEX"
while [ -e "$FAKE_CODEX.hold" ] || [ -e "$FAKE_CODEX.hold-$3" ]; do sleep 0.05; done
`

// startedListenerLine is what a start says of the listener it started for a harness: its pid and its supervisor's.
var startedListenerLine = regexp.MustCompile("(?m)^(codex|agy) listener: started \\(pid (\\d+)\\).*`kill (\\d+)`$")

// codexTerminal is a stand-in for Codex in the caller's pane: a process named codex that ends when told to.
func codexTerminal(t *testing.T) (int, func()) {
	t.Helper()
	command := exec.Command("cat")
	command.Args[0] = "codex"
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	input, _ := command.StdinPipe()
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() { command.Wait(); close(ended) }()
	end := func() { input.Close(); <-ended }
	t.Cleanup(end)
	return command.Process.Pid, end
}

// codexPS stands in front of ps: a listing with terminals leaves out the Codex sessions of the machine the test runs on,
// each of which could be the caller's.
const codexPS = `#!/bin/sh
case "$*" in
  *tpgid=*) PS "$@" | awk '!($4 > 0 && /codex/)' ;;
  *) exec PS "$@" ;;
esac
`

// servedByCodex is run as Codex's app-server runs a command: below a process named codex that is not below the pane's
// program. It returns the output.
func servedByCodex(t *testing.T, run *exec.Cmd) string {
	t.Helper()
	out, err := asCodex(t, run).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %v\n%s", run.Args, err, out)
	}
	return string(out)
}

// fakeCodexIn puts the scene's codex and ps in bin, once: a running supervisor may be running them.
func fakeCodexIn(t *testing.T, bin string) {
	t.Helper()
	writeScript(t, bin+"/codex", fakeCodexQueue)
	ps, err := exec.LookPath("ps")
	if err != nil {
		t.Fatal(err)
	}
	writeScript(t, bin+"/ps", strings.ReplaceAll(codexPS, "PS ", ps+" "))
}

// asCodex is run below a process whose command line is Codex's app-server's: a shell that reads the script app-server.
func asCodex(t *testing.T, run *exec.Cmd) *exec.Cmd {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(dir+"/app-server", []byte("shift 2; cd \"$1\"; shift; \"$@\"; exit $?\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	served := exec.Command("/bin/sh", append([]string{"app-server", "--listen", "unix://", run.Dir}, run.Args...)...)
	served.Args[0], served.Env, served.Dir = "codex", run.Env, dir
	served.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // on no terminal, as the app-server's daemon
	return served
}

// pushesIn are the events of kind pushed to thread t-1 in the queue calls logged at path.
func pushesIn(path, kind string) []string {
	var found []string
	for _, line := range strings.Split(fileText(path), "\n") {
		if strings.HasPrefix(line, "t-1|"+codexEventHead+" lane-event "+kind+" ") {
			found = append(found, line)
		}
	}
	return found
}

// askedIn appends a question to a lane's checkpoint log.
func askedIn(t *testing.T, log, text string) {
	t.Helper()
	file, err := os.OpenFile(log, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(file, jsonvalue.Dump(jsonvalue.NewObject("kind", "question", "text", text)))
	file.Close()
}

// listenedTo waits until the listener has its place in lane (kept in lanes): what is recorded from then on is news to it.
func listenedTo(t *testing.T, lanes, lane string) {
	t.Helper()
	if !waitUntil(30*time.Second, func() bool {
		found, _ := filepath.Glob(lanes + "/" + lane + "/.meta/" + HeardPrefix + "*")
		return len(found) == 1
	}) {
		t.Fatalf("%s is not listened to", lane)
	}
}

// startedCodex are the pids a start's output names: the listener it started and its supervisor, stopped with the test.
func startedCodex(t *testing.T, out string) (int, int) {
	t.Helper()
	return startedListener(t, "codex", out)
}

// startedListener is startedCodex for the harness name.
func startedListener(t *testing.T, name, out string) (int, int) {
	t.Helper()
	said := startedListenerLine.FindStringSubmatch(out)
	if said == nil || said[1] != name {
		t.Fatalf("no listener was started:\n%s", out)
	}
	listener, _ := strconv.Atoi(said[2])
	keeper, _ := strconv.Atoi(said[3])
	t.Cleanup(func() { // waited for: they write below the test's temporary directory
		syscall.Kill(keeper, syscall.SIGTERM)
		if !waitUntil(20*time.Second, func() bool { return !processAlive(listener) && !processAlive(keeper) }) {
			t.Errorf("listener %d or its supervisor %d outlived a stop", listener, keeper)
		}
	})
	return listener, keeper
}

// codexScene is that scene: lane runs `lane` as Codex's app-server would, for thread t-1.
func codexScene(t *testing.T, m mineScene, bin, queue string, command func(args ...string) *exec.Cmd, codex int, end func()) {
	fakeCodexIn(t, bin)
	start := func(name string) string {
		t.Helper()
		return servedByCodex(t, command("start", name, "--kind", "claude", "--share-cwd"))
	}
	pushes := func(kind string) []string { return pushesIn(queue, kind) }
	arrived := func(kind string, count int) string {
		t.Helper()
		if !waitUntil(30*time.Second, func() bool { return len(pushes(kind)) >= count }) {
			t.Fatalf("%d %s push(es) wanted:\n%s", count, kind, fileText(queue))
		}
		return pushes(kind)[count-1]
	}
	listener := func() (int, int) {
		row := rowsByLane(t, m.lane([]string{"status", "--json"}).stdout)["lane-x"]
		found, _ := row["listener"].(map[string]any)
		pid, _ := found["pid"].(float64)
		kept, _ := found["supervisor_pid"].(float64)
		return int(pid), int(kept)
	}
	first, keeper := startedCodex(t, start("lane-x"))
	if pid, kept := listener(); pid != first || kept != keeper {
		t.Errorf("status names %d kept by %d, the start %d by %d", pid, kept, first, keeper)
	}
	checkpoint := func(text string) {
		t.Helper()
		askedIn(t, m.lanes+"/lane-x/.meta/checkpoints", text)
	}
	listenedTo(t, m.lanes, "lane-x")
	checkpoint("while free")
	if line := arrived("question", 1); !strings.Contains(line, `text="while free"`) {
		t.Errorf("pushed %q", line)
	}
	writeScript(t, queue+".hold", "")
	checkpoint("holds it")
	arrived("question", 2)
	checkpoint("while busy")
	_, _, finish := m.task("lane-x")
	finish()
	if len(pushes("result")) != 0 {
		t.Error("a push before the one under way ended")
	}
	os.Remove(queue + ".hold")
	if line := arrived("question", 3); !strings.Contains(line, `text="while busy"`) {
		t.Errorf("pushed %q", line)
	}
	arrived("result", 1)
	if out := start("lane-y"); !strings.Contains(out, fmt.Sprintf("codex listener: alive (pid %d)", first)) || !processAlive(first) {
		t.Errorf("the second start: %s", out)
	}
	syscall.Kill(first, syscall.SIGKILL)
	second := 0
	if !waitUntil(30*time.Second, func() bool { pid, kept := listener(); second = pid; return pid != 0 && kept == keeper }) || second == first {
		t.Fatalf("killed, it was not started again (%d)", second)
	}
	checkpoint("after its restart")
	if line := arrived("question", 4); !strings.Contains(line, `text="after its restart"`) {
		t.Errorf("pushed %q", line)
	}
	if len(pushes("end"))+len(pushes("resync")) > 1 { // the restart's, if the lanes ask something of the caller
		t.Errorf("pushed besides:\n%s", fileText(queue))
	}
	end() // the Codex in the pane, not the app-server
	if !waitUntil(20*time.Second, func() bool { return !processAlive(second) && !processAlive(keeper) }) {
		t.Errorf("they outlived their Codex (pid %d)", codex)
	}
}

// parallelScene: starts of one pane that run together share one listener and one supervisor, and each says so.
func parallelScene(t *testing.T, bin string, command func(args ...string) *exec.Cmd, codex int) {
	fakeCodexIn(t, bin)
	names := []string{"lane-x", "lane-y", "lane-z"}
	outs := make([]string, len(names))
	var commands []*exec.Cmd
	for _, name := range names {
		commands = append(commands, asCodex(t, command("start", name, "--kind", "claude", "--share-cwd")))
	}
	var all sync.WaitGroup
	for index := range names {
		all.Go(func() {
			out, err := commands[index].CombinedOutput()
			outs[index] = fmt.Sprint(string(out), err)
		})
	}
	all.Wait()
	listeners := map[string]bool{}
	for _, out := range outs {
		if said := regexp.MustCompile(`(?m)^codex listener: (?:started|alive) \(pid (\d+)\)`).FindStringSubmatch(out); said != nil {
			listeners[said[1]] = true
			if strings.Contains(out, "started (pid") {
				startedCodex(t, out)
			}
		} else {
			t.Errorf("it names no listener:\n%s", out)
		}
	}
	rows, _ := psRows()
	supervisors := 0
	for _, row := range rows {
		if strings.Contains(row.command, fmt.Sprintf("--consumer-pid %d ", codex)) && strings.HasSuffix(row.command, " --supervise") {
			supervisors++
		}
	}
	if len(listeners) != 1 || supervisors != 1 {
		t.Errorf("listeners %v, %d supervisors:\n%s", listeners, supervisors, strings.Join(outs, "\n"))
	}
}

// codexOnRex is the Rex scene's fixture: its caller's pane runs a stand-in Codex.
func codexOnRex(t *testing.T, f *rexFixture) (queue string, command func(args ...string) *exec.Cmd, codex int, end func()) {
	codex, end = codexTerminal(t)
	f.editState(func(state map[string]any) {
		state["blocks"].(map[string]any)[rexCaller].(map[string]any)["pid"] = codex
	})
	queue = f.tmp + "/codex-queue"
	f.fixed = append(f.fixed, "FAKE_CODEX="+queue)
	return queue, func(args ...string) *exec.Cmd {
		command := exec.Command(f.laneBin, append(args, "--cwd", f.cwd)...)
		command.Env, command.Dir = f.env("CODEX_THREAD_ID=t-1", "CLAUDE_CODE_SESSION_ID=", "FAKE_AGENT_MODE=idle"), f.tmp
		return command
	}, codex, end
}

// codexOnHerdr is the Herdr scene's: the app-server's HERDR_PANE_ID names another pane (the fixture's w9:p9), and the
// listener is for the one Herdr says the thread is in.
func codexOnHerdr(t *testing.T, l *lifecycle) (queue string, command func(args ...string) *exec.Cmd, codex int, end func()) {
	codex, end = codexTerminal(t)
	queue = l.base + "/codex-queue"
	l.constants["mux_lane.config.WATCH_POLL_S"] = 0.2
	l.fixed = append(l.fixed, "FAKE_CODEX="+queue, fmt.Sprintf("FAKE_SHELL_PID=%d", codex), "LANE_IDLE_GRACE_S=600")
	writeJSONFile(t, l.state, map[string]any{"panes": []any{map[string]any{"pane_id": "w1:p1", "tab_id": "w1:t1",
		"workspace_id": "w1", "label": "coordinator", "agent_session": map[string]any{"value": "t-1"}}}})
	return queue, func(args ...string) *exec.Cmd {
		command := exec.Command(l.laneBin, append(args, "--cwd", l.cwd)...)
		command.Env, command.Dir = l.env("CODEX_THREAD_ID=t-1", "CLAUDE_CODE_SESSION_ID="), l.base
		return command
	}, codex, end
}

func TestARexStartKeepsACodexListenerUntilItsCodexEnds(t *testing.T) {
	f := newRexFixture(t)
	queue, command, codex, end := codexOnRex(t, f)
	codexScene(t, rexMineScene(t, f), f.bin, queue, command, codex, end)
}

func TestAHerdrStartKeepsACodexListenerUntilItsCodexEnds(t *testing.T) {
	l := newLifecycle(t)
	queue, command, codex, end := codexOnHerdr(t, l)
	codexScene(t, herdrMineScene(t, l), l.bin, queue, command, codex, end)
}

func TestRexStartsThatRunTogetherShareOneCodexListener(t *testing.T) {
	f := newRexFixture(t)
	_, command, codex, _ := codexOnRex(t, f)
	parallelScene(t, f.bin, command, codex)
}

func TestHerdrStartsThatRunTogetherShareOneCodexListener(t *testing.T) {
	l := newLifecycle(t)
	_, command, codex, _ := codexOnHerdr(t, l)
	parallelScene(t, l.bin, command, codex)
}

// takeoverScene: another thread of the app-server starts a lane from the same pane: its listener replaces the first
// thread's, which is told once, and the events go to the new one.
func takeoverScene(t *testing.T, bin, queue, lanes string, command func(args ...string) *exec.Cmd) {
	fakeCodexIn(t, bin)
	start := func(name, thread string) (int, int) {
		t.Helper()
		run := command("start", name, "--kind", "claude", "--share-cwd")
		run.Env = append(run.Env, "CODEX_THREAD_ID="+thread)
		return startedCodex(t, servedByCodex(t, run))
	}
	first, keeper := start("lane-x", "t-1")
	second, _ := start("lane-y", "t-2")
	lines := func(prefix string) int { return strings.Count("\n"+fileText(queue), "\n"+prefix) }
	if !waitUntil(30*time.Second, func() bool { return lines("t-1|[lane listener] From a program, not the user: another ") == 1 }) {
		t.Errorf("the first thread was not told:\n%s", fileText(queue))
	}
	if !waitUntil(20*time.Second, func() bool { return !processAlive(first) && !processAlive(keeper) }) || !processAlive(second) {
		t.Error("not one listener is left, the second thread's")
	}
	listenedTo(t, lanes, "lane-x")
	askedIn(t, lanes+"/lane-x/.meta/checkpoints", "whose")
	if !waitUntil(30*time.Second, func() bool { return lines("t-2|"+codexEventHead+" lane-event question ") == 1 }) ||
		lines("t-1|") != 1 {
		t.Errorf("the queue:\n%s", fileText(queue))
	}
}

// draining leaves a listener that ended with its message to the thread it replaced still under way (codex queue hangs): the
// second thread's took the pane of the first's, then their lanes were closed. It returns that listener, its supervisor and
// the process of the message, and how to start a lane.
func draining(t *testing.T, bin, queue, lanes string, command func(args ...string) *exec.Cmd) (listener, keeper int, message int64,
	start func(name, thread string) string) {
	t.Helper()
	fakeCodexIn(t, bin)
	start = func(name, thread string) string {
		t.Helper()
		run := command("start", name, "--kind", "claude", "--share-cwd")
		run.Env = append(run.Env, "CODEX_THREAD_ID="+thread)
		return servedByCodex(t, run)
	}
	startedCodex(t, start("lane-x", "t-1"))
	os.WriteFile(queue+".hold-t-1", nil, 0o644)          // its events for the second thread are taken
	t.Cleanup(func() { os.Remove(queue + ".hold-t-1") }) // frees a message left behind
	listener, keeper = startedCodex(t, start("lane-y", "t-2"))
	if !waitUntil(30*time.Second, func() bool {
		rows, _ := psRows()
		for pid, row := range rows {
			if row.parent == int64(listener) && strings.Contains(row.command, "queue --thread t-1 ") {
				message = pid
			}
		}
		return message != 0
	}) {
		t.Fatalf("no message to the first thread is under way:\n%s", fileText(queue))
	}
	listenedTo(t, lanes, "lane-x")
	listenedTo(t, lanes, "lane-y")
	for _, lane := range []string{"lane-x", "lane-y"} {
		if err := os.Rename(lanes+"/"+lane, filepath.Dir(lanes)+"/closed-"+lane); err != nil {
			t.Fatal(err)
		}
	}
	if !waitUntil(30*time.Second, func() bool {
		found, _ := filepath.Glob(lanes + "/.watch-mine/subscribe-*.pid")
		return len(found) == 0
	}) {
		logs, _ := filepath.Glob(lanes + "/.watch-mine/codex-*.log")
		t.Fatalf("it did not end with its last lane:\n%s\n%s", fileText(queue), fileText(strings.Join(logs, "")))
	}
	return listener, keeper, message, start
}

// drainingStartScene: a start of the same thread while its earlier listener ends its message gets a listener of its own, soon.
func drainingStartScene(t *testing.T, bin, queue, lanes string, command func(args ...string) *exec.Cmd) {
	earlier, _, message, start := draining(t, bin, queue, lanes, command)
	began := time.Now()
	listener, _ := startedCodex(t, start("lane-z", "t-2"))
	if took := time.Since(began); listener == earlier || took > 12*time.Second {
		t.Errorf("listener %d (the earlier one: %d) after %v", listener, earlier, took)
	}
	if processAlive(earlier) || processAlive(int(message)) {
		t.Error("the earlier listener or its message still runs")
	}
	listenedTo(t, lanes, "lane-z")
}

// drainingStopScene: a stop while a listener that ended ends its message stops that message too, and is no failure.
func drainingStopScene(t *testing.T, bin, queue, lanes string, command func(args ...string) *exec.Cmd) {
	listener, keeper, message, _ := draining(t, bin, queue, lanes, command)
	if !processAlive(int(message)) {
		t.Fatal("the message had ended by the stop")
	}
	syscall.Kill(listener, syscall.SIGTERM)
	if !waitUntil(10*time.Second, func() bool { return !processAlive(listener) && !processAlive(keeper) }) {
		t.Error("the listener or its supervisor outlived the stop")
	}
	if !waitUntil(5*time.Second, func() bool { return !processAlive(int(message)) }) {
		t.Error("its message was left running")
	}
	logs, _ := filepath.Glob(lanes + "/.watch-mine/codex-*.log")
	if len(logs) != 1 || strings.Count(fileText(logs[0]), "listener ended (exit 0)") != 1 ||
		strings.Count(fileText(logs[0]), "listener ended ") != 1 {
		t.Errorf("logs %v: %s", logs, fileText(logs[0]))
	}
}

func TestAStartOnRexBesideAListenerEndingItsMessageGetsItsOwn(t *testing.T) {
	f := newRexFixture(t)
	queue, command, _, _ := codexOnRex(t, f)
	drainingStartScene(t, f.bin, queue, f.lanes, command)
}

func TestAStartOnHerdrBesideAListenerEndingItsMessageGetsItsOwn(t *testing.T) {
	l := newLifecycle(t)
	queue, command, _, _ := codexOnHerdr(t, l)
	unknownSession(t, l)
	drainingStartScene(t, l.bin, queue, l.lanes(), command)
}

func TestAStopOnRexOfAListenerEndingItsMessageStopsThat(t *testing.T) {
	f := newRexFixture(t)
	queue, command, _, _ := codexOnRex(t, f)
	drainingStopScene(t, f.bin, queue, f.lanes, command)
}

func TestAStopOnHerdrOfAListenerEndingItsMessageStopsThat(t *testing.T) {
	l := newLifecycle(t)
	queue, command, _, _ := codexOnHerdr(t, l)
	unknownSession(t, l)
	drainingStopScene(t, l.bin, queue, l.lanes(), command)
}

// unknownSession makes Herdr say nothing of the thread in the caller's pane: it would name one only.
func unknownSession(t *testing.T, l *lifecycle) {
	t.Helper()
	writeJSONFile(t, l.state, map[string]any{"panes": []any{map[string]any{"pane_id": "w1:p1", "tab_id": "w1:t1",
		"workspace_id": "w1", "label": "coordinator"}}})
}

func TestARexThreadWhoseListenerIsReplacedIsTold(t *testing.T) {
	f := newRexFixture(t)
	queue, command, _, _ := codexOnRex(t, f)
	takeoverScene(t, f.bin, queue, f.lanes, command)
}

func TestAHerdrThreadWhoseListenerIsReplacedIsTold(t *testing.T) {
	l := newLifecycle(t)
	queue, command, _, _ := codexOnHerdr(t, l)
	unknownSession(t, l)
	takeoverScene(t, l.bin, queue, l.lanes(), command)
}

// slowStreamSSH stands in front of the fixture's ssh: a listener's calls wait 2 s.
const slowStreamSSH = `#!/bin/sh
case "$(ps -o command= -p $PPID)" in *" subscribe "*) sleep 2 ;; esac
exec "$(dirname "$0")/ssh-held" "$@"
`

// farCodexScene: a start sent to another machine ensures the listener too, which queues that lane's events; stopping its
// supervisor stops it.
func farCodexScene(t *testing.T, bin, queue, lanes, peerLanes string, run *exec.Cmd) {
	fakeCodexIn(t, bin)
	out := servedByCodex(t, run)
	if strings.Contains(out, "runs no hook on a lane's state") {
		t.Errorf("beside a listener it names a gap:\n%s", out)
	}
	listener, keeper := startedCodex(t, out)
	listenedTo(t, lanes, "fwd-r")
	askedIn(t, peerLanes+"/fwd-r/.meta/checkpoints", "from afar")
	if !waitUntil(30*time.Second, func() bool { return len(pushesIn(queue, "question")) == 1 }) {
		t.Fatalf("not pushed:\n%s", fileText(queue))
	}
	if line := pushesIn(queue, "question")[0]; !strings.Contains(line, ` lane=fwd-r machine=box2 text="from afar"`) {
		t.Errorf("pushed %q", line)
	}
	if ready := pushesIn(queue, "ready"); len(ready) != 0 { // it started with no lane on this machine
		t.Errorf("pushed %q", ready)
	}
	syscall.Kill(keeper, syscall.SIGTERM)
	if !waitUntil(20*time.Second, func() bool { return !processAlive(listener) && !processAlive(keeper) }) {
		t.Error("stopping the supervisor left something running")
	}
}

func TestARexStartOnAnotherMachineEnsuresTheCodexListenerHere(t *testing.T) {
	r := newForwardedRex(t)
	codex, _ := codexTerminal(t)
	r.editState(func(state map[string]any) {
		state["blocks"].(map[string]any)[rexCaller].(map[string]any)["pid"] = codex
	})
	queue := r.tmp + "/codex-queue"
	// its stream to box2 is slow: the lane is not served yet when the start ends
	if err := os.Rename(r.bin+"/ssh", r.bin+"/ssh-held"); err != nil {
		t.Fatal(err)
	}
	writeScript(t, r.bin+"/ssh", slowStreamSSH)
	command := exec.Command(r.laneBin, "start", "fwd-r", "--kind", "claude", "--machine", "box2", "--cwd", r.cwd)
	command.Env, command.Dir = r.env("CODEX_THREAD_ID=t-1", "CLAUDE_CODE_SESSION_ID=", "FAKE_AGENT_MODE=working",
		"FAKE_CODEX="+queue), r.tmp
	farCodexScene(t, r.bin, queue, r.lanes, r.peerLanes, command)
}

// The app-server's HERDR_PANE_ID names another pane: the lane's records name the one Herdr says the thread is in.
func TestAHerdrStartOnAnotherMachineEnsuresTheCodexListenerHere(t *testing.T) {
	f := newForward(t)
	t.Cleanup(f.awaitForwardedChildren)
	codex, _ := codexTerminal(t)
	queue := f.base + "/codex-queue"
	command := exec.Command(f.laneBin, "start", "fwd-r", "--kind", "claude", "--machine", "box2", "--cwd", f.worktree)
	command.Env, command.Dir = f.env("CODEX_THREAD_ID=t-1", "FAKE_PANE_SESSION=t-1", "HERDR_PANE_ID=w8:p8", "FAKE_STATE=working",
		fmt.Sprintf("FAKE_SHELL_PID=%d", codex), "FAKE_CODEX="+queue), f.base
	farCodexScene(t, f.bin, queue, f.lanes, f.peer, command)
	if pane := jsonvalue.ReadObject(f.lanes + "/fwd-r/.meta/forward.json").Value("coordinator"); pane != "w9:p1" {
		t.Errorf("its pointer names %v", pane)
	}
}
