// Package codexinv is the memoized shared skill selection Codex gets for one installer run (the Python's
// codex_source_inventory.py): the shared method skills of the skills/ tree that skills/selection.toml selects, each
// skill's whole directory; reading the selection once keeps a run from observing a different one midway.
package codexinv

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/whirmill/loomatic/tools/installer/internal/skills"
)

// Error is an inventory failure.
type Error struct{ Message string }

func (e *Error) Error() string { return e.Message }

// Inventory is the selection of one run.
type Inventory struct {
	RepoRoot  string
	skillDirs map[string]string
	optional  map[string]bool
}

func (i *Inventory) load() (map[string]string, error) {
	if i.skillDirs != nil {
		return i.skillDirs, nil
	}
	selection, err := skills.Load(i.RepoRoot)
	if err != nil {
		return nil, &Error{"skills/selection.toml: " + err.Error()}
	}
	names := selection.Every()
	sources := collectSkillSources(filepath.Join(i.RepoRoot, "skills"))
	var missing []string
	for _, name := range names {
		if _, ok := sources[name]; !ok && !slices.Contains(missing, name) {
			missing = append(missing, name)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		return nil, &Error{fmt.Sprintf("skills/selection.toml references missing skills: %s", strings.Join(missing, ", "))}
	}
	i.skillDirs = map[string]string{}
	for _, name := range names {
		i.skillDirs[name] = sources[name]
	}
	i.optional = map[string]bool{}
	for _, skill := range selection.Optional {
		i.optional[skill.Name] = true
	}
	return i.skillDirs, nil
}

// SelectedSkillDirs is the source directories of the selected skills, sorted by name; optional: the enabled optional
// skills (nil: every one, the source view the checks validate).
func (i *Inventory) SelectedSkillDirs(optional *skills.Optional) ([]string, error) {
	dirs, err := i.load()
	if err != nil {
		return nil, err
	}
	var names []string
	for name := range dirs {
		names = append(names, name)
	}
	sort.Strings(names)
	var out []string
	for _, name := range names {
		if !i.optional[name] || optional == nil || slices.Contains(*optional, name) {
			out = append(out, dirs[name])
		}
	}
	return out, nil
}

// SelectedSkillNames is the selected skills' names.
func (i *Inventory) SelectedSkillNames(optional *skills.Optional) ([]string, error) {
	dirs, err := i.SelectedSkillDirs(optional)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, dir := range dirs {
		out = append(out, filepath.Base(dir))
	}
	return out, nil
}

// RuntimeSkills is the shared skills a sync installs into home for Codex: every always-installed one and the optional
// ones home has enabled (`installer/sync codex-source-inventory --home HOME`, the Codex skills diagnostic).
func RuntimeSkills(repo, home string) ([]string, error) {
	enabled, err := skills.EnabledOptional(repo, home, nil, nil)
	if err != nil {
		return nil, err
	}
	var names []string
	for name := range enabled {
		names = append(names, name)
	}
	optional := skills.Optional(names)
	return (&Inventory{RepoRoot: repo}).SelectedSkillNames(&optional)
}

// collectSkillSources is CollectSkillSources (a variable: the suites count the reads of skills/).
var collectSkillSources = CollectSkillSources

// CollectSkillSources is the skill directories of skills/ by name.
func CollectSkillSources(root string) map[string]string {
	out := map[string]string{}
	entries, err := os.ReadDir(root)
	if err != nil {
		return out
	}
	for _, entry := range entries {
		path := filepath.Join(root, entry.Name())
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			out[entry.Name()] = path
		}
	}
	return out
}
