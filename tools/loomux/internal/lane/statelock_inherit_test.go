package lane

// The state lock's descriptor is never inherited by a process started under it (Python's os.open is non-inheritable,
// PEP 446): a child that outlives the locked section (a detached wait, a rex events stream) must not keep the lock.
// Mutation caught: the lock's directory opened without O_CLOEXEC (state.go).

import (
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestAChildStartedUnderTheStateLockDoesNotKeepIt(t *testing.T) {
	osTest(t, "it takes a flock(2) lock")
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	resetCtx()
	var child *exec.Cmd
	for _, locked := range []func(func() error) error{
		func(body func() error) error { return RecordsLocked(nil, true, body) },
		func(body func() error) error { return TryLocked(true, func(bool) error { return body() }) },
	} {
		err := locked(func() error {
			child = exec.Command("sleep", "30")
			return child.Start()
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { child.Process.Kill(); child.Wait() })
		fd, err := syscall.Open(StateDir(), syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
		if err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(2 * time.Second)
		for syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB) != nil {
			if time.Now().After(deadline) {
				t.Fatal("the child still holds the state lock")
			}
			time.Sleep(20 * time.Millisecond) // sleep poll: until the lock is free
		}
		syscall.Close(fd)
		if child.ProcessState != nil {
			t.Fatal("the child ended")
		}
	}
}
