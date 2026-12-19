package syncmain

// test_one_backend_per_machine.py's test_the_configuration_only_sync_keeps_the_herdr_a_home_has: the post-merge's
// command on a development machine keeps Herdr synced, recorded and marked.

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

func TestTheConfigurationOnlySyncKeepsTheHerdrAHomeHas(t *testing.T) {
	repo := fixtureRepo(t)
	raw, _ := os.MkdirTemp("", "h")
	t.Cleanup(func() { os.RemoveAll(raw) })
	root, _ := filepath.EvalSymlinks(raw)
	home := filepath.Join(root, "home")
	for path, text := range map[string]string{
		".local/state/loomatic/installed.json": `{"format": 1, "dependencies": [], "components": ["git", "herdr", "mux", "rex", "zsh"]}`,
		".antidote/antidote.zsh":               "# fixture\n"} {
		os.MkdirAll(filepath.Dir(filepath.Join(home, path)), 0o777)
		if err := os.WriteFile(filepath.Join(home, path), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// herdr's and rex's Go commands (#308): the pinned Go, stood in for.
	if _, err := fixture.ProvideFakeGo(home, repo); err != nil {
		t.Fatal(err)
	}
	var env []string
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if !strings.HasPrefix(name, "XDG_") && !strings.HasPrefix(name, "LOOMATIC_") && !strings.HasPrefix(name, "MUX_") &&
			name != "CODEX_HOME" && name != "HOME" && name != "CLAUDE_CONFIG_DIR" && name != "PATH" {
			env = append(env, entry)
		}
	}
	env = append(env, "HOME="+home, "CLAUDE_CONFIG_DIR=", "PATH="+gokit.SystemPath(), "LOOMATIC_REX_AGENT_SETUP=0",
		"LOOMATIC_HERDR_AGENT_SETUP=0")
	done := runSync(t, repo, env, "install", "--yes", "--skip-dependency-install", "--home", home)
	if done.code != 0 {
		t.Fatalf("exit %d: %s%s", done.code, done.stderr, done.stdout)
	}
	for _, relative := range []string{".config/herdr/config.toml", ".local/state/loomatic/herdr.installed",
		".local/state/loomatic/rex.installed"} {
		if _, err := os.Stat(filepath.Join(home, relative)); err != nil {
			t.Fatalf("%s: %v", relative, err)
		}
	}
	data, _ := os.ReadFile(filepath.Join(home, ".local/state/loomatic/installed.json"))
	record, err := py.Loads(string(data))
	if err != nil {
		t.Fatal(err)
	}
	components, _ := py.StringList(py.Dict(record).Value("components"))
	if !slices.Contains(components, "herdr") || !slices.Contains(components, "rex") {
		t.Fatalf("components %v", components)
	}
}
