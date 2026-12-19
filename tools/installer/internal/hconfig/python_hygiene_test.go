package hconfig_test

// test_python_hygiene.py: a sync replaces the hook commands every earlier form wrote with exactly one managed group
// per event (python_hygiene_upgrade_test.go). Hermetic: temporary homes, on the fixture repository. Its tests of the
// interpreter link every install recorded (~/.local/lib/loomatic/python3) retired with the managed CPython (#311): no
// install records or checks the link any more, and a home keeps the one it has (docs/cleanup.md).

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/app"
	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
)

// formerHookPython is the link's path before the project was renamed from dotfiles, frozen: never edit. No reader
// and no install uses it (since stage 8c, #171, no install removes it either: docs/cleanup.md).
const formerHookPython = ".local/lib/dotfiles/python3"

// A python3 stub answering the version probe as Python 3.9 (fakeOld) or 3.12 (recorded).
const (
	fakeOld  = "#!/bin/sh\necho 3 9\n"
	recorded = "#!/bin/sh\necho 3 12\n"
)

type hygiene struct {
	base, home, bin string
}

func newHygiene(t *testing.T) *hygiene {
	t.Helper()
	raw, err := os.MkdirTemp("", "py-hygiene-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(raw) })
	base, err := filepath.EvalSymlinks(raw)
	if err != nil {
		t.Fatal(err)
	}
	h := &hygiene{base, filepath.Join(base, "home"), filepath.Join(base, "old-bin")}
	for _, dir := range []string{h.home, h.bin} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	executable(t, filepath.Join(h.bin, "python3"), fakeOld)
	return h
}

func executable(t *testing.T, path, text string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// python is an absolute interpreter file (the Python suite's sys.executable).
func (h *hygiene) python(t *testing.T) string {
	return executable(t, filepath.Join(h.base, "real-python"), recorded)
}

func readlink(t *testing.T, path string) string {
	t.Helper()
	target, err := os.Readlink(path)
	if err != nil {
		t.Fatal(err)
	}
	return target
}

func fixtureRepo(t *testing.T) string {
	t.Helper()
	repo, err := fixture.FixtureRepo()
	if err != nil {
		t.Fatal(err)
	}
	return repo
}

// newApp is an installer for home on the fixture repository, its output discarded, with stubs.
func newApp(t *testing.T, home string, stubs *app.Stubs) *app.App {
	t.Helper()
	repo := fixtureRepo(t)
	manifest, err := app.LoadManifest(filepath.Join(repo, "installer/manifest.toml"))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	a, err := app.New(repo, home, manifest, false, app.Deps{Stdout: &out, Stderr: &out, Stubs: stubs})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// useBootstrapPython makes python the interpreter BootstrapPython finds, for the test's duration.
func useBootstrapPython(t *testing.T, python string) {
	saved := hconfig.BootstrapPython
	t.Cleanup(func() { hconfig.BootstrapPython = saved })
	hconfig.BootstrapPython = func(string) string { return python }
}
