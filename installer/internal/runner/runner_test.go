package runner

// test_bootstrap_manifest.py's probe tests: a hanging probe ends at the bound and counts as absent, reads /dev/null
// and leaves no child; an installer command is not bounded by the probe timeout.

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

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
	if err := syscall.Dup2(int(read.Fd()), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = syscall.Dup2(saved, 0)
		syscall.Close(saved)
		read.Close()
		write.Close()
	})
}

func TestHangingProbesEndAtTheBoundAndCountAsAbsent(t *testing.T) {
	tools := t.TempDir()
	// The sleep has a unique duration, to find a leaked grandchild afterwards.
	sleeper := fakeCommand(t, tools, "sleeper", "sleep 31.731\necho 'tool 1.0.0'\n")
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
	leaked, _ := exec.Command("pgrep", "-f", "sleep 31.731").Output()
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
