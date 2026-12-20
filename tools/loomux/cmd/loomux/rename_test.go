package main

// The loomux rename (#310) after its compatibility release (v0.2.0): the former names mux and mux-job and the
// notifier's former entry are refused as any unknown name; mux-service still runs loomux-service for one more release
// (a v0.2.0 coordinator's --machine call runs it); a former MUX_* variable and the former ~/.config/mux files are no
// longer read.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheFormerNamesMuxAndMuxJobAreRefused(t *testing.T) {
	l := newLaunchers(t)
	for _, former := range []string{"mux", "mux-job"} {
		code, stdout, stderr := l.run(former, []string{"--help"}, "LOOMUX_BACKEND=rex")
		if code != 2 || stdout != "" || !strings.HasPrefix(stderr, "loomux: unknown command name \""+former+"\"") {
			t.Errorf("%s --help: %d %q %q", former, code, stdout, stderr)
		}
		code, _, stderr = l.run("loomux", []string{"--as=" + former, "--help"}, "LOOMUX_BACKEND=rex")
		if code != 2 || !strings.HasPrefix(stderr, "loomux: unknown command name \""+former+"\"") {
			t.Errorf("--as=%s --help: %d %q", former, code, stderr)
		}
	}
	code, _, stderr := l.run("loomux", []string{"--as=mux-notify", "--help"})
	if code != 2 || !strings.HasPrefix(stderr, "loomux: unknown command name \"mux-notify\"") {
		t.Errorf("--as=mux-notify --help: %d %q", code, stderr)
	}
}

// What a v0.2.0 coordinator's `loomux-service --machine` runs on the machine it reaches: `env LOOMUX_BACKEND=rex
// MUX_BACKEND=rex LOOMUX_SERVICE_MACHINE=m MUX_SERVICE_MACHINE=m mux-service ...`. It runs loomux-service on the
// LOOMUX_BACKEND backend; a MUX_* value is not read (here a different one, which would pick Herdr).
func TestAV020RemoteMuxServiceCallRunsLoomuxServiceOnTheLoomuxBackend(t *testing.T) {
	l := newLaunchers(t)
	remote := []string{"LOOMUX_BACKEND=rex", "MUX_BACKEND=herdr", "LOOMUX_SERVICE_MACHINE=m", "MUX_SERVICE_MACHINE=m"}
	code, stdout, stderr := l.run("mux-service", []string{"--help"}, remote...)
	if code != 0 || !strings.HasPrefix(stdout, "usage: loomux-service") {
		t.Fatalf("mux-service --help: %d %q %q", code, stdout, stderr)
	}
	code, stdout, stderr = l.run("mux-service", []string{"list"},
		append(remote, "XDG_STATE_HOME="+filepath.Join(l.tmp, "state"))...)
	if code != 0 || stdout != "" || stderr != "" {
		t.Fatalf("mux-service list: %d %q %q", code, stdout, stderr)
	}
	// Without LOOMUX_BACKEND the former MUX_BACKEND chooses nothing: no backend, as with neither.
	code, stdout, stderr = l.run("mux-service", []string{"start", "web", "--cwd", l.tmp, "--", "true"},
		"MUX_BACKEND=rex", "XDG_STATE_HOME="+filepath.Join(l.tmp, "state"))
	if code != 2 || stdout != "" || !strings.Contains(stderr, "no backend chosen") {
		t.Fatalf("mux-service start with MUX_BACKEND only: %d %q %q", code, stdout, stderr)
	}
}

func TestGitFFDefaultIsANameOfTheBinary(t *testing.T) {
	l := newLaunchers(t)
	code, stdout, stderr := l.run("git-ff-default", []string{"--help"})
	if code != 0 || !strings.HasPrefix(stdout, "usage: git-ff-default") {
		t.Fatalf("git-ff-default --help: %d %q %q", code, stdout, stderr)
	}
}

func TestAFormerMuxVariableIsNotRead(t *testing.T) {
	l := newLaunchers(t)
	code, stdout, stderr := l.run("loomux", []string{"backend"}, "MUX_BACKEND=herdr")
	if code != 0 || !strings.HasPrefix(stdout, "none (no backend chosen") {
		t.Errorf("loomux backend, MUX_BACKEND=herdr: %d %q %q", code, stdout, stderr)
	}
	code, stdout, stderr = l.run("loomux", []string{"backend"}, "MUX_BACKEND=tmux", "LOOMUX_BACKEND=rex")
	if code != 0 || stdout != "rex (LOOMUX_BACKEND)\n" {
		t.Errorf("a bad former value is not even looked at: %d %q %q", code, stdout, stderr)
	}
}

func TestTheFormerConfigIsNeitherReadNorWritten(t *testing.T) {
	l := newLaunchers(t)
	xdg := filepath.Join(l.tmp, "xdg")
	former, current := filepath.Join(xdg, "mux", "config.toml"), filepath.Join(xdg, "loomux", "config.toml")
	os.MkdirAll(filepath.Dir(former), 0o755)
	formerText := "# mine\nbackend = \"herdr\"\n"
	os.WriteFile(former, []byte(formerText), 0o644)
	code, stdout, stderr := l.run("loomux", []string{"backend"}, "XDG_CONFIG_HOME="+xdg)
	if code != 0 || !strings.HasPrefix(stdout, "none (no backend chosen") || !strings.Contains(stdout, current) {
		t.Fatalf("only the former config: %d %q %q", code, stdout, stderr)
	}
	code, stdout, stderr = l.run("loomux", []string{"backend", "set", "rex"}, "XDG_CONFIG_HOME="+xdg)
	if code != 0 || stdout != "backend = \"rex\" written to "+current+"\n" {
		t.Fatalf("set: %d %q %q", code, stdout, stderr)
	}
	if data, _ := os.ReadFile(former); string(data) != formerText {
		t.Errorf("the former config changed: %q", data)
	}
	if data, _ := os.ReadFile(current); string(data) != "backend = \"rex\"\n" {
		t.Errorf("the loomux config takes nothing from the former one: %q", data)
	}
	code, stdout, stderr = l.run("loomux", []string{"backend", "set", "rex"}, "XDG_CONFIG_HOME="+xdg)
	if code != 0 || stdout != "backend = \"rex\" already in "+current+"\n" {
		t.Fatalf("set again: %d %q %q", code, stdout, stderr)
	}
}
