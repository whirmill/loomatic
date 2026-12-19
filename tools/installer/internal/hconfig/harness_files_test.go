package hconfig_test

// test_hook_file_step.py (HarnessFilesTests): the exact harness files (HarnessFiles) on the fixture repository:
// the root contract first, then the skills under the harness's skills root; a duplicate target and a harness with
// no exact skill copies are refused.

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
	"github.com/whirmill/loomatic/tools/installer/internal/harness"
	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
	"github.com/whirmill/loomatic/tools/installer/internal/skills"
)

func TestContractFirstThenSkillsUnderTheHarnessRoot(t *testing.T) {
	repo, err := fixture.FixtureRepo()
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	none := skills.Optional{}
	engram := hconfig.Extra{Source: "skills/engram-memory/SKILL.md", Name: "engram-memory"}
	agy := harness.Antigravity
	pairs, err := hconfig.HarnessFiles(repo, home, agy, &none, []hconfig.Extra{engram})
	if err != nil {
		t.Fatal(err)
	}
	if want := (hconfig.Pair{Source: filepath.Join(repo, agy.Contract), Target: filepath.Join(home, agy.InstalledContract)}); pairs[0] != want {
		t.Errorf("first pair %v, want %v", pairs[0], want)
	}
	root := filepath.Join(home, agy.Skills) + string(filepath.Separator)
	for _, pair := range pairs[1:] {
		if !strings.HasPrefix(pair.Target, root) {
			t.Errorf("%s is not under %s", pair.Target, root)
		}
	}
	last := hconfig.Pair{Source: filepath.Join(repo, "skills/engram-memory/SKILL.md"),
		Target: filepath.Join(home, agy.Skills, "engram-memory/SKILL.md")}
	if pairs[len(pairs)-1] != last {
		t.Errorf("last pair %v, want %v", pairs[len(pairs)-1], last)
	}
	if _, err := hconfig.HarnessFiles(repo, home, agy, &none, []hconfig.Extra{engram, engram}); err == nil ||
		err.Error() != "Duplicate Antigravity source whitelist target" {
		t.Errorf("duplicate: %v", err)
	}
	if _, err := hconfig.HarnessFiles(repo, home, harness.Codex, &none, nil); err == nil ||
		!strings.Contains(err.Error(), "Codex installs no exact skill copies") {
		t.Errorf("codex: %v", err)
	}
}
