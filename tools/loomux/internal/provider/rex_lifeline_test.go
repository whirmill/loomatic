package provider

// The lifeline of `rex events` (lifelineScript, #587): the command ends when its pipe closes with no word, as it does when
// this process dies, and a stream that ends as it should has no watcher signal a pid it may have reaped.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// lifelineStream is a stream on a stand-in `rex events` that runs body after its first line, with its pid.
func lifelineStream(t *testing.T, body string) (*RexStream, int) {
	t.Helper()
	rex := filepath.Join(t.TempDir(), "rex")
	if err := os.WriteFile(rex, []byte("#!/bin/sh\necho '{\"type\":\"noise\"}'\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	stream, err := NewRexStream([]string{"block:01"}, rex, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stream.Close)
	return stream, stream.command.Process.Pid
}

// eventually is whether ok came within 20 s.
func eventually(ok func() bool) bool {
	for until := time.Now().Add(20 * time.Second); time.Now().Before(until); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return true
		}
	}
	return false
}

// watchers are the live children of pid: its lifeline's watcher (a zombie has ended).
func watchers(t *testing.T, pid int) int {
	t.Helper()
	out, err := exec.Command("ps", "-A", "-o", "ppid=,stat=").Output()
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, line := range strings.Split(string(out), "\n") {
		if fields := strings.Fields(line); len(fields) == 2 && fields[0] == strconv.Itoa(pid) && !strings.HasPrefix(fields[1], "Z") {
			count++
		}
	}
	return count
}

func TestRexEventsEndsWhenItsLifelineClosesWithoutAWord(t *testing.T) {
	stream, pid := lifelineStream(t, "exec sleep 600")
	if !eventually(func() bool { return watchers(t, pid) == 1 }) {
		t.Fatalf("%d watcher(s)", watchers(t, pid))
	}
	stream.alive.Close() // what this process's death does
	if !eventually(func() bool { stream.mu.Lock(); defer stream.mu.Unlock(); return stream.ended }) {
		t.Fatal("it still runs")
	}
	stream.command.Wait()
	if status := stream.command.ProcessState.Sys().(syscall.WaitStatus); status.Signal() != syscall.SIGTERM {
		t.Errorf("it ended with %v", stream.command.ProcessState)
	}
}

func TestADisarmedLifelineSignalsNothing(t *testing.T) {
	stream, pid := lifelineStream(t, "exec sleep 600")
	if !eventually(func() bool { return watchers(t, pid) == 1 }) {
		t.Fatalf("%d watcher(s)", watchers(t, pid))
	}
	stream.disarm()
	if !eventually(func() bool { return watchers(t, pid) == 0 }) {
		t.Fatal("its watcher still runs")
	}
	var status syscall.WaitStatus // all the watcher does is done: a signal of its would have ended the command
	if ended, err := syscall.Wait4(pid, &status, syscall.WNOHANG, nil); ended != 0 || err != nil {
		t.Errorf("the command ended: %v %v %v", ended, status, err)
	}
}

func TestAClosedRexStreamGetsOneSignal(t *testing.T) {
	dir := t.TempDir()
	log, ready := filepath.Join(dir, "signals"), filepath.Join(dir, "ready")
	// it counts the signals it gets, and ends well after the first one
	stream, _ := lifelineStream(t, "trap 'echo TERM >> \""+log+"\"' TERM\n: > '"+ready+"'\nwhile [ ! -s '"+log+
		"' ]; do :; done\ni=0; while [ $i -lt 300000 ]; do i=$((i+1)); done")
	if !eventually(func() bool { _, err := os.Stat(ready); return err == nil }) {
		t.Fatal("it never ran")
	}
	stream.Close()
	if data, _ := os.ReadFile(log); string(data) != "TERM\n" {
		t.Errorf("it got %q", data)
	}
}
