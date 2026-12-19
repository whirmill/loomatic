// Package harness is the one registry of the AI harnesses the installer configures (#239, stage 15) and the settings
// merger's shared primitives (the Python's harness/registry.py and harness/merge.py).
//
// The installer's tables are projections of the registry (render_contracts' targets, the skill selection's targets,
// billing's harnesses, the overlay's billing dependents, Herdr's targets and writes, Rex's agents) and the harness
// installers take their paths from it. Antigravity has three names, all kept: antigravity (the installer key),
// antigravity-cli (Herdr's integration target) and agy (its command and mux's lane kind).
package harness

// Harness is one AI harness.
type Harness struct {
	Key               string   // the installer key: the component, contracts/<key>.md, the billing table
	Label             string   // as the install log and doctor name it
	LaneKind          string   // loomux's lane kind (tools/loomux)
	Contract          string   // the rendered root contract, a repository path (render_contracts)
	InstalledContract string   // where the installer installs it, relative to the home
	Skills            string   // the root of the exact shared skill copies ("": Codex mirrors whole directories)
	Settings          string   // the settings file the installer merges, relative to the home
	SettingsSource    string   // its managed baseline, a repository path
	Hooks             string   // the JSON hook file the installer merges ("": Pi's hooks are extensions)
	Billing           bool     // a table of its own in ~/.config/loomatic/billing.local.toml
	RexAgent          bool     // an agent of `rex skill setup`
	HerdrTarget       string   // its `herdr integration install` target
	HerdrHome         string   // the directory that says it is set up in a home, for Herdr's step
	HerdrWrites       []string // what that Herdr install writes (its hook and the file registering it)
}

var (
	Claude = Harness{
		Key: "claude", Label: "Claude", LaneKind: "claude",
		Contract: "dotfiles/claude/.claude/CLAUDE.md", InstalledContract: ".claude/CLAUDE.md",
		Skills:   ".claude/skills",
		Settings: ".claude/settings.json", SettingsSource: "dotfiles/claude/.claude/settings.json",
		Hooks:   ".claude/settings.json",
		Billing: true, RexAgent: true,
		HerdrTarget: "claude", HerdrHome: ".claude",
		HerdrWrites: []string{".claude/hooks/herdr-agent-state.sh", ".claude/settings.json"},
	}
	Codex = Harness{
		Key: "codex", Label: "Codex", LaneKind: "codex",
		Contract: "dotfiles/codex/.codex/AGENTS.md", InstalledContract: ".codex/AGENTS.md",
		Settings: ".codex/config.toml", SettingsSource: "dotfiles/codex/.codex/config.toml",
		Hooks:   ".codex/hooks.json",
		Billing: false, RexAgent: true, // Codex keeps its own ~/.codex/config.local.toml
		HerdrTarget: "codex", HerdrHome: ".codex",
		HerdrWrites: []string{".codex/herdr-agent-state.sh", ".codex/hooks.json", ".codex/config.toml"},
	}
	Pi = Harness{
		Key: "pi", Label: "Pi", LaneKind: "pi",
		Contract: "dotfiles/pi/.pi/agent/AGENTS.md", InstalledContract: ".pi/agent/AGENTS.md",
		Skills:   ".pi/agent/skills",
		Settings: ".pi/agent/settings.json", SettingsSource: "dotfiles/pi/.pi/agent/settings.json",
		Billing: false, RexAgent: true,
		HerdrTarget: "pi", HerdrHome: ".pi/agent",
		HerdrWrites: []string{".pi/agent/extensions/herdr-agent-state.ts"},
	}
	Antigravity = Harness{
		Key: "antigravity", Label: "Antigravity", LaneKind: "agy",
		Contract: "dotfiles/antigravity/.gemini/GEMINI.md", InstalledContract: ".gemini/GEMINI.md",
		Skills:         ".gemini/config/skills",
		Settings:       ".gemini/antigravity-cli/settings.json",
		SettingsSource: "dotfiles/antigravity/.gemini/antigravity-cli/settings.json",
		Hooks:          ".gemini/config/hooks.json",
		Billing:        true, RexAgent: false, // Rex does not support Antigravity (rex_agents' antigravity stub)
		HerdrTarget: "antigravity-cli", HerdrHome: ".gemini/config",
		HerdrWrites: []string{".gemini/config/hooks/herdr-agent-state.sh", ".gemini/config/hooks.json"},
	}
)

// Harnesses is every harness, in the order the installer's tables list them.
var Harnesses = []Harness{Claude, Codex, Pi, Antigravity}

// ByKey returns the harness with that key.
func ByKey(key string) (Harness, bool) {
	for _, harness := range Harnesses {
		if harness.Key == key {
			return harness, true
		}
	}
	return Harness{}, false
}
