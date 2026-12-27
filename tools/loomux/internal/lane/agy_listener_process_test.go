package lane

// #555, #592 with real processes, on the Rex and Herdr CLI fakes: `lane start` run by a stand-in agy in the caller's pane
// ensures the supervised listener, detached; a fake `agy agentapi` gets an event told while it is free and those told while
// it is busy with another; a second start leaves the listener alone; killed, it is started again and tells what it missed;
// a start of another conversation replaces it; it ends with its last lane, and with its agy, its supervisor too. No value of
// agy's variables is in any file, output or command line but agentapi's recipient, and nothing is sent as the user.

import (
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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

// agySession is a stand-in for an agy in the caller's pane: it runs a start, below a shell, for each line it reads (a
// conversation and a lane), its output and exit in $FAKE_AGY.<lane>.out and .code, and ends with its input.
const agySession = `while read -r conversation lane; do /bin/sh "$FAKE_AGY.run" "$conversation" "$lane" & done`

// agyRun is a start's shell, below the stand-in agy: the Herdr fake is told that agy is the pane's program.
const agyRun = `FAKE_SHELL_PID=$PPID ANTIGRAVITY_CONVERSATION_ID=$1 "$FAKE_AGY_LANE" start "$2" --kind claude --share-cwd \
  --cwd "$FAKE_AGY_CWD" > "$FAKE_AGY.$2.out" 2>&1
echo $? > "$FAKE_AGY.$2.code"
`

// agyScene is that scene over m; log is the fake's log, agy runs the stand-in, which the pane runs too.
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

	first, second := agyValues[agyConversation], "conv-77e0b1f4"
	pushed := func(conversation, kind string) []string {
		var found []string
		for _, line := range strings.Split(strings.TrimSpace(fileText(log)), "\n") {
			if strings.HasPrefix(line, "4|token=set|agentapi|send-message|"+conversation+"|"+agyEventHead+" "+EventMark+" "+kind+" id=") {
				found = append(found, line)
			}
		}
		return found
	}
	arrived := func(conversation string, count int, text string) string {
		t.Helper()
		if !waitUntil(30*time.Second, func() bool { return len(pushed(conversation, "question")) >= count }) {
			t.Fatalf("%d question(s) wanted:\n%s", count, fileText(log))
		}
		line := pushed(conversation, "question")[count-1]
		if !strings.Contains(line, ` text="`+text+`" `) {
			t.Fatalf("question %d is %q, want %q", count, line, text)
		}
		return line
	}
	ask := func(lane, text string) { t.Helper(); askedIn(t, m.lanes+"/"+lane+"/.meta/checkpoints", text) }
	outs := ""
	start := func(conversation, lane string) string { // the output of agy's start of lane
		t.Helper()
		fmt.Fprintln(input, conversation, lane)
		if !waitUntil(60*time.Second, func() bool { return strings.TrimSpace(fileText(log+"."+lane+".code")) != "" }) {
			t.Fatalf("the start of %s did not end: %s", lane, fileText(log+"."+lane+".out"))
		}
		out := fileText(log + "." + lane + ".out")
		if code := strings.TrimSpace(fileText(log + "." + lane + ".code")); code != "0" {
			t.Fatalf("the start of %s: exit %s\n%s", lane, code, out)
		}
		outs += out
		return out
	}
	status := func(lane string) (pid, kept, consumer int) {
		found, _ := rowsByLane(t, m.lane([]string{"status", "--json"}).stdout)[lane]["listener"].(map[string]any)
		number := func(key string) int { value, _ := found[key].(float64); return int(value) }
		return number("pid"), number("supervisor_pid"), number("consumer_pid")
	}
	gone := func(what string, pids ...int) {
		t.Helper()
		if !waitUntil(20*time.Second, func() bool {
			return !slices.ContainsFunc(pids, func(pid int) bool { return processAlive(pid) })
		}) {
			t.Errorf("%s: of %v some still run", what, pids)
		}
	}

	listener, keeper := startedListener(t, "agy", start(first, "lane-x"))
	if pid, kept, consumer := status("lane-x"); pid != listener || kept != keeper || consumer != agy.Process.Pid {
		t.Errorf("status names %d kept by %d for %d, the start %d by %d for %d", pid, kept, consumer, listener, keeper, agy.Process.Pid)
	}
	rows, _ := psRows(int64(listener), int64(keeper))
	for _, pid := range []int64{int64(listener), int64(keeper)} {
		if row := rows[pid]; !strings.Contains(row.command, " subscribe --mine --agy ") || row.front > 0 ||
			slices.ContainsFunc(slices.Collect(maps.Values(agyValues)), func(value string) bool { return strings.Contains(row.command, value) }) {
			t.Errorf("process %d: %+v", pid, row)
		}
	}
	listenedTo(t, m.lanes, "lane-x")
	ask("lane-x", "while free")
	arrived(first, 1, "while free")
	writeScript(t, log+".hold", "")
	ask("lane-x", "holds it")
	arrived(first, 2, "holds it")
	ask("lane-x", "while busy")
	_, _, finish := m.task("lane-x")
	finish()
	os.Remove(log + ".hold")
	arrived(first, 3, "while busy")
	if !waitUntil(30*time.Second, func() bool { return len(pushed(first, "result")) == 1 }) {
		t.Fatalf("no result:\n%s", fileText(log))
	}
	if out := start(first, "lane-y"); !strings.Contains(out, fmt.Sprintf("agy listener: alive (pid %d)", listener)) || !processAlive(listener) {
		t.Errorf("the second start: %s", out)
	}
	syscall.Kill(listener, syscall.SIGKILL)
	ask("lane-x", "while down")
	again := 0
	if !waitUntil(30*time.Second, func() bool {
		pid, kept, _ := status("lane-x")
		again = pid
		return pid != 0 && pid != listener && kept == keeper
	}) {
		t.Fatalf("killed, it was not started again (%d)", again)
	}
	arrived(first, 4, "while down")

	other, otherKeeper := startedListener(t, "agy", start(second, "lane-z")) // /new in the same agy
	gone("another conversation took the pane", again, keeper)
	ask("lane-x", "after /new")
	arrived(second, 1, "after /new")
	if got := len(pushed(first, "question")); got != 4 {
		t.Errorf("%d questions to the first conversation", got)
	}
	for _, lane := range []string{"lane-x", "lane-y", "lane-z"} {
		listenedTo(t, m.lanes, lane)
		if err := os.Rename(m.lanes+"/"+lane, filepath.Dir(m.lanes)+"/closed-"+lane); err != nil {
			t.Fatal(err)
		}
	}
	gone("its last lane closed", other, otherKeeper)

	last, lastKeeper := startedListener(t, "agy", start(second, "lane-w"))
	noAgyValue(t, m.lanes, outs)
	if strings.Contains(outs, second) {
		t.Errorf("a start names its conversation: %s", outs)
	}
	for _, line := range strings.Split(strings.TrimSpace(fileText(log)), "\n") {
		if !strings.HasPrefix(line, "4|token=set|agentapi|send-message|") || strings.Contains(line, "--as-user") {
			t.Errorf("sent %q", line)
		}
	}
	end()
	gone("its agy ended", last, lastKeeper)
}

func TestARexStartKeepsAnAgyListenerPerConversationUntilItsAgyEnds(t *testing.T) {
	f := newRexFixture(t)
	log := f.tmp + "/agy-log"
	writeScript(t, f.bin+"/agy", fakeAgentAPI)
	f.fixed = append(f.fixed, "FAKE_AGY="+log, "FAKE_AGY_LANE="+f.laneBin, "FAKE_AGY_CWD="+f.cwd,
		"CLAUDE_CODE_SESSION_ID=", "FAKE_AGENT_MODE=idle")
	agy := exec.Command("/bin/sh")
	agy.Env, agy.Dir = f.env(), f.tmp
	agyScene(t, rexMineScene(t, f), log, agy, func(pid int) {
		f.editState(func(state map[string]any) {
			state["blocks"].(map[string]any)[rexCaller].(map[string]any)["pid"] = pid
		})
	})
}

func TestAHerdrStartKeepsAnAgyListenerPerConversationUntilItsAgyEnds(t *testing.T) {
	l := newLifecycle(t)
	log := l.base + "/agy-log"
	writeScript(t, l.bin+"/agy", fakeAgentAPI)
	l.constants["mux_lane.config.WATCH_POLL_S"] = 0.2
	l.fixed = append(l.fixed, "HERDR_PANE_ID=w1:p1", "FAKE_AGY="+log, "FAKE_AGY_LANE="+l.laneBin, "FAKE_AGY_CWD="+l.cwd,
		"CLAUDE_CODE_SESSION_ID=")
	agy := exec.Command("/bin/sh")
	agy.Env = l.env("LANE_IDLE_GRACE_S=600")
	agyScene(t, herdrMineScene(t, l), log, agy, func(int) {})
}
