package lane

// #552: a listener's stream to another machine, both ends real processes over the ssh fakes, for a caller on Rex and on
// Herdr: when the connection drops the far end exits on the end of its input, and the listener here starts it again and
// tells what happened meanwhile; a lane started there joins the running stream; both machines count the lane as waited
// for only while it runs, and nothing of it outlives the listener.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// droppingSSH stands in front of a fixture's ssh: for a listener (FAKE_STREAM_DROP names a file) its input goes through
// a process of its own, whose pid that file holds: once it is killed the connection's far end reads the end of its
// input, as when the network drops.
const droppingSSH = `#!/bin/sh
if [ -z "$FAKE_STREAM_DROP" ]; then exec "$(dirname "$0")/ssh-held" "$@"; fi
sh -c 'echo $$ > "$FAKE_STREAM_DROP.new"; mv "$FAKE_STREAM_DROP.new" "$FAKE_STREAM_DROP"; exec cat' | "$(dirname "$0")/ssh-held" "$@"
echo "Connection to box2 closed by remote host." >&2
exit 255
`

// streamScene is that scene over m; bin holds its ssh, command is `lane` with args and an environment for the caller.
func streamScene(t *testing.T, m mineMachines, bin string, command func(extra []string, args ...string) *exec.Cmd) {
	if err := os.Rename(bin+"/ssh", bin+"/ssh-held"); err != nil {
		t.Fatal(err)
	}
	writeScript(t, bin+"/ssh", droppingSSH)
	drop := m.tmp + "/stream-pid"
	pidIn := func(path string) int {
		pid, _ := strconv.Atoi(strings.TrimSpace(fileText(path)))
		return pid
	}
	m.startThere("fwd-r")
	m.nameResult("fwd-r", m.tmp+"/fwd-r.md")
	// farEnd is the process that follows lane there, by its marker (0 for none).
	farEnd := func(lane string) int {
		found, _ := filepath.Glob(m.peerLanes + "/" + lane + "/.meta/" + StreamPrefix + "*.pid")
		if len(found) != 1 {
			return 0
		}
		pid, _ := jsonvalue.Int(jsonvalue.ReadObject(found[0]).Value("pid"))
		return int(pid)
	}
	waited := func(when string, want bool) {
		t.Helper()
		row := rowsByLane(t, m.lane([]string{"status", "--json"}, m.working).stdout)["fwd-r"]
		if (row["wait_armed"] == true) != want || (row["listener"] != nil) != want ||
			row["listened"] != want {
			t.Errorf("%s: armed %v, listener %v, listened %v", when, row["wait_armed"], row["listener"], row["listened"])
		}
	}
	waited("no listener", false)
	listener := overPipe(t, command([]string{m.working, "FAKE_STREAM_DROP=" + drop}, "subscribe", "--mine"))
	listener.next(t, "ready") // none of its lanes is here: it runs, whatever box2 does
	if line := listener.next(t, "resync"); !strings.Contains(line, " lane=fwd-r machine=box2 ") {
		t.Errorf("its lane there first: %q", line)
	}
	waited("its stream serves", true)
	first := farEnd("fwd-r")
	if first == 0 {
		t.Fatal("no marker there names the stream")
	}
	syscall.Kill(pidIn(drop), syscall.SIGKILL) // the connection drops
	if !waitUntil(20*time.Second, func() bool { return !processAlive(first) }) {
		t.Fatal("the far end outlived its input")
	}
	row, _ := json.Marshal(map[string]any{"kind": "question", "text": "asked while it was down"})
	log, err := os.OpenFile(m.peerLanes+"/fwd-r/.meta/checkpoints", os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	log.Write(append(row, '\n'))
	log.Close()
	if line := listener.next(t, "resync"); !strings.Contains(line, "checkpoints: 1, 1 not told yet") {
		t.Errorf("started again: %q", line)
	}
	if line := listener.next(t, "question"); !strings.Contains(line, `text="asked while it was down"`) ||
		!strings.Contains(line, " machine=box2 ") {
		t.Errorf("%q", line)
	}
	second := farEnd("fwd-r")
	m.startThere("fwd-s") // joins the running stream
	if !waitUntil(30*time.Second, func() bool { return farEnd("fwd-s") != 0 }) || farEnd("fwd-s") != second {
		t.Errorf("fwd-s followed by %d, fwd-r by %d", farEnd("fwd-s"), second)
	}
	os.WriteFile(m.tmp+"/fwd-r.md", []byte("findings\nRESULT: done\n"), 0o644)
	if line := listener.next(t, "result"); !strings.HasSuffix(line, " next: lane result fwd-r") {
		t.Errorf("%q", line)
	}
	kept := func() bool {
		found, _ := filepath.Glob(m.lanes + "/fwd-r/.meta/cursor-*")
		return len(found) == 1 && jsonvalue.ReadObject(found[0]).Truthy("result") &&
			jsonvalue.ReadObject(m.peerLanes+"/fwd-r/.meta/assignment.json").Truthy("delivered")
	}
	if !waitUntil(10*time.Second, kept) {
		t.Error("the caller's cursor here, or the lane's record there, never moved")
	}
	listener.command.Process.Signal(syscall.SIGTERM)
	if stopped := listener.wait(t, 10*time.Second); stopped.code != 128+int(syscall.SIGTERM) {
		t.Error("stopped:", stopped)
	}
	for line := range listener.lines {
		t.Errorf("told besides: %q", line)
	}
	if !waitUntil(20*time.Second, func() bool { return !processAlive(second) && farEnd("fwd-r") == 0 }) {
		t.Errorf("the far end (pid %d) outlived the listener", second)
	}
	left, _ := filepath.Glob(m.lanes + "/.watch-mine/*.pid")
	scratch, _ := filepath.Glob(m.peerLanes + "/.forwarded/cmd-*")
	if len(left)+len(scratch) != 0 {
		t.Errorf("left behind: %v %v", left, scratch)
	}
	waited("stopped", false)
}

func TestARexListenerStreamsItsLanesOnAnotherMachine(t *testing.T) {
	r := newForwardedRex(t)
	withPaneProgram(r.rexFixture)
	streamScene(t, mineMachines{lanes: r.lanes, peerLanes: r.peerLanes, lane: r.lane, tmp: r.tmp,
		working: "FAKE_AGENT_MODE=working", startThere: r.startThere, nameResult: r.nameResult}, r.bin,
		func(extra []string, args ...string) *exec.Cmd {
			command := exec.Command(r.laneBin, args...)
			command.Env, command.Dir = r.env(extra...), r.tmp
			return command
		})
}

func TestAHerdrListenerStreamsItsLanesOnAnotherMachine(t *testing.T) {
	f := newForward(t)
	streamScene(t, mineMachines{lanes: f.lanes, peerLanes: f.peer, lane: f.lane, tmp: f.base, working: "FAKE_STATE=working",
		startThere: func(name string) { f.start(name, nil) }, nameResult: f.nameResult}, f.bin,
		func(extra []string, args ...string) *exec.Cmd {
			command := exec.Command(f.laneBin, args...)
			command.Env, command.Dir = f.env(extra...), f.base
			return command
		})
	t.Cleanup(f.awaitForwardedChildren)
	if children := f.forwardedChildren(); len(children) != 0 {
		t.Error(fmt.Sprint("still running: ", children))
	}
}
