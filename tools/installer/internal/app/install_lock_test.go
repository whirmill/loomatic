package app

// The install lock's refusals and bounds (#331 N6): a directory between the home and the lock that is no real
// directory is refused before anything is opened, every retry is paused and bounded by the timeout, and a SIGTERM or
// SIGHUP ends the wait. Each call runs under its own hard bound, so a regression fails instead of wedging the suite.

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tools/installer/internal/paths"
)

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// lockBound is the hard bound of one lock call in these tests.
const lockBound = 10 * time.Second

type lockOutcome struct {
	lock    *HeldLock
	err     error
	elapsed time.Duration
}

// acquireBounded runs AcquireInstallLock under lockBound, failing the test when it does not return.
func acquireBounded(t *testing.T, home string, timeout float64) lockOutcome {
	t.Helper()
	done := make(chan lockOutcome, 1)
	started := time.Now()
	go func() {
		lock, err := AcquireInstallLock(home, func(string) {}, timeout)
		done <- lockOutcome{lock, err, time.Since(started)}
	}()
	select {
	case outcome := <-done:
		return outcome
	case <-time.After(lockBound):
		t.Fatalf("AcquireInstallLock(%s, %gs) did not return within %s", home, timeout, lockBound)
		return lockOutcome{}
	}
}

func TestInstallLockRefusesAnAncestorThatIsNoDirectory(t *testing.T) {
	cases := []struct {
		name, at, want string
		make           func(t *testing.T, at, outside string)
	}{
		{"dangling loomatic", paths.State, "is a symbolic link: the install lock", func(t *testing.T, at, outside string) {
			symlink(t, filepath.Join(outside, "missing"), at)
		}},
		{"regular file at loomatic", paths.State, "is not a directory: the install lock", func(t *testing.T, at, _ string) {
			writeFile(t, at, []byte("file"), 0o644)
		}},
		{"fifo at loomatic", paths.State, "is not a directory: the install lock", func(t *testing.T, at, _ string) {
			os.MkdirAll(filepath.Dir(at), 0o777)
			if err := syscall.Mkfifo(at, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"dangling state", ".local/state", "is a symbolic link: the install lock", func(t *testing.T, at, outside string) {
			symlink(t, filepath.Join(outside, "missing"), at)
		}},
		{"local linked to a file", ".local", "is a symbolic link: the install lock", func(t *testing.T, at, outside string) {
			writeFile(t, filepath.Join(outside, "file"), []byte("file"), 0o644)
			symlink(t, filepath.Join(outside, "file"), at)
		}},
		// Refused like the access-only shell path's refuse_links: the lock is never taken through a link.
		{"loomatic linked to a real directory", paths.State, "is a symbolic link: the install lock",
			func(t *testing.T, at, outside string) {
				os.MkdirAll(filepath.Join(outside, "real"), 0o777)
				symlink(t, filepath.Join(outside, "real"), at)
			}},
		{"state linked to a real directory", ".local/state", "is a symbolic link: the install lock",
			func(t *testing.T, at, outside string) {
				os.MkdirAll(filepath.Join(outside, "real"), 0o777)
				symlink(t, filepath.Join(outside, "real"), at)
			}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := tempHome(t)
			home, outside := filepath.Join(root, "home"), filepath.Join(root, "outside")
			os.MkdirAll(home, 0o777)
			os.MkdirAll(outside, 0o777)
			at := filepath.Join(home, c.at)
			os.MkdirAll(filepath.Dir(at), 0o777)
			c.make(t, at, outside)
			outcome := acquireBounded(t, home, 300)
			if !asError(outcome.err, new(*bootstrapError)) || !strings.Contains(outcome.err.Error(), at+" "+c.want) {
				t.Fatalf("got %v, want %q naming %s", outcome.err, c.want, at)
			}
			if outcome.elapsed > 2*time.Second {
				t.Fatalf("the refusal took %s", outcome.elapsed)
			}
			if entries, _ := os.ReadDir(filepath.Join(outside, "real")); len(entries) > 0 {
				t.Fatalf("the refused lock wrote through the link: %v", entries)
			}
			if lexists(filepath.Join(outside, "missing")) {
				t.Fatal("the refused lock created the link's target")
			}
		})
	}
}

func TestInstallLockUnderADanglingHomeFailsAtOnce(t *testing.T) {
	root := tempHome(t)
	home, target := filepath.Join(root, "home"), filepath.Join(root, "missing")
	symlink(t, target, home)
	outcome := acquireBounded(t, home, 300)
	if !asError(outcome.err, new(*bootstrapError)) ||
		!strings.Contains(outcome.err.Error(), home+" is a symbolic link to nothing") {
		t.Fatalf("got %v", outcome.err)
	}
	if outcome.elapsed > 2*time.Second {
		t.Fatalf("the refusal took %s", outcome.elapsed)
	}
	if lexists(target) {
		t.Fatal("the refused lock created the home's target")
	}
}

func TestInstallLockRetriesAreBoundedAndPaused(t *testing.T) {
	cases := []struct {
		name, want string
		seam       func(calls *int)
	}{
		{"a directory keeps vanishing", "A directory of the install lock kept disappearing", func(calls *int) {
			lockOpen = func(string, int, uint32) (int, error) { *calls++; return -1, syscall.ENOENT }
		}},
		{"the locked inode keeps being unlinked", "Another bootstrap install kept replacing the install lock",
			func(calls *int) {
				lockStillAtPath = func(int, string) bool { *calls++; return false }
			}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			open, still := lockOpen, lockStillAtPath
			t.Cleanup(func() { lockOpen, lockStillAtPath = open, still })
			calls := 0
			c.seam(&calls)
			home := filepath.Join(tempHome(t), "home")
			outcome := acquireBounded(t, home, 0.3)
			if !asError(outcome.err, new(*bootstrapError)) || !strings.Contains(outcome.err.Error(), c.want) ||
				!strings.Contains(outcome.err.Error(), "gave up after 0.3s") {
				t.Fatalf("got %v", outcome.err)
			}
			if outcome.elapsed < 300*time.Millisecond || outcome.elapsed > 3*time.Second {
				t.Fatalf("gave up after %s, not the 0.3s timeout", outcome.elapsed)
			}
			// 0.3s of 25ms pauses is about 12 attempts; a spin makes thousands.
			if calls < 2 || calls > 40 {
				t.Fatalf("%d attempts in 0.3s: the retry does not pause", calls)
			}
		})
	}
}

// lockWaitChild is the lock-wait signal test's child: an install that waits up to 60s for the lock its parent holds;
// a stop exits 128 + the signal.
func lockWaitChild(args []string) int {
	repo, home := args[0], args[1]
	a, err := New(repo, home, singleManifest(), false, Deps{Stdout: os.Stdout, Stderr: os.Stderr})
	if err != nil {
		return 3
	}
	err = a.ApplyInstall([]string{"single"}, true)
	var stopped *Terminated
	if errors.As(err, &stopped) {
		return stopped.ExitCode()
	}
	if err != nil {
		os.Stderr.WriteString(err.Error() + "\n")
		return 1
	}
	return 0
}

func TestTerminatingSignalEndsTheLockWait(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, signal := range []syscall.Signal{syscall.SIGTERM, syscall.SIGHUP} {
		name := signalName(signal)
		root := tempHome(t)
		repo, home, output := filepath.Join(root, "repo"), filepath.Join(root, "home"), filepath.Join(root, "output")
		writeFile(t, filepath.Join(repo, "source"), []byte("managed"), 0o644)
		held := acquireBounded(t, home, 1)
		if held.err != nil {
			t.Fatal(held.err)
		}
		log, err := os.Create(output)
		if err != nil {
			t.Fatal(err)
		}
		child := exec.Command(self, repo, home)
		child.Env = append(os.Environ(), childVariable+"=lockwait", paths.KnobName(LockTimeoutKnob)+"=60")
		child.Stdout, child.Stderr = log, log
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		exited := make(chan error, 1)
		go func() { exited <- child.Wait() }()
		deadline := time.Now().Add(lockBound)
		for !strings.Contains(string(readFile(t, output)), "waiting up to 60s") {
			select {
			case <-exited:
				t.Fatalf("%s: the child exited before waiting: %s", name, readFile(t, output))
			default:
			}
			if time.Now().After(deadline) {
				child.Process.Kill()
				<-exited
				t.Fatalf("%s: the child never waited for the lock", name)
			}
			time.Sleep(20 * time.Millisecond)
		}
		signalled := time.Now()
		child.Process.Signal(signal)
		select {
		case <-exited:
		case <-time.After(5 * time.Second):
			child.Process.Kill()
			<-exited
			t.Fatalf("%s: the waiting install ignored the signal", name)
		}
		log.Close()
		if code := child.ProcessState.ExitCode(); code != 128+int(signal) {
			t.Fatalf("%s: exit %d, output %q", name, code, readFile(t, output))
		}
		if elapsed := time.Since(signalled); elapsed > 2*time.Second {
			t.Fatalf("%s: the wait ended %s after the signal", name, elapsed)
		}
		if !strings.Contains(string(readFile(t, output)), "Install stopped by "+name) {
			t.Fatalf("%s: output %q", name, readFile(t, output))
		}
		if fileExists(filepath.Join(home, ".managed")) {
			t.Fatalf("%s: the stopped install wrote the configuration", name)
		}
		held.lock.Release()
	}
}
