package hconfig_test

// test_python_hygiene.py: interpreter hygiene of the managed hooks, the link to the interpreter they run on. Every
// install records it (~/.local/lib/loomatic/python3, HookPython; never the link earlier syncs kept at the former path)
// before any component, names a problem at it before anything is written, and a sync replaces the hook commands
// every earlier form wrote with exactly one managed group per event. Hermetic: temporary homes, on the fixture
// repository. Its CLI case (an install records the link, a dry run does not) is in syncmain/python_hygiene_test.go.
// Adapted: the interpreters are stub files (the Go installer runs no Python); BootstrapPython is the first python3
// 3.11+ on PATH, so the fake 3.9 on PATH gives "" where the Python recorded itself (a deliberate difference).

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/app"
	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
	"github.com/whirmill/loomatic/tools/installer/internal/runner"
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

func TestRecordPointsTheLinkAtAnAbsoluteInterpreterOnce(t *testing.T) {
	h := newHygiene(t)
	python := h.python(t)
	if changed, err := hconfig.RecordHookPython(h.home, python); !changed || err != nil {
		t.Fatalf("first record: %v %v", changed, err)
	}
	link := filepath.Join(h.home, hconfig.HookPython)
	if got := readlink(t, link); got != python {
		t.Errorf("link %s", got)
	}
	if changed, err := hconfig.RecordHookPython(h.home, python); changed || err != nil {
		t.Errorf("an unchanged link is not rewritten: %v %v", changed, err)
	}
	other := executable(t, filepath.Join(h.base, "other-python"), recorded)
	if changed, err := hconfig.RecordHookPython(h.home, other); !changed || err != nil {
		t.Fatalf("other: %v %v", changed, err)
	}
	if got := readlink(t, link); got != other {
		t.Errorf("link %s", got)
	}
	entries, _ := os.ReadDir(filepath.Dir(link))
	if len(entries) != 1 || entries[0].Name() != "python3" {
		t.Errorf("no staged link is left: %v", entries)
	}
	for _, bad := range []string{"python3", filepath.Join(h.base, "missing")} {
		if _, err := hconfig.RecordHookPython(h.home, bad); err == nil {
			t.Errorf("%s was recorded", bad)
		}
	}
}

func TestRecordWritesOnlyTheRecordedLink(t *testing.T) {
	h := newHygiene(t)
	python := h.python(t)
	former := filepath.Join(h.home, formerHookPython)
	if err := os.MkdirAll(filepath.Dir(former), 0o755); err != nil {
		t.Fatal(err)
	}
	older := filepath.Join(h.base, "an-older-python")
	if err := os.Symlink(older, former); err != nil { // a link an earlier sync left
		t.Fatal(err)
	}
	if changed, err := hconfig.RecordHookPython(h.home, python); !changed || err != nil {
		t.Fatalf("record: %v %v", changed, err)
	}
	if got := readlink(t, filepath.Join(h.home, hconfig.HookPython)); got != python {
		t.Errorf("link %s", got)
	}
	if got := readlink(t, former); got != older {
		t.Errorf("the former link is not written: %s", got)
	}
	if changed, err := hconfig.RecordHookPython(h.home, python); changed || err != nil {
		t.Errorf("an unchanged link is not rewritten: %v %v", changed, err)
	}
}

func TestAConflictAtTheFormerLinkNoLongerStopsTheInstall(t *testing.T) {
	h := newHygiene(t)
	python := h.python(t)
	former := filepath.Join(h.home, formerHookPython)
	if err := os.MkdirAll(former, 0o755); err != nil {
		t.Fatal(err)
	}
	if problem := hconfig.HookPythonProblem(h.home, python); problem != "" {
		t.Errorf("problem %q", problem)
	}
	if changed, err := hconfig.RecordHookPython(h.home, python); !changed || err != nil {
		t.Fatalf("record: %v %v", changed, err)
	}
	if info, err := os.Stat(former); err != nil || !info.IsDir() {
		t.Error("the former directory was touched")
	}
	link := filepath.Join(h.home, hconfig.HookPython)
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Dir(link)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(h.base, filepath.Dir(link)); err != nil { // a symlinked directory on the way
		t.Fatal(err)
	}
	if problem := hconfig.HookPythonProblem(h.home, python); !strings.Contains(problem, "must be a real directory") {
		t.Errorf("problem %q", problem)
	}
}

func TestRecordRefusesASymlinkedDirectoryOnTheWay(t *testing.T) {
	h := newHygiene(t)
	python := h.python(t)
	elsewhere := filepath.Join(h.base, "elsewhere")
	if err := os.MkdirAll(elsewhere, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(h.home, ".local"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(h.home, ".local/lib")); err != nil {
		t.Fatal(err)
	}
	if _, err := hconfig.RecordHookPython(h.home, python); err == nil {
		t.Error("a symlinked directory on the way was accepted")
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Errorf("written through the link: %v", entries)
	}
}

func TestAProblemAtTheLinkIsNamedBeforeAnythingIsWritten(t *testing.T) {
	h := newHygiene(t)
	python := h.python(t)
	if problem := hconfig.HookPythonProblem(h.home, python); problem != "" {
		t.Errorf("problem %q", problem)
	}
	link := filepath.Join(h.home, hconfig.HookPython)
	if err := os.MkdirAll(link, 0o755); err != nil {
		t.Fatal(err)
	}
	if problem := hconfig.HookPythonProblem(h.home, python); !strings.Contains(problem, "is not a link") {
		t.Errorf("directory: %q", problem)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(link, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if problem := hconfig.HookPythonProblem(h.home, python); !strings.Contains(problem, "is not a link") {
		t.Errorf("file: %q", problem)
	}
	if _, err := hconfig.RecordHookPython(h.home, python); err == nil {
		t.Error("a file at the link was replaced")
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if problem := hconfig.HookPythonProblem(h.home, h.base); !strings.Contains(problem, "not an absolute executable") {
		t.Errorf("directory as interpreter: %q", problem)
	}
}

// Homebrew's python3 on PATH (/opt/homebrew/bin/python3) follows brew's current Python: the recorded Python is the
// PATH name, never resolved. Deliberate difference: the Go installer has no interpreter of its own to fall back on,
// so an old python3 first on PATH gives none (the Python recorded itself).
func TestTheRecordedPythonPrefersThePathNameOfTheSameFile(t *testing.T) {
	h := newHygiene(t)
	same := filepath.Join(h.base, "same-bin")
	if err := os.MkdirAll(same, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(h.python(t), filepath.Join(same, "python3")); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{same: filepath.Join(same, "python3"), h.bin: ""} {
		t.Setenv("PATH", path)
		if got := hconfig.BootstrapPython(os.Getenv("PATH")); got != want {
			t.Errorf("PATH %s: %q, want %q", path, got, want)
		}
	}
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

type seen struct {
	component string
	linked    bool
}

func isSymlink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

// The hooks, shims and launchers a sync writes run on the link, so it exists first; a conflict at the link stops the
// install at its preflight, before any write.
func TestAnInstallRecordsTheLinkBeforeAnyComponentIsSynced(t *testing.T) {
	h := newHygiene(t)
	python := h.python(t)
	useBootstrapPython(t, python)
	var calls []seen
	spy := func(home string) func(*app.App, string) error {
		return func(a *app.App, component string) error {
			calls = append(calls, seen{component, isSymlink(filepath.Join(home, hconfig.HookPython))})
			return a.SyncComponent(component)
		}
	}
	a := newApp(t, h.home, &app.Stubs{Sync: spy(h.home)})
	if err := a.ApplyInstall([]string{"git"}, true); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(calls, []seen{{"git", true}}) {
		t.Errorf("seen %v", calls)
	}
	if got, _ := filepath.EvalSymlinks(filepath.Join(h.home, hconfig.HookPython)); got != python {
		t.Errorf("link resolves to %s", got)
	}

	home := filepath.Join(h.base, "conflict-home")
	if err := os.MkdirAll(filepath.Join(home, hconfig.HookPython), 0o755); err != nil {
		t.Fatal(err)
	}
	calls = nil
	err := newApp(t, home, &app.Stubs{Sync: spy(home)}).ApplyInstall([]string{"git"}, true)
	var refused *runner.BootstrapError
	if !errors.As(err, &refused) || !strings.Contains(err.Error(), "is not a link") {
		t.Errorf("conflict: %v", err)
	}
	if len(calls) != 0 {
		t.Errorf("a component was synced: %v", calls)
	}
	if _, err := os.Lstat(filepath.Join(home, ".gitconfig")); err == nil {
		t.Error("~/.gitconfig was written")
	}

	// A component that fails still ran on the link, recorded first.
	home = filepath.Join(h.base, "failing-home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	injected := errors.New("injected failure") // an OSError, as in the Python suite: it stays what it is
	failing := func(_ *app.App, component string) error {
		calls = append(calls, seen{component, isSymlink(filepath.Join(home, hconfig.HookPython))})
		return &os.PathError{Op: "write", Path: home, Err: injected}
	}
	if err := newApp(t, home, &app.Stubs{Sync: failing}).ApplyInstall([]string{"git"}, true); !errors.Is(err, injected) {
		t.Errorf("failing: %v", err)
	}
	if !slices.Equal(calls, []seen{{"git", true}}) {
		t.Errorf("seen %v", calls)
	}
}
