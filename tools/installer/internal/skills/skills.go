// Package skills is the one shared skill selection (skills/selection.toml) every harness installs from the skills/
// tree (the Python's skill_selection.py).
//
// [skills] maps each always-installed method skill to its exact source files (each list names SKILL.md). A file is
// a path inside skills/<skill>/, or an inline table { path = "<inside the skill>", source = "tools/<...>" }: the
// skill's installed file at path comes from that repository file under tools/ (SKILL.md never does).
// [optional.<skill>] gates a skill on an opt-in component: such a skill is installed only where its component is
// installed (selected in the current run, or its installed marker or install record entry exists in the home).
package skills

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/whirmill/loomatic/tools/installer/internal/harness"
	"github.com/whirmill/loomatic/tools/installer/internal/manifest"
	"github.com/whirmill/loomatic/tools/installer/internal/paths"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

const (
	SelectionPath = "skills/selection.toml"
	ManifestPath  = "installer/manifest.toml"
	// ExternalRoot is the one repository root an external source may name (a tool's own sources).
	ExternalRoot = "tools"
)

// Target is where a harness that copies exact files keeps the shared skills ("" for Codex, which mirrors whole
// directories under a receipt).
func Target(key string) string {
	h, _ := harness.ByKey(key)
	return h.Skills
}

// Skill is one skill of the selection: its files and, for an optional one, its component.
type Skill struct {
	Name      string
	Files     []string
	Component string // "" for an always-installed skill
}

// Selection is skills/selection.toml.
type Selection struct {
	Skills   []Skill                      // always installed, in order
	Optional []Skill                      // gated on a component, in order
	Sources  map[string]map[string]string // skill -> {file: its external source}
}

// Files is a skill's files.
func (s *Selection) Files(name string) []string {
	for _, skill := range append(slices.Clone(s.Skills), s.Optional...) {
		if skill.Name == name {
			return skill.Files
		}
	}
	return nil
}

// Source is where the skill's file comes from: its external source, else skills/<name>/<relative>.
func (s *Selection) Source(repo, name, relative string) (string, error) {
	external, ok := s.Sources[name][relative]
	if !ok {
		return filepath.Join(repo, "skills", name, relative), nil
	}
	// Resolved when used, not only checked as text: a symlink must not lead outside tools/, and the source must be a
	// file, so every harness's sync refuses the same bad mapping the same way.
	real := Resolve(filepath.Join(repo, external))
	root := Resolve(filepath.Join(repo, ExternalRoot))
	info, err := os.Stat(real)
	if !IsRelativeTo(real, root) || err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("Invalid skill selection source for %s: %s is not a file under %s/", name,
			py.ReprString(external), ExternalRoot)
	}
	return filepath.Join(repo, external), nil
}

// Every is every skill a harness may install, always-installed first.
func (s *Selection) Every() []string {
	var names []string
	for _, skill := range append(slices.Clone(s.Skills), s.Optional...) {
		names = append(names, skill.Name)
	}
	return names
}

// Resolve is Path.resolve() (strict=False, os.path.realpath): every link followed, a dangling one too (to its
// target, whatever exists of it resolved), the missing rest appended; a link loop is left as it is.
func Resolve(path string) string { return resolve(path, 0) }

// maxLinks bounds the links resolve follows (a loop).
const maxLinks = 40

func resolve(path string, links int) string {
	path, _ = filepath.Abs(path)
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	parent, base := filepath.Dir(path), filepath.Base(path)
	if parent == path {
		return path
	}
	directory := resolve(parent, links)
	joined := filepath.Join(directory, base)
	if target, err := os.Readlink(joined); err == nil && links < maxLinks {
		if !filepath.IsAbs(target) {
			target = filepath.Join(directory, target)
		}
		return resolve(target, links+1)
	}
	return joined
}

// IsRelativeTo is PurePath.is_relative_to.
func IsRelativeTo(path, base string) bool {
	path, base = filepath.Clean(path), filepath.Clean(base)
	return path == base || strings.HasPrefix(path, strings.TrimSuffix(base, "/")+"/")
}

func relative(item any) bool {
	text, ok := item.(string)
	if !ok {
		return false
	}
	parts := strings.Split(text, "/")
	if strings.HasPrefix(text, "/") {
		return false
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func filesOf(value any, where string) ([]string, map[string]string, error) {
	list, ok := value.([]any)
	if !ok {
		return nil, nil, fmt.Errorf("Invalid skill selection: %s must list SKILL.md and each file once", where)
	}
	var files []any
	sources := map[string]string{}
	for _, item := range list {
		entry, isTable := py.AsDict(item)
		if !isTable {
			files = append(files, item)
			continue
		}
		keys := entry.Keys()
		sort.Strings(keys)
		if !slices.Equal(keys, []string{"path", "source"}) {
			return nil, nil, fmt.Errorf("Invalid skill selection entry in %s: %s (an external source is "+
				"{ path = ..., source = ... })", where, py.Repr(item))
		}
		path, source := entry.Value("path"), entry.Value("source")
		sourceText, _ := source.(string)
		if !relative(source) || strings.Split(sourceText, "/")[0] != ExternalRoot || strings.Count(sourceText, "/") < 1 {
			return nil, nil, fmt.Errorf("Invalid skill selection source in %s: %s is not a file under %s/", where,
				py.Repr(source), ExternalRoot)
		}
		if py.Equal(path, "SKILL.md") {
			return nil, nil, fmt.Errorf("Invalid skill selection source in %s: SKILL.md comes from the skill's "+
				"directory", where)
		}
		files = append(files, path)
		if text, ok := path.(string); ok {
			sources[text] = sourceText
		}
	}
	var paths []string
	for _, item := range files {
		if !relative(item) {
			return nil, nil, fmt.Errorf("Invalid skill selection path in %s: %s", where, py.Repr(item))
		}
		paths = append(paths, item.(string))
	}
	unique := map[string]bool{}
	for _, path := range paths {
		unique[path] = true
	}
	if !slices.Contains(paths, "SKILL.md") || len(unique) != len(paths) {
		return nil, nil, fmt.Errorf("Invalid skill selection: %s must list SKILL.md and each file once", where)
	}
	return paths, sources, nil
}

func checkName(value string) (string, error) {
	if value == "" || strings.Contains(value, "/") || value == "." || value == ".." {
		return "", fmt.Errorf("Invalid skill name in the skill selection: %s", py.ReprString(value))
	}
	return value, nil
}

// Load reads skills/selection.toml of repo.
func Load(repo string) (*Selection, error) {
	text, err := os.ReadFile(filepath.Join(repo, SelectionPath))
	if err != nil {
		return nil, err
	}
	data, err := py.LoadsTOML(string(text))
	if err != nil {
		return nil, err
	}
	extra := false
	for _, key := range data.Keys() {
		if key != "skills" && key != "optional" {
			extra = true
		}
	}
	table, ok := py.AsDict(data.Value("skills"))
	if extra || !ok {
		return nil, errors.New("Invalid skill selection sections: [skills] and optional [optional.<skill>] only")
	}
	selection := &Selection{Sources: map[string]map[string]string{}}
	for _, name := range table.Keys() {
		files, external, err := filesOf(table.Value(name), "skills."+name)
		if err != nil {
			return nil, err
		}
		if _, err := checkName(name); err != nil {
			return nil, err
		}
		selection.Skills = append(selection.Skills, Skill{Name: name, Files: files})
		if len(external) > 0 {
			selection.Sources[name] = external
		}
	}
	rawOptional, ok := py.AsDict(py.GetOr(data, "optional", py.NewObject()))
	if !ok {
		return nil, errors.New("Invalid skill selection section optional: must be a table of [optional.<skill>]")
	}
	for _, name := range rawOptional.Keys() {
		entry, isTable := py.AsDict(rawOptional.Value(name))
		keys := entry.Keys()
		sort.Strings(keys)
		component, isText := entry.Value("component").(string)
		if !isTable || !slices.Equal(keys, []string{"component", "files"}) || !isText || component == "" {
			return nil, fmt.Errorf("Invalid skill selection entry optional.%s: needs component and files only", name)
		}
		for _, skill := range selection.Skills {
			if skill.Name == name {
				return nil, fmt.Errorf("Skill %s is both always installed and optional", name)
			}
		}
		files, external, err := filesOf(entry.Value("files"), "optional."+name)
		if err != nil {
			return nil, err
		}
		if _, err := checkName(name); err != nil {
			return nil, err
		}
		selection.Optional = append(selection.Optional, Skill{Name: name, Files: files, Component: component})
		if len(external) > 0 {
			selection.Sources[name] = external
		}
	}
	return selection, nil
}

// Manifest is the repository's installer manifest ({} when it has none): renamed_from and adopts_dependencies decide
// whether a home has a component.
func Manifest(repo string) (*py.Object, error) {
	text, err := os.ReadFile(filepath.Join(repo, ManifestPath))
	if errors.Is(err, fs.ErrNotExist) {
		return py.NewObject(), nil
	}
	if err != nil {
		return nil, err
	}
	return py.LoadsTOML(string(text))
}

func lexists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// HasMarker reports the component's installed marker (or a former name's, renamed_from) exists in home. known: the
// manifest (nil: none, so only the name's own marker counts).
func HasMarker(home, component string, known *py.Object) bool {
	if known == nil {
		known = py.NewObject()
	}
	config := py.Dict(py.GetOr(manifest.Components(known), component, nil))
	names := []string{component}
	for _, former := range py.Iter(orEmpty(config.Value("renamed_from"))) {
		names = append(names, py.Str(former))
	}
	for _, name := range names {
		if lexists(filepath.Join(home, paths.State, name+".installed")) {
			return true
		}
	}
	return false
}

// ComponentInstalled reports the component's installed marker (or a former name's, renamed_from) exists, or the
// last install's record shows it (named, by a former name too, or adopted from the dependencies it lists). known:
// the manifest (nil: none, so only the name and its own marker count).
func ComponentInstalled(home, component string, known *py.Object) bool {
	if known == nil {
		known = py.NewObject()
	}
	if HasMarker(home, component, known) {
		return true
	}
	data, err := os.ReadFile(filepath.Join(home, paths.InstallRecord))
	if err != nil {
		return false
	}
	record, err := py.Loads(string(data))
	if err != nil {
		return false
	}
	if _, ok := py.AsDict(record); !ok {
		return false
	}
	return manifest.RecordedComponents(known, record)[component]
}

func orEmpty(value any) any {
	if !py.Truthy(value) {
		return []any{}
	}
	return value
}

// GoSkippedKey is the install record's list of components recorded while their Go commands were skipped on a home
// that did not have them (app.GoUnready): they bring no optional skill until a run builds their commands.
const GoSkippedKey = "go_skipped"

// GoSkipped is the components the home's install record lists under GoSkippedKey.
func GoSkipped(home string) map[string]bool {
	out := map[string]bool{}
	data, err := os.ReadFile(filepath.Join(home, paths.InstallRecord))
	if err != nil {
		return out
	}
	record, err := py.Loads(string(data))
	if err != nil {
		return out
	}
	dict, ok := py.AsDict(record)
	if !ok {
		return out
	}
	listed, ok := dict.Value(GoSkippedKey).([]any)
	if !ok {
		return out
	}
	for _, item := range listed {
		if name, ok := item.(string); ok {
			out[name] = true
		}
	}
	return out
}

// EnabledOptional is the optional skills whose component this run selects or this home has installed. A component
// the home has only without its Go commands (GoSkipped), or one in without (this run cannot build its Go commands and
// the home did not have it: its marker may be written mid-run), counts only when this run selects it.
func EnabledOptional(repo, home string, components, without []string) (map[string]bool, error) {
	known, err := Manifest(repo)
	if err != nil {
		return nil, err
	}
	selection, err := Load(repo)
	if err != nil {
		return nil, err
	}
	off := GoSkipped(home)
	for _, name := range without {
		off[name] = true
	}
	enabled := map[string]bool{}
	for _, skill := range selection.Optional {
		if slices.Contains(components, skill.Component) ||
			(!off[skill.Component] && ComponentInstalled(home, skill.Component, known)) {
			enabled[skill.Name] = true
		}
	}
	return enabled, nil
}

// Optional is the enabled optional skills of a run: nil means the ones the home has installed (Python's None).
type Optional []string

// enabled resolves optional (nil: the home's).
func enabled(repo, home string, optional *Optional) (map[string]bool, error) {
	if optional == nil {
		return EnabledOptional(repo, home, nil, nil)
	}
	out := map[string]bool{}
	for _, name := range *optional {
		out[name] = true
	}
	return out, nil
}

// Selected is (skill, files) for this home: every always-installed skill, then the enabled optional ones.
func Selected(repo, home string, optional *Optional) ([]Skill, error) {
	selection, err := Load(repo)
	if err != nil {
		return nil, err
	}
	on, err := enabled(repo, home, optional)
	if err != nil {
		return nil, err
	}
	out := slices.Clone(selection.Skills)
	for _, skill := range selection.Optional {
		if on[skill.Name] {
			out = append(out, skill)
		}
	}
	return out, nil
}

// Entry is one file of a skill and its source.
type Entry struct {
	Skill, Relative, Source string
}

// Whitelist is the (skill, relative file, its source) triples, as Selected orders them.
func Whitelist(repo, home string, optional *Optional) ([]Entry, error) {
	selection, err := Load(repo)
	if err != nil {
		return nil, err
	}
	selected, err := Selected(repo, home, optional)
	if err != nil {
		return nil, err
	}
	var out []Entry
	for _, skill := range selected {
		for _, item := range skill.Files {
			source, err := selection.Source(repo, skill.Name, item)
			if err != nil {
				return nil, err
			}
			out = append(out, Entry{skill.Name, item, source})
		}
	}
	return out, nil
}

// UnselectedCopies is the harness's copies of optional skills that are not enabled, split into exact managed copies
// (the selected files with the repository's content, nothing else, no symlink) and modified ones.
func UnselectedCopies(repo, home, key string, optional *Optional) (exact, modified []string, err error) {
	selection, err := Load(repo)
	if err != nil {
		return nil, nil, err
	}
	on, err := enabled(repo, home, optional)
	if err != nil {
		return nil, nil, err
	}
	for _, skill := range selection.Optional {
		target := filepath.Join(home, Target(key), skill.Name)
		if on[skill.Name] || !lexists(target) {
			continue
		}
		sources := map[string]string{}
		for _, item := range skill.Files {
			source, err := selection.Source(repo, skill.Name, item)
			if err != nil {
				return nil, nil, err
			}
			sources[item] = source
		}
		if ExactCopy(home, target, sources) {
			exact = append(exact, target)
		} else {
			modified = append(modified, target)
		}
	}
	return exact, modified, nil
}

// walk lists every entry under root (relative, slash-separated) with whether it is a real directory (not a link);
// links are not followed, as Path.rglob.
func walk(root string) (files, dirs []string) {
	_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || path == root {
			return nil
		}
		relative, _ := filepath.Rel(root, path)
		relative = filepath.ToSlash(relative)
		if entry.IsDir() {
			dirs = append(dirs, relative)
		} else {
			files = append(files, relative)
		}
		return nil
	})
	return files, dirs
}

// TreeFiles is every file under a skill's source directory (relative, sorted), without Python caches: what Codex,
// which mirrors whole skill directories, installs from it.
func TreeFiles(source string) []string {
	files, _ := walk(source)
	var out []string
	for _, item := range files {
		if slices.Contains(strings.Split(item, "/"), "__pycache__") || strings.HasSuffix(item, ".pyc") {
			continue
		}
		out = append(out, item)
	}
	sort.Strings(out)
	return out
}

// Assembled is what Codex installs for a skill: every file of skills/<name> (TreeFiles) and each external source of
// the selection at its path inside the skill, sorted by path. A path both in the directory and mapped from an
// external source is refused.
func Assembled(repo, name string) ([][2]string, error) {
	root := filepath.Join(repo, "skills", name)
	files := map[string]string{}
	for _, item := range TreeFiles(root) {
		files[item] = filepath.Join(root, item)
	}
	selection, err := Load(repo)
	if err != nil {
		return nil, err
	}
	external := selection.Sources[name]
	var keys []string
	for item := range external {
		keys = append(keys, item)
	}
	sort.Strings(keys)
	for _, item := range keys {
		if _, ok := files[item]; ok {
			return nil, fmt.Errorf("Invalid skill selection: %s/%s is both in skills/%s and mapped from %s", name,
				item, name, external[item])
		}
		files[item] = filepath.Join(repo, external[item])
	}
	var out [][2]string
	for item, source := range files {
		out = append(out, [2]string{item, source})
	}
	sort.Slice(out, func(i, j int) bool { return out[i][0] < out[j][0] })
	return out, nil
}

func isLink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// ExactCopy reports the target holds exactly these files (relative path -> its source), with their sources'
// content, and nothing else, no symlink.
func ExactCopy(home, target string, sources map[string]string) bool {
	for parent := filepath.Dir(target); IsRelativeTo(parent, home) && parent != filepath.Clean(home); parent = filepath.Dir(parent) {
		if isLink(parent) {
			return false
		}
	}
	if info, err := os.Lstat(target); err != nil || !info.IsDir() {
		return false
	}
	files, dirs := walk(target)
	want := make([]string, 0, len(sources))
	for item := range sources {
		want = append(want, item)
	}
	sort.Strings(want)
	sort.Strings(files)
	if !slices.Equal(files, want) {
		return false
	}
	expected := map[string]bool{}
	for _, item := range want {
		for parent := filepath.Dir(item); parent != "."; parent = filepath.Dir(parent) {
			expected[filepath.ToSlash(parent)] = true
		}
	}
	if len(dirs) != len(expected) {
		return false
	}
	for _, dir := range dirs {
		if !expected[dir] {
			return false
		}
	}
	for _, item := range want {
		path := filepath.Join(target, item)
		if isLink(path) || !isFile(path) || !isFile(sources[item]) {
			return false
		}
		got, err1 := os.ReadFile(path)
		source, err2 := os.ReadFile(sources[item])
		if err1 != nil || err2 != nil || string(got) != string(source) {
			return false
		}
	}
	return true
}
