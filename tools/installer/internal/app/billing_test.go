package app

// test_billing_overrides.py: harness billing defaults as overridable defaults (#160). The override wins over the
// baseline, its absence keeps the default, root-only values are reapplied last, a non-billing key is refused, and
// every override is reported in the install log and in doctor. The render_codex_config.py command-line runs are the
// library calls its main makes (codexcfg.Render with dryRun, then codexcfg.BillingNotes).

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/antigravitycfg"
	"github.com/whirmill/loomatic/tools/installer/internal/billing"
	"github.com/whirmill/loomatic/tools/installer/internal/claudecfg"
	"github.com/whirmill/loomatic/tools/installer/internal/codexcfg"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

var (
	claudeDefaults = py.NewObject("maxEffortLevel", "high", "fastMode", false, "forceLoginMethod", "claudeai",
		"fallbackModel", []any{})
	claudeCredentials = []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL",
		"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY"}
)

const claudeOverride = `[claude]
maxEffortLevel = "xhigh"
fastMode = true
forceLoginMethod = "console"
fallbackModel = ["sonnet"]

[claude.env]
ANTHROPIC_API_KEY = false
ANTHROPIC_BASE_URL = true
`

type billingFixture struct {
	repo, home string
}

func newBillingFixture(t *testing.T) *billingFixture {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	home := filepath.Join(tempHome(t), "home")
	os.Mkdir(home, 0o777)
	return &billingFixture{fixtureRepo(t), home}
}

func (f *billingFixture) installClaude(t *testing.T) string {
	t.Helper()
	a := newTestApp(t, f.repo, f.home, false, nil)
	installComponents(t, a, "claude")
	return a.out.String()
}

func (f *billingFixture) billing(t *testing.T, text string) {
	writeFile(t, filepath.Join(f.home, billing.Local), []byte(text), 0o644)
}

func (f *billingFixture) claudeSettings(t *testing.T) *py.Object {
	return py.Dict(readJSON(t, filepath.Join(f.home, ".claude/settings.json")))
}

func (f *billingFixture) agySettings(t *testing.T) *py.Object {
	writes, err := antigravitycfg.Plan(f.repo, f.home, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, write := range writes {
		if write.Path == filepath.Join(f.home, antigravitycfg.Settings) {
			value, err := py.Loads(string(write.Content))
			if err != nil {
				t.Fatal(err)
			}
			return py.Dict(value)
		}
	}
	t.Fatal("no Antigravity settings write")
	return nil
}

func pick(settings *py.Object, keys []string) *py.Object {
	out := py.NewObject()
	for _, key := range keys {
		out.Set(key, settings.Value(key))
	}
	return out
}

func TestWithoutAnOverrideTheClaudeAndAntigravityDefaultsStay(t *testing.T) {
	f := newBillingFixture(t)
	log := f.installClaude(t)
	settings := f.claudeSettings(t)
	if !py.Equal(pick(settings, claudeDefaults.Keys()), claudeDefaults) {
		t.Fatal(py.Repr(settings))
	}
	env := py.Dict(settings.Value("env"))
	for _, name := range claudeCredentials {
		if !py.Equal(env.Value(name), "") {
			t.Fatalf("%s is not blanked", name)
		}
	}
	if strings.Contains(log, "billing:") || f.agySettings(t).Value("useG1Credits") != false {
		t.Fatal("an override was reported or useG1Credits is on")
	}
}

func TestTheManagedSettingsCapTheEffortAndNeverPinALevelThatBeatsEffort(t *testing.T) {
	f := newBillingFixture(t)
	writeFile(t, filepath.Join(f.home, ".claude/settings.json"), []byte(`{"env": {"CLAUDE_CODE_EFFORT_LEVEL": "low"}}`), 0o644)
	f.installClaude(t)
	settings := f.claudeSettings(t)
	if !py.Equal(settings.Value("maxEffortLevel"), "high") || !py.Equal(settings.Value("effortLevel"), "high") ||
		!py.Equal(py.Dict(settings.Value("env")).Value("CLAUDE_CODE_EFFORT_LEVEL"), "low") {
		t.Fatal(py.Repr(settings))
	}
}

func TestAClaudeOverrideOfEachBillingDefaultWinsAndIsLogged(t *testing.T) {
	f := newBillingFixture(t)
	f.billing(t, claudeOverride)
	log := f.installClaude(t)
	settings := f.claudeSettings(t)
	if !py.Equal(pick(settings, claudeDefaults.Keys()), py.NewObject("maxEffortLevel", "xhigh", "fastMode", true,
		"forceLoginMethod", "console", "fallbackModel", []any{"sonnet"})) {
		t.Fatal(py.Repr(settings))
	}
	// false: left to the environment (no longer blanked); true: blanked as by default.
	env := py.Dict(settings.Value("env"))
	if env.Has("ANTHROPIC_API_KEY") || !py.Equal(env.Value("ANTHROPIC_BASE_URL"), "") ||
		!py.Equal(env.Value("ANTHROPIC_AUTH_TOKEN"), "") {
		t.Fatal(py.Repr(env))
	}
	// Root-only stays.
	deny, _ := py.StringList(py.Dict(settings.Value("permissions")).Value("deny"))
	if !slices.Contains(deny, "Agent") || settings.Value("autoMemoryEnabled") != false {
		t.Fatal("root-only values changed")
	}
	for _, line := range []string{"billing: Claude maxEffortLevel = 'xhigh' overrides the default 'high' " +
		"(~/.config/loomatic/billing.local.toml)", "billing: Claude fastMode = True overrides the default False",
		"billing: Claude env.ANTHROPIC_API_KEY is left to the environment, not blanked"} {
		if !strings.Contains(log, line) {
			t.Fatalf("missing %q in %s", line, log)
		}
	}
	if strings.Contains(log, "ANTHROPIC_BASE_URL") {
		t.Fatal("a blanked variable was reported")
	}
	// Removing the override restores every default on the next sync.
	os.Remove(filepath.Join(f.home, billing.Local))
	f.installClaude(t)
	settings = f.claudeSettings(t)
	if !py.Equal(pick(settings, claudeDefaults.Keys()), claudeDefaults) ||
		!py.Equal(py.Dict(settings.Value("env")).Value("ANTHROPIC_API_KEY"), "") {
		t.Fatal(py.Repr(settings))
	}
}

func TestAnAntigravityOverrideWins(t *testing.T) {
	f := newBillingFixture(t)
	f.billing(t, "[antigravity]\nuseG1Credits = true\n")
	if f.agySettings(t).Value("useG1Credits") != true {
		t.Fatal("useG1Credits is not on")
	}
	notes, err := antigravitycfg.BillingNotes(f.repo, f.home)
	if err != nil || !reflect.DeepEqual(notes, []string{"billing: Antigravity useG1Credits = True overrides the " +
		"default False (~/.config/loomatic/billing.local.toml)"}) {
		t.Fatalf("%q %v", notes, err)
	}
}

func TestANonBillingKeyOrValueIsRefusedBeforeAnythingIsWritten(t *testing.T) {
	f := newBillingFixture(t)
	for _, item := range []struct{ text, words string }{
		{"[claude]\npermissions = { allow = [\"Agent\"] }\n", "[claude] permissions is no billing setting"},
		{"[claude]\nautoMemoryEnabled = true\n", "[claude] autoMemoryEnabled is no billing setting"},
		{"[claude.env]\nANTHROPIC_API_KEY = \"opaque-fixture\"\n", "never a value"},
		{"[claude.env]\nLOCAL_ONLY = false\n", "[claude.env] LOCAL_ONLY is no billing setting"},
		{"[claude]\nmaxEffortLevel = \"huge\"\n", "maxEffortLevel must be"},
		{"[antigravity]\nmodel = \"other\"\n", "[antigravity] model is no billing setting"},
		{"[codex]\nmulti_agent = true\n", "unknown table(s) codex"},
		{"[claude\n", "unreadable billing overrides"},
	} {
		f.billing(t, item.text)
		_, err := claudecfg.Plan(f.repo, f.home, nil, nil, claudecfg.ProbeNever, false)
		if err == nil || !strings.Contains(err.Error(), item.words) || strings.Contains(err.Error(), "opaque-fixture") {
			t.Fatalf("%q: claude got %v", item.text, err)
		}
		if _, err := antigravitycfg.Plan(f.repo, f.home, false, nil); err == nil || !strings.Contains(err.Error(), item.words) {
			t.Fatalf("%q: antigravity got %v", item.text, err)
		}
		if fileExists(filepath.Join(f.home, ".claude/settings.json")) {
			t.Fatal("written before the refusal")
		}
	}
}

func TestABillingOverrideCannotEnableClaudeAgents(t *testing.T) {
	f := newBillingFixture(t)
	f.billing(t, "[claude]\npermissions = { deny = [] }\n")
	if _, err := claudecfg.Plan(f.repo, f.home, nil, nil, claudecfg.ProbeNever, false); err == nil || !strings.Contains(err.Error(), "is no billing setting") {
		t.Fatalf("got %v", err)
	}
	baseline := py.Dict(readJSON(t, filepath.Join(f.repo, "dotfiles/claude/.claude/settings.json")))
	merged, err := claudecfg.MergeSettings(py.NewObject("permissions", py.NewObject("deny", []any{}),
		"autoMemoryEnabled", true), baseline, py.NewObject("maxEffortLevel", "max"))
	if err != nil {
		t.Fatal(err)
	}
	deny, _ := py.StringList(py.Dict(merged.Value("permissions")).Value("deny"))
	if !slices.Contains(deny, "Agent") || merged.Value("autoMemoryEnabled") != false ||
		!py.Equal(merged.Value("maxEffortLevel"), "max") {
		t.Fatal(py.Repr(merged))
	}
}

// renderMain is render_codex_config.py's main: the render's line, then the billing notes.
func renderMain(t *testing.T, repo, home string, dryRun bool) string {
	t.Helper()
	line, err := codexcfg.Render(repo, home, false, dryRun)
	if err != nil {
		t.Fatal(err)
	}
	notes, err := codexcfg.BillingNotes(repo, home)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(append([]string{line}, notes...), "\n") + "\n"
}

func loadCodexConfig(t *testing.T, home string) *py.Object {
	config, err := py.LoadsTOML(string(readFile(t, filepath.Join(home, ".codex/config.toml"))))
	if err != nil {
		t.Fatal(err)
	}
	return config
}

func TestCodexOverridesWinRootOnlyDoesNotAndBothAreReported(t *testing.T) {
	f := newBillingFixture(t)
	os.Mkdir(filepath.Join(f.home, ".codex"), 0o777)
	renderMain(t, f.repo, f.home, false)
	if !py.Equal(loadCodexConfig(t, f.home).Value("forced_login_method"), "chatgpt") {
		t.Fatal("forced_login_method")
	}
	if strings.Contains(renderMain(t, f.repo, f.home, true), "billing:") {
		t.Fatal("billing notes without an override")
	}
	writeFile(t, filepath.Join(f.home, ".codex/config.local.toml"),
		[]byte("forced_login_method = \"api\"\n[features]\nmulti_agent = true\nmulti_agent_v2 = true\n"+
			"[agents]\nenabled = true\n"), 0o644)
	renderMain(t, f.repo, f.home, false)
	rendered := loadCodexConfig(t, f.home)
	features, agents := py.Dict(rendered.Value("features")), py.Dict(rendered.Value("agents"))
	if !py.Equal(rendered.Value("forced_login_method"), "api") || features.Has("multi_agent") ||
		features.Value("multi_agent_v2") != false || agents.Value("enabled") != false {
		t.Fatal(py.Repr(rendered))
	}
	shown := renderMain(t, f.repo, f.home, true)
	for _, line := range []string{"billing: Codex forced_login_method = 'api' overrides the default 'chatgpt' " +
		"(~/.codex/config.local.toml)", "billing: Codex features.multi_agent = True in ~/.codex/config.local.toml is " +
		"not applied: root-only orchestration and Engram keep it unset", "billing: Codex features.multi_agent_v2 = True",
		"billing: Codex agents.enabled = True in ~/.codex/config.local.toml is not applied: root-only orchestration and " +
			"Engram keep it False"} {
		if !strings.Contains(shown, line) {
			t.Fatalf("missing %q in %s", line, shown)
		}
	}
}

func TestCodexRootOnlyTableIsWhatTheRenderApplies(t *testing.T) {
	f := newBillingFixture(t)
	writeFile(t, filepath.Join(f.home, ".codex/config.local.toml"), []byte("[features]\nmulti_agent = true\n"+
		"multi_agent_v2 = true\ncollab = true\nmemories = true\nloomatic_test_drop = true\n[memories]\ngenerate_memories = true\n"+
		"use_memories = true\n[agents]\nenabled = true\n"), 0o644)
	renderMain(t, f.repo, f.home, false)
	rendered := loadCodexConfig(t, f.home)
	for _, row := range billing.CodexRootOnly {
		table := py.Dict(rendered.Value(row.Path[0]))
		if row.Drop && table.Has(row.Path[1]) || !row.Drop && !py.Equal(table.Value(row.Path[1]), row.Value) {
			t.Fatalf("%v: %s", row.Path, py.Repr(table.Value(row.Path[1])))
		}
	}
	for _, path := range [][]string{{"agents", "enabled"}, {"features", "multi_agent"}, {"features", "collab"},
		{"features", "multi_agent_v2"}} {
		if !slices.ContainsFunc(billing.CodexRootOnly, func(row billing.RootOnly) bool { return slices.Equal(row.Path, path) }) {
			t.Fatalf("%v is not root-only", path)
		}
	}
	saved := billing.CodexRootOnly
	billing.CodexRootOnly = append(slices.Clone(saved), billing.RootOnly{Path: []string{"features", "loomatic_test_leaf"},
		Value: false}, billing.RootOnly{Path: []string{"loomatic_test_table", "leaf"}, Value: false},
		billing.RootOnly{Path: []string{"features", "loomatic_test_drop"}, Value: false, Drop: true,
			Reason: "loomatic test reason"},
		billing.RootOnly{Path: []string{"loomatic_test_absent", "leaf"}, Value: false, Drop: true})
	t.Cleanup(func() { billing.CodexRootOnly = saved })
	shown := renderMain(t, f.repo, f.home, false)
	rendered = loadCodexConfig(t, f.home)
	// A Drop row removes its key and writes no table that was absent.
	if py.Dict(rendered.Value("features")).Value("loomatic_test_leaf") != false ||
		!py.Equal(rendered.Value("loomatic_test_table"), py.NewObject("leaf", false)) ||
		py.Dict(rendered.Value("features")).Has("loomatic_test_drop") || rendered.Has("loomatic_test_absent") {
		t.Fatal(py.Repr(rendered))
	}
	// Each Drop row's note carries its own reason.
	if !strings.Contains(shown, "billing: Codex features.loomatic_test_drop = True in ~/.codex/config.local.toml is "+
		"not applied: root-only orchestration and Engram keep it unset (loomatic test reason)") ||
		!strings.Contains(shown, "features.multi_agent = True in ~/.codex/config.local.toml is not applied: root-only "+
			"orchestration and Engram keep it unset (agents.enabled = False turns native agents off)") {
		t.Fatal(shown)
	}
}

func TestDoctorReportsEveryOverriddenDefault(t *testing.T) {
	f := newBillingFixture(t)
	f.billing(t, claudeOverride+"\n[antigravity]\nuseG1Credits = true\n")
	writeFile(t, filepath.Join(f.home, ".codex/config.local.toml"), []byte("forced_login_method = \"api\"\n"), 0o644)
	report := newTestApp(t, f.repo, f.home, false, nil).Doctor([]string{"claude", "antigravity", "codex"}, false)
	notes, _ := py.StringList(py.GetOr(report, "billing", []any{}))
	for _, line := range []string{"billing: Claude maxEffortLevel = 'xhigh' overrides the default 'high' " +
		"(~/.config/loomatic/billing.local.toml)", "billing: Antigravity useG1Credits = True overrides the default " +
		"False (~/.config/loomatic/billing.local.toml)", "billing: Codex forced_login_method = 'api' overrides the " +
		"default 'chatgpt' (~/.codex/config.local.toml)"} {
		if !slices.Contains(notes, line) {
			t.Fatalf("missing %q in %q", line, notes)
		}
	}
	// An invalid override is the harness components' issue.
	f.billing(t, "[claude]\nhooks = {}\n")
	report = newTestApp(t, f.repo, f.home, false, nil).Doctor([]string{"claude"}, false)
	issues, _ := py.StringList(report.Value("issues"))
	if report.Value("ok") != false || !slices.ContainsFunc(issues, func(issue string) bool {
		return strings.Contains(issue, "[claude] hooks is no billing setting")
	}) {
		t.Fatal(py.Repr(report))
	}
}

func billingOverlay(t *testing.T) (string, string) {
	root := tempHome(t)
	home, overlay := filepath.Join(root, "home"), filepath.Join(root, "overlay")
	os.Mkdir(home, 0o777)
	writeFile(t, filepath.Join(overlay, OverlayManifest),
		[]byte("format = 1\n[files]\n\"~/.config/loomatic/billing.local.toml\" = \"billing.toml\"\n"), 0o644)
	return home, overlay
}

func TestTheBillingOverridesAreAnOverlayTargetCheckedByTheirSchema(t *testing.T) {
	home, overlay := billingOverlay(t)
	writeFile(t, filepath.Join(overlay, "billing.toml"), []byte("[antigravity]\nuseG1Credits = true\n"), 0o644)
	none := func(string) (string, bool) { return "", false }
	plan, err := LoadOverlay(overlay, home, "", none, nil)
	if err != nil {
		t.Fatalf("refused: %v", err)
	}
	var targets []string
	for _, file := range plan.Files {
		targets = append(targets, file.Target)
	}
	if !reflect.DeepEqual(targets, []string{filepath.Join(home, billing.Local)}) {
		t.Fatalf("targets %v", targets)
	}
	writeFile(t, filepath.Join(overlay, "billing.toml"), []byte("[claude]\npermissions = { allow = [\"Agent\"] }\n"), 0o644)
	if _, err := LoadOverlay(overlay, home, "", none, nil); !asError(err, new(*bootstrapError)) ||
		!strings.Contains(err.Error(), "[claude] permissions is no billing setting") {
		t.Fatalf("got %v", err)
	}
}

func TestAChangedBillingOverrideSyncsTheInstalledClaudeAndAntigravity(t *testing.T) {
	home, overlay := billingOverlay(t)
	writeFile(t, filepath.Join(overlay, "billing.toml"), []byte("[claude]\nmaxEffortLevel = \"xhigh\"\n"), 0o644)
	a := newTestApp(t, fixtureRepo(t), home, false, nil)
	if _, err := a.SetOverlay(overlay, ""); err != nil {
		t.Fatalf("refused: %v", err)
	}
	if got := a.OverlayDependents(nil); len(got) > 0 {
		t.Fatalf("no harness installed here: %v", got)
	}
	for _, relative := range []string{".claude/settings.json", ".gemini/antigravity-cli/settings.json"} {
		writeFile(t, filepath.Join(home, relative), []byte("{}\n"), 0o644)
	}
	if got := slices.Sorted(slices.Values(a.OverlayDependents(nil))); !reflect.DeepEqual(got, []string{"antigravity", "claude"}) {
		t.Fatalf("dependents %v", got)
	}
}
