package hconfig_test

// The turn-end Stop guard (#556) of a Claude Code below the rewake hooks' floor (rewake_hooks_test.go): the managed
// settings carry its Stop group beside the user's, and its sh
// gate runs loomux only for a root or a coordinator lane inside Rex or Herdr, always exiting 0. agy's
// (#557) passes the same gate and always answers in JSON.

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
	installedClaude(t, h.home, "2.1.357")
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

// stopGate is one place a harness's turn ends in: whether its guard's gate runs loomux there.
type stopGate struct {
	name    string
	env     []string
	spawned bool
}

// stopGates are the places, with the start records of the lanes among them under home.
func stopGates(t *testing.T, home string) []stopGate {
	t.Helper()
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
	rex, there := "REX_BLOCK=block:1", "XDG_STATE_HOME="+state
	return []stopGate{
		{"a root in Rex", []string{rex, there}, true},
		{"a root in Herdr", []string{"HERDR_ENV=1", there}, true},
		{"outside", []string{there}, false},
		{"Herdr off", []string{"HERDR_ENV=0", there}, false},
		{"a coordinator lane", []string{rex, there, "LOOMATIC_LANE=sub-a"}, true},
		{"a coordinator lane, the default state directory", []string{rex, "HOME=" + home, "LOOMATIC_LANE=sub-home"}, true},
		{"a worker lane", []string{rex, there, "LOOMATIC_LANE=worker"}, false},
		{"an advisor lane", []string{rex, there, "LOOMATIC_LANE=advisor"}, false},
		{"a lane without a record", []string{rex, there, "LOOMATIC_LANE=gone"}, false},
	}
}

func TestTheStopGuardGateRunsLoomuxOnlyForARootOrACoordinatorLane(t *testing.T) {
	home := newHygiene(t).home
	loomux := filepath.Join(home, hconfig.Loomux)
	command := must(hconfig.StopGuardCommand(home))
	executable(t, loomux, fakeLoomux) // it prints an answer and fails: exit 2 would block the stop by itself
	payload := `{"hook_event_name":"Stop","stop_hook_active":false}`
	rex, there := "REX_BLOCK=block:1", "XDG_STATE_HOME="+filepath.Join(home, "state dir")
	for _, item := range stopGates(t, home) {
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

func TestTheAgyStopGuardAnswersOnlyForARootOrACoordinatorLaneAndAlwaysInJSON(t *testing.T) {
	home := newHygiene(t).home
	loomux := filepath.Join(home, hconfig.Loomux)
	command := must(hconfig.AgyStopGuardCommand(home))
	payload := `{"terminationReason":"NO_TOOL_CALL","hookEventName":"Stop"}`
	pass := hconfig.AgyStopPass + "\n"
	if answer, err := py.Loads(pass); err != nil || !py.Equal(answer, py.NewObject("decision", "allow")) {
		t.Fatalf("%q: %v", pass, err)
	}
	const block = `{"decision":"continue","reason":"a 100% \n \"quoted\" one"}`
	loomuxSays := func(answer, end string) string {
		return "#!/bin/sh\ncat > \"$0.stdin\"\nprintf '%s\\n' \"$*\" >> \"$0.log\"\n" + answer + "\necho no >&2\n" + end + "\n"
	}
	says := "printf '%s\\n' '" + block + "'"
	executable(t, loomux, loomuxSays(says, "exit 0"))
	gates := stopGates(t, home)
	for _, item := range gates {
		os.Remove(loomux + ".log")
		code, stdout, stderr := runGuard(t, command, payload, item.env...)
		args, _ := os.ReadFile(loomux + ".log")
		want, answer := "", pass
		if item.spawned {
			want, answer = "--as=lane stop-guard --agy\n", block+"\n"
			if stdin, _ := os.ReadFile(loomux + ".stdin"); string(stdin) != payload {
				t.Errorf("%s: stdin %q", item.name, stdin)
			}
		}
		if code != 0 || stderr != "" || stdout != answer || string(args) != want {
			t.Errorf("%s: exit %d stdout %q stderr %q argv %q", item.name, code, stdout, stderr, args)
		}
	}
	for _, step := range []struct {
		name, script string
		mode         os.FileMode
	}{
		{"nothing to say", loomuxSays("", "exit 0"), 0o755},
		{"failing after an answer", loomuxSays(says, "exit 1"), 0o755},
		{"killed", loomuxSays(says, "kill -9 $$"), 0o755},
		{"not executable", loomuxSays(says, "exit 0"), 0o600},
		{"missing", "", 0},
	} {
		os.Remove(loomux)
		if step.script != "" {
			if err := os.WriteFile(loomux, []byte(step.script), step.mode); err != nil {
				t.Fatal(err)
			}
		}
		if code, stdout, stderr := runGuard(t, command, payload, gates[0].env...); code != 0 || stdout != pass || stderr != "" {
			t.Errorf("%s: %d %q %q", step.name, code, stdout, stderr)
		}
	}
}
