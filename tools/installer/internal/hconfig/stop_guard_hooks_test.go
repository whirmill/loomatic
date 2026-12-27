package hconfig_test

// Claude Code's turn-end Stop guard (#556): the managed settings carry its Stop group beside the user's, and its sh
// gate runs loomux only for a root or a coordinator lane inside Rex or Herdr, always exiting 0.

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

func TestAClaudeSyncAddsTheStopGuardAndKeepsTheUsersStopHooks(t *testing.T) {
	h := newHygiene(t)
	guard := must(hconfig.StopGuardCommand(h.home))
	settings := filepath.Join(h.home, ".claude/settings.json")
	syncTwice(t, h.home, "claude")
	if got := matcherGroups(t, settings, "Stop"); !reflect.DeepEqual(got, [][]string{{"", guard}}) {
		t.Fatalf("fresh Stop %q", got)
	}
	// the user's own Stop hook stays first; an earlier form of the guard is replaced, never doubled
	earlier := "'" + filepath.Join(h.home, hconfig.Loomux) + "' --as=lane stop-guard; exit 0"
	writeJSON(t, settings, py.NewObject("hooks", py.NewObject("Stop", []any{commandGroup("", "local-notify"),
		commandGroup("", earlier)})))
	syncTwice(t, h.home, "claude")
	if got := matcherGroups(t, settings, "Stop"); !reflect.DeepEqual(got, [][]string{{"", "local-notify"}, {"", guard}}) {
		t.Fatalf("Stop %q", got)
	}
	if got := hconfig.HookInvocation(guard, []string{filepath.Join(h.home, hconfig.Loomux)}, h.home); got != "managed" {
		t.Fatalf("%q: %s", guard, got)
	}
}

func TestTheStopGuardGateRunsLoomuxOnlyForARootOrACoordinatorLane(t *testing.T) {
	home := newHygiene(t).home
	loomux := filepath.Join(home, hconfig.Loomux)
	command := must(hconfig.StopGuardCommand(home))
	state := filepath.Join(home, "state dir")
	for root, lanes := range map[string]map[string]string{
		filepath.Join(home, ".local/state"): {"sub-home": `{"orchestrate": true}`},
		state: {"sub-a": `{"role_class": "coordinator", "orchestrate": true, "depth": 1}`,
			"worker": `{"role_class": "write"}`, "advisor": `{"role_class": "advise", "orchestrate": false}`},
	} {
		for lane, record := range lanes {
			path := filepath.Join(root, "lane", lane, ".meta/lane.json")
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(record), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	executable(t, loomux, fakeLoomux) // it prints an answer and fails: exit 2 would block the stop by itself
	payload := `{"hook_event_name":"Stop","stop_hook_active":false}`
	rex, there := "REX_BLOCK=block:1", "XDG_STATE_HOME="+state
	for _, item := range []struct {
		name    string
		env     []string
		spawned bool
	}{
		{"a root in Rex", []string{rex, there}, true},
		{"a root in Herdr", []string{"HERDR_ENV=1", there}, true},
		{"outside", []string{there}, false},
		{"Herdr off", []string{"HERDR_ENV=0", there}, false},
		{"a coordinator lane", []string{rex, there, "LOOMATIC_LANE=sub-a"}, true},
		{"a coordinator lane, the default state directory", []string{rex, "HOME=" + home, "LOOMATIC_LANE=sub-home"}, true},
		{"a worker lane", []string{rex, there, "LOOMATIC_LANE=worker"}, false},
		{"an advisor lane", []string{rex, there, "LOOMATIC_LANE=advisor"}, false},
		{"a lane without a record", []string{rex, there, "LOOMATIC_LANE=gone"}, false},
	} {
		os.Remove(loomux + ".log")
		code, stdout, stderr := runGuard(t, command, payload, item.env...)
		args, _ := os.ReadFile(loomux + ".log")
		want, answer := "", ""
		if item.spawned {
			want, answer = "--as=lane stop-guard --claude\n", "DENY\n"
			if stdin, _ := os.ReadFile(loomux + ".stdin"); strings.TrimSpace(string(stdin)) != payload {
				t.Errorf("%s: stdin %q", item.name, stdin)
			}
		}
		if code != 0 || stderr != "" || stdout != answer || string(args) != want {
			t.Errorf("%s: exit %d stdout %q stderr %q argv %q", item.name, code, stdout, stderr, args)
		}
	}
	for _, step := range []struct {
		name    string
		prepare func() error
	}{
		{"crashing", func() error { return os.WriteFile(loomux, []byte("#!/bin/sh\necho no >&2\nkill -9 $$\n"), 0o755) }},
		{"not executable", func() error { return os.Chmod(loomux, 0o600) }},
		{"missing", func() error { return os.Remove(loomux) }},
	} {
		if err := step.prepare(); err != nil {
			t.Fatal(err)
		}
		if code, stdout, _ := runGuard(t, command, payload, rex, there); code != 0 || stdout != "" {
			t.Errorf("%s: %d %q", step.name, code, stdout)
		}
	}
}
