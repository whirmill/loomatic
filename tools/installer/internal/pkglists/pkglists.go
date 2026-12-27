// Package pkglists reads the package lists (#171): installer/Brewfile and Brewfile.optional (macOS),
// installer/linux-packages.txt (Linux, checked, never installed), installer/mise.toml with its mise.lock, and
// installer/uv-tools.toml (the Python's package_lists.py). A component names the entries it needs in the manifest,
// per list; this package says which entries a selection needs on a platform, and finds what is inconsistent between
// the manifest, the lists and the lock. No package manager is run here.
package pkglists

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/whirmill/loomatic/tools/installer/internal/contracts"
	"github.com/whirmill/loomatic/tools/installer/internal/manifest"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

const (
	LinuxPackages      = "installer/linux-packages.txt"
	MiseConfig         = "installer/mise.toml"
	MiseLock           = "installer/mise.lock"
	UVTools            = "installer/uv-tools.toml"
	MaxLockfileVersion = 4
	Node               = "node"
	Go                 = "go"
	Mise               = "mise"
	utcTimestamp       = `[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z`
	exactPin           = `[A-Za-z0-9_.-]+==[0-9]+(?:\.[0-9]+)+`
	miseVersion        = `[0-9]+(?:\.[0-9]+)+|[0-9]{4}-[0-9]{2}-[0-9]{2}`
)

var (
	Brewfiles = []string{"installer/Brewfile", "installer/Brewfile.optional"}
	// Order is the order an explicit install runs the lists in: the system packages first (they bring mise), then
	// mise, then uv.
	Order = []string{"brew", "distro", "mise", "uv"}
	// Sources are the platforms each list serves.
	Sources = map[string][]string{"brew": {"darwin"}, "distro": {"linux"}, "mise": {"darwin", "linux"},
		"uv": {"darwin", "linux"}}
	// MiseOS is mise's name for each platform the installer knows, in order.
	MiseOS          = [][2]string{{"darwin", "macos"}, {"linux", "linux"}}
	MiseOSNames     = []string{"linux", "macos", "windows"}
	LockPlatforms   = []string{"linux-arm64", "linux-x64", "macos-arm64", "macos-x64"}
	SidecarBackends = []string{"npm:"}
	SourceBackends  = []string{"go:"}
	CoreTools       = []string{"node", "go", "python"}
	SidecarFiles    = []string{"package.json", "aube-lock.yaml"}
	brewLine        = regexp.MustCompile(`^(brew|cask)\s+"([^"]+)"\s*(?:#.*)?$`)
	distroName      = regexp.MustCompile(`^[a-z0-9@._+-]+$`)
)

func full(pattern string) *regexp.Regexp { return regexp.MustCompile(`^(?:` + pattern + `)$`) }

// Lists are the lists as read, and the problems met while reading them.
type Lists struct {
	Root     string     // the repository the lists were read from
	Brew     *py.Object // formula or cask name -> its Brewfile line
	Distro   []string
	Mise     *py.Object // backend key -> {"version", "os"?}
	MiseLock *py.Object
	UV       *py.Object // tool name -> {"package", "python", ...}
	Problems []string
}

// Names is a list's entries.
func (l *Lists) Names(source string) []string {
	switch source {
	case "distro":
		return slices.Clone(l.Distro)
	case "brew":
		return l.Brew.Keys()
	case "mise":
		return l.Mise.Keys()
	case "uv":
		return l.UV.Keys()
	}
	return nil
}

// MisePin is key's version in repo's installer/mise.toml (a plain entry, or a table's version).
func MisePin(repo, key string) (string, error) {
	data, err := os.ReadFile(filepath.Join(repo, MiseConfig))
	if err != nil {
		return "", err
	}
	table, err := py.LoadsTOML(string(data))
	if err != nil {
		return "", err
	}
	entry := py.Dict(table.Value("tools")).Value(key)
	if object, ok := entry.(*py.Object); ok {
		return py.Str(object.Value("version")), nil
	}
	return py.Str(entry), nil
}

func readTOML(path string, problems *[]string) *py.Object {
	data, err := os.ReadFile(path)
	if err != nil {
		*problems = append(*problems, filepath.Base(path)+": "+py.OSErrorText(err))
		return py.NewObject()
	}
	value, err := py.LoadsTOML(string(data))
	if err != nil {
		*problems = append(*problems, filepath.Base(path)+": "+err.Error())
		return py.NewObject()
	}
	return value
}

// Load reads the lists of repoRoot.
func Load(repoRoot string) *Lists {
	lists := &Lists{Root: repoRoot, Brew: py.NewObject(), Mise: py.NewObject(), UV: py.NewObject()}
	for _, relative := range Brewfiles {
		text, err := contracts.ReadText(filepath.Join(repoRoot, relative))
		if err != nil {
			lists.Problems = append(lists.Problems, relative+": "+py.OSErrorText(err))
			continue
		}
		for number, raw := range contracts.SplitLines(text) {
			line := strings.TrimSpace(raw)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			match := brewLine.FindStringSubmatch(line)
			if match == nil {
				lists.Problems = append(lists.Problems, fmt.Sprintf("%s:%d: only `brew \"name\"` and `cask \"name\"` "+
					"lines are read", relative, number+1))
				continue
			}
			if lists.Brew.Has(match[2]) {
				lists.Problems = append(lists.Problems, fmt.Sprintf("%s:%d: %s is listed twice", relative, number+1,
					match[2]))
			}
			lists.Brew.Set(match[2], fmt.Sprintf(`%s "%s"`, match[1], match[2]))
		}
	}
	text, err := contracts.ReadText(filepath.Join(repoRoot, LinuxPackages))
	if err != nil {
		lists.Problems = append(lists.Problems, LinuxPackages+": "+py.OSErrorText(err))
		text = ""
	}
	for number, raw := range contracts.SplitLines(text) {
		line, _, _ := strings.Cut(raw, "#")
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !distroName.MatchString(line) || slices.Contains(lists.Distro, line) {
			lists.Problems = append(lists.Problems, fmt.Sprintf("%s:%d: one distinct package name per line, not %s",
				LinuxPackages, number+1, py.ReprString(line)))
			continue
		}
		lists.Distro = append(lists.Distro, line)
	}
	mise := readTOML(filepath.Join(repoRoot, MiseConfig), &lists.Problems)
	tools := py.Dict(orNone(mise.Value("tools")))
	for _, key := range tools.Keys() {
		value := tools.Value(key)
		if object, ok := py.AsDict(value); ok {
			lists.Mise.Set(key, object.Copy())
		} else {
			lists.Mise.Set(key, py.NewObject("version", value))
		}
	}
	lists.MiseLock = readTOML(filepath.Join(repoRoot, MiseLock), &lists.Problems)
	uvTools := readTOML(filepath.Join(repoRoot, UVTools), &lists.Problems)
	uv := py.Dict(orNone(uvTools.Value("tools")))
	for _, name := range uv.Keys() {
		if object, ok := py.AsDict(uv.Value(name)); ok {
			lists.UV.Set(name, object.Copy())
		} else {
			lists.UV.Set(name, py.NewObject())
		}
	}
	return lists
}

// orNone is `value or {}`.
func orNone(value any) any {
	if !py.Truthy(value) {
		return py.NewObject()
	}
	return value
}

// Entries are the package-list entries of a component, per list in Order.
type Entries struct {
	Source  string
	Entries []string
}

// ComponentPackages is the package-list entries component name declares, per list (none when it declares none).
func ComponentPackages(manifestData *py.Object, name string) []Entries {
	declared := py.Dict(orNone(py.Get(py.GetOr(manifest.Components(manifestData), name, py.NewObject()), "packages")))
	var out []Entries
	for _, source := range Order {
		if value := declared.Value(source); py.Truthy(value) {
			var entries []string
			for _, item := range py.Iter(value) {
				entries = append(entries, py.Str(item))
			}
			out = append(out, Entries{source, entries})
		}
	}
	return out
}

// MisePlatforms is the installer platforms a mise.toml tool installs on (its os option, else every one).
func MisePlatforms(options *py.Object) []string {
	allowed := options.Value("os")
	var out []string
	for _, pair := range MiseOS {
		if !py.Truthy(allowed) || containsValue(allowed, pair[1]) {
			out = append(out, pair[0])
		}
	}
	return out
}

func containsValue(container any, item string) bool {
	if text, ok := container.(string); ok {
		return strings.Contains(text, item)
	}
	for _, value := range py.Iter(container) {
		if py.Equal(value, item) {
			return true
		}
	}
	return false
}

func options(lists *Lists, key string) *py.Object {
	return py.Dict(py.GetOr(lists.Mise, key, py.NewObject()))
}

// Selection is the entries the components need on platform, per list in Order, each once (by component name, then
// as the component lists them).
func Selection(lists *Lists, manifestData *py.Object, components []string, platform string) map[string][]string {
	selected := map[string][]string{}
	for _, source := range Order {
		selected[source] = []string{}
	}
	names := slices.Clone(components)
	sort.Strings(names)
	names = slices.Compact(names)
	for _, name := range names {
		for _, entry := range ComponentPackages(manifestData, name) {
			if !slices.Contains(Sources[entry.Source], platform) {
				continue
			}
			for _, item := range entry.Entries {
				if entry.Source == "mise" && !slices.Contains(MisePlatforms(options(lists, item)), platform) {
					continue
				}
				if !slices.Contains(selected[entry.Source], item) {
					selected[entry.Source] = append(selected[entry.Source], item)
				}
			}
		}
		config := py.Dict(py.GetOr(manifest.Components(manifestData), name, py.NewObject()))
		if manifest.BuildsGo(config, platform) && slices.Contains(MisePlatforms(options(lists, Go)), platform) {
			// The implied go key, and mise that installs it from the platform's system list.
			if !slices.Contains(selected["mise"], Go) {
				selected["mise"] = append(selected["mise"], Go)
			}
			for _, source := range []string{"brew", "distro"} {
				if slices.Contains(Sources[source], platform) && slices.Contains(lists.Names(source), Mise) &&
					!slices.Contains(selected[source], Mise) {
					selected[source] = append(selected[source], Mise)
				}
			}
		}
	}
	return selected
}

// UsesPackageLists reports a component declaring packages.
func UsesPackageLists(manifestData *py.Object) bool {
	components := manifest.Components(manifestData)
	for _, name := range components.Keys() {
		if py.Truthy(py.Get(components.Value(name), "packages")) {
			return true
		}
	}
	return false
}

func hasPrefix(text string, prefixes []string) bool {
	for _, prefix := range prefixes {
		if strings.HasPrefix(text, prefix) {
			return true
		}
	}
	return false
}

// Problems is what is wrong between the manifest's packages, the lists and mise.lock (none: consistent).
func Problems(lists *Lists, manifestData *py.Object) []string {
	issues := slices.Clone(lists.Problems)
	claimed := map[string]map[string]bool{}
	for _, source := range Order {
		claimed[source] = map[string]bool{}
	}
	for _, name := range manifest.Components(manifestData).Keys() {
		for _, entry := range ComponentPackages(manifestData, name) {
			for _, item := range entry.Entries {
				claimed[entry.Source][item] = true
				if !slices.Contains(lists.Names(entry.Source), item) {
					issues = append(issues, fmt.Sprintf("components.%s.packages.%s names %s, which its list does not "+
						"have", name, entry.Source, item))
				}
			}
			anyWith := func(prefixes []string) bool {
				return slices.ContainsFunc(entry.Entries, func(item string) bool { return hasPrefix(item, prefixes) })
			}
			if entry.Source == "mise" && !slices.Contains(entry.Entries, Node) && anyWith(SidecarBackends) {
				issues = append(issues, fmt.Sprintf("components.%s.packages.mise names npm: keys without %s, which "+
					"runs them and mise installs first", name, Node))
			}
			if entry.Source == "mise" && !slices.Contains(entry.Entries, Go) && anyWith(SourceBackends) {
				issues = append(issues, fmt.Sprintf("components.%s.packages.mise names go: keys without %s, which "+
					"builds them and mise installs first", name, Go))
			}
		}
	}
	for _, source := range Order {
		for _, item := range lists.Names(source) {
			if !claimed[source][item] {
				issues = append(issues, fmt.Sprintf("%s list entry %s belongs to no component's packages", source, item))
			}
		}
	}
	version := lists.MiseLock.Value("lockfile_version")
	number, isInt := version.(int64)
	if !isInt || number < 1 || number > MaxLockfileVersion {
		issues = append(issues, fmt.Sprintf("%s: lockfile_version must be an integer from 1 to %d (mise 2026.11.8 "+
			"reads no newer format; lock with the oldest mise in use), not %s", MiseLock, MaxLockfileVersion,
			py.Repr(version)))
	}
	locked := py.Dict(orNone(lists.MiseLock.Value("tools")))
	for _, key := range lists.Mise.Keys() {
		opts := lists.Mise.Value(key).(*py.Object)
		pinned := py.Str(py.GetOr(opts, "version", ""))
		allowed := opts.Value("os")
		allowedList, isList := allowed.([]any)
		if allowed != nil && (!isList || len(allowedList) == 0) {
			issues = append(issues, fmt.Sprintf("%s: %s os must be a list of %s, not %s", MiseConfig, key,
				strings.Join(MiseOSNames, ", "), py.Repr(allowed)))
		}
		for _, item := range allowedList {
			if !slices.ContainsFunc(MiseOSNames, func(name string) bool { return py.Equal(item, name) }) {
				issues = append(issues, fmt.Sprintf("%s: %s os names %s, which mise does not know (%s)", MiseConfig, key,
					py.Str(item), strings.Join(MiseOSNames, ", ")))
			}
		}
		if !strings.Contains(key, ":") && !slices.Contains(CoreTools, key) {
			issues = append(issues, fmt.Sprintf("%s: %s must name its backend (aqua:, github:, npm:...), never a "+
				"registry short name", MiseConfig, key))
		}
		if !full(miseVersion).MatchString(pinned) {
			issues = append(issues, fmt.Sprintf("%s: %s must pin an exact version, not %s", MiseConfig, key,
				py.ReprString(pinned)))
		}
		var entries []*py.Object
		for _, item := range py.Iter(orList(locked.Value(key))) {
			if py.Str(py.Get(item, "version")) == pinned {
				entries = append(entries, py.Dict(item))
			}
		}
		if len(entries) != 1 {
			issues = append(issues, fmt.Sprintf("%s: %s %s must be locked exactly once (mise lock, never --upgrade)",
				MiseLock, key, pinned))
			continue
		}
		if hasPrefix(key, SidecarBackends) {
			issues = append(issues, sidecarProblems(lists, key, pinned, opts, entries[0])...)
			continue
		}
		if hasPrefix(key, SourceBackends) {
			continue
		}
		var oses []string
		for _, platform := range MisePlatforms(opts) {
			for _, pair := range MiseOS {
				if pair[0] == platform {
					oses = append(oses, pair[1])
				}
			}
		}
		for _, platform := range LockPlatforms {
			if !slices.Contains(oses, strings.Split(platform, "-")[0]) {
				continue
			}
			lockedPlatform := py.Dict(orNone(entries[0].Value("platforms." + platform)))
			if !full(`sha256:[0-9a-f]{64}`).MatchString(py.Str(py.GetOr(lockedPlatform, "checksum", ""))) {
				issues = append(issues, fmt.Sprintf("%s: %s %s has no sha256 checksum for %s", MiseLock, key, pinned,
					platform))
			}
		}
	}
	for _, name := range lists.UV.Keys() {
		opts := lists.UV.Value(name).(*py.Object)
		pkg := py.Str(py.GetOr(opts, "package", ""))
		before, _, _ := strings.Cut(pkg, "==")
		if !full(exactPin).MatchString(pkg) || before != name {
			issues = append(issues, fmt.Sprintf("%s: tools.%s.package must be %s==<exact version>, not %s", UVTools,
				name, name, py.ReprString(pkg)))
		}
		if !full(`[0-9]+\.[0-9]+`).MatchString(py.Str(py.GetOr(opts, "python", ""))) {
			issues = append(issues, fmt.Sprintf("%s: tools.%s.python must be a major.minor version", UVTools, name))
		}
		if !full(utcTimestamp).MatchString(py.Str(py.GetOr(opts, "exclude-newer", ""))) {
			issues = append(issues, fmt.Sprintf("%s: tools.%s.exclude-newer must be a UTC timestamp like "+
				"2026-12-01T00:00:00Z", UVTools, name))
		}
		extras, isList := py.GetOr(opts, "with", []any{}).([]any)
		bad := !isList
		for _, item := range extras {
			if !full(exactPin).MatchString(py.Str(item)) {
				bad = true
			}
		}
		if bad {
			issues = append(issues, fmt.Sprintf("%s: tools.%s.with must list exact pins", UVTools, name))
		}
		var unknown []string
		for _, key := range opts.Keys() {
			if !slices.Contains([]string{"package", "python", "exclude-newer", "with"}, key) {
				unknown = append(unknown, key)
			}
		}
		sort.Strings(unknown)
		if len(unknown) > 0 {
			issues = append(issues, fmt.Sprintf("%s: tools.%s has unknown keys %s", UVTools, name,
				strings.Join(unknown, ", ")))
		}
	}
	return issues
}

func orList(value any) any {
	if !py.Truthy(value) {
		return []any{}
	}
	return value
}

func sidecarProblems(lists *Lists, key, pinned string, opts, entry *py.Object) []string {
	var issues []string
	if !full(utcTimestamp).MatchString(py.Str(py.GetOr(opts, "minimum_release_age", ""))) {
		issues = append(issues, fmt.Sprintf("%s: %s must set minimum_release_age to a UTC timestamp like "+
			"2026-12-01T00:00:00Z (the former npm --before cutoff)", MiseConfig, key))
	}
	aube, ok := py.AsDict(entry.Value("aube"))
	if !ok {
		aube = py.NewObject()
	}
	path := py.Str(py.GetOr(aube, "path", ""))
	if !full(`sha256:[0-9a-f]{64}`).MatchString(py.Str(py.GetOr(aube, "digest", ""))) || path == "" {
		return append(issues, fmt.Sprintf("%s: %s %s has no aube sidecar with a sha256 digest", MiseLock, key, pinned))
	}
	parts := strings.Split(filepath.Clean(path), "/")
	if filepath.IsAbs(path) || slices.Contains(strings.Split(path, "/"), "..") || len(parts) < 2 ||
		parts[0] != ".mise" || parts[1] != "locks" {
		issues = append(issues, fmt.Sprintf("%s: %s %s sidecar %s must be a .mise/locks directory beside it", MiseLock,
			key, pinned, path))
	} else if lists.Root != "" {
		directory := filepath.Join(lists.Root, filepath.Dir(MiseLock), path)
		var missing []string
		for _, name := range SidecarFiles {
			if info, err := os.Stat(filepath.Join(directory, name)); err != nil || !info.Mode().IsRegular() {
				missing = append(missing, name)
			}
		}
		if len(missing) > 0 {
			issues = append(issues, fmt.Sprintf("%s: %s %s sidecar %s lacks %s", MiseLock, key, pinned, path,
				strings.Join(missing, ", ")))
		}
	}
	return issues
}
