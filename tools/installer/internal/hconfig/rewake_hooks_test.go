package hconfig_test

// Claude Code's asyncRewake hooks (#588, #589): a sync writes them in place of the turn-end guard for a Claude Code at or
// above claudecfg.RewakeFloor, beside the user's own; the shell each one runs becomes `lane rewake --claude`, behind the
// guard's gate, its exit and stderr untouched; the one after a shell call starts it only for a lane start or send.

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/claudecfg"
	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

// installedClaude makes home's Claude Code version's, linked as mise's installs are.
func installedClaude(t *testing.T, home, version string) {
	t.Helper()
	program := filepath.Join(home, ".local/share/mise/installs/aqua-anthropics-claude-code", version, "claude")
	executable(t, program, "#!/bin/sh\n")
	linkedClaude(t, home, program)
}

func linkedClaude(t *testing.T, home, target string) {
	t.Helper()
	link := filepath.Join(home, ".local/bin/claude")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	os.Remove(link)
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func TestAClaudeSyncReplacesTheStopGuardWithTheRewakeHooks(t *testing.T) {
	h := newHygiene(t)
	guard, rewake := must(hconfig.StopGuardCommand(h.home)), must(hconfig.RewakeCommand(h.home))
	after := must(hconfig.RewakeAfterLaneCommand(h.home))
	settings := filepath.Join(h.home, ".claude/settings.json")
	user := func(event string) []any { return []any{commandGroup("", "local-"+event)} }
	statusLine := py.NewObject("type", "command", "command", "local-status")
	writeJSON(t, settings, py.NewObject("statusLine", statusLine, "hooks", py.NewObject(
		"Stop", append(user("Stop"), commandGroup("", guard)), "SessionStart", user("SessionStart"),
		"PostToolUse", user("PostToolUse"))))
	groupsAre := func(step string, want map[string][][]string) {
		t.Helper()
		for event, groups := range want {
			groups = append([][]string{{"", "local-" + event}}, groups...)
			if got := matcherGroups(t, settings, event); !reflect.DeepEqual(got, groups) {
				t.Errorf("%s: %s %q", step, event, got)
			}
		}
		// the user's status line stays, chained after the status line helper (#542, status_line_test.go)
		prefix, suffix := must2(hconfig.ChainedStatusLine(h.home))
		chained := py.NewObject("type", "command", "command", prefix+"local-status"+suffix)
		if got := must(hconfig.ReadSettings(settings)).Value("statusLine"); !py.Equal(got, chained) {
			t.Errorf("%s: statusLine %s", step, py.Repr(got))
		}
	}
	check := func(step string, want map[string][][]string) {
		t.Helper()
		syncTwice(t, h.home, "claude")
		groupsAre(step, want)
	}
	waits := map[string][][]string{"Stop": {{"", rewake}}, "SessionStart": {{"", rewake}}, "PostToolUse": {{"^Bash$", after}}}
	installedClaude(t, h.home, claudecfg.RewakeFloor)
	check("the floor", waits)
	synced, _ := os.ReadFile(settings)
	check("a repeat", waits)
	if again, _ := os.ReadFile(settings); string(again) != string(synced) {
		t.Error("a repeat sync rewrote settings.json")
	}
	// an older Claude Code would run them in the foreground: the guard alone again
	installedClaude(t, h.home, "2.1.357")
	check("below it", map[string][][]string{"Stop": {{"", guard}}, "SessionStart": nil, "PostToolUse": nil})
	installedClaude(t, h.home, "2.2.0")
	check("above it", waits)
	// a loomux without the command would end each hook with exit 2, a usage error that wakes the session
	own := func(step string, want map[string][][]string) { // only a sync of the account's own home asks it
		t.Helper()
		for range 2 {
			if err := newAppOf(t, h.home, h.home, nil).ApplyInstall([]string{"claude"}, true); err != nil {
				t.Fatal(err)
			}
		}
		groupsAre(step, want)
	}
	loomux := filepath.Join(h.home, hconfig.Loomux)
	executable(t, loomux, "#!/bin/sh\nexit 2\n")
	own("an older loomux", map[string][][]string{"Stop": {{"", guard}}, "SessionStart": nil, "PostToolUse": nil})
	executable(t, loomux, "#!/bin/sh\n[ \"$*\" = '--as=lane rewake --claude' ] && [ -z \"${REX_BLOCK:-}${HERDR_ENV:-}\" ]\n")
	t.Setenv("REX_BLOCK", "block:1") // the sync's own pane
	own("a loomux with it", waits)
	for _, command := range []string{rewake, after} { // so that a later sync replaces them
		if got := hconfig.HookInvocation(command, []string{filepath.Join(h.home, hconfig.Loomux)}, h.home); got != "managed" {
			t.Errorf("%q: %q", command, got)
		}
	}
}

// A home with a space in its path: what one sync wrote is still known as managed, and replaced, by the next.
func TestTheGuardAndTheRewakeHooksReplaceEachOtherInAHomeWithASpace(t *testing.T) {
	home := filepath.Join(newHygiene(t).home, "Jane Doe")
	settings := filepath.Join(home, ".claude/settings.json")
	guard, rewake := must(hconfig.StopGuardCommand(home)), must(hconfig.RewakeCommand(home))
	after := must(hconfig.RewakeAfterLaneCommand(home))
	for _, step := range []struct {
		version string
		want    map[string][][]string
	}{
		{"2.1.357", map[string][][]string{"Stop": {{"", guard}}}},
		{"2.1.358", map[string][][]string{"Stop": {{"", rewake}}, "SessionStart": {{"", rewake}}, "PostToolUse": {{"^Bash$", after}}}},
		{"2.1.357", map[string][][]string{"Stop": {{"", guard}}}},
	} {
		installedClaude(t, home, step.version)
		syncTwice(t, home, "claude")
		for _, event := range []string{"Stop", "SessionStart", "PostToolUse"} {
			if got := matcherGroups(t, settings, event); !reflect.DeepEqual(got, step.want[event]) {
				t.Errorf("%s: %s %q", step.version, event, got)
			}
		}
	}
	// another quoted program beside the managed one is the user's edit, however it is spelled
	edited := "'/opt/my tools/log' && '" + filepath.Join(home, hconfig.Loomux) + "' --as=lane rewake --claude"
	if got := hconfig.HookInvocation(edited, []string{filepath.Join(home, hconfig.Loomux)}, home); got != "edited" {
		t.Errorf("%q: %q", edited, got)
	}
}

func TestTheRewakeHooksNeedAClaudeCodeTheyWereTriedOn(t *testing.T) {
	home, repo := newHygiene(t).home, t.TempDir()
	pin := func(text string) {
		path := filepath.Join(repo, "installer/mise.toml")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("[tools]\n"+text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const pinned = `"aqua:anthropics/claude-code" = "2.1.358"`
	bin := filepath.Join(home, "elsewhere/bin")
	environ := func(key string) (string, bool) {
		return map[string]string{"PATH": bin + ":" + gokit.SystemPath(), "REX_BLOCK": "block:1", "SECRET": "x"}[key], true
	}
	check := func(name string, want bool) {
		t.Helper()
		if got, err := claudecfg.Rewakes(repo, home, environ, claudecfg.ProbeRun, false); err != nil || got != want {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
	says := func(body string) { executable(t, filepath.Join(bin, "claude"), "#!/bin/sh\n"+body+"\n") }
	// no ~/.local/bin/claude: what the claude on PATH says, never the pin alone
	pin(pinned)
	check("no claude at all", false)
	for version, want := range map[string]bool{"2.1.358": true, "2.1.357": false, "2.1.1000": true, "2.10.0": true,
		"3.0.0": true, "1.9.999": false, "": false, "v2.1.358": false, "error 2.1.358": false} {
		says(`[ "$*" = --version ] && [ -z "$REX_BLOCK$SECRET" ] && [ "$DISABLE_AUTOUPDATER$CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC" = 11 ] && ` +
			`[ "$DISABLE_TELEMETRY$DISABLE_ERROR_REPORTING" = 11 ] && [ "$HOME" = '` + home + `' ] && echo '` + version + ` (Claude Code)'`)
		check("on PATH "+version, want)
	}
	says("echo '2.1.358 (Claude Code)'; exit 1")
	check("on PATH, failing", false)
	says("echo '2.1.358 (Claude Code)'")
	for text, want := range map[string]bool{pinned: true, `"aqua:anthropics/claude-code" = { version = "2.1.358", os = ["macos"] }`: true,
		`"aqua:anthropics/claude-code" = { version = "2.1.357" }`: false, `"aqua:anthropics/claude-code" = "2.1.357"`: false,
		`"aqua:anthropics/claude-code" = "latest"`: false, "": false} {
		pin(text)
		check("pinned "+text, want)
	}
	pin(pinned)
	for version, want := range map[string]bool{"2.1.357": false, "2.1.359": true} { // what is linked, never the PATH's
		says("echo '" + map[bool]string{true: "2.1.357", false: "2.1.359"}[want] + "'")
		installedClaude(t, home, version)
		check("installed "+version, want)
		native := filepath.Join(home, ".local/share/claude/versions", version) // the native installer's: a file
		executable(t, native, "#!/bin/sh\n")
		linkedClaude(t, home, native)
		check("native "+version, want)
	}
	unnamed := filepath.Join(home, "tools/claude")
	executable(t, unnamed, "#!/bin/sh\n")
	linkedClaude(t, home, unnamed)
	check("a version its path does not name", false)
	linkedClaude(t, home, filepath.Join(home, "gone/2.1.358/claude"))
	check("a broken link", false)
}

func TestAClaudeCodeThatDoesNotAnswerKeepsTheGuard(t *testing.T) {
	home := newHygiene(t).home
	bin := filepath.Join(home, "elsewhere/bin")
	executable(t, filepath.Join(bin, "claude"), "#!/bin/sh\necho '2.1.358 (Claude Code)'\nexec sleep 60\n")
	began := time.Now()
	got, err := claudecfg.Rewakes(fixtureRepo(t), home, func(string) (string, bool) { return bin + ":" + gokit.SystemPath(), true },
		claudecfg.ProbeRun, true)
	if took := time.Since(began); got || err != nil || took > 20*time.Second {
		t.Errorf("%v %v after %v", got, err, took)
	}
}

// wakingLoomux is a loomux whose `lane rewake` has something to tell; its log is what it was run with, and its process.
const wakingLoomux = `#!/bin/sh
cat > "$0.stdin"
printf '%s\n' "$*" > "$0.log"
printf '%s\n' "$$" > "$0.pid"
echo 'an event' >&2
exit 2
`

func TestTheRewakeHookBecomesLaneRewakeOnlyForARootOrACoordinatorLane(t *testing.T) {
	home := newHygiene(t).home
	loomux := filepath.Join(home, hconfig.Loomux)
	lane := `{"tool_name":"Bash","tool_input":{"command":"lane start x --role build"},"tool_response":{"stdout":""}}`
	gates := stopGates(t, home)
	for _, hook := range []struct{ name, command, payload, stdin string }{
		{"at a turn's end", must(hconfig.RewakeCommand(home)), `{"hook_event_name":"Stop"}`, `{"hook_event_name":"Stop"}`},
		{"after a shell call", must(hconfig.RewakeAfterLaneCommand(home)), lane, ""},
	} {
		executable(t, loomux, wakingLoomux)
		shell := filepath.Join(home, "shell.pid")
		for _, item := range gates {
			os.Remove(loomux + ".log")
			code, stdout, stderr := runGuard(t, `echo $$ > '`+shell+`'; `+hook.command, hook.payload, item.env...)
			args, _ := os.ReadFile(loomux + ".log")
			if !item.spawned {
				if code != 0 || stdout+stderr != "" || len(args) > 0 {
					t.Errorf("%s, %s: exit %d %q %q, argv %q", hook.name, item.name, code, stdout, stderr, args)
				}
				continue
			}
			if code != 2 || stdout != "" || stderr != "an event\n" || string(args) != "--as=lane rewake --claude\n" {
				t.Errorf("%s, %s: exit %d %q %q, argv %q", hook.name, item.name, code, stdout, stderr, args)
			}
			if stdin, _ := os.ReadFile(loomux + ".stdin"); string(stdin) != hook.stdin {
				t.Errorf("%s, %s: stdin %q", hook.name, item.name, stdin)
			}
			before, _ := os.ReadFile(shell)
			if after, _ := os.ReadFile(loomux + ".pid"); len(before) == 0 || string(after) != string(before) {
				t.Errorf("%s, %s: the shell %q lives on above loomux %q", hook.name, item.name, before, after)
			}
		}
		os.Remove(loomux)
		if code, stdout, stderr := runGuard(t, hook.command, hook.payload, gates[0].env...); code != 0 || stdout+stderr != "" {
			t.Errorf("%s, no loomux: exit %d %q %q", hook.name, code, stdout, stderr)
		}
	}
}

func TestTheHookAfterAShellCallStartsAWaitOnlyForALaneStartOrSend(t *testing.T) {
	home := newHygiene(t).home
	loomux := filepath.Join(home, hconfig.Loomux)
	executable(t, loomux, wakingLoomux)
	command := must(hconfig.RewakeAfterLaneCommand(home))
	for text, waits := range map[string]bool{
		"lane start x --role build": true, "lane send x --brief --no-wait": true, `cd /w && lane send x \"go\"`: true,
		"~/.local/bin/lane start x": true, "loomux --as=lane start x": true,
		"lane status": false, "lane read x": false, "lane close x": false, "go test ./...": false, "ls lane": false, "": false,
	} {
		os.Remove(loomux + ".log")
		payload := `{"hook_event_name":"PostToolUse","tool_name":"Bash","tool_input":{"command":"` + text + `"},` +
			`"tool_response":{"stdout":"` + strings.Repeat("a line of 100% output\\n", 5000) + `","stderr":""}}`
		code, _, stderr := runGuard(t, command, payload, "REX_BLOCK=block:1")
		args, _ := os.ReadFile(loomux + ".log")
		if (code == 2) != waits || (code != 0) != waits || (stderr != "") != waits || (len(args) > 0) != waits {
			t.Errorf("%q: exit %d %q, argv %q", text, code, stderr, args)
		}
	}
}
