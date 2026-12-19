package repo

// test_test_files.py's twin: where the repository's tests live. Every test file sits in its unit's test directory or
// under tests/ (a Go test beside its package: in its unit, the installer, internal/, the Go test kit or the Go
// repository tests), and no Python bytecode is tracked. (Its check that pytest finds a test in every test_*.py
// retires with the Python suites.)

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var (
	// The test roots, as globs: the repository-level suites and kits (pr-gate), each unit's tests (its workflow) and
	// the dotfiles' configuration tests (unit-dotfiles).
	pythonTestRoots = []string{"tests/repo", "tests/testkit/tests", "tests/pi-testkit", "tests/dotfiles", "installer/tests",
		"tools/*/tests", "pi-packages/*/test"}
	nodeTestRoots = []string{"tests/pi-testkit", "pi-packages/*/test"}
	// Go tests sit beside their package, as Go requires (the Go port, #303): in a unit's directory, the installer, the
	// shared packages (internal/), the Go test kit, and the Go repository tests (tests/repo, tests/dotfiles,
	// tests/pi-testkit: pr-gate's Go step).
	goTestRoots = []string{"tools/*", "installer", "internal", "tests/gokit", "tests/repo", "tests/dotfiles",
		"tests/pi-testkit"}
)

// underRoots reports whether the repository-relative path sits in (or below) a directory a root glob matches.
func underRoots(t *testing.T, path string, roots []string) bool {
	for _, root := range roots {
		for _, directory := range glob(t, repoRoot(t), root) {
			if strings.HasPrefix(filepath.Join(repoRoot(t), path), directory+string(filepath.Separator)) {
				return true
			}
		}
	}
	return false
}

func checkoutOnly(t *testing.T) {
	if !lexists(filepath.Join(repoRoot(t), ".git")) {
		t.Skip("not a Git checkout")
	}
}

func TestEveryTestFileSitsInATestRoot(t *testing.T) {
	checkoutOnly(t)
	root := repoRoot(t)
	existing := func(pattern string) []string {
		var found []string
		for _, name := range gitFiles(t, pattern) {
			if isFile(filepath.Join(root, name)) {
				found = append(found, name)
			}
		}
		return found
	}
	for _, kind := range []struct {
		pattern string
		roots   []string
		known   []string
	}{
		{"*test_*.py", pythonTestRoots, []string{"tests/repo/test_test_files.py"}},
		{"*test_*.mjs", nodeTestRoots, []string{"tests/pi-testkit/test_lane_markers.mjs"}},
		{"*_test.go", goTestRoots, []string{"tests/gokit/gokit_test.go", "internal/cli/cli_test.go", "tests/repo/test_files_test.go"}},
	} {
		files := existing(kind.pattern)
		for _, known := range kind.known {
			if !slices.Contains(files, known) {
				t.Errorf("%s: %s is not listed", kind.pattern, known)
			}
		}
		for _, file := range files {
			if strings.HasPrefix(file, "vendor/") {
				continue
			}
			if !underRoots(t, file, kind.roots) {
				t.Errorf("%s sits in no test root", file)
			}
		}
	}
}

func TestNoTrackedBytecode(t *testing.T) {
	// No Python bytecode is tracked (the .gitignore negations under codex/ can re-include caches).
	checkoutOnly(t)
	for name := range strings.SplitSeq(gitOutput(t, "-C", repoRoot(t), "ls-files", "-z"), "\x00") {
		if strings.Contains(name, "__pycache__/") || strings.HasSuffix(name, ".pyc") || strings.HasSuffix(name, ".pyo") {
			t.Errorf("tracked bytecode: %s", name)
		}
	}
}
