package main

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

// The binary runs Claude Code's background-launch guard as --as=bg-guard (#332): a background launch in a Rex pane is
// denied on stdout, with exit 0; a wait is allowed.
func TestTheBinaryRunsTheBackgroundGuard(t *testing.T) {
	l := newLaunchers(t)
	for _, item := range []struct{ command, want string }{
		{"make build", `"permissionDecision":"deny"`},
		{"lane wait demo", ""},
	} {
		command := exec.Command(filepath.Join(l.bin, "loomux"), "--as=bg-guard")
		command.Env = gokit.Env(t, "PATH="+gokit.SystemPath(), "HOME="+l.home, childMarker+"=1", "REX_BLOCK=block:1")
		command.Stdin = strings.NewReader(`{"tool_name":"Bash","tool_input":{"command":"` + item.command +
			`","run_in_background":true}}`)
		var stdout, stderr strings.Builder
		command.Stdout, command.Stderr = &stdout, &stderr
		if err := command.Run(); err != nil {
			t.Fatalf("%s: %v %q", item.command, err, stderr.String())
		}
		if (item.want == "" && stdout.String() != "") || !strings.Contains(stdout.String(), item.want) {
			t.Errorf("%s: %q %q", item.command, stdout.String(), stderr.String())
		}
	}
}

// The same entry denies a foreground call that runs a harness non-interactively (#370), naming `lane start`, and
// allows an interactive start.
func TestTheBinaryDeniesAForegroundHeadlessRun(t *testing.T) {
	l := newLaunchers(t)
	for _, item := range []struct{ command, want string }{
		{"loomux-job run review -- codex exec --sandbox read-only x", "lane start <name> --role review"},
		{"codex --help", ""},
	} {
		command := exec.Command(filepath.Join(l.bin, "loomux"), "--as=bg-guard")
		command.Env = gokit.Env(t, "PATH="+gokit.SystemPath(), "HOME="+l.home, childMarker+"=1", "REX_BLOCK=block:1")
		command.Stdin = strings.NewReader(`{"tool_name":"Bash","tool_input":{"command":"` + item.command + `"}}`)
		var stdout, stderr strings.Builder
		command.Stdout, command.Stderr = &stdout, &stderr
		if err := command.Run(); err != nil {
			t.Fatalf("%s: %v %q", item.command, err, stderr.String())
		}
		if (item.want == "" && stdout.String() != "") || !strings.Contains(stdout.String(), item.want) {
			t.Errorf("%s: %q %q", item.command, stdout.String(), stderr.String())
		}
	}
}
