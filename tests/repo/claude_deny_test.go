package repo

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
)

type claudeSettings struct {
	Permissions struct {
		Deny []string `json:"deny"`
	} `json:"permissions"`
	EnabledPlugins      map[string]bool `json:"enabledPlugins"`
	SyncClaudeAiPlugins *bool           `json:"syncClaudeAiPlugins"`
}

// claudeBaseline is the real tree's settings, not the installer's fixture copy.
func claudeBaseline(t *testing.T) claudeSettings {
	t.Helper()
	var settings claudeSettings
	text := readFile(t, filepath.Join(repoRoot(t), "dotfiles/claude/.claude/settings.json"))
	if err := json.Unmarshal([]byte(text), &settings); err != nil {
		t.Fatal(err)
	}
	return settings
}

// Monitor starts processes bg-guard never sees (owner decision, #548).
func TestClaudeBaselineDeniesMonitor(t *testing.T) {
	settings := claudeBaseline(t)
	if !slices.Contains(settings.Permissions.Deny, "Monitor") {
		t.Errorf("permissions.deny = %v, want Monitor in it", settings.Permissions.Deny)
	}
}

// No easel mod, no cloud-session tools and no plugins synced from claude.ai (owner decision, #560).
func TestClaudeBaselineTurnsCloudExtrasOff(t *testing.T) {
	settings := claudeBaseline(t)
	if on, ok := settings.EnabledPlugins["cc-plugin-easel@builtin"]; !ok || on {
		t.Errorf("enabledPlugins = %v, want cc-plugin-easel@builtin false", settings.EnabledPlugins)
	}
	if !slices.Contains(settings.Permissions.Deny, "mcp__claude-code-remote") {
		t.Errorf("permissions.deny = %v, want mcp__claude-code-remote in it", settings.Permissions.Deny)
	}
	if sync := settings.SyncClaudeAiPlugins; sync == nil || *sync {
		t.Error("syncClaudeAiPlugins is not false")
	}
}
