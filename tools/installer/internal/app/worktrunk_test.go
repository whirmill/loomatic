package app

// test_worktrunk_bootstrap.py: the Worktrunk component's shared config, idempotent hook merge beside Engram and
// Herdr, and its pin (installer/mise.toml).

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/engramcfg"
	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/runner"
	"github.com/whirmill/loomatic/tools/installer/internal/worktrunkcfg"
)

var (
	herdrHook         = py.NewObject("type", "command", "command", "bash '/fixture/herdr-agent-state.sh' session", "timeout", int64(10))
	claudeAsyncEvents = []string{"UserPromptSubmit", "Notification", "Stop"}
	claudeSyncEvents  = []string{"SessionEnd", "PermissionRequest", "PreToolUse", "WorktreeCreate", "WorktreeRemove"}
	codexEvents       = []string{"UserPromptSubmit", "PermissionRequest", "Stop", "SessionEnd"}
)

func hookCommands(hooks *py.Object, event string) []string {
	var out []string
	for _, group := range py.Iter(py.GetOr(hooks, event, []any{})) {
		for _, hook := range py.Iter(py.Dict(group).Value("hooks")) {
			out = append(out, py.Str(py.Dict(hook).Value("command")))
		}
	}
	return out
}

func wtHooks(hooks *py.Object, event string) []*py.Object {
	var out []*py.Object
	for _, group := range py.Iter(py.GetOr(hooks, event, []any{})) {
		for _, item := range py.Iter(py.Dict(group).Value("hooks")) {
			hook := py.Dict(item)
			if command := py.Str(hook.Value("command")); command == worktrunkcfg.ClaudeMarker || command == worktrunkcfg.ClaudeHook {
				out = append(out, hook)
			}
		}
	}
	return out
}

func installWorktrunk(t *testing.T, home string, dryRun bool, components ...string) {
	t.Helper()
	// wt-hydrate is a Go command (#308): the pinned Go it builds with, stood in for (a dry run builds nothing).
	if !dryRun {
		if _, err := fixture.ProvideFakeGo(home, fixtureRepo(t)); err != nil {
			t.Fatal(err)
		}
	}
	installComponents(t, newTestApp(t, fixtureRepo(t), home, dryRun, nil), components...)
}

func dumps(value any) []byte { return []byte(py.MustDumps(value, py.DumpOptions{})) }

func seedWorktrunk(t *testing.T, home string) (string, string) {
	claude, codex := filepath.Join(home, ".claude/settings.json"), filepath.Join(home, ".codex/hooks.json")
	writeFile(t, claude, dumps(py.NewObject("theme", "dark", "hooks", py.NewObject(
		"Stop", []any{py.NewObject("hooks", []any{herdrHook})},
		"SessionStart", []any{py.NewObject("hooks", []any{herdrHook})}))), 0o644)
	writeFile(t, codex, dumps(py.NewObject("hooks", py.NewObject("Stop", []any{py.NewObject("hooks", []any{herdrHook})}))), 0o644)
	return claude, codex
}

func TestWorktrunkComponentIsDefaultAndPinSupportsTheClaudeHook(t *testing.T) {
	repo := fixtureRepo(t)
	defaults := py.Dict(py.Dict(loadManifest(t, repo).Value("defaults")).Value("components"))
	for _, platform := range []string{"darwin", "linux", "default"} {
		names, _ := py.StringList(defaults.Value(platform))
		if !slices.Contains(names, "worktrunk") {
			t.Fatalf("%s: worktrunk is not a default", platform)
		}
		for _, owner := range []string{"codex", "claude", "engram-memory"} {
			if slices.Index(names, owner) >= slices.Index(names, "worktrunk") {
				t.Fatalf("%s: %s does not sync before worktrunk", platform, owner)
			}
		}
	}
	tools, err := py.LoadsTOML(string(readFile(t, filepath.Join(repo, "installer/mise.toml"))))
	if err != nil {
		t.Fatal(err)
	}
	if !py.Equal(py.Dict(tools.Value("tools")).Value("aqua:max-sixty/worktrunk"), "0.84.0") {
		t.Fatal("the Worktrunk pin is not 0.84.0")
	}
	if !fileExists(filepath.Join(repo, worktrunkcfg.ConfigSource)) {
		t.Fatal("no config source")
	}
}

func TestSharedConfigTemplate(t *testing.T) {
	config, err := py.LoadsTOML(string(readFile(t, filepath.Join(fixtureRepo(t), worktrunkcfg.ConfigSource))))
	if err != nil {
		t.Fatal(err)
	}
	if !py.Equal(config, py.NewObject("worktree-path", "{{ repo_path }}/../{{ repo }}.{{ branch | sanitize }}")) {
		t.Fatal(py.Repr(config))
	}
}

func snapshotPaths(t *testing.T, paths []string) map[string]string {
	out := map[string]string{}
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		out[path] = string(readFile(t, path)) + "|" + info.ModTime().String()
	}
	return out
}

func TestInstallMergesHooksBesideEngramAndHerdrAndRepeatsCleanly(t *testing.T) {
	repo := fixtureRepo(t)
	home := tempHome(t)
	claude, codex := seedWorktrunk(t, home)
	installWorktrunk(t, home, false, "engram-memory", "worktrunk")
	settings := py.Dict(readJSON(t, claude))
	hooks := py.Dict(settings.Value("hooks"))
	if !py.Equal(settings.Value("theme"), "dark") {
		t.Fatal("the theme was lost")
	}
	for _, event := range append(slices.Clone(claudeAsyncEvents), claudeSyncEvents...) {
		if !hooks.Has(event) {
			t.Fatalf("no %s hooks", event)
		}
	}
	engram, _ := engramcfg.HookCommand(home, "claude")
	for event, want := range map[string][]string{"Stop": {py.Str(herdrHook.Value("command")), worktrunkcfg.ClaudeMarker},
		"SessionStart": {py.Str(herdrHook.Value("command")), engram}, "WorktreeCreate": {worktrunkcfg.ClaudeHook},
		"WorktreeRemove": {worktrunkcfg.ClaudeHook}} {
		if got := hookCommands(hooks, event); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: %q", event, got)
		}
	}
	for _, event := range claudeAsyncEvents {
		entries := wtHooks(hooks, event)
		if len(entries) != 1 || entries[0].Value("async") != true {
			t.Fatalf("%s: %s", event, py.Repr(entries))
		}
	}
	for _, event := range claudeSyncEvents {
		for _, hook := range wtHooks(hooks, event) {
			if hook.Has("async") {
				t.Fatalf("%s is async", event)
			}
		}
	}
	if !py.Equal(py.Dict(py.Iter(hooks.Value("PreToolUse"))[0]).Value("matcher"), "AskUserQuestion") {
		t.Fatal("PreToolUse's matcher")
	}
	codexHooks := py.Dict(py.Dict(readJSON(t, codex)).Value("hooks"))
	for _, event := range codexEvents {
		if !codexHooks.Has(event) {
			t.Fatalf("no Codex %s hooks", event)
		}
	}
	for event, want := range map[string][]string{"Stop": {py.Str(herdrHook.Value("command")), worktrunkcfg.CodexWaiting},
		"UserPromptSubmit": {worktrunkcfg.CodexWorking}, "SessionEnd": {worktrunkcfg.CodexClear}} {
		if got := hookCommands(codexHooks, event); !reflect.DeepEqual(got, want) {
			t.Fatalf("Codex %s: %q", event, got)
		}
	}
	if !bytes.Equal(readFile(t, filepath.Join(home, worktrunkcfg.ConfigTarget)),
		readFile(t, filepath.Join(repo, worktrunkcfg.ConfigSource))) {
		t.Fatal("the config is not the template")
	}
	// wt-hydrate: its go sync root's build (the stand-in go's output), a managed executable file.
	hydrate := filepath.Join(home, ".local/bin/wt-hydrate")
	if !strings.Contains(fixture.FakePinnedGo, "printf 'fixture go build") {
		t.Fatal("the stand-in go writes no build")
	}
	if info, err := os.Lstat(hydrate); err != nil || !info.Mode().IsRegular() ||
		string(readFile(t, hydrate)) != "fixture go build\n" || mode(t, hydrate) != 0o755 {
		t.Fatalf("wt-hydrate is not the go sync root's build: %v", err)
	}
	hydrated := statIdentity(t, hydrate)
	// wt-env (#411): its own go sync root, built the same way.
	wtEnv := filepath.Join(home, ".local/bin/wt-env")
	if info, err := os.Lstat(wtEnv); err != nil || !info.Mode().IsRegular() ||
		string(readFile(t, wtEnv)) != "fixture go build\n" || mode(t, wtEnv) != 0o755 {
		t.Fatalf("wt-env is not the go sync root's build: %v", err)
	}
	envBuilt := statIdentity(t, wtEnv)
	if mode(t, claude) != 0o600 {
		t.Fatalf("settings mode %o", mode(t, claude))
	}
	before := snapshotPaths(t, worktrunkcfg.Paths(home))
	installWorktrunk(t, home, false, "engram-memory", "worktrunk")
	if !reflect.DeepEqual(before, snapshotPaths(t, worktrunkcfg.Paths(home))) {
		t.Fatal("a repeat install rewrote a file")
	}
	if statIdentity(t, hydrate) != hydrated { // the same build: left
		t.Fatal("a repeat install rewrote wt-hydrate")
	}
	if statIdentity(t, wtEnv) != envBuilt {
		t.Fatal("a repeat install rewrote wt-env")
	}
	if writes, err := worktrunkcfg.Plan(repo, home, false); err != nil || len(writes) > 0 {
		t.Fatalf("a repeat plans writes: %v, %v", writes, err)
	}
}

func TestLocalConfigEditIsBackedUpAndReplaced(t *testing.T) {
	repo := fixtureRepo(t)
	home := tempHome(t)
	config := filepath.Join(home, worktrunkcfg.ConfigTarget)
	writeFile(t, config, []byte("worktree-path = \".worktrees/{{ branch }}\"\n"), 0o644)
	installWorktrunk(t, home, false, "worktrunk")
	if !bytes.Equal(readFile(t, config), readFile(t, filepath.Join(repo, worktrunkcfg.ConfigSource))) {
		t.Fatal("the config is not the template")
	}
	backups, _ := filepath.Glob(filepath.Join(home, ".local/state/loomatic/backups/*/.config/worktrunk/config.toml"))
	if len(backups) != 1 || string(readFile(t, backups[0])) != "worktree-path = \".worktrees/{{ branch }}\"\n" {
		t.Fatalf("backups %v", backups)
	}
}

func TestInvalidHooksAndSymlinksFailBeforeWrites(t *testing.T) {
	repo := fixtureRepo(t)
	home := tempHome(t)
	codex := filepath.Join(home, ".codex/hooks.json")
	writeFile(t, codex, []byte(`{"hooks": []}`), 0o644)
	a := newTestApp(t, repo, home, false, nil)
	var failure *runner.BootstrapError
	if err := a.ApplyInstall([]string{"worktrunk"}, true); !asError(err, &failure) {
		t.Fatalf("got %v, want a BootstrapError", err)
	}
	if string(readFile(t, codex)) != `{"hooks": []}` || fileExists(filepath.Join(home, worktrunkcfg.ConfigTarget)) {
		t.Fatal("written before the refusal")
	}
	root := tempHome(t)
	home = filepath.Join(root, "home")
	outside := filepath.Join(root, "outside")
	for _, directory := range []string{home, outside} {
		if err := os.Mkdir(directory, 0o777); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(home, ".config")); err != nil {
		t.Fatal(err)
	}
	if err := newTestApp(t, repo, home, false, nil).ApplyInstall([]string{"worktrunk"}, true); !asError(err, &failure) {
		t.Fatalf("got %v, want a BootstrapError", err)
	}
	if entries, _ := os.ReadDir(outside); len(entries) > 0 {
		t.Fatalf("written through the link: %v", entries)
	}
}

func TestClaudeAsyncSyncSplitAndUpgradeIdempotency(t *testing.T) {
	repo := fixtureRepo(t)
	managed := worktrunkcfg.ManagedHooks("claude")
	if got, want := slices.Sorted(slices.Values(managed.Keys())), slices.Sorted(slices.Values(append(
		slices.Clone(claudeAsyncEvents), claudeSyncEvents...))); !reflect.DeepEqual(got, want) {
		t.Fatalf("managed events %v", got)
	}
	codexManaged := worktrunkcfg.ManagedHooks("codex")
	for _, event := range codexManaged.Keys() {
		for _, hook := range py.Iter(py.Dict(codexManaged.Value(event)).Value("hooks")) {
			if py.Dict(hook).Has("async") {
				t.Fatalf("Codex %s hook must stay synchronous", event)
			}
		}
	}
	home := tempHome(t)
	claude := filepath.Join(home, ".claude/settings.json")
	guard := py.NewObject("matcher", "^Bash$", "hooks", []any{py.NewObject("type", "command", "command", "guard-bash",
		"timeout", int64(15))})
	marker := func() *py.Object {
		return py.NewObject("type", "command", "command", worktrunkcfg.ClaudeMarker)
	}
	group := func(matcher *string, hook *py.Object) *py.Object {
		if matcher == nil {
			return py.NewObject("hooks", []any{hook})
		}
		return py.NewObject("matcher", *matcher, "hooks", []any{hook})
	}
	empty, ask := "", "AskUserQuestion"
	legacy := py.NewObject(
		"UserPromptSubmit", []any{group(nil, marker()), group(nil, marker())},
		"Notification", []any{group(&empty, marker())},
		"PreToolUse", []any{group(&ask, marker()), guard},
		"PermissionRequest", []any{group(&empty, marker())},
		"Stop", []any{py.NewObject("hooks", []any{herdrHook}), group(nil, marker())},
		"SessionEnd", []any{group(&empty, marker())},
		"WorktreeCreate", []any{group(nil, py.NewObject("type", "command", "command", worktrunkcfg.ClaudeHook))},
		"WorktreeRemove", []any{group(nil, py.NewObject("type", "command", "command", worktrunkcfg.ClaudeHook))})
	writeFile(t, claude, dumps(py.NewObject("theme", "dark", "hooks", legacy)), 0o644)
	installWorktrunk(t, home, false, "worktrunk")
	hooks := py.Dict(py.Dict(readJSON(t, claude)).Value("hooks"))
	for _, event := range claudeAsyncEvents {
		if entries := wtHooks(hooks, event); len(entries) != 1 || entries[0].Value("async") != true {
			t.Fatalf("%s: %s", event, py.Repr(entries))
		}
	}
	for _, event := range claudeSyncEvents {
		if entries := wtHooks(hooks, event); len(entries) != 1 || entries[0].Has("async") {
			t.Fatalf("%s: %s", event, py.Repr(entries))
		}
	}
	if !py.Equal(py.Dict(py.Iter(hooks.Value("Notification"))[0]).Value("matcher"), "") ||
		!reflect.DeepEqual(hookCommands(hooks, "Stop"), []string{py.Str(herdrHook.Value("command")), worktrunkcfg.ClaudeMarker}) ||
		!py.Equal(py.Iter(hooks.Value("Stop"))[0], py.NewObject("hooks", []any{herdrHook})) ||
		!py.Equal(py.Iter(hooks.Value("PreToolUse"))[1], guard) {
		t.Fatal(py.Repr(hooks))
	}
	info, _ := os.Stat(claude)
	before := string(readFile(t, claude)) + info.ModTime().String()
	installWorktrunk(t, home, false, "worktrunk")
	info, _ = os.Stat(claude)
	if string(readFile(t, claude))+info.ModTime().String() != before {
		t.Fatal("a repeat rewrote the settings")
	}
	if writes, err := worktrunkcfg.Plan(repo, home, false); err != nil || len(writes) > 0 {
		t.Fatalf("a repeat plans writes: %v, %v", writes, err)
	}
}

func TestWorktrunkDryRunWritesNothing(t *testing.T) {
	home := filepath.Join(tempHome(t), "home")
	installWorktrunk(t, home, true, "worktrunk")
	if fileExists(home) {
		t.Fatal("a dry run created the home")
	}
}

// statIdentity is path's inode and modification time (the Python's (st_ino, st_mtime_ns)).
func statIdentity(t *testing.T, path string) string {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%d|%d", inode(t, path), info.ModTime().UnixNano())
}
