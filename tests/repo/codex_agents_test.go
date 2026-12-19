package repo

// test_codex_agents.py's twin, with check_codex_agents.py's source checks (its runtime model check is the installer's
// runtime probe): no generated snapshots or agent-policies tree, a rendered AGENTS.md within budget carrying the Codex
// orchestration markers, and personality = "none".

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// codexAgentsMarkers are the Codex-specific invariants; shared ones are root_contracts_test.go's.
var codexAgentsMarkers = []string{"Root-only orchestration", "orchestration skill",
	"multi_agent and multi_agent_v2 are off", "One writer per worktree"}

const codexAgentsMaxBytes = 6400

const codexDir = "dotfiles/codex/.codex"

func codexAgentsSourceProblems(t testing.TB, root string) []string {
	t.Helper()
	var found []string
	generated := filepath.Join(root, codexDir, "generated")
	agents := filepath.Join(root, codexDir, "AGENTS.md")
	if exists(generated) {
		found = append(found, "Versioned generated Codex snapshots are no longer allowed: "+generated)
	}
	if !isFile(agents) {
		return append(found, "Missing AGENTS.md: "+agents)
	}
	raw := readFile(t, agents)
	if len(raw) >= codexAgentsMaxBytes {
		found = append(found, fmt.Sprintf("global AGENTS.md must remain below %d B", codexAgentsMaxBytes))
	}
	var missing []string
	for _, marker := range codexAgentsMarkers {
		if !strings.Contains(flat(raw), marker) {
			missing = append(missing, marker)
		}
	}
	if len(missing) > 0 {
		found = append(found, "AGENTS.md missing orchestration markers: "+strings.Join(missing, ", "))
	}
	if exists(filepath.Join(root, codexDir, "agent-policies")) {
		found = append(found, "agent-policies/ is retired: Codex instructions live in contracts/ (rendered AGENTS.md)")
	}
	config := tomlText(t, readFile(t, filepath.Join(root, codexDir, "config.toml")), "config.toml")
	if personality, _ := config["personality"].(string); personality != "none" {
		found = append(found, fmt.Sprintf("Portable baseline must set personality = \"none\", got %s", pyValue(config["personality"])))
	}
	return found
}

// pyValue is Python's repr of a TOML scalar as the checks' messages show it ('text', None, True, 3).
func pyValue(value any) string {
	switch value := value.(type) {
	case nil:
		return "None"
	case string:
		return pyRepr(value)
	case bool:
		if value {
			return "True"
		}
		return "False"
	}
	return fmt.Sprint(value)
}

// codexCopy is a temporary root holding copies of the Codex contract and baseline.
func codexCopy(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, name := range []string{"AGENTS.md", "config.toml"} {
		copyFile(t, filepath.Join(repoRoot(t), codexDir, name), filepath.Join(root, codexDir, name))
	}
	return root
}

func containsPart(problems []string, part string) bool {
	return slices.ContainsFunc(problems, func(problem string) bool { return strings.Contains(problem, part) })
}

func TestRepositoryCodexContractAndBaselineHold(t *testing.T) {
	if problems := codexAgentsSourceProblems(t, repoRoot(t)); len(problems) > 0 {
		t.Errorf("%v", problems)
	}
}

func TestCopiedCodexSourcesPass(t *testing.T) {
	if problems := codexAgentsSourceProblems(t, codexCopy(t)); len(problems) > 0 {
		t.Errorf("%v", problems)
	}
}

func TestGeneratedSnapshotsAndAgentPoliciesAreRetired(t *testing.T) {
	root := codexCopy(t)
	for _, name := range []string{"generated", "agent-policies"} {
		if err := os.Mkdir(filepath.Join(root, codexDir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	problems := codexAgentsSourceProblems(t, root)
	if !containsPart(problems, "generated Codex snapshots") || !containsPart(problems, "agent-policies/ is retired") {
		t.Errorf("%v", problems)
	}
}

func TestMissingCodexContract(t *testing.T) {
	root := codexCopy(t)
	if err := os.Remove(filepath.Join(root, codexDir, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	if problems := codexAgentsSourceProblems(t, root); !containsPart(problems, "Missing AGENTS.md") {
		t.Errorf("%v", problems)
	}
}

func TestCodexContractBudget(t *testing.T) {
	root := codexCopy(t)
	contract := filepath.Join(root, codexDir, "AGENTS.md")
	writeFile(t, contract, readFile(t, contract)+strings.Repeat("x", codexAgentsMaxBytes))
	if problems := codexAgentsSourceProblems(t, root); !containsPart(problems, "below 6400 B") {
		t.Errorf("%v", problems)
	}
}

func TestEachOrchestrationMarkerIsRequired(t *testing.T) {
	for _, marker := range codexAgentsMarkers {
		root := codexCopy(t)
		contract := filepath.Join(root, codexDir, "AGENTS.md")
		text := flat(readFile(t, contract))
		if !strings.Contains(text, marker) {
			t.Fatalf("the contract lacks %q", marker)
		}
		writeFile(t, contract, strings.ReplaceAll(text, marker, "-"))
		if problems := codexAgentsSourceProblems(t, root); !slices.Contains(problems, "AGENTS.md missing orchestration markers: "+marker) {
			t.Errorf("%s: %v", marker, problems)
		}
	}
}

func TestPersonalityNone(t *testing.T) {
	root := codexCopy(t)
	config := filepath.Join(root, codexDir, "config.toml")
	text := readFile(t, config)
	if !strings.Contains(text, `personality = "none"`) {
		t.Fatal(`the baseline lacks personality = "none"`)
	}
	writeFile(t, config, strings.ReplaceAll(text, `personality = "none"`, `personality = "pragmatic"`))
	problems := codexAgentsSourceProblems(t, root)
	if !slices.ContainsFunc(problems, func(problem string) bool {
		return strings.Contains(problem, "personality") && strings.Contains(problem, "'pragmatic'")
	}) {
		t.Errorf("%v", problems)
	}
}
