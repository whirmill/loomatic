package repo

// The port of test_codex_rules_seed.py (#312): the Codex rules seed (~/.codex/rules/default.rules, written only when
// missing) allows read-mostly commands of the toolbelt and the forge only, no rule for one vendor account or service
// CLI a public user may not have.

import (
	"encoding/json"
	"regexp"
	"slices"
	"testing"
)

var (
	seedRule  = regexp.MustCompile(`prefix_rule\(pattern=(\[[^\]]*\])`)
	seedTools = []string{"rg", "jq", "fzf", "git", "gh", "docker"}
)

func TestTheSeedAllowsOnlyToolbeltAndForgeReads(t *testing.T) {
	text := readRepo(t, "dotfiles/codex/.codex/rules/default.rules")
	matches := seedRule.FindAllStringSubmatch(text, -1)
	if len(matches) == 0 {
		t.Fatal("the seed has no prefix_rule")
	}
	var outside []string
	for _, match := range matches {
		var pattern []string
		// The seed's patterns are lists of double-quoted strings: JSON reads them as Python's literal_eval does.
		if err := json.Unmarshal([]byte(match[1]), &pattern); err != nil || len(pattern) == 0 {
			t.Fatalf("a pattern that is no list of strings: %s (%v)", match[1], err)
		}
		if !slices.Contains(seedTools, pattern[0]) && !slices.Contains(outside, pattern[0]) {
			outside = append(outside, pattern[0])
		}
	}
	slices.Sort(outside)
	if len(outside) > 0 {
		t.Errorf("rules for commands outside the toolbelt and the forge: %v", outside)
	}
}
