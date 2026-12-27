package lane

// #550: `lane subscribe --mine` as a process, on the Rex and Herdr CLI fakes: killed (SIGKILL) with a result's line
// written and its cursor not moved yet, it tells the result again under the same id at its next start; it ends once its
// reader closes its end, however idle, and a killed one leaves no lock behind. #551: a second one of the same pane takes
// the first one's place (exit 5), one ends with its consumer, and `lane status` counts it as armed only while it lives.

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// piped is a `lane` process whose standard output is a pipe the test reads by line.
type piped struct {
	*spawned
	reader *os.File
	lines  chan string
}

// overPipe starts command (its environment set) in a session of its own, its output read by line.
func overPipe(t *testing.T, command *exec.Cmd) *piped {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	p := &piped{&spawned{command: command, done: make(chan error, 1)}, reader, make(chan string, 64)}
	command.Stdout, command.Stderr = writer, &p.errOut
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	writer.Close()
	go func() { p.done <- command.Wait() }()
	go func() {
		scanner := bufio.NewScanner(reader)
		for scanner.Scan() {
			p.lines <- scanner.Text()
		}
		close(p.lines)
	}()
	t.Cleanup(func() { p.stop(t); reader.Close() })
	return p
}

// next is its next line, of kind.
func (p *piped) next(t *testing.T, kind string) string {
	t.Helper()
	select {
	case line, open := <-p.lines:
		if !open || !strings.HasPrefix(line, EventMark+" "+kind+" id=") {
			t.Fatalf("want a %s line, got %q (open %v)", kind, line, open)
		}
		return line
	case <-time.After(30 * time.Second):
		t.Fatalf("no %s line", kind)
	}
	return ""
}

func idOf(line string) string { return strings.TrimPrefix(strings.Fields(line)[2], "id=") }

// subscribeScene is that scene on a multiplexer's CLI fake: m's lanes and commands, and `lane` with args as a command.
func subscribeScene(t *testing.T, m mineScene, command func(args ...string) *exec.Cmd) {
	listen := func() *piped { t.Helper(); return overPipe(t, command("subscribe", "--mine")) }
	m.start("lane-x")
	_, _, finish := m.task("lane-x")
	first := listen()
	first.next(t, "resync")
	lock := holdLock(t, m.lanes) // the cursor waits for it: the listener stands between the line and its cursor
	finish()
	told := first.next(t, "result")
	first.command.Process.Kill()
	first.wait(t, 10*time.Second)
	lock.release()
	assignment := func() *jsonvalue.Object { return jsonvalue.ReadObject(m.lanes + "/lane-x/.meta/assignment.json") }
	if assignment().Truthy("delivered") {
		t.Fatal("killed after its cursor moved: no kill in between")
	}
	again := listen()
	if line := again.next(t, "resync"); strings.Contains(line, " seen ") || !strings.Contains(line, "(not told yet)") {
		t.Error("the next start:", line)
	}
	if line := again.next(t, "result"); idOf(line) != idOf(told) || !strings.HasSuffix(line, " next: lane result lane-x") {
		t.Errorf("told again: %q, before %q", line, told)
	}
	if !waitUntil(10*time.Second, func() bool { return assignment().Truthy("delivered") }) {
		t.Fatal("its cursor never moved")
	}
	again.reader.Close() // its reader goes away while it is idle
	if gone := again.wait(t, 20*time.Second); gone.code != 0 || gone.stderr != "" {
		t.Error("its reader gone:", gone)
	}
	last := listen()
	if line := last.next(t, "resync"); !strings.Contains(line, "result: RESULT: done;") {
		t.Error("the last start:", line)
	}
	last.command.Process.Signal(syscall.SIGTERM)
	if stopped := last.wait(t, 10*time.Second); stopped.code != 128+int(syscall.SIGTERM) {
		t.Error("stopped:", stopped)
	}
	if line, open := <-last.lines; open {
		t.Errorf("after its resync: %q", line)
	}
}

// listenerScene: the listener of a pane is replaced by the next one, which tells what the first had not, and ends with
// its consumer; the lane counts as armed while one lives, and not once it was killed.
func listenerScene(t *testing.T, m mineScene, command func(args ...string) *exec.Cmd) {
	m.start("lane-x")
	_, _, finish := m.task("lane-x")
	armed := func(when string, by *piped) {
		t.Helper()
		row := rowsByLane(t, m.lane([]string{"status", "--json"}).stdout)["lane-x"]
		found, _ := row["listener"].(map[string]any)
		if (by != nil) != (row["wait_armed"] == true) || by != nil && found["pid"] != float64(by.command.Process.Pid) ||
			by == nil && row["listener"] != nil || row["listened"] != (by != nil) {
			t.Errorf("%s: armed %v, listener %v, listened %v", when, row["wait_armed"], row["listener"], row["listened"])
		}
	}
	armed("none started", nil)
	consumer := exec.Command("cat") // lives until its input closes
	input, _ := consumer.StdinPipe()
	if err := consumer.Start(); err != nil {
		t.Fatal(err)
	}
	reaped := make(chan struct{})
	end := sync.OnceFunc(func() { input.Close(); <-reaped })
	go func() { consumer.Wait(); close(reaped) }()
	t.Cleanup(end)
	listen := func() *piped {
		t.Helper()
		p := overPipe(t, command("subscribe", "--mine"))
		p.next(t, "resync")
		return p
	}
	first := listen()
	armed("the first", first)
	lock := holdLock(t, m.lanes) // the first stands between the result's line and its cursor when it is replaced
	finish()
	told := first.next(t, "result")
	second := overPipe(t, command("subscribe", "--mine", "--consumer-pid", strconv.Itoa(consumer.Process.Pid)))
	if ended := first.wait(t, 10*time.Second); ended.code != ReplacedExit || ended.stdout != "" || !strings.HasPrefix(ended.stderr,
		"lane subscribe: a newer listener of your pane (") || !strings.HasSuffix(ended.stderr, fmt.Sprintf(
		"; pid %d) took over: start none (exit 5).\n", second.command.Process.Pid)) {
		t.Error("the first, replaced:", ended)
	}
	if line, open := <-first.lines; open {
		t.Errorf("the first after its last event: %q", line)
	}
	lock.release()
	second.next(t, "resync")
	if line := second.next(t, "result"); idOf(line) != idOf(told) {
		t.Errorf("the second: %q, the first told %q", line, told)
	}
	armed("the second", second)
	end() // its output stays open: only the process it lives by is gone
	if ended := second.wait(t, 10*time.Second); ended.code != 0 || ended.stderr != "" {
		t.Error("the second, its consumer gone:", ended)
	}
	if line, open := <-second.lines; open {
		t.Errorf("the second after its consumer: %q", line)
	}
	if left, _ := filepath.Glob(m.lanes + "/.watch-mine/*"); len(left) != 1 || !strings.HasSuffix(left[0], ".lock") {
		t.Errorf("left behind: %v", left)
	}
	armed("its consumer gone", nil)
	third := listen()
	armed("the third", third)
	third.command.Process.Kill()
	third.wait(t, 10*time.Second)
	armed("the third, killed", nil)
}

// withPaneProgram gives the fake Rex's caller block a program that runs.
func withPaneProgram(f *rexFixture) *rexFixture {
	f.editState(func(state map[string]any) {
		state["blocks"].(map[string]any)[rexCaller].(map[string]any)["pid"] = shellStandIn()
	})
	return f
}

func rexSubscribe(f *rexFixture) func(args ...string) *exec.Cmd {
	return func(args ...string) *exec.Cmd {
		command := exec.Command(f.laneBin, args...)
		command.Env, command.Dir = f.env(), f.tmp
		return command
	}
}

func herdrSubscribe(l *lifecycle) func(args ...string) *exec.Cmd {
	return func(args ...string) *exec.Cmd {
		command := exec.Command(l.laneBin, args...)
		command.Env = l.env("LANE_IDLE_GRACE_S=600")
		return command
	}
}

func TestARexListenerIsReplacedAndEndsWithItsConsumer(t *testing.T) {
	f := newRexFixture(t)
	listenerScene(t, rexMineScene(t, withPaneProgram(f)), rexSubscribe(f))
}

func TestAHerdrListenerIsReplacedAndEndsWithItsConsumer(t *testing.T) {
	l := newLifecycle(t)
	l.constants["mux_lane.config.WATCH_POLL_S"] = 0.2
	l.fixed = append(l.fixed, "HERDR_PANE_ID=w1:p1")
	listenerScene(t, herdrMineScene(t, l), herdrSubscribe(l))
}

func TestARexSubscriberKilledMidEventTellsItAgainAndEndsWithItsReader(t *testing.T) {
	f := newRexFixture(t)
	subscribeScene(t, rexMineScene(t, withPaneProgram(f)), rexSubscribe(f))
}

func TestAHerdrSubscriberKilledMidEventTellsItAgainAndEndsWithItsReader(t *testing.T) {
	l := newLifecycle(t)
	l.constants["mux_lane.config.WATCH_POLL_S"] = 0.2
	l.fixed = append(l.fixed, "HERDR_PANE_ID=w1:p1") // the caller's own pane, as its session says
	subscribeScene(t, herdrMineScene(t, l), herdrSubscribe(l))
}

func TestAHerdrSubscriberTakesItsCallerFromHerdrNotFromAnInheritedVariable(t *testing.T) {
	l := newLifecycle(t)
	pane := func(id, session string) map[string]any {
		return map[string]any{"pane_id": id, "tab_id": "w1:t1", "workspace_id": "w1", "label": id,
			"agent_session": map[string]any{"value": session}}
	}
	writeJSONFile(t, l.state, map[string]any{"panes": []any{pane("w1:p1", "thread-1"), pane("w1:p2", "thread-2")}})
	// a command of the Codex session in w1:p2, run by the app-server the pane w1:p1 started
	run := func(variable string, argv ...string) laneRun {
		return l.lane(append([]string{"subscribe", "--mine"}, argv...), "CODEX_THREAD_ID=thread-2",
			"CLAUDE_CODE_SESSION_ID=", "HERDR_PANE_ID="+variable)
	}
	for _, argv := range [][]string{nil, {"--as", "w1:p1"}, {"--as", "w1:p2"}} {
		if done := run("w1:p1", argv...); done.code != 1 || done.stdout != "" || !strings.Contains(done.stderr,
			"names another caller's pane (w1:p1) and Herdr says yours is w1:p2") {
			t.Errorf("%v: %s", argv, done)
		}
	}
	if locks, _ := os.ReadDir(l.lanes() + "/.watch-mine"); len(locks) != 0 {
		t.Errorf("refused, yet it made %v", locks)
	}
	for _, variable := range []string{"w1:p2", ""} {
		if done := run(variable); done.code != 0 || !strings.HasPrefix(done.stdout, EventMark+" end id=mine."+
			shortDigest("w1:p2")+".") {
			t.Errorf("%q: %s", variable, done)
		}
	}
}

// slowClose stands in front of a fixture's multiplexer: its answer to a pane's close comes 2 s after the pane is gone.
const slowClose = `#!/bin/sh
"$0-held" "$@"
code=$?
case " $* " in *" pane close "*|*" block close "*) sleep 2 ;; esac
exit $code
`

// closeScene: the caller closes a lane its listener follows (#581): however long the close takes once the pane is gone,
// the listener tells no `gone`, only that no lane is left.
func closeScene(t *testing.T, m mineScene, mux string, command func(args ...string) *exec.Cmd) {
	m.start("lane-x")
	listener := overPipe(t, command("subscribe", "--mine"))
	listener.next(t, "resync")
	if err := os.Rename(mux, mux+"-held"); err != nil {
		t.Fatal(err)
	}
	writeScript(t, mux, slowClose)
	began := time.Now()
	if closed := m.lane([]string{"close", "lane-x", "--wait"}); closed.code != 0 || time.Since(began) < 2*time.Second || !strings.Contains(closed.stdout, "closed and released") {
		t.Fatal(closed)
	}
	if ended := listener.wait(t, 20*time.Second); ended.code != 0 || ended.stderr != "" {
		t.Error("the listener:", ended)
	}
	last := ""
	for line := range listener.lines {
		if last = line; strings.HasPrefix(line, EventMark+" gone ") {
			t.Errorf("told of the lane its caller closed: %q", line)
		}
	}
	if !strings.HasPrefix(last, EventMark+" end ") {
		t.Errorf("its last line: %q", last)
	}
}

func TestARexListenerTellsNoGoneOfTheLaneItsCallerCloses(t *testing.T) {
	f := newRexFixture(t)
	closeScene(t, rexMineScene(t, withPaneProgram(f)), f.bin+"/rex", rexSubscribe(f))
}

func TestAHerdrListenerTellsNoGoneOfTheLaneItsCallerCloses(t *testing.T) {
	l := newLifecycle(t)
	l.constants["mux_lane.config.WATCH_POLL_S"] = 0.2
	l.fixed = append(l.fixed, "HERDR_PANE_ID=w1:p1")
	closeScene(t, herdrMineScene(t, l), l.bin+"/herdr", herdrSubscribe(l))
}
