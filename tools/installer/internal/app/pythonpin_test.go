package app

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

// PinPathRefused fails closed when the home cannot be resolved (a symlink loop, a permission error), as the Python's
// Path.resolve() raising refuses: a target whose spelling cannot be checked against the resolved home is not run.
func TestPinPathRefusedFailsClosedOnAnUnresolvableHome(t *testing.T) {
	base := tempHome(t)
	home := filepath.Join(base, "loop")
	if err := os.Symlink(home, home); err != nil {
		t.Fatal(err)
	}
	a := newTestApp(t, fixtureRepo(t), home, false, nil)
	target := filepath.Join(base, "elsewhere/cpython/bin/python3")
	if !a.PinPathRefused(target) {
		t.Errorf("PinPathRefused(%s) on a home that does not resolve (a symlink loop) = false, want true", target)
	}
	// A home that does not exist yet still resolves as far as it can (no refusal for that alone).
	a = newTestApp(t, fixtureRepo(t), filepath.Join(base, "missing"), false, nil)
	if a.PinPathRefused(target) {
		t.Errorf("PinPathRefused(%s) on a missing home = true, want false", target)
	}
}

// The fallback Python is found on the run's PATH, never this process's, and past a relative entry (doctor reports its
// version): a python3 in the working directory is never taken, nor does it hide the next absolute directory's.
func TestTheFallbackPythonIsOnTheRunsPathPastRelativeEntries(t *testing.T) {
	var python string
	for _, dir := range append(filepath.SplitList(gokit.SystemPath()), "/opt/homebrew/bin", "/usr/local/bin") {
		if candidate := filepath.Join(dir, "python3"); isFile(candidate) && hconfig.PythonAtLeast(candidate, hconfig.MinPython) {
			python = candidate
			break
		}
	}
	if python == "" {
		t.Skip("no Python 3.11+")
	}
	base := tempHome(t)
	bin, empty, cwd := filepath.Join(base, "bin"), filepath.Join(base, "empty"), filepath.Join(base, "cwd")
	for _, dir := range []string{bin, empty, cwd} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(python, filepath.Join(bin, "python3")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(cwd, "python3"), []byte("#!/bin/sh\necho 3.0.0\n"), 0o755)
	repo := fixtureRepo(t)
	manifest := loadManifest(t, repo)
	t.Chdir(cwd)
	t.Setenv("PATH", empty) // this process's PATH has no python3
	for _, path := range []string{bin, ".:" + bin, "python-dir:" + bin} {
		var out, errs bytes.Buffer
		a, err := New(repo, filepath.Join(base, "home"), manifest, false,
			Deps{Stdout: &out, Stderr: &errs, Environ: []string{"HOME=" + filepath.Join(base, "home"), "PATH=" + path}})
		if err != nil {
			t.Fatal(err)
		}
		if got, want := py.Str(a.Doctor(nil, false).Value("python")), hconfig.PythonVersion(python); got != want || got == "" {
			t.Errorf("PATH %s: doctor's Python %q, want %q (the run's PATH's python3)", path, got, want)
		}
	}
}
