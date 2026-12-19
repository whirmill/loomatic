package repo

// The port of test_test_files.py (#312): where the repository's tests live. Every test file sits in its unit's test
// directory or under tests/ (a Go test beside its package: in its unit, internal/, the Go test kit, the staged-homes
// comparison or the Go repository tests), no Python test is left (#312: Loomatic's tests are Go and Node), and no
// Python bytecode is tracked.

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var (
	nodeTestRoots = []string{"tests/pi-testkit", "pi-packages/*/test"}
	// Go tests sit beside their package, as Go requires (the Go port, #303): in a unit's directory (the installer's
	// too, tools/installer since #311), the shared packages (internal/), the Go test kit, and the Go repository tests
	// (tests/repo, tests/dotfiles, tests/pi-testkit: pr-gate's Go step), with the staged-homes comparison's.
	goTestRoots = []string{"tools/*", "internal", "tests/gokit", "tests/stagedhomes", "tests/repo", "tests/dotfiles", "tests/pi-testkit"}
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
		{"*test_*.mjs", nodeTestRoots, []string{"tests/pi-testkit/test_lane_markers.mjs"}},
		{"*_test.go", goTestRoots, []string{"tests/gokit/gokit_test.go", "internal/cli/cli_test.go", "tests/repo/test_files_test.go",
			"tests/stagedhomes/stagedhomes_test.go"}},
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

func TestNoPythonTestIsLeft(t *testing.T) {
	// #312: no suite runs pytest any more, so a test_*.py (or *_test.py) would never run.
	checkoutOnly(t)
	for _, pattern := range []string{"*test_*.py", "*_test.py", "*conftest.py"} {
		if files := gitFiles(t, pattern); len(files) > 0 {
			t.Errorf("a Python test no suite runs: %v", files)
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
