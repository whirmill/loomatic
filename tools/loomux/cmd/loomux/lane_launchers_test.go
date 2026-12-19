package main

// test_mux_launchers.py's lane lines, over the real engine (lane.Main through dispatch).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// test_no_choice_stops_what_needs_a_backend: lane start exits 2 naming the fix and runs nothing; lane's help needs no
// choice (one help for both backends).
func TestNoChoiceLaneStartStopsAndHelpNeedsNone(t *testing.T) {
	l := newLaunchers(t)
	code, stdout, stderr := l.run("lane", []string{"start", "x", "--kind", "claude", "--cwd", l.tmp})
	if code != 2 || stdout != "" || !strings.Contains(stderr, "lane start: no backend chosen") {
		t.Fatalf("%d %q %q", code, stdout, stderr)
	}
	code, stdout, stderr = l.run("lane", []string{"--help"})
	if code != 0 || !strings.Contains(stdout, "usage: lane") || !strings.Contains(stdout, "delegated Rex or Herdr lanes") {
		t.Fatalf("%d %q %q", code, stdout, stderr)
	}
	if data, err := os.ReadFile(l.log); err == nil && len(data) > 0 {
		t.Fatalf("lane started %q", data)
	}
	if _, err := os.Stat(filepath.Join(l.home, ".config/loomux/config.toml")); err == nil {
		t.Fatal("a backend was chosen")
	}
}

// test_lane_on_rex_runs_the_lane_tool_with_rex_as_its_backend: Rex is the launcher's backend, so status's own pane asks
// Rex for the caller's block (no rex here: it says why), never Herdr for its pane.
func TestLaneOnRexRunsTheLaneToolWithRexAsItsBackend(t *testing.T) {
	l := newLaunchers(t)
	if code, _, stderr := l.run("lane", []string{"help"}, "REX_BLOCK=block:1"); code != 0 {
		t.Fatalf("help: %d %q", code, stderr)
	}
	for _, test := range []struct{ env, why string }{{"REX_BLOCK=block:1", "REX_BLOCK=block:1 (rex not found"},
		{"LOOMUX_BACKEND=rex", "REX_BLOCK is unset"}} {
		code, stdout, stderr := l.run("lane", []string{"status"}, test.env)
		own := strings.SplitN(stdout, "\n", 2)[0]
		if code != 0 || !strings.HasPrefix(own, "own pane: unknown (cannot find your own Rex block") ||
			!strings.Contains(own, test.why) || strings.Contains(stdout+stderr, "Herdr pane") {
			t.Errorf("%s: %d %q %q", test.env, code, stdout, stderr)
		}
	}
}

// The internal entries: the Rex lane runner refuses to start anything without its start record, and the laneguard hook
// is silent on an event it cannot read.
func TestTheLaneEntriesRunTheirCommands(t *testing.T) {
	l := newLaunchers(t)
	code, _, stderr := l.run("loomux", []string{"--as=lane-runner", "lane-z", "--generation", "abc", "--", "true"},
		"REX_BLOCK=block:9", "XDG_STATE_HOME="+filepath.Join(l.tmp, "state"))
	if code != 1 || !strings.Contains(stderr, "no start record of this lane") {
		t.Errorf("runner: %d %q", code, stderr)
	}
	code, stdout, stderr := l.run("loomux", []string{"--as=herdr_laneguard"}, "HERDR_PLUGIN_EVENT_JSON=not json")
	if code != 0 || stdout != "" || stderr != "" {
		t.Errorf("laneguard: %d %q %q", code, stdout, stderr)
	}
}
