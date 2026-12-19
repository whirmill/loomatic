package repo

// The port of test_gitignore_runtime.py (#312): harness runtime, auth and machine-local overrides written into the
// checkout stay untracked; the portable baselines stay versioned.

import (
	"os/exec"
	"path/filepath"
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
	command := exec.Command("git", "check-ignore", "-q", "--no-index", path)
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
