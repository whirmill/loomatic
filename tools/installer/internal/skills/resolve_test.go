package skills

// Resolve is Path.resolve() (strict=False) and os.path.realpath: a dangling link resolves to its target (found by the
// install profiles suite: an antidote link to mise's missing install was taken for one outside mise's installs).

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

func TestResolveFollowsADanglingLinkAsRealpathDoes(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(root, "real")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(real, "missing/deeper"), filepath.Join(root, "absolute")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real/missing", filepath.Join(root, "relative")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("loop", filepath.Join(root, "loop")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(root, "dir")); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		filepath.Join(root, "absolute"):           filepath.Join(real, "missing/deeper"),
		filepath.Join(root, "relative"):           filepath.Join(real, "missing"),
		filepath.Join(root, "relative/below"):     filepath.Join(real, "missing/below"),
		filepath.Join(root, "dir/missing"):        filepath.Join(real, "missing"),
		filepath.Join(root, "loop"):               filepath.Join(root, "loop"),
		filepath.Join(root, "absent/and/missing"): filepath.Join(root, "absent/and/missing"),
	} {
		if got := Resolve(path); got != want {
			t.Errorf("Resolve(%s) = %s, want %s", path, got, want)
		}
	}
}
