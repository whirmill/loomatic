package main

import (
	"os/exec"
	"path/filepath"
	"strings"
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
