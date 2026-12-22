package runner

// test_bootstrap_manifest.py's probe tests: a hanging probe ends at the bound and counts as absent, reads /dev/null
// and leaves no child; an installer command is not bounded by the probe timeout.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

func fakeCommand(t *testing.T, directory, name, body string) string {
	t.Helper()
	path := filepath.Join(directory, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// stdinThatNeverEnds makes fd 0 a pipe nobody writes to: a probe that inherited it would block on a read.
func stdinThatNeverEnds(t *testing.T) {
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved, err := syscall.Dup(0)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Dup2(int(read.Fd()), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = unix.Dup2(saved, 0)
		syscall.Close(saved)
		read.Close()
		write.Close()
	})
}

func TestHangingProbesEndAtTheBoundAndCountAsAbsent(t *testing.T) {
	tools := t.TempDir()
	// The sleep has a duration unique to this test process, to find its own leaked grandchild afterwards: a fixed one
	// also matched the sleeper of another copy of this test running on the machine at the same time (#425).
	marker := fmt.Sprintf("sleep 31.%d", os.Getpid())
	sleeper := fakeCommand(t, tools, "sleeper", marker+"\necho 'tool 1.0.0'\n")
	reader := fakeCommand(t, tools, "reader", "if read line; then echo \"tool 1.0.0\"; else exit 3; fi\n")
	good := fakeCommand(t, tools, "good", "echo 'tool 1.0.0'\n")
	t.Setenv(ProbeTimeoutEnv, "0.5")
	stdinThatNeverEnds(t)
	check := func(command string) (bool, time.Duration, string) {
		var out bytes.Buffer
		runner := &Runner{Out: &out}
		started := time.Now()
		result, err := runner.Run([]string{command, "--version"}, Options{Capture: true, NoCheck: true, Probe: true})
		if err != nil {
			t.Fatal(err)
		}
		return result.ReturnCode == 0 && strings.Contains(result.Stdout, "tool 1.0.0"), time.Since(started), out.String()
	}
	passed, elapsed, output := check(sleeper)
	if passed {
		t.Fatal("a hanging probe counted as present")
	}
	if elapsed >= 10*time.Second {
		t.Fatalf("the hanging probe did not end promptly: %v", elapsed)
	}
	if !strings.Contains(output, "Probe timed out after 0.5s and counts as not present: "+sleeper+" --version") {
		t.Fatalf("the timeout is not logged by name: %q", output)
	}
	passed, elapsed, output = check(reader)
	if passed || elapsed >= 500*time.Millisecond || strings.Contains(output, "timed out") {
		t.Fatalf("a probe reading stdin did not get /dev/null: %v, %v", passed, elapsed)
	}
	if passed, _, _ = check(good); !passed {
		t.Fatal("the run did not go on to the next probe")
	}
	leaked, _ := exec.Command("pgrep", "-f", "^"+regexp.QuoteMeta(marker)+"$").Output()
	if strings.TrimSpace(string(leaked)) != "" {
		t.Fatalf("the timed-out probe left its child running: %s", leaked)
	}
}

func TestInstallerCommandsAreNotBoundedByTheProbeTimeout(t *testing.T) {
	t.Setenv(ProbeTimeoutEnv, "0.2")
	runner := &Runner{Out: &bytes.Buffer{}}
	started := time.Now()
	result, err := runner.Run([]string{"sh", "-c", "sleep 0.6; echo installed"}, Options{Capture: true})
	if err != nil || result.ReturnCode != 0 || result.Stdout != "installed\n" || time.Since(started) < 600*time.Millisecond {
		t.Fatalf("an installer command was cut: %+v, %v", result, err)
	}
	probe, err := runner.Run([]string{"sh", "-c", "sleep 5"}, Options{Capture: true, NoCheck: true, Probe: true})
	if err != nil || probe.ReturnCode != ProbeTimedOut {
		t.Fatalf("the same command as a probe was not bounded: %+v, %v", probe, err)
	}
}

// A cancelled run (SIGTERM, SIGHUP) stops the installer command it is running, as the probes: the command is killed
// and the cancellation returned, instead of waiting for the command to finish on its own.
func TestACancelledRunStopsItsRunningCommand(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	runner := &Runner{Out: &bytes.Buffer{}, Context: ctx}
	time.AfterFunc(200*time.Millisecond, cancel)
	started := time.Now()
	_, err := runner.Run([]string{"sh", "-c", "sleep 5"}, Options{})
	if elapsed := time.Since(started); elapsed > 3*time.Second || !errors.Is(err, context.Canceled) {
		t.Fatalf("the command ran on for %v after the cancellation: %v", elapsed, err)
	}
}

// cancelling is a run cancelled 200ms in, with a short grace and the terminal's foreground group (or not) as given.
func cancelling(t *testing.T, foreground bool, out io.Writer) *Runner {
	t.Helper()
	savedGrace, savedForeground := CancelGrace, terminalForeground
	CancelGrace, terminalForeground = 500*time.Millisecond, func() bool { return foreground }
	t.Cleanup(func() { CancelGrace, terminalForeground = savedGrace, savedForeground })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	time.AfterFunc(200*time.Millisecond, cancel)
	return &Runner{Out: out, Err: out, Context: ctx}
}

// running reports a process whose command line has marker (a sleep of a unique duration) is still there.
func running(t *testing.T, marker string) bool {
	t.Helper()
	time.Sleep(100 * time.Millisecond) // a killed process's reaping
	found, _ := exec.Command("pgrep", "-f", marker).Output()
	return strings.TrimSpace(string(found)) != ""
}

// A cancelled command's group is stopped (#311, PR #321's re-review): its captured output is a pipe a forked
// grandchild holds, and the run neither waits for that grandchild nor leaves it running.
func TestACancelledRunStopsTheGroupOfACommandWhoseGrandchildHoldsItsOutput(t *testing.T) {
	t.Cleanup(func() { _ = exec.Command("pkill", "-KILL", "-f", "sleep 7.131").Run() })
	runner := cancelling(t, false, &bytes.Buffer{})
	started := time.Now()
	_, err := runner.Run([]string{"sh", "-c", "sleep 7.131; true"}, Options{Capture: true})
	if elapsed := time.Since(started); elapsed > 3*time.Second || !errors.Is(err, context.Canceled) {
		t.Fatalf("the run waited %v for the grandchild holding its output: %v", elapsed, err)
	}
	if running(t, "sleep 7.131") {
		t.Fatal("the cancelled command's grandchild is still running")
	}
}

// A grandchild that ignores SIGTERM and writes to a file (no pipe to wait on) is killed past the grace, never left
// running after the run.
func TestACancelledRunKillsAGrandchildThatIgnoresSigterm(t *testing.T) {
	t.Cleanup(func() { _ = exec.Command("pkill", "-KILL", "-f", "sleep 7.257").Run() })
	log, err := os.Create(filepath.Join(t.TempDir(), "log"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	runner := cancelling(t, false, log)
	started := time.Now()
	_, err = runner.Run([]string{"sh", "-c", "trap '' TERM; sleep 7.257 & wait"}, Options{})
	if elapsed := time.Since(started); elapsed > 3*time.Second || !errors.Is(err, context.Canceled) {
		t.Fatalf("the run went on %v after the cancellation: %v", elapsed, err)
	}
	if running(t, "sleep 7.257") {
		t.Fatal("the grandchild that ignored SIGTERM outlived the run")
	}
}

// In the terminal's foreground group the command shares the installer's group (it may prompt; Ctrl-C reaches it):
// the cancellation sends it SIGTERM first, and a grandchild still holding the output does not hang the run.
func TestACancelledRunInTheTerminalsGroupTermsItsCommandAndStopsWaitingForItsOutput(t *testing.T) {
	t.Cleanup(func() { _ = exec.Command("pkill", "-KILL", "-f", "sleep 7.373").Run() })
	var out bytes.Buffer
	runner := cancelling(t, true, &out)
	started := time.Now()
	_, err := runner.Run([]string{"sh", "-c", "trap 'echo stopped by TERM\"ed\"; exit 7' TERM; sleep 7.373 & wait"}, Options{})
	if elapsed := time.Since(started); elapsed > 3*time.Second || !errors.Is(err, context.Canceled) {
		t.Fatalf("the run waited %v for the output a grandchild holds: %v", elapsed, err)
	}
	if !strings.Contains(out.String(), "stopped by TERMed") { // the trap's output, not the logged command
		t.Fatalf("the command was not sent SIGTERM first: %q", out.String())
	}
}

// A run that is not cancelled reads a command's output to the end, also what a descendant writes after the command
// exited (as subprocess.run does).
func TestARunReadsTheOutputADescendantWritesAfterTheCommandExited(t *testing.T) {
	runner := &Runner{Out: &bytes.Buffer{}}
	result, err := runner.Run([]string{"sh", "-c", "(sleep 0.8; echo late) & echo early"}, Options{Capture: true})
	if err != nil || result.ReturnCode != 0 || result.Stdout != "early\nlate\n" {
		t.Fatalf("got %+v, %v", result, err)
	}
}

// The command ends at SIGTERM but its grandchild ignores it: the run returns only once that grandchild is killed
// (past the grace), never leaving it to a timer that this process may not live to fire.
func TestACancelledRunDoesNotReturnBeforeItsGroupIsStopped(t *testing.T) {
	t.Cleanup(func() { _ = exec.Command("pkill", "-KILL", "-f", "sleep 7.419").Run() })
	log, err := os.Create(filepath.Join(t.TempDir(), "log"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	runner := cancelling(t, false, log)
	_, err = runner.Run([]string{"sh", "-c", "(trap '' TERM; sleep 7.419) & wait"}, Options{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	if running(t, "sleep 7.419") {
		t.Fatal("the run returned with its cancelled command's grandchild still running")
	}
}

// R1 of PR #321's third review: the delayed SIGKILL of a cancelled command never fires once the run has returned
// (the command's PID and group may be reused by then).
func TestACancelledRunSendsNoSignalAfterItReturns(t *testing.T) {
	t.Cleanup(func() { _ = exec.Command("pkill", "-KILL", "-f", "sleep 7.587").Run() })
	var returned atomic.Bool
	var mu sync.Mutex
	var late []syscall.Signal
	saved := kill
	kill = func(pid int, sig syscall.Signal) error {
		if returned.Load() {
			mu.Lock()
			late = append(late, sig)
			mu.Unlock()
			return nil
		}
		return syscall.Kill(pid, sig)
	}
	runner := cancelling(t, false, &bytes.Buffer{})
	_, err := runner.Run([]string{"sh", "-c", "sleep 7.587"}, Options{Capture: true})
	returned.Store(true)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	time.Sleep(CancelGrace + 300*time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(late) != 0 {
		t.Fatalf("signals sent after the run returned: %v", late)
	}
	kill = saved // after the grace: a timer the run left (the failing case) has fired by now
}

// R2 of PR #321's third review: a cancellation while the output of a command that exited normally is still read (a
// descendant holds it) is returned, not swallowed, and the command's group is stopped as for any cancelled run.
func TestACancellationWhileReadingTheOutputOfAnExitedCommandIsReturned(t *testing.T) {
	t.Cleanup(func() { _ = exec.Command("pkill", "-KILL", "-f", "sleep 7.823").Run() })
	runner := cancelling(t, false, &bytes.Buffer{})
	started := time.Now()
	result, err := runner.Run([]string{"sh", "-c", "(sleep 7.823; echo late) & echo early"}, Options{Capture: true})
	if elapsed := time.Since(started); elapsed > 3*time.Second || !errors.Is(err, context.Canceled) {
		t.Fatalf("the cancellation was swallowed after %v: %+v, %v", elapsed, result, err)
	}
	if running(t, "sleep 7.823") {
		t.Fatal("the exited command's descendant outlived the cancelled run")
	}
}
