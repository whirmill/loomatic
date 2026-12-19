package repo

// The port of test_gitignore_runtime.py (#312): harness runtime, auth and machine-local overrides written into the
// checkout stay untracked; the portable baselines stay versioned.

import (
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

var ignoredRuntime = []string{
	"dotfiles/codex/.codex/config.local.toml", "dotfiles/codex/.codex/auth.json",
	"dotfiles/claude/.claude/settings.local.json", "dotfiles/claude/.claude/.credentials.json", "dotfiles/claude/.claude/history.jsonl",
	"dotfiles/claude/.claude/projects/p/session.jsonl", "dotfiles/claude/.claude/sessions/s.json", "dotfiles/claude/.claude/todos/t.json",
	"dotfiles/antigravity/.gemini/oauth_creds.json", "dotfiles/antigravity/.gemini/installation_id", "dotfiles/antigravity/.gemini/tmp/x",
	"dotfiles/antigravity/.gemini/antigravity-cli/conversations/c.pb", "dotfiles/antigravity/.gemini/antigravity-cli/history.jsonl",
	"dotfiles/pi/.pi/agent/auth.json", "dotfiles/pi/.pi/agent/settings.local.json",
	"dotfiles/zsh/.config/zsh/secrets.zsh", "dotfiles/git/.gitconfig.local", "dotfiles/ssh/.ssh/config.local",
	// The installer suites' fixture Codex sources (#228): their negation re-includes caches, logs and OS noise.
	"tools/installer/internal/fixture/testdata/tree/dotfiles/codex/.codex/__pycache__/x.cpython-313.pyc",
	"tools/installer/internal/fixture/testdata/tree/dotfiles/codex/.codex/hooks/x.pyc", "tools/installer/internal/fixture/testdata/tree/dotfiles/codex/.codex/.DS_Store",
	"tools/installer/internal/fixture/testdata/tree/dotfiles/codex/.codex/rules/.DS_Store", "tools/installer/internal/fixture/testdata/tree/dotfiles/codex/.codex/x.log",
}

var versionedBaselines = []string{
	"dotfiles/claude/.claude/settings.json", "dotfiles/claude/.claude/CLAUDE.md", "dotfiles/antigravity/.gemini/antigravity-cli/settings.json",
	"dotfiles/codex/.codex/config.toml", "dotfiles/codex/.codex/config.local.example.toml", "dotfiles/pi/.pi/agent/settings.json",
	"tools/installer/internal/fixture/testdata/tree/dotfiles/codex/.codex/config.toml",
	"tools/installer/internal/fixture/testdata/tree/dotfiles/codex/.codex/rules/default.rules",
}

// ignored reports whether .gitignore ignores path; --no-index judges the pattern, whether or not the path is tracked
// or exists.
func ignored(t *testing.T, path string) bool {
	t.Helper()
	return ignoredWith(t, path)
}

// ignoredWith is ignored with these git options first (a machine's core.excludesFile).
func ignoredWith(t *testing.T, path string, options ...string) bool {
	t.Helper()
	command := exec.Command("git", append(options, "check-ignore", "-q", "--no-index", path)...)
	command.Dir = repoRoot(t)
	command.Env = gokit.Env(t, "PATH="+gokit.SystemPath(gitDir()))
	err := command.Run()
	if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 1 {
		return false
	} else if err != nil {
		t.Fatalf("git check-ignore %s: %v", path, err)
	}
	return true
}

func TestRuntimeAndLocalOverridesAreIgnored(t *testing.T) {
	for _, path := range ignoredRuntime {
		if !ignored(t, path) {
			t.Errorf("%s is not ignored", path)
		}
	}
}

func TestBaselinesStayVersioned(t *testing.T) {
	for _, path := range versionedBaselines {
		if ignored(t, path) {
			t.Errorf("%s is ignored", path)
		}
		if !isFile(filepath.Join(repoRoot(t), path)) {
			t.Errorf("%s is missing", path)
		}
	}
}

// The Go installer's backups package is source though .gitignore ignores every backups/ directory (runtime backups):
// its files and a new one stay versioned.
func TestTheInstallerBackupsPackageStaysVersioned(t *testing.T) {
	for _, name := range []string{"backups.go", "later.go"} {
		path := "tools/installer/internal/backups/" + name
		if ignored(t, path) {
			t.Errorf("%s is ignored", path)
		}
	}
	if !isFile(filepath.Join(repoRoot(t), "tools/installer/internal/backups/backups.go")) {
		t.Error("the backups package moved: update this test and .gitignore")
	}
}

// A machine's global excludes file may ignore every .codex directory (its own Codex state, as **/.codex/): the
// repository's negations keep the Codex baselines and the installer fixture's Codex sources versioned anyway, and
// still ignore the caches, logs and OS noise they would re-include.
func TestTheCodexTreesStayVersionedUnderAGlobalCodexIgnore(t *testing.T) {
	excludes := filepath.Join(t.TempDir(), "ignore")
	writeFile(t, excludes, "**/.codex/\n")
	option := []string{"-c", "core.excludesFile=" + excludes}
	fixture := "tools/installer/internal/fixture/testdata/tree/dotfiles/codex/.codex/"
	versioned := []string{"dotfiles/codex/.codex/config.toml", fixture + "config.toml", fixture + "rules/default.rules",
		fixture + "hooks/new.py"}
	for _, path := range versioned {
		if ignoredWith(t, path, option...) {
			t.Errorf("%s is ignored", path)
		}
	}
	for _, path := range []string{fixture + "__pycache__/x.cpython-313.pyc", fixture + "rules/.DS_Store",
		fixture + "x.log"} {
		if !ignoredWith(t, path, option...) {
			t.Errorf("%s is not ignored", path)
		}
	}
}

// Semgrep's skipped trees and .gitignore's re-included ones are paths of the checkout: a move that leaves one naming
// its old place (as installer/tests/fixtures/ and installer/internal/backups/ were after the Go port) fails here.
// .semgrepignore's .git/, .venv/ and node_modules/ are trees a checkout may not have yet.
func TestTheIgnoreFilesNameOnlyPathsThatExist(t *testing.T) {
	root := repoRoot(t)
	generated := []string{".git/", ".venv/", "node_modules/"}
	check := func(file string, keep func(line string) (string, bool)) {
		for line := range strings.SplitSeq(readRepo(t, file), "\n") {
			path, ok := keep(strings.TrimSpace(line))
			if !ok {
				continue
			}
			path = strings.TrimSuffix(strings.TrimSuffix(path, "/**"), "/")
			if strings.ContainsAny(path, "*?[") {
				t.Errorf("%s: %q: a glob this test cannot check", file, line)
			} else if !exists(filepath.Join(root, path)) {
				t.Errorf("%s: %q names a path that does not exist", file, line)
			}
		}
	}
	check(".semgrepignore", func(line string) (string, bool) {
		return line, line != "" && !strings.HasPrefix(line, "#") && !slices.Contains(generated, line)
	})
	check(".gitignore", func(line string) (string, bool) { return strings.CutPrefix(line, "!") })
}
