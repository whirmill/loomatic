package repo

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
)

// Monitor starts processes bg-guard never sees (owner decision, #548). The real tree, not the installer's fixture copy.
func TestClaudeBaselineDeniesMonitor(t *testing.T) {
	var settings struct {
		Permissions struct {
			Deny []string `json:"deny"`
		} `json:"permissions"`
	}
	text := readFile(t, filepath.Join(repoRoot(t), "dotfiles/claude/.claude/settings.json"))
	if err := json.Unmarshal([]byte(text), &settings); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(settings.Permissions.Deny, "Monitor") {
		t.Errorf("permissions.deny = %v, want Monitor in it", settings.Permissions.Deny)
	}
}
