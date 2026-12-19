package repo

// The port of test_python_hygiene.py (#312): interpreter hygiene of the checkout. The installer is Go since #311
// (installer/sync, the wrapper that builds and runs it): an install through it writes no Python bytecode into the
// checkout. Hermetic: a temporary copy of the checkout and a temporary home. (Its check that the test environment
// points no run at the real Pi locations is the Go test kit's: tests/gokit's TestScrub and TestEnvCarriesNoCredential.)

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
	if caches := bytecodeCaches(t, checkout); len(caches) > 0 {
		t.Errorf("the install wrote bytecode into the checkout: %s", strings.Join(caches, ", "))
	}
}
