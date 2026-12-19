package lane

// tools/mux/tests/lane/test_lane_rex_stream.py, part 5 (WakerRexStreamTest): the Waker on a RexStream: a set waker
// ends a wait at once; queued lines still come first.

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
)

// The Go stream has no self-pipe and no reader thread to defer: its reader goroutine reads the `rex events` process's
// stdout. What the Python case guards, a stream given up in its constructor leaving nothing open behind it, is here:
// its process is stopped and reaped, so its pipe has no writer left.
func TestACloseBeforeTheReaderRunsLeavesNoPipeEndOpen(t *testing.T) {
	dir := t.TempDir()
	pidFile := dir + "/events.pid"
	writeScript(t, dir+"/rex", "#!/bin/sh\necho $$ > '"+pidFile+"'\nexec sleep 30\n")
	t.Setenv("LOOMATIC_TEST_CONSTANTS", `{"mux_rex.provider.STREAM_READY_S": 0.3}`)
	_, err := provider.NewRexStream([]string{streamBlock}, dir+"/rex", nil, nil, nil)
	var coded *provider.Error
	if !errors.As(err, &coded) || coded.Code != provider.EventsUnavailable || !strings.Contains(err.Error(), "carried nothing") {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(pidFile)
	pid, perr := strconv.Atoi(strings.TrimSpace(string(data)))
	if perr != nil {
		t.Fatal("no pid recorded:", perr)
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		syscall.Kill(pid, syscall.SIGKILL) // the pid this test recorded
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
