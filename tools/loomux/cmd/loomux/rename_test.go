package main

// The loomux rename's one-release compatibility (#310): the former command names run their loomux command, a former
// MUX_* variable stands in for its unset LOOMUX_* one, and the former ~/.config/mux files are read while the loomux
// ones do not exist (writes go to the loomux directory, the former file left as it is).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFormerNamesRunTheirLoomuxCommand(t *testing.T) {
	l := newLaunchers(t)
	for former, current := range formerLaunchers {
		code, stdout, stderr := l.run(former, []string{"--help"}, "LOOMUX_BACKEND=rex")
		if code != 0 || !strings.HasPrefix(stdout, "usage: "+current) {
			t.Errorf("%s --help: %d %q %q", former, code, stdout, stderr)
		}
	}
	// The notifier's former internal entry (a Python-era hook line's argv) runs the loomux one.
	code, _, stderr := l.run("loomux", []string{"--as=mux-notify", "--help"})
	if code != 0 {
		t.Errorf("--as=mux-notify --help: %d %q", code, stderr)
	}
}

func TestGitFFDefaultIsANameOfTheBinary(t *testing.T) {
	l := newLaunchers(t)
	code, stdout, stderr := l.run("git-ff-default", []string{"--help"})
	if code != 0 || !strings.HasPrefix(stdout, "usage: git-ff-default") {
		t.Fatalf("git-ff-default --help: %d %q %q", code, stdout, stderr)
	}
}

func TestAFormerMuxVariableStandsInForItsUnsetLoomuxName(t *testing.T) {
	l := newLaunchers(t)
	for _, name := range []string{"loomux", "mux"} {
		code, stdout, stderr := l.run(name, []string{"backend"}, "MUX_BACKEND=herdr")
		if code != 0 || stdout != "herdr (LOOMUX_BACKEND)\n" {
			t.Errorf("%s backend, MUX_BACKEND=herdr: %d %q %q", name, code, stdout, stderr)
		}
	}
	code, stdout, stderr := l.run("loomux", []string{"backend"}, "MUX_BACKEND=herdr", "LOOMUX_BACKEND=rex")
	if code != 0 || stdout != "rex (LOOMUX_BACKEND)\n" {
		t.Errorf("both set, the loomux one wins: %d %q %q", code, stdout, stderr)
	}
	code, _, stderr = l.run("loomux", []string{"backend"}, "MUX_BACKEND=tmux")
	if code != 2 || !strings.Contains(stderr, "LOOMUX_BACKEND='tmux' is not one of rex, herdr") {
		t.Errorf("a bad former value is refused as the loomux one: %d %q", code, stderr)
	}
}

func TestTheFormerConfigIsReadUntilTheLoomuxOneExistsAndNeverWritten(t *testing.T) {
	l := newLaunchers(t)
	xdg := filepath.Join(l.tmp, "xdg")
	former, current := filepath.Join(xdg, "mux", "config.toml"), filepath.Join(xdg, "loomux", "config.toml")
	os.MkdirAll(filepath.Dir(former), 0o755)
	formerText := "# mine\nbackend = \"herdr\"\n"
	os.WriteFile(former, []byte(formerText), 0o644)
	code, stdout, stderr := l.run("loomux", []string{"backend"}, "XDG_CONFIG_HOME="+xdg)
	if code != 0 || stdout != "herdr ("+former+")\n" {
		t.Fatalf("only the former config: %d %q %q", code, stdout, stderr)
	}
	code, stdout, stderr = l.run("loomux", []string{"backend", "set", "rex"}, "XDG_CONFIG_HOME="+xdg)
	if code != 0 || stdout != "backend = \"rex\" written to "+current+"\n" {
		t.Fatalf("set (no other line: the file just written is the choice): %d %q %q", code, stdout, stderr)
	}
	if data, _ := os.ReadFile(former); string(data) != formerText {
		t.Errorf("the former config changed: %q", data)
	}
	if data, _ := os.ReadFile(current); string(data) != "# mine\nbackend = \"rex\"\n" {
		t.Errorf("the loomux config keeps the former's other lines: %q", data)
	}
	code, stdout, stderr = l.run("loomux", []string{"backend"}, "XDG_CONFIG_HOME="+xdg)
	if code != 0 || stdout != "rex ("+current+")\n" {
		t.Fatalf("the loomux config wins once it exists: %d %q %q", code, stdout, stderr)
	}
	// The same choice again with only the former config: it is still copied to the loomux directory.
	os.Remove(current)
	code, stdout, _ = l.run("loomux", []string{"backend", "set", "herdr"}, "XDG_CONFIG_HOME="+xdg)
	if code != 0 || stdout != "backend = \"herdr\" written to "+current+"\n" {
		t.Fatalf("an unchanged choice from the former config: %d %q", code, stdout)
	}
}
