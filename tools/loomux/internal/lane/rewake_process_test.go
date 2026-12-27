package lane

// #587 with real processes, on the Rex and Herdr CLI fakes: a stand-in Claude Code in the caller's pane runs the hook at
// each turn's end. One waits, armed as `lane status` counts it, and the next one leaves it alone; stopped, killed or left by
// its Claude Code it leaves no process; it wakes with exit 2 and the event on stderr, once.

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// claudeSessionStandIn runs the hook, below a shell as Claude Code does, for each line it reads, and ends with its input.
const claudeSessionStandIn = `n=0; while read -r go; do n=$((n+1)); /bin/sh "$FAKE_CLAUDE.run" "$n" & done`

// claudeHookRun is one hook: its output, errors and exit in <log>.<n>.out, .err and .code. The Herdr fake is told that the
// stand-in is the pane's program.
const claudeHookRun = `FAKE_SHELL_PID=$PPID "$FAKE_CLAUDE_LANE" rewake --claude < "$FAKE_CLAUDE.in" > "$FAKE_CLAUDE.$1.out" 2> "$FAKE_CLAUDE.$1.err"
echo $? > "$FAKE_CLAUDE.$1.code"
`

// childrenOf are the processes pid started that run.
func childrenOf(t *testing.T, pid int64) []int64 {
	t.Helper()
	rows, ok := psRows()
	if !ok {
		t.Fatal("ps does not answer")
	}
	var found []int64
	for child, row := range rows {
		if row.parent == pid {
			found = append(found, child)
		}
	}
	return found
}

func rewakeScene(t *testing.T, m mineScene, log string, claude *exec.Cmd, inPane func(pid int), streams bool) {
	writeScript(t, log+".run", claudeHookRun)
	writeScript(t, log+".in", stopNow)
	claude.Args, claude.Path = []string{"claude", "-c", claudeSessionStandIn}, "/bin/sh"
	claude.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	input, _ := claude.StdinPipe()
	if err := claude.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() { claude.Wait(); close(ended) }()
	end := func() { input.Close(); <-ended }
	t.Cleanup(end)
	inPane(claude.Process.Pid)

	hooks := 0
	hook := func() int { hooks++; io.WriteString(input, "go\n"); return hooks }
	over := func(run, code int) string { // run ended with code: its stderr
		t.Helper()
		path := fmt.Sprintf("%s.%d.", log, run)
		if !waitUntil(30*time.Second, func() bool { return strings.TrimSpace(fileText(path+"code")) != "" }) {
			t.Fatalf("hook %d did not end: %q", run, fileText(path+"err"))
		}
		if got := strings.TrimSpace(fileText(path + "code")); got != strconv.Itoa(code) || fileText(path+"out") != "" {
			t.Errorf("hook %d: exit %s, want %d: %q %q", run, got, code, fileText(path+"out"), fileText(path+"err"))
		}
		return fileText(path + "err")
	}
	quiet := func(run int) {
		t.Helper()
		if said := over(run, 0); said != "" {
			t.Errorf("hook %d said %q", run, said)
		}
	}
	armed := func() int64 { // the listener `lane status` counts as armed on lane-x, 0 for none
		row := rowsByLane(t, m.lane([]string{"status", "--json"}).stdout)["lane-x"]
		found, _ := row["listener"].(map[string]any)
		pid, _ := found["pid"].(float64)
		if consumer, _ := found["consumer_pid"].(float64); row["wait_armed"] != true || row["listened"] != true ||
			int(consumer) != claude.Process.Pid {
			return 0
		}
		return int64(pid)
	}
	waits := func(run int) int64 {
		t.Helper()
		pid := int64(0)
		if !waitUntil(30*time.Second, func() bool { pid = armed(); return pid != 0 }) {
			t.Fatalf("hook %d is not armed: %q", run, fileText(fmt.Sprintf("%s.%d.err", log, run)))
		}
		return pid
	}
	children := func(pid int64) []int64 { // its event stream's process, where the multiplexer's is one
		t.Helper()
		var found []int64
		if streams && !waitUntil(30*time.Second, func() bool { found = childrenOf(t, pid); return len(found) == 1 }) {
			t.Fatalf("its event stream: %v", found)
		}
		return found
	}
	gone := func(when string, pids []int64) {
		t.Helper()
		if !waitUntil(20*time.Second, func() bool { rows, ok := psRows(append(pids, 1)...); return ok && len(rows) <= 2 }) {
			t.Errorf("%s: %v left", when, pids)
		}
	}

	quiet(hook()) // no lane
	m.start("lane-x")
	_, _, finish := m.task("lane-x")
	first := hook()
	waiter := waits(first)
	quiet(hook()) // the next turn's end
	if now := armed(); now != waiter {
		t.Errorf("the next hook took the place of %d: %d", waiter, now)
	}
	left := children(waiter)
	syscall.Kill(int(waiter), syscall.SIGTERM)
	quiet(first)
	gone("stopped", left)
	if armed() != 0 {
		t.Error("stopped, yet armed")
	}
	killed := hook()
	waiter = waits(killed)
	left = children(waiter)
	syscall.Kill(int(waiter), syscall.SIGKILL)
	over(killed, 128+int(syscall.SIGKILL))
	gone("killed", left) // with no event of the multiplexer's since
	finish()
	head, line, _ := strings.Cut(over(hook(), rewakeExit), "\n")
	if head != rewakeHead || !strings.HasPrefix(line, EventMark+" result id=lane-x.") || strings.Count(line, "\n") != 1 {
		t.Errorf("the wake: %q %q", head, line)
	}
	quiet(hook()) // nothing left to come
	m.task("lane-x")
	last := hook()
	left = append(children(waits(last)), waits(last))
	end()
	quiet(last)
	gone("its Claude Code ended", left)
}

// quietRex stands in front of the Rex fake: its event stream is the fake's below a shell, so that the fake's own look at its
// parent does not end it with the wait, which the real `rex events` has none of.
const quietRex = `#!/bin/sh
case " $* " in *" events "*) "$0-held" "$@"; exit $? ;; esac
exec "$0-held" "$@"
`

func TestARexClaudeSessionIsWokenByItsHook(t *testing.T) {
	f := newRexFixture(t)
	if err := os.Rename(f.bin+"/rex", f.bin+"/rex-held"); err != nil {
		t.Fatal(err)
	}
	writeScript(t, f.bin+"/rex", quietRex)
	log := f.tmp + "/claude-log"
	f.fixed = append(f.fixed, "FAKE_CLAUDE="+log, "FAKE_CLAUDE_LANE="+f.laneBin)
	claude := exec.Command("/bin/sh")
	claude.Env, claude.Dir = f.env(), f.tmp
	rewakeScene(t, rexMineScene(t, f), log, claude, func(pid int) {
		f.editState(func(state map[string]any) {
			state["blocks"].(map[string]any)[rexCaller].(map[string]any)["pid"] = pid
		})
	}, true)
}

func TestAHerdrClaudeSessionIsWokenByItsHook(t *testing.T) {
	l := newLifecycle(t)
	log := l.base + "/claude-log"
	l.constants["mux_lane.config.WATCH_POLL_S"] = 0.2
	l.fixed = append(l.fixed, "HERDR_ENV=1", "HERDR_PANE_ID=w1:p1", "FAKE_CLAUDE="+log, "FAKE_CLAUDE_LANE="+l.laneBin)
	claude := exec.Command("/bin/sh")
	claude.Env = l.env("LANE_IDLE_GRACE_S=600")
	rewakeScene(t, herdrMineScene(t, l), log, claude, func(int) {}, false)
}
