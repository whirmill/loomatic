package app

// test_antigravity_bootstrap.py: the Antigravity CLI baseline, preservation, hooks, installer and failure regressions,
// hermetic. Its managed-CLI test is in the checks package (the pin reader is that package's).

import (
	"bytes"
	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/antigravitycfg"
	"github.com/whirmill/loomatic/tools/installer/internal/checks"
	"github.com/whirmill/loomatic/tools/installer/internal/contracts"
	"github.com/whirmill/loomatic/tools/installer/internal/harness"
	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/skills"
)

// userStop is a Stop hook of the user's own, in a group of their naming.
var userStop = py.NewObject("Stop", []any{py.NewObject("command", "local-notify", "timeout", int64(5), "type", "command")})

var herdrGroup = py.NewObject("PreInvocation", []any{py.NewObject("command",
	"bash '/fixture/herdr-agent-state.sh' session", "timeout", int64(10), "type", "command")})

func antigravityBaseline(t *testing.T, repo string) *py.Object {
	return py.Dict(readJSON(t, filepath.Join(repo, antigravitycfg.SettingsSource)))
}

func seedAntigravity(t *testing.T, home string) (string, string) {
	settings, hooks := filepath.Join(home, antigravitycfg.Settings), filepath.Join(home, antigravitycfg.Hooks)
	writeFile(t, settings, dumps(py.NewObject("model", "Gemini 3.1 Pro (High)", "colorScheme", "dark",
		"permissions", py.NewObject("deny", []any{"command(sudo)"}))), 0o644)
	writeFile(t, hooks, dumps(py.NewObject("herdr", herdrGroup, antigravitycfg.EngramGroup,
		py.NewObject("SessionStart", []any{}), "mine", userStop)), 0o644)
	return settings, hooks
}

func installAntigravity(t *testing.T, a *testApp, skip bool) {
	t.Helper()
	if err := a.ApplyInstall([]string{"antigravity"}, skip); err != nil {
		t.Fatalf("%v\n%s", err, a.out)
	}
}

func TestDefaultComponentBaselineAndExactWhitelist(t *testing.T) {
	repo := fixtureRepo(t)
	manifestData := loadManifest(t, repo)
	components := py.Dict(manifestData.Value("components"))
	defaults := py.Dict(py.Dict(manifestData.Value("defaults")).Value("components"))
	for _, platform := range []string{"darwin", "linux", "default"} {
		names, _ := py.StringList(defaults.Value(platform))
		if !slices.Contains(names, "antigravity") {
			t.Fatalf("%s: antigravity is not a default", platform)
		}
	}
	if !py.Equal(py.Dict(components.Value("antigravity")).Value("kind"), "sync_antigravity") {
		t.Fatal("kind")
	}
	for _, name := range []string{"antigravity", "pi", "claude", "codex"} {
		if py.Dict(components.Value(name)).Has("installed_marker") {
			t.Fatalf("%s has an installed marker", name)
		}
	}
	baseline := antigravityBaseline(t, repo)
	if !py.Equal(baseline.Value("model"), "Gemini 4 Hydrogen (Medium)") || baseline.Value("useG1Credits") != false ||
		!py.Equal(baseline.Value("queuedMessages"), "send-immediately") {
		t.Fatal(py.Repr(baseline))
	}
	for _, key := range []string{"toolPermission", "agentMode", "gcp", "modelProvider", "customModelsConfig"} {
		if baseline.Has(key) {
			t.Fatalf("permission mode, billing and providers stay user choices: %s", key)
		}
	}
	none := skills.Optional{}
	pairs, err := antigravitycfg.SourceFiles(repo, "/temporary/home", &none)
	if err != nil {
		t.Fatal(err)
	}
	for _, pair := range pairs {
		if info, err := os.Stat(pair.Source); err != nil || !info.Mode().IsRegular() {
			t.Fatalf("%s is no file", pair.Source)
		}
	}
	if pairs[0].Target != "/temporary/home/.gemini/GEMINI.md" {
		t.Fatalf("first target %s", pairs[0].Target)
	}
	got := map[string]bool{}
	for _, pair := range pairs[1:] {
		relative, _ := filepath.Rel("/temporary/home/.gemini/config/skills", pair.Target)
		got[strings.Split(relative, "/")[0]] = true
	}
	selection, err := skills.Load(repo)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"engram-memory": true}
	for _, skill := range selection.Skills {
		want[skill.Name] = true
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("skills %v, want %v", got, want)
	}
	discord := skills.Optional{"discord"}
	withDiscord, err := antigravitycfg.SourceFiles(repo, "/temporary/home", &discord)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(withDiscord, func(pair hconfig.Pair) bool {
		return pair.Target == "/temporary/home/.gemini/config/skills/discord/SKILL.md"
	}) {
		t.Fatal("no discord skill with its component")
	}
}

func mtimes(t *testing.T, root string) map[string]int64 {
	out := map[string]int64{}
	_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Type().IsRegular() {
			info, _ := entry.Info()
			out[path] = info.ModTime().UnixNano()
		}
		return nil
	})
	return out
}

func TestFreshRepeatAndLocalPreservation(t *testing.T) {
	repo := fixtureRepo(t)
	home := tempHome(t)
	settings, hooks := seedAntigravity(t, home)
	writeFile(t, filepath.Join(home, ".gemini/oauth_creds.json"), []byte("{}"), 0o600) // never read or touched
	installAntigravity(t, newTestApp(t, repo, home, false, nil), true)
	rendered, err := contracts.Render("antigravity", filepath.Join(repo, "contracts"), contracts.Defaults)
	if err != nil {
		t.Fatal(err)
	}
	if string(readFile(t, filepath.Join(home, ".gemini/GEMINI.md"))) != rendered {
		t.Fatal("GEMINI.md is not the rendered contract")
	}
	if !bytes.Equal(readFile(t, filepath.Join(home, ".gemini/config/skills/engram-memory/SKILL.md")),
		readFile(t, filepath.Join(repo, "skills/engram-memory/SKILL.md"))) {
		t.Fatal("the engram skill differs")
	}
	// forge-pr-workflow is its SKILL.md alone: forge-task is the git component's Go command (#307).
	if entries, err := os.ReadDir(filepath.Join(home, ".gemini/config/skills/forge-pr-workflow")); err != nil ||
		len(entries) != 1 || entries[0].Name() != "SKILL.md" {
		t.Fatalf("the forge-pr-workflow skill: %v, %v", entries, err)
	}
	want := antigravityBaseline(t, repo).Copy()
	want.Set("colorScheme", "dark")
	want.Set("permissions", py.NewObject("deny", []any{"command(sudo)"}))
	if got := readJSON(t, settings); !py.Equal(got, want) {
		t.Fatal(py.Repr(got))
	}
	groups := py.Dict(readJSON(t, hooks))
	managed, err := antigravitycfg.ManagedHooks(home)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := slices.Sorted(slices.Values(groups.Keys())), slices.Sorted(slices.Values(append([]string{"herdr", "mine"},
		managed.Keys()...))); !reflect.DeepEqual(got, want) {
		t.Fatalf("groups %v", got)
	}
	if !py.Equal(groups.Value("herdr"), herdrGroup) {
		t.Fatal("the herdr group changed")
	}
	if !py.Equal(groups.Value("mine"), userStop) {
		t.Fatal("the user's Stop group changed")
	}
	// The turn-end guard (#557): Stop is a flat list of handlers in agy's shape, with no matcher.
	guard, err := hconfig.AgyStopGuardCommand(home)
	if err != nil {
		t.Fatal(err)
	}
	if stop := groups.Value(antigravitycfg.StopGuardGroup); !py.Equal(stop, py.NewObject("Stop",
		[]any{py.NewObject("type", "command", "command", guard, "timeout", int64(10))})) {
		t.Fatalf("stop guard %s", py.Repr(stop))
	}
	// The Go hook the engram-memory component builds (#306; `loomem hook`, #334), never a Python one; without it (a
	// sync that could not build it) the line naming the explicit install on stderr and as an injected message, exit 0
	// (agy expects JSON on every exit; memory never blocks).
	memoryHook := filepath.Join(home, ".local/bin/loomem")
	missing := "Loomatic: no loomem at " + memoryHook + " (the Go command of the engram-memory component, built " +
		"with the pinned Go): run installer/sync install --yes --components engram-memory from the Loomatic " +
		"checkout"
	reply := py.MustDumps(py.NewObject("injectSteps", []any{py.NewObject("systemMessage",
		py.NewObject("systemMessage", missing))}), py.DumpOptions{})
	command := "[ -f '" + memoryHook + "' ] && [ -x '" + memoryHook + "' ] || { printf '%s\\n' '" + missing + "' >&2; " +
		"printf '%s\\n' '" + reply + "'; exit 0; }; '" + memoryHook + "' hook antigravity"
	engram := py.Dict(groups.Value(antigravitycfg.EngramGroup)).Value("SessionStart")
	if !py.Equal(engram, []any{py.NewObject("type", "command", "timeout", int64(30), "command", command)}) {
		t.Fatalf("engram %s", py.Repr(engram))
	}
	rootOnly := py.Iter(py.Dict(groups.Value(antigravitycfg.RootOnlyGroup)).Value("PreToolUse"))
	raw := py.Str(py.Dict(rootOnly[0]).Value("matcher"))
	if raw != "^(invoke_subagent|define_subagent|manage_subagents|send_message|swarm|post_message|read_board|"+
		"swarm_wait|run_workflow)$" {
		t.Fatalf("matcher %s", raw)
	}
	// However agy applies the matcher: searched unanchored, matched whole, or wrapped in ^...$ or ^(?:...)$.
	appliers := map[string]*regexp.Regexp{"search": regexp.MustCompile(raw), "fullmatch": regexp.MustCompile("^(?:" + raw + ")$"),
		"^...$": regexp.MustCompile("^" + raw + "$"), "^(?:...)$": regexp.MustCompile("^(?:" + raw + ")$")}
	for how, applies := range appliers {
		for _, tool := range []string{"invoke_subagent", "define_subagent", "manage_subagents", "send_message", "swarm",
			"post_message", "read_board", "swarm_wait", "run_workflow"} {
			if !applies.MatchString(tool) {
				t.Fatalf("%s does not deny %s", how, tool)
			}
		}
		for _, tool := range []string{"run_command", "ask_question", "browser_subagent", "view_file", "swarm_worker",
			"mcp__discord__send_message", "mcp_slack_post_message", "read_board_cache"} {
			if applies.MatchString(tool) {
				t.Fatalf("%s denies %s", how, tool)
			}
		}
	}
	hook := py.Str(py.Dict(py.Iter(py.Dict(rootOnly[0]).Value("hooks"))[0]).Value("command"))
	output, err := exec.Command("sh", "-c", hook).Output()
	if err != nil {
		t.Fatal(err)
	}
	if decision, err := py.Loads(string(output)); err != nil || !py.Equal(py.Dict(decision).Value("decision"), "deny") {
		t.Fatalf("%q: %v", output, err)
	}
	if mode(t, settings) != 0o600 || string(readFile(t, filepath.Join(home, ".gemini/oauth_creds.json"))) != "{}" {
		t.Fatal("settings mode or credentials")
	}
	before := mtimes(t, home)
	if writes, err := antigravitycfg.Plan(repo, home, false, nil); err != nil || len(writes) > 0 {
		t.Fatalf("plans %v, %v", writes, err)
	}
	installAntigravity(t, newTestApp(t, repo, home, false, nil), true)
	if !reflect.DeepEqual(before, mtimes(t, home)) {
		t.Fatal("a repeat rewrote a file")
	}
}

func TestAntigravityDryRunAndInvalidJSONWriteNothing(t *testing.T) {
	repo := fixtureRepo(t)
	home := tempHome(t)
	installAntigravity(t, newTestApp(t, repo, home, true, nil), true)
	if fileExists(filepath.Join(home, ".gemini")) {
		t.Fatal("a dry run wrote ~/.gemini")
	}
	hooks := filepath.Join(home, antigravitycfg.Hooks)
	writeFile(t, hooks, []byte("{secret"), 0o644)
	err := newTestApp(t, repo, home, false, nil).ApplyInstall([]string{"antigravity"}, true)
	if !asError(err, new(*bootstrapError)) || !strings.Contains(err.Error(), "contents suppressed") {
		t.Fatalf("got %v", err)
	}
	if fileExists(filepath.Join(home, ".gemini/GEMINI.md")) || string(readFile(t, hooks)) != "{secret" {
		t.Fatal("written before the refusal")
	}
}

func TestRefusesSymlinkedAntigravityTargetsWithoutWrites(t *testing.T) {
	home := tempHome(t)
	elsewhere := filepath.Join(home, "elsewhere")
	for _, directory := range []string{elsewhere, filepath.Join(home, ".gemini")} {
		if err := os.Mkdir(directory, 0o777); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(elsewhere, filepath.Join(home, ".gemini/config")); err != nil {
		t.Fatal(err)
	}
	err := newTestApp(t, fixtureRepo(t), home, false, nil).ApplyInstall([]string{"antigravity"}, true)
	if !asError(err, new(*bootstrapError)) || !strings.Contains(err.Error(), "symlinked Antigravity") {
		t.Fatalf("got %v", err)
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) > 0 || fileExists(filepath.Join(home, ".gemini/GEMINI.md")) {
		t.Fatal("written through the link")
	}
}

func TestComponentSelectsCLIWorktrunkAndToolbeltOnlyWithoutSkip(t *testing.T) {
	for _, skip := range []bool{true, false} {
		home := tempHome(t)
		// The toolbelt's and worktrunk's Go commands (#308), stood in for.
		if _, err := fixture.ProvideFakeGo(home, fixtureRepo(t)); err != nil {
			t.Fatal(err)
		}
		a := newTestApp(t, fixtureRepo(t), home, false, nil)
		// Hermetic: no package manager runs here; the package-list step is stubbed.
		var calls [][]string
		a.stubs = &Stubs{PackageLists: func(_ *App, components []string) error {
			calls = append(calls, slices.Sorted(slices.Values(components)))
			return nil
		}}
		installAntigravity(t, a, skip)
		var want [][]string
		if !skip {
			want = [][]string{{"agent-shell", "antigravity"}}
		}
		if !reflect.DeepEqual(calls, want) {
			t.Fatalf("skip %v: calls %v", skip, calls)
		}
		if got := a.PackageSelection([]string{"antigravity"})["mise"]; !reflect.DeepEqual(got,
			[]string{"http:antigravity-cli", "aqua:max-sixty/worktrunk"}) {
			t.Fatalf("mise %v", got)
		}
		if got := a.ImpliedComponents([]string{"antigravity"}); !reflect.DeepEqual(got, []string{"antigravity", "agent-shell"}) {
			t.Fatalf("implied %v", got)
		}
	}
}

func TestAntigravityRuntimeCheckReadsASyncedHomeAndReportsDrift(t *testing.T) {
	repo := fixtureRepo(t)
	home := tempHome(t)
	_, hooks := seedAntigravity(t, home)
	installAntigravity(t, newTestApp(t, repo, home, false, nil), true)
	installed := py.Dict(readJSON(t, hooks))
	problems := func(value *py.Object) []string {
		t.Helper()
		found, err := checks.HookProblems(home, value)
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	if got := problems(installed); len(got) > 0 {
		t.Fatalf("problems %q", got)
	}
	skillProblems, selected, unmanaged, err := checks.SkillProblems(repo, home)
	if err != nil || len(skillProblems) > 0 || len(unmanaged) > 0 || !slices.Contains(selected, "engram-memory") {
		t.Fatalf("%q %q %q %v", skillProblems, selected, unmanaged, err)
	}
	// Group order has no runtime effect and a sync keeps existing positions: never a problem.
	reordered := py.NewObject()
	keys := installed.Keys()
	for index := len(keys) - 1; index >= 0; index-- {
		reordered.Set(keys[index], installed.Value(keys[index]))
	}
	if got := problems(reordered); len(got) > 0 {
		t.Fatalf("reordered %q", got)
	}
	changed := installed.Copy()
	changed.Set(antigravitycfg.NotifyGroup, py.NewObject("PreToolUse", []any{}))
	if got := problems(changed); !reflect.DeepEqual(got, []string{"hook group " + antigravitycfg.NotifyGroup +
		" differs from the managed one"}) {
		t.Fatalf("changed %q", got)
	}
	missing := py.NewObject()
	for _, key := range keys {
		if key != antigravitycfg.EngramGroup {
			missing.Set(key, installed.Value(key))
		}
	}
	if got := problems(missing); !reflect.DeepEqual(got, []string{"hook group " + antigravitycfg.EngramGroup + " is missing"}) {
		t.Fatalf("missing %q", got)
	}
	managed, _ := antigravitycfg.ManagedHooks(home)
	if !reflect.DeepEqual(managed.Keys(), []string{antigravitycfg.EngramGroup, antigravitycfg.RootOnlyGroup,
		antigravitycfg.NotifyGroup, antigravitycfg.SessionGroup, antigravitycfg.LaneGuardGroup,
		antigravitycfg.StopGuardGroup}) {
		t.Fatalf("managed %v", managed.Keys())
	}
	root := filepath.Join(home, harness.Antigravity.Skills)
	os.Remove(filepath.Join(root, "review/SKILL.md"))
	writeFile(t, filepath.Join(root, "exploration/SKILL.md"), []byte("edited\n"), 0o644)
	if err := os.Mkdir(filepath.Join(root, "mine"), 0o777); err != nil {
		t.Fatal(err)
	}
	skillProblems, _, unmanaged, err = checks.SkillProblems(repo, home)
	sort.Strings(skillProblems)
	if err != nil || !reflect.DeepEqual(skillProblems, []string{".gemini/config/skills/exploration/SKILL.md differs " +
		"from skills/exploration/SKILL.md", ".gemini/config/skills/review/SKILL.md is missing or symlinked"}) ||
		!reflect.DeepEqual(unmanaged, []string{"mine"}) {
		t.Fatalf("%q %q %v", skillProblems, unmanaged, err)
	}
}
