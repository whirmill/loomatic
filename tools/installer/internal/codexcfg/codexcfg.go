// Package codexcfg renders ~/.codex/config.toml from the repository baseline and the optional local overrides of
// ~/.codex/config.local.toml (the Python's render_codex_config.py), keeping the state Codex and its desktop app write
// at runtime (hook trust, TUI notices, app bridges, catalog locations, live skill toggles) and reapplying the
// root-only values last.
package codexcfg

import (
	"bufio"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/whirmill/loomatic/tools/installer/internal/billing"
	"github.com/whirmill/loomatic/tools/installer/internal/bsync"
	"github.com/whirmill/loomatic/tools/installer/internal/harness"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/skills"
)

// ManagedMarker is the first line of a managed config.toml.
const ManagedMarker = "# Managed by loomatic bootstrap. Edit ~/.codex/config.local.toml for local overrides."

var (
	// AppBridgeServers: the desktop app owns these bridge transports; only its current config is authoritative.
	AppBridgeServers = []string{"computer-use", "node_repl"}
	// AppPluginServers: plugin transports belong in plugin manifests, never in a copied root MCP table.
	AppPluginServers = []string{"code-review", "codex_app", "cua_repl"}
	AppMarketplaces  = []string{"openai-bundled", "openai-primary-runtime"}
)

// LoadTOML reads a TOML file.
func LoadTOML(path string) (*py.Object, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return py.LoadsTOML(string(data))
}

var bareKey = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// QuoteKey is a TOML key: bare when it can be, else a JSON string.
func QuoteKey(key string) string {
	if bareKey.MatchString(key) {
		return key
	}
	return py.QuoteJSON(key, false)
}

// FormatValue is a TOML value as the Python wrote it.
func FormatValue(value any) (string, error) {
	switch v := value.(type) {
	case bool:
		if v {
			return "true", nil
		}
		return "false", nil
	case int64:
		return strconv.FormatInt(v, 10), nil
	case int:
		return strconv.Itoa(v), nil
	case *big.Int:
		return v.String(), nil
	case float64:
		return py.Repr(v), nil
	case string:
		return py.QuoteJSON(v, false), nil
	case py.Datetime:
		return v.Text, nil
	case *py.Object:
		var parts []string
		for _, key := range v.Keys() {
			text, err := FormatValue(v.Value(key))
			if err != nil {
				return "", err
			}
			parts = append(parts, QuoteKey(key)+" = "+text)
		}
		return "{ " + strings.Join(parts, ", ") + " }", nil
	case []any:
		var parts []string
		for _, item := range v {
			text, err := FormatValue(item)
			if err != nil {
				return "", err
			}
			parts = append(parts, text)
		}
		return "[" + strings.Join(parts, ", ") + "]", nil
	}
	return "", fmt.Errorf("Unsupported TOML value type: <class '%s'>", py.TypeName(value))
}

// RenderSection is a table's lines: its scalars, then each subtable as [path].
func RenderSection(data *py.Object, path []string) ([]string, error) {
	var lines []string
	var scalars, tables []string
	for _, key := range data.Keys() {
		if _, ok := py.AsDict(data.Value(key)); ok {
			tables = append(tables, key)
		} else {
			scalars = append(scalars, key)
		}
	}
	if len(path) > 0 {
		var quoted []string
		for _, part := range path {
			quoted = append(quoted, QuoteKey(part))
		}
		lines = append(lines, "["+strings.Join(quoted, ".")+"]")
	}
	for _, key := range scalars {
		text, err := FormatValue(data.Value(key))
		if err != nil {
			return nil, err
		}
		lines = append(lines, QuoteKey(key)+" = "+text)
	}
	for _, key := range tables {
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		sub, err := RenderSection(data.Value(key).(*py.Object), append(slices.Clone(path), key))
		if err != nil {
			return nil, err
		}
		lines = append(lines, sub...)
	}
	return lines, nil
}

// body is "\n".join(render_section(data)).rstrip() + "\n", checked to read back as TOML.
func body(data *py.Object) (string, error) {
	lines, err := RenderSection(data, nil)
	if err != nil {
		return "", err
	}
	text := strings.TrimRight(strings.Join(lines, "\n"), " \t\n\r\v\f") + "\n"
	if _, err := py.LoadsTOML(text); err != nil {
		return "", err
	}
	return text, nil
}

// IsManaged reports the file's first line holds the managed marker.
func IsManaged(path string) bool {
	handle, err := os.Open(path)
	if err != nil {
		return false
	}
	defer handle.Close()
	first, _ := bufio.NewReader(handle).ReadString('\n')
	return strings.Contains(first, ManagedMarker)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// ManagedProjectTrust is the [projects] of a managed config.toml ({} otherwise).
func ManagedProjectTrust(path string) *py.Object {
	if !exists(path) || !IsManaged(path) {
		return py.NewObject()
	}
	existing, err := LoadTOML(path)
	if err != nil {
		return py.NewObject()
	}
	projects, ok := py.AsDict(existing.Value("projects"))
	if !ok {
		return py.NewObject()
	}
	return py.NewObject("projects", projects)
}

// RemoveEmptyTable drops config[key] when it is an empty table.
func RemoveEmptyTable(config *py.Object, key string) {
	if value, ok := py.AsDict(config.Value(key)); ok && value.Len() == 0 {
		config.Delete(key)
	}
}

func readJSON(path string) (any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return py.Loads(string(data))
}

// AppPluginServers reads the current app catalogs (never old cache versions or a refresh): the known bundled names,
// and those a valid local plugin manifest of an app marketplace declares. No plugin code is executed.
func AppPluginServerNames(config *py.Object) map[string]bool {
	names := map[string]bool{}
	for _, name := range AppPluginServers {
		names[name] = true
	}
	marketplaces, ok := py.AsDict(py.GetOr(config, "marketplaces", py.NewObject()))
	if !ok {
		return names
	}
	for _, name := range AppMarketplaces {
		entry, ok := py.AsDict(py.GetOr(marketplaces, name, py.NewObject()))
		if !ok || !py.Equal(entry.Value("source_type"), "local") {
			continue
		}
		source, ok := entry.Value("source").(string)
		if !ok || !filepath.IsAbs(source) {
			continue
		}
		root := source
		value, err := readJSON(filepath.Join(root, ".agents/plugins/marketplace.json"))
		if err != nil {
			continue
		}
		catalog, ok := py.AsDict(value)
		if !ok || !py.Equal(catalog.Value("name"), name) {
			continue
		}
		plugins, ok := py.GetOr(catalog, "plugins", []any{}).([]any)
		if !ok {
			continue
		}
		for _, item := range plugins {
			plugin, ok := py.AsDict(item)
			if !ok {
				continue
			}
			location, ok := py.AsDict(py.GetOr(plugin, "source", py.NewObject()))
			if !ok || !py.Equal(location.Value("source"), "local") {
				continue
			}
			relative, ok := location.Value("path").(string)
			if !ok {
				continue
			}
			folder := skills.Resolve(filepath.Join(root, relative))
			if !skills.IsRelativeTo(folder, skills.Resolve(root)) {
				continue
			}
			value, err := readJSON(filepath.Join(folder, ".codex-plugin/plugin.json"))
			if err != nil {
				continue
			}
			manifest, ok := py.AsDict(value)
			if !ok {
				continue
			}
			definitions := py.GetOr(manifest, "mcpServers", py.NewObject())
			if text, ok := definitions.(string); ok {
				path := skills.Resolve(filepath.Join(folder, text))
				if !skills.IsRelativeTo(path, folder) {
					continue
				}
				if definitions, err = readJSON(path); err != nil {
					continue
				}
			}
			if table, ok := py.AsDict(definitions); ok {
				servers := py.GetOr(table, "mcpServers", table)
				if object, ok := py.AsDict(servers); ok {
					for _, key := range object.Keys() {
						if _, ok := py.AsDict(object.Value(key)); ok {
							names[key] = true
						}
					}
				}
			}
		}
	}
	return names
}

// RemoveMCPServers drops the named [mcp_servers] entries (and an emptied table); whether any went.
func RemoveMCPServers(config *py.Object, names map[string]bool) bool {
	servers, ok := py.AsDict(config.Value("mcp_servers"))
	if !ok {
		return false
	}
	removed := false
	for _, name := range servers.Keys() {
		if names[name] {
			servers.Delete(name)
			removed = true
		}
	}
	RemoveEmptyTable(config, "mcp_servers")
	return removed
}

// skillSelector is a [[skills.config]] entry's selector: its path or its name; any other entry is keyed by its whole
// value, so it is kept as is.
func skillSelector(entry *py.Object) string {
	for _, field := range []string{"path", "name"} {
		if text, ok := entry.Value(field).(string); ok {
			return field + "\x00" + text
		}
	}
	text, err := py.Dumps(entry, py.DumpOptions{SortKeys: true})
	if err != nil {
		text = py.Repr(entry)
	}
	return "entry\x00" + text
}

// MergeSkillConfigs keys skill arrays by selector (path or name), a later config winning per selector.
func MergeSkillConfigs(configs ...*py.Object) *py.Object {
	entries := py.NewObject()
	for _, config := range configs {
		var listed any = []any{}
		if table, ok := py.AsDict(py.GetOr(config, "skills", py.NewObject())); ok {
			listed = py.GetOr(table, "config", []any{})
		}
		list, _ := listed.([]any)
		for _, item := range list {
			if entry, ok := py.AsDict(item); ok {
				entries.Set(skillSelector(entry), entry)
			}
		}
	}
	if entries.Len() == 0 {
		return py.NewObject()
	}
	var values []any
	for _, key := range entries.Keys() {
		values = append(values, entries.Value(key))
	}
	return py.NewObject("skills", py.NewObject("config", values))
}

// RestrictProjectSkills disables only ambient copies; it keeps their vendor sources and local settings.
func RestrictProjectSkills(config *py.Object, home string) bool {
	paths := []string{filepath.Join(home, ".agents/skills/use-railway/SKILL.md"),
		filepath.Join(home, ".codex/skills/use-railway/SKILL.md"),
		filepath.Join(home, ".codex/skills/azure-devops-pipeline-triage/SKILL.md")}
	// Discovery canonicalizes symlinks: both spellings stay disabled.
	disabled := map[string]bool{}
	for _, path := range paths {
		disabled[path] = true
		disabled[skills.Resolve(path)] = true
	}
	table := py.Dict(config.SetDefault("skills", py.NewObject()))
	entries, _ := table.SetDefault("config", []any{}).([]any)
	before := py.DeepCopy(entries)
	kept := []any{}
	for _, entry := range entries {
		path, _ := py.Get(entry, "path").(string)
		if _, isText := py.Get(entry, "path").(string); isText && disabled[path] {
			continue
		}
		kept = append(kept, entry)
	}
	var sorted []string
	for path := range disabled {
		sorted = append(sorted, path)
	}
	sort.Strings(sorted)
	for _, path := range sorted {
		kept = append(kept, py.NewObject("path", path, "enabled", false))
	}
	table.Set("config", kept)
	return !py.Equal(before, kept)
}

// PreserveRuntimeState keeps state Codex writes into config.toml at runtime across managed renders: hook trust and
// TUI/notice acknowledgements. Managed baseline/overlay values still win.
func PreserveRuntimeState(rendered, existing *py.Object) {
	for _, table := range []string{"tui", "notice"} {
		if current, ok := py.AsDict(existing.Value(table)); ok {
			rendered.Set(table, harness.Merged(current, py.Dict(py.GetOr(rendered, table, py.NewObject()))))
		}
	}
	var state *py.Object
	if hooks, ok := py.AsDict(existing.Value("hooks")); ok {
		state, _ = py.AsDict(hooks.Value("state"))
	}
	if state != nil && state.Len() > 0 {
		target := py.Dict(rendered.SetDefault("hooks", py.NewObject()))
		target.Set("state", harness.Merged(state, py.Dict(py.GetOr(target, "state", py.NewObject()))))
	}
}

func union(sets ...map[string]bool) map[string]bool {
	out := map[string]bool{}
	for _, set := range sets {
		for key := range set {
			out[key] = true
		}
	}
	return out
}

func setOf(names []string) map[string]bool {
	out := map[string]bool{}
	for _, name := range names {
		out[name] = true
	}
	return out
}

// Render renders home's ~/.codex/config.toml (or, with preserveUnmanaged, only cleans an unmanaged one) and returns
// the one line it reports.
func Render(repoRoot, home string, preserveUnmanaged, dryRun bool) (string, error) {
	repoRoot, home = skills.Resolve(repoRoot), skills.Resolve(home)
	baselinePath := filepath.Join(repoRoot, harness.Codex.SettingsSource)
	overlayPath := filepath.Join(home, ".codex/config.local.toml")
	outputPath := filepath.Join(home, harness.Codex.Settings)

	// Snapshot current app state before sanitizing the overlay.
	existing := py.NewObject()
	if exists(outputPath) {
		var err error
		if existing, err = LoadTOML(outputPath); err != nil {
			return "", err
		}
	}
	var overlay *py.Object
	if exists(overlayPath) {
		var err error
		if overlay, err = LoadTOML(overlayPath); err != nil {
			return "", err
		}
	}
	base := overlay
	if base == nil || base.Len() == 0 {
		base = py.NewObject()
	}
	// Prefer current catalog paths over stale overlay paths, with a first-install fallback.
	pluginServers := AppPluginServerNames(harness.Merged(base, existing))
	if overlay != nil {
		changed := RemoveMCPServers(overlay, union(setOf(AppBridgeServers), pluginServers))
		// Catalog locations are app-generated too.
		if local, ok := py.AsDict(py.GetOr(overlay, "marketplaces", py.NewObject())); ok {
			for _, name := range AppMarketplaces {
				if local.Has(name) {
					local.Delete(name)
					changed = true
				}
			}
			RemoveEmptyTable(overlay, "marketplaces")
		}
		if changed && !dryRun {
			text, err := body(overlay)
			if err != nil {
				return "", err
			}
			if err := bsync.AtomicWriteBytes(overlayPath, []byte(text), bsync.Mode(0o600)); err != nil {
				return "", err
			}
		}
	}
	if preserveUnmanaged && exists(outputPath) && !IsManaged(outputPath) {
		changed := RemoveMCPServers(existing, pluginServers)
		if RestrictProjectSkills(existing, home) {
			changed = true
		}
		if !changed {
			return "Keeping existing unmanaged " + outputPath, nil
		}
		if dryRun {
			return "Would remove obsolete Codex runtime state from unmanaged " + outputPath, nil
		}
		text, err := body(existing)
		if err != nil {
			return "", err
		}
		if err := bsync.AtomicWriteBytes(outputPath, []byte(text), bsync.Mode(0o600)); err != nil {
			return "", err
		}
		return "Removed obsolete Codex runtime state from unmanaged " + outputPath, nil
	}
	rendered, err := LoadTOML(baselinePath)
	if err != nil {
		return "", err
	}
	rendered = harness.Merged(rendered, ManagedProjectTrust(outputPath))
	// Live skill toggles stay, the baseline's own selectors win over them and the overlay wins over both.
	preserved := MergeSkillConfigs(existing, rendered, base)
	if overlay != nil {
		rendered = harness.Merged(rendered, overlay)
	}
	rendered = harness.Merged(rendered, preserved)
	RestrictProjectSkills(rendered, home)
	if current, ok := py.AsDict(py.GetOr(existing, "marketplaces", py.NewObject())); ok {
		for _, name := range AppMarketplaces { // sorted
			if current.Has(name) {
				py.Dict(rendered.SetDefault("marketplaces", py.NewObject())).Set(name, current.Value(name))
			}
		}
	}
	RemoveMCPServers(rendered, union(pluginServers, setOf(AppBridgeServers)))
	if live, ok := py.AsDict(py.GetOr(existing, "mcp_servers", py.NewObject())); ok {
		for _, name := range AppBridgeServers { // sorted
			if !pluginServers[name] && live.Has(name) {
				py.Dict(rendered.SetDefault("mcp_servers", py.NewObject())).Set(name, live.Value(name))
			}
		}
	}
	PreserveRuntimeState(rendered, existing)
	// Root-only orchestration is managed policy: no overlay reactivates native children, nor native memories.
	for _, entry := range billing.CodexRootOnly {
		table, name := rendered, entry.Path[len(entry.Path)-1]
		for _, part := range entry.Path[:len(entry.Path)-1] {
			if !entry.Drop {
				table = py.Dict(table.SetDefault(part, py.NewObject()))
			} else if table, _ = py.AsDict(table.Value(part)); table == nil {
				break // a dropped setting's table is absent: nothing to remove, and no empty table is written
			}
		}
		if table == nil {
			continue
		}
		if entry.Drop {
			table.Delete(name)
		} else {
			table.Set(name, entry.Value)
		}
	}
	// User-approved persistent policy wins over stale local plugin overrides.
	for _, plugin := range []string{"template-creator@openai-primary-runtime"} {
		plugins := py.Dict(rendered.SetDefault("plugins", py.NewObject()))
		py.Dict(plugins.SetDefault(plugin, py.NewObject())).Set("enabled", false)
	}
	text, err := body(rendered)
	if err != nil {
		return "", err
	}
	if dryRun {
		return "Would render " + outputPath, nil
	}
	if err := bsync.AtomicWriteBytes(outputPath, []byte(ManagedMarker+"\n\n"+text), bsync.Mode(0o600)); err != nil {
		return "", err
	}
	return "Rendered " + outputPath, nil
}

// BillingNotes is the billing defaults ~/.codex/config.local.toml overrides and the root-only values it cannot
// change: the install log and doctor report them.
func BillingNotes(repoRoot, home string) ([]string, error) {
	overlayPath := filepath.Join(home, ".codex/config.local.toml")
	var overlay *py.Object
	if exists(overlayPath) {
		var err error
		if overlay, err = LoadTOML(overlayPath); err != nil {
			return nil, err
		}
	}
	baseline, err := LoadTOML(filepath.Join(repoRoot, harness.Codex.SettingsSource))
	if err != nil {
		return nil, err
	}
	return billing.CodexNotes(baseline, overlay), nil
}
