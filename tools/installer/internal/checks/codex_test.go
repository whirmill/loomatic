package checks

// tests/repo's former test_codex_agents.py, test_codex_skills.py, test_codex_plugins.py and
// test_codex_skill_prompt_parser.py, one to one (#311 cutover: the diagnostics they tested are Go now), and the runtime
// halves' tests on a fake codex. Hermetic: their sources are the fixture repository's baseline and synthesized trees;
// the real repository's are tests/repo/codex_sources_test.go's (the source halves through `installer/sync check`),
// outside this unit's closure.

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

// fixtureRoot is the fixture repository (its Codex baseline is the real one's copy).
func fixtureRoot(t *testing.T) string {
	t.Helper()
	repo, err := fixture.FixtureRepo()
	if err != nil {
		t.Fatal(err)
	}
	return repo
}

// agentsText is a rendered AGENTS.md carrying the Codex markers, within budget.
var agentsText = "# Root contract\n\n" + strings.Join(AgentsMarkers, ".\n") + ".\n"

// syntheticRepo is a repository with the baseline config, a rendered AGENTS.md and the workflow skills selected.
func syntheticRepo(t *testing.T) string {
	t.Helper()
	root := gokit.Home(t)
	writeText(t, filepath.Join(root, codexConfigPath), readText(t, filepath.Join(fixtureRoot(t), codexConfigPath)))
	writeText(t, filepath.Join(root, codexDir, "AGENTS.md"), agentsText)
	selection := "[skills]\n"
	for _, name := range WorkflowSkills {
		selection += name + " = [\"SKILL.md\"]\n"
		writeText(t, filepath.Join(root, "skills", name, "SKILL.md"), "---\nname: "+name+"\n---\nA method.\n")
	}
	writeText(t, filepath.Join(root, "skills/selection.toml"), selection)
	return root
}

func writeText(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func anyContains(problems []string, text string) bool {
	return slices.ContainsFunc(problems, func(problem string) bool { return strings.Contains(problem, text) })
}

// failure is err's message, failing the test when there is none.
func failure(t *testing.T, err error) string {
	t.Helper()
	if err == nil {
		t.Fatal("no failure")
	}
	return err.Error()
}

// codexRoot is a repository with a Codex contract and the baseline (test_codex_agents.py's root fixture).
func codexRoot(t *testing.T) string { return syntheticRepo(t) }

// --- test_codex_agents.py ---

func TestCopiedCodexSourcesPass(t *testing.T) {
	if problems := CodexAgentsSourceProblems(codexRoot(t)); len(problems) > 0 {
		t.Fatalf("%q", problems)
	}
}

func TestGeneratedSnapshotsAndAgentPoliciesAreRetired(t *testing.T) {
	root := codexRoot(t)
	for _, name := range []string{"generated", "agent-policies"} {
		if err := os.Mkdir(filepath.Join(root, codexDir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	problems := CodexAgentsSourceProblems(root)
	if !anyContains(problems, "generated Codex snapshots") || !anyContains(problems, "agent-policies/ is retired") {
		t.Fatalf("%q", problems)
	}
}

func TestMissingCodexContract(t *testing.T) {
	root := codexRoot(t)
	if err := os.Remove(filepath.Join(root, codexDir, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	if problems := CodexAgentsSourceProblems(root); !anyContains(problems, "Missing AGENTS.md") {
		t.Fatalf("%q", problems)
	}
}

func TestCodexContractBudget(t *testing.T) {
	root := codexRoot(t)
	contract := filepath.Join(root, codexDir, "AGENTS.md")
	writeText(t, contract, readText(t, contract)+strings.Repeat("x", AgentsMaxBytes))
	if problems := CodexAgentsSourceProblems(root); !anyContains(problems, "below 6500 B") {
		t.Fatalf("%q", problems)
	}
}

func TestEachOrchestrationMarkerIsRequired(t *testing.T) {
	for _, marker := range AgentsMarkers {
		t.Run(marker, func(t *testing.T) {
			root := codexRoot(t)
			contract := filepath.Join(root, codexDir, "AGENTS.md")
			text := normalizedText(readText(t, contract))
			if !strings.Contains(text, marker) {
				t.Fatalf("the contract lacks %q", marker)
			}
			writeText(t, contract, strings.ReplaceAll(text, marker, "-"))
			if problems := CodexAgentsSourceProblems(root); !slices.Contains(problems,
				"AGENTS.md missing orchestration markers: "+marker) {
				t.Fatalf("%q", problems)
			}
		})
	}
}

func TestPersonalityNone(t *testing.T) {
	root := codexRoot(t)
	config := filepath.Join(root, codexConfigPath)
	text := readText(t, config)
	if !strings.Contains(text, `personality = "none"`) {
		t.Fatal("the baseline lacks personality = \"none\"")
	}
	writeText(t, config, strings.Replace(text, `personality = "none"`, `personality = "pragmatic"`, 1))
	problems := CodexAgentsSourceProblems(root)
	if !slices.ContainsFunc(problems, func(problem string) bool {
		return strings.Contains(problem, "personality") && strings.Contains(problem, "'pragmatic'")
	}) {
		t.Fatalf("%q", problems)
	}
}

// TestNativeAgentsOffInTheBaseline: agents.enabled and multi_agent_v2 false, the deprecated multi_agent unset (#626).
func TestNativeAgentsOffInTheBaseline(t *testing.T) {
	for _, item := range []struct{ name, old, new, problem string }{
		{"agents.enabled true", "[agents]\nenabled = false\n", "[agents]\nenabled = true\n", "[agents] enabled = false"},
		{"agents.enabled unset", "[agents]\nenabled = false\n", "[agents]\n", "[agents] enabled = false"},
		{"multi_agent_v2 true", "multi_agent_v2 = false\n", "multi_agent_v2 = true\n", "multi_agent_v2 = false"},
		{"multi_agent set", "multi_agent_v2 = false\n", "multi_agent_v2 = false\nmulti_agent = false\n",
			"deprecated [features] multi_agent "},
		{"collab set", "multi_agent_v2 = false\n", "multi_agent_v2 = false\ncollab = false\n", "deprecated [features] collab"},
	} {
		t.Run(item.name, func(t *testing.T) {
			root := codexRoot(t)
			config := filepath.Join(root, codexConfigPath)
			text := readText(t, config)
			if strings.Count(text, item.old) != 1 {
				t.Fatalf("the baseline lacks %q", item.old)
			}
			writeText(t, config, strings.Replace(text, item.old, item.new, 1))
			if problems := CodexAgentsSourceProblems(root); !anyContains(problems, item.problem) {
				t.Fatalf("%q", problems)
			}
		})
	}
}

// --- test_codex_skills.py ---

func TestRetiredPathsMustNotReturn(t *testing.T) {
	for _, entry := range RetiredPaths {
		t.Run(entry[0], func(t *testing.T) {
			root := filepath.Join(gokit.Home(t), "repo")
			if err := os.MkdirAll(filepath.Join(root, entry[0]), 0o755); err != nil {
				t.Fatal(err)
			}
			if got, want := RetiredPathProblems(root), []string{entry[1] + ": " + filepath.Join(root, entry[0])}; !reflect.DeepEqual(got, want) {
				t.Fatalf("%q", got)
			}
		})
	}
}

func TestSkillSourcesHoldAndRequireEveryWorkflowSkill(t *testing.T) {
	root := syntheticRepo(t)
	if got := CodexSkillsSourceProblems(root); len(got) > 0 {
		t.Fatalf("%q", got)
	}
	selection := filepath.Join(root, "skills/selection.toml")
	writeText(t, selection, strings.Replace(readText(t, selection), "review = [\"SKILL.md\"]\n", "", 1))
	if got := CodexSkillsSourceProblems(root); !reflect.DeepEqual(got,
		[]string{"Workflow skills are not installed as runtime skills: review"}) {
		t.Fatalf("%q", got)
	}
	config := filepath.Join(root, codexConfigPath)
	writeText(t, config, strings.Replace(readText(t, config), "name = \"imagegen\"", "name = \"other\"", 1))
	if got := CodexSkillsSourceProblems(root); !slices.Contains(got,
		"Baseline [[skills.config]] does not turn off these .system skills by name: imagegen") {
		t.Fatalf("%q", got)
	}
}

func TestBaselineTurnsOffTheSystemSkills(t *testing.T) {
	config, err := loadTOMLFile(filepath.Join(fixtureRoot(t), codexConfigPath))
	if err != nil {
		t.Fatal(err)
	}
	disabled := DisabledSkillNames(config)
	for _, name := range DisabledSystemSkills {
		if !disabled[name] {
			t.Errorf("%s is not turned off", name)
		}
	}
}

func TestDisabledSkillNamesLastEntryWinsAndIgnoresPathSelectors(t *testing.T) {
	config := py.NewObject("skills", py.NewObject("config", []any{
		py.NewObject("name", "alpha", "enabled", false),
		py.NewObject("name", "beta", "enabled", false),
		py.NewObject("name", "beta", "enabled", true),
		py.NewObject("path", "/x/SKILL.md", "name", "gamma", "enabled", false),
		py.NewObject("name", "delta", "enabled", "no"),
	}))
	if got := DisabledSkillNames(config); !reflect.DeepEqual(got, map[string]bool{"alpha": true}) {
		t.Fatalf("%v", got)
	}
	if got := DisabledSkillNames(py.NewObject("skills", py.NewObject("config", "bad"))); len(got) != 0 {
		t.Fatalf("%v", got)
	}
}

func TestOrchestratingSkillNameAndStaleWording(t *testing.T) {
	source := filepath.Join(gokit.Home(t), "review")
	if err := os.Mkdir(source, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := OrchestratingSkillProblems(source); !reflect.DeepEqual(got,
		[]string{"Missing source SKILL.md for orchestrating skill: review"}) {
		t.Fatalf("%q", got)
	}
	writeText(t, filepath.Join(source, "SKILL.md"), "---\nname: review\n---\nPlain method.\n")
	if got := OrchestratingSkillProblems(source); len(got) > 0 {
		t.Fatalf("%q", got)
	}
	for _, marker := range StaleOrchestrationMarkers {
		writeText(t, filepath.Join(source, "SKILL.md"), "---\nname: reviewer\n---\n"+marker+"\n")
		if got, want := OrchestratingSkillProblems(source), []string{
			"review: frontmatter name must match directory name, got 'reviewer'",
			"review: stale sub-agent orchestration wording: " + marker}; !reflect.DeepEqual(got, want) {
			t.Fatalf("%q", got)
		}
	}
}

// --- test_codex_skill_prompt_parser.py ---

func promptPayload(text string) any {
	return []any{py.NewObject("role", "developer", "content", []any{py.NewObject("type", "text", "text", text)})}
}

func TestAvailableSkillsParser(t *testing.T) {
	payload := promptPayload(`## Skills
### Skill roots
- ` + "`r0` = `/Users/example/.codex/skills`" + `
- ` + "`r1` = `/Users/example/.agents/skills`" + `
### Available skills
- alpha: Alpha skill description. (file: r0/alpha/SKILL.md)
- beta: Beta skill description. (file: r1/beta/SKILL.md)
### How to use skills
- This bullet is instructional text, not a skill.
`)
	if block := AvailableSkillsBlock(payload); strings.Contains(block, "Skill roots") || strings.Contains(block, "`r0` =") {
		t.Fatalf("skill roots leaked into available-skills block: %q", block)
	}
	if got := AvailableSkillEntryLines(payload); !reflect.DeepEqual(got, []string{
		"- alpha: Alpha skill description. (file: r0/alpha/SKILL.md)",
		"- beta: Beta skill description. (file: r1/beta/SKILL.md)"}) {
		t.Fatalf("available-skill entry extraction drifted: %q", got)
	}
	if got := AvailableSkillNames(payload); !reflect.DeepEqual(got, map[string]bool{"alpha": true, "beta": true}) {
		t.Fatalf("available-skill name extraction drifted: %v", got)
	}
	payload = promptPayload("### Skill roots\n- `r0` = `/tmp/root`\n### Available skills\n" +
		"- plugin:entry: Valid. (file: r0/entry/SKILL.md)\n- malformed entry without a separator\n## Other heading\n" +
		"- stray: Must be ignored.\n")
	if got := AvailableSkillNames(payload); !reflect.DeepEqual(got, map[string]bool{"plugin:entry": true}) {
		t.Fatalf("namespaced skill or heading boundary parsed incorrectly: %v", got)
	}
	if got := AvailableSkillNames(promptPayload("### Available skills\n- invalid:\n")); len(got) > 0 {
		t.Fatalf("malformed skill entry was accepted: %v", got)
	}
	skill := gokit.Home(t)
	if !ImplicitInvocationAllowed(skill) {
		t.Fatal("a skill without openai.yaml must be implicit")
	}
	metadata := filepath.Join(skill, "agents/openai.yaml")
	writeText(t, metadata, "interface:\n  display_name: \"X\"\npolicy:\n  allow_implicit_invocation: false\n")
	if ImplicitInvocationAllowed(skill) {
		t.Fatal("allow_implicit_invocation: false was ignored")
	}
	writeText(t, metadata, "interface:\n  allow_implicit_invocation: false\npolicy:\n  allow_implicit_invocation: true\n")
	if !ImplicitInvocationAllowed(skill) {
		t.Fatal("only the policy block decides implicit invocation")
	}
	// The real skill's policy: tests/repo/installer_sources_test.go; the fixture's carries it too.
	if ImplicitInvocationAllowed(filepath.Join(fixtureRoot(t), "skills/finish-pr")) {
		t.Fatal("finish-pr must stay explicit-only in Codex")
	}
}

// --- test_codex_plugins.py ---

// fakeCodex answers codex commands by their joined arguments; an unknown one fails the test.
func fakeCodex(t *testing.T, answers map[string]result) codexCLI {
	return func(args ...string) result {
		key := strings.Join(args, " ")
		answer, ok := answers[key]
		if !ok {
			t.Fatalf("unexpected codex %s", key)
		}
		return answer
	}
}

func pluginList(plugins ...*py.Object) result {
	items := make([]any, len(plugins))
	for index, plugin := range plugins {
		items[index] = plugin
	}
	return result{Stdout: py.MustDumps(py.NewObject("installed", items), py.DumpOptions{})}
}

const promptCommand = "debug prompt-input plugin discovery smoke"

// runtimeCheck is a pluginRuntime on a fake codex and no selected skills, its log captured.
func runtimeCheck(t *testing.T, answers map[string]result) (pluginRuntime, *[]string) {
	var lines []string
	return pluginRuntime{codex: fakeCodex(t, answers), skillDirs: func() ([]string, error) { return nil, nil },
		log: func(line string) { lines = append(lines, line) }}, &lines
}

func copyBaseline(t *testing.T, transform func(string) string) string {
	root := gokit.Home(t)
	writeText(t, filepath.Join(root, codexConfigPath), transform(readText(t, filepath.Join(fixtureRoot(t), codexConfigPath))))
	return root
}

func TestBaselineLaunchesNoGlobalMCPServer(t *testing.T) {
	// The live invariant of the retired check_codex_mcp.py: an empty [mcp_servers] and no plugin overrides.
	if _, err := ConfiguredPlugins(copyBaseline(t, func(text string) string { return text })); err != nil {
		t.Fatal(err)
	}
	for _, entry := range [][2]string{{"\n[mcp_servers.fixture]\ncommand = \"fixture\"\n", "global MCP servers"},
		{"\n[plugins.\"github@openai-curated-remote\".mcp_servers.fixture]\nenabled = true\n",
			"plugin-provided MCP policy"}} {
		root := copyBaseline(t, func(text string) string { return text + entry[0] })
		_, err := ConfiguredPlugins(root)
		if message := failure(t, err); !strings.Contains(message, entry[1]) {
			t.Fatal(message)
		}
	}
}

func TestLocalManifestAndSkillInventory(t *testing.T) {
	root := gokit.Home(t)
	writeText(t, filepath.Join(root, "skills/example/SKILL.md"), "---\nname: example\n---\n")
	writeText(t, filepath.Join(root, ".codex-plugin/plugin.json"),
		`{"interface": {"defaultPrompt": ["Try example"]}, "skills": "skills"}`)
	files, remote, err := pluginSkillFiles(py.NewObject("pluginId", "example@local",
		"source", py.NewObject("source", "local", "path", root)))
	if err != nil || remote || !reflect.DeepEqual(files, []string{filepath.Join(root, "skills/example/SKILL.md")}) {
		t.Fatalf("%q %v %v", files, remote, err)
	}
}

func TestRemoteSourceHasNoLocalManifestPath(t *testing.T) {
	files, remote, err := pluginSkillFiles(py.NewObject("pluginId", "github@openai-curated-remote",
		"source", py.NewObject("source", "remote", "id", "plugin_connector_example")))
	if err != nil || !remote || files != nil {
		t.Fatalf("%q %v %v", files, remote, err)
	}
}

func TestNativeRemoteEnablementDoesNotCountAsDisabled(t *testing.T) {
	check, _ := runtimeCheck(t, map[string]result{"plugin list --json": pluginList(py.NewObject(
		"pluginId", "template-creator@openai-primary-runtime", "enabled", true, "installed", true))})
	if message := failure(t, check.validate(nil, false, true)); !strings.Contains(message, "Native plugin remains enabled") {
		t.Fatal(message)
	}
}

func TestStockPluginsCanRemainNativelyEnabled(t *testing.T) {
	var stock []*py.Object
	for _, name := range []string{"sites", "work-pets"} {
		stock = append(stock, py.NewObject("pluginId", name+"@openai-curated-remote", "name", name, "installed", true,
			"enabled", true, "source", py.NewObject("source", "remote", "id", "plugin_connector_fixture")))
	}
	check, _ := runtimeCheck(t, map[string]result{"plugin list --json": pluginList(stock...),
		promptCommand: {Stdout: "[]"}})
	if err := check.validate(nil, false, true); err != nil {
		t.Fatal(err)
	}
}

func TestMalformedSourcesFail(t *testing.T) {
	for _, source := range []*py.Object{py.NewObject(), py.NewObject("source", "remote"), py.NewObject("source", "local"),
		py.NewObject("source", "unknown", "path", "/tmp")} {
		if _, _, err := pluginSkillFiles(py.NewObject("pluginId", "bad@example", "source", source)); err == nil {
			t.Errorf("%s accepted", py.Repr(source))
		}
	}
}

func TestEnabledInstalledAndStrictRemoteInventory(t *testing.T) {
	remote := func() *py.Object {
		return py.NewObject("pluginId", "github@openai-curated-remote", "name", "github", "installed", true,
			"enabled", true, "source", py.NewObject("source", "remote", "id", "plugin_connector_example"))
	}
	expected := map[string]bool{"github@openai-curated-remote": true}
	for _, field := range []string{"installed", "enabled"} {
		plugin := remote()
		plugin.Set(field, false)
		check, _ := runtimeCheck(t, map[string]result{"plugin list --json": pluginList(plugin),
			promptCommand: {Stdout: "[]"}})
		if err := check.validate(expected, false, true); err == nil {
			t.Errorf("%s false accepted", field)
		}
	}
	answers := map[string]result{"plugin list --json": pluginList(remote()), promptCommand: {Stdout: "[]"}}
	check, lines := runtimeCheck(t, answers)
	if err := check.validate(expected, false, true); err != nil ||
		!strings.Contains(strings.Join(*lines, "\n"), "manifests and skill inventories unverified") {
		t.Fatalf("%v %q", err, *lines)
	}
	check, _ = runtimeCheck(t, answers)
	if message := failure(t, check.validate(expected, true, true)); !strings.Contains(message,
		"cannot establish complete remote skill inventory") {
		t.Fatal(message)
	}
}

func TestPluginsFeatureOffExpectsNoLoadedPlugin(t *testing.T) {
	github := py.NewObject("pluginId", "github@openai-curated-remote", "name", "github", "installed", true,
		"enabled", true, "source", py.NewObject("source", "remote", "id", "plugin_connector_example"))
	check, lines := runtimeCheck(t, map[string]result{"plugin list --json": pluginList()})
	if err := check.validate(map[string]bool{"github@openai-curated-remote": true}, true, false); err != nil ||
		!strings.Contains(strings.Join(*lines, "\n"), "features.plugins is off") {
		t.Fatalf("%v %q", err, *lines)
	}
	check, _ = runtimeCheck(t, map[string]result{"plugin list --json": pluginList(github)})
	if message := failure(t, check.validate(nil, false, false)); !strings.Contains(message,
		"features.plugins is off but Codex reports enabled plugins") {
		t.Fatal(message)
	}
}

func TestFeatureFlagParsing(t *testing.T) {
	codex := fakeCodex(t, map[string]result{"features list": {Stdout: "apps                 stable   false\n" +
		"personality          removed  false\nplugins              stable   true\n"}})
	if on, err := featureEnabled(codex, "plugins"); !on || err != nil {
		t.Fatalf("plugins %v %v", on, err)
	}
	if on, err := featureEnabled(codex, "apps"); on || err != nil {
		t.Fatalf("apps %v %v", on, err)
	}
	if _, err := featureEnabled(codex, "missing"); err == nil {
		t.Fatal("a missing feature accepted")
	}
}

func TestBaselineKeepsPluginsAndAppsOff(t *testing.T) {
	enabled, err := ConfiguredPlugins(fixtureRoot(t))
	if err != nil || !reflect.DeepEqual(enabled, map[string]bool{"github@openai-curated-remote": true,
		"code-review@openai-bundled": true}) {
		t.Fatalf("%v %v", enabled, err)
	}
	root := copyBaseline(t, func(text string) string { return strings.Replace(text, "apps = false", "apps = true", 1) })
	_, err = ConfiguredPlugins(root)
	if message := failure(t, err); !strings.Contains(message, "features.apps = false") {
		t.Fatal(message)
	}
}

func TestSourceOwnershipRejectsCollisionsAndPluginOwnedNames(t *testing.T) {
	root := gokit.Home(t)
	var dirs []string
	for _, entry := range [][2]string{{"alpha", "alpha"}, {"beta", "alpha"}, {"yeet", "yeet"}} {
		writeText(t, filepath.Join(root, entry[0], "SKILL.md"), "---\nname: "+entry[1]+"\n---\n")
		dirs = append(dirs, filepath.Join(root, entry[0]))
	}
	for _, entry := range []struct {
		dirs    []string
		message string
	}{{dirs[:2], "exposed-name collisions: {'alpha': ['alpha', 'beta']}"}, {dirs[2:], "plugin-owned names: yeet"}} {
		if message := failure(t, validateSourceOwnership(entry.dirs)); !strings.Contains(message, entry.message) {
			t.Fatal(message)
		}
	}
}

// --- the runtime halves (the Python CLIs had no tests of them) ---

func modelCatalog(models ...[2]any) result {
	var items []any
	for _, model := range models {
		var levels []any
		efforts, _ := model[1].([]string)
		for _, effort := range efforts {
			levels = append(levels, py.NewObject("effort", effort))
		}
		items = append(items, py.NewObject("slug", model[0], "supported_reasoning_levels", levels))
	}
	return result{Stdout: py.MustDumps(py.NewObject("models", items), py.DumpOptions{})}
}

func TestTheModelCatalogCheckCoversTheBaselinePlanModeAndReviewModels(t *testing.T) {
	baseline := py.NewObject("model", "m1", "model_reasoning_effort", "high", "plan_mode_reasoning_effort", "medium",
		"review_model", "r1")
	good := modelCatalog([2]any{"m1", []string{"medium", "high"}}, [2]any{"r1", []string{"low"}})
	var lines []string
	log := func(line string) { lines = append(lines, line) }
	if err := validateModelCatalog(fakeCodex(t, map[string]result{"debug models": good}), baseline, log); err != nil ||
		!reflect.DeepEqual(lines, []string{"Validated 2 model/effort pairs and review_model against codex debug models"}) {
		t.Fatalf("%v %q", err, lines)
	}
	for _, entry := range []struct {
		answer result
		want   string
	}{
		{modelCatalog([2]any{"m1", []string{"medium", "high"}}), "review_model 'r1' is absent"},
		{modelCatalog([2]any{"r1", nil}), "portable-baseline: configured model 'm1' is absent"},
		{modelCatalog([2]any{"m1", []string{"high"}}, [2]any{"r1", nil}),
			"plan-mode: effort 'medium' is unsupported by 'm1'"},
		{result{Stdout: "not json"}, "codex debug models returned invalid JSON"},
		{result{Code: 1, Stderr: "boom\n"}, "codex debug models failed: boom"},
	} {
		err := validateModelCatalog(fakeCodex(t, map[string]result{"debug models": entry.answer}), baseline, log)
		if message := failure(t, err); !strings.Contains(message, entry.want) {
			t.Errorf("%s: %s", entry.want, message)
		}
	}
	err := validateModelCatalog(fakeCodex(t, map[string]result{"debug models": good}), py.NewObject("model", "m1"), log)
	if message := failure(t, err); message != "Portable baseline must define model and model_reasoning_effort" {
		t.Fatal(message)
	}
}

// skillHome is a Codex home with the skills synced as real files, finish-pr explicit-only.
func skillHome(t *testing.T, names ...string) string {
	codexHome := filepath.Join(gokit.Home(t), ".codex")
	for _, name := range names {
		writeText(t, filepath.Join(codexHome, "skills", name, "SKILL.md"), "---\nname: "+name+"\n---\n")
	}
	if slices.Contains(names, "finish-pr") {
		writeText(t, filepath.Join(codexHome, "skills/finish-pr/agents/openai.yaml"),
			"policy:\n  allow_implicit_invocation: false\n")
	}
	return codexHome
}

func skillPrompt(names ...string) result {
	text := "### Available skills\n"
	for _, name := range names {
		text += "- " + name + ": " + name + " description. (file: r0/" + name + "/SKILL.md)\n"
	}
	return result{Stdout: py.MustDumps(promptPayload(text), py.DumpOptions{})}
}

func TestTheSkillRuntimeCheckReadsTheInstalledSkillsAndThePrompt(t *testing.T) {
	root := syntheticRepo(t)
	installed := []string{"finish-pr", "review"}
	saved := runtimeSkills
	t.Cleanup(func() { runtimeSkills = saved })
	runtimeSkills = func(string, string) ([]string, error) { return slices.Clone(installed), nil }
	const prompt = "debug prompt-input codex skill smoke test"
	check := func(codexHome string, answer result) (error, []string) {
		var lines []string
		err := validateSkillRuntime(root, codexHome, filepath.Dir(codexHome),
			fakeCodex(t, map[string]result{prompt: answer}), func(line string) { lines = append(lines, line) })
		return err, lines
	}
	err, lines := check(skillHome(t, installed...), skillPrompt("review", "alpha"))
	if err != nil || !slices.Contains(lines, "Explicit-only skill stays out of the prompt: finish-pr") ||
		!slices.Contains(lines, "Prompt discovery ok for review (review)") ||
		lines[len(lines)-1] != "All managed custom skills passed layout and prompt discovery checks" {
		t.Fatalf("%v %q", err, lines)
	}
	for _, entry := range []struct {
		home   string
		answer result
		want   string
	}{
		{skillHome(t, installed...), skillPrompt("review", "finish-pr"), "Explicit-only skill is advertised to the model: finish-pr"},
		{skillHome(t, installed...), skillPrompt("alpha"), "Prompt input did not include discovered skill: review (exposed as review)"},
		{skillHome(t, "review"), skillPrompt("review"), "Missing synced skill directory: "},
		{skillHome(t, installed...), skillPrompt(), "Could not extract the Available skills list"},
		{skillHome(t, installed...), result{Stdout: "{"}, "codex debug prompt-input returned invalid JSON"},
		{skillHome(t, installed...), skillPrompt("review", "review"), "Prompt contains duplicate exposed skill names"},
	} {
		if err, _ := check(entry.home, entry.answer); !strings.Contains(failure(t, err), entry.want) {
			t.Errorf("%s: %v", entry.want, err)
		}
	}
	// A name the installed config turns off must not reach the prompt.
	home := skillHome(t, installed...)
	writeText(t, filepath.Join(home, "config.toml"), "[[skills.config]]\nname = \"imagegen\"\nenabled = false\n")
	if err, _ := check(home, skillPrompt("review", "imagegen")); !strings.Contains(failure(t, err),
		"Skills turned off by name are still advertised to the model: imagegen") {
		t.Fatal(err)
	}
	// The budget: at most 40 entries.
	var many []string
	for index := range 41 {
		many = append(many, fmt.Sprintf("s%02d", index))
	}
	if err, _ := check(skillHome(t, installed...), skillPrompt(append(many, "review")...)); !strings.Contains(
		failure(t, err), "Prompt exposes 42 skills; budget is 40") {
		t.Fatal(err)
	}
	// A linked skill is not a synced one.
	home = skillHome(t, installed...)
	if err := os.Symlink(filepath.Join(home, "skills/review/SKILL.md"), filepath.Join(home, "skills/review/extra.md")); err != nil {
		t.Fatal(err)
	}
	if err, _ := check(home, skillPrompt("review")); !strings.Contains(failure(t, err), "Skill contains nested symlinks") {
		t.Fatal(err)
	}
}

// The diagnostics run as `check NAME` on a codex they are given: the runtime models end to end on a fake codex.
func TestTheAgentsDiagnosticRunsTheRuntimeModelsOnTheCodexItIsGiven(t *testing.T) {
	root := syntheticRepo(t)
	config, err := loadTOMLFile(filepath.Join(root, codexConfigPath))
	if err != nil {
		t.Fatal(err)
	}
	model := py.Str(config.Value("model"))
	var efforts []any
	for _, key := range []string{"model_reasoning_effort", "plan_mode_reasoning_effort"} {
		efforts = append(efforts, py.NewObject("effort", py.Str(config.Value(key))))
	}
	models := []any{py.NewObject("slug", model, "supported_reasoning_levels", efforts)}
	if review := py.Str(config.Value("review_model")); review != model {
		models = append(models, py.NewObject("slug", review))
	}
	catalog := py.MustDumps(py.NewObject("models", models), py.DumpOptions{})
	bin := filepath.Join(gokit.Home(t), "codex")
	writeText(t, bin, "#!/bin/sh\n[ \"$1 $2\" = 'debug models' ] || exit 9\ncat <<'EOF'\n"+catalog+"\nEOF\n")
	if err := os.Chmod(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	deps := Deps{Root: root, Stdout: &stdout, Stderr: &stderr, Environ: []string{"PATH=" + gokit.SystemPath()}}
	if code := Probes["check_codex_agents.py"]([]string{"--runtime-models", "--codex-bin", bin}, deps); code != 0 ||
		!strings.Contains(stdout.String(), "[check_codex_agents] Validated 2 model/effort pairs") {
		t.Fatalf("%d %s %s", code, stdout.String(), stderr.String())
	}
	writeText(t, bin, "#!/bin/sh\necho 'not logged in' >&2\nexit 1\n")
	stdout.Reset()
	if code := Probes["check_codex_agents.py"]([]string{"--runtime-models", "--codex-bin", bin}, deps); code != 1 ||
		stderr.String() != "[check_codex_agents] codex debug models failed: not logged in\n" {
		t.Fatalf("%d %q", code, stderr.String())
	}
}

// A codex command that does not finish in codexTimeout fails the diagnostic with that, without waiting for a helper it
// started that still holds its output (#331 review: the Go port added the bound).
func TestACodexCommandPastItsTimeoutFailsTheDiagnostic(t *testing.T) {
	savedTimeout, savedWait := codexTimeout, outputWait
	codexTimeout, outputWait = 200*time.Millisecond, 500*time.Millisecond
	t.Cleanup(func() { codexTimeout, outputWait = savedTimeout, savedWait })
	bin := filepath.Join(gokit.Home(t), "codex")
	writeText(t, bin, "#!/bin/sh\nsleep 6 &\nsleep 6\n")
	if err := os.Chmod(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	deps := Deps{Root: syntheticRepo(t), Stdout: &stdout, Stderr: &stderr,
		Environ: []string{"PATH=" + gokit.SystemPath()}}
	started := time.Now()
	code := Probes["check_codex_agents.py"]([]string{"--runtime-models", "--codex-bin", bin}, deps)
	if elapsed := time.Since(started); elapsed > 4*time.Second {
		t.Fatalf("waited %s for the command's helper", elapsed)
	}
	if code != 1 || stderr.String() != "[check_codex_agents] codex debug models failed: timed out after 0.2 seconds\n" {
		t.Fatalf("%d %q", code, stderr.String())
	}
}
