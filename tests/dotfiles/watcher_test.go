package dotfiles

// The port of test_detached_shells.py (#312): the suite's interactive shells never take the terminal the gate runs in
// (#241). An interactive zsh or bash that shares the caller's controlling terminal makes itself the terminal's
// foreground process group; under a parallel run in a terminal the other tests' interactive shells then stop with
// SIGTTIN and the run hangs. Here a watcher that owns a pty (its session leader and foreground group, the way a pane
// runs the gate: this test binary again, LOOMATIC_DOTFILES_WATCHER set) runs one real test per helper that starts an
// interactive shell, with the pty as stdin and controlling terminal, and watches the pty's foreground group the whole
// time: it must stay the watcher's (runDetached).

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const watcherVariable = "LOOMATIC_DOTFILES_WATCHER"

// interactiveTests are one test per helper that starts an interactive shell (-i, -ic, -lic) without a pty of its own.
var interactiveTests = []string{
	"TestAnInteractiveLoginExecsTheHomeZshFirst",
	"TestMatrixMarkersOptOutAndInvocationModes",
	"TestNonInteractiveShellsAreUnaffected",
	"TestWithoutMiseOrOptedOutNothingChanges",
	"TestStartupModes",
}

type watchReport struct {
	Exit    int   `json:"exit"`
	Own     int   `json:"own"`
	Foreign []int `json:"foreign"`
}

// watch is the watcher process: the pty (its stdin) is its controlling terminal and its group the foreground one; it
// runs the tests named in its environment (this binary, the same process group), their output to a file, sampling
// the pty's foreground group, and writes a watchReport.
func watch() int {
	report, log, run := os.Getenv(watcherVariable+"_REPORT"), os.Getenv(watcherVariable+"_LOG"), os.Getenv(watcherVariable)
	own := unix.Getpgrp()
	if err := unix.IoctlSetPointerInt(0, unix.TIOCSPGRP, own); err != nil {
		return 3
	}
	out, err := os.Create(log)
	if err != nil {
		return 3
	}
	defer out.Close()
	command := exec.Command(os.Args[0], "-test.run=^("+run+")$", "-test.count=1", "-test.v")
	command.Stdout, command.Stderr = out, out
	command.Env = slices.DeleteFunc(os.Environ(), func(entry string) bool { return strings.HasPrefix(entry, watcherVariable) })
	if err := command.Start(); err != nil {
		return 3
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	foreign := map[int]bool{}
	var waitErr error
	sampling := true
	for sampling {
		if group, err := unix.IoctlGetInt(0, unix.TIOCGPGRP); err == nil && group != own {
			foreign[group] = true
		}
		select {
		case waitErr = <-done:
			sampling = false
		case <-time.After(500 * time.Microsecond):
		}
	}
	if group, err := unix.IoctlGetInt(0, unix.TIOCGPGRP); err == nil && group != own {
		foreign[group] = true
	}
	code := 0
	var exit *exec.ExitError
	if errors.As(waitErr, &exit) {
		code = exit.ExitCode()
	} else if waitErr != nil {
		code = 3
	}
	data, _ := json.Marshal(watchReport{code, own, slices.Sorted(mapKeys(foreign))})
	if err := os.WriteFile(report, data, 0o644); err != nil {
		return 3
	}
	return 0
}

func mapKeys(value map[int]bool) func(func(int) bool) {
	return func(yield func(int) bool) {
		for key := range value {
			if !yield(key) {
				return
			}
		}
	}
}

func TestInteractiveShellsLeaveTheTerminalForegroundGroupAlone(t *testing.T) {
	need(t, "zsh", "bash")
	dir := tempRoot(t)
	report, log := filepath.Join(dir, "report.json"), filepath.Join(dir, "tests.log")
	master, slave, err := openPty()
	if err != nil {
		t.Fatalf("open a pty: %v", err)
	}
	defer master.Close()
	watcher := exec.Command(os.Args[0])
	watcher.Env = append(os.Environ(), watcherVariable+"="+strings.Join(interactiveTests, "|"),
		watcherVariable+"_REPORT="+report, watcherVariable+"_LOG="+log)
	watcher.Stdin, watcher.Stdout, watcher.Stderr = slave, slave, slave
	// The watcher leads a session of its own, the pty's: it is its controlling terminal.
	watcher.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := watcher.Start(); err != nil {
		slave.Close()
		t.Fatal(err)
	}
	slave.Close()
	go func() { _, _ = io.Copy(io.Discard, master) }() // drain the pty until no process holds it
	done := make(chan error, 1)
	go func() { done <- watcher.Wait() }()
	select {
	case <-done:
	case <-time.After(5 * time.Minute):
		_ = syscall.Kill(-watcher.Process.Pid, syscall.SIGKILL) // its session: the go test under it too
		<-done
		t.Fatal("the watcher timed out")
	}
	data, err := os.ReadFile(report)
	if err != nil {
		t.Fatalf("the watcher wrote no report: %v", err)
	}
	var found watchReport
	if err := json.Unmarshal(data, &found); err != nil {
		t.Fatal(err)
	}
	output := readFile(t, log)
	if found.Exit != 0 {
		t.Errorf("the tests failed (exit %d):\n%s", found.Exit, tailText(output, 4000))
	}
	for _, name := range interactiveTests {
		if !strings.Contains(output, "--- PASS: "+name+" ") {
			t.Errorf("%s did not pass:\n%s", name, tailText(output, 2000))
		}
	}
	if len(found.Foreign) > 0 {
		t.Errorf("a test's shell took the terminal's foreground process group: %v", found.Foreign)
	}
}

func tailText(text string, size int) string {
	if len(text) > size {
		return text[len(text)-size:]
	}
	return text
}
