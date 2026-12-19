package repo

// The port of test_python_hygiene.py (#312): interpreter hygiene of the checkout. The installer is Go since #311
// (installer/sync, the wrapper that builds and runs it): an install through it writes no Python bytecode into the
// checkout. Hermetic: a temporary copy of the checkout and a temporary home. (Its check that the test environment
// points no run at the real Pi locations is the Go test kit's: tests/gokit's TestScrub and TestEnvCarriesNoCredential.)
// And the Python toolchain's retirement (#312): the only Python the repository tracks is the GPU kits' remote scripts
// (owner, #309) and the Semgrep fixture of the rules that guard them (owner, #312), and no Python project file is left.

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

// copyCheckout copies the checkout's files (tracked or not ignored; deleted ones skipped) into target, keeping each
// file's mode and each symbolic link as a link.
func copyCheckout(t *testing.T, target string) {
	t.Helper()
	root := repoRoot(t)
	for _, name := range gitFiles(t) {
		source, destination := filepath.Join(root, name), filepath.Join(target, name)
		info, err := os.Lstat(source)
		if err != nil {
			continue // deleted in the working tree
		}
		if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
			t.Fatal(err)
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			link, err := os.Readlink(source)
			if err == nil {
				err = os.Symlink(link, destination)
			}
			if err != nil {
				t.Fatal(err)
			}
			continue
		}
		data, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(destination, data, info.Mode().Perm()); err != nil {
			t.Fatal(err)
		}
	}
}

// bytecodeCaches is every __pycache__ directory under root, relative to it.
func bytecodeCaches(t *testing.T, root string) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && entry.Name() == "__pycache__" {
			found = append(found, rel(t, root, path))
			return filepath.SkipDir
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(found)
	return found
}

func TestAnInstallWritesNoBytecodeIntoTheCheckout(t *testing.T) {
	base := gokit.Home(t)
	checkout, home := filepath.Join(base, "checkout"), filepath.Join(base, "home")
	copyCheckout(t, checkout)
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if caches := bytecodeCaches(t, checkout); len(caches) > 0 {
		t.Fatalf("the copy holds bytecode before the install: %v", caches)
	}
	providePinnedGo(t, home) // the default components' go sync roots build with it, offline
	// The installer built from the checkout, run on the copy as installer/sync runs it there; bytecode writes on, as
	// a user runs it.
	command := exec.Command(loomaticSync(t), "install", "--yes", "--skip-dependency-install", "--home", home)
	command.Dir = checkout
	command.Env = gokit.With(gokit.Env(t), "HOME="+home, "LOOMATIC_REPO="+checkout, "LOOMATIC_REX_AGENT_SETUP=0",
		"PYTHONDONTWRITEBYTECODE=")
	command.WaitDelay = time.Minute
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("install: %v\n%s", err, tail(string(output), 4000))
	}
	if !isFile(filepath.Join(home, ".local/state/loomatic/installed.json")) {
		t.Fatal("the install did not run")
	}
	gokit.NoGoTelemetry(t, home) // its builds ran the pinned Go with HOME there (#340)
	if caches := bytecodeCaches(t, checkout); len(caches) > 0 {
		t.Errorf("the install wrote bytecode into the checkout: %s", strings.Join(caches, ", "))
	}
}

// trackedPython is the Python the repository may track (#312): the GPU kits' remote scripts, pushed to a rented GPU
// machine and run there (goUnitPython), and the Semgrep fixture of the Python rules that guard them
// (.semgrep/loomatic.py, owner decision).
var trackedPython = append([]string{".semgrep/loomatic.py"}, goUnitPython...)

// pythonProjectFiles are the files of a Python project or its tooling, none of which Loomatic keeps since #312 (ruff
// stays a user tool: installer/uv-tools.toml, the nvim component).
var pythonProjectFiles = []string{"pyproject.toml", "uv.lock", ".python-version", "setup.cfg", "ruff.toml", ".ruff.toml",
	"pytest.ini", "requirements.txt"}

// pythonFiles is every tracked file, of the given ones, with a .py name or a Python shebang (#!...python...).
func pythonFiles(t *testing.T, root string, names []string) []string {
	t.Helper()
	var found []string
	for _, name := range names {
		path := filepath.Join(root, name)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue // deleted in the working tree, a link or a submodule
		}
		if strings.HasSuffix(name, ".py") {
			found = append(found, name)
			continue
		}
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		head := make([]byte, 128)
		count, _ := file.Read(head)
		file.Close()
		line, _, _ := strings.Cut(string(head[:count]), "\n")
		if strings.HasPrefix(line, "#!") && strings.Contains(line, "python") {
			found = append(found, name)
		}
	}
	slices.Sort(found)
	return found
}

func TestTheRepositoryTracksNoPythonButTheGPUKitsRemoteScriptsAndTheirSemgrepFixture(t *testing.T) {
	// The issue's final check (#312): `fd -e py` and a Python-shebang search find only these.
	checkoutOnly(t)
	root := repoRoot(t)
	if got := pythonFiles(t, root, gitFiles(t)); !slices.Equal(got, trackedPython) {
		t.Errorf("tracked Python %v, want only %v", got, trackedPython)
	}
	for _, name := range gitFiles(t) {
		// A test fixture (under a testdata directory) may be a Python project: it is data, not Loomatic's own.
		if slices.Contains(pythonProjectFiles, filepath.Base(name)) && !strings.Contains("/"+name, "/testdata/") &&
			isFile(filepath.Join(root, name)) {
			t.Errorf("a Python project file: %s", name)
		}
	}
}

func TestThePythonFinderSeesNamesAndShebangs(t *testing.T) {
	root := gokit.Home(t)
	for name, text := range map[string]string{"a.py": "x = 1\n", "bin/env": "#!/usr/bin/env python3\nprint()\n",
		"bin/direct": "#!/opt/python/bin/python3.15 -I\n", "bin/shell": "#!/bin/sh\n# python3 in a comment\n",
		"notes.md": "text\n#!/usr/bin/env python3 on a later line\n", "empty": ""} {
		writeFile(t, filepath.Join(root, name), text)
	}
	got := pythonFiles(t, root, []string{"a.py", "bin/env", "bin/direct", "bin/shell", "notes.md", "empty", "gone.py"})
	if want := []string{"a.py", "bin/direct", "bin/env"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}
