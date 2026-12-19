package contracts

// The render's and the profile's mechanics on temporary sources (#311: ported from the former
// tests/repo/test_root_contracts.py, which imported the Python engine's render_contracts; the checks of the real
// contracts are tests/repo/root_contracts_test.go's, through `installer/sync render-contracts`).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeText(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The former test_root_contracts.py::test_a_bad_profile_is_refused
func TestABadProfileIsRefused(t *testing.T) {
	for _, item := range []struct{ text, words string }{
		{"[colour]\nx = 'y'\n", "unknown table [colour]"},
		{"[language]\nuser = 'French'\nreply = 'x'\n", "unknown key language.reply"},
		{"[language]\nuser = ''\n", "language.user must be a non-empty string"},
		{"[runtime]\nclaude = 3\n", "runtime.claude must be a non-empty string"},
		{"[runtime]\npi = '{{runtime.claude}}'\n", "runtime.pi must be"},
		{"language = 'French'\n", "unknown table [language]"},
		{"[language\n", "invalid TOML"},
	} {
		profile, err := ParseProfile(item.text, "profile")
		if err == nil || !strings.Contains(err.Error(), item.words) {
			t.Errorf("%q: %v %v, want %q", item.text, profile, err, item.words)
		}
	}
}

// The former test_root_contracts.py::test_profile_defaults_partial_values_and_the_example (the defaults and a partial
// profile)
func TestAPartialProfileKeepsTheOtherDefaults(t *testing.T) {
	empty, err := ParseProfile("", "profile")
	if err != nil || !profilesEqual(empty, Defaults) {
		t.Fatalf("empty profile: %v %v", empty, err)
	}
	partial, err := ParseProfile("[language]\nuser = \"French\"\n", "profile")
	if err != nil || partial["language"]["user"] != "French" || partial["language"]["lane"] != "English" ||
		!mapsEqual(partial["runtime"], Defaults["runtime"]) {
		t.Fatalf("partial profile: %v %v", partial, err)
	}
}

// The former test_root_contracts.py::test_an_unknown_profile_value_in_a_template_fails
func TestAnUnknownProfileValueInATemplateFails(t *testing.T) {
	source := t.TempDir()
	writeText(t, filepath.Join(source, "x.md"), "# X\nreply in {{language.reply}}\n")
	if text, err := Render("x", source, nil); err == nil || !strings.Contains(err.Error(), "unknown profile value") {
		t.Fatalf("rendered %q, %v", text, err)
	}
}

// The former test_root_contracts.py::test_an_unknown_include_fails
func TestAnUnknownIncludeFails(t *testing.T) {
	source := t.TempDir()
	writeText(t, filepath.Join(source, "x.md"), "# X\n{{common/missing.md}}\n")
	if text, err := Render("x", source, nil); err == nil || !os.IsNotExist(err) {
		t.Fatalf("rendered %q, %v", text, err)
	}
}

// The bilingual blocks and values follow the profile: what tests/repo/root_contracts_test.go's budget checks rely on.
func TestTheRenderFollowsTheProfile(t *testing.T) {
	source := t.TempDir()
	writeText(t, filepath.Join(source, "x.md"), "# X\n{{common/a.md}}\n{{if bilingual}}two: {{language.user}}\n"+
		"{{unless bilingual}}one: {{language.user}}\n")
	writeText(t, filepath.Join(source, "common/a.md"), "shared\n\n")
	bilingual, _ := ParseProfile("[language]\nuser = \"French\"\n", "profile")
	for profile, want := range map[*Profile]string{nil: "# X\nshared\none: English\n",
		&bilingual: "# X\nshared\ntwo: French\n"} {
		var values Profile
		if profile != nil {
			values = *profile
		}
		if text, err := Render("x", source, values); err != nil || text != want {
			t.Errorf("render %v: %q %v, want %q", values, text, err, want)
		}
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if b[key] != value {
			return false
		}
	}
	return true
}

func profilesEqual(a, b Profile) bool {
	if len(a) != len(b) {
		return false
	}
	for table, values := range a {
		if !mapsEqual(values, b[table]) {
			return false
		}
	}
	return true
}
