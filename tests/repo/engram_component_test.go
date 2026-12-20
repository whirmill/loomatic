package repo

// The port of test_engram_component.py (#312): the engram-memory component's real sources, what the installer's suites
// (on a fixture repository) cannot check on stand-ins. The component is a default on every platform, its go sync roots
// name the checkout's Go command package (loomem, #334), and every harness gets the one engram-memory skill, which
// names the loomem command alone (#334: its former names are no longer installed since v0.4.0). The installer's tables
// (engramcfg.Files, antigravitycfg.ExtraSkills) are read from their Go source.

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestEngramComponentIsDefaultAndSourcesExist(t *testing.T) {
	manifest := tomlMap(t, "installer/manifest.toml")
	for _, platform := range []string{"darwin", "linux", "default"} {
		if !slices.Contains(stringList(t, table(manifest, "defaults", "components")[platform]), "engram-memory") {
			t.Errorf("engram-memory is no %s default", platform)
		}
	}
	root := repoRoot(t)
	for _, file := range goList(t, loadGoPackage(t, "tools/installer/internal/engramcfg").value(t, "Files")) {
		source := goList(t, file)[0].(string)
		if !isFile(filepath.Join(root, source)) {
			t.Errorf("%s is missing", source)
		}
	}
	roots, _ := table(manifest, "components", "engram-memory")["sync_roots"].([]map[string]any)
	var sources []string
	for _, entry := range roots {
		sources = append(sources, entry["source"].(string))
	}
	slices.Sort(sources)
	sources = slices.Compact(sources) // a set
	if !slices.Equal(sources, []string{"tools/engram/cmd/loomem"}) {
		t.Fatalf("the sync roots: %v", sources)
	}
	for _, source := range sources {
		main := readFile(t, filepath.Join(root, source, "main.go"))
		if !strings.HasPrefix(main, "// Command ") || !strings.Contains(main, "\npackage main\n") {
			t.Errorf("%s/main.go is no documented command", source)
		}
	}
}

func TestOneEngramSkillSourceForEveryHarness(t *testing.T) {
	// Every harness gets the same global skill; the thin Pi package does not copy one into itself.
	engram := loadGoPackage(t, "tools/installer/internal/engramcfg")
	source := goString(t, engram, "SkillSource")
	text := readRepo(t, source)
	if !strings.HasPrefix(text, "---\nname: engram-memory\n") {
		t.Error("engram-memory lost its front matter")
	}
	if !strings.Contains(text, "The CLI is `loomem`.") || strings.Contains(text, "agent-memory") ||
		strings.Contains(text, "pi-memory") {
		t.Error("the skill does not name loomem alone (#334: its former names are no longer installed)")
	}
	if committed := strings.Fields(gitOutput(t, "-C", repoRoot(t), "ls-files", "*/engram-memory/SKILL.md")); !slices.Equal(committed, []string{source}) {
		t.Errorf("committed copies: %v", committed)
	}
	var skillSources []string
	pi := false
	for _, file := range goList(t, engram.value(t, "Files")) {
		fields := goList(t, file)
		if strings.HasSuffix(fields[1].(string), "/SKILL.md") && !slices.Contains(skillSources, fields[0].(string)) {
			skillSources = append(skillSources, fields[0].(string))
		}
		if fields[0] == source && fields[1] == ".pi/agent/skills/engram-memory/SKILL.md" && fields[2] == int64(0o644) {
			pi = true
		}
	}
	if !slices.Equal(skillSources, []string{source}) {
		t.Errorf("the skill sources: %v", skillSources)
	}
	if !pi {
		t.Error("Pi does not get the skill at .pi/agent/skills/engram-memory/SKILL.md, mode 0644")
	}
	extra := false
	for _, item := range goList(t, loadGoPackage(t, "tools/installer/internal/antigravitycfg").value(t, "ExtraSkills")) {
		fields := goFields(t, item)
		extra = extra || (fields["Source"] == source && fields["Name"] == "engram-memory")
	}
	if !extra {
		t.Error("Antigravity's extra skills do not install engram-memory from its source")
	}
}
