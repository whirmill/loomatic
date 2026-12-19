package syncmain

// test_bootstrap_mux_backend.py's command-line test: --yes with no flag writes nothing; the flag writes it.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheMuxBackendFlagIsOptionalAndExplicit(t *testing.T) {
	repo := fixtureRepo(t)
	raw, _ := os.MkdirTemp("", "h")
	t.Cleanup(func() { os.RemoveAll(raw) })
	root, _ := filepath.EvalSymlinks(raw)
	home := filepath.Join(root, "home")
	if err := os.Mkdir(home, 0o777); err != nil {
		t.Fatal(err)
	}
	var env []string
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if !strings.HasPrefix(name, "XDG_") && !strings.HasPrefix(name, "LOOMATIC_") && name != "CODEX_HOME" {
			env = append(env, entry)
		}
	}
	env = append(env, "HOME="+home, "CLAUDE_CONFIG_DIR=")
	install := func(args ...string) syncResult {
		return runSync(t, repo, env, append([]string{"install", "--yes", "--skip-dependency-install", "--home", home},
			args...)...)
	}
	config := filepath.Join(home, ".config/loomux/config.toml")
	done := install("--components", "mux")
	if done.code != 0 {
		t.Fatalf("exit %d: %s%s", done.code, done.stderr, done.stdout)
	}
	if _, err := os.Stat(config); err == nil || !strings.Contains(done.stdout, "loomux backend set rex|herdr") {
		t.Fatalf("config written or no next step: %s", done.stdout)
	}
	done = install("--components", "mux", "--mux-backend", "herdr")
	if data, _ := os.ReadFile(config); done.code != 0 || string(data) != "backend = \"herdr\"\n" ||
		strings.Contains(done.stdout, "loomux backend set rex|herdr") {
		t.Fatalf("exit %d, config %q: %s%s", done.code, data, done.stderr, done.stdout)
	}
	// A later --yes run without the flag keeps the choice.
	done = install("--components", "mux")
	if data, _ := os.ReadFile(config); done.code != 0 || string(data) != "backend = \"herdr\"\n" {
		t.Fatalf("exit %d, config %q: %s", done.code, data, done.stderr)
	}
	done = install("--components", "mux", "--mux-backend", "tmux")
	if data, _ := os.ReadFile(config); done.code != 2 || !strings.Contains(done.stderr, "invalid choice: 'tmux'") ||
		string(data) != "backend = \"herdr\"\n" {
		t.Fatalf("exit %d, config %q: %s", done.code, data, done.stderr)
	}
}
