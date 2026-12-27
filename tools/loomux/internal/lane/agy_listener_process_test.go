package lane

// #555 with real processes, on the Rex and Herdr CLI fakes: a stand-in agy in the caller's pane runs its listener as an
// async command; a fake `agy agentapi` gets an event told while it is free and those told while it is busy with another;
// a second listener replaces the first in the middle of a push, which says to start none; a killed or stopped one is
// started again and tells what it missed; it ends with its agy. No value of agy's variables is in any file, output or
// command line but agentapi's recipient, and nothing is sent as the user.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeAgentAPI is `agy` for the scene: a call logs its arguments, one line each call (a newline as a blank), whether it
// has agy's token, then waits while $FAKE_AGY.hold is there; anything else is a login check.
const fakeAgentAPI = `#!/bin/sh
[ "$1" = agentapi ] || { printf 'gemini-3.8-flash-high\tGemini 3.8 Flash (High)\n'; exit 0; }
line="$#|token=${ANTIGRAVITY_CSRF_TOKEN:+set}"
for word; do line="$line|$(printf '%s' "$word" | tr '\n' ' ')"; done
printf '%s\n' "$line" >> "$FAKE_AGY"
while [ -e "$FAKE_AGY.hold" ]; do sleep 0.05; done
`

// agySession is a stand-in for an agy in the caller's pane: it runs a listener, below a shell, for each line it reads,
// that run's output and exit in <dir>/<n>.out and .code, and ends with its input.
const agySession = `n=0; while read -r go; do n=$((n+1)); /bin/sh "$FAKE_AGY.run" "$n" & done`

// agyRun is a run's shell, below the stand-in agy: the Herdr fake is told that agy is the pane's program.
const agyRun = `FAKE_SHELL_PID=$PPID "$FAKE_AGY_LANE" subscribe --mine --agy > "$FAKE_AGY.$1.out" 2>&1
echo $? > "$FAKE_AGY.$1.code"
`

// agyScene is that scene over m; log is the fake's log, start runs the stand-in agy, which the pane runs too.
func agyScene(t *testing.T, m mineScene, log string, agy *exec.Cmd, inPane func(pid int)) {
	writeScript(t, log+".run", agyRun)
	agy.Args, agy.Path = []string{"agy", "-c", agySession}, "/bin/sh"
	agy.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	for name, value := range agyValues {
		agy.Env = append(agy.Env, name+"="+value)
	}
	input, _ := agy.StdinPipe()
	if err := agy.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() { agy.Wait(); close(ended) }()
	end := func() { input.Close(); <-ended }
	t.Cleanup(end)
	inPane(agy.Process.Pid)

	pushed := func(kind string) []string {
		var found []string
		for _, line := range strings.Split(strings.TrimSpace(fileText(log)), "\n") {
			if strings.Contains(line, "|"+agyEventHead+" "+EventMark+" "+kind+" id=") {
				found = append(found, line)
			}
		}
		return found
	}
	arrived := func(count int, text string) string {
		t.Helper()
		if !waitUntil(30*time.Second, func() bool { return len(pushed("question")) >= count }) {
			t.Fatalf("%d question(s) wanted:\n%s", count, fileText(log))
		}
		line := pushed("question")[count-1]
		if !strings.Contains(line, ` text="`+text+`" `) {
			t.Fatalf("question %d is %q, want %q", count, line, text)
		}
		return line
	}
	ask := func(text string) {
		t.Helper()
		file, err := os.OpenFile(m.lanes+"/lane-x/.meta/checkpoints", os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(file, "{\"kind\": \"question\", \"text\": %q}\n", text)
		file.Close()
	}
	runs, before := 0, 0
	listen := func() int { // the next run's listener, once `lane status` counts it as armed
		t.Helper()
		runs++
		fmt.Fprintln(input, "go")
		pid := 0
		if !waitUntil(30*time.Second, func() bool {
			row := rowsByLane(t, m.lane([]string{"status", "--json"}).stdout)["lane-x"]
			found, _ := row["listener"].(map[string]any)
			listener, _ := found["pid"].(float64)
			consumer, _ := found["consumer_pid"].(float64)
			pid = int(listener)
			return pid != 0 && pid != before && int(consumer) == agy.Process.Pid && row["wait_armed"] == true && row["listened"] == true
		}) {
			t.Fatalf("run %d is not up: %s", runs, fileText(fmt.Sprintf("%s.%d.out", log, runs)))
		}
		before = pid
		rows, _ := psRows(int64(pid))
		if line := rows[int64(pid)].command; !strings.HasSuffix(line, " subscribe --mine --agy") {
			t.Errorf("its command line: %q", line)
		}
		return pid
	}
	over := func(run, code int, words string) { // run ended with code, its last line saying words
		t.Helper()
		path := fmt.Sprintf("%s.%d.", log, run)
		if !waitUntil(30*time.Second, func() bool { return strings.TrimSpace(fileText(path+"code")) != "" }) {
			t.Fatalf("run %d did not end: %s", run, fileText(path+"out"))
		}
		out := strings.TrimSpace(fileText(path + "out"))
		last := out[strings.LastIndex(out, "\n")+1:]
		if got := strings.TrimSpace(fileText(path + "code")); got != strconv.Itoa(code) || !strings.Contains(last, words) ||
			strings.Contains(out, "Start it again") && !strings.Contains(words, "tart it again") {
			t.Errorf("run %d: exit %s, want %d and %q:\n%s", run, got, code, words, out)
		}
	}

	m.start("lane-x")
	_, _, finish := m.task("lane-x")
	listen()
	if !waitUntil(30*time.Second, func() bool { // its place in the lane: what is recorded from now on is news
		found, _ := filepath.Glob(m.lanes + "/lane-x/.meta/" + HeardPrefix + "*")
		return len(found) == 1
	}) {
		t.Fatal("lane-x is not listened to")
	}
	ask("while free")
	if line := arrived(1, "while free"); !strings.HasPrefix(line, "4|token=set|agentapi|send-message|"+
		agyValues[agyConversation]+"|"+agyEventHead+" ") {
		t.Errorf("sent %q", line)
	}
	writeScript(t, log+".hold", "")
	ask("holds it")
	holds := arrived(2, "holds it")
	ask("while busy")
	listen() // the first stands between that push and its cursor
	over(1, ReplacedExit, "a newer listener of your pane (")
	os.Remove(log + ".hold")
	if again := arrived(3, "holds it"); again != holds { // under the same id
		t.Errorf("told again: %q, before %q", again, holds)
	}
	finish()
	arrived(4, "while busy")
	if !waitUntil(30*time.Second, func() bool { return len(pushed("result")) == 1 }) {
		t.Fatalf("no result:\n%s", fileText(log))
	}
	syscall.Kill(before, syscall.SIGKILL)
	over(2, 128+int(syscall.SIGKILL), "")
	ask("while down")
	third := listen()
	arrived(5, "while down")
	syscall.Kill(third, syscall.SIGTERM)
	over(3, 128+int(syscall.SIGTERM), fmt.Sprintf(agyAgain, 2)) // the killed one counts, the replaced one does not
	fourth := listen()
	noAgyValue(t, m.lanes, fileText(log+".1.out")+fileText(log+".2.out")+fileText(log+".3.out")+fileText(log+".4.out"))
	for _, line := range strings.Split(strings.TrimSpace(fileText(log)), "\n") {
		if !strings.HasPrefix(line, "4|token=set|agentapi|send-message|"+agyValues[agyConversation]+"|") || strings.Contains(line, "--as-user") {
			t.Errorf("sent %q", line)
		}
	}
	end()
	over(4, 0, "agy listener: up (pid "+strconv.Itoa(fourth)+")") // it has nobody to say more to
}

func TestARexAgySessionsListenerPushesItsLanesEvents(t *testing.T) {
	f := newRexFixture(t)
	log := f.tmp + "/agy-log"
	writeScript(t, f.bin+"/agy", fakeAgentAPI)
	f.fixed = append(f.fixed, "FAKE_AGY="+log, "FAKE_AGY_LANE="+f.laneBin, "CLAUDE_CODE_SESSION_ID=")
	agy := exec.Command("/bin/sh")
	agy.Env, agy.Dir = f.env(), f.tmp
	agyScene(t, rexMineScene(t, f), log, agy, func(pid int) {
		f.editState(func(state map[string]any) {
			state["blocks"].(map[string]any)[rexCaller].(map[string]any)["pid"] = pid
		})
	})
}

func TestAHerdrAgySessionsListenerPushesItsLanesEvents(t *testing.T) {
	l := newLifecycle(t)
	log := l.base + "/agy-log"
	writeScript(t, l.bin+"/agy", fakeAgentAPI)
	l.constants["mux_lane.config.WATCH_POLL_S"] = 0.2
	l.fixed = append(l.fixed, "HERDR_PANE_ID=w1:p1", "FAKE_AGY="+log, "FAKE_AGY_LANE="+l.laneBin)
	agy := exec.Command("/bin/sh")
	agy.Env = l.env("LANE_IDLE_GRACE_S=600")
	agyScene(t, herdrMineScene(t, l), log, agy, func(int) {})
}
