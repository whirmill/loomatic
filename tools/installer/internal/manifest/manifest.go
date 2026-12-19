// Package manifest reads installer/manifest.toml's component tables (the Python's bootstrap_manifest.py): the sync
// roots of a platform, the opt-in markers, the install record's selection (named, renamed, adopted, pinned), the
// retired dependency names and the manifest's validation.
package manifest

import (
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/whirmill/loomatic/tools/installer/internal/gobuild"
	"github.com/whirmill/loomatic/tools/installer/internal/paths"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

// PackageSources are the package lists a component's `packages` names entries of.
var PackageSources = []string{"brew", "distro", "mise", "uv"}

// GoSyncRoot is the type of a sync root that builds a Go command of the repository with the pinned Go: its source is
// the command's package, tools/<unit>/cmd/<binary>, its target the installed file.
const GoSyncRoot = "go"

// GoLinks is a go sync root's links (`links`, optional): other command names of the same binary, each a managed
// symlink beside its target (in the target's directory) to the target's file name.
func GoLinks(root *py.Object) []string {
	var out []string
	for _, link := range py.Iter(py.GetOr(root, "links", []any{})) {
		out = append(out, py.Str(link))
	}
	return out
}

// FormerLinksKey marks those of a go sync root's links that are former command names, kept for one compatibility
// release (N) and removed in the next (N+1): `former_links`, a list naming entries of the root's own `links`. A former
// link installs exactly as any link; the marker only says it goes, and docs/cleanup.md names each one with the
// condition of its removal (tests/repo). Nothing removes a link automatically.
const FormerLinksKey = "former_links"

// validFormerLinks is whether former is a go sync root's valid former links: a non-empty list of distinct entries of
// its links.
func validFormerLinks(former, links any) bool {
	items, ok := former.([]any)
	linked, _ := links.([]any)
	if !ok || len(items) == 0 {
		return false
	}
	seen := map[string]bool{}
	for _, item := range items {
		link, ok := item.(string)
		if !ok || seen[link] || !slices.Contains(linked, any(link)) {
			return false
		}
		seen[link] = true
	}
	return true
}

// validGoLinks is whether links are a go sync root's valid links: a list of distinct paths, each a file name in the
// target's directory other than the target's own.
func validGoLinks(links any, target string) bool {
	items, ok := links.([]any)
	if !ok || len(items) == 0 {
		return false
	}
	cut := strings.LastIndex(target, "/")
	directory, own := target[:max(cut, 0)], target[cut+1:]
	names := map[string]bool{}
	for _, item := range items {
		link, ok := item.(string)
		if !ok || !strings.Contains(link, "/") {
			return false
		}
		at := strings.LastIndex(link, "/")
		parent, name := link[:at], link[at+1:]
		if parent != directory || name == "" || name == "." || name == ".." || name == own || names[name] {
			return false
		}
		names[name] = true
	}
	return true
}

// PinnedKey is the install record's key of the machine's pinned selection (--pin-selection).
const PinnedKey = "pinned_components"

// Components is the manifest's [components] table ({} when it has none).
func Components(manifest *py.Object) *py.Object {
	return py.Dict(py.GetOr(manifest, "components", nil))
}

// PlatformSyncRoots are the sync roots of a component's config that apply on platform (their platform or platforms,
// else all).
func PlatformSyncRoots(config *py.Object, platform string) []*py.Object {
	var matched []*py.Object
	for _, item := range py.Iter(py.GetOr(config, "sync_roots", []any{})) {
		root := py.Dict(item)
		if only := root.Value("platform"); py.Truthy(only) && !py.Equal(only, platform) {
			continue
		}
		if listed := root.Value("platforms"); py.Truthy(listed) && !contains(listed, platform) {
			continue
		}
		matched = append(matched, root)
	}
	return matched
}

// contains is `item in container` for a list, a dict or a str.
func contains(container any, item string) bool {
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

// BuildsGo reports whether the component builds a Go command on platform (a go sync root): it needs the pinned Go.
func BuildsGo(config *py.Object, platform string) bool {
	for _, root := range PlatformSyncRoots(config, platform) {
		if py.Equal(root.Value("type"), GoSyncRoot) {
			return true
		}
	}
	return false
}

// InstalledMarker is the opt-in marker of component name: a state file the installer writes when it installs the
// component, never one of its targets (a tool can write its own config on first launch, which would opt a home in).
func InstalledMarker(name string) string { return "~/" + paths.State + "/" + name + ".installed" }

// PinnedComponents is the selection an install record pins, and whether it pins one. Present but not a list of
// names: [""], which no manifest has, so a caller validating the names refuses it.
func PinnedComponents(record any) ([]string, bool) {
	object, ok := py.AsDict(record)
	if !ok {
		return nil, false
	}
	pinned, ok := object.Get(PinnedKey)
	if !ok || pinned == nil {
		return nil, false
	}
	list, isList := pinned.([]any)
	names, allNames := py.StringList(pinned)
	if !isList || !allNames || slices.Contains(names, "") {
		return []string{""}, true
	}
	_ = list
	return names, true
}

// RecordedComponents are the components an install record shows installed: those it names (a renamed component also
// by a former name, renamed_from) and those whose adopts_dependencies it lists every one of. Names the manifest no
// longer has stay in the set; callers intersect with the components they know.
func RecordedComponents(manifest any, record any) map[string]bool {
	components := py.NewObject()
	if object, ok := py.AsDict(manifest); ok {
		components = py.Dict(py.GetOr(object, "components", nil))
	}
	renamed := map[string]string{}
	for _, name := range components.Keys() {
		for _, former := range py.Iter(orEmpty(py.Get(components.Value(name), "renamed_from"))) {
			renamed[py.Text(former)] = name
		}
	}
	var named, listed any
	if object, ok := py.AsDict(record); ok {
		named, listed = object.Value("components"), object.Value("dependencies")
	}
	dependencies := map[string]bool{}
	for _, item := range py.Iter(orEmpty(listed)) {
		if text, ok := item.(string); ok {
			dependencies[text] = true
		}
	}
	found := map[string]bool{}
	for _, item := range py.Iter(orEmpty(named)) {
		if text, ok := item.(string); ok {
			if name, ok := renamed[text]; ok {
				text = name
			}
			found[text] = true
		}
	}
	for _, name := range components.Keys() {
		adopts := py.Get(components.Value(name), "adopts_dependencies")
		if !py.Truthy(adopts) {
			continue
		}
		all := true
		for _, item := range py.Iter(adopts) {
			if text, ok := item.(string); !ok || !dependencies[text] {
				all = false
			}
		}
		if all {
			found[name] = true
		}
	}
	return found
}

// orEmpty is `value or []`.
func orEmpty(value any) any {
	if !py.Truthy(value) {
		return []any{}
	}
	return value
}

// Retired is one [retired.dependencies] entry: a former dependency name or alias and the components carrying it now
// (none: it is a documented manual step).
type Retired struct {
	Name     string
	Carriers []string
}

// RetiredDependencies is [retired.dependencies] in the manifest's order.
func RetiredDependencies(manifest *py.Object) []Retired {
	retired, ok := py.AsDict(manifest.Value("retired"))
	if !ok {
		return nil
	}
	table, ok := py.AsDict(retired.Value("dependencies"))
	if !ok {
		return nil
	}
	var out []Retired
	for _, name := range table.Keys() {
		carriers, ok := table.Value(name).([]any)
		if !ok {
			continue
		}
		entry := Retired{Name: name, Carriers: []string{}}
		for _, item := range carriers {
			if text, ok := item.(string); ok {
				entry.Carriers = append(entry.Carriers, text)
			}
		}
		out = append(out, entry)
	}
	return out
}

// RetiredCarriers returns the carriers of a retired dependency name and whether it is one.
func RetiredCarriers(manifest *py.Object, name string) ([]string, bool) {
	for _, entry := range RetiredDependencies(manifest) {
		if entry.Name == name {
			return entry.Carriers, true
		}
	}
	return nil, false
}

// RetiredDependencyNotice is the deprecation line for retired dependency name used in where (--dependencies, an
// overlay selection). noComponents: the run selects no component for it (doctor), said in that phrase. ignored: a
// command-line list leaves out the overlay's components for it, said in that phrase.
func RetiredDependencyNotice(name string, carriers []string, where, instead, noComponents, ignored string) string {
	quoted := py.ReprString(name)
	if len(carriers) == 0 {
		return fmt.Sprintf("%s: %s is no longer a dependency: it is a documented manual step now (docs/package-sources.md, "+
			"\"Package sources\"), so nothing is selected for it; drop it", where, quoted)
	}
	noun := "components"
	if len(carriers) == 1 {
		noun = "component"
	}
	listed := noun + " " + strings.Join(carriers, ", ")
	named := strings.Join(carriers, ", ")
	command := "installer/sync install --yes --components " + strings.Join(carriers, ",")
	moved := fmt.Sprintf("%s: %s is no longer a dependency: the package lists install it with the %s "+
		"(docs/package-sources.md, \"Package sources\")", where, quoted, listed)
	if ignored != "" {
		return fmt.Sprintf("%s; %s, so this run adds none of them for it; name %s in %s and drop %s", moved, ignored,
			named, instead, quoted)
	}
	if noComponents != "" {
		return fmt.Sprintf("%s; %s, so nothing is selected for it; install it with %s", moved, noComponents, command)
	}
	return fmt.Sprintf("%s, selected instead; name %s in %s and drop %s", moved, named, instead, quoted)
}

// WarnDeprecated prints one deprecation line on stderr: a JSON report on stdout stays parseable.
func WarnDeprecated(stderr io.Writer, message string) {
	fmt.Fprintf(stderr, "[bootstrap] Deprecated: %s\n", message)
}

// retiredTables are the retired dependency engine's tables (#239): a manifest declaring one (even empty) is refused.
var retiredTables = [][]string{{"dependencies"}, {"defaults", "dependencies"}, {"aliases", "dependencies"}}

var npmBefore = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$`)

// Validate is the manifest's issues (none: valid).
func Validate(manifest *py.Object) []string {
	issues := []string{}
	for _, path := range retiredTables {
		var parent any = manifest
		if len(path) > 1 {
			parent = manifest.Value(path[0])
		}
		if object, ok := py.AsDict(parent); ok && object.Has(path[len(path)-1]) {
			issues = append(issues, fmt.Sprintf("[%s] is retired (the dependency engine, #239): a component's packages "+
				"(the package lists) install a tool, or docs/bootstrap.md names it as a manual step; "+
				"[retired.dependencies] maps a former name to the components carrying it", strings.Join(path, ".")))
		}
	}
	defaultLists := py.Dict(py.GetOr(py.Dict(py.GetOr(manifest, "defaults", nil)), "components", nil))
	defaults := map[string]bool{}
	for _, key := range defaultLists.Keys() {
		for _, item := range py.Iter(defaultLists.Value(key)) {
			defaults[py.Str(item)] = true
		}
	}
	components := Components(manifest)
	each := func(check func(name string, component *py.Object)) {
		for _, name := range components.Keys() {
			check(name, py.Dict(components.Value(name)))
		}
	}
	each(func(name string, component *py.Object) {
		// The configuration-only sync keeps an opt-in component only where its marker shows it installed.
		marker, hasMarker := component.Get("installed_marker")
		hasMarker = hasMarker && marker != nil
		if defaultLists.Len() > 0 && !defaults[name] && !py.Equal(component.Value("kind"), "dependencies") && !hasMarker {
			issues = append(issues, fmt.Sprintf("components.%s.installed_marker missing: an opt-in component that syncs "+
				"files needs one", name))
		} else if hasMarker && !py.Equal(marker, InstalledMarker(name)) {
			issues = append(issues, fmt.Sprintf("components.%s.installed_marker must be %s, a state file only the "+
				"bootstrap writes", name, InstalledMarker(name)))
		}
	})
	each(func(name string, component *py.Object) {
		// A renamed component names its former names: the install record and the former marker map to it.
		former := component.Value("renamed_from")
		if former == nil {
			return
		}
		list, ok := former.([]any)
		bad := !ok || len(list) == 0
		for _, item := range list {
			text, isText := item.(string)
			if !isText || components.Has(text) || text == name {
				bad = true
			}
		}
		if bad {
			issues = append(issues, fmt.Sprintf("components.%s.renamed_from must be a non-empty list of former names no "+
				"component has", name))
		}
	})
	each(func(name string, component *py.Object) {
		// An existing home whose install record lists these former dependencies counts as having the component.
		adopts := component.Value("adopts_dependencies")
		if adopts == nil {
			return
		}
		list, ok := adopts.([]any)
		bad := !ok || len(list) == 0 || defaults[name]
		for _, item := range list {
			text, isText := item.(string)
			carriers, _ := RetiredCarriers(manifest, text)
			if !isText || !slices.Contains(carriers, name) {
				bad = true
			}
		}
		if bad {
			issues = append(issues, fmt.Sprintf("components.%s.adopts_dependencies must be a non-empty list of former "+
				"dependencies [retired.dependencies] maps to the opt-in component", name))
		}
	})
	each(func(name string, component *py.Object) {
		// Components selecting it selects too (a harness its toolbelt, agent-shell).
		implies := component.Value("implies")
		if implies == nil {
			return
		}
		list, ok := implies.([]any)
		bad := !ok || len(list) == 0
		for _, item := range list {
			text, isText := item.(string)
			if !isText || text == name || !components.Has(text) {
				bad = true
			}
		}
		if bad {
			issues = append(issues, fmt.Sprintf("components.%s.implies must be a non-empty list of other components", name))
			return
		}
		for _, item := range list {
			if !py.Equal(py.Get(components.Value(item.(string)), "kind"), "dependencies") {
				// A configuration-only sync installs no package and records no dependencies-kind component the home
				// lacks; a file-syncing one would be synced and recorded unasked.
				issues = append(issues, fmt.Sprintf("components.%s.implies must name dependencies-kind components only",
					name))
				return
			}
		}
	})
	visited, visiting := map[string]bool{}, map[string]bool{}
	var visit func(name string)
	visit = func(name string) {
		// a -> b -> a (or longer): selection would stop, but the manifest is refused like a requires cycle.
		if visiting[name] {
			issues = append(issues, fmt.Sprintf("components.%s.implies forms a cycle", name))
			return
		}
		if visited[name] {
			return
		}
		visiting[name] = true
		if list, ok := py.Get(components.Value(name), "implies").([]any); ok {
			for _, item := range list {
				if text, ok := item.(string); ok && text != name && components.Has(text) {
					visit(text)
				}
			}
		}
		delete(visiting, name)
		visited[name] = true
	}
	for _, name := range components.Keys() {
		visit(name)
	}
	each(func(name string, component *py.Object) {
		// A former default: an install without --components keeps it where the home has it (its marker or record).
		formerDefault := component.Value("former_default")
		if formerDefault != nil && (formerDefault != true || defaults[name] || !py.Truthy(component.Value("installed_marker"))) {
			issues = append(issues, fmt.Sprintf("components.%s.former_default must be true, on an opt-in component with "+
				"an installed_marker", name))
		}
	})
	each(func(name string, component *py.Object) {
		// The npm --before cutoff for the lockfiles of local Pi packages (npm ci in the Pi extensions' install).
		before := component.Value("npm_before")
		if before != nil && (!py.Equal(component.Value("kind"), "sync_pi") || !npmBefore.MatchString(py.Str(before))) {
			issues = append(issues, fmt.Sprintf("components.%s.npm_before must be a UTC timestamp like "+
				"2026-11-03T00:00:00Z on the sync_pi component", name))
		}
	})
	each(func(name string, component *py.Object) {
		// The package-list entries it installs (the package lists check them against the lists themselves).
		packages := component.Value("packages")
		if packages == nil {
			return
		}
		table, ok := py.AsDict(packages)
		bad := !ok || table.Len() == 0
		for _, source := range table.Keys() {
			entries, isList := table.Value(source).([]any)
			if !slices.Contains(PackageSources, source) || !isList || len(entries) == 0 {
				bad = true
			}
			for _, entry := range entries {
				if text, ok := entry.(string); !ok || text == "" {
					bad = true
				}
			}
		}
		if bad {
			issues = append(issues, fmt.Sprintf("components.%s.packages must map %s to non-empty lists of package-list "+
				"entries", name, strings.Join(PackageSources, ", ")))
		}
	})
	each(func(name string, component *py.Object) {
		// A component names no dependency (#239): what it installs is its packages.
		if component.Has("dependencies") {
			issues = append(issues, fmt.Sprintf("components.%s.dependencies is retired (the dependency engine, #239): "+
				"name the package-list entries it installs in packages", name))
		} else if py.Equal(component.Value("kind"), "dependencies") && !py.Truthy(component.Value("packages")) {
			issues = append(issues, fmt.Sprintf("components.%s.packages is required: a dependencies-kind component "+
				"installs only its packages", name))
		}
	})
	allowed := []string{"type", "source", "target", "links", FormerLinksKey, "platform", "platforms"}
	each(func(name string, component *py.Object) {
		// A go sync root: a component's command package, built into a file under the home. A sync component may have
		// any sync root; one of another kind (dependencies, a custom kind) only go sync roots, the one kind its own
		// sync does not handle (app's components build them for it).
		for _, item := range py.Iter(py.GetOr(component, "sync_roots", []any{})) {
			root := py.Dict(item)
			if !py.Equal(root.Value("type"), GoSyncRoot) {
				if !py.Equal(component.Value("kind"), "sync") {
					issues = append(issues, fmt.Sprintf("components.%s.sync_roots: a %s component has only go sync "+
						"roots, not %s %s", name, py.Str(component.Value("kind")), py.Repr(root.Value("type")),
						py.Repr(root.Value("source"))))
				}
				continue
			}
			source, target := py.Str(py.GetOr(root, "source", "")), py.Str(py.GetOr(root, "target", ""))
			extra := false
			for _, key := range root.Keys() {
				if !slices.Contains(allowed, key) {
					extra = true
				}
			}
			if !gobuild.Package.MatchString(source) ||
				!strings.HasPrefix(target, "~/") || slices.Contains(strings.Split(target, "/"), "..") ||
				strings.HasSuffix(target, "/") || extra {
				issues = append(issues, fmt.Sprintf("components.%s.sync_roots: a go sync root builds source "+
					"tools/<unit>/cmd/<binary> into the file target (~/...), with no other key than links, "+
					"former_links, platform or platforms, not %s -> %s", name, py.ReprString(source), py.ReprString(target)))
			} else if root.Has("links") && !validGoLinks(root.Value("links"), target) {
				issues = append(issues, fmt.Sprintf("components.%s.sync_roots: the links of the go sync root %s must "+
					"be a list of distinct other file names in its directory (~/.../<name>)", name,
					py.ReprString(target)))
			} else if root.Has(FormerLinksKey) && !validFormerLinks(root.Value(FormerLinksKey), root.Value("links")) {
				issues = append(issues, fmt.Sprintf("components.%s.sync_roots: the former_links of the go sync root %s "+
					"(former names kept for one release) must be a list of distinct entries of its links", name,
					py.ReprString(target)))
			}
		}
	})
	// [retired.dependencies]: each former dependency name or alias, mapped to the components carrying it now.
	retiredValue := py.GetOr(manifest, "retired", py.NewObject())
	retired, isDict := py.AsDict(retiredValue)
	var table *py.Object
	tableOK := false
	if isDict {
		table, tableOK = py.AsDict(py.GetOr(retired, "dependencies", py.NewObject()))
	}
	extra := false
	for _, key := range retired.Keys() {
		if key != "dependencies" {
			extra = true
		}
	}
	if !isDict || extra || !tableOK {
		issues = append(issues, "retired must hold only a dependencies table (former name = [components carrying it])")
		table = py.NewObject()
	}
	for _, name := range table.Keys() {
		carriers, ok := table.Value(name).([]any)
		bad := !ok
		for _, item := range carriers {
			if text, isText := item.(string); !isText || !components.Has(text) {
				bad = true
			}
		}
		if bad {
			issues = append(issues, fmt.Sprintf("retired.dependencies.%s must list the component names carrying it "+
				"(empty: a documented manual step)", name))
		}
	}
	return issues
}

// hasGoSyncRoot is whether component has a go sync root.
func hasGoSyncRoot(component *py.Object) bool {
	for _, item := range py.Iter(py.GetOr(component, "sync_roots", []any{})) {
		if py.Equal(py.Dict(item).Value("type"), GoSyncRoot) {
			return true
		}
	}
	return false
}
