package contracts

// The home's contract profile is read as Python's Path.read_text(): universal newlines (CRLF and a lone CR are
// line ends), so a profile saved with either loads as the Python loads it.

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

func TestLoadProfileReadsUniversalNewlines(t *testing.T) {
	for name, text := range map[string]string{"crlf": "[language]\r\nuser = \"Italian\"\r\n",
		"cr": "[language]\ruser = \"Italian\"\r", "lf": "[language]\nuser = \"Italian\"\n"} {
		path := filepath.Join(t.TempDir(), "profile.toml")
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		profile, err := LoadProfile(path)
		if err != nil || profile["language"]["user"] != "Italian" || profile["language"]["lane"] != "English" {
			t.Errorf("%s: %v %v", name, profile, err)
		}
	}
}

// Bytes that are not UTF-8 are refused (Python's read_text raises UnicodeDecodeError), never loaded.
func TestLoadProfileRefusesInvalidUTF8(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profile.toml")
	if err := os.WriteFile(path, []byte("[language]\nuser = \"\xff\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if profile, err := LoadProfile(path); err == nil {
		t.Errorf("loaded %v", profile)
	}
}
