package repo

// test_codex_skills.py's twin, with check_codex_skills.py's source checks (its runtime half, the installed layout and
// prompt discovery, is the installer's runtime probe): no retired skill tree or manifest, every workflow skill
// selected with a matching name and no stale sub-agent wording, and the baseline turning off the bundled .system
// skills by name.

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// workflowSkills are the shared method skills (skills/) Codex must load at runtime, like Pi and Claude.
var workflowSkills = []string{"database-workflow", "exploration", "git-publish-workflow", "forge-pr-workflow",
	"implementation", "incident-triage", "review", "security-audit"}

// disabledSystemSkills are Codex's bundled .system skills the baseline turns off by name.
var disabledSystemSkills = []string{"imagegen", "openai-docs", "skill-creator", "skill-installer"}

// staleOrchestrationMarkers is sub-agent wording a workflow skill must not carry: delegation rules live in the root
// contract.
var staleOrchestrationMarkers = []string{"If you are already running as", "do not delegate again to", "fork_context",
	"ROUTING_MODE=GENERIC_CHILD"}

// retiredCodexPaths are retired source paths that must not be recreated (relative to the repository, what it was).
var retiredCodexPaths = [][2]string{
	{"dotfiles/codex/.codex/generated", "Versioned generated Codex snapshots are no longer allowed"},
	{"dotfiles/codex/.codex/skills", "Vendored Codex skill catalog is retired and must not be recreated"},
	{"dotfiles/codex/.codex/fetched-skills.toml", "Fetched Codex skill manifest is retired and must not be recreated"},
}

// skillSelection is skills/selection.toml's skill names: the always-installed ones, then the optional ones (each in
// the file's order).
type skillSelection struct {
	skills, optional []string
}

func (s skillSelection) every() []string { return append(slices.Clone(s.skills), s.optional...) }

var tableHeader = regexp.MustCompile(`(?m)^\[(skills|optional\.([^\]]+))\]\s*$`)
var tableKey = regexp.MustCompile(`(?m)^([A-Za-z0-9_-]+)\s*=`)

// loadSkillSelection reads root's skills/selection.toml (its names in the file's order: the installer's
// skill_selection.load, whose dict keeps it).
func loadSkillSelection(t testing.TB, root string) skillSelection {
	t.Helper()
	text := readFile(t, filepath.Join(root, "skills/selection.toml"))
	data := tomlText(t, text, "skills/selection.toml")
	for key := range data {
		if key != "skills" && key != "optional" {
			t.Fatalf("skills/selection.toml: an unknown section %s", key)
		}
	}
	var selection skillSelection
	headers := tableHeader.FindAllStringSubmatchIndex(text, -1)
	for index, header := range headers {
		end := len(text)
		if index+1 < len(headers) {
			end = headers[index+1][0]
		}
		if header[4] >= 0 {
			selection.optional = append(selection.optional, text[header[4]:header[5]])
			continue
		}
		for _, key := range tableKey.FindAllStringSubmatch(text[header[1]:end], -1) {
			selection.skills = append(selection.skills, key[1])
		}
	}
	if !slices.Equal(slices.Sorted(maps.Keys(table(data, "skills"))), slices.Sorted(slices.Values(selection.skills))) ||
		!slices.Equal(slices.Sorted(maps.Keys(table(data, "optional"))), slices.Sorted(slices.Values(selection.optional))) {
		t.Fatal("skills/selection.toml: its tables are not in the one form this reader reads")
	}
	return selection
}

// selectedSkillDirs is the source directory of every selected skill (optional ones included), sorted by name, the
// Codex source inventory's view; a selected skill without a directory fails.
func selectedSkillDirs(t testing.TB, root string) []string {
	t.Helper()
	names := loadSkillSelection(t, root).every()
	var missing []string
	for _, name := range names {
		if !isDir(filepath.Join(root, "skills", name)) {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("skills/selection.toml references missing skills: %s", strings.Join(missing, ", "))
	}
	slices.Sort(names)
	dirs := make([]string, 0, len(names))
	for _, name := range names {
		dirs = append(dirs, filepath.Join(root, "skills", name))
	}
	return dirs
}

// disabledSkillNames are the names a config's [[skills.config]] entries turn off by name selector (the last entry
// per name wins; an entry with a path, or without a string name and a boolean enabled, is no name selector).
func disabledSkillNames(config map[string]any) []string {
	skills, ok := config["skills"].(map[string]any)
	if !ok {
		return nil
	}
	var entries []map[string]any
	switch listed := skills["config"].(type) {
	case []map[string]any:
		entries = listed
	case []any:
		for _, item := range listed {
			if entry, ok := item.(map[string]any); ok {
				entries = append(entries, entry)
			}
		}
	default:
		return nil
	}
	state := map[string]bool{}
	for _, entry := range entries {
		name, isName := entry["name"].(string)
		enabled, isBool := entry["enabled"].(bool)
		if _, hasPath := entry["path"]; !hasPath && isName && isBool {
			state[name] = enabled
		}
	}
	var disabled []string
	for name, enabled := range state {
		if !enabled {
			disabled = append(disabled, name)
		}
	}
	slices.Sort(disabled)
	return disabled
}

// exposedSkillName is the frontmatter name of a SKILL.md, else fallback.
func exposedSkillName(skillFile, fallback string) string {
	data, err := os.ReadFile(skillFile)
	if err != nil {
		return fallback
	}
	text := strings.ToValidUTF8(string(data), "�")
	if !strings.HasPrefix(text, "---\n") {
		return fallback
	}
	end := strings.Index(text[4:], "\n---\n")
	if end < 0 {
		return fallback
	}
	match := regexp.MustCompile(`(?m)^name:\s*["']?(.+?)["']?\s*$`).FindStringSubmatch(text[4 : 4+end])
	if match == nil || strings.TrimSpace(match[1]) == "" {
		return fallback
	}
	return strings.TrimSpace(match[1])
}

func orchestratingSkillProblems(sourceDir string) []string {
	name := filepath.Base(sourceDir)
	skillFile := filepath.Join(sourceDir, "SKILL.md")
	if !isFile(skillFile) {
		return []string{"Missing source SKILL.md for orchestrating skill: " + name}
	}
	data, _ := os.ReadFile(skillFile)
	normalized := flat(strings.ToValidUTF8(string(data), "�"))
	var found []string
	if exposed := exposedSkillName(skillFile, name); exposed != name {
		found = append(found, fmt.Sprintf("%s: frontmatter name must match directory name, got %s", name, pyRepr(exposed)))
	}
	var present []string
	for _, marker := range staleOrchestrationMarkers {
		if strings.Contains(normalized, marker) {
			present = append(present, marker)
		}
	}
	if len(present) > 0 {
		found = append(found, name+": stale sub-agent orchestration wording: "+strings.Join(present, ", "))
	}
	return found
}

// pyRepr is Python's repr of a string without quotes or backslashes in it ('text'), the form the checks' messages
// keep.
func pyRepr(text string) string { return "'" + text + "'" }

func retiredPathProblems(root string) []string {
	var found []string
	for _, retired := range retiredCodexPaths {
		if exists(filepath.Join(root, retired[0])) {
			found = append(found, retired[1]+": "+filepath.Join(root, retired[0]))
		}
	}
	return found
}

func codexSkillSourceProblems(t testing.TB, root string) []string {
	t.Helper()
	found := retiredPathProblems(root)
	dirs := selectedSkillDirs(t, root)
	var names []string
	for _, dir := range dirs {
		names = append(names, filepath.Base(dir))
	}
	var missing []string
	for _, skill := range slices.Sorted(slices.Values(workflowSkills)) {
		if !slices.Contains(names, skill) {
			missing = append(missing, skill)
		}
	}
	if len(missing) > 0 {
		found = append(found, "Workflow skills are not installed as runtime skills: "+strings.Join(missing, ", "))
	}
	for _, dir := range dirs {
		if slices.Contains(workflowSkills, filepath.Base(dir)) {
			found = append(found, orchestratingSkillProblems(dir)...)
		}
	}
	disabled := disabledSkillNames(tomlText(t, readFile(t, filepath.Join(root, "dotfiles/codex/.codex/config.toml")), "config.toml"))
	var off []string
	for _, skill := range slices.Sorted(slices.Values(disabledSystemSkills)) {
		if !slices.Contains(disabled, skill) {
			off = append(off, skill)
		}
	}
	if len(off) > 0 {
		found = append(found, "Baseline [[skills.config]] does not turn off these .system skills by name: "+strings.Join(off, ", "))
	}
	return found
}

func TestRepositorySkillSourcesHold(t *testing.T) {
	if problems := codexSkillSourceProblems(t, repoRoot(t)); len(problems) > 0 {
		t.Errorf("%v", problems)
	}
}

func TestRetiredPathsMustNotReturn(t *testing.T) {
	for _, retired := range retiredCodexPaths {
		root := filepath.Join(t.TempDir(), "repo")
		if err := os.MkdirAll(filepath.Join(root, retired[0]), 0o755); err != nil {
			t.Fatal(err)
		}
		want := []string{retired[1] + ": " + filepath.Join(root, retired[0])}
		if got := retiredPathProblems(root); !slices.Equal(got, want) {
			t.Errorf("%s: %v", retired[0], got)
		}
	}
}

func TestRetiredPathsAreAbsentFromTheRepository(t *testing.T) {
	if problems := retiredPathProblems(repoRoot(t)); len(problems) > 0 {
		t.Errorf("%v", problems)
	}
}

func TestWorkflowSkillsAreSelected(t *testing.T) {
	var selected []string
	for _, dir := range selectedSkillDirs(t, repoRoot(t)) {
		selected = append(selected, filepath.Base(dir))
	}
	for _, skill := range workflowSkills {
		if !slices.Contains(selected, skill) {
			t.Errorf("%s is not selected", skill)
		}
	}
}

func TestBaselineTurnsOffTheSystemSkills(t *testing.T) {
	disabled := disabledSkillNames(tomlMap(t, "dotfiles/codex/.codex/config.toml"))
	for _, skill := range disabledSystemSkills {
		if !slices.Contains(disabled, skill) {
			t.Errorf("the baseline does not turn off %s", skill)
		}
	}
}

func TestDisabledSkillNamesLastEntryWinsAndIgnoresPathSelectors(t *testing.T) {
	config := map[string]any{"skills": map[string]any{"config": []any{
		map[string]any{"name": "alpha", "enabled": false},
		map[string]any{"name": "beta", "enabled": false},
		map[string]any{"name": "beta", "enabled": true},
		map[string]any{"path": "/x/SKILL.md", "name": "gamma", "enabled": false},
		map[string]any{"name": "delta", "enabled": "no"},
	}}}
	if got := disabledSkillNames(config); !slices.Equal(got, []string{"alpha"}) {
		t.Errorf("got %v", got)
	}
	if got := disabledSkillNames(map[string]any{"skills": map[string]any{"config": "bad"}}); len(got) != 0 {
		t.Errorf("a bad config: %v", got)
	}
}

func TestOrchestratingSkillNameAndStaleWording(t *testing.T) {
	source := filepath.Join(t.TempDir(), "review")
	if err := os.Mkdir(source, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := orchestratingSkillProblems(source); !slices.Equal(got, []string{"Missing source SKILL.md for orchestrating skill: review"}) {
		t.Errorf("no SKILL.md: %v", got)
	}
	writeFile(t, filepath.Join(source, "SKILL.md"), "---\nname: review\n---\nPlain method.\n")
	if got := orchestratingSkillProblems(source); len(got) != 0 {
		t.Errorf("a plain skill: %v", got)
	}
	for _, marker := range staleOrchestrationMarkers {
		writeFile(t, filepath.Join(source, "SKILL.md"), "---\nname: reviewer\n---\n"+marker+"\n")
		want := []string{"review: frontmatter name must match directory name, got 'reviewer'",
			"review: stale sub-agent orchestration wording: " + marker}
		if got := orchestratingSkillProblems(source); !slices.Equal(got, want) {
			t.Errorf("%s: %v", marker, got)
		}
	}
}
