// Package repo holds the repository-level tests in Go (the Go port's stage 8, #312): the ports of tests/repo's Python
// suites, which they replaced, one *_test.go per Python file (named after it without its test_ prefix), checking the
// same repository properties. pr-gate runs them on every pull request (its Go step) and on-demand's go-core on Ubuntu and
// macOS. Hermetic through tests/gokit: a temporary home for the run, the scrubbed environment; every process a test
// starts gets gokit.Env.
package repo

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

// repoRoot is the checkout's root.
func repoRoot(t testing.TB) string {
	t.Helper()
	return gokit.RepoPath(t, ".")
}

// readFile returns the text of path, failing the test when it cannot be read.
func readFile(t testing.TB, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

// readRepo returns the text of rel (slash-separated, relative to the repository root).
func readRepo(t testing.TB, rel string) string {
	t.Helper()
	return readFile(t, filepath.Join(repoRoot(t), filepath.FromSlash(rel)))
}

// writeFile writes text to path, its parent directories made.
func writeFile(t testing.TB, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// copyFile copies source to target, its parent directories made.
func copyFile(t testing.TB, source, target string) {
	t.Helper()
	writeFile(t, target, readFile(t, source))
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// lexists reports whether path exists, a dangling symbolic link included.
func lexists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// rel returns path relative to root, slash-separated.
func rel(t testing.TB, root, path string) string {
	t.Helper()
	relative, err := filepath.Rel(root, path)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.ToSlash(relative)
}

// gitFiles returns the checkout's tracked and untracked (not ignored) files matching a Git pathspec, as paths
// relative to the root (git ls-files --cached --others --exclude-standard).
func gitFiles(t testing.TB, pathspecs ...string) []string {
	t.Helper()
	args := append([]string{"-C", repoRoot(t), "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--"},
		pathspecs...)
	out := gitOutput(t, args...)
	var found []string
	for name := range strings.SplitSeq(out, "\x00") {
		if name != "" {
			found = append(found, name)
		}
	}
	slices.Sort(found)
	return slices.Compact(found)
}

// gitOutput runs git in the hermetic environment and returns its standard output, failing the test on an error.
func gitOutput(t testing.TB, args ...string) string {
	t.Helper()
	command := exec.Command("git", args...)
	command.Env = gokit.Env(t, "PATH="+gokit.SystemPath(gitDir()))
	out, err := command.Output()
	if err != nil {
		t.Fatalf("git %s: %v", strings.Join(args, " "), err)
	}
	return string(out)
}

// gitDir is the directory of the git on this process's PATH (Homebrew's or the system's), for a hermetic PATH.
func gitDir() string {
	if path, err := exec.LookPath("git"); err == nil {
		return filepath.Dir(path)
	}
	return "/usr/bin"
}

// walkFiles returns every regular file under dir (recursively, symbolic links not followed), sorted.
func walkFiles(t testing.TB, dir string, keep func(path string) bool) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type().IsRegular() && (keep == nil || keep(path)) {
			found = append(found, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", dir, err)
	}
	slices.Sort(found)
	return found
}

// glob returns the matches of a filepath.Match pattern under root (no ** support), sorted.
func glob(t testing.TB, root, pattern string) []string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(pattern)))
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(found)
	return found
}

// flat joins text's whitespace-separated words with one space (Python's " ".join(text.split())).
func flat(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// tomlMap decodes rel (a repository TOML file) into a generic table.
func tomlMap(t testing.TB, rel string) map[string]any {
	t.Helper()
	return tomlText(t, readRepo(t, rel), rel)
}

// tomlText decodes a TOML text into a generic table, failing the test on an error.
func tomlText(t testing.TB, text, origin string) map[string]any {
	t.Helper()
	table := map[string]any{}
	if _, err := toml.Decode(text, &table); err != nil {
		t.Fatalf("%s: %v", origin, err)
	}
	return table
}

// table is the nested table at keys (missing or not a table: an empty one).
func table(value map[string]any, keys ...string) map[string]any {
	for _, key := range keys {
		next, ok := value[key].(map[string]any)
		if !ok {
			return map[string]any{}
		}
		value = next
	}
	return value
}

// stringList returns a TOML or JSON array of strings (nil when it is no array; a non-string item fails the test).
func stringList(t testing.TB, value any) []string {
	t.Helper()
	items, ok := value.([]any)
	if !ok {
		if typed, ok := value.([]string); ok {
			return typed
		}
		return nil
	}
	found := make([]string, 0, len(items))
	for _, item := range items {
		text, ok := item.(string)
		if !ok {
			t.Fatalf("%v: a non-string item %v", value, item)
		}
		found = append(found, text)
	}
	return found
}
