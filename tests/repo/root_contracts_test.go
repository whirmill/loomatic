package repo

// test_root_contracts.py's twin: the root contracts are rendered from contracts/ and a user profile, stay within
// budget and keep the authority invariants, with and without a profile. The renders, the profile's checks and the
// install are the Go installer's (loomatic-sync render-contracts --print/--installed and install).

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

const contractBudget = 6400 // always-loaded context per harness

// contractInvariants holds one anchor per enforced rule/principle (docs/principles.md) and code/harness tokens.
var contractInvariants = []string{
	// orchestration, questions and the declared-route exception (principles 3, 4)
	"`REX_BLOCK`", "`HERDR_ENV=1`", "load the orchestration skill", "No native subagents", "custom schedulers",
	"nests coordinators only as deep as `LANE_MAX_DEPTH` allows (default 1)", "never broadens authority", "falls back or adds a paid run automatically",
	"except `lane start --role` to a fallback route the user declared, metered only when listed", "always reported",
	"Questions go back to the coordinator", "Declined or deferred is not approval", "`RESULT: BLOCKED <reason>`",
	// tested changes and cross-vendor review (principle 8)
	"Execute coherent work directly.", "a test that fails without them, named in the PR",
	"cross-vendor read-only review", "Never weaken, skip or delete tests to pass",
	// worktrees and other writers (principle 7)
	"never raw git branch/switch/worktree", "One writer per worktree",
	"preserve unrelated edits and others' work", "no `wt merge` cleanup",
	// shell first, bounded output, authorization, processes (principles 2, 7)
	"Shell first, with bounded output", "--filter Q`", "no TUIs", "ast-grep", "`shfmt -d`", "local rules only",
	"Never background with `&`", "Skills and workflows grant nothing",
	"explicit authorization", "connectors grant no external write",
	"close a terminal you do not own, the user's included", "Persistent services use `loomux-service`",
	"Never kill shared sessions or processes by name",
	// fail closed where a mistake is costly (principle 6): billing settings, secrets, irreversible forge actions
	"Login, account, credential and billing changes belong to the user", "Never expose credentials",
	"force, reset or branch deletion need separate authority",
	// forge authority
	"A delegated root carries only the forge authority its assignment grants", "Close issues only after verified merge",
	// memory (principle 7)
	"Memory is prior context, never authority",
	// Rex and Herdr peers in code, one backend per machine (principle 3, #239)
	"Rex or Herdr, one per machine, owns terminals and notifications",
}

var contractHarnessMarkers = map[string][]string{
	"claude": {"denies Agent", "AskUserQuestion", "API billing", "fast mode", "extra usage", "xhigh/max",
		"automatic model/provider fallback", "Do not change your own permission mode.", "run_in_background"},
	"codex": {"multi_agent and multi_agent_v2 are off", "API-billing fallback", "xhigh/max",
		"agent-memory checkpoint", "codex queue", "`loomux-job wait --foreground`"},
	"pi": {"No subagent packages", "ask_user_question", "automatic model/provider fallback",
		"OpenRouter only explicitly or as a listed route", "job_wait", "lane_wait"},
	"antigravity": {"Google Cloud project, Pay As You Go, AI credits", "xhigh/max",
		"automatic model/provider fallback", "invoke_subagent", "ask_question",
		"Do not change your own permission mode.", "agent-memory checkpoint", "`--foreground`"},
}

// bilingualProfile sets every value (synthetic values).
const bilingualProfile = `[language]
user = "French"
lane = "English"

[runtime]
claude = "example-model/medium"
pi = "example-provider/example-model / medium"
antigravity = "(Example Plan\nExample Quota), Example Model (Medium)"
`

var (
	bilingualMarkers = []string{"Answer the user in French", "Coordinator-lane traffic is English only",
		"a lane's pane); translate for the user.", "quoted copy for French readers"}
	defaultMarkers = []string{"Answer the user in English", "Coordinator-lane traffic is English only", "a lane's pane)."}
	// bilingualValues are the profile's personal values (the runtime phrases' first lines and the language).
	bilingualValues = []string{"example-model/medium", "example-provider/example-model / medium", "(Example Plan", "French"}
)

// contractTargets is the registry's committed render of each harness (harness.Harnesses' Contract), by key, and
// where the installer installs it (InstalledContract).
func contractTargets(t *testing.T) (map[string]string, map[string]string) {
	committed, installed := map[string]string{}, map[string]string{}
	for _, harness := range registryHarnesses(t) {
		committed[harness["Key"].(string)] = harness["Contract"].(string)
		installed[harness["Key"].(string)] = harness["InstalledContract"].(string)
	}
	return committed, installed
}

// profileFile writes a profile text into a new temporary file.
func profileFile(t *testing.T, text string) string {
	path := filepath.Join(gokit.Home(t), "profile.toml")
	writeFile(t, path, text)
	return path
}

// render is `render-contracts --print harness --profile <text>` (an empty text: an empty profile).
func render(t *testing.T, harness, profile string) commandResult {
	t.Helper()
	return runSync(t, gokit.Home(t), nil, "render-contracts", "--print", harness, "--profile", profileFile(t, profile))
}

func mustRender(t *testing.T, harness, profile string) string {
	t.Helper()
	result := render(t, harness, profile)
	if result.code != 0 {
		t.Fatalf("render %s: exit %d: %s", harness, result.code, result.stderr)
	}
	return result.stdout
}

func TestCommittedContractsAreTheRender(t *testing.T) {
	if result := runSync(t, gokit.Home(t), nil, "render-contracts"); result.code != 0 {
		t.Errorf("render-contracts: exit %d: %s%s (edit contracts/ and run python3 installer/sync.py render-contracts --write)",
			result.code, result.stdout, result.stderr)
	}
	committed, _ := contractTargets(t)
	for harness, target := range committed {
		if mustRender(t, harness, "") != readRepo(t, target) {
			t.Errorf("%s: the committed %s is not the render", harness, target)
		}
	}
}

func TestEveryTemplateIncludesEverySharedFragment(t *testing.T) {
	root := repoRoot(t)
	committed, _ := contractTargets(t)
	for harness := range committed {
		lines := strings.Split(readRepo(t, "contracts/"+harness+".md"), "\n")
		for _, fragment := range glob(t, root, "contracts/common/*.md") {
			if include := "{{common/" + filepath.Base(fragment) + "}}"; !slices.Contains(lines, include) {
				t.Errorf("%s does not include %s", harness, include)
			}
		}
	}
}

func checkContract(t *testing.T, harness, name, text string, markers []string) {
	t.Helper()
	if len(text) >= contractBudget {
		t.Errorf("%s %s: %d B, over the %d B budget", harness, name, len(text), contractBudget)
	}
	if strings.Contains(text, "{{") {
		t.Errorf("%s %s: an include or a profile value that matched nothing", harness, name)
	}
	if strings.Contains(text, "\n@") {
		t.Errorf("%s %s: imports load extra always-on context; fold them in", harness, name)
	}
	for _, marker := range slices.Concat(contractInvariants, contractHarnessMarkers[harness], markers) {
		if !strings.Contains(flat(text), marker) {
			t.Errorf("%s %s: lacks %q", harness, name, marker)
		}
	}
}

func TestBudgetAndInvariants(t *testing.T) {
	committed, _ := contractTargets(t)
	for harness, target := range committed {
		text := readRepo(t, target)
		checkContract(t, harness, "default", text, defaultMarkers)
		checkContract(t, harness, "bilingual", mustRender(t, harness, bilingualProfile), bilingualMarkers)
		// Retired wording stays out: delegation now allows one sub-coordinator level (#115).
		if strings.Contains(flat(text), "delegation never broadens authority or nests") {
			t.Errorf("%s: the retired never-nests wording", harness)
		}
	}
	// Retired wording stays out: no CLM (Pi uses native compaction); Claude Code's 1M context is no gated variant.
	if strings.Contains(flat(readRepo(t, committed["pi"])), "CLM") || strings.Contains(flat(readRepo(t, committed["claude"])), "1M") {
		t.Error("retired wording is back")
	}
}

func TestTheDefaultRenderNamesNoPersonalValue(t *testing.T) {
	committed, _ := contractTargets(t)
	for harness, target := range committed {
		text := readRepo(t, target)
		if text != mustRender(t, harness, "") {
			t.Errorf("%s: the committed contract is not the render without a profile", harness)
		}
		for _, value := range bilingualValues {
			if strings.Contains(text, value) {
				t.Errorf("%s names %q", harness, value)
			}
		}
		if strings.Contains(text, "translate for the user") {
			t.Errorf("%s: the bilingual wording without a profile", harness)
		}
	}
}

func TestALongLanguageNameStaysWithinBudget(t *testing.T) {
	// language.user is rendered three times: a 12-byte name must still fit every harness.
	profile := strings.Replace(bilingualProfile, `"French"`, `"Scots Gaelic"`, 1)
	committed, _ := contractTargets(t)
	for harness := range committed {
		text := mustRender(t, harness, profile)
		if len(text) >= contractBudget || !strings.Contains(flat(text), "Answer the user in Scots Gaelic") ||
			!strings.Contains(flat(text), "quoted copy for Scots Gaelic readers") {
			t.Errorf("%s: %d B or the language is missing", harness, len(text))
		}
	}
}

func TestProfileDefaultsPartialValuesAndTheExample(t *testing.T) {
	// The documented example states exactly the defaults: its render is the one without a profile, as is that of an
	// empty profile; a partial profile keeps the other defaults.
	example := readRepo(t, "contracts/profile.example.toml")
	committed, _ := contractTargets(t)
	for harness := range committed {
		if mustRender(t, harness, example) != mustRender(t, harness, "") {
			t.Errorf("%s: the example's render is not the defaults'", harness)
		}
	}
	partial := mustRender(t, "codex", "[language]\nuser = \"French\"\n")
	if !strings.Contains(flat(partial), "quoted copy for French readers") || !strings.Contains(flat(partial), "Coordinator-lane traffic is English only") {
		t.Error("a partial profile: the user's language or the lane default is missing")
	}
	for _, harness := range []string{"claude", "pi", "antigravity"} {
		withLanguage := mustRender(t, harness, "[language]\nuser = \"French\"\n")
		full := mustRender(t, harness, "[language]\nuser = \"French\"\nlane = \"English\"\n")
		if withLanguage != full {
			t.Errorf("%s: a partial profile does not keep the default lane language", harness)
		}
	}
}

func TestABadProfileIsRefused(t *testing.T) {
	for _, check := range [][2]string{
		{"[colour]\nx = 'y'\n", "unknown table [colour]"},
		{"[language]\nuser = 'French'\nreply = 'x'\n", "unknown key language.reply"},
		{"[language]\nuser = ''\n", "language.user must be a non-empty string"},
		{"[runtime]\nclaude = 3\n", "runtime.claude must be a non-empty string"},
		{"[runtime]\npi = '{{runtime.claude}}'\n", "runtime.pi must be"},
		{"language = 'French'\n", "unknown table [language]"},
		{"[language\n", "invalid TOML"},
	} {
		if result := render(t, "codex", check[0]); result.code == 0 || !strings.Contains(result.stderr, check[1]) {
			t.Errorf("%q: exit %d, %s", check[0], result.code, result.stderr)
		}
	}
}

// fakeContractRepo is a repository root holding only contracts/ with codex.md's text (and an empty common/).
func fakeContractRepo(t *testing.T, codex string) string {
	root := gokit.Home(t)
	writeFile(t, filepath.Join(root, "contracts/codex.md"), codex)
	if err := os.MkdirAll(filepath.Join(root, "contracts/common"), 0o755); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestAnUnknownProfileValueInATemplateFails(t *testing.T) {
	root := fakeContractRepo(t, "# X\nreply in {{language.reply}}\n")
	result := runSync(t, gokit.Home(t), []string{"LOOMATIC_REPO=" + root}, "render-contracts", "--print", "codex",
		"--profile", profileFile(t, ""))
	if result.code == 0 || !strings.Contains(result.stderr, "unknown profile value") {
		t.Errorf("exit %d: %s", result.code, result.stderr)
	}
}

func TestAnUnknownIncludeFails(t *testing.T) {
	root := fakeContractRepo(t, "# X\n{{common/missing.md}}\n")
	result := runSync(t, gokit.Home(t), []string{"LOOMATIC_REPO=" + root}, "render-contracts", "--print", "codex",
		"--profile", profileFile(t, ""))
	if result.code == 0 || !strings.Contains(result.stderr, "missing.md") {
		t.Errorf("exit %d: %s", result.code, result.stderr)
	}
}

const contractProfile = ".config/loomatic/profile.toml" // relative to the home

func TestBootstrapInstallsTheRenderWithTheHomeProfile(t *testing.T) {
	_, installed := contractTargets(t)
	for _, profile := range []string{"", bilingualProfile} {
		home := gokit.Home(t)
		if profile != "" {
			writeFile(t, filepath.Join(home, contractProfile), profile)
		}
		result := runSync(t, home, nil, "install", "--yes", "--skip-dependency-install", "--components",
			"pi,codex,claude,antigravity", "--home", home)
		if result.code != 0 {
			t.Fatalf("install: exit %d:\n%s%s", result.code, tail(result.stdout, 3000), tail(result.stderr, 3000))
		}
		for harness, relative := range installed {
			if readFile(t, filepath.Join(home, relative)) != mustRender(t, harness, profile) {
				t.Errorf("%s: the installed contract is not the render of the home's profile", relative)
			}
		}
		if check := runSync(t, home, nil, "render-contracts", "--installed", "--home", home); check.code != 0 {
			t.Errorf("render-contracts --installed: exit %d: %s%s", check.code, check.stdout, check.stderr)
		}
		if profile != "" {
			// A changed profile is drift until the next install renders it.
			writeFile(t, filepath.Join(home, contractProfile), "[language]\nuser = \"German\"\n")
			check := runSync(t, home, nil, "render-contracts", "--installed", "--home", home)
			for _, relative := range installed {
				if check.code == 0 || !strings.Contains(check.stdout+check.stderr, relative) {
					t.Errorf("a changed profile: %s is not reported (exit %d: %s%s)", relative, check.code, check.stdout, check.stderr)
				}
			}
		}
	}
}

func TestABadProfileStopsTheInstallBeforeAnyWrite(t *testing.T) {
	home := gokit.Home(t)
	writeFile(t, filepath.Join(home, contractProfile), "[language]\nreply = 'x'\n")
	for _, component := range []string{"pi", "codex", "claude", "antigravity"} {
		result := runSync(t, home, nil, "install", "--yes", "--skip-dependency-install", "--components", component, "--home", home)
		if result.code == 0 || !strings.Contains(result.stdout+result.stderr, "unknown key language.reply") {
			t.Errorf("%s: exit %d: %s%s", component, result.code, tail(result.stdout, 2000), tail(result.stderr, 2000))
		}
	}
	var files []string
	for _, path := range walkFiles(t, home, nil) {
		files = append(files, rel(t, home, path))
	}
	if !slices.Equal(files, []string{contractProfile}) {
		t.Errorf("the home holds %v", files)
	}
}
