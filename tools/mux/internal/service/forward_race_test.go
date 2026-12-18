package service

// The runner's signal forwarding beside its wait (review A5 of PR #323): forward never reads the child's
// ProcessState, which Wait writes; os.Process.Signal itself refuses a reaped child. Run under -race.

import (
	"os/exec"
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

// A set event is set at any timeout, zero included (MUX_SERVICE_FAST_S=0 with a command already ended): never the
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
