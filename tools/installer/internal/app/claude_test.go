package app

// test_claude_bootstrap.py: the Claude baseline, preservation, installation and failure regressions, hermetic.

import (
	"bytes"
	"errors"
	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/checks"
	"github.com/whirmill/loomatic/tools/installer/internal/claudecfg"
	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/skills"
)

var (
	leanToolsDeny = []any{"RemoteTrigger", "mcp__claude-code-remote", "ShareOnboardingGuide", "PublishPlugin", "DesignSync",
		"PushNotification", "Monitor"}
	leanToolsOffSkills = []string{"schedule"}
)

func claudeBaseline(t *testing.T, repo string) *py.Object {
	baseline, err := hconfig.ReadSettings(filepath.Join(repo, "dotfiles/claude/.claude/settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	return baseline
}

func installClaude(t *testing.T, home string, dryRun, skip bool) *testApp {
	t.Helper()
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	a := newTestApp(t, fixtureRepo(t), home, dryRun, nil)
	if err := a.ApplyInstall([]string{"claude"}, skip); err != nil {
		t.Fatalf("%v\n%s", err, a.out)
	}
	return a
}

func merged(t *testing.T, current, baseline *py.Object) *py.Object {
	t.Helper()
	result, err := claudecfg.MergeSettings(current, baseline, nil)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestSelectedSkillsListEverySourceFile(t *testing.T) {
	repo := fixtureRepo(t)
	selection, err := skills.Load(repo)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range selection.Every() {
		root := filepath.Join(repo, "skills", name)
		sources := map[string]bool{}
		_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || !entry.Type().IsRegular() || entry.Name() == ".DS_Store" {
				return nil
			}
			relative, _ := filepath.Rel(root, path)
			parts := strings.Split(relative, "/")
			if slices.Contains(parts, "__pycache__") || slices.Contains(parts, "agents") {
				return nil
			}
			sources[relative] = true
			return nil
		})
		for relative := range selection.Sources[name] {
			sources[relative] = true
		}
		if got := set(selection.Files(name)...); !reflect.DeepEqual(got, sources) {
			t.Fatalf("%s: files %v, sources %v", name, got, sources)
		}
	}
}

func TestClaudeNativeContractAndExactWhitelist(t *testing.T) {
	repo := fixtureRepo(t)
	baseline := claudeBaseline(t, repo)
	env := py.Dict(baseline.Value("env"))
	check := func(ok bool, what string) {
		t.Helper()
		if !ok {
			t.Fatal(what)
		}
	}
	check(py.Equal(baseline.Value("model"), "claude-opus-5-5") && py.Equal(baseline.Value("effortLevel"), "high") &&
		!env.Has("CLAUDE_CODE_EFFORT_LEVEL") && py.Equal(baseline.Value("maxEffortLevel"), "high") &&
		py.Equal(baseline.Value("forceLoginMethod"), "claudeai"), "model and effort")
	check(py.Equal(baseline.Value("permissions"), py.NewObject("defaultMode", "bypassPermissions", "allow",
		[]any{"Bash(gh pr merge *)"}, "deny", append([]any{"Agent"}, leanToolsDeny...))), "permissions")
	// Claude Code never switches models by itself (principle 4): no fallback list, no switch on a flagged message,
	// no switch when the provider refuses the model.
	check(py.Equal(baseline.Value("fallbackModel"), []any{}) && baseline.Value("switchModelsOnFlag") == false &&
		baseline.Value("fastMode") == false &&
		baseline.Value("autoMemoryEnabled") == false && baseline.Value("attribution") == false, "billing and memory")
	check(py.Equal(env.Value("ANTHROPIC_API_KEY"), "") && py.Equal(env.Value("ANTHROPIC_AUTH_TOKEN"), "") &&
		py.Equal(env.Value("CLAUDE_CODE_DISABLE_FEEDBACK_SURVEY"), "1") &&
		py.Equal(env.Value("CLAUDE_CODE_DISABLE_EXPLORE_PLAN_AGENTS"), "1") &&
		py.Equal(env.Value("CLAUDE_CODE_DISABLE_REFUSAL_FALLBACK"), "1") &&
		py.Equal(env.Value("CLAUDE_CODE_DISABLE_MODEL_ACCESS_FALLBACK"), "1"), "env")
	check(!baseline.Has("disableBundledSkills"), "disableBundledSkills")
	check(py.Equal(py.Dict(py.Dict(py.Dict(baseline.Value("pluginConfigs")).Value("cc-plugin-agents-md@builtin")).Value("options")).Value(
		"instructionFiles"), "claude-md-and-agents-md"), "agents-md plugin")
	defaults := py.Dict(py.Dict(loadManifest(t, repo).Value("defaults")).Value("components"))
	for _, platform := range []string{"darwin", "linux", "default"} {
		names, _ := py.StringList(defaults.Value(platform))
		check(slices.Contains(names, "claude"), platform)
	}
	none := skills.Optional{}
	pairs, err := claudecfg.SourceFiles(repo, "/temporary/home", &none)
	if err != nil {
		t.Fatal(err)
	}
	targets := map[string]bool{}
	skillNames := map[string]bool{}
	for _, pair := range pairs {
		info, err := os.Stat(pair.Source)
		check(err == nil && info.Mode().IsRegular(), pair.Source)
		check(skills.IsRelativeTo(pair.Target, "/temporary/home/.claude"), pair.Target)
		check(!strings.Contains(pair.Target, "engram") && !strings.Contains(pair.Target, "/agents/"), pair.Target)
		targets[pair.Target] = true
		if relative, err := filepath.Rel("/temporary/home/.claude/skills", pair.Target); err == nil && !strings.HasPrefix(relative, "..") {
			skillNames[strings.Split(relative, "/")[0]] = true
		}
		if strings.Contains(pair.Source, "/skills/") {
			check(skills.IsRelativeTo(pair.Source, filepath.Join(repo, "skills")), pair.Source)
			if strings.HasSuffix(pair.Source, ".md") {
				text := string(readFile(t, pair.Source))
				for _, directive := range []string{"Default Sol/high", "Astra/high", "agent:council", "subagent.skills", "ROUTING.md"} {
					check(!strings.Contains(text, directive), "Non-native Claude routing in "+pair.Source)
				}
			}
		}
	}
	check(len(targets) == len(pairs), "duplicate targets")
	selection, _ := skills.Load(repo)
	want := map[string]bool{}
	for _, skill := range selection.Skills {
		want[skill.Name] = true
	}
	check(reflect.DeepEqual(skillNames, want), "skills")
	check(!fileExists(filepath.Join(repo, "dotfiles/claude/.claude/agents")), "agents directory")
}

func TestDiscordSkillFollowsTheDiscordComponent(t *testing.T) {
	repo := fixtureRepo(t)
	source := readFile(t, filepath.Join(repo, "skills/discord/SKILL.md"))
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	for _, edited := range []bool{false, true} {
		home := tempHome(t)
		skill := filepath.Join(home, ".claude/skills/discord/SKILL.md")
		installClaude(t, home, false, true)
		if fileExists(filepath.Dir(skill)) {
			t.Fatal("discord skill without the discord component")
		}
		if _, err := fixture.ProvideFakeGo(home, repo); err != nil { // the discord component builds its Go command (stood in for)
			t.Fatal(err)
		}
		installComponents(t, newTestApp(t, repo, home, false, nil), "claude", "discord")
		if !bytes.Equal(readFile(t, skill), source) {
			t.Fatal("no discord skill")
		}
		installClaude(t, home, false, true) // installed before: its marker keeps the skill
		if !bytes.Equal(readFile(t, skill), source) {
			t.Fatal("the marker did not keep the skill")
		}
		if edited {
			writeFile(t, skill, append(slices.Clone(source), []byte("local note\n")...), 0o644)
		}
		os.Remove(filepath.Join(home, ".local/state/loomatic/discord.installed"))
		os.Remove(filepath.Join(home, ".local/state/loomatic/installed.json"))
		a := installClaude(t, home, false, true)
		if fileExists(skill) != edited || fileExists(filepath.Join(a.BackupDir, ".claude/skills/discord/SKILL.md")) == edited ||
			!fileExists(filepath.Join(home, ".claude/skills/implementation/SKILL.md")) {
			t.Fatalf("edited %v", edited)
		}
	}
}

func TestClaudeFreshRepeatAndLocalPreservation(t *testing.T) {
	repo := fixtureRepo(t)
	home := tempHome(t)
	root := filepath.Join(home, ".claude")
	claude := filepath.Join(tempHome(t), "2.1.358/claude") // the pinned Claude Code, as an explicit install links it
	writeFile(t, claude, []byte("#!/bin/sh\n"), 0o755)
	if err := os.MkdirAll(filepath.Join(home, ".local/bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(claude, filepath.Join(home, ".local/bin/claude")); err != nil {
		t.Fatal(err)
	}
	custom := py.NewObject("theme", "dark",
		"hooks", py.NewObject("Stop", []any{py.NewObject("hooks", []any{py.NewObject("type", "command", "command", "local-notify")})}),
		"env", py.NewObject("LOCAL_ONLY", "yes", "ANTHROPIC_API_KEY", "opaque-fixture",
			"CLAUDE_CODE_DISABLE_REFUSAL_FALLBACK", "0", "CLAUDE_CODE_DISABLE_MODEL_ACCESS_FALLBACK", "0"),
		"permissions", py.NewObject("defaultMode", "acceptEdits", "allow", []any{"Bash(git status *)"}, "deny", []any{"Read(secret)"}),
		"pluginConfigs", py.NewObject("local@local", py.NewObject("options", py.NewObject("local", true)),
			"cc-plugin-agents-md@builtin", py.NewObject("options", py.NewObject("other", true))),
		"enabledPlugins", py.NewObject("local@local", true), "modelSettings", py.NewObject("local-model",
			py.NewObject("effortLevel", "medium")), "model", "sonnet", "fallbackModel", []any{"haiku"}, "switchModelsOnFlag", true)
	settings := filepath.Join(root, "settings.json")
	writeFile(t, settings, dumps(custom), 0o644)
	protected := map[string]string{".claude.json": "opaque trust fixture", ".claude/.credentials.json": "opaque auth fixture",
		".claude/projects/project/memory/MEMORY.md": "local memory", ".claude/projects/project/session.jsonl": "local session",
		".claude/hooks/herdr-agent-state.sh": "local hook", ".claude/skills/custom/SKILL.md": "local skill",
		".claude/skills/browser-debug/local-note": "local addition", ".claude/agents/custom.md": "local agent",
		".claude/settings.local.json": "local settings"}
	for name, body := range protected {
		writeFile(t, filepath.Join(home, name), []byte(body), 0o644)
	}
	installClaude(t, home, false, true)
	first, err := hconfig.ReadSettings(settings)
	if err != nil {
		t.Fatal(err)
	}
	notify, err := hconfig.NotifyHooks(home)
	if err != nil {
		t.Fatal(err)
	}
	guard, err := hconfig.BgGuardCommand(home)
	if err != nil {
		t.Fatal(err)
	}
	guardGroup := py.NewObject("matcher", "^Bash$", "hooks", []any{py.NewObject("type", "command", "command", guard,
		"timeout", int64(10))})
	rewake, err := hconfig.RewakeCommand(home)
	if err != nil {
		t.Fatal(err)
	}
	after, err := hconfig.RewakeAfterLaneCommand(home)
	if err != nil {
		t.Fatal(err)
	}
	waits := func(command string) []any { // the exact entry: above `lane rewake`'s own 240 min
		return []any{py.NewObject("type", "command", "command", command, "asyncRewake", true, "timeout", int64(14700))}
	}
	rewakeGroup := py.NewObject("hooks", waits(rewake))
	baseline := claudeBaseline(t, repo)
	want := merged(t, custom, baseline).Set("hooks", py.NewObject("Stop",
		append(slices.Clone(py.Iter(py.Dict(custom.Value("hooks")).Value("Stop"))), rewakeGroup),
		"SessionStart", []any{rewakeGroup}, "PostToolUse", []any{py.NewObject("matcher", "^Bash$", "hooks", waits(after))},
		"PreToolUse", []any{notify.Value("PreToolUse"), guardGroup}, "Notification", []any{notify.Value("Notification")}))
	statusLine, err := hconfig.StatusLineCommand(home) // the managed status line helper (#542): no status line of the user's
	if err != nil {
		t.Fatal(err)
	}
	want.Set("statusLine", py.NewObject("type", "command", "command", statusLine))
	if !py.Equal(first, want) {
		t.Fatalf("settings %s", py.Repr(first))
	}
	if !py.Equal(py.Dict(notify.Value("PreToolUse")).Value("matcher"), "^AskUserQuestion$") ||
		!py.Equal(py.Dict(notify.Value("Notification")).Value("matcher"), "permission_prompt") ||
		!strings.Contains(py.Str(py.Dict(py.Iter(py.Dict(notify.Value("PreToolUse")).Value("hooks"))[0]).Value("command")),
			"'"+home+"/.local/bin/loomux' --as=loomux-notify hook claude >/dev/null 2>&1; exit 0") {
		t.Fatal(py.Repr(notify))
	}
	if !strings.Contains(guard, "'"+home+"/.local/bin/loomux' --as=bg-guard; exit 0") {
		t.Fatal(guard)
	}
	permissions := py.Dict(first.Value("permissions"))
	if !py.Equal(permissions.Value("allow"), []any{"Bash(git status *)", "Bash(gh pr merge *)"}) ||
		!py.Equal(permissions.Value("deny"), append([]any{"Read(secret)"}, py.Iter(py.Dict(baseline.Value("permissions")).Value("deny"))...)) {
		t.Fatal(py.Repr(permissions))
	}
	env := py.Dict(first.Value("env"))
	plugins := py.Dict(first.Value("pluginConfigs"))
	// A home that turned the model switches back on gets the baseline's values again.
	if first.Value("switchModelsOnFlag") != false || !py.Equal(env.Value("CLAUDE_CODE_DISABLE_REFUSAL_FALLBACK"), "1") ||
		!py.Equal(env.Value("CLAUDE_CODE_DISABLE_MODEL_ACCESS_FALLBACK"), "1") {
		t.Fatalf("model switches not reset: %s", py.Repr(first))
	}
	if !py.Equal(env.Value("LOCAL_ONLY"), "yes") || !py.Equal(env.Value("ANTHROPIC_API_KEY"), "") ||
		!py.Equal(plugins.Value("local@local"), py.NewObject("options", py.NewObject("local", true))) ||
		py.Dict(py.Dict(plugins.Value("cc-plugin-agents-md@builtin")).Value("options")).Value("other") != true || mode(t, settings) != 0o600 {
		t.Fatal(py.Repr(first))
	}
	targets, _ := claudecfg.Paths(repo, home)
	before := snapshotPaths(t, targets)
	installClaude(t, home, false, true)
	if !reflect.DeepEqual(before, snapshotPaths(t, targets)) {
		t.Fatal("a repeat rewrote a file")
	}
	if writes, err := claudecfg.Plan(repo, home, nil, nil, claudecfg.ProbeNever, false); err != nil || len(writes) > 0 {
		t.Fatalf("plans %v %v", writes, err)
	}
	for name, body := range protected {
		if string(readFile(t, filepath.Join(home, name))) != body {
			t.Fatalf("%s changed", name)
		}
	}
	if fileExists(filepath.Join(root, "skills/browser-debug/SKILL.md")) {
		t.Fatal("browser-debug without its component")
	}
	// The implementation skill is its SKILL.md alone: focused-checks is agent-shell's Go command (#308).
	if entries, err := os.ReadDir(filepath.Join(root, "skills/implementation")); err != nil || len(entries) != 1 ||
		entries[0].Name() != "SKILL.md" {
		t.Fatalf("the implementation skill: %v, %v", entries, err)
	}
	// So is forge-pr-workflow: forge-task is the git component's Go command (#307).
	if entries, err := os.ReadDir(filepath.Join(root, "skills/forge-pr-workflow")); err != nil || len(entries) != 1 ||
		entries[0].Name() != "SKILL.md" {
		t.Fatalf("the forge-pr-workflow skill: %v, %v", entries, err)
	}
	if fileExists(filepath.Join(home, ".pi")) {
		t.Fatal("~/.pi")
	}
	// Under ~/.local the install writes only its record, beside its backups, and the hooks' interpreter link (when
	// a Python 3.11+ is on PATH: the Go installer runs on none).
	var written []string
	backupsRoot := filepath.Join(home, ".local/state/loomatic/backups")
	_ = filepath.WalkDir(filepath.Join(home, ".local"), func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && !skills.IsRelativeTo(path, backupsRoot) {
			relative, _ := filepath.Rel(home, path)
			written = append(written, relative)
		}
		return nil
	})
	// No interpreter link either: the installer records none since the managed CPython retired (#311).
	expected := []string{".local/bin/claude", ".local/state/loomatic/installed.json"}
	slices.Sort(written)
	if !reflect.DeepEqual(written, expected) {
		t.Fatalf("~/.local %v", written)
	}
}

// The Claude plan asks the claude on PATH and home's loomux what they are only in a sync that writes the account's own
// home, once each; a check, a dry run and a sync of another home run neither.
func TestOnlyASyncOfTheAccountsOwnHomeRunsTheProgramsItAsks(t *testing.T) {
	home, bin := tempHome(t), tempHome(t)
	log := filepath.Join(bin, "asked")
	says := func(path, answer string) {
		writeFile(t, path, []byte("#!/bin/sh\necho \"${0##*/} $*\" >> '"+log+"'\n"+answer+"\n"), 0o755)
	}
	says(filepath.Join(bin, "claude"), "echo '2.1.358 (Claude Code)'")
	says(filepath.Join(home, hconfig.Loomux), "exit 0")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	settings := filepath.Join(home, ".claude/settings.json")
	step := func(name string, own, dryRun bool, run func(a *testApp) error, asked string, rewake bool) *testApp {
		t.Helper()
		os.Remove(log)
		a := newTestApp(t, fixtureRepo(t), home, dryRun, nil)
		if a.userHome = filepath.Join(home, "elsewhere"); own {
			a.userHome = home
		}
		if err := run(a); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got, _ := os.ReadFile(log); string(got) != asked {
			t.Errorf("%s: it ran %q, not %q", name, got, asked)
		}
		if got := fileExists(settings) && strings.Contains(string(readFile(t, settings)), "lane rewake --claude"); got != rewake {
			t.Errorf("%s: rewake hooks %v", name, got)
		}
		return a
	}
	check := func(a *testApp) error {
		if problems := a.CustomComponentProblems(CustomKinds["sync_claude"], "claude"); len(problems) > 0 {
			return errors.New(strings.Join(problems, "; "))
		}
		return nil
	}
	install := func(a *testApp) error { return a.ApplyInstall([]string{"claude"}, true) }
	const both = "claude --version\nloomux --as=lane rewake --claude\n"
	step("another home's sync", false, false, install, "", false)
	step("a check", true, false, check, "", false)
	step("a dry run", true, true, install, "", false)
	step("the own home's sync", true, false, install, both, true)
	step("a check with the hooks", true, false, check, "", true)
	if a := step("a dry run with the hooks", true, true, install, "", true); strings.Contains(a.out.String(), settings) {
		t.Errorf("a dry run of a synced home plans its settings again: %s", a.out)
	}
	step("another home's sync with the hooks", false, false, install, "", false) // nobody says that they still work
}

func TestClaudeDryRunAndInvalidSettingsWriteNothing(t *testing.T) {
	home := filepath.Join(tempHome(t), "home")
	installClaude(t, home, true, true)
	if fileExists(home) {
		t.Fatal("a dry run created the home")
	}
	root := filepath.Join(home, ".claude")
	for _, body := range []string{"{broken secret fixture", "[]", `{"permissions":[]}`, `{"permissions":{"allow":[false]}}`,
		`{"env": {"LOCAL": false}}`, `{"pluginConfigs":{"cc-plugin-agents-md@builtin":42}}`, `{"apiKeyHelper":"local-command"}`} {
		writeFile(t, filepath.Join(root, "settings.json"), []byte(body), 0o644)
		a := newTestApp(t, fixtureRepo(t), home, false, nil)
		err := a.ApplyInstall([]string{"claude"}, true)
		if !asError(err, new(*bootstrapError)) || strings.Contains(err.Error(), "secret fixture") {
			t.Fatalf("%q: got %v", body, err)
		}
		if string(readFile(t, filepath.Join(root, "settings.json"))) != body || fileExists(filepath.Join(root, "CLAUDE.md")) ||
			fileExists(filepath.Join(root, "agents")) {
			t.Fatalf("%q: written", body)
		}
	}
}

func TestClaudeRefusesSymlinkTargetsAndAncestorsWithoutWrites(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	for _, relative := range []string{".claude", ".claude/settings.json", ".claude/skills", ".claude/skills/review/SKILL.md"} {
		raw := tempHome(t)
		home, outside := filepath.Join(raw, "home"), filepath.Join(raw, "outside")
		writeFile(t, filepath.Join(outside, "sentinel"), []byte("untouched"), 0o644)
		target := filepath.Join(home, relative)
		os.MkdirAll(filepath.Dir(target), 0o777)
		destination := filepath.Join(outside, "missing")
		if relative == ".claude" || relative == ".claude/skills" {
			destination = outside
		}
		os.Symlink(destination, target)
		if err := newTestApp(t, fixtureRepo(t), home, false, nil).ApplyInstall([]string{"claude"}, true); !asError(err, new(*bootstrapError)) {
			t.Fatalf("%s: got %v", relative, err)
		}
		entries, _ := os.ReadDir(outside)
		if !isLink(target) || len(entries) != 1 || string(readFile(t, filepath.Join(outside, "sentinel"))) != "untouched" {
			t.Fatalf("%s: written through the link", relative)
		}
	}
}

func TestExternalConfigDirIsNotSilentlyIgnored(t *testing.T) {
	raw := tempHome(t)
	t.Setenv("CLAUDE_CONFIG_DIR", raw+"/other")
	home := filepath.Join(raw, "home")
	if err := newTestApp(t, fixtureRepo(t), home, false, nil).ApplyInstall([]string{"claude"}, true); !asError(err, new(*bootstrapError)) {
		t.Fatalf("got %v", err)
	}
	if fileExists(home) {
		t.Fatal("the home was created")
	}
}

func TestManagedSettingsAreNeverAbsentWhileReplaced(t *testing.T) {
	home := tempHome(t)
	settings := filepath.Join(home, ".claude/settings.json")
	writeFile(t, settings, []byte(`{"outputStyle":"local"}`), 0o640)
	os.Chmod(settings, 0o640)
	original := inode(t, settings)
	a := installClaude(t, home, false, true)
	backup := filepath.Join(a.BackupDir, ".claude/settings.json")
	if !py.Equal(py.Dict(readJSON(t, settings)).Value("outputStyle"), "local") || string(readFile(t, backup)) != `{"outputStyle":"local"}` ||
		mode(t, backup) != 0o640 {
		t.Fatal("settings or backup")
	}
	// The backup is a copy and the file is replaced by one rename.
	if inode(t, backup) == original || inode(t, settings) == original {
		t.Fatal("moved or rewritten in place")
	}
}

func TestFailedLaterPhaseKeepsRuntimeAndTheBackups(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	home := tempHome(t)
	root := filepath.Join(home, ".claude")
	writeFile(t, filepath.Join(root, "CLAUDE.md"), []byte("local instructions"), 0o644)
	writeFile(t, filepath.Join(root, "settings.json"), []byte(`{"outputStyle":"local"}`), 0o644)
	writeFile(t, filepath.Join(root, "runtime-state"), []byte("opaque runtime fixture"), 0o644)
	a := newTestApp(t, fixtureRepo(t), home, false, nil)
	a.stubs = &Stubs{Fail: map[string]error{"ensure_local_templates": &os.PathError{Op: "write", Path: home,
		Err: errors.New("injected failure")}}}
	if err := a.ApplyInstall([]string{"claude"}, true); err == nil || !strings.Contains(err.Error(), "injected failure") {
		t.Fatalf("got %v", err)
	}
	if string(readFile(t, filepath.Join(root, "runtime-state"))) != "opaque runtime fixture" || !isDir(a.BackupDir) ||
		string(readFile(t, filepath.Join(a.BackupDir, ".claude/CLAUDE.md"))) != "local instructions" {
		t.Fatal("the failed install removed its backup or the runtime state")
	}
}

func TestClaudeComponentSelectsCLIWorktrunkAndToolbeltOnlyWithoutSkip(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	for _, skip := range []bool{true, false} {
		home := tempHome(t)
		// The toolbelt's and worktrunk's Go commands (#308), stood in for.
		if _, err := fixture.ProvideFakeGo(home, fixtureRepo(t)); err != nil {
			t.Fatal(err)
		}
		a := newTestApp(t, fixtureRepo(t), home, false, nil)
		var calls [][]string
		a.stubs = &Stubs{PackageLists: func(_ *App, components []string) error {
			calls = append(calls, slices.Sorted(slices.Values(components)))
			return nil
		}}
		if err := a.ApplyInstall([]string{"claude"}, skip); err != nil {
			t.Fatal(err)
		}
		var want [][]string
		if !skip {
			want = [][]string{{"agent-shell", "claude"}}
		}
		if !reflect.DeepEqual(calls, want) ||
			!reflect.DeepEqual(a.PackageSelection([]string{"claude"})["mise"], []string{"aqua:anthropics/claude-code", "aqua:max-sixty/worktrunk"}) ||
			!reflect.DeepEqual(a.ImpliedComponents([]string{"claude"}), []string{"claude", "agent-shell"}) {
			t.Fatalf("skip %v: %v", skip, calls)
		}
	}
}

func TestRuntimeCheckRunsOnlyTheClaudeAtTheMiseTomlPin(t *testing.T) {
	repo := fixtureRepo(t)
	tools, _ := py.LoadsTOML(string(readFile(t, filepath.Join(repo, "installer/mise.toml"))))
	pinned := py.Str(py.Dict(tools.Value("tools")).Value("aqua:anthropics/claude-code"))
	retired := py.Dict(py.Dict(loadManifest(t, repo).Value("retired")).Value("dependencies"))
	if !py.Equal(retired.Value("claude-code"), []any{"claude"}) {
		t.Fatal("retired claude-code")
	}
	bin := tempHome(t)
	claude := filepath.Join(bin, "claude")
	for _, item := range [][2]string{{pinned, "claude " + pinned}, {"2.1.340", "is not the pinned " + pinned}} {
		version, expected := item[0], item[1]
		writeFile(t, claude, []byte("#!/bin/sh\n[ \"$1\" = auth ] && echo '{\"loggedIn\": true}' || echo \""+version+" (Claude Code)\"\n"), 0o755)
		found, reason, err := checks.PinnedClaude(checks.Deps{Root: repo, Environ: []string{"PATH=" + bin + ":" + gokit.SystemPath(),
			"HOME=" + bin}})
		if err != nil || (found == claude) != (version == pinned) || (version != pinned && found != "") || !strings.Contains(reason, expected) {
			t.Fatalf("%s: %q %q %v", version, found, reason, err)
		}
	}
}

func TestSyncHookGroupsFollowTheMerge(t *testing.T) {
	home := tempHome(t)
	installClaude(t, home, false, true)
	settings := filepath.Join(home, ".claude/settings.json")
	synced, _ := hconfig.ReadSettings(settings)
	groups := py.Iter(py.Dict(synced.Value("hooks")).Value("PreToolUse"))
	group, rest := py.Dict(groups[0]), groups[1:]
	local := py.NewObject("matcher", "Edit", "hooks", []any{py.NewObject("type", "command", "command", "local-check")})
	withGroups := func(groups ...any) {
		writeFile(t, settings, dumps(synced.Copy().Set("hooks", py.NewObject("PreToolUse", append(groups, rest...)))), 0o644)
		installClaude(t, home, false, true)
	}
	preToolUse := func() any {
		read, _ := hconfig.ReadSettings(settings)
		return py.Dict(read.Value("hooks")).Value("PreToolUse")
	}
	// The managed group's place among local groups is the user's: a sync keeps it.
	withGroups(local, group)
	if !py.Equal(preToolUse(), append([]any{local, group}, rest...)) {
		t.Fatal(py.Repr(preToolUse()))
	}
	hooks := py.Iter(group.Value("hooks"))
	localHook := py.Iter(local.Value("hooks"))[0]
	firstHook := py.Dict(hooks[0]).Copy().Set("timeout", int64(5))
	for _, variant := range [][]any{
		{group.Copy().Set("hooks", append([]any{localHook}, hooks...))},
		{group.Copy().Set("hooks", append(slices.Clone(hooks), localHook))},
		{group.Copy().Set("matcher", "Bash")},
		{group.Copy().Set("hooks", []any{firstHook})},
		{group, group},
	} {
		withGroups(variant...)
		if !py.Equal(preToolUse(), append([]any{group}, rest...)) {
			t.Fatalf("%s -> %s", py.Repr(variant), py.Repr(preToolUse()))
		}
	}
}

func TestSettingsTurnBackgroundUpdatesOff(t *testing.T) {
	baseline := py.Dict(readJSON(t, filepath.Join(fixtureRepo(t), "dotfiles/claude/.claude/settings.json")))
	if !py.Equal(py.Dict(baseline.Value("env")).Value("DISABLE_AUTOUPDATER"), "1") || !py.Equal(baseline.Value("tui"), "fullscreen") ||
		baseline.Has("autoUpdates") {
		t.Fatal(py.Repr(baseline))
	}
}

func TestLeanContextBaseline(t *testing.T) {
	repo := fixtureRepo(t)
	baseline := claudeBaseline(t, repo)
	overrides := py.Dict(baseline.Value("skillOverrides"))
	if baseline.Value("enableWorkflows") != false || overrides.Len() == 0 {
		t.Fatal("workflows or overrides")
	}
	nameOnly, other := map[string]bool{}, map[string]bool{}
	for _, name := range overrides.Keys() {
		value := py.Str(overrides.Value(name))
		if value == "name-only" {
			nameOnly[name] = true
		}
		if value != "user-invocable-only" && value != "name-only" {
			other[name] = true
		}
	}
	if !reflect.DeepEqual(nameOnly, set("keybindings-help")) || !reflect.DeepEqual(other, set(leanToolsOffSkills...)) {
		t.Fatalf("%v %v", nameOnly, other)
	}
	for _, name := range leanToolsOffSkills {
		if !py.Equal(overrides.Value(name), "off") {
			t.Fatal(name)
		}
	}
	// Claude Code 2.1.347 lists its /eval-builder skill to the model (check_claude_runtime.py on 2.1.354).
	if !py.Equal(overrides.Value("eval-builder"), "user-invocable-only") {
		t.Fatalf("eval-builder: %v", overrides.Value("eval-builder"))
	}
	selection, _ := skills.Load(repo)
	for _, name := range selection.Every() {
		if overrides.Has(name) {
			t.Fatalf("a shared skill is hidden from the model: %s", name)
		}
	}
	if overrides.Has("workflow-authoring") {
		t.Fatal("workflow-authoring")
	}
	synced := 0
	for _, name := range overrides.Keys() {
		if plain, ok := strings.CutPrefix(name, "anthropic-skills:"); ok {
			synced++
			if !overrides.Has(plain) {
				t.Fatalf("%s without %s", name, plain)
			}
		}
	}
	if synced == 0 {
		t.Fatal("no synced skill")
	}
	for _, key := range []string{"disableClaudeAiConnectors", "syncClaudeAiSkills", "disableBundledSkills", "includeGitInstructions"} {
		if baseline.Has(key) {
			t.Fatal(key)
		}
	}
	for _, name := range []string{"ENABLE_CLAUDEAI_MCP_SERVERS", "CLAUDE_CODE_ENABLE_CFC", "CLAUDE_CODE_DISABLE_ARTIFACT", "CLAUDE_CODE_SEND_FEEDBACK"} {
		if py.Dict(baseline.Value("env")).Has(name) {
			t.Fatal(name)
		}
	}
	result := py.Dict(merged(t, py.NewObject("skillOverrides", py.NewObject("my-skill", "off", "loop", "on")), baseline).Value("skillOverrides"))
	if !py.Equal(result.Value("my-skill"), "off") || !py.Equal(result.Value("loop"), "user-invocable-only") {
		t.Fatal(py.Repr(result))
	}
}

func TestLeanToolsBaseline(t *testing.T) {
	baseline := claudeBaseline(t, fixtureRepo(t))
	for _, key := range []string{"enableArtifact", "disableArtifact", "feedbackDrafts"} {
		if baseline.Has(key) {
			t.Fatal(key)
		}
	}
	deny, _ := py.StringList(py.Dict(baseline.Value("permissions")).Value("deny"))
	if !py.Equal(py.Strings(deny[1:]), leanToolsDeny) {
		t.Fatalf("deny %v", deny)
	}
	for _, tool := range []string{"ScheduleWakeup", "CronCreate", "CronDelete", "CronList", "SendMessage", "ListAgents", "ReportFindings",
		"NotebookEdit", "McpTaskCheck", "Artifact", "Bash", "Read", "Edit", "Write", "Skill", "ToolSearch", "WebFetch",
		"WebSearch", "TaskStop", "EnterWorktree", "ExitWorktree"} {
		if slices.Contains(deny, tool) {
			t.Fatalf("%s is denied", tool)
		}
	}
	result, _ := py.StringList(py.Dict(merged(t, py.NewObject("permissions", py.NewObject("deny", []any{"PushNotification",
		"Read(secret)"})), baseline).Value("permissions")).Value("deny"))
	if count(result, "PushNotification") != 1 || !slices.Contains(result, "Read(secret)") {
		t.Fatalf("deny %v", result)
	}
	// A home synced before #548 keeps its own entries and gains Monitor, once however often it syncs.
	synced := py.NewObject("permissions", py.NewObject("deny", []any{"Agent", "RemoteTrigger", "Read(secret)"}))
	once := merged(t, synced, baseline)
	upgraded, _ := py.StringList(py.Dict(merged(t, once, baseline).Value("permissions")).Value("deny"))
	if count(upgraded, "Monitor") != 1 || !slices.Contains(upgraded, "Read(secret)") {
		t.Fatalf("deny %v", upgraded)
	}
	// The charts mod, the cloud-session tools and the plugins synced from claude.ai are off (#560). A home synced before
	// that gains all three, keeps its own plugins, and gets the baseline's value back for the easel mod.
	if !py.Equal(baseline.Value("enabledPlugins"), py.NewObject("cc-plugin-easel@builtin", false)) ||
		baseline.Value("syncClaudeAiPlugins") != false {
		t.Fatalf("easel %s, plugin sync %v", py.Repr(baseline.Value("enabledPlugins")), baseline.Value("syncClaudeAiPlugins"))
	}
	for _, plugins := range []*py.Object{
		py.NewObject("local@local", true, "off@local", false),
		py.NewObject("local@local", true, "off@local", false, "cc-plugin-easel@builtin", true),
	} {
		older := py.NewObject("enabledPlugins", plugins, "syncClaudeAiPlugins", true,
			"permissions", py.NewObject("deny", []any{"Agent", "RemoteTrigger", "Read(secret)"}))
		home := merged(t, merged(t, older, baseline), baseline)
		if !py.Equal(home.Value("enabledPlugins"), py.NewObject("local@local", true, "off@local", false,
			"cc-plugin-easel@builtin", false)) || home.Value("syncClaudeAiPlugins") != false {
			t.Fatalf("easel %s, plugin sync %v", py.Repr(home.Value("enabledPlugins")), home.Value("syncClaudeAiPlugins"))
		}
		rules, _ := py.StringList(py.Dict(home.Value("permissions")).Value("deny"))
		if count(rules, "mcp__claude-code-remote") != 1 || !slices.Contains(rules, "Read(secret)") {
			t.Fatalf("deny %v", rules)
		}
	}
	overrides := py.Dict(baseline.Value("skillOverrides"))
	for _, name := range []string{"artifact-design", "artifact-capabilities", "artifact-diagramming", "design", "design-sync"} {
		if overrides.Has(name) {
			t.Fatal(name)
		}
	}
	if !py.Equal(overrides.Value("loop"), "user-invocable-only") {
		t.Fatal("loop")
	}
}

func TestRuntimeSkillProbeReadsTheContextTable(t *testing.T) {
	sample := "## Context Usage\n\n### Memory Files\n\n| Type | Path | Tokens |\n|---|---|---|\n| User | x | 1 |\n\n" +
		"### Skills\n\n| Skill | Source | Tokens |\n|-------|--------|--------|\n" +
		"| loop | Built-in | ~40 |\n| docs | claude.ai sync | ~90 |\n\n### Other\n\n| a | b | c |\n"
	if got := checks.ListedSkills(sample); !reflect.DeepEqual(got, []string{"loop", "docs"}) {
		t.Fatalf("%v", got)
	}
	if got := checks.ListedSkills("## Context Usage\n\n| System prompt | 1.9k | 0.2% |\n"); len(got) > 0 {
		t.Fatalf("%v", got)
	}
}

func TestSyncedSkillsAreCovered(t *testing.T) {
	baseline := claudeBaseline(t, fixtureRepo(t))
	overrides := py.Dict(baseline.Value("skillOverrides"))
	syncedOverrides := py.Dict(merged(t, py.NewObject(), baseline).Value("skillOverrides"))
	for _, name := range []string{"built-in-browser", "chrome-browser", "computer-use", "deep-research"} {
		for _, key := range []string{name, "anthropic-skills:" + name} {
			if !py.Equal(overrides.Value(key), "user-invocable-only") || !py.Equal(syncedOverrides.Value(key), "user-invocable-only") {
				t.Fatal(key)
			}
		}
	}
	config := tempHome(t)
	if got := checks.SyncedSkills(config, "org"); len(got) > 0 {
		t.Fatalf("%v", got)
	}
	bucket := func(name string, manifest any) {
		writeFile(t, filepath.Join(config, "skills/synced", name, "manifest.json"), dumps(manifest), 0o644)
	}
	bucket("org_account", py.NewObject("lastUpdated", int64(1), "skills", []any{py.NewObject("name", "pdf", "description", "x"),
		py.NewObject("name", "new")}))
	bucket("other_account", py.NewObject("skills", []any{py.NewObject("name", "stale")}))
	bucket("broken_account", py.NewObject("skills", "nope"))
	writeFile(t, filepath.Join(config, "skills/synced/unreadable_account/manifest.json"), []byte("{"), 0o644)
	for org, want := range map[string][]string{"org": {"new", "pdf"}, "": {"new", "pdf", "stale"}, "gone": {"new", "pdf", "stale"}} {
		if got := checks.SyncedSkills(config, org); !reflect.DeepEqual(got, want) {
			t.Fatalf("%q: %v", org, got)
		}
	}
	if got := checks.Uncovered(overrides, []string{"deep-research", "pdf"}); len(got) > 0 {
		t.Fatalf("%v", got)
	}
	if got := checks.Uncovered(py.NewObject("new", "on", "anthropic-skills:new", "on", "half", "off"), []string{"half", "new", "other"}); !reflect.DeepEqual(got,
		[]string{"anthropic-skills:half", "anthropic-skills:other"}) {
		t.Fatalf("%v", got)
	}
	var names []string
	for _, name := range overrides.Keys() {
		if plain, ok := strings.CutPrefix(name, "anthropic-skills:"); ok {
			names = append(names, plain)
		}
	}
	slices.Sort(names)
	if got := checks.Uncovered(overrides, names); len(got) > 0 {
		t.Fatalf("%v", got)
	}
}

func TestRuntimeReachabilityProbeReadsTheStream(t *testing.T) {
	table := "## Context Usage\n\n### Skills\n\n| Skill | Source | Tokens |\n|---|---|---|\n| loop | Built-in | ~1 |\n"
	lines := []string{
		py.MustDumps(py.NewObject("type", "system", "subtype", "hook_started"), py.DumpOptions{}),
		py.MustDumps(py.NewObject("type", "system", "subtype", "init", "skills", []any{"loop"}, "slash_commands", []any{"loop", "init"},
			"tools", []any{"Bash", "CronList"}), py.DumpOptions{}),
		py.MustDumps(py.NewObject("type", "assistant", "message", py.NewObject("content", []any{py.NewObject("type", "text", "text", table)})), py.DumpOptions{}),
		py.MustDumps(py.NewObject("type", "result", "subtype", "success"), py.DumpOptions{}), ""}
	text, commands, tools := checks.ReadStream(strings.Join(lines, "\n"))
	if text != table || !reflect.DeepEqual(commands, set("loop", "init")) || !reflect.DeepEqual(tools, set("Bash", "CronList")) {
		t.Fatalf("%q %v %v", text, commands, tools)
	}
	settings := py.NewObject("permissions", py.NewObject("deny", []any{"Agent", "CronList", "Bash(rm *)", "Bash"}))
	if got := checks.OfferedDenied(settings, set("Bash", "CronList", "Read")); !reflect.DeepEqual(got, []string{"CronList", "Bash"}) {
		t.Fatalf("%v", got)
	}
	if got := checks.OfferedDenied(claudeBaseline(t, fixtureRepo(t)), set("Bash", "Read", "ReportFindings")); len(got) > 0 {
		t.Fatalf("%v", got)
	}
	// A server rule covers that server's tools, never a sibling's whose name it starts; a tool rule stays exact (#560).
	for _, c := range []struct {
		deny    []any
		offered []string
		want    []string
	}{
		{[]any{"mcp__srv"}, []string{"mcp__srv__c", "Read", "mcp__srv__a", "mcp__srv__b"}, []string{"mcp__srv__a", "mcp__srv__b", "mcp__srv__c"}},
		{[]any{"mcp__srv"}, []string{"mcp__srv-other__a", "mcp__srv2__a", "mcp__srv_x__a"}, nil},
		{[]any{"mcp__srv__a"}, []string{"mcp__srv__a", "mcp__srv__ab", "mcp__srv__a__b"}, []string{"mcp__srv__a"}},
		{[]any{"mcp__srv__b", "mcp__srv", "mcp__srv", "Bash", "Bash"}, []string{"Bash", "mcp__srv__a", "mcp__srv__b"},
			[]string{"mcp__srv__b", "mcp__srv__a", "Bash"}},
	} {
		rules := py.NewObject("permissions", py.NewObject("deny", c.deny))
		if got := checks.OfferedDenied(rules, set(c.offered...)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("deny %v, offered %v: %v, want %v", c.deny, c.offered, got, c.want)
		}
	}
	if got := checks.OfferedDenied(claudeBaseline(t, fixtureRepo(t)), set("Bash", "mcp__claude-code-remote__list_events")); !reflect.DeepEqual(
		got, []string{"mcp__claude-code-remote__list_events"}) {
		t.Errorf("baseline: %v", got)
	}
	overrides := py.NewObject("loop", "user-invocable-only", "keys", "user-invocable-only", "help", "name-only")
	if got := checks.Unreachable(overrides, []string{"loop", "keys", "help", "new"}, set("loop")); !reflect.DeepEqual(got, []string{"keys"}) {
		t.Fatalf("%v", got)
	}
}

// The settings select Claude Code's own dark theme (owner decision 2026-12-22, replacing #379's custom Merino Dark):
// the baseline reasserts it over a home's custom theme, and no theme file is installed.
func TestClaudeSelectsItsOwnDarkTheme(t *testing.T) {
	home := tempHome(t)
	writeFile(t, filepath.Join(home, ".claude/settings.json"), []byte(`{"theme": "custom:merino-dark"}`), 0o600)
	installClaude(t, home, false, true)
	if got := py.Dict(readJSON(t, filepath.Join(home, ".claude/settings.json"))).Value("theme"); got != "dark" {
		t.Fatalf("settings theme %v", got)
	}
	if _, err := os.Lstat(filepath.Join(home, ".claude/themes")); !os.IsNotExist(err) {
		t.Fatalf("a theme directory was installed: %v", err)
	}
}
