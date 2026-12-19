package shared

// BoundedRun past its bound (review A2 of PR #323): the command is killed and reaped and its pipes closed, so a child
// it left behind holding them gets EPIPE instead of a reader draining it, and the output read stays bounded.

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

// boundedOrphan runs script under BoundedRun, the script writing its left-behind writer's PID to $PIDFILE: the
// error, and whether that writer ended within a few seconds (killed by this test otherwise).
func boundedOrphan(t *testing.T, script string, timeout float64, limit int) (error, bool) {
	t.Helper()
	pidfile := filepath.Join(t.TempDir(), "orphan.pid")
	env := gokit.Env(t, "PATH="+gokit.SystemPath(), "PIDFILE="+pidfile)
	_, _, _, err := BoundedRun([]string{"/bin/sh", "-c", script}, timeout, env, limit)
	var pid int
	for deadline := time.Now().Add(5 * time.Second); pid == 0 && time.Now().Before(deadline); {
		if data, readErr := os.ReadFile(pidfile); readErr == nil && strings.HasSuffix(string(data), "\n") {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		} else {
			time.Sleep(20 * time.Millisecond)
		}
	}
	if pid <= 0 {
		t.Fatalf("no orphan pid: %v", err)
	}
	t.Cleanup(func() { syscall.Kill(pid, syscall.SIGKILL) }) // the writer this test started
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if syscall.Kill(pid, 0) == syscall.ESRCH {
			return err, true
		}
	}
	return err, false
}

func TestBoundedRunPastItsTimeoutClosesThePipesAChildStillHolds(t *testing.T) {
	err, ended := boundedOrphan(t, `(while :; do echo x || exit; sleep 0.05; done) & echo $! > "$PIDFILE"; exec sleep 30`,
		0.5, MaxListingBytes)
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("err %v", err)
	}
	if !ended {
		t.Fatal("the pipes stayed open past the timeout: a reader still drains the child left behind")
	}
}

func TestBoundedRunPastItsLimitStopsReadingAndClosesThePipes(t *testing.T) {
	err, ended := boundedOrphan(t, `(while [ ! -s "$PIDFILE" ]; do sleep 0.01; done; `+
		`while :; do echo xxxxxxxxxxxxxxxxxxxxxxxx || exit; done) & echo $! > "$PIDFILE"; exec sleep 30`, 20, 4096)
	var tooLarge *ErrOutputTooLarge
	if !errors.As(err, &tooLarge) || tooLarge.Limit != 4096 {
		t.Fatalf("err %v", err)
	}
	if !ended {
		t.Fatal("the pipes stayed open past the limit: a reader still buffers the child left behind")
	}
}

func TestBoundedRunReturnsPythonsReturnCodeForASignal(t *testing.T) {
	code, _, _, err := BoundedRun([]string{"/bin/sh", "-c", "kill -TERM $$"}, 10, gokit.Env(t, "PATH="+gokit.SystemPath()),
		MaxListingBytes)
	if err != nil || code != -int(syscall.SIGTERM) {
		t.Fatalf("code %d err %v", code, err)
	}
}
