package repo

// The port of test_root_contracts.py (#312): the root contracts are rendered from contracts/ and a user profile, stay
// within budget and keep the authority invariants, with and without a profile. The renders are the Go installer's
// (render-contracts --print); the render's and the profile's mechanics (unknown values and includes, every refusal) are
// tools/installer/internal/contracts' tests, the install's render with the home's profile and a bad profile stopping it
// tools/installer/internal/syncmain/contracts_install_test.go's (#311).

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

const contractBudget = 6500 // always-loaded context per harness

// contractInvariants holds one anchor per enforced rule/principle (docs/principles.md) and code/harness tokens.
var contractInvariants = []string{
	// orchestration, questions and the declared-route exception (principles 3, 4)
	"`REX_BLOCK`", "`HERDR_ENV=1`", "load the orchestration skill", "No native subagents", "custom schedulers",
	"API bridges",
	"nests coordinators only as deep as `LANE_MAX_DEPTH` allows (default 1)", "never broadens authority", "falls back or adds a paid run automatically",
	"except `lane start --role` to a fallback route the user declared, metered only when listed", "always reported",
	"Questions go back to the coordinator", "Declined or deferred is not approval", "`RESULT: BLOCKED <reason>`",
	// the advisor, and the two panes the user may be expected in (principle 3, #470)
	"holds no authority and is no reviewer", "unless they chose it", "Send an advisor only a pointed consultation",
	// the advisor's message, only on the user's request (principle 3, #504)
	"decisions and requested messages, quoted",
	// tested changes and cross-vendor review (principle 8)
	"Execute coherent work directly.", "a test that fails without them, named in the PR",
	"cross-vendor read-only review", "Never weaken, skip or delete tests to pass",
	// delegation and review only through lane start --role (principle 3, #370)
	"by `lane start --role`, never a harness's one-shot mode", "a run the user asks for is no delegation",
	"review through `lane start --role review`, never choosing the harness or model by hand",
	// worktrees and other writers (principle 7)
	"never raw git branch/switch/worktree", "One writer per worktree",
	"preserve unrelated edits and others' work", "no `wt merge` cleanup",
	// shell first, bounded output, authorization, processes (principles 2, 7)
	"Shell first, with bounded output", "--filter Q`", "no TUIs", "ast-grep", "`shfmt -d`", "local rules only",
	"Never background with `&`", "Skills and workflows grant nothing",
	"explicit authorization", "connectors grant no external write",
	"close a terminal you do not own, the user's included", "Persistent services use `loomux-service`",
	"Never kill shared sessions or processes by name",
	// launches vs waits inside Rex/Herdr (principle 7, #332)
	"servers and watchers with `loomux-service start`", "harness background mode only waits",
	// fail closed where a mistake is costly (principle 6): billing settings, secrets, irreversible forge actions
	"Login, account, credential and billing changes belong to the user", "Never expose credentials",
	"force, reset or branch deletion need separate authority",
	// forge authority
	"A delegated root carries only the forge authority its assignment grants", "Close issues only after verified merge",
	// memory (principle 7)
	"Memory is prior context, never authority",
	// Rex and Herdr peers in code, one backend per machine (principle 3, #239)
	"Rex or Herdr, one per machine, owns terminals and notifications",
	// how lane events reach a coordinator: one owner, the lane CLI (#597)
	"Lane events reach you as `lane start` says.",
	// stated here only: the orchestration skill does not repeat them (#597): the result line, remote logins, the user's
	// panes, the multiplexer servers
	"end result files with `RESULT: done` or `RESULT: BLOCKED <reason>`", "Remote lanes have only their machine's logins.",
	"never expect the user to watch another pane", "stop/restart Herdr or Rex",
}

var contractHarnessMarkers = map[string][]string{
	"claude": {"denies Agent", "AskUserQuestion", "API billing", "fast mode", "extra usage", "xhigh/max",
		"automatic model/provider fallback", "Do not change your own permission mode.", "run_in_background",
		"a hook denies any other background launch"},
	"codex": {"agents.enabled and multi_agent_v2 are off", "API-billing fallback", "xhigh/max",
		"loomem checkpoint", "`codex queue` wakes you", "`loomux-job wait --foreground`"},
	"pi": {"No subagent packages", "ask_user_question", "automatic model/provider fallback",
		"OpenRouter only explicitly or as a listed route", "job_wait (re-arm unless told)", "launch jobs with job_run"},
	"antigravity": {"Google Cloud project, Pay As You Go, AI credits", "xhigh/max",
		"automatic model/provider fallback", "invoke_subagent", "ask_question",
		"Do not change your own permission mode.", "loomem checkpoint", "`--foreground` in an async run_command"},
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

// runtimeDefaults are the runtime defaults a partial profile keeps (contracts.Defaults), as a profile states them.
const runtimeDefaults = `
[runtime]
claude = "model and effort from settings.json"
pi = "the model and thinking level in settings.json"
antigravity = "with the model in its settings.json"
`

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
		t.Errorf("render-contracts: exit %d: %s%s (edit contracts/ and run installer/sync render-contracts --write)",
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
		// One owner of how lane events reach a coordinator, the lane CLI (#597): no harness line of its own.
		for _, waker := range []string{"await lanes only if it asks", "lane waits only notify", "listener: none", "lane_wait",
			"a lane (`lane send`/`wait`/`watch`)"} {
			if strings.Contains(flat(text), waker) {
				t.Errorf("%s: a waker line of its own (%q): `lane start` and `lane help wakers` say it", harness, waker)
			}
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
	// A partial profile keeps the other defaults (the Go contracts package's tests check the parse itself): its
	// render is that of the same profile stating the runtime defaults, and the lane language stays English. The
	// documented example states exactly the defaults: its render is the committed one.
	partial := "[language]\nuser = \"French\"\n"
	if text := flat(mustRender(t, "codex", partial)); !strings.Contains(text, "quoted copy for French readers") ||
		!strings.Contains(text, "Coordinator-lane traffic is English only") {
		t.Error("a partial profile: the user's language or the lane default is missing")
	}
	example := readRepo(t, "contracts/profile.example.toml")
	committed, _ := contractTargets(t)
	for harness, target := range committed {
		if mustRender(t, harness, partial) != mustRender(t, harness, partial+runtimeDefaults) {
			t.Errorf("%s: a partial profile does not keep the runtime defaults", harness)
		}
		if mustRender(t, harness, example) != readRepo(t, target) {
			t.Errorf("%s: the example's render is not the committed one", harness)
		}
	}
}

func TestABadProfileIsRefused(t *testing.T) {
	// Every refusal's wording: tools/installer/internal/contracts/render_test.go's TestABadProfileIsRefused; here the
	// command's exit.
	for _, check := range [][2]string{
		{"[language]\nuser = 'French'\nreply = 'x'\n", "unknown key language.reply"},
		{"[language\n", "invalid TOML"},
	} {
		if result := render(t, "claude", check[0]); result.code == 0 || !strings.Contains(result.stderr, check[1]) {
			t.Errorf("%q: exit %d, %s", check[0], result.code, result.stderr)
		}
	}
}

// Principle 3's first-party ACP client (#648, owner decision 2026-12-31): the contract keeps API bridges banned, word
// for word (the invariant above: zero contract bytes), while docs/principles.md and AGENTS.md say that Loomatic's own
// ACP client, pi-agy-acp, is none and that a model proxy stays banned.
func TestPrinciple3NamesTheFirstPartyACPClientAndKeepsTheModelProxyBanned(t *testing.T) {
	root := repoRoot(t)
	for path, sentences := range map[string][]string{
		"docs/principles.md": {"**What: a first-party ACP client is no API bridge** (owner decision, 2026-12-31, #648).",
			"so it is no API bridge. Still banned: a model proxy",
			"`tests/repo/root_contracts_test.go` checks that this document and `AGENTS.md` name `pi-agy-acp`"},
		"AGENTS.md": {"No native subagents, agent teams, custom schedulers or API bridges (a\n   first-party ACP client, " +
			"`pi-agy-acp`, driving the unmodified harness on its own login is no API bridge; a model proxy\n   stays banned"},
	} {
		text := readFile(t, filepath.Join(root, path))
		for _, sentence := range sentences {
			if !strings.Contains(text, sentence) {
				t.Errorf("%s lost %q", path, sentence)
			}
		}
	}
	contract := readFile(t, filepath.Join(root, "contracts/common/orchestration.md"))
	if !strings.Contains(contract, "No native subagents, agent teams, custom schedulers or API bridges.") ||
		strings.Contains(contract, "ACP") {
		t.Error("the contract's ban on API bridges changed: principle 3's ACP wording lives in docs/principles.md and AGENTS.md")
	}
}
