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
