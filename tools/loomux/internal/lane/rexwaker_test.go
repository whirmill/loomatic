package lane

// tools/mux/tests/lane/test_lane_rex_stream.py, part 5 (WakerRexStreamTest): the Waker on a RexStream: a set waker
// ends a wait at once; queued lines still come first.

import (
	"errors"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
)

// startedPIDs is a provider.Running that records the pid of every process started.
type startedPIDs []int

func (s *startedPIDs) Add(command *exec.Cmd) { *s = append(*s, command.Process.Pid) }
func (s *startedPIDs) Remove(*exec.Cmd)      {}

// The Go stream has no self-pipe and no reader thread to defer: its reader goroutine reads the `rex events` process's
// stdout. What the Python case guards, a stream given up in its constructor leaving nothing open behind it, is here:
// its process is stopped and reaped, so its pipe has no writer left. The pid is the stream's own record of what it
// started: the fake may be given up before its shell runs a line, so it cannot be the one to report it (#418).
func TestACloseBeforeTheReaderRunsLeavesNoPipeEndOpen(t *testing.T) {
	osTest(t, "it signals a real process")
	dir := t.TempDir()
	writeScript(t, dir+"/rex", "#!/bin/sh\nexec sleep 30\n")
	t.Setenv("LOOMATIC_TEST_CONSTANTS", `{"mux_rex.provider.STREAM_READY_S": 0.3}`)
	var started startedPIDs
	_, err := provider.NewRexStream([]string{streamBlock}, dir+"/rex", nil, &started, nil)
	var coded *provider.Error
	if !errors.As(err, &coded) || coded.Code != provider.EventsUnavailable || !strings.Contains(err.Error(), "carried nothing") {
		t.Fatal(err)
	}
	if len(started) != 1 {
		t.Fatal("not one process started:", started)
	}
	pid := started[0]
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		syscall.Kill(pid, syscall.SIGKILL) // the process this test started
		t.Error("the given-up stream's process is still there:", err)
	}
}

func TestASetWakerEndsNextAtOnceAndALineStillWakesIt(t *testing.T) {
	waker := provider.NewWaker()
	stream := provider.ScriptedRexStream([]string{streamBlock})
	stream.WakeOn(waker)
	time.AfterFunc(200*time.Millisecond, waker.Set)
	began := time.Now()
	if event, err := stream.Next(10); event != nil || err != nil || time.Since(began) >= time.Second {
		t.Fatal(event, err, time.Since(began))
	}
	line := reportLine(streamBlock, "idle", rexStamp(5, 0), nil)
	time.AfterFunc(200*time.Millisecond, func() { stream.Push(line) })
	began = time.Now()
	if event, _ := stream.Next(10); event == nil || event.Kind != "state" || event.State != "idle" || time.Since(began) >= time.Second {
		t.Fatal(event, time.Since(began))
	}
	if !stream.Follow([]string{"block:02-other"}) {
		t.Fatal("follow refused")
	}
	stream.Push(line)
	if event, _ := stream.Next(0.2); event != nil {
		t.Error("a line about a block it no longer follows is an event:", event)
	}
}
