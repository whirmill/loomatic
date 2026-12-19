package app

// test_engram_bootstrap.py: the engram-memory component's skill copies, its Go commands (agent-memory, its pi-memory
// alias and agent-memory-hook, the component's go sync roots, #306) and its idempotent hook merge; a home of an
// earlier sync gets its Python hook lines replaced by exactly one Go line; without the pinned Go the skill and hooks
// still sync and a hook line never runs a missing file. HookCommandTests: the hook command through sh.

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

var engramCommands = []string{"agent-memory", "pi-memory", "agent-memory-hook"}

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
	if !reflect.DeepEqual(roots, [][3]string{
		{"go", "tools/engram/cmd/agent-memory", "~/.local/bin/agent-memory"},
		{"go", "tools/engram/cmd/agent-memory", "~/.local/bin/pi-memory"},
		{"go", "tools/engram/cmd/agent-memory-hook", "~/.local/bin/agent-memory-hook"}}) {
		t.Fatalf("roots %q", roots)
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
	if !reflect.DeepEqual(built, map[string]string{"agent-memory": "./tools/engram/cmd/agent-memory",
		"pi-memory": "./tools/engram/cmd/agent-memory", "agent-memory-hook": "./tools/engram/cmd/agent-memory-hook"}) {
		t.Fatalf("built %q", built)
	}
	for _, name := range engramCommands {
		path := filepath.Join(home, ".local/bin", name)
		if info, err := os.Stat(path); err != nil || string(readFile(t, path)) != "fixture go build\n" ||
			info.Mode().Perm() != 0o755 {
			t.Fatalf("%s: %v", name, err)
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
	if writes, err := engramcfg.Plan(fixtureRepo(t), home, false, false); err != nil || len(writes) != 0 {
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
	hook := filepath.Join(home, ".local/bin/agent-memory-hook")
	for kind, command := range map[string]string{"claude": claude, "codex": codex} {
		if !strings.HasPrefix(command, "[ -f '"+hook+"' ] && [ -x '"+hook+"' ] || { ") ||
			!strings.HasSuffix(command, "; }; '"+hook+"' "+kind) || strings.Contains(command, hconfig.HookPython) ||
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
	if writes, err := engramcfg.Plan(fixtureRepo(t), home, false, false); err != nil || len(writes) != 0 {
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
		"agent-memory, pi-memory, agent-memory-hook not built: ") ||
		!strings.HasSuffix(lines[0], "installer/sync.py install --yes --components engram-memory") {
		t.Fatalf("lines %q\n%s", lines, a.out)
	}
	for _, name := range []string{"agent-memory", "pi-memory"} {
		if string(readFile(t, filepath.Join(home, ".local/bin", name))) != formerEngramLauncher {
			t.Fatalf("%s replaced", name)
		}
	}
	if fileExists(filepath.Join(home, ".local/bin/agent-memory-hook")) {
		t.Fatal("a hook appeared")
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

// test_without_the_pinned_go_a_home_with_the_python_hook_keeps_its_hook_lines_until_go_builds
func TestEngramWithoutThePinnedGoAHomeWithThePythonHookKeepsItsHookLinesUntilGoBuilds(t *testing.T) {
	home := tempHome(t)
	former := filepath.Join(home, engramcfg.FormerHookTarget)
	python := filepath.Join(home, hconfig.HookPython)
	pythonLine := func(kind string) string {
		return hconfig.HookPythonCheck(home, hconfig.HookPythonRefusal(home)) + "; '" + python + "' '" + former + "' " + kind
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
	engramGroup := py.NewObject("SessionStart", []any{py.NewObject("type", "command", "command",
		pythonLine("antigravity"), "timeout", int64(30))})
	writeFile(t, antigravity, dumps(py.NewObject("local", py.NewObject("SessionStart", []any{herdrHook}),
		"loomatic-engram", engramGroup)), 0o644)
	writeFile(t, former, []byte("#!/usr/bin/env python3\n# the former hook\n"), 0o755)
	recordPath := filepath.Join(home, ".local/state/loomatic/installed.json")
	writeFile(t, recordPath, []byte(`{"format": 1, "components": ["engram-memory"]}`), 0o644)
	before := map[string]string{claude: string(readFile(t, claude)), codex: string(readFile(t, codex))}
	sync := func(withGo bool, components ...string) *testApp {
		t.Helper()
		if withGo {
			if _, err := fixture.ProvideFakeGo(home, fixtureRepo(t)); err != nil {
				t.Fatal(err)
			}
		}
		a := newTestApp(t, fixtureRepo(t), home, false, nil)
		if err := a.ApplyInstall(components, true); err != nil {
			t.Fatalf("%v\n%s%s", err, a.out, a.err)
		}
		return a
	}
	a := sync(false, "engram-memory", "antigravity")
	if got := strings.Count(a.out.String(), "engram-memory: its Go commands"); got != 1 {
		t.Fatalf("%d lines\n%s", got, a.out)
	}
	for path, content := range before {
		if string(readFile(t, path)) != content {
			t.Fatalf("%s changed", path)
		}
	}
	hooks := py.Dict(readJSON(t, antigravity))
	if !reflect.DeepEqual(hooks.Value("loomatic-engram"), engramGroup) ||
		!reflect.DeepEqual(hooks.Value("local"), py.NewObject("SessionStart", []any{herdrHook})) {
		t.Fatalf("antigravity hooks %s", dumps(hooks))
	}
	// The skill still syncs; an existing home keeps the component recorded, not as go_skipped.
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
	// A hook file without a line running the Python hook gets the Go line.
	writeFile(t, codex, dumps(py.NewObject("hooks", py.NewObject("SessionStart",
		[]any{py.NewObject("hooks", []any{herdrHook})}))), 0o644)
	sync(false, "engram-memory")
	herdr := py.Str(herdrHook.Value("command"))
	if got := engramHookLines(t, home)["codex:SessionStart"]; !reflect.DeepEqual(got,
		[]string{herdr, engramCommand(t, home, "codex")}) {
		t.Fatalf("codex hooks %q", got)
	}
	if string(readFile(t, claude)) != before[claude] {
		t.Fatal("claude changed")
	}
	// Once the pinned Go builds the hook, the Go lines replace the kept ones.
	sync(true, "engram-memory", "antigravity")
	goClaude := engramCommand(t, home, "claude")
	want := map[string][]string{"claude:SessionStart": {herdr, goClaude}, "claude:PostCompact": {goClaude},
		"codex:SessionStart": {herdr, engramCommand(t, home, "codex")}}
	if got := engramHookLines(t, home); !reflect.DeepEqual(got, want) {
		t.Fatalf("hooks %q", got)
	}
	group0 := py.Dict(py.Iter(py.Get(py.Get(readJSON(t, antigravity), "loomatic-engram"), "SessionStart"))[0])
	if py.Str(group0.Value("command")) != engramCommand(t, home, "antigravity") {
		t.Fatalf("antigravity %q", group0.Value("command"))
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
	writeFile(t, hook, []byte("#!/bin/sh\nprintf 'hook ran on %s\\n' \"$1\"\n"), 0o755)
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
		strings.TrimSpace(stdout) != "hook ran on claude" {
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
	if code, stdout, _ := runHookCommand(t, home, command); code != 0 || strings.TrimSpace(stdout) != "hook ran on antigravity" {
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
		!strings.Contains(missing, "python3 installer/sync.py install --yes --components engram-memory") ||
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
