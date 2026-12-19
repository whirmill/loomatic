package repo

// The port of test_test_files.py (#312): where the repository's tests live and that each one runs. Every test file sits
// in its unit's test directory or under tests/ (a Go test beside its package: in its unit, internal/, the Go test kit
// or the Go repository tests), pytest finds a test in every test_*.py (a file without one would pass silently), and no
// Python bytecode is tracked.

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var (
	// The Python test roots, as globs: the repository-level tests the Python test kit still runs (pr-gate: the staged
	// homes comparison and the gate-python scan) and the test kit's own. Every other suite is Go since #312.
	pythonTestRoots = []string{"tests/repo", "tests/testkit/tests"}
	nodeTestRoots   = []string{"tests/pi-testkit", "pi-packages/*/test"}
	// Go tests sit beside their package, as Go requires (the Go port, #303): in a unit's directory (the installer's
	// too, tools/installer since #311), the shared packages (internal/), the Go test kit, and the Go repository tests
	// (tests/repo, tests/dotfiles, tests/pi-testkit: pr-gate's Go step).
	goTestRoots = []string{"tools/*", "internal", "tests/gokit", "tests/repo", "tests/dotfiles", "tests/pi-testkit"}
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
		{"*test_*.py", pythonTestRoots, []string{"tests/repo/test_compare_staged_homes.py"}},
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

// pytestCollects matches what pytest collects at a Python file's top level: a test function (def or async def
// test*), a Test* class, or a unittest TestCase subclass.
var pytestCollects = regexp.MustCompile(`(?m)^(?:(?:async\s+)?def\s+test\w*\s*\(|class\s+Test\w*\s*[(:]|class\s+\w+\s*\([^)]*TestCase\s*\)\s*:)`)

func TestEveryTestFileRuns(t *testing.T) {
	// pytest finds tests in every test_*.py of the Python test roots.
	checkoutOnly(t)
	root := repoRoot(t)
	var files []string
	for _, pattern := range pythonTestRoots {
		for _, directory := range glob(t, root, pattern) {
			files = append(files, walkFiles(t, directory, func(path string) bool {
				name := filepath.Base(path)
				return strings.HasPrefix(name, "test_") && strings.HasSuffix(name, ".py")
			})...)
		}
	}
	if !slices.Contains(files, filepath.Join(root, "tests/repo/test_compare_staged_homes.py")) {
		t.Fatalf("the Python test roots hold no test_compare_staged_homes.py: %v", files)
	}
	for _, file := range files {
		if !pytestCollects.MatchString(readFile(t, file)) {
			t.Errorf("pytest finds no test in %s", rel(t, root, file))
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
