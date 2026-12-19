package codexinv

// test_bootstrap_sync.py (test_codex_source_selection_is_cached_per_inventory): an inventory reads the shared
// skills/ tree once; the source view lists every skill, a home's view only the enabled optional ones. Python's patch
// of collect_skill_sources is the collectSkillSources variable here.

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/skills"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCodexSourceSelectionIsCachedPerInventory(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "skills/demo/SKILL.md"), "---\nname: demo\n---\n")
	write(t, filepath.Join(root, "skills/extra/SKILL.md"), "---\nname: extra\n---\n")
	write(t, filepath.Join(root, "skills/selection.toml"),
		"[skills]\ndemo = [\"SKILL.md\"]\n\n[optional.extra]\ncomponent = \"extra-tool\"\nfiles = [\"SKILL.md\"]\n")
	var calls []string
	saved := collectSkillSources
	t.Cleanup(func() { collectSkillSources = saved })
	collectSkillSources = func(path string) map[string]string { calls = append(calls, path); return saved(path) }
	inventory := &Inventory{RepoRoot: root}
	names := func(optional *skills.Optional) []string {
		t.Helper()
		got, err := inventory.SelectedSkillNames(optional)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	none, extra := skills.Optional{}, skills.Optional{"extra"}
	if got := names(nil); !slices.Equal(got, []string{"demo", "extra"}) {
		t.Errorf("inventory lost a skill: %v", got)
	}
	if got := names(&none); !slices.Equal(got, []string{"demo"}) {
		t.Errorf("a disabled optional skill: %v", got)
	}
	if got := names(&extra); !slices.Equal(got, []string{"demo", "extra"}) {
		t.Errorf("an enabled optional skill was dropped: %v", got)
	}
	// One read of the shared skills/ tree, memoized.
	if !slices.Equal(calls, []string{filepath.Join(root, "skills")}) {
		t.Errorf("the skills/ tree was collected %d times instead of once", len(calls))
	}
}
