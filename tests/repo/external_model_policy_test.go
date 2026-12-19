package repo

// The port of test_external_model_policy.py (#312): Codex's skill selection enables no Claude, Anthropic, Gemini or
// Antigravity integration, and zsh has no tmux-agent wrappers. Claude Code itself is a first-class harness with its own
// component; this only keeps other providers' integrations out of the Codex baseline.

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

var (
	forbiddenProviders = regexp.MustCompile(`(?i)claude|anthropic|gemini|antigravity`)
	forbiddenWrappers  = regexp.MustCompile(`(?i)codext|codex-tmux|CODEX_TMUX_AGENT|agent-team`)
)

// firstForbidden is the first forbidden token of a text, with its line number, or "".
func firstForbidden(text string, pattern *regexp.Regexp) string {
	location := pattern.FindStringIndex(text)
	if location == nil {
		return ""
	}
	return fmt.Sprintf("line %d: %q", strings.Count(text[:location[0]], "\n")+1, text[location[0]:location[1]])
}

func TestNoForbiddenIntegration(t *testing.T) {
	for _, check := range []struct {
		relative string
		pattern  *regexp.Regexp
	}{{"skills/selection.toml", forbiddenProviders}, {"dotfiles/zsh/.zshrc", forbiddenWrappers}} {
		if found := firstForbidden(readRepo(t, check.relative), check.pattern); found != "" {
			t.Errorf("%s: Codex selection enables another provider's integration (%s)", check.relative, found)
		}
	}
}

func TestPatternsCatchEachToken(t *testing.T) {
	for _, check := range []struct {
		text    string
		pattern *regexp.Regexp
	}{
		{`enabled = ["Claude-api"]`, forbiddenProviders},
		{"# anthropic", forbiddenProviders},
		{"gemini-cli", forbiddenProviders},
		{"antigravity", forbiddenProviders},
		{"alias codext=codex", forbiddenWrappers},
		{"codex-tmux() {}", forbiddenWrappers},
		{"export codex_tmux_agent=1", forbiddenWrappers},
		{"agent-team start", forbiddenWrappers},
	} {
		if firstForbidden("ok\n"+check.text+"\n", check.pattern) == "" {
			t.Errorf("%q: not caught", check.text)
		}
		if found := firstForbidden("codex = true\n", check.pattern); found != "" {
			t.Errorf("a clean line caught: %s", found)
		}
	}
}
