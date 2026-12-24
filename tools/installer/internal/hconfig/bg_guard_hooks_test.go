package hconfig_test

// Claude Code's background-launch guard (#332): the hook merger takes several matcher groups per event, the notifier
// and the guard share Claude's PreToolUse without dropping each other across syncs, and the guard's sh prefilter
// spawns loomux only for a background call inside Rex or Herdr, always exiting 0.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

func commandGroup(matcher, command string) *py.Object {
	return py.NewObject("matcher", matcher, "hooks", []any{py.NewObject("type", "command", "command", command)})
}

func TestMergeHooksTakesSeveralGroupsPerEvent(t *testing.T) {
	ask, bash := commandGroup("^AskUserQuestion$", "notify"), commandGroup("^Bash$", "guard")
	managed := py.NewObject("PreToolUse", []any{ask, bash}, "Stop", commandGroup("", "stop"))
	fresh, err := hconfig.MergeHooks(nil, managed, "Claude")
	if err != nil {
		t.Fatal(err)
	}
	if want := py.NewObject("PreToolUse", []any{ask, bash}, "Stop", []any{commandGroup("", "stop")}); !py.Equal(fresh, want) {
		t.Fatalf("fresh %s", py.Repr(fresh))
	}
	// An existing event: each managed group replaces the one running its command in place, the user's stay.
	userA, userB := commandGroup("^Read$", "user-a"), commandGroup("^Bash$", "user-b")
	current := py.NewObject("PreToolUse", []any{userA, commandGroup("old", "notify"), userB, commandGroup("old", "guard")})
	merged, err := hconfig.MergeHooks(current, managed, "Claude")
	if err != nil {
		t.Fatal(err)
	}
	if want := []any{userA, ask, userB, bash}; !py.Equal(merged.Value("PreToolUse"), want) {
		t.Fatalf("existing %s", py.Repr(merged.Value("PreToolUse")))
	}
	again, err := hconfig.MergeHooks(merged, managed, "Claude")
	if err != nil || !py.Equal(again, merged) {
		t.Fatalf("a second merge changed %s %v", py.Repr(again), err)
	}
}

// matcherGroups is each group of an event in a JSON hook file: its matcher and its commands.
func matcherGroups(t *testing.T, path, event string) [][]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := py.Loads(string(data))
	if err != nil {
		t.Fatal(err)
	}
	var out [][]string
	for _, group := range py.Iter(py.Get(py.Get(loaded, "hooks"), event)) {
		item := []string{py.Text(py.Get(group, "matcher"))}
		for _, hook := range py.Iter(py.Get(group, "hooks")) {
			item = append(item, py.Str(py.Get(hook, "command")))
		}
		out = append(out, item)
	}
	return out
}

func TestTheNotifierAndTheGuardCoexistAcrossClaudeSyncs(t *testing.T) {
	h := newHygiene(t)
	home := h.home
	notify := firstCommand(must(hconfig.NotifyHooks(home)), "PreToolUse")
	guard := must(hconfig.BgGuardCommand(home))
	settings := filepath.Join(home, ".claude/settings.json")
	wantNotification := [][]string{{"permission_prompt", notify}}

	// A fresh settings.json: both PreToolUse groups, the notifier's first.
	syncTwice(t, home, "claude")
	if got := matcherGroups(t, settings, "PreToolUse"); !reflect.DeepEqual(got,
		[][]string{{"^AskUserQuestion$", notify}, {"^Bash$", guard}}) {
		t.Fatalf("fresh PreToolUse %q", got)
	}
	if got := matcherGroups(t, settings, "Notification"); !reflect.DeepEqual(got, wantNotification) {
		t.Fatalf("fresh Notification %q", got)
	}

	// An existing one, synced before the guard or by this sync, with the user's groups around them: every group
	// stays where it is and a repeat sync rewrites nothing.
	for name, before := range map[string][]any{
		"before the guard": {bashLocal(), commandGroup("^AskUserQuestion$", notify)},
		"with the guard": {commandGroup("^AskUserQuestion$", notify), commandGroup("^Bash$", guard),
			bashLocal()},
	} {
		writeJSON(t, settings, py.NewObject("hooks", py.NewObject("PreToolUse", before,
			"Notification", []any{commandGroup("permission_prompt", notify)})))
		syncTwice(t, home, "claude")
		want := [][]string{{"^Bash$", "local-hook"}, {"^AskUserQuestion$", notify}, {"^Bash$", guard}}
		if name == "with the guard" {
			want = [][]string{{"^AskUserQuestion$", notify}, {"^Bash$", guard}, {"^Bash$", "local-hook"}}
		}
		if got := matcherGroups(t, settings, "PreToolUse"); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: PreToolUse %q", name, got)
		}
		if got := matcherGroups(t, settings, "Notification"); !reflect.DeepEqual(got, wantNotification) {
			t.Errorf("%s: Notification %q", name, got)
		}
		synced, _ := os.ReadFile(settings)
		syncTwice(t, home, "claude")
		if again, _ := os.ReadFile(settings); string(again) != string(synced) {
			t.Errorf("%s: a repeat sync rewrote settings.json", name)
		}
	}
}

const fakeLoomux = `#!/bin/sh
cat > "$0.stdin"
printf '%s\n' "$*" >> "$0.log"
printf 'DENY\n'
exit 2
`

// runGuard runs the guard's hook command under sh with payload on stdin and the extra environment, in a process group
// a 10 s deadline kills.
func runGuard(t *testing.T, command, payload string, extra ...string) (int, string, string) {
	t.Helper()
	return runGuardIn(t, []string{"/bin/sh"}, command, payload, extra...)
}

// runGuardIn is runGuard under the shell argv (a shell path, or busybox and its applet), given -c and the command.
func runGuardIn(t *testing.T, shell []string, command, payload string, extra ...string) (int, string, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, shell[0], append(append([]string{}, shell[1:]...), "-c", command)...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.Env = gokit.Env(t, append([]string{"PATH=" + gokit.SystemPath()}, extra...)...)
	cmd.Stdin = strings.NewReader(payload)
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return code, stdout.String(), stderr.String()
}

func TestTheGuardPrefilterSpawnsLoomuxOnlyForABackgroundCallInRexOrHerdr(t *testing.T) {
	home, err := os.MkdirTemp("", "bg-guard-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	if home, err = filepath.EvalSymlinks(home); err != nil || os.Chmod(home, 0o700) != nil {
		t.Fatal(err)
	}
	loomux := filepath.Join(home, hconfig.Loomux)
	executable(t, loomux, fakeLoomux)
	command := must(hconfig.BgGuardCommand(home))
	background := `{"tool_name":"Bash","tool_input":{"command":"make","run_in_background":true}}`
	for _, item := range []struct {
		name, payload string
		env           []string
		spawned       bool
	}{
		{"Rex, background", background, []string{"REX_BLOCK=block:1"}, true},
		{"Herdr, background", background, []string{"HERDR_ENV=1"}, true},
		{"spaced JSON", `{"tool_input": {"command": "make", "run_in_background": true}}`, []string{"REX_BLOCK=b"}, true},
		{"foreground", `{"tool_input":{"command":"make true","run_in_background":false}}`, []string{"REX_BLOCK=b"}, false},
		{"no flag", `{"tool_input":{"command":"make"}}`, []string{"REX_BLOCK=b"}, false},
		{"outside", background, nil, false},
		{"Herdr off", background, []string{"HERDR_ENV=0"}, false},
		{"switched off", background, []string{"REX_BLOCK=b", "LOOMUX_BG_GUARD=0"}, false},
	} {
		os.Remove(loomux + ".log")
		code, stdout, stderr := runGuard(t, command, item.payload, item.env...)
		_, err := os.Stat(loomux + ".log")
		if code != 0 || stderr != "" || (err == nil) != item.spawned || (stdout == "DENY\n") != item.spawned {
			t.Errorf("%s: exit %d stdout %q stderr %q spawned %v", item.name, code, stdout, stderr, err == nil)
		}
		if item.spawned {
			if args, _ := os.ReadFile(loomux + ".log"); string(args) != "--as=bg-guard\n" {
				t.Errorf("%s: argv %q", item.name, args)
			}
			if stdin, _ := os.ReadFile(loomux + ".stdin"); strings.TrimSpace(string(stdin)) != item.payload {
				t.Errorf("%s: stdin %q", item.name, stdin)
			}
		}
	}
	// Without a usable binary: nothing, exit 0.
	// In this order: "missing" removes the binary "not executable" changes (a map would run them in any order).
	for _, step := range []struct {
		name    string
		prepare func() error
	}{
		{"not executable", func() error { return os.Chmod(loomux, 0o600) }},
		{"missing", func() error { return os.Remove(loomux) }},
	} {
		if err := step.prepare(); err != nil {
			t.Fatal(err)
		}
		if code, stdout, stderr := runGuard(t, command, background, "REX_BLOCK=b"); code != 0 || stdout != "" || stderr != "" {
			t.Errorf("%s: %d %q %q", step.name, code, stdout, stderr)
		}
	}
}

func TestTheGuardCommandIsAManagedLoomuxInvocation(t *testing.T) {
	home := "/home/user"
	command := must(hconfig.BgGuardCommand(home))
	if got := hconfig.HookInvocation(command, []string{filepath.Join(home, hconfig.Loomux)}, home); got != "managed" {
		t.Fatalf("%q: %s", command, got)
	}
}

// #370: the guard also judges a foreground call that runs a harness non-interactively, so the prefilter spawns loomux
// for a payload naming a harness as a word (a blank, a JSON-escaped quote or backslash after it), not for a `.claude/`
// path or another word holding the name.
func TestTheGuardPrefilterSpawnsLoomuxForAForegroundCallNamingAHarness(t *testing.T) {
	home, err := os.MkdirTemp("", "bg-guard-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	if home, err = filepath.EvalSymlinks(home); err != nil || os.Chmod(home, 0o700) != nil {
		t.Fatal(err)
	}
	loomux := filepath.Join(home, hconfig.Loomux)
	executable(t, loomux, fakeLoomux)
	command := must(hconfig.BgGuardCommand(home))
	foreground := func(command string) string {
		return `{"transcript_path":"/h/.claude/projects/x.jsonl","cwd":"/w/claude-tools","tool_name":"Bash",` +
			`"tool_input":{"command":"` + command + `","run_in_background":false}}`
	}
	for _, item := range []struct {
		name, payload string
		env           []string
		spawned       bool
	}{
		{"codex exec", foreground("codex exec --sandbox read-only x"), []string{"REX_BLOCK=b"}, true},
		{"claude -p in Herdr", foreground("claude -p x"), []string{"HERDR_ENV=1"}, true},
		{"agy, quoted", foreground(`\"agy\" --print x`), []string{"REX_BLOCK=b"}, true},
		{"pi at the end", foreground("cd /w && pi"), []string{"REX_BLOCK=b"}, true},
		{"codex after a newline", foreground(`make\ncodex\texec x`), []string{"REX_BLOCK=b"}, true},
		{"no harness word", foreground("ls ~/.claude/ /w/claude-tools; pip install x"), []string{"REX_BLOCK=b"}, false},
		// #370 review: single-quoted names, attached redirections, paths and substitutions spawn it too
		{"codex, single-quoted", foreground("'codex' exec x"), []string{"REX_BLOCK=b"}, true},
		{"codex, attached redirection", foreground("codex</dev/null exec x"), []string{"REX_BLOCK=b"}, true},
		{"claude, attached output", foreground("claude>out -p x"), []string{"REX_BLOCK=b"}, true},
		{"codex by path", foreground("/opt/bin/codex exec x"), []string{"REX_BLOCK=b"}, true},
		{"claude in a substitution", foreground("x=$(claude -p y)"), []string{"REX_BLOCK=b"}, true},
		{"pi in a single-quoted sh -c", foreground("sh -c 'pi -p x'"), []string{"REX_BLOCK=b"}, true},
		{"agy after a tab", foreground(`true;	agy -p x`), []string{"REX_BLOCK=b"}, true},
		// ... and a name ending or starting another word spawns nothing (a left boundary, #370 review)
		{"a cwd ending in -api", `{"transcript_path":"/h/.claude/projects/x.jsonl","cwd":"/w/my-api","tool_name":"Bash",` +
			`"tool_input":{"command":"git status","run_in_background":false}}`, []string{"REX_BLOCK=b"}, false},
		{"api, openapi, pypi", foreground("rg api src/ openapi.yaml; pip download --index pypi x"),
			[]string{"REX_BLOCK=b"}, false},
		{"~/.claude without a slash", foreground("ls ~/.claude ~/.pi"), []string{"REX_BLOCK=b"}, false},
		{"a word ending in claude", foreground("npm i typescript-claude x; grep -r myclaude ."),
			[]string{"REX_BLOCK=b"}, false},
		{"codex-review", foreground("codex-review exec x"), []string{"REX_BLOCK=b"}, false},
		// known false negatives, left to the contract: a name the shell assembles (an escape or quotes inside it, an
		// expansion) is no literal word in the payload
		{"miss: an escape inside the name", foreground(`c\\odex exec x`), []string{"REX_BLOCK=b"}, false},
		{"miss: quotes inside the name", foreground("co''dex exec x"), []string{"REX_BLOCK=b"}, false},
		{"miss: an expansion", foreground("$H exec x"), []string{"REX_BLOCK=b"}, false},
		{"outside", foreground("codex exec x"), nil, false},
		{"switched off", foreground("codex exec x"), []string{"REX_BLOCK=b", "LOOMUX_BG_GUARD=0"}, false},
	} {
		os.Remove(loomux + ".log")
		code, stdout, stderr := runGuard(t, command, item.payload, item.env...)
		_, err := os.Stat(loomux + ".log")
		if code != 0 || stderr != "" || (err == nil) != item.spawned || (stdout == "DENY\n") != item.spawned {
			t.Errorf("%s: exit %d stdout %q stderr %q spawned %v", item.name, code, stdout, stderr, err == nil)
		}
	}
}

// The guard's earlier form (#332's, background calls only) is dropped by a sync and the current one added after the
// user's groups (as for a settings.json synced before the guard), never doubled.
func TestASyncReplacesTheBackgroundOnlyGuardForm(t *testing.T) {
	h := newHygiene(t)
	home := h.home
	loomux := filepath.Join(home, hconfig.Loomux)
	earlier := `[ "${LOOMUX_BG_GUARD:-}" != 0 ] && { [ -n "${REX_BLOCK:-}" ] || [ "${HERDR_ENV:-}" = 1 ]; } && ` +
		`[ -f '` + loomux + `' ] && [ -x '` + loomux + `' ] || exit 0; i=$(cat); case $i in ` +
		`*'"run_in_background"'*true*) ;; *) exit 0;; esac; printf '%s\n' "$i" | '` + loomux + `' --as=bg-guard; exit 0`
	notify := firstCommand(must(hconfig.NotifyHooks(home)), "PreToolUse")
	guard := must(hconfig.BgGuardCommand(home))
	if guard == earlier {
		t.Fatal("the guard command did not change")
	}
	settings := filepath.Join(home, ".claude/settings.json")
	writeJSON(t, settings, py.NewObject("hooks", py.NewObject("PreToolUse", []any{
		commandGroup("^AskUserQuestion$", notify), commandGroup("^Bash$", earlier), bashLocal()})))
	syncTwice(t, home, "claude")
	want := [][]string{{"^AskUserQuestion$", notify}, {"^Bash$", "local-hook"}, {"^Bash$", guard}}
	if got := matcherGroups(t, settings, "PreToolUse"); !reflect.DeepEqual(got, want) {
		t.Fatalf("PreToolUse %q", got)
	}
}
