package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

// runMain makes this test binary the browser-session command (its main) when a test starts it with the variable set.
const runMain = "BROWSER_SESSION_TEST_RUN_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(runMain) == "1" {
		main()
		return
	}
	os.Exit(gokit.Main(m))
}

// fakeCLI answers the pin, else records its pid and waits (exec: the pid is the waiting process's).
const fakeCLI = `#!/bin/sh
if [ "$1" = --version ]; then echo 0.1.25; exit 0; fi
echo $$ > "$FAKE_PID.tmp" && mv "$FAKE_PID.tmp" "$FAKE_PID"
exec sleep 30
`

// Ctrl-C (an interrupt to browser-session alone) ends the run like the Python's KeyboardInterrupt: playwright-cli is
// stopped, the temporary global configuration root removed, exit 130.
func TestAnInterruptStopsPlaywrightRemovesTheGlobalRootAndExits130(t *testing.T) {
	dir := gokit.Home(t)
	bin, tmp, pidFile := filepath.Join(dir, "bin"), filepath.Join(dir, "tmp"), filepath.Join(dir, "pid")
	for _, made := range []string{bin, tmp} {
		if err := os.MkdirAll(made, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(bin, "playwright-cli"), []byte(fakeCLI), 0o755); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(self, "--session", "task-abc", "goto", "http://localhost:1")
	command.Env = []string{"PATH=" + gokit.SystemPath(bin), "HOME=" + dir, "TMPDIR=" + tmp, "FAKE_PID=" + pidFile,
		runMain + "=1"}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	var pid int
	for deadline := time.Now().Add(10 * time.Second); pid == 0 && time.Now().Before(deadline); {
		if data, err := os.ReadFile(pidFile); err == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		} else {
			time.Sleep(20 * time.Millisecond)
		}
	}
	if pid == 0 {
		command.Process.Kill()
		command.Wait()
		t.Fatal("playwright-cli never started")
	}
	if err := command.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	select {
	case err = <-done:
	case <-time.After(10 * time.Second):
		command.Process.Kill()
		t.Fatal("browser-session did not end on the interrupt")
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 130 {
		t.Errorf("exit %v, want status 130", err)
	}
	if left, _ := filepath.Glob(filepath.Join(tmp, "owned-browser-global-*")); len(left) != 0 {
		t.Errorf("the global configuration root was left: %q", left)
	}
	alive := false
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if alive = syscall.Kill(pid, 0) == nil; !alive {
			break
		}
	}
	if alive {
		syscall.Kill(pid, syscall.SIGKILL) // the test's own fake, left behind
		t.Errorf("playwright-cli (pid %d) still runs after the interrupt", pid)
	}
}
