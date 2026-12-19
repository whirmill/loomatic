package repo

// The port of test_codex_sources.py (#312): the repository's Codex sources hold, checked by the Go installer's Codex
// diagnostics (#311: their logic and its tests are Go, tools/installer/internal/checks/codex*.go; this repository-level
// test runs their source halves on the real trees as `installer/sync check NAME`): the rendered AGENTS.md and the
// baseline (check_codex_agents.py), the plugin baseline, no global MCP server and the skills' ownership
// (check_codex_plugins.py --source-only), the selected workflow skills, the retired paths and the baseline's skill
// policy (check_codex_skills.py --source-only).

import (
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestTheRepositoryCodexSourcesHold(t *testing.T) {
	for _, check := range []struct {
		name   string
		probe  []string
		passed string
	}{
		{"agents", []string{"check_codex_agents.py"},
			"[check_codex_agents] Validated root-only Codex instructions and routing policy"},
		{"plugins", []string{"check_codex_plugins.py", "--source-only"},
			"[check_codex_plugins] Codex plugin checks passed within reported source coverage"},
		{"skills", []string{"check_codex_skills.py", "--source-only"},
			"[check_codex_skills] Selected source skills and orchestration contracts passed"},
	} {
		t.Run(check.name, func(t *testing.T) {
			result := runSync(t, gokit.Home(t), nil, append([]string{"check"}, check.probe...)...)
			if result.code != 0 || strings.TrimSpace(result.stdout) != check.passed || result.stderr != "" {
				t.Errorf("check %s: exit %d, %q, %q", strings.Join(check.probe, " "), result.code, result.stdout, result.stderr)
			}
		})
	}
}
