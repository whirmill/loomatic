package service

// Review fixes of PR #323 (part A). The runner's signal forwarding beside its wait (A5): forward never reads the
// child's ProcessState, which Wait writes; os.Process.Signal itself refuses a reaped child. Run under -race.

import (
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestForwardBesideTheChildsWaitIsNoRace(t *testing.T) {
	for range 20 {
		child := exec.Command("/bin/sh", "-c", "exit 0")
		child.Env = gokit.Env(t)
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		runner := &Runner{}
		runner.child.Store(child)
		var stop atomic.Bool
		forwarding := make(chan struct{})
		go func() {
			defer close(forwarding)
			for !stop.Load() {
				runner.forward(syscall.Signal(0))
			}
		}()
		child.Wait()
		stop.Store(true)
		<-forwarding
	}
}

// A set event is set at any timeout, zero included (LOOMUX_SERVICE_FAST_S=0 with a command already ended): never the
// timeout's pseudo-random pick (review A9 of PR #323).
func TestASetEventWinsOverAZeroTimeout(t *testing.T) {
	done := newEvent()
	done.set()
	for attempt := range 200 {
		if !done.wait(0) {
			t.Fatalf("attempt %d: a set event timed out", attempt)
		}
	}
}

// A missing --cwd is named under its parent's resolved path, as Path.resolve() names it (review A9 of PR #323).
func TestAMissingCwdIsNamedUnderItsResolvedParent(t *testing.T) {
	real, _ := filepath.EvalSymlinks(t.TempDir())
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	_, err := checkLaunch(nil, filepath.Join(link, "missing"))
	if err == nil || err.Error() != "--cwd "+filepath.Join(real, "missing")+" is not a directory" {
		t.Fatalf("%v", err)
	}
}
