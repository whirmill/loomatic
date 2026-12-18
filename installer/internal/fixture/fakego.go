package fixture

import (
	"os"
	"path/filepath"

	"github.com/whirmill/loomatic/installer/internal/py"
)

// FakePinnedGo stands in for the pinned Go of a test home (ProvideFakeGo): `go mod download` succeeds (every module
// "cached") and `go build ... -o OUT PACKAGE` writes OUT; nothing is compiled. For the suites that install a
// component with a go sync root (discord) for something else than its build (its skill, its marker); the build's
// tests are bootstrap/go_sync_root_test.go's (the Python's installer/tests/fixture_tree.py FAKE_PINNED_GO).
const FakePinnedGo = `#!/bin/sh
[ "$1" = mod ] && exit 0
out=""
while [ $# -gt 0 ]; do
  if [ "$1" = "-o" ]; then out="$2"; shift; fi
  shift
done
[ -n "$out" ] || exit 2
printf 'fixture go build\n' > "$out"
`

// ProvideFakeGo writes FakePinnedGo where the installer resolves repo's pinned Go (installer/mise.toml) for home, a
// --home other than the user's (<home>/.local/share/mise/installs/go/<pin>/bin/go), and returns its path.
func ProvideFakeGo(home, repo string) (string, error) {
	data, err := os.ReadFile(filepath.Join(repo, "installer/mise.toml"))
	if err != nil {
		return "", err
	}
	table, err := py.LoadsTOML(string(data))
	if err != nil {
		return "", err
	}
	pin := py.Str(py.Get(table.Value("tools"), "go"))
	path := filepath.Join(home, ".local/share/mise/installs/go", pin, "bin/go")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	return path, os.WriteFile(path, []byte(FakePinnedGo), 0o755)
}
