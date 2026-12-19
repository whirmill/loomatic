package bootstrap

// InstallEnvTests (#304 N2, #320; formerly in the python pin suite, which retired with the managed CPython, #311): an
// install into a home other than the caller's resolves the pinned Go under that home's mise data, never under a
// MISE_DATA_DIR the caller exports.

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/app"
	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
)

func TestAnInheritedMiseDataDirDoesNotMoveTheTestHomesPinnedGo(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "home")
	inherited := filepath.Join(base, "inherited-mise")
	env := gokit.Env(t, "MISE_DATA_DIR="+inherited, "MISE_CACHE_DIR="+inherited)
	repo, err := fixture.FixtureRepo() // its installer/mise.toml pins the go
	if err != nil {
		t.Fatal(err)
	}
	data, err := app.LoadManifest(filepath.Join(repo, "installer/manifest.toml"))
	if err != nil {
		t.Fatal(err)
	}
	a, err := app.New(repo, home, data, true, app.Deps{Environ: env, Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}})
	if err != nil {
		t.Fatal(err)
	}
	goPath, err := a.MiseGo()
	want := filepath.Join(home, ".local/share/mise/installs/go") + "/"
	if err != nil || !strings.HasPrefix(goPath, want) {
		t.Errorf("the pinned Go resolves to %s (%v), not under %s", goPath, err, want)
	}
}
