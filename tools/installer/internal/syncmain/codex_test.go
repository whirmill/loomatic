package syncmain

// The standalone Codex commands (#311: the former render_codex_config.py and codex_source_inventory.py, checked equal
// to them on the checkout when they were ported): the inventory lists the selection's shared skills Codex gets as
// JSON; the render reports a dry run without writing and writes the managed ~/.codex/config.toml otherwise.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/codexinv"
)

func TestCodexSourceInventoryListsTheRuntimeSkills(t *testing.T) {
	repo := fixtureRepo(t)
	result := runSync(t, repo, gokit.Env(t), "codex-source-inventory")
	var payload map[string][]string
	if result.code != 0 || json.Unmarshal([]byte(result.stdout), &payload) != nil {
		t.Fatalf("%d %q %s", result.code, result.stdout, result.stderr)
	}
	resolved, _ := filepath.EvalSymlinks(repo)
	want, err := (&codexinv.Inventory{RepoRoot: resolved}).SelectedSkillNames(nil)
	if err != nil || len(want) == 0 || !slices.Equal(payload["runtime_skills"], want) || len(payload) != 1 {
		t.Fatalf("%v, want %v (%v)", payload, want, err)
	}
	if !strings.HasPrefix(result.stdout, "{\n  \"runtime_skills\": [\n    \"") {
		t.Fatalf("not json.dumps(indent=2): %q", result.stdout)
	}
}

func TestRenderCodexConfigDryRunWritesNothingAndARenderWrites(t *testing.T) {
	repo := fixtureRepo(t)
	home, _ := filepath.EvalSymlinks(t.TempDir()) // the render prints the resolved home
	env := gokit.Env(t, "HOME="+home)
	target := filepath.Join(home, ".codex/config.toml")
	dry := runSync(t, repo, env, "render-codex-config", "--dry-run")
	if dry.code != 0 || dry.stdout != "Would render "+target+"\n" {
		t.Fatalf("dry run: %d %q %s", dry.code, dry.stdout, dry.stderr)
	}
	if _, err := os.Lstat(target); err == nil {
		t.Fatal("the dry run wrote")
	}
	done := runSync(t, repo, env, "render-codex-config", "--home", home)
	if done.code != 0 || !strings.HasPrefix(done.stdout, "Rendered "+target+"\n") {
		t.Fatalf("render: %d %q %s", done.code, done.stdout, done.stderr)
	}
	if data, err := os.ReadFile(target); err != nil || len(data) == 0 {
		t.Fatalf("nothing rendered: %v", err)
	}
}

// With --home, the inventory is what a sync installs there: an optional skill only once its component is installed in
// that home (its marker), the always-installed ones either way.
func TestCodexSourceInventoryForAHomeListsItsOptionalSkillsOnly(t *testing.T) {
	repo := fixtureRepo(t)
	home := t.TempDir()
	inventory := func() []string {
		t.Helper()
		result := runSync(t, repo, gokit.Env(t), "codex-source-inventory", "--home", home)
		var payload map[string][]string
		if result.code != 0 || json.Unmarshal([]byte(result.stdout), &payload) != nil {
			t.Fatalf("%d %q %s", result.code, result.stdout, result.stderr)
		}
		return payload["runtime_skills"]
	}
	bare := inventory()
	if slices.Contains(bare, "semgrep") || !slices.Contains(bare, "implementation") {
		t.Fatalf("a home without the semgrep component: %v", bare)
	}
	marker := filepath.Join(home, ".local/state/loomatic/semgrep.installed")
	if err := os.MkdirAll(filepath.Dir(marker), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte("semgrep installed by loomatic bootstrap\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	with := inventory()
	if !slices.Contains(with, "semgrep") || len(with) != len(bare)+1 {
		t.Fatalf("a home with the semgrep component: %v (without: %v)", with, bare)
	}
}
