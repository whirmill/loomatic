//go:build darwin || linux

package tui

// Run on a real terminal (a pseudo-terminal, the test binary re-run as the selector): the terminal comes back
// (its modes, the main screen, the cursor) on every way out, Ctrl-C stops the selector as curses' KeyboardInterrupt
// did, and SIGINT, SIGTERM and SIGHUP end it by that signal after restoring the terminal.

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/whirmill/loomatic/tests/gokit"
)

type ptySelector struct {
	t          *testing.T
	controller *os.File
	terminal   *os.File
	command    *exec.Cmd
	before     *unix.Termios
	mu         sync.Mutex
	output     bytes.Buffer
	exited     chan error
}

// startSelector starts the selector on a new pseudo-terminal of 100x30 and waits for its first screen.
func startSelector(t *testing.T) *ptySelector {
	t.Helper()
	controller, name, err := openPTY()
	if err != nil {
		t.Skipf("no pseudo-terminal: %v", err)
	}
	t.Cleanup(func() { controller.Close() })
	terminal, err := os.OpenFile(name, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { terminal.Close() })
	if err := unix.IoctlSetWinsize(int(terminal.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: 30, Col: 100}); err != nil {
		t.Fatal(err)
	}
	before, err := unix.IoctlGetTermios(int(controller.Fd()), getTermios)
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	s := &ptySelector{t: t, controller: controller, terminal: terminal, before: before, exited: make(chan error, 1)}
	s.command = exec.Command(self)
	s.command.Env = gokit.Env(t, selectorChild+"=1", "TERM=xterm-256color")
	s.command.Stdin, s.command.Stdout, s.command.Stderr = terminal, terminal, terminal
	s.command.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	go func() {
		buffer := make([]byte, 4096)
		for {
			n, err := controller.Read(buffer)
			s.mu.Lock()
			s.output.Write(buffer[:n])
			s.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	if err := s.command.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { s.exited <- s.command.Wait() }()
	t.Cleanup(func() { s.command.Process.Kill() })
	s.waitFor("Selection")
	return s
}

func (s *ptySelector) text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.output.String()
}

func (s *ptySelector) waitFor(text string) {
	s.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if strings.Contains(s.text(), text) {
			return
		}
	}
	s.t.Fatalf("the selector never showed %q; output %q", text, s.text())
}

// wait is the selector's end, failing the test if it is still running after a few seconds.
func (s *ptySelector) wait(what string) *os.ProcessState {
	s.t.Helper()
	select {
	case <-s.exited:
		return s.command.ProcessState
	case <-time.After(5 * time.Second):
		s.t.Fatalf("the selector did not stop on %s", what)
		return nil
	}
}

// restored checks the terminal's modes are the ones before the selector, and it left the alternate screen last.
func (s *ptySelector) restored(what string) {
	s.t.Helper()
	after, err := unix.IoctlGetTermios(int(s.controller.Fd()), getTermios)
	if err != nil {
		s.t.Fatal(err)
	}
	if after.Lflag != s.before.Lflag || after.Iflag != s.before.Iflag || after.Oflag != s.before.Oflag ||
		after.Cflag != s.before.Cflag {
		s.t.Errorf("%s: the terminal's modes were not restored: lflag %#x, want %#x", what, after.Lflag, s.before.Lflag)
	}
	time.Sleep(100 * time.Millisecond) // the last output still in flight
	output := s.text()
	if leave, enter := strings.LastIndex(output, leaveScreen), strings.LastIndex(output, enterScreen); leave < 0 || leave < enter {
		s.t.Errorf("%s: the selector did not leave the alternate screen and show the cursor; output tail %q", what,
			output[max(0, len(output)-200):])
	}
}

func TestCtrlCStopsTheSelectorBySIGINTAndRestoresTheTerminal(t *testing.T) {
	s := startSelector(t)
	controllerWrite(t, s, "\x03")
	state := s.wait("Ctrl-C")
	if status, ok := state.Sys().(syscall.WaitStatus); !ok || !status.Signaled() || status.Signal() != syscall.SIGINT {
		t.Errorf("Ctrl-C: the selector ended %v, want death by SIGINT (as an uncaught KeyboardInterrupt)", state)
	}
	s.restored("Ctrl-C")
}

func TestASignalStopsTheSelectorByThatSignalAndRestoresTheTerminal(t *testing.T) {
	for _, received := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(received.String(), func(t *testing.T) {
			s := startSelector(t)
			if err := s.command.Process.Signal(received); err != nil {
				t.Fatal(err)
			}
			state := s.wait(received.String())
			if status, ok := state.Sys().(syscall.WaitStatus); !ok || !status.Signaled() || status.Signal() != received {
				t.Errorf("%v: the selector ended %v, want death by that signal", received, state)
			}
			s.restored(received.String())
		})
	}
}

func TestQuitAndApplyRestoreTheTerminal(t *testing.T) {
	for _, item := range []struct{ keys, want string }{{"q", "child: aborted"}, {"\r", "child: chose zsh"}} {
		s := startSelector(t)
		controllerWrite(t, s, item.keys)
		state := s.wait(strings.TrimSpace(item.keys))
		s.restored(item.want)
		if !strings.Contains(s.text(), item.want) || state.ExitCode() < 0 {
			t.Errorf("keys %q: ended %v, output tail %q", item.keys, state, s.text()[max(0, len(s.text())-200):])
		}
	}
}

// controllerWrite types keys on the selector's terminal.
func controllerWrite(t *testing.T, s *ptySelector, keys string) {
	t.Helper()
	if _, err := s.controller.Write([]byte(keys)); err != nil {
		t.Fatal(err)
	}
}
