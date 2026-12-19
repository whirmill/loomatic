package syncmain

// test_bootstrap_pin_selection.py's test_cli_subprocess_pin_selection_syncs_only_pinned_components.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLISubprocessPinSelectionSyncsOnlyPinnedComponents(t *testing.T) {
	repo := fixtureRepo(t)
	raw, _ := os.MkdirTemp("", "pin-selection-")
	t.Cleanup(func() { os.RemoveAll(raw) })
	root, _ := filepath.EvalSymlinks(raw)
	home := filepath.Join(root, "home")
	os.Mkdir(home, 0o777)
	var env []string
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if !strings.HasPrefix(name, "XDG_") && !strings.HasPrefix(name, "LOOMATIC_") && name != "CODEX_HOME" &&
			name != "PI_CODING_AGENT_DIR" && name != "HOME" && name != "CLAUDE_CONFIG_DIR" {
			env = append(env, entry)
		}
	}
	env = append(env, "HOME="+home, "CLAUDE_CONFIG_DIR=")
	check := func(done syncResult) {
		t.Helper()
		if done.code != 0 {
			t.Fatalf("exit %d: %s%s", done.code, done.stderr, done.stdout)
		}
		if _, err := os.Stat(filepath.Join(home, ".gitconfig")); err != nil {
			t.Fatal(err)
		}
		for _, relative := range []string{".claude/CLAUDE.md", ".codex/AGENTS.md", ".zshrc"} {
			if _, err := os.Stat(filepath.Join(home, relative)); err == nil {
				t.Fatalf("%s synced", relative)
			}
		}
	}
	install := []string{"install", "--yes", "--skip-dependency-install", "--home", home}
	check(runSync(t, repo, env, append(install, "--components", "git", "--pin-selection")...))
	check(runSync(t, repo, env, install...))
}
