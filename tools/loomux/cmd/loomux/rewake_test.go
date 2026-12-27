package main

import (
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

// `lane rewake` is a hook whose exit 2 wakes the session (#587): what fails before or in it, which any other lane command
// ends with exit 2, never does.
func TestTheRewakeHookNeverEndsWithTheExitOfAFailure(t *testing.T) {
	l := newLaunchers(t)
	run := func(backend string, argv ...string) (int, string) {
		command := exec.Command(filepath.Join(l.bin, "loomux"), append([]string{"--as=lane"}, argv...)...)
		command.Env = gokit.Env(t, "PATH="+gokit.SystemPath(), "HOME="+l.home, childMarker+"=1", "LOOMUX_BACKEND="+backend)
		command.Stdin = strings.NewReader("{}")
		out, _ := command.CombinedOutput()
		return command.ProcessState.ExitCode(), string(out)
	}
	for _, item := range []struct {
		backend string
		argv    []string
	}{{"no-such-backend", []string{"--claude"}}, {"rex", []string{"--no-such-flag"}}, {"rex", nil}, {"rex", []string{"--claude"}}} {
		if code, out := run(item.backend, append([]string{"rewake"}, item.argv...)...); code != 0 {
			t.Errorf("%v: exit %d %q", item, code, out)
		}
	}
	if code, _ := run("no-such-backend", "status"); code != 2 {
		t.Errorf("another command: exit %d", code)
	}
}

// Go ends a process with exit 2 when any of its goroutines panics, which no recover of the hook's own can catch.
func TestTheRewakeHookDoesNotWakeTheSessionWithAPanic(t *testing.T) {
	l := newLaunchers(t)
	command := exec.Command(filepath.Join(l.bin, "loomux"), "--as=lane", "rewake", "--claude")
	command.Env = gokit.Env(t, "PATH="+gokit.SystemPath(), "HOME="+l.home, childMarker+"=1", panicMarker+"=1", "LOOMUX_BACKEND=rex")
	input, _ := command.StdinPipe() // it reads its input to the end: it still runs when the panic comes
	defer input.Close()
	out, _ := command.CombinedOutput()
	status := command.ProcessState.Sys().(syscall.WaitStatus)
	if !strings.Contains(string(out), "a goroutine's") || !status.Signaled() || status.Signal() != syscall.SIGABRT {
		t.Errorf("%v (exit %d): %.300s", command.ProcessState, command.ProcessState.ExitCode(), out)
	}
}
