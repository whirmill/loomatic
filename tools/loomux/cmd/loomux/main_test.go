package main

// test_mux_launchers.py's cases over the one binary: every launcher name runs it (the launchers are one file),
// lane-heavy runs in this process on both backends, loomux-service and loomux-job run their Rex and (since #334) their
// Herdr entries in this process, and lane-heavy needs no backend. The binary is this test binary in its child mode,
// linked under each launcher's name; no herdr-service or herdr-job is on PATH.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

const (
	childMarker = "LOOMUX_CMD_TEST_CHILD"
	panicMarker = "LOOMUX_CMD_TEST_PANIC"
)

func TestMain(m *testing.M) {
	if code, ok := runFake(); ok { // a fake CLI first: a tool's own marker reaches the fakes it runs
		os.Exit(code)
	}
	if os.Getenv(childMarker) == "1" {
		if os.Getenv(panicMarker) == "1" { // as any goroutine of the binary could, once it runs
			time.AfterFunc(time.Second, func() { panic("a goroutine's") })
		}
		main() // the binary's own entry, environment handling included
	}
	os.Exit(gokit.Main(m))
}

var launcherNames = []string{"lane", "lane-heavy", "loomux-service", "loomux-job", "loomux", "git-ff-default"}

// formerLaunchers are the former command names (#310, #334): links an earlier sync left, which this binary refuses.
var formerLaunchers = []string{"mux", "mux-job", "mux-service", "herdr-service", "herdr-job"}

type launchers struct {
	t                     *testing.T
	tmp, home, bin, herdr string
	log                   string
}

func newLaunchers(t *testing.T) *launchers {
	tmp := gokit.Home(t)
	l := &launchers{t: t, tmp: tmp, home: filepath.Join(tmp, "home"), bin: filepath.Join(tmp, "launchers"),
		herdr: filepath.Join(tmp, "herdr bin"), log: filepath.Join(tmp, "spawned.log")}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{l.home, l.bin, l.herdr} {
		os.MkdirAll(dir, 0o755)
	}
	for _, name := range append(append([]string{}, launcherNames...), formerLaunchers...) {
		if err := os.Symlink(self, filepath.Join(l.bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	// What a launcher must never start for lane-heavy: an interpreter or a Herdr tool (each logs its run).
	for _, name := range []string{"python3", "herdr"} {
		os.WriteFile(filepath.Join(l.herdr, name), []byte("#!/bin/sh\necho \""+name+" $*\" >> '"+l.log+"'\nexit 0\n"), 0o755)
	}
	return l
}

func (l *launchers) run(name string, args []string, extra ...string) (int, string, string) {
	l.t.Helper()
	command := exec.Command(filepath.Join(l.bin, name), args...)
	command.Env = gokit.Env(l.t, append([]string{"PATH=" + gokit.SystemPath(l.herdr), "HOME=" + l.home,
		childMarker + "=1"}, extra...)...)
	var stdout, stderr strings.Builder
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		l.t.Fatal(err)
	}
	return code, stdout.String(), stderr.String()
}

// test_launchers_are_one_file: every launcher name is one binary, which runs the command its name says.
func TestLaunchersAreOneFile(t *testing.T) {
	l := newLaunchers(t)
	self, _ := os.Executable()
	for _, name := range launcherNames {
		target, err := os.Readlink(filepath.Join(l.bin, name))
		if err != nil || target != self {
			t.Fatalf("%s: %s %v", name, target, err)
		}
		code, stdout, stderr := l.run(name, []string{"--help"}, "LOOMUX_BACKEND=rex", "LANE_HEAVY_DIR="+filepath.Join(l.tmp, "h"))
		want := "usage: " + name
		if name == "lane-heavy" { // its help is its docstring, as the Python's
			want = "Run a heavy local command only when one of a few machine-wide slots is free."
		}
		if code != 0 || !strings.HasPrefix(stdout, want) {
			t.Fatalf("%s --help: %d %q %q", name, code, stdout, stderr)
		}
	}
}

// test_lane_heavy_runs_mux_heavy_in_process_on_both_backends
func TestLaneHeavyRunsInProcessOnBothBackends(t *testing.T) {
	l := newLaunchers(t)
	heavy := filepath.Join(l.tmp, "heavy")
	for _, env := range []string{"HERDR_ENV=1", "REX_BLOCK=block:1", "LOOMUX_BACKEND=rex"} {
		code, stdout, stderr := l.run("lane-heavy", []string{"status", "--json"}, "LANE_HEAVY_DIR="+heavy,
			"LANE_HEAVY_MAX=3", "LANE_HEAVY_LANE_BUDGET=5", env)
		var report map[string]any
		if code != 0 || stderr != "" || json.Unmarshal([]byte(stdout), &report) != nil {
			t.Fatalf("%s: %d %q %q", env, code, stdout, stderr)
		}
		if report["dir"] != heavy || report["max"] != 3.0 || report["lane_budget"] != 5.0 ||
			report["lane_budget_source"] != "LANE_HEAVY_LANE_BUDGET" {
			t.Fatalf("%s: %v", env, report)
		}
	}
	// One process: lane-heavy starts no interpreter and no Herdr tool (each would log its run).
	if code, _, stderr := l.run("lane-heavy", []string{"true"}, "LANE_HEAVY_DIR="+heavy, "HERDR_ENV=1"); code != 0 {
		t.Fatalf("lane-heavy true: %d %q", code, stderr)
	}
	if data, err := os.ReadFile(l.log); err == nil {
		t.Fatalf("lane-heavy started %q", data)
	}
}

// test_mux_service_on_rex_runs_the_rex_backend_and_writes_no_bytecode (no bytecode: a Go binary writes none)
func TestMuxServiceOnRexRunsTheRexBackend(t *testing.T) {
	l := newLaunchers(t)
	code, stdout, stderr := l.run("loomux-service", []string{"list"}, "LOOMUX_BACKEND=rex",
		"XDG_STATE_HOME="+filepath.Join(l.tmp, "state"))
	if code != 0 || stdout != "" || stderr != "" {
		t.Fatalf("list: %d %q %q", code, stdout, stderr)
	}
	code, stdout, stderr = l.run("loomux-service", []string{"--help"}, "LOOMUX_BACKEND=rex")
	if code != 0 || !strings.Contains(stdout, "Rex backend of loomux-service") {
		t.Fatalf("--help: %d %q %q", code, stdout, stderr)
	}
}

// test_mux_job_runs_herdr_job_on_herdr: its Rex help, and on Herdr the Herdr job entry in this process (#334; the
// records' routing is dispatch's test)
func TestMuxJobHelpOnRex(t *testing.T) {
	l := newLaunchers(t)
	code, stdout, stderr := l.run("loomux-job", []string{"--help"}, "LOOMUX_BACKEND=rex")
	if code != 0 || !strings.Contains(stdout, "usage: loomux-job") {
		t.Fatalf("%d %q %q", code, stdout, stderr)
	}
	code, stdout, stderr = l.run("loomux-job", []string{"status", "--json"}, "LOOMUX_BACKEND=herdr")
	var listed map[string]any
	if code != 0 || json.Unmarshal([]byte(stdout), &listed) != nil || fmt.Sprint(listed) != "map[jobs:[]]" {
		t.Fatalf("on Herdr: %d %q %q", code, stdout, stderr)
	}
}

// A launcher run by a bare name (argv[0] "loomux-job", as execvp and exec.Command pass it) never runs a tool from the
// working directory: a decoy herdr-job there must not run (review A1 of PR #323). Since #334 it runs no herdr-job at
// all, a herdr-job beside it or on PATH included: the Herdr entry runs in this process.
func TestBareLauncherNameNeverRunsTheWorkingDirectorysTool(t *testing.T) {
	l := newLaunchers(t)
	decoy := filepath.Join(l.tmp, "checkout")
	os.MkdirAll(decoy, 0o755)
	os.WriteFile(filepath.Join(decoy, "herdr-job"), []byte("#!/bin/sh\necho decoy\n"), 0o755)
	bare := func(path string) (int, string) {
		command := exec.Command(filepath.Join(l.bin, "loomux-job"), "status", "--json")
		command.Args[0] = "loomux-job"
		command.Dir = decoy
		command.Env = gokit.Env(t, "PATH="+path, "HOME="+l.home, childMarker+"=1", "LOOMUX_BACKEND=herdr")
		var stdout, stderr strings.Builder
		command.Stdout, command.Stderr = &stdout, &stderr
		err := command.Run()
		code := 0
		if exit, ok := err.(*exec.ExitError); ok {
			code = exit.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return code, stdout.String() + stderr.String()
	}
	empty := "{\n  \"jobs\": []\n}\n"
	code, output := bare(gokit.SystemPath(l.bin, l.herdr))
	if code != 0 || output != empty {
		t.Fatalf("decoy in the working directory: %d %q", code, output)
	}
	os.Remove(filepath.Join(l.bin, "herdr-job")) // the former name's link to this binary: a file of its own instead
	os.WriteFile(filepath.Join(l.bin, "herdr-job"), []byte("#!/bin/sh\necho sibling\n"), 0o755)
	os.WriteFile(filepath.Join(l.herdr, "herdr-job"), []byte("#!/bin/sh\necho on-path\n"), 0o755)
	code, output = bare(gokit.SystemPath(l.herdr, l.bin))
	if code != 0 || output != empty {
		t.Fatalf("a herdr-job beside the launcher or on PATH: %d %q", code, output)
	}
}

// test_no_choice_stops_what_needs_a_backend: its lane-heavy line (lane-heavy needs no backend); its lane lines are
// TestNoChoiceLaneStartStopsAndHelpNeedsNone.
func TestNoChoiceLaneHeavyNeedsNoBackend(t *testing.T) {
	l := newLaunchers(t)
	code, _, stderr := l.run("lane-heavy", []string{"status", "--json"}, "LANE_HEAVY_DIR="+filepath.Join(l.tmp, "heavy"))
	if code != 0 || stderr != "" {
		t.Fatalf("%d %q", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(l.home, ".config/loomux/config.toml")); err == nil {
		t.Fatal("a backend was chosen")
	}
}
