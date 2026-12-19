package app

// test_engram_bootstrap.py: the engram-memory component's skill copies, its Go command (loomem, #334, its former names
// agent-memory, pi-memory and agent-memory-hook linked to it for one release; three Go commands since #306) and its
// idempotent hook merge; a home of an earlier sync gets its Python or agent-memory-hook lines replaced by exactly one
// `loomem hook` line; without the pinned Go the skill and hooks still sync and a hook line never runs a missing file.
// HookCommandTests: the hook command through sh.

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tools/installer/internal/engramcfg"
	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/runner"
)

// engramCommands are the component's command names: loomem, then its former names, links to it (engramLinks).
var engramCommands = []string{"loomem", "agent-memory", "pi-memory", "agent-memory-hook"}

var engramLinks = engramCommands[1:]

const formerEngramLauncher = "#!/bin/sh\n# the former agent-memory launcher (Python)\n"

// installEngram is a configuration-only sync of engram-memory into home; withGo: with the pinned Go (stood in for).
func installEngram(t *testing.T, home string, dryRun, withGo bool) (*testApp, error) {
	t.Helper()
	if withGo && !dryRun {
		if _, err := fixture.ProvideFakeGo(home, fixtureRepo(t)); err != nil {
			t.Fatal(err)
		}
	}
	a := newTestApp(t, fixtureRepo(t), home, dryRun, nil)
	return a, a.ApplyInstall([]string{"engram-memory"}, true)
}

func mustInstallEngram(t *testing.T, home string, withGo bool) *testApp {
	t.Helper()
	a, err := installEngram(t, home, false, withGo)
	if err != nil {
		t.Fatalf("%v\n%s%s", err, a.out, a.err)
	}
	return a
}

func seedEngram(t *testing.T, home string) (string, string) {
	claude, codex := filepath.Join(home, ".claude/settings.json"), filepath.Join(home, ".codex/hooks.json")
	writeFile(t, claude, dumps(py.NewObject("theme", "dark", "hooks", py.NewObject("SessionStart", []any{
		py.NewObject("matcher", "^(startup|resume)$", "hooks", []any{herdrHook})}))), 0o644)
	writeFile(t, codex, dumps(py.NewObject("hooks", py.NewObject("SessionStart",
		[]any{py.NewObject("hooks", []any{herdrHook})}))), 0o644)
	return claude, codex
}

// engramHookLines is file:event -> the commands of every hook in the home's Claude settings and Codex hooks.
func engramHookLines(t *testing.T, home string) map[string][]string {
	found := map[string][]string{}
	for _, entry := range [][2]string{{"claude", ".claude/settings.json"}, {"codex", ".codex/hooks.json"}} {
		path := filepath.Join(home, entry[1])
		if !fileExists(path) {
			continue
		}
		hooks := py.Dict(py.GetOr(py.Dict(readJSON(t, path)), "hooks", py.NewObject()))
		for _, event := range hooks.Keys() {
			found[entry[0]+":"+event] = hookCommands(hooks, event)
		}
	}
	return found
}

func engramCommand(t *testing.T, home, kind string) string {
	t.Helper()
	command, err := engramcfg.HookCommand(home, kind)
	if err != nil {
		t.Fatal(err)
	}
	return command
}

// test_component_is_default_and_declares_its_go_commands
func TestEngramComponentIsDefaultAndDeclaresItsGoCommands(t *testing.T) {
	manifest := loadManifest(t, fixtureRepo(t))
	defaults := py.Dict(py.Dict(manifest.Value("defaults")).Value("components"))
	for _, platform := range []string{"darwin", "linux", "default"} {
		if names, _ := py.StringList(defaults.Value(platform)); !slices.Contains(names, "engram-memory") {
			t.Fatalf("%s: engram-memory is not a default", platform)
		}
	}
	component := py.Dict(py.Dict(manifest.Value("components")).Value("engram-memory"))
	if py.Str(component.Value("kind")) != "sync_engram" {
		t.Fatal(py.Repr(component.Value("kind")))
	}
	var roots [][3]string
	for _, root := range py.Iter(component.Value("sync_roots")) {
		value := py.Dict(root)
		roots = append(roots, [3]string{py.Str(value.Value("type")), py.Str(value.Value("source")),
			py.Str(value.Value("target"))})
	}
	if !reflect.DeepEqual(roots, [][3]string{{"go", "tools/engram/cmd/loomem", "~/.local/bin/loomem"}}) {
		t.Fatalf("roots %q", roots)
	}
	// Its former names are links to loomem, each marked a former name (#334: removed after one release).
	root := py.Dict(py.Iter(component.Value("sync_roots"))[0])
	links, _ := py.StringList(root.Value("links"))
	former, _ := py.StringList(root.Value("former_links"))
	var want []string
	for _, name := range engramLinks {
		want = append(want, "~/.local/bin/"+name)
	}
	if !reflect.DeepEqual(links, want) || !reflect.DeepEqual(former, want) {
		t.Fatalf("links %q, former %q", links, former)
	}
	targets, _ := py.StringList(component.Value("targets"))
	backups, _ := py.StringList(component.Value("backup_targets"))
	for _, name := range engramCommands {
		if !slices.Contains(targets, "~/.local/bin/"+name) || !slices.Contains(backups, "~/.local/bin/"+name) {
			t.Fatalf("%s is not a target", name)
		}
	}
	for _, target := range targets {
		if strings.Contains(target, "share/agent-memory") {
			t.Fatalf("a Python CLI target: %s", target)
		}
	}
	for _, file := range engramcfg.Files {
		if file.Source != engramcfg.SkillSource {
			t.Fatalf("a source other than the skill: %s", file.Source)
		}
	}
}

// test_component_installs_the_pi_skill_and_builds_pi_memory_from_the_one_cli
func TestEngramComponentInstallsThePiSkillAndBuildsPiMemoryFromTheOneCLI(t *testing.T) {
	home := tempHome(t)
	if _, err := fixture.ProvideFakeGo(home, fixtureRepo(t)); err != nil {
		t.Fatal(err)
	}
	a := newTestApp(t, fixtureRepo(t), home, false, nil)
	built := map[string]string{}
	a.Runner.Fake = func(command []string, options runner.Options) (runner.Result, error) {
		if runsGo(t, command, options) {
			if index := slices.Index(command, "-o"); index >= 0 {
				built[filepath.Base(command[index+1])] = command[len(command)-1]
			}
		}
		return runner.Result{Command: command}, nil
	}
	installComponents(t, a, "engram-memory")
	skill := filepath.Join(home, ".pi/agent/skills/engram-memory/SKILL.md")
	if string(readFile(t, skill)) != string(readFile(t, filepath.Join(fixtureRepo(t), engramcfg.SkillSource))) {
		t.Fatal("the Pi skill differs")
	}
	if !reflect.DeepEqual(built, map[string]string{"loomem": "./tools/engram/cmd/loomem"}) {
		t.Fatalf("built %q", built)
	}
	loomem := filepath.Join(home, ".local/bin/loomem")
	if info, err := os.Lstat(loomem); err != nil || !info.Mode().IsRegular() ||
		string(readFile(t, loomem)) != "fixture go build\n" || info.Mode().Perm() != 0o755 {
		t.Fatalf("loomem: %v", err)
	}
	for _, name := range engramLinks {
		if link, err := os.Readlink(filepath.Join(home, ".local/bin", name)); err != nil || link != "loomem" {
			t.Fatalf("%s -> %q %v", name, link, err)
		}
	}
	if fileExists(filepath.Join(home, ".local/share/agent-memory")) {
		t.Fatal("a Python CLI was installed")
	}
}

// test_install_merges_hooks_preserving_others_and_repeats_cleanly
func TestEngramInstallMergesHooksPreservingOthersAndRepeatsCleanly(t *testing.T) {
	home := tempHome(t)
	claude, codex := seedEngram(t, home)
	mustInstallEngram(t, home, true)
	command := engramCommand(t, home, "claude")
	settings := py.Dict(readJSON(t, claude))
	if py.Str(settings.Value("theme")) != "dark" {
		t.Fatal("theme changed")
	}
	hooks := py.Dict(settings.Value("hooks"))
	start := py.Iter(hooks.Value("SessionStart"))
	if !py.Equal(py.Dict(start[0]).Value("hooks"), []any{herdrHook}) || len(start) != 2 ||
		!reflect.DeepEqual(hookCommands(hooks, "SessionStart")[1:], []string{command}) ||
		!reflect.DeepEqual(hookCommands(hooks, "PostCompact"), []string{command}) {
		t.Fatalf("claude hooks %s", py.Repr(hooks))
	}
	codexHooks := py.Dict(py.Dict(readJSON(t, codex)).Value("hooks"))
	if got := hookCommands(codexHooks, "SessionStart"); !reflect.DeepEqual(got,
		[]string{py.Str(herdrHook.Value("command")), engramCommand(t, home, "codex")}) {
		t.Fatalf("codex hooks %q", got)
	}
	for _, file := range engramcfg.Files {
		if info, _ := os.Stat(filepath.Join(home, file.Target)); info.Mode().Perm() != file.Mode {
			t.Fatalf("%s mode %o", file.Target, info.Mode().Perm())
		}
	}
	watched := engramcfg.Paths(home)
	for _, name := range engramCommands {
		watched = append(watched, filepath.Join(home, ".local/bin", name))
	}
	type state struct {
		data  string
		mtime time.Time
	}
	snapshot := func() map[string]state {
		out := map[string]state{}
		for _, path := range watched {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			out[path] = state{string(readFile(t, path)), info.ModTime()}
		}
		return out
	}
	before := snapshot()
	mustInstallEngram(t, home, true)
	if !reflect.DeepEqual(before, snapshot()) {
		t.Fatal("a second sync changed a file")
	}
	if writes, err := engramcfg.Plan(fixtureRepo(t), home, false); err != nil || len(writes) != 0 {
		t.Fatalf("pending %v %v", writes, err)
	}
}

// test_a_fresh_home_gets_the_go_hook_lines
func TestEngramAFreshHomeGetsTheGoHookLines(t *testing.T) {
	home := tempHome(t)
	mustInstallEngram(t, home, true)
	claude, codex := engramCommand(t, home, "claude"), engramCommand(t, home, "codex")
	if got := engramHookLines(t, home); !reflect.DeepEqual(got, map[string][]string{"claude:SessionStart": {claude},
		"claude:PostCompact": {claude}, "codex:SessionStart": {codex}}) {
		t.Fatalf("hooks %q", got)
	}
	hook := filepath.Join(home, ".local/bin/loomem")
	for kind, command := range map[string]string{"claude": claude, "codex": codex} {
		if !strings.HasPrefix(command, "[ -f '"+hook+"' ] && [ -x '"+hook+"' ] || { ") ||
			!strings.HasSuffix(command, "; }; '"+hook+"' hook "+kind) || strings.Contains(command, hconfig.HookPython) ||
			strings.Contains(command, engramcfg.GoHookTarget) ||
			strings.Contains(command, engramcfg.FormerHookTarget) {
			t.Fatalf("%s: %s", kind, command)
		}
	}
	if !isFile(hook) {
		t.Fatal("no hook built")
	}
}

// test_an_earlier_syncs_python_hook_lines_are_replaced_by_exactly_one_go_line
func TestEngramAnEarlierSyncsPythonHookLinesAreReplacedByExactlyOneGoLine(t *testing.T) {
	home := tempHome(t)
	former := filepath.Join(home, engramcfg.FormerHookTarget)
	python := filepath.Join(home, hconfig.HookPython)
	pythonLine := func(kind string) string {
		return hconfig.HookPythonCheck(home, hconfig.HookPythonRefusal(home)) + "; '" + python + "' '" + former + "' " + kind
	}
	bare := func(kind string) string {
		command, err := engramcfg.FormerHookCommand(home, kind)
		if err != nil {
			t.Fatal(err)
		}
		return command
	}
	group := func(command, matcher string) *py.Object {
		hooks := []any{py.NewObject("type", "command", "command", command, "timeout", int64(30))}
		if matcher != "" {
			return py.NewObject("matcher", matcher, "hooks", hooks)
		}
		return py.NewObject("hooks", hooks)
	}
	matcher := "^(startup|resume|clear|compact)$"
	writeFile(t, filepath.Join(home, ".claude/settings.json"), dumps(py.NewObject("hooks", py.NewObject(
		"SessionStart", []any{group(pythonLine("claude"), matcher), py.NewObject("hooks", []any{herdrHook}),
			group(bare("claude"), matcher)},
		"PostCompact", []any{group(pythonLine("claude"), "")}))), 0o644)
	writeFile(t, filepath.Join(home, ".codex/hooks.json"), dumps(py.NewObject("hooks", py.NewObject(
		"SessionStart", []any{group(bare("codex"), ""), group(pythonLine("codex"), "")}))), 0o644)
	// The former Python files stay where they are (docs/cleanup.md); only their lines go.
	writeFile(t, former, []byte("#!/usr/bin/env python3\n# the former hook\n"), 0o755)
	mustInstallEngram(t, home, true)
	claude, codex := engramCommand(t, home, "claude"), engramCommand(t, home, "codex")
	if got := engramHookLines(t, home); !reflect.DeepEqual(got, map[string][]string{
		"claude:SessionStart": {py.Str(herdrHook.Value("command")), claude}, "claude:PostCompact": {claude},
		"codex:SessionStart": {codex}}) {
		t.Fatalf("hooks %q", got)
	}
	if !isFile(former) {
		t.Fatal("the former hook file was removed")
	}
	if writes, err := engramcfg.Plan(fixtureRepo(t), home, false); err != nil || len(writes) != 0 {
		t.Fatalf("a second sync changes %v %v", writes, err)
	}
}

// test_changed_managed_group_is_replaced_not_duplicated
func TestEngramChangedManagedGroupIsReplacedNotDuplicated(t *testing.T) {
	home := tempHome(t)
	stale := py.NewObject("hooks", []any{py.NewObject("type", "command", "command", engramCommand(t, home, "codex"),
		"timeout", int64(5))})
	managed, err := engramcfg.ManagedHooks(home, "codex")
	if err != nil {
		t.Fatal(err)
	}
	merged, err := hconfig.MergeHooks(py.NewObject("SessionStart", []any{py.NewObject("hooks", []any{herdrHook}),
		stale, py.DeepCopy(stale)}), managed, "Codex")
	if err != nil {
		t.Fatal(err)
	}
	groups := py.Iter(merged.Value("SessionStart"))
	if len(groups) != 2 || py.Dict(py.Iter(py.Dict(groups[1]).Value("hooks"))[0]).Value("timeout") != int64(30) {
		t.Fatalf("merged %s", py.Repr(merged))
	}
}

// test_invalid_state_and_symlinks_fail_before_writes
func TestEngramInvalidStateAndSymlinksFailBeforeWrites(t *testing.T) {
	for _, body := range []string{"{broken", `{"hooks": []}`, `{"hooks": {"SessionStart": {}}}`} {
		home := tempHome(t)
		codex := filepath.Join(home, ".codex/hooks.json")
		writeFile(t, codex, []byte(body), 0o644)
		var failure *bootstrapError
		if _, err := installEngram(t, home, false, true); !asError(err, &failure) {
			t.Fatalf("%s: %v", body, err)
		}
		if string(readFile(t, codex)) != body {
			t.Fatal("the hooks file changed")
		}
		for _, name := range engramCommands {
			if fileExists(filepath.Join(home, ".local/bin", name)) {
				t.Fatalf("%s: %s built", body, name)
			}
		}
	}
	raw := tempHome(t)
	home, outside := filepath.Join(raw, "home"), filepath.Join(raw, "outside")
	for _, dir := range []string{filepath.Join(home, ".claude"), outside} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(home, ".claude/skills")); err != nil {
		t.Fatal(err)
	}
	var failure *bootstrapError
	if _, err := installEngram(t, home, false, true); !asError(err, &failure) {
		t.Fatalf("symlinked skills: %v", err)
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Fatal("wrote through the link")
	}
	for _, name := range engramCommands {
		if fileExists(filepath.Join(home, ".local/bin", name)) {
			t.Fatalf("%s built", name)
		}
	}
}

// test_dry_run_writes_nothing
func TestEngramDryRunWritesNothing(t *testing.T) {
	home := filepath.Join(tempHome(t), "home")
	if a, err := installEngram(t, home, true, false); err != nil {
		t.Fatalf("%v\n%s", err, a.out)
	}
	if fileExists(home) {
		t.Fatal("the dry run wrote the home")
	}
}

// test_without_the_pinned_go_the_skill_and_hooks_sync_and_a_former_command_stays
func TestEngramWithoutThePinnedGoTheSkillAndHooksSyncAndAFormerCommandStays(t *testing.T) {
	home := tempHome(t)
	for _, name := range []string{"agent-memory", "pi-memory"} {
		writeFile(t, filepath.Join(home, ".local/bin", name), []byte(formerEngramLauncher), 0o755)
	}
	seedEngram(t, home)
	// A temporary home's pinned Go is under its own mise data directory: none here.
	a := mustInstallEngram(t, home, false)
	var lines []string
	for _, line := range strings.Split(a.out.String(), "\n") {
		if strings.Contains(line, "engram-memory: its Go commands") {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "[bootstrap] Configuration only: engram-memory: its Go commands "+
		"loomem, agent-memory, pi-memory, agent-memory-hook not built: ") ||
		!strings.HasSuffix(lines[0], "installer/sync install --yes --components engram-memory") {
		t.Fatalf("lines %q\n%s", lines, a.out)
	}
	for _, name := range []string{"agent-memory", "pi-memory"} {
		if string(readFile(t, filepath.Join(home, ".local/bin", name))) != formerEngramLauncher {
			t.Fatalf("%s replaced", name)
		}
	}
	for _, name := range []string{"loomem", "agent-memory-hook"} {
		if fileExists(filepath.Join(home, ".local/bin", name)) {
			t.Fatalf("%s appeared", name)
		}
	}
	if string(readFile(t, filepath.Join(home, ".claude/skills/engram-memory/SKILL.md"))) !=
		string(readFile(t, filepath.Join(fixtureRepo(t), engramcfg.SkillSource))) {
		t.Fatal("the skill did not sync")
	}
	claude := engramCommand(t, home, "claude")
	if got := engramHookLines(t, home)["claude:SessionStart"]; !reflect.DeepEqual(got,
		[]string{py.Str(herdrHook.Value("command")), claude}) {
		t.Fatalf("hooks %q", got)
	}
	record := py.Dict(readJSON(t, filepath.Join(home, ".local/state/loomatic/installed.json")))
	recorded, _ := py.StringList(record.Value("components"))
	if !slices.Contains(recorded, "engram-memory") {
		t.Fatalf("not recorded: %q", recorded)
	}
	// A home that did not have the component (no install record naming it) records it as go_skipped.
	if skipped, _ := py.StringList(record.Value("go_skipped")); !slices.Contains(skipped, "engram-memory") {
		t.Fatalf("not go_skipped: %q", skipped)
	}
	code, stdout, stderr := runHookCommand(t, home, claude)
	if code != 2 || stdout != "" || strings.TrimSpace(stderr) != engramcfg.HookMissing(home) {
		t.Fatalf("%d %q %q", code, stdout, stderr)
	}
}

// test_without_the_pinned_go_a_home_with_the_python_hook_keeps_its_hook_lines_until_go_builds, inverted by the #311
// cutover (no Python fallback): without the pinned Go, a home of the Python era (the former hook installed, its lines on
// the recorded interpreter and on a bare python3) gets the Go hook's lines at once, which fail closed naming the
// explicit install until it builds the hook; the former hook file stays (never deleted), local hooks stay.
func TestEngramWithoutThePinnedGoAHomeWithThePythonHookGetsTheGoHookLines(t *testing.T) {
	home := tempHome(t)
	former := filepath.Join(home, engramcfg.FormerHookTarget)
	python := filepath.Join(home, hconfig.HookPython)
	pythonLine := func(kind string) string {
		return "[ -f '" + python + "' ] && [ -x '" + python + "' ] || { exit 2; }; '" + python + "' '" + former + "' " +
			kind
	}
	group := func(command, matcher string) *py.Object {
		hooks := []any{py.NewObject("type", "command", "command", command, "timeout", int64(30))}
		if matcher == "" {
			return py.NewObject("hooks", hooks)
		}
		return py.NewObject("matcher", matcher, "hooks", hooks)
	}
	claude, codex := seedEngram(t, home)
	matcher := "^(startup|resume|clear|compact)$"
	writeFile(t, claude, dumps(py.NewObject("theme", "dark", "hooks", py.NewObject(
		"SessionStart", []any{py.NewObject("hooks", []any{herdrHook}), group(pythonLine("claude"), matcher)},
		"PostCompact", []any{group(pythonLine("claude"), "")}))), 0o644)
	writeFile(t, codex, dumps(py.NewObject("hooks", py.NewObject("SessionStart",
		[]any{group("python3 '"+former+"' codex", "")}))), 0o644)
	antigravity := filepath.Join(home, ".gemini/config/hooks.json")
	writeFile(t, antigravity, dumps(py.NewObject("local", py.NewObject("SessionStart", []any{herdrHook}),
		"loomatic-engram", py.NewObject("SessionStart", []any{py.NewObject("type", "command", "command",
			pythonLine("antigravity"), "timeout", int64(30))}))), 0o644)
	writeFile(t, former, []byte("#!/usr/bin/env python3\n# the former hook\n"), 0o755)
	recordPath := filepath.Join(home, ".local/state/loomatic/installed.json")
	writeFile(t, recordPath, []byte(`{"format": 1, "components": ["engram-memory"]}`), 0o644)
	a := newTestApp(t, fixtureRepo(t), home, false, nil)
	if err := a.ApplyInstall([]string{"engram-memory", "antigravity"}, true); err != nil {
		t.Fatalf("%v\n%s%s", err, a.out, a.err)
	}
	if got := strings.Count(a.out.String(), "engram-memory: its Go commands"); got != 1 {
		t.Fatalf("%d lines\n%s", got, a.out)
	}
	herdr := py.Str(herdrHook.Value("command"))
	goClaude := engramCommand(t, home, "claude")
	want := map[string][]string{"claude:SessionStart": {herdr, goClaude}, "claude:PostCompact": {goClaude},
		"codex:SessionStart": {engramCommand(t, home, "codex")}}
	if got := engramHookLines(t, home); !reflect.DeepEqual(got, want) {
		t.Fatalf("hooks %q", got)
	}
	hooks := py.Dict(readJSON(t, antigravity))
	group0 := py.Dict(py.Iter(py.Get(hooks.Value("loomatic-engram"), "SessionStart"))[0])
	if py.Str(group0.Value("command")) != engramCommand(t, home, "antigravity") ||
		!reflect.DeepEqual(hooks.Value("local"), py.NewObject("SessionStart", []any{herdrHook})) {
		t.Fatalf("antigravity hooks %s", dumps(hooks))
	}
	if data := string(readFile(t, claude)); strings.Contains(data, former) || strings.Contains(data, python) ||
		!strings.Contains(data, `"theme": "dark"`) {
		t.Fatalf("claude settings %s", data)
	}
	// The former hook file stays; the skill syncs; an existing home keeps the component recorded, not as go_skipped.
	if string(readFile(t, former)) != "#!/usr/bin/env python3\n# the former hook\n" {
		t.Fatal("the former hook file changed")
	}
	if string(readFile(t, filepath.Join(home, ".claude/skills/engram-memory/SKILL.md"))) !=
		string(readFile(t, filepath.Join(fixtureRepo(t), engramcfg.SkillSource))) {
		t.Fatal("the skill did not sync")
	}
	record := py.Dict(readJSON(t, recordPath))
	recorded, _ := py.StringList(record.Value("components"))
	skipped, _ := py.StringList(py.GetOr(record, "go_skipped", []any{}))
	if !slices.Contains(recorded, "engram-memory") || slices.Contains(skipped, "engram-memory") {
		t.Fatalf("record %s", dumps(record))
	}
	// Until the hook is built, the Go line fails closed naming the explicit install.
	code, stdout, stderr := runHookCommand(t, home, goClaude)
	if code != 2 || stdout != "" || strings.TrimSpace(stderr) != engramcfg.HookMissing(home) {
		t.Fatalf("%d %q %q", code, stdout, stderr)
	}
}

// test_without_the_pinned_go_python_hook_lines_without_the_python_hook_become_the_go_line
func TestEngramWithoutThePinnedGoPythonHookLinesWithoutThePythonHookBecomeTheGoLine(t *testing.T) {
	home := tempHome(t)
	_, codex := seedEngram(t, home)
	former := filepath.Join(home, engramcfg.FormerHookTarget)
	writeFile(t, codex, dumps(py.NewObject("hooks", py.NewObject("SessionStart", []any{py.NewObject("hooks",
		[]any{py.NewObject("type", "command", "command", "python3 '"+former+"' codex", "timeout", int64(30))})}))), 0o644)
	mustInstallEngram(t, home, false)
	if got := engramHookLines(t, home)["codex:SessionStart"]; !reflect.DeepEqual(got,
		[]string{engramCommand(t, home, "codex")}) {
		t.Fatalf("codex hooks %q", got)
	}
}

// runHookCommand runs a hook command through sh as the harnesses do, `{}` on stdin.
func runHookCommand(t *testing.T, home, command string) (int, string, string) {
	t.Helper()
	cmd := exec.Command("sh", "-c", command)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + home}
	cmd.Stdin = strings.NewReader("{}")
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return cmd.ProcessState.ExitCode(), stdout.String(), stderr.String()
}

func putEngramHook(t *testing.T, home string) string {
	hook := filepath.Join(home, engramcfg.HookTarget)
	writeFile(t, hook, []byte("#!/bin/sh\nprintf 'ran with %s\\n' \"$*\"\n"), 0o755)
	return hook
}

// HookCommandTests::test_the_engram_hook_fails_closed_without_the_installed_hook
func TestTheEngramHookFailsClosedWithoutTheInstalledHook(t *testing.T) {
	home := tempHome(t)
	for _, kind := range []string{"claude", "codex"} {
		command := engramCommand(t, home, kind)
		if strings.Contains(command, hconfig.HookPython) {
			t.Fatal(command)
		}
		code, stdout, stderr := runHookCommand(t, home, command)
		if code != 2 || stdout != "" || strings.TrimSpace(stderr) != engramcfg.HookMissing(home) {
			t.Fatalf("%s: %d %q %q", kind, code, stdout, stderr)
		}
	}
	putEngramHook(t, home)
	if code, stdout, stderr := runHookCommand(t, home, engramCommand(t, home, "claude")); code != 0 ||
		strings.TrimSpace(stdout) != "ran with hook claude" {
		t.Fatalf("%d %q %q", code, stdout, stderr)
	}
}

// HookCommandTests::test_the_antigravity_engram_hook_answers_json_without_the_installed_hook
func TestTheAntigravityEngramHookAnswersJSONWithoutTheInstalledHook(t *testing.T) {
	home := tempHome(t)
	command := engramCommand(t, home, "antigravity")
	code, stdout, stderr := runHookCommand(t, home, command)
	missing := engramcfg.HookMissing(home)
	reply, err := py.Loads(stdout)
	if code != 0 || strings.TrimSpace(stderr) != missing || err != nil || !py.Equal(reply, py.NewObject("injectSteps",
		[]any{py.NewObject("systemMessage", py.NewObject("systemMessage", missing))})) {
		t.Fatalf("%d %q %q", code, stdout, stderr)
	}
	putEngramHook(t, home)
	if code, stdout, _ := runHookCommand(t, home, command); code != 0 ||
		strings.TrimSpace(stdout) != "ran with hook antigravity" {
		t.Fatalf("%d %q", code, stdout)
	}
}

// HookCommandTests::test_a_directory_or_a_file_without_x_at_the_hook_fails_closed
func TestADirectoryOrAFileWithoutXAtTheEngramHookFailsClosed(t *testing.T) {
	home := tempHome(t)
	hook := filepath.Join(home, engramcfg.HookTarget)
	if err := os.MkdirAll(hook, 0o755); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := runHookCommand(t, home, engramCommand(t, home, "claude")); code != 2 ||
		strings.TrimSpace(stderr) != engramcfg.HookMissing(home) {
		t.Fatalf("directory: %d %q", code, stderr)
	}
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	putEngramHook(t, home)
	if err := os.Chmod(hook, 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := runHookCommand(t, home, engramCommand(t, home, "codex")); code != 2 ||
		strings.TrimSpace(stderr) != engramcfg.HookMissing(home) {
		t.Fatalf("no x: %d %q", code, stderr)
	}
}

// HookCommandTests::test_the_fail_closed_line_names_the_explicit_install_of_the_component
func TestTheEngramFailClosedLineNamesTheExplicitInstallOfTheComponent(t *testing.T) {
	home := tempHome(t)
	missing := engramcfg.HookMissing(home)
	if !strings.Contains(missing, filepath.Join(home, engramcfg.HookTarget)) ||
		!strings.Contains(missing, "installer/sync install --yes --components engram-memory") ||
		strings.Contains(missing, "'") {
		t.Fatal(missing)
	}
}

// HookCommandTests::test_a_home_that_cannot_be_quoted_is_refused
func TestAnEngramHomeThatCannotBeQuotedIsRefused(t *testing.T) {
	for _, kind := range []string{"claude", "codex", "antigravity"} {
		if _, err := engramcfg.HookCommand("/tmp/it's", kind); err == nil {
			t.Fatal(kind)
		}
	}
}

// formerGoHookLine is a hook line as the syncs from #306 to #334 wrote it, frozen: the Go agent-memory-hook.
func formerGoHookLine(home, kind string) string {
	hook := filepath.Join(home, ".local/bin/agent-memory-hook")
	missing := "Loomatic: no agent-memory-hook at " + hook + " (a Go command of the engram-memory component, built " +
		"with the pinned Go): run installer/sync install --yes --components engram-memory from the Loomatic checkout"
	answer := "printf '%s\\n' '" + missing + "' >&2; exit 2"
	if kind == "antigravity" {
		answer = "printf '%s\\n' '" + missing + "' >&2; printf '%s\\n' '{\"injectSteps\": [{\"systemMessage\": " +
			"{\"systemMessage\": \"" + missing + "\"}}]}'; exit 0"
	}
	return "[ -f '" + hook + "' ] && [ -x '" + hook + "' ] || { " + answer + "; }; '" + hook + "' " + kind
}

// #334: a home whose hook lines run agent-memory-hook (the Go hook before loomem) gets exactly one `loomem hook
// <harness>` line in each hook file, Antigravity's included, its other hooks kept; FormerHookEntries (what
// installer/sync verify reports) names the files still running agent-memory-hook before the sync, none after.
func TestEngramAgentMemoryHookLinesBecomeExactlyOneLoomemHookLine(t *testing.T) {
	home := tempHome(t)
	claude, codex := seedEngram(t, home)
	group := func(command, matcher string) *py.Object {
		hooks := []any{py.NewObject("type", "command", "command", command, "timeout", int64(30))}
		if matcher == "" {
			return py.NewObject("hooks", hooks)
		}
		return py.NewObject("matcher", matcher, "hooks", hooks)
	}
	matcher := "^(startup|resume|clear|compact)$"
	writeFile(t, claude, dumps(py.NewObject("theme", "dark", "hooks", py.NewObject(
		"SessionStart", []any{py.NewObject("hooks", []any{herdrHook}), group(formerGoHookLine(home, "claude"), matcher)},
		"PostCompact", []any{group(formerGoHookLine(home, "claude"), "")}))), 0o644)
	writeFile(t, codex, dumps(py.NewObject("hooks", py.NewObject("SessionStart",
		[]any{group(formerGoHookLine(home, "codex"), "")}))), 0o644)
	antigravity := filepath.Join(home, ".gemini/config/hooks.json")
	writeFile(t, antigravity, dumps(py.NewObject("local", py.NewObject("SessionStart", []any{herdrHook}),
		"loomatic-engram", py.NewObject("SessionStart", []any{py.NewObject("type", "command", "command",
			formerGoHookLine(home, "antigravity"), "timeout", int64(30))}))), 0o644)
	if got := engramcfg.FormerHookEntries(home); len(got.Unchecked) != 0 ||
		!reflect.DeepEqual(got.Former, []string{"Claude Code", "Codex", "Antigravity"}) {
		t.Fatalf("before: %q", got)
	}
	if _, err := fixture.ProvideFakeGo(home, fixtureRepo(t)); err != nil {
		t.Fatal(err)
	}
	a := newTestApp(t, fixtureRepo(t), home, false, nil)
	if err := a.ApplyInstall([]string{"engram-memory", "antigravity"}, true); err != nil {
		t.Fatalf("%v\n%s%s", err, a.out, a.err)
	}
	loomem := engramCommand(t, home, "claude")
	if got := engramHookLines(t, home); !reflect.DeepEqual(got, map[string][]string{
		"claude:SessionStart": {py.Str(herdrHook.Value("command")), loomem}, "claude:PostCompact": {loomem},
		"codex:SessionStart": {engramCommand(t, home, "codex")}}) {
		t.Fatalf("hooks %q", got)
	}
	hooks := py.Dict(readJSON(t, antigravity))
	if got := py.Iter(py.Get(hooks.Value("loomatic-engram"), "SessionStart")); len(got) != 1 ||
		py.Str(py.Dict(got[0]).Value("command")) != engramCommand(t, home, "antigravity") ||
		!reflect.DeepEqual(hooks.Value("local"), py.NewObject("SessionStart", []any{herdrHook})) {
		t.Fatalf("antigravity hooks %s", dumps(hooks))
	}
	if got := engramcfg.FormerHookEntries(home); len(got.Former)+len(got.Unchecked) != 0 {
		t.Fatalf("after: %q", got)
	}
	if writes, err := engramcfg.Plan(fixtureRepo(t), home, false); err != nil || len(writes) != 0 {
		t.Fatalf("a second sync changes %v %v", writes, err)
	}
}

// seedFormerGoHome lays out a home of the previous release (#306 to #334): agent-memory, pi-memory and
// agent-memory-hook as executable files, and Claude Code, Codex and Antigravity hook lines running agent-memory-hook
// beside a local hook; it returns the three hook files' paths.
func seedFormerGoHome(t *testing.T, home string) []string {
	t.Helper()
	for _, name := range engramLinks {
		writeFile(t, filepath.Join(home, ".local/bin", name), []byte("#!/bin/sh\n# the previous release's "+name+"\n"), 0o755)
	}
	claude, codex := seedEngram(t, home)
	group := func(command, matcher string) *py.Object {
		hooks := []any{py.NewObject("type", "command", "command", command, "timeout", int64(30))}
		if matcher == "" {
			return py.NewObject("hooks", hooks)
		}
		return py.NewObject("matcher", matcher, "hooks", hooks)
	}
	matcher := "^(startup|resume|clear|compact)$"
	writeFile(t, claude, dumps(py.NewObject("theme", "dark", "hooks", py.NewObject(
		"SessionStart", []any{py.NewObject("hooks", []any{herdrHook}), group(formerGoHookLine(home, "claude"), matcher)},
		"PostCompact", []any{group(formerGoHookLine(home, "claude"), "")}))), 0o644)
	writeFile(t, codex, dumps(py.NewObject("hooks", py.NewObject("SessionStart",
		[]any{group(formerGoHookLine(home, "codex"), "")}))), 0o644)
	antigravity := filepath.Join(home, ".gemini/config/hooks.json")
	writeFile(t, antigravity, dumps(py.NewObject("local", py.NewObject("SessionStart", []any{herdrHook}),
		"loomatic-engram", py.NewObject("SessionStart", []any{py.NewObject("type", "command", "command",
			formerGoHookLine(home, "antigravity"), "timeout", int64(30))}))), 0o644)
	// The mode a sync writes them with: a file a sync keeps is then byte for byte the same.
	for _, path := range []string{claude, codex, antigravity} {
		if err := os.Chmod(path, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return []string{claude, codex, antigravity}
}

// #334 (no regression without the pinned Go): on a home of the previous release, a sync that cannot build loomem
// keeps the hook lines running agent-memory-hook, the previous release's working hook, in Claude Code, Codex and
// Antigravity (verify keeps reporting them); the first sync that builds loomem rewrites them to `loomem hook`. A dry
// run with the pinned Go plans that rewrite.
func TestEngramWithoutLoomemAHomeOfThePreviousReleaseKeepsItsAgentMemoryHookLines(t *testing.T) {
	home := tempHome(t)
	files := seedFormerGoHome(t, home)
	for _, kind := range []string{"claude", "codex", "antigravity"} {
		if got, err := engramcfg.FormerGoHookCommand(home, kind); err != nil || got != formerGoHookLine(home, kind) {
			t.Fatalf("%s: FormerGoHookCommand %q is not the frozen line", kind, got)
		}
	}
	former := func() map[string][]string {
		claude, codex := formerGoHookLine(home, "claude"), formerGoHookLine(home, "codex")
		return map[string][]string{"claude:SessionStart": {py.Str(herdrHook.Value("command")), claude},
			"claude:PostCompact": {claude}, "codex:SessionStart": {codex}}
	}
	before := map[string]string{}
	for _, path := range files {
		before[path] = string(readFile(t, path))
	}
	dry, err := installEngram(t, home, true, false)
	if err != nil {
		t.Fatalf("%v\n%s", err, dry.out)
	}
	if !strings.Contains(dry.out.String(), "Syncing managed Engram file "+files[0]) {
		t.Fatalf("the dry run plans no rewrite:\n%s", dry.out)
	}
	a := newTestApp(t, fixtureRepo(t), home, false, nil)
	if err := a.ApplyInstall([]string{"engram-memory", "antigravity"}, true); err != nil {
		t.Fatalf("%v\n%s%s", err, a.out, a.err)
	}
	for _, path := range files[:2] { // Antigravity's file also takes its other managed groups: its Engram group below
		if string(readFile(t, path)) != before[path] {
			t.Fatalf("%s changed without loomem", path)
		}
	}
	if fileExists(filepath.Join(home, ".local/bin/loomem")) {
		t.Fatal("loomem built without the pinned Go")
	}
	if got := engramHookLines(t, home); !reflect.DeepEqual(got, former()) {
		t.Fatalf("hooks %q", got)
	}
	engram := py.Iter(py.Get(py.Dict(readJSON(t, files[2])).Value("loomatic-engram"), "SessionStart"))
	if len(engram) != 1 || py.Str(py.Dict(engram[0]).Value("command")) != formerGoHookLine(home, "antigravity") {
		t.Fatalf("antigravity %s", py.Repr(engram))
	}
	if got := engramcfg.FormerHookEntries(home); !reflect.DeepEqual(got.Former,
		[]string{"Claude Code", "Codex", "Antigravity"}) {
		t.Fatalf("verify's check %+v", got)
	}
	if _, err := fixture.ProvideFakeGo(home, fixtureRepo(t)); err != nil {
		t.Fatal(err)
	}
	a = newTestApp(t, fixtureRepo(t), home, false, nil)
	if err := a.ApplyInstall([]string{"engram-memory", "antigravity"}, true); err != nil {
		t.Fatalf("%v\n%s%s", err, a.out, a.err)
	}
	loomem := engramCommand(t, home, "claude")
	if got := engramHookLines(t, home); !reflect.DeepEqual(got, map[string][]string{
		"claude:SessionStart": {py.Str(herdrHook.Value("command")), loomem}, "claude:PostCompact": {loomem},
		"codex:SessionStart": {engramCommand(t, home, "codex")}}) {
		t.Fatalf("hooks with loomem %q", got)
	}
	if got := engramcfg.FormerHookEntries(home); len(got.Former)+len(got.Unchecked) != 0 {
		t.Fatalf("verify's check with loomem %+v", got)
	}
}

// #334: the engram component builds loomem before it writes its hook lines, so a failed build leaves the hook files
// as they were (no line pointing at a loomem that is not there) and builds or links nothing: on a home of the previous
// release, and on a home without agent-memory-hook, whose lines would otherwise become the loomem ones.
func TestEngramAFailedLoomemBuildLeavesTheHookLinesAsTheyWere(t *testing.T) {
	for _, previous := range []bool{true, false} {
		home := tempHome(t)
		files := []string{filepath.Join(home, ".claude/settings.json"), filepath.Join(home, ".codex/hooks.json")}
		if previous {
			seedFormerGoHome(t, home)
		} else {
			seedEngram(t, home)
		}
		goPath, err := fixture.ProvideFakeGo(home, fixtureRepo(t))
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, goPath, []byte("#!/bin/sh\n[ \"$1\" = mod ] && exit 0\necho 'build failed' >&2\nexit 1\n"), 0o755)
		before := map[string]string{}
		for _, path := range files {
			before[path] = string(readFile(t, path))
		}
		if _, err := installEngram(t, home, false, false); err == nil || !strings.Contains(err.Error(), "go build") {
			t.Fatalf("previous %v: a failed build: %v", previous, err)
		}
		for path, text := range before {
			if string(readFile(t, path)) != text {
				t.Fatalf("previous %v: %s changed", previous, path)
			}
		}
		if fileExists(filepath.Join(home, ".local/bin/loomem")) {
			t.Fatalf("previous %v: loomem installed", previous)
		}
		if link, err := os.Readlink(filepath.Join(home, ".local/bin/agent-memory-hook")); err == nil {
			t.Fatalf("previous %v: agent-memory-hook linked to %s", previous, link)
		}
	}
}
