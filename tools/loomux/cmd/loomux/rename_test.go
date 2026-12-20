package main

// The loomux rename (#310) and the Herdr commands' retirement (#334) after their compatibility releases: the former
// names mux, mux-job, mux-service, herdr-service and herdr-job and the notifier's former entry are refused as any
// unknown name (the Herdr entries run only as a runner's `--as=herdr-service` / `--as=herdr-job`); a former MUX_*
// variable and the former ~/.config/mux files are no longer read.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheFormerCommandNamesAreRefused(t *testing.T) {
	l := newLaunchers(t)
	for _, former := range formerLaunchers {
		code, stdout, stderr := l.run(former, []string{"--help"}, "LOOMUX_BACKEND=rex")
		if code != 2 || stdout != "" || !strings.HasPrefix(stderr, "loomux: unknown command name \""+former+"\"") {
			t.Errorf("%s --help: %d %q %q", former, code, stdout, stderr)
		}
	}
	for _, former := range []string{"mux", "mux-job", "mux-service", "mux-notify"} {
		code, _, stderr := l.run("loomux", []string{"--as=" + former, "--help"}, "LOOMUX_BACKEND=rex")
		if code != 2 || !strings.HasPrefix(stderr, "loomux: unknown command name \""+former+"\"") {
			t.Errorf("--as=%s --help: %d %q", former, code, stderr)
		}
	}
}

// What a v0.3.0 coordinator's `loomux-service --machine` runs on a saved Herdr machine (`env LOOMUX_BACKEND=herdr
// LOOMUX_SERVICE_MACHINE=m herdr-service list`), and a v0.2.0 one's on any machine (`... mux-service ...`), are refused
// here (exit 2): every machine a --machine call reaches is on this release. The Herdr entries still run as a runner's
// `--as=<entry>`, which a pane this release started runs.
func TestAnOlderReleasesRemoteFormerNameIsRefusedAndTheHerdrEntriesRunAsRunners(t *testing.T) {
	l := newLaunchers(t)
	state := "XDG_STATE_HOME=" + filepath.Join(l.tmp, "state")
	for _, former := range []string{"herdr-service", "mux-service"} {
		code, stdout, stderr := l.run(former, []string{"list"}, "LOOMUX_BACKEND=herdr", "LOOMUX_SERVICE_MACHINE=m", state)
		if code != 2 || stdout != "" || !strings.HasPrefix(stderr, "loomux: unknown command name \""+former+"\"") {
			t.Errorf("%s list: %d %q %q", former, code, stdout, stderr)
		}
	}
	for entry, usage := range map[string]string{"herdr-service": "usage: loomux-service", "herdr-job": "usage: loomux-job"} {
		code, stdout, stderr := l.run("loomux", []string{"--as=" + entry, "--help"})
		if code != 0 || !strings.HasPrefix(stdout, usage) {
			t.Errorf("--as=%s --help: %d %q %q", entry, code, stdout, stderr)
		}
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
