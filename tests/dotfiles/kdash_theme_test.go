package dotfiles

// The kdash theme kubernetes-azure seeds (#610): only kdash 2.1.2's theme keys, colours it parses, sofka 0.44.1's
// default palette (Catppuccin Mocha, src/theme.rs) on its slots; the installer fixture holds the same file.

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

// kdashCustomThemeSlots is kdash 2.1.2's CustomThemeConfig (src/ui/theme.rs, deny_unknown_fields: an unknown key makes
// kdash drop the whole config.yaml for its defaults).
var kdashCustomThemeSlots = []string{"base", "is_dark", "bg", "fg", "accent", "secondary", "label", "muted", "success",
	"warning", "error", "highlight", "on_accent"}

func TestTheKdashThemeIsSofkasPaletteOnKdashsSlots(t *testing.T) {
	text := readFile(t, repoPath(t, "dotfiles/kdash/.config/kdash/config.yaml"))
	if fixture := readFile(t, repoPath(t, "tools/installer/internal/fixture/testdata/tree/dotfiles/kdash/.config/kdash/config.yaml")); fixture != text {
		t.Fatal("the installer fixture's kdash theme differs from dotfiles/kdash")
	}
	top, theme := map[string]string{}, map[string]string{}
	entry := regexp.MustCompile(`^( *)([a-z_]+): *(.*?)(?: +#.*)?$`)
	section := ""
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		match := entry.FindStringSubmatch(line)
		if match == nil {
			t.Fatalf("not a key: value line: %q", line)
		}
		// A value is bare or one double-quoted string: an unbalanced or inner quote is a YAML error kdash would answer
		// by dropping the whole config.
		value := match[3]
		if strings.HasPrefix(value, `"`) || strings.HasSuffix(value, `"`) {
			inner, quoted := strings.CutPrefix(value, `"`)
			inner, closed := strings.CutSuffix(inner, `"`)
			if !quoted || !closed || len(value) < 2 || strings.Contains(inner, `"`) {
				t.Fatalf("unbalanced quotes: %q", line)
			}
			value = inner
		} else if strings.Contains(value, `"`) {
			t.Fatalf("a quote inside a bare value: %q", line)
		}
		switch {
		case match[1] == "":
			top[match[2]], section = value, match[2]
		case match[1] == "  " && section == "custom_theme":
			if _, seen := theme[match[2]]; seen {
				t.Fatalf("custom_theme.%s twice", match[2])
			}
			theme[match[2]] = value
		default:
			t.Fatalf("outside custom_theme: %q", line)
		}
	}
	if len(top) != 2 || top["default_theme"] != "custom" || top["custom_theme"] != "" {
		t.Fatalf("top-level keys %v: the theme only, started on", top)
	}
	hex := regexp.MustCompile(`^#[0-9a-f]{6}$`)
	for key, value := range theme {
		if !slices.Contains(kdashCustomThemeSlots, key) {
			t.Errorf("custom_theme.%s is no kdash 2.1.2 slot", key)
		}
		if key != "base" && key != "is_dark" && value != "reset" && !hex.MatchString(value) {
			t.Errorf("custom_theme.%s = %q: not a #rrggbb colour", key, value)
		}
	}
	// sofka's role -> its Mocha swatch -> kdash's slot.
	want := map[string]string{
		"base": "macchiato", "is_dark": "true", "bg": "reset", // sofka inherits the terminal's background
		"fg":        "#cdd6f4", // text
		"accent":    "#cba6f7", // mauve: border
		"highlight": "#b4befe", // lavender: border_focused
		"secondary": "#94e2d5", // teal: title
		"label":     "#f9e2af", // yellow: header_row
		"muted":     "#7f849c", // overlay1: dim
		"success":   "#a6e3a1", // green: healthy status
		"warning":   "#fab387", // peach: transitional row
		"error":     "#f38ba8", // red: failures
		"on_accent": "#1e1e2e", // base: text over a coloured bar
	}
	for key, value := range want {
		if theme[key] != value {
			t.Errorf("custom_theme.%s = %q, not sofka's %q", key, theme[key], value)
		}
	}
	if len(theme) != len(want) {
		t.Errorf("custom_theme sets %d slots, not %d", len(theme), len(want))
	}
}
