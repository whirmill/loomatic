// Package install is the port of tools/gpu/install/gpu_install.py: it plans and applies an opt-in GPU kit component
// (colab-llm, vast-llm, azure-llm) from the one install spec, tools/gpu/install/kits.toml. Plan lists the writes and
// removals without touching anything; Apply checks each target is still what the plan saw and writes it atomically.
// It never touches a provider, a credential store or a kit's runtime state (the one secret a spec names is copied
// from the environment or secrets.zsh, never logged), with the same receipts, link checks, atomic writes and additive
// Pi merge as the Python. The Pi settings helpers it needs (installer/lib/loomatic_installer/pi_config.py's
// enable_gpu_kit and load_secrets) are reproduced here until the installer is Go (stage 7).
package install

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/whirmill/loomatic/tools/gpu/internal/azure"
	"github.com/whirmill/loomatic/tools/gpu/internal/colab"
	"github.com/whirmill/loomatic/tools/gpu/internal/common"
	"github.com/whirmill/loomatic/tools/gpu/internal/py"
	"github.com/whirmill/loomatic/tools/gpu/internal/vast"
)

// ReceiptName is a kit's ownership receipt (the installer's loomatic_paths.RECEIPT_NAME).
const ReceiptName = ".loomatic-managed.json"

// Pi package constants (the installer's pi_config.py).
const (
	PackagesSource = "pi-packages"
	GPUPackage     = "./packages/pi-gpu"
	GPUExtension   = "index.ts"
)

// PackageFiles are the pi-gpu package's installed files (pi_config.PACKAGE_FILES["pi-gpu"]).
var PackageFiles = []string{"package.json", "README.md", "gpu-job.ts", "index.ts"}

// GPUKits are the providers a kit may enable; FormerGPUExtensions the per-kit extensions the one extension replaced.
var (
	GPUKits             = []string{"colab", "vast", "azure"}
	FormerGPUExtensions = []string{"colab/index.ts", "vast/index.ts", "azure/index.ts"}
)

// SpecPath is the install spec in a checkout.
func SpecPath(repo string) string { return filepath.Join(repo, "tools/gpu/install/kits.toml") }

// Group is a set of installed files: installed path -> repository source, in the spec's order, and the executables.
type Group struct {
	Files      []File
	Executable []string
}

// File is one installed file of a group.
type File struct{ Name, Source string }

// Seed is a file seeded once when absent.
type Seed struct{ Target, Source, Unless string }

// Kit is one kit of the spec.
type Kit struct {
	Name, Provider, Label, Models string
	Groups                        []string
	Port                          [2]string
	Own                           Group
	Retired                       []string
	Seeds                         []Seed
	Secret                        *struct{ Name, Label, Target string }
	RenamedFrom, RenamedStop      string
}

// Spec is the parsed kits.toml.
type Spec struct {
	Groups         map[string]Group
	Kits           []*Kit
	PackageRetired []string
}

func valueError(format string, args ...any) { common.ValueError(format, args...) }

// LoadSpec reads kits.toml, keeping the order of its kits and files.
func LoadSpec(path string) *Spec {
	var raw map[string]any
	meta, err := toml.DecodeFile(path, &raw)
	if err != nil {
		var pathError *fs.PathError
		if errors.As(err, &pathError) {
			common.OSError(err)
		}
		py.Raise("TOMLDecodeError", "%s", err)
	}
	order := map[string]int{}
	for index, key := range meta.Keys() {
		order[key.String()] = index
	}
	orderedKeys := func(table map[string]any, prefix string) []string {
		keys := make([]string, 0, len(table))
		for key := range table {
			keys = append(keys, key)
		}
		sort.SliceStable(keys, func(i, j int) bool {
			return order[toml.Key(append(strings.Split(prefix, "\x00"), keys[i])).String()] <
				order[toml.Key(append(strings.Split(prefix, "\x00"), keys[j])).String()]
		})
		return keys
	}
	strs := func(value any) []string {
		var out []string
		if list, ok := value.([]any); ok {
			for _, item := range list {
				out = append(out, fmt.Sprint(item))
			}
		}
		return out
	}
	group := func(table map[string]any, prefix string) Group {
		g := Group{Executable: strs(table["executable"])}
		if files, ok := table["files"].(map[string]any); ok {
			for _, name := range orderedKeys(files, prefix+"\x00files") {
				g.Files = append(g.Files, File{name, fmt.Sprint(files[name])})
			}
		}
		return g
	}
	spec := &Spec{Groups: map[string]Group{}}
	if groups, ok := raw["groups"].(map[string]any); ok {
		for name, value := range groups {
			if table, ok := value.(map[string]any); ok {
				spec.Groups[name] = group(table, "groups\x00"+name)
			}
		}
	}
	kits, _ := raw["kits"].(map[string]any)
	for _, name := range orderedKeys(kits, "kits") {
		table, _ := kits[name].(map[string]any)
		k := &Kit{Name: name, Provider: fmt.Sprint(table["provider"]), Label: fmt.Sprint(table["label"]),
			Models: fmt.Sprint(table["models"]), Groups: strs(table["groups"]), Own: group(table, "kits\x00"+name),
			Retired: strs(table["retired"])}
		if port := strs(table["port"]); len(port) == 2 {
			k.Port = [2]string{port[0], port[1]}
		}
		if seeds, ok := table["seeds"].([]map[string]any); ok {
			for _, seed := range seeds {
				s := Seed{Target: fmt.Sprint(seed["target"]), Source: fmt.Sprint(seed["source"])}
				if unless, ok := seed["unless"]; ok {
					s.Unless = fmt.Sprint(unless)
				}
				k.Seeds = append(k.Seeds, s)
			}
		}
		if secret, ok := table["secret"].(map[string]any); ok {
			k.Secret = &struct{ Name, Label, Target string }{fmt.Sprint(secret["name"]), fmt.Sprint(secret["label"]),
				fmt.Sprint(secret["target"])}
		}
		if renamed, ok := table["renamed"].(map[string]any); ok {
			k.RenamedFrom, k.RenamedStop = fmt.Sprint(renamed["from"]), fmt.Sprint(renamed["stop"])
		}
		spec.Kits = append(spec.Kits, k)
	}
	if pkg, ok := raw["package"].(map[string]any); ok {
		spec.PackageRetired = strs(pkg["retired"])
	}
	return spec
}

// KitNames are the spec's kits in order (gpu_install.KITS).
func (s *Spec) KitNames() []string {
	var names []string
	for _, k := range s.Kits {
		names = append(names, k.Name)
	}
	return names
}

// Kit is a kit's entry, or a ValueError naming the spec's kits.
func (s *Spec) Kit(name string) *Kit {
	for _, k := range s.Kits {
		if k.Name == name {
			return k
		}
	}
	valueError("Unknown GPU kit %s (tools/gpu/install/kits.toml lists %s)", name, strings.Join(s.KitNames(), ", "))
	return nil
}

// Source is one installed file: its repository source and whether it is executable.
type Source struct {
	Name, Path string
	Executable bool
}

// Files are a kit's installed files (in its code directory): its groups', then its own; a later one replaces an
// earlier one of the same name in place.
func (s *Spec) Files(kit string) []Source {
	k := s.Kit(kit)
	var out []Source
	groups := []Group{}
	for _, name := range k.Groups {
		groups = append(groups, s.Groups[name])
	}
	groups = append(groups, k.Own)
	for _, g := range groups {
		for _, file := range g.Files {
			entry := Source{file.Name, file.Source, slices.Contains(g.Executable, file.Name)}
			if index := slices.IndexFunc(out, func(existing Source) bool { return existing.Name == file.Name }); index >= 0 {
				out[index] = entry
			} else {
				out = append(out, entry)
			}
		}
	}
	return out
}

// CodeDir is a kit's code directory.
func CodeDir(home, kit string) string { return filepath.Join(home, ".local/share", kit) }

// AgentDir is the Pi agent directory: PI_CODING_AGENT_DIR (~ expanded; absolute, no ..), else ~/.pi/agent.
func AgentDir(environ map[string]string, home string) string {
	agent := filepath.Join(home, ".pi/agent")
	if value := environ["PI_CODING_AGENT_DIR"]; value != "" {
		agent = value
		if agent == "~" {
			agent = home
		} else if strings.HasPrefix(agent, "~/") {
			agent = strings.TrimSuffix(home, "/") + agent[1:]
		}
	}
	if !filepath.IsAbs(agent) || slices.Contains(strings.Split(agent, "/"), "..") {
		valueError("PI_CODING_AGENT_DIR must be an absolute path without '..'")
	}
	return agent
}

// Write is one planned change: content written with mode, or the file removed when Remove; Previous is the
// target's fingerprint when planned ("" = absent).
type Write struct {
	Path     string
	Content  []byte
	Remove   bool
	Mode     os.FileMode
	Previous string
}

// Planner holds what a plan reads beyond the spec: the environment (ports, PI_CODING_AGENT_DIR, the secret).
type Planner struct {
	Repo    string
	Home    string
	Environ map[string]string
	Spec    *Spec
}

// NewPlanner reads the repository's spec.
func NewPlanner(repo, home string, environ map[string]string) *Planner {
	return &Planner{Repo: repo, Home: home, Environ: environ, Spec: LoadSpec(SpecPath(repo))}
}

func (p *Planner) agent() string { return AgentDir(p.Environ, p.Home) }

func (p *Planner) packageTargets() []string {
	var out []string
	for _, name := range PackageFiles {
		out = append(out, filepath.Join(p.agent(), "packages/pi-gpu", name))
	}
	return out
}

type keyed struct{ key, path string }

// Retired are what a former version of the kit installed and this one does not (receipt name -> installed path).
func (p *Planner) Retired(kit string) []keyed {
	code, agent := CodeDir(p.Home, kit), p.agent()
	var out []keyed
	for _, name := range p.Spec.Kit(kit).Retired {
		out = append(out, keyed{"code/" + name, filepath.Join(code, name)})
	}
	for _, name := range p.Spec.PackageRetired {
		out = append(out, keyed{"package/" + name, filepath.Join(agent, "packages/pi-gpu", name)})
	}
	return out
}

// FormerDirs are the home-relative directories of the kit's former name (state, code, config), if it was renamed.
func (p *Planner) FormerDirs(kit string) []string {
	old := p.Spec.Kit(kit).RenamedFrom
	if old == "" {
		return nil
	}
	return []string{".local/state/" + old, ".local/share/" + old, ".config/" + old}
}

// Paths are every path the kit's plan reads or writes.
func (p *Planner) Paths(kit string) []string {
	k, code, agent := p.Spec.Kit(kit), CodeDir(p.Home, kit), p.agent()
	var out []string
	for _, file := range p.Spec.Files(kit) {
		out = append(out, filepath.Join(code, file.Name))
	}
	out = append(out, filepath.Join(code, ReceiptName), filepath.Join(p.Home, ".local/bin", kit))
	for _, seed := range k.Seeds {
		out = append(out, filepath.Join(p.Home, seed.Target))
	}
	out = append(out, filepath.Join(agent, "models.json"), filepath.Join(agent, "settings.json"))
	out = append(out, p.packageTargets()...)
	if k.Secret != nil {
		out = append(out, filepath.Join(p.Home, k.Secret.Target))
	}
	for _, item := range p.Retired(kit) {
		out = append(out, item.path)
	}
	return out
}

// live is what in a former state directory belongs to something still running: a Pi job's record (at its top) or
// a socket (an open tunnel's SSH control master).
func live(path string) []string {
	var found []string
	_ = filepath.WalkDir(path, func(item string, entry fs.DirEntry, err error) error {
		if err != nil || item == path {
			return nil
		}
		info, err := os.Lstat(item)
		if err != nil {
			return nil
		}
		name := filepath.Base(item)
		if info.Mode()&fs.ModeSocket != 0 || filepath.Dir(item) == path && strings.HasPrefix(name, "job-") &&
			filepath.Ext(name) == ".json" {
			found = append(found, item)
		}
		return nil
	})
	return found
}

// Move is one directory a migration moves.
type Move struct{ From, To string }

// Migrate moves a renamed kit's former directories to its names before it syncs: one atomic rename each, only when
// the new name does not exist. It stops (ValueError) when both exist, when a former one is a symlink or no directory,
// or while the former state holds a job record or a live socket. It returns the moves (planned, on a dry run).
func (p *Planner) Migrate(kit string, dryRun bool, log func(string)) []Move {
	formers := p.FormerDirs(kit)
	if len(formers) == 0 {
		return nil
	}
	k := p.Spec.Kit(kit)
	oldName, name := k.RenamedFrom, k.Label
	var moves []Move
	for _, relative := range formers {
		old := filepath.Join(p.Home, relative)
		target := filepath.Join(filepath.Dir(old), strings.ReplaceAll(filepath.Base(old), oldName, kit))
		if _, err := os.Lstat(old); err != nil {
			continue
		}
		if common.IsSymlink(old) || !common.IsDir(old) {
			valueError("Not moving %s (a symlink or not a directory) to %s: move or remove it by hand", old, target)
		}
		if _, err := os.Lstat(target); err == nil {
			valueError("Both %s and %s exist (the %s kit is %s now): keep one, merging by hand what you need (the SSH "+
				"key in state/ssh, profiles, records), then sync again", old, target, name, kit)
		}
		if strings.HasPrefix(relative, ".local/state/") {
			if found := live(old); len(found) > 0 {
				var shown []string
				for _, item := range found[:min(3, len(found))] {
					relativeItem, _ := filepath.Rel(old, item)
					shown = append(shown, relativeItem)
				}
				valueError("%s still holds %s: stop the %s job and close the tunnel first (%s; an SSH control socket "+
					"ends within 15 min), then sync again", old, strings.Join(shown, ", "), name, k.RenamedStop)
			}
		}
		moves = append(moves, Move{old, target})
	}
	for _, move := range moves {
		verb := "Moving"
		if dryRun {
			verb = "Would move"
		}
		log(fmt.Sprintf("%s %s to %s (the %s kit is %s now)", verb, move.From, move.To, name, kit))
		if !dryRun {
			if err := os.Rename(move.From, move.To); err != nil {
				common.OSError(err)
			}
		}
	}
	return moves
}

// readReceipt is the receipt's file hashes.
func readReceipt(code, name string) map[string]any {
	hashes, ok := py.GetOr(common.ReadObject(filepath.Join(code, ReceiptName)), "files", py.NewObject()).(py.Object)
	if !ok {
		valueError("Invalid %s ownership receipt", name)
	}
	out := map[string]any{}
	for _, key := range hashes.Keys() {
		value, _ := hashes.Get(key)
		out[key] = value
	}
	return out
}

// PiModels renders the kit's Pi provider from the repository (its spec's models module).
func PiModels(models, repo, home, port string) py.Object {
	switch models {
	case "vast_profiles":
		return vast.PiModels(repo, port)
	case "azure_profiles":
		return azure.PiModels(repo, port)
	case "colab_profiles":
		return colab.PiModels(repo, home, port)
	}
	py.Raise("ModuleNotFoundError", "No module named %s", py.Repr(models))
	return nil
}

func sha(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func within(path, root string) bool {
	resolvedPath, resolvedRoot := resolve(path), resolve(root)
	return resolvedPath == resolvedRoot || strings.HasPrefix(resolvedPath, resolvedRoot+string(os.PathSeparator))
}

// resolve is Path.resolve(): links followed as far as the path exists, the rest kept.
func resolve(path string) string {
	absolute, _ := filepath.Abs(path)
	if real, err := filepath.EvalSymlinks(absolute); err == nil {
		return real
	}
	parent := filepath.Dir(absolute)
	if parent == absolute {
		return absolute
	}
	return filepath.Join(resolve(parent), filepath.Base(absolute))
}

// Plan lists the kit's writes and removals; it changes nothing.
func (p *Planner) Plan(kit string) []Write {
	k, name := p.Spec.Kit(kit), p.Spec.Kit(kit).Label
	code, agent := CodeDir(p.Home, kit), p.agent()
	before := map[string]string{}
	paths := p.Paths(kit)
	for _, path := range paths {
		// A target inside the repository is refused as such first, also where a symlinked root (macOS /tmp) leads
		// there: both sides resolved (#309).
		if within(path, p.Repo) {
			valueError("%s target must not be inside the repository", name)
		}
		common.SafeTarget(path)
		before[path] = common.Fingerprint(path)
	}
	// A dry run before a renamed kit's move (Migrate) reads the receipt where it still is.
	receiptDir := code
	if formers := p.FormerDirs(kit); formers != nil {
		former := filepath.Join(p.Home, formers[1])
		if !common.Exists(code) && common.IsDir(former) && !common.IsSymlink(former) {
			receiptDir = former
		}
	}
	hashes := readReceipt(receiptDir, name)
	port, ok := p.Environ[k.Port[0]]
	if !ok {
		port = k.Port[1]
	}
	// Never install profiles the launcher would reject: the provider's Pi models validate them first.
	provider := PiModels(k.Models, p.Repo, p.Home, port)
	type desired struct {
		key, target string
		content     []byte
		mode        os.FileMode
	}
	var wanted []desired
	read := func(path string) []byte {
		data, err := os.ReadFile(path)
		if err != nil {
			common.OSError(err)
		}
		return data
	}
	for _, file := range p.Spec.Files(kit) {
		mode := os.FileMode(0o644)
		if file.Executable {
			mode = 0o755
		}
		wanted = append(wanted, desired{"code/" + file.Name, filepath.Join(code, file.Name),
			read(filepath.Join(p.Repo, file.Path)), mode})
	}
	launcher := "#!/usr/bin/env bash\n# Managed " + kit + " launcher by loomatic.\nexec " +
		py.Quote(filepath.Join(code, kit)) + " \"$@\"\n"
	wanted = append(wanted, desired{"launcher", filepath.Join(p.Home, ".local/bin", kit), []byte(launcher), 0o755})
	for _, file := range PackageFiles {
		wanted = append(wanted, desired{"package/" + file, filepath.Join(agent, "packages/pi-gpu", file),
			read(filepath.Join(p.Repo, PackagesSource, "pi-gpu", file)), 0o644})
	}
	var writes []Write
	newHashes := py.NewObject()
	keys := map[string]bool{}
	for _, item := range wanted {
		digest := sha(item.content)
		newHashes.Set(item.key, digest)
		keys[item.key] = true
		if common.Exists(item.target) {
			current := sha(read(item.target))
			if current == digest {
				continue
			}
			if recorded, ok := hashes[item.key].(string); !ok || current != recorded {
				valueError("Preserving modified/unmanaged %s file; reconcile manually: %s", name, item.target)
			}
		}
		writes = append(writes, Write{Path: item.target, Content: item.content, Mode: item.mode})
	}
	// What a former version installed and this one does not: removed only while it is exactly what the receipt says.
	for _, item := range p.Retired(kit) {
		if keys[item.key] || !common.IsFile(item.path) {
			continue
		}
		if recorded, ok := hashes[item.key].(string); ok && sha(read(item.path)) == recorded {
			writes = append(writes, Write{Path: item.path, Remove: true, Mode: 0o600})
		}
	}
	for _, seed := range k.Seeds {
		target := filepath.Join(p.Home, seed.Target)
		if !common.Exists(target) && !(seed.Unless != "" && common.Exists(filepath.Join(p.Home, seed.Unless))) {
			writes = append(writes, Write{Path: target, Content: read(filepath.Join(p.Repo, seed.Source)), Mode: 0o600})
		}
	}
	// Installing the component is the explicit opt-in: enable the pi-gpu extension, and let a scoped model picker
	// (enabledModels) find the provider's models.
	settings := filepath.Join(agent, "settings.json")
	currentSettings := common.ReadObject(settings)
	mergedSettings := common.AllowModels(EnableGPUKit(currentSettings, k.Provider), k.Provider+"/*")
	if !py.Eq(mergedSettings, currentSettings) {
		writes = append(writes, Write{Path: settings, Content: common.DumpsIndent(mergedSettings), Mode: 0o600})
	}
	models := filepath.Join(agent, "models.json")
	currentModels := common.ReadObject(models)
	merged := common.MergeModels(currentModels, provider, k.Provider)
	if !py.Eq(merged, currentModels) {
		writes = append(writes, Write{Path: models, Content: common.DumpsIndent(merged), Mode: 0o600})
	}
	if k.Secret != nil {
		// The environment or ~/.config/zsh/secrets.zsh is the source of truth; without one the target is left alone.
		// Never in the receipt or any log line.
		secret := LoadSecrets(p.Environ, p.Home, []string{k.Secret.Name}, k.Secret.Label)[k.Secret.Name]
		key := filepath.Join(p.Home, k.Secret.Target)
		if secret != "" {
			stale := !common.Exists(key)
			if !stale {
				info, err := os.Stat(key)
				stale = err != nil || !bytes.Equal(bytes.TrimSpace(read(key)), []byte(secret)) ||
					info.Mode().Perm() != 0o600
			}
			if stale {
				writes = append(writes, Write{Path: key, Content: []byte(secret), Mode: 0o600})
			}
		}
	}
	keysSorted := newHashes.Keys()
	sort.Strings(keysSorted)
	sorted := py.NewObject()
	for _, key := range keysSorted {
		value, _ := newHashes.Get(key)
		sorted.Set(key, value)
	}
	receipt := filepath.Join(code, ReceiptName)
	content := common.DumpsIndent(py.NewObject("files", sorted))
	if !(common.Exists(receipt) && bytes.Equal(read(receipt), content)) {
		writes = append(writes, Write{Path: receipt, Content: content, Mode: 0o600})
	}
	for _, path := range paths {
		if common.Fingerprint(path) != before[path] {
			valueError("%s targets changed while planning; retry with one writer", name)
		}
	}
	for index := range writes {
		writes[index].Previous = before[writes[index].Path]
	}
	return writes
}

// Apply writes the plan: the complete plan is checked before the first write, then each target again at replacement.
func (p *Planner) Apply(writes []Write, kit string) {
	name := "GPU kit"
	if kit != "" {
		name = p.Spec.Kit(kit).Label
	}
	for _, item := range writes {
		if common.Fingerprint(item.Path) != item.Previous {
			valueError("%s target changed since planning; retry with one writer: %s", name, item.Path)
		}
	}
	for _, item := range writes {
		if item.Remove {
			common.SafeTarget(item.Path)
			if common.Fingerprint(item.Path) != item.Previous {
				valueError("%s target changed concurrently; retry with one writer: %s", name, item.Path)
			}
			if err := os.Remove(item.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
				common.OSError(err)
			}
			_ = os.Remove(filepath.Dir(item.Path)) // a retired extension's directory, once empty
			continue
		}
		common.WritePrivate(item.Path, item.Content, item.Mode, item.Previous)
	}
}

// sourceOf is a settings package entry's source: the string itself, or an object's string "source".
func sourceOf(item any) (string, bool) {
	if text, ok := item.(string); ok {
		return text, true
	}
	if object, ok := item.(py.Object); ok {
		text, isText := py.Get(object, "source").(string)
		return text, isText
	}
	return "", false
}

// withGPUExtensions is the pi-gpu entry also loading extensions: added to its filter, in order, other options kept,
// the former per-kit extensions dropped; an entry without a filter already loads the package's extension.
func withGPUExtensions(item any, extensions []string) any {
	object, ok := item.(py.Object)
	if !ok {
		return item
	}
	list, ok := py.Get(object, "extensions").([]any)
	if !ok {
		return item
	}
	var paths []any
	for _, path := range list {
		if !py.Contains(stringsToAny(FormerGPUExtensions), path) {
			paths = append(paths, path)
		}
	}
	for _, extension := range extensions {
		paths = append(paths, extension)
	}
	var unique []any
	for _, path := range paths {
		if !py.Contains(unique, path) {
			unique = append(unique, path)
		}
	}
	result := object.Copy()
	if unique == nil {
		unique = []any{}
	}
	result.Set("extensions", unique)
	return result
}

func stringsToAny(items []string) []any {
	out := make([]any, len(items))
	for index, item := range items {
		out[index] = item
	}
	return out
}

// EnableGPUKit is settings with the pi-gpu extension enabled, as a kit's component installs it (pi_config.py).
func EnableGPUKit(settings py.Object, kit string) py.Object {
	if !slices.Contains(GPUKits, kit) {
		valueError("Unknown GPU kit provider %s", kit)
	}
	packages, ok := py.GetOr(settings, "packages", []any{}).([]any)
	if !ok {
		valueError("Pi packages must be an array")
	}
	result := []any{}
	seen := false
	for _, item := range packages {
		if source, ok := sourceOf(item); ok && source == GPUPackage {
			if seen {
				continue
			}
			item, seen = withGPUExtensions(item, []string{GPUExtension}), true
		}
		result = append(result, item)
	}
	if !seen {
		result = append(result, py.NewObject("source", GPUPackage, "extensions", []any{GPUExtension}))
	}
	out := settings.Copy()
	out.Set("packages", result)
	return out
}

var secretName = func(name string) bool {
	if name == "" || name[0] >= '0' && name[0] <= '9' {
		return false
	}
	upper := false
	for _, r := range name {
		switch {
		case r >= 'A' && r <= 'Z':
			upper = true
		case r == '_' || r >= '0' && r <= '9':
		default:
			return false
		}
	}
	return upper
}

// LoadSecrets reads only names from the environment and ~/.config/zsh/secrets.zsh (sourced in an isolated zsh, which
// may override the environment); empty values and the template's "replace-me" are dropped. Output is never logged.
func LoadSecrets(environ map[string]string, home string, names []string, label string) map[string]string {
	for _, name := range names {
		if !secretName(name) {
			valueError("Secret names must be UPPER_CASE identifiers")
		}
	}
	values := make([]string, len(names))
	for index, name := range names {
		values[index] = environ[name]
	}
	secrets := filepath.Join(home, ".config/zsh/secrets.zsh")
	if common.Exists(secrets) {
		shell, err := lookPath("zsh", environ["PATH"])
		if err != nil {
			valueError("zsh is required to load %s from local secrets", label)
		}
		// A parent shell may carry the guard without recently added keys.
		var quoted []string
		for _, name := range names {
			quoted = append(quoted, `"${`+name+`:-}"`)
		}
		script := `unset ZSH_SECRETS_CONFIG_LOADED; source "$1" >/dev/null 2>&1 || exit 1; printf "` +
			strings.Repeat(`%s\0`, len(names)) + `" ` + strings.Join(quoted, " ")
		// The script is built only from names checked above as UPPER_CASE identifiers; the secrets file is $1.
		// nosemgrep: subprocess-shell-true-go
		command := exec.Command(shell, "-fc", script, "pi-bootstrap", secrets)
		command.Env = envList(environ)
		var stdout bytes.Buffer
		command.Stdout = &stdout
		done := make(chan error, 1)
		if err := command.Start(); err != nil {
			valueError("Could not load %s from local secrets; output suppressed", label)
		}
		go func() { done <- command.Wait() }()
		select {
		case err = <-done:
		case <-time.After(10 * time.Second):
			_ = command.Process.Kill()
			<-done
			valueError("Could not load %s from local secrets; output suppressed", label)
		}
		if err != nil {
			valueError("Could not load %s from local secrets; output suppressed", label)
		}
		text := stdout.String()
		if !utf8Valid(text) {
			valueError("Invalid %s reader output; output suppressed", label)
		}
		parts := strings.Split(text, "\x00")
		if len(parts) != len(names)+1 || parts[len(parts)-1] != "" {
			valueError("Invalid %s reader output; output suppressed", label)
		}
		values = parts[:len(names)]
	}
	out := map[string]string{}
	for index, name := range names {
		value := py.Strip(values[index])
		if value != "" && value != "replace-me" {
			out[name] = value
		}
	}
	return out
}

func utf8Valid(text string) bool { return py.DecodeReplace([]byte(text)) == text }

func envList(environ map[string]string) []string {
	var out []string
	for key, value := range environ {
		out = append(out, key+"="+value)
	}
	sort.Strings(out)
	return out
}

func lookPath(name, path string) (string, error) {
	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			dir = "."
		}
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", exec.ErrNotFound
}
