package checks

// test_check_mise_pins.py: the runtime checks' pins come from installer/mise.toml in either form the installer reads
// (a plain "x.y.z" entry or a table with its version). check_provider_smoke.py's pin stays with its Python test (the
// probe stays Python until the mux unit's port).

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

var pinKeys = map[string]string{"check_claude_runtime.py": "aqua:anthropics/claude-code",
	"check_rex_runtime.py": "http:rex", "check_antigravity_runtime.py": "http:antigravity-cli",
	"check_worktrunk_runtime.py": "aqua:max-sixty/worktrunk"}

const pinVersion = "9.8.7"

func tomlValue(value any) string {
	switch typed := value.(type) {
	case string:
		return `"` + strings.ReplaceAll(strings.ReplaceAll(typed, `\`, `\\`), `"`, `\"`) + `"`
	case []any:
		var parts []string
		for _, item := range typed {
			parts = append(parts, tomlValue(item))
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case bool:
		if typed {
			return "true"
		}
		return "false"
	case *py.Object:
		var parts []string
		for _, key := range typed.Keys() {
			parts = append(parts, fmt.Sprintf(`"%s" = %s`, key, tomlValue(typed.Value(key))))
		}
		return "{ " + strings.Join(parts, ", ") + " }"
	}
	return py.Str(value)
}

// miseToml is the checks' keys at pinVersion, each in the checkout's form, or (flipped) in the other one.
func miseToml(t *testing.T, flipped bool) string {
	data, err := os.ReadFile(filepath.Join(fixture.Checkout(), "installer/mise.toml"))
	if err != nil {
		t.Fatal(err)
	}
	table, err := py.LoadsTOML(string(data))
	if err != nil {
		t.Fatal(err)
	}
	tools := py.Dict(table.Value("tools"))
	lines := []string{"[tools]"}
	for _, key := range pinKeys {
		entry, isTable := tools.Value(key).(*py.Object)
		if isTable != flipped {
			options := py.NewObject()
			if isTable {
				options = entry.Copy()
			}
			options.Set("version", pinVersion)
			lines = append(lines, fmt.Sprintf(`"%s" = %s`, key, tomlValue(options)))
		} else {
			lines = append(lines, fmt.Sprintf(`"%s" = "%s"`, key, pinVersion))
		}
	}
	return strings.Join(lines, "\n") + "\n"
}

func TestEachCheckReadsItsPinInEitherForm(t *testing.T) {
	for _, flipped := range []bool{false, true} {
		for name, key := range pinKeys {
			t.Run(fmt.Sprintf("%s/flipped=%v", name, flipped), func(t *testing.T) {
				root, _ := filepath.EvalSymlinks(t.TempDir())
				if err := os.MkdirAll(filepath.Join(root, "installer"), 0o777); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, "installer/mise.toml"), []byte(miseToml(t, flipped)),
					0o644); err != nil {
					t.Fatal(err)
				}
				var pin string
				if name == "check_claude_runtime.py" {
					claude := filepath.Join(root, "claude")
					script := "#!/bin/sh\n[ \"$1\" = auth ] && echo '{\"loggedIn\": true}' || echo \"$PIN (Claude Code)\"\n"
					if err := os.WriteFile(claude, []byte(script), 0o755); err != nil {
						t.Fatal(err)
					}
					deps := Deps{Root: root, Environ: []string{"PATH=" + root + ":" + gokit.SystemPath(), "PIN=" + pinVersion}}
					found, reason, err := PinnedClaude(deps)
					if err != nil || found != claude {
						t.Fatalf("got %q, %q, %v", found, reason, err)
					}
					pin = strings.TrimPrefix(reason, "claude ")
				} else {
					var err error
					if pin, err = misePin(root, key); err != nil {
						t.Fatalf("%s could not read %s (%v)", name, key, err)
					}
				}
				if pin != pinVersion {
					t.Fatalf("pin %q, want %q", pin, pinVersion)
				}
			})
		}
	}
}
