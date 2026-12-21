package repo

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

// Rex's dark theme is Merino Dark (owner decision, #379): every terminal program the repository configures follows
// it, through its own copy of the palette or the terminal's. The real tree, not the installer's fixture copies.
const merinoBackground = "#0D1117"

func TestTerminalProgramsFollowRexMerinoDark(t *testing.T) {
	root := repoRoot(t)
	decodeTOML := func(rel string) map[string]any {
		t.Helper()
		var value map[string]any
		if _, err := toml.Decode(readFile(t, filepath.Join(root, rel)), &value); err != nil {
			t.Fatalf("%s: %v", rel, err)
		}
		return value
	}
	decodeJSON := func(rel string) map[string]any {
		t.Helper()
		var value map[string]any
		if err := json.Unmarshal([]byte(readFile(t, filepath.Join(root, rel))), &value); err != nil {
			t.Fatalf("%s: %v", rel, err)
		}
		return value
	}
	table := func(value map[string]any, key string) map[string]any {
		t.Helper()
		inner, _ := value[key].(map[string]any)
		return inner
	}

	// Rex itself: the setting takes the theme's name (an id resets Rex to its default).
	if got := table(decodeTOML("dotfiles/rex/.config/rex/app-settings.toml"), "mac")["themes.dark.palette"]; got != "Merino Dark" {
		t.Errorf("Rex's dark theme = %v, want Merino Dark", got)
	}

	// Neovim: the managed colorscheme, Merino Dark's background.
	core := readFile(t, filepath.Join(root, "dotfiles/nvim/.config/nvim/lua/loomatic/plugins/core.lua"))
	colors := readFile(t, filepath.Join(root, "dotfiles/nvim/.config/nvim/colors/merino-dark.lua"))
	if !strings.Contains(core, "vim.cmd.colorscheme 'merino-dark'") || !strings.Contains(colors, "base = '"+merinoBackground+"'") ||
		!strings.Contains(colors, "vim.g.colors_name = 'merino-dark'") {
		t.Error("Neovim does not select the merino-dark colorscheme on Merino Dark's background")
	}

	// Pi: the settings select the managed theme, painted on Merino Dark's canvas.
	if got := decodeJSON("dotfiles/pi/.pi/agent/settings.json")["theme"]; got != "merino-dark" {
		t.Errorf("Pi's theme = %v, want merino-dark", got)
	}
	pi := decodeJSON("dotfiles/pi/.pi/agent/themes/merino-dark.json")
	if pi["name"] != "merino-dark" || table(pi, "vars")["canvas"] != merinoBackground {
		t.Errorf("Pi's merino-dark theme: name %v, canvas %v", pi["name"], table(pi, "vars")["canvas"])
	}

	// Claude Code: a custom theme file and the settings selecting it.
	if got := decodeJSON("dotfiles/claude/.claude/settings.json")["theme"]; got != "custom:merino-dark" {
		t.Errorf("Claude Code's theme = %v, want custom:merino-dark", got)
	}
	claude := decodeJSON("dotfiles/claude/.claude/themes/merino-dark.json")
	if claude["base"] != "dark" || table(claude, "overrides")["inverseText"] != merinoBackground {
		t.Errorf("Claude Code's merino-dark theme: base %v, overrides %v", claude["base"], claude["overrides"])
	}

	// Posting: the managed user theme (Posting 2.11 drops Textual's textual-ansi), synced to its theme directory.
	if !strings.Contains(readFile(t, filepath.Join(root, postingConfig)), "\ntheme: merino-dark\n") {
		t.Error("Posting does not select merino-dark")
	}
	posting := readFile(t, filepath.Join(root, "dotfiles/posting/themes/merino-dark.yaml"))
	if !strings.Contains(posting, "\nname: merino-dark\n") || !strings.Contains(posting, "\nbackground: \""+merinoBackground+"\"\n") {
		t.Error("Posting's merino-dark theme lacks its name or Merino Dark's background")
	}
	if !strings.Contains(readFile(t, filepath.Join(root, "installer/manifest.toml")),
		"source = \"dotfiles/posting/themes/merino-dark.yaml\"\ntarget = \"~/.local/share/posting/themes/merino-dark.yaml\"") {
		t.Error("the posting component does not sync its merino-dark theme")
	}

	// The terminal's own palette: Codex's code highlighting and Herdr's interface.
	if got := table(decodeTOML("dotfiles/codex/.codex/config.toml"), "tui")["theme"]; got != "ansi" {
		t.Errorf("Codex's tui.theme = %v, want ansi", got)
	}
	if got := table(decodeTOML("dotfiles/herdr/.config/herdr/config.toml"), "theme")["name"]; got != "terminal" {
		t.Errorf("Herdr's theme = %v, want terminal", got)
	}
}
