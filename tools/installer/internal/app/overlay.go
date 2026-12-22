package app

// The user's overlay: machine-local files from a directory of their own, installed over the managed baseline (the
// Python's bootstrap_app/overlay.py). An overlay is a directory holding loomatic-overlay.toml (format, [files],
// [machines.<label>.files], [selection], [machines.<label>.selection]). A target must be one of AllowedTargets;
// secret paths are refused by name before any file is read, and a source holding a private key is refused without
// printing it. The selection only names manifest items, never paths.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/whirmill/loomatic/internal/placement"
	"github.com/whirmill/loomatic/tools/installer/internal/billing"
	"github.com/whirmill/loomatic/tools/installer/internal/bsync"
	"github.com/whirmill/loomatic/tools/installer/internal/contracts"
	"github.com/whirmill/loomatic/tools/installer/internal/harness"
	"github.com/whirmill/loomatic/tools/installer/internal/manifest"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/runner"
	"github.com/whirmill/loomatic/tools/installer/internal/skills"
)

const (
	OverlayManifest = "loomatic-overlay.toml"
	OverlayFormat   = 1
	MaxSourceBytes  = 1 << 20 // a machine-local config file, not a payload
	MuxConfig       = "~/.config/loomux/config.toml"
	// The loomux config's former names (#310, ~/.config/mux/config.toml and routing.toml), which an overlay could name
	// until v0.2.0, its compatibility release, are no target any more: an overlay naming one is refused.
	MuxBackendSection = "--mux-backend"
	// MuxBackendMeaning is what the choice means, shown by the selector and the install's next steps.
	MuxBackendMeaning = "this machine's multiplexer outside a Rex or Herdr session (inside one, the session decides) " +
		"and the backend component its default install brings (one backend per machine; the other is " +
		"opt-in, and one the home has stays)"
	MuxBackendLinux  = "on Linux, Herdr is the local terminal UI and Rex a server you drive from the Rex app or CLI"
	MuxBackendChoice = "install --yes --mux-backend rex|herdr (or `loomux backend set rex|herdr`, then an install " +
		"brings its component)"
)

var (
	PrivateKeyMarker = []byte("PRIVATE KEY-----")
	// MuxBackends are the values backend in ~/.config/loomux/config.toml takes (loomux's BACKENDS).
	MuxBackends = []string{"rex", "herdr"}
)

// AllowedTarget is a machine-local file an overlay may install.
type AllowedTarget struct {
	Name       string // as written in the manifest
	Mode       os.FileMode
	Check      string      // profile, mux-config, routing, billing, toml or text
	Dependents [][2]string // (component, installed marker relative to the home)
	XDGConfig  string      // the path under ${XDG_CONFIG_HOME:-~/.config} its reader uses
}

func contractDependents() [][2]string {
	var out [][2]string
	for _, h := range harness.Harnesses {
		out = append(out, [2]string{h.Key, h.InstalledContract})
	}
	return out
}

func billingDependents() [][2]string {
	var out [][2]string
	for _, h := range harness.Harnesses {
		if h.Billing {
			out = append(out, [2]string{h.Key, h.Settings})
		}
	}
	return out
}

// AllowedTargets are the files an overlay may install, in their stable order.
var AllowedTargets = []AllowedTarget{
	{"~/" + contracts.ProfilePath, 0o644, "profile", contractDependents(), ""},
	{"~/.config/loomux/routing.toml", 0o644, "routing", nil, "loomux/routing.toml"},
	{"~/.config/loomux/config.toml", 0o644, "mux-config", nil, "loomux/config.toml"},
	{"~/.codex/config.local.toml", 0o600, "toml", [][2]string{{harness.Codex.Key, harness.Codex.Settings}}, ""},
	{"~/" + billing.Local, 0o644, "billing", billingDependents(), ""},
	{"~/.ssh/config.local", 0o600, "text", nil, ""},
	{"~/.gitconfig.local", 0o644, "text", nil, ""},
	{"~/.config/direnv/direnvrc", 0o644, "text", nil, "direnv/direnvrc"},
	{"~/.config/direnv/direnv.toml", 0o644, "toml", nil, "direnv/direnv.toml"},
	{"~/.config/mise/config.toml", 0o644, "toml", nil, "mise/config.toml"},
}

func allowedTarget(name string) (AllowedTarget, bool) {
	for _, target := range AllowedTargets {
		if target.Name == name {
			return target, true
		}
	}
	return AllowedTarget{}, false
}

func allowedNames() []string {
	var out []string
	for _, target := range AllowedTargets {
		out = append(out, target.Name)
	}
	return out
}

var (
	DeniedTargets = []string{"~/.config/zsh/secrets.zsh", "~/.claude.json", "~/.netrc", "~/.git-credentials",
		"~/.codex/auth.json", "~/.pi/agent/auth.json"}
	SecretPatterns = []string{"*secret*", "*token*", "*credential*", "*password*", "*auth.json", "*.pem", "*.key",
		"*.p12", "*.pfx", "id_*", "*_rsa", "*_ed25519", "*_ecdsa", "*.kubeconfig", "*session*"}
	SecretDirectories = []string{"~/.gnupg", "~/.aws", "~/.azure", "~/.kube", "~/.docker", "~/.config/gh",
		"~/.claude/projects", "~/.codex/sessions", "~/.pi/agent/sessions"}
)

// OverlayFile is one file an overlay installs.
type OverlayFile struct {
	TargetName string
	Source     string
	Target     string
	Content    []byte
	Mode       os.FileMode
	Section    string // "files" or "machines.<label>.files"
}

// SelectionKinds are the lists a selection table holds, with what they name.
var SelectionKinds = [][2]string{{"components", "component names"}, {"dependencies", "retired dependency names"}}

// retired is the names Loomatic removed, per selection kind -> the docs/cleanup.md section that explains them.
var retired = []struct {
	Section      string
	Components   []string
	Dependencies []string
}{
	{"Ghostty and the tmux profile", []string{"ghostty", "tmux"}, []string{"ghostty-font", "tmux"}},
	{"delta, glow, Elixir, gh-dash, lnav and jless", []string{"delta", "glow", "gh-dash", "lnav-jless"},
		[]string{"delta", "glow", "gh-dash", "lnav", "jless", "elixir", "lsp-elixir"}},
	{"chafa and yaml-tools", nil, []string{"chafa", "yaml-tools"}},
	{"yazi", []string{"yazi"}, []string{"yazi"}},
	{"tfswitch", []string{"tfswitch"}, nil},
}

func retiredSection(kind, name string) (string, bool) {
	for _, entry := range retired {
		names := entry.Components
		if kind == "dependencies" {
			names = entry.Dependencies
		}
		if slices.Contains(names, name) {
			return `docs/cleanup.md, "Retired: ` + entry.Section + `"`, true
		}
	}
	return "", false
}

// RemovedNames is the names of kind that Loomatic removed, said so with the section that explains each, or "".
func RemovedNames(kind string, names []string) string {
	var parts []string
	for _, name := range names {
		if section, ok := retiredSection(kind, name); ok {
			parts = append(parts, py.ReprString(name)+" was removed from Loomatic ("+section+")")
		}
	}
	return strings.Join(parts, "; ")
}

// Catalog is the names a selection may use: each accepted component name -> the components it selects, and the
// retired dependency names.
type Catalog struct {
	Components *py.Object // name -> []string
	Retired    []manifest.Retired
}

// CatalogOf is the selection catalog of a manifest.
func CatalogOf(manifestData *py.Object) *Catalog {
	items := manifest.Components(manifestData)
	known := py.NewObject()
	for _, name := range items.Keys() {
		known.Set(name, []string{name})
	}
	for _, name := range items.Keys() {
		config, ok := py.AsDict(items.Value(name))
		if !ok {
			continue
		}
		former, _ := config.Value("renamed_from").([]any)
		for _, old := range former {
			if text, ok := old.(string); ok && !known.Has(text) {
				known.Set(text, []string{name})
			}
		}
	}
	return &Catalog{known, manifest.RetiredDependencies(manifestData)}
}

func (c *Catalog) retiredCarriers(name string) ([]string, bool) {
	for _, entry := range c.Retired {
		if entry.Name == name {
			return entry.Carriers, true
		}
	}
	return nil, false
}

// RetiredName is a retired dependency name an overlay section's dependencies list names.
type RetiredName struct {
	Section  string
	Name     string
	Carriers []string
}

// Notice is its deprecation line; ignored: why this run adds no overlay component for it.
func (r RetiredName) Notice(ignored string) string {
	return manifest.RetiredDependencyNotice(r.Name, r.Carriers, "overlay: ["+r.Section+"] dependencies",
		"["+r.Section+"] components", "", ignored)
}

// OverlaySelection is the optional components an overlay selects for this machine.
type OverlaySelection struct {
	Components        []string
	Sections          []string
	Retired           []RetiredName
	RetiredComponents []string
}

// Deprecations is one line per retired dependency name.
func (s OverlaySelection) Deprecations() []string {
	var out []string
	for _, item := range s.Retired {
		out = append(out, item.Notice(""))
	}
	return out
}

// Any reports a selection that adds something.
func (s OverlaySelection) Any() bool { return len(s.Components) > 0 || len(s.RetiredComponents) > 0 }

// OverlayPlan is a checked overlay.
type OverlayPlan struct {
	Root      string
	Machine   string
	Files     []OverlayFile
	Selection OverlaySelection
}

// Changed is the files whose target is missing or holds other bytes.
func (p *OverlayPlan) Changed() []OverlayFile {
	var out []OverlayFile
	for _, item := range p.Files {
		if current, ok := CurrentBytes(item.Target); !ok || !bytes.Equal(current, item.Content) {
			out = append(out, item)
		}
	}
	return out
}

// CurrentBytes is a regular file's bytes (false for a link, a missing or unreadable file).
func CurrentBytes(path string) ([]byte, bool) {
	if isLink(path) || !isFile(path) {
		return nil, false
	}
	data, err := os.ReadFile(path)
	return data, err == nil
}

// SecretReason is why a target or source path looks like a secret, else "".
func SecretReason(name string) string {
	lowered := strings.ToLower(name)
	if slices.Contains(DeniedTargets, lowered) {
		return "a secrets file"
	}
	for _, directory := range SecretDirectories {
		if lowered == directory || strings.HasPrefix(lowered, directory+"/") {
			return "inside a credentials directory"
		}
	}
	if strings.HasPrefix(lowered, "~/.ssh/") && lowered != "~/.ssh/config.local" {
		return "an SSH key or identity path"
	}
	for _, part := range pathParts(lowered) {
		for _, pattern := range SecretPatterns {
			if bsync.FnMatch(part, pattern) {
				return "its name matches the secret pattern " + py.ReprString(pattern)
			}
		}
	}
	return ""
}

// pathParts is PurePosixPath(path).parts.
func pathParts(path string) []string {
	var out []string
	if strings.HasPrefix(path, "/") {
		out = append(out, "/")
	}
	for _, part := range strings.Split(path, "/") {
		if part != "" && part != "." {
			out = append(out, part)
		}
	}
	return out
}

// ResolveTarget is the installed path of an allowed target under home; an XDG target follows XDG_CONFIG_HOME like
// its reader, and must stay inside home.
func ResolveTarget(name, home string, lookup func(string) (string, bool)) (string, error) {
	allowed, _ := allowedTarget(name)
	if base, _ := lookup("XDG_CONFIG_HOME"); allowed.XDGConfig != "" && base != "" {
		if !filepath.IsAbs(base) {
			return "", runner.Errorf("overlay: XDG_CONFIG_HOME must be absolute for %s (it is %s)", name,
				filepath.Clean(base))
		}
		target := filepath.Join(base, allowed.XDGConfig)
		if !IsRelativeTo(skills.Resolve(target), skills.Resolve(home)) {
			return "", runner.Errorf("overlay: %s resolves to %s through XDG_CONFIG_HOME, outside --home %s; unset "+
				"XDG_CONFIG_HOME or point it inside the home", name, target, home)
		}
		return target, nil
	}
	return filepath.Join(home, name[2:]), nil
}

// MuxConfigSource is the loomux config this home's loomux reads (loomux's shared.ConfigFile; the former
// ~/.config/mux/config.toml is no longer read since #310's compatibility release).
func MuxConfigSource(home string, lookup func(string) (string, bool)) (string, error) {
	return ResolveTarget(MuxConfig, home, lookup)
}

func isMuxConfig(item OverlayFile) bool { return item.TargetName == MuxConfig }

// ReadSource reads the source file named for a target after its path checks: a relative path inside the overlay, a
// regular file (no symlink below the overlay root), not secret-looking, small, no private key.
func ReadSource(root string, relative any, targetName string) (string, []byte, error) {
	where := "overlay target " + targetName
	text, ok := relative.(string)
	if !ok || strings.TrimSpace(text) == "" {
		return "", nil, runner.Errorf("%s: the source must be a non-empty path relative to the overlay", where)
	}
	parts := pathParts(text)
	if filepath.IsAbs(text) || slices.Contains(parts, "..") {
		return "", nil, runner.Errorf("%s: the source %s must stay inside the overlay (no absolute path or ..)", where,
			py.ReprString(text))
	}
	if reason := SecretReason(strings.Join(parts, "/")); reason != "" {
		return "", nil, runner.Errorf("%s: refused source %s, %s; secrets never go in an overlay", where,
			py.ReprString(text), reason)
	}
	current := root
	for _, part := range parts {
		current = filepath.Join(current, part)
		if isLink(current) {
			return "", nil, runner.Errorf("%s: the source %s goes through a symlink (%s); use regular files inside the "+
				"overlay", where, py.ReprString(text), current)
		}
	}
	// One stat for both checks: the file cannot go between them.
	info, err := os.Stat(current)
	if err != nil || !info.Mode().IsRegular() {
		return "", nil, runner.Errorf("%s: the source %s is missing or not a regular file", where, current)
	}
	if info.Size() > MaxSourceBytes {
		return "", nil, runner.Errorf("%s: the source %s is %d bytes (limit %d)", where, current, info.Size(),
			MaxSourceBytes)
	}
	content, err := os.ReadFile(current)
	if err != nil {
		return "", nil, err
	}
	if bytes.Contains(content, PrivateKeyMarker) {
		return "", nil, runner.Errorf("%s: refused source %s, it holds a private key; secrets never go in an overlay",
			where, current)
	}
	return current, content, nil
}

// CheckContent refuses content its reader would reject, before anything is written; errors name the file, never its
// text.
func CheckContent(name, source string, content []byte) error {
	allowed, _ := allowedTarget(name)
	if !utf8.Valid(content) {
		return runner.Errorf("overlay: %s (for %s) is not UTF-8 text", source, name)
	}
	text := string(content)
	switch allowed.Check {
	case "profile":
		if _, err := contracts.ParseProfile(text, source); err != nil {
			return runner.Errorf("overlay: %v", err)
		}
	case "toml", "mux-config", "routing":
		data, err := py.LoadsTOML(text)
		if err != nil {
			return runner.Errorf("overlay: %s (for %s) is not valid TOML (%v)", source, name, err)
		}
		if allowed.Check == "mux-config" && !slices.ContainsFunc(MuxBackends, func(backend string) bool {
			return py.Equal(data.Value("backend"), backend)
		}) {
			return runner.Errorf("overlay: %s (for %s) needs backend = \"rex\" or \"herdr\" (this machine's multiplexer "+
				"outside a session; docs/loomux.md, Backend choice)", source, name)
		}
		if allowed.Check == "mux-config" {
			if _, err := placement.Parse(text); err != nil { // lane's own rule: a table lane start would refuse
				return runner.Errorf("overlay: %s (for %s): %v (docs/orchestration.md, Placement)", source, name, err)
			}
		}
	case "billing":
		if _, err := billing.ParseOverrides(text); err != nil {
			return runner.Errorf("overlay: %s (for %s): %v", source, name, err)
		}
	}
	return nil
}

// InstalledLane is the machine's `lane` (the mux component's link to loomux), relative to the home.
const InstalledLane = ".local/bin/lane"

// RoutingCheckTimeout bounds the installed lane's check of an overlay routing table.
const RoutingCheckTimeout = 30 * time.Second

// CheckRouting has the machine's installed lane load an overlay routing table (`lane route --json` on a copy in a
// temporary configuration directory, read-only) before anything is written (#415): a table naming roles, classes or
// keys that lane does not know fails the sync instead of half-applying, so new roles roll out binary first. Without
// an installed lane nothing reads the table yet (this sync builds it), so there is nothing to check; a lane that
// cannot be told present (any other stat error) or is no file fails the sync, never skipping the check. lookup is the
// installer's environment: the check runs with its PATH.
func CheckRouting(home, name, source string, content []byte, lookup func(string) (string, bool)) error {
	lane := filepath.Join(home, InstalledLane)
	info, err := os.Stat(lane)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !info.Mode().IsRegular() {
		why := "it is no file"
		if err != nil {
			why = err.Error()
		}
		return runner.Errorf("overlay: %s (for %s) cannot be checked by this machine's lane (%s): %s; nothing was "+
			"written", source, name, lane, why)
	}
	scratch, err := os.MkdirTemp("", "loomatic-routing-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	config, state := filepath.Join(scratch, "config"), filepath.Join(scratch, "state")
	table := filepath.Join(config, "loomux", "routing.toml")
	if err := os.MkdirAll(filepath.Dir(table), 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(state, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(table, content, 0o600); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), RoutingCheckTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, lane, "route", "--json")
	path, _ := lookup("PATH")
	cmd.Env = []string{"HOME=" + home, "PATH=" + path, "XDG_CONFIG_HOME=" + config,
		"XDG_STATE_HOME=" + state, "TMPDIR=" + scratch}
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = nil, &stderr
	if err := cmd.Run(); err != nil {
		why := strings.TrimSpace(strings.ReplaceAll(stderr.String(), table, source))
		if why == "" {
			why = err.Error()
		}
		if len(why) > 800 {
			why = why[:800] + "..."
		}
		return runner.Errorf("overlay: %s (for %s) is refused by this machine's lane (%s): %s; nothing was written. "+
			"A table with roles or classes that lane does not know needs the newer binary first: sync without that "+
			"table, check the binary with `lane route` (it lists the roles with their classes), then add the table "+
			"and check `lane route <role>` (docs/orchestration.md, Roles and classes)", source, name,
			lane, why)
	}
	return nil
}

func fileTable(value any, section string) (*py.Object, error) {
	table, ok := py.AsDict(value)
	if !ok {
		return nil, runner.Errorf("overlay: [%s] must be a table of target = source", section)
	}
	return table, nil
}

type chosenSelection struct {
	components   []string
	dependencies []string
	retired      []RetiredName
}

func selectionTable(value any, section string, catalog *Catalog) (chosenSelection, error) {
	table, ok := py.AsDict(value)
	if !ok {
		return chosenSelection{}, runner.Errorf("overlay: [%s] must be a table with components and dependencies lists",
			section)
	}
	var unknown []string
	for _, key := range table.Keys() {
		if key != "components" && key != "dependencies" {
			unknown = append(unknown, key)
		}
	}
	sort.Strings(unknown)
	if len(unknown) > 0 {
		return chosenSelection{}, runner.Errorf("overlay: [%s]: unknown keys %s (known: components, dependencies)",
			section, strings.Join(unknown, ", "))
	}
	var chosen chosenSelection
	for _, kind := range SelectionKinds {
		value := py.GetOr(table, kind[0], []any{})
		list, isList := value.([]any)
		names, allText := py.StringList(value)
		valid := isList && allText
		for _, name := range names {
			if strings.TrimSpace(name) == "" {
				valid = false
			}
		}
		if !valid {
			return chosenSelection{}, runner.Errorf("overlay: [%s] %s must be a list of %s", section, kind[0], kind[1])
		}
		_ = list
		if catalog == nil {
			if kind[0] == "components" {
				chosen.components = names
			} else {
				chosen.dependencies = names
			}
			continue
		}
		dependencies := kind[0] == "dependencies"
		if dependencies {
			var moved []string
			for _, name := range names {
				if _, ok := catalog.retiredCarriers(name); ok && !slices.Contains(moved, name) {
					moved = append(moved, name)
				}
			}
			if len(moved) > 0 {
				chosen.retired = nil
				for _, name := range moved {
					carriers, _ := catalog.retiredCarriers(name)
					chosen.retired = append(chosen.retired, RetiredName{section, name, carriers})
				}
				var rest []string
				for _, name := range names {
					if !slices.Contains(moved, name) {
						rest = append(rest, name)
					}
				}
				names = rest
			}
		}
		var missing []string
		for _, name := range names {
			if dependencies || !catalog.Components.Has(name) {
				missing = append(missing, name)
			}
		}
		if removed := RemovedNames(kind[0], missing); removed != "" {
			return chosenSelection{}, runner.Errorf("overlay: [%s] %s: %s; drop it from the overlay selection", section,
				kind[0], removed)
		}
		if len(missing) > 0 {
			var quoted, valid []string
			for _, name := range missing {
				quoted = append(quoted, py.ReprString(name))
			}
			if dependencies {
				for _, entry := range catalog.Retired {
					valid = append(valid, entry.Name)
				}
			} else {
				valid = catalog.Components.Keys()
			}
			sort.Strings(valid)
			return chosenSelection{}, runner.Errorf("overlay: [%s] %s: unknown %s (valid: %s)", section, kind[0],
				strings.Join(quoted, ", "), strings.Join(valid, ", "))
		}
		var selected []string
		for _, name := range names {
			selected = append(selected, catalog.Components.Value(name).([]string)...)
		}
		if dependencies {
			chosen.dependencies = selected
		} else {
			chosen.components = selected
		}
	}
	return chosen, nil
}

// LoadOverlay reads and checks the overlay at root for home: every refusal happens here, before an install writes
// anything. catalog checks the selection's names; without it only its shape.
func LoadOverlay(root, home, machine string, lookup func(string) (string, bool), catalog *Catalog) (*OverlayPlan,
	error) {
	root = expandHome(root, lookup)
	if !isDir(root) {
		return nil, runner.Errorf("overlay: %s is not a directory", root)
	}
	root = skills.Resolve(root)
	manifestPath := filepath.Join(root, OverlayManifest)
	if isLink(manifestPath) || !isFile(manifestPath) {
		return nil, runner.Errorf("overlay: %s is missing or not a regular file (docs/bootstrap.md, Overlay)",
			manifestPath)
	}
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, err
	}
	var table *py.Object
	if !utf8.Valid(data) {
		err = fmt.Errorf("'utf-8' codec can't decode the file")
	} else {
		table, err = py.LoadsTOML(strings.ReplaceAll(strings.ReplaceAll(string(data), "\r\n", "\n"), "\r", "\n"))
	}
	if err != nil {
		return nil, runner.Errorf("overlay: %s is not valid TOML (%v)", manifestPath, err)
	}
	var unknown []string
	for _, key := range table.Keys() {
		if !slices.Contains([]string{"format", "files", "selection", "machines"}, key) {
			unknown = append(unknown, key)
		}
	}
	sort.Strings(unknown)
	if len(unknown) > 0 {
		return nil, runner.Errorf("overlay: %s: unknown keys %s (known: format, files, selection, machines)",
			manifestPath, strings.Join(unknown, ", "))
	}
	if !py.Equal(table.Value("format"), int64(OverlayFormat)) {
		return nil, runner.Errorf("overlay: %s: needs format = %d", manifestPath, OverlayFormat)
	}
	machines, ok := py.AsDict(py.GetOr(table, "machines", py.NewObject()))
	if !ok {
		return nil, runner.Errorf("overlay: %s: [machines] must hold one [machines.<label>] table each, with a files "+
			"and/or a selection table", manifestPath)
	}
	type section struct {
		name  string
		table *py.Object
	}
	type selectionSection struct {
		name   string
		chosen chosenSelection
	}
	files, err := fileTable(py.GetOr(table, "files", py.NewObject()), "files")
	if err != nil {
		return nil, err
	}
	sections := []section{{"files", files}}
	common, err := selectionTable(py.GetOr(table, "selection", py.NewObject()), "selection", catalog)
	if err != nil {
		return nil, err
	}
	selections := []selectionSection{{"selection", common}}
	for _, label := range machines.Keys() {
		machineTable, isDict := py.AsDict(machines.Value(label))
		extra := false
		for _, key := range machineTable.Keys() {
			if key != "files" && key != "selection" {
				extra = true
			}
		}
		if !isDict || extra {
			return nil, runner.Errorf("overlay: %s: [machines.%s] may hold only a files and a selection table",
				manifestPath, label)
		}
		// Every section is checked, the other machines' too: a refused target or name fails on any machine.
		name := "machines." + label + ".files"
		machineFiles, err := fileTable(py.GetOr(machineTable, "files", py.NewObject()), name)
		if err != nil {
			return nil, err
		}
		sections = append(sections, section{name, machineFiles})
		selectionName := "machines." + label + ".selection"
		chosen, err := selectionTable(py.GetOr(machineTable, "selection", py.NewObject()), selectionName, catalog)
		if err != nil {
			return nil, err
		}
		selections = append(selections, selectionSection{selectionName, chosen})
	}
	for _, entry := range sections {
		for _, name := range entry.table.Keys() {
			if reason := SecretReason(name); reason != "" {
				return nil, runner.Errorf("overlay: [%s] refuses %s, %s; secrets never go in an overlay", entry.name,
					name, reason)
			}
			if _, ok := allowedTarget(name); !ok {
				return nil, runner.Errorf("overlay: [%s] refuses %s: not a machine-local target Loomatic knows "+
					"(allowed: %s)", entry.name, name, strings.Join(allowedNames(), ", "))
			}
		}
	}
	if machine != "" && machines.Len() > 0 && !machines.Has(machine) {
		// Fail closed: a mistyped or stale label would otherwise install only the common [files] and [selection].
		labels := machines.Keys()
		sort.Strings(labels)
		return nil, runner.Errorf("overlay: %s: machine label %s matches no [machines.<label>] table (labels: %s); "+
			"pass one of them with --overlay-machine, or add [machines.%s.files] or [machines.%s.selection]",
			manifestPath, py.ReprString(machine), strings.Join(labels, ", "), machine, machine)
	}
	chosen := sections[0].table.Copy()
	origin := map[string]string{}
	for _, name := range chosen.Keys() {
		origin[name] = "files"
	}
	if machine != "" {
		name := "machines." + machine + ".files"
		for _, entry := range sections {
			if entry.name == name {
				chosen.Update(entry.table)
				for _, key := range entry.table.Keys() {
					origin[key] = name
				}
				break
			}
		}
	}
	plan := &OverlayPlan{Root: root, Machine: machine}
	for _, allowed := range AllowedTargets { // a stable order, whatever the manifest's
		if !chosen.Has(allowed.Name) {
			continue
		}
		source, content, err := ReadSource(root, chosen.Value(allowed.Name), allowed.Name)
		if err != nil {
			return nil, err
		}
		if err := CheckContent(allowed.Name, source, content); err != nil {
			return nil, err
		}
		if allowed.Check == "routing" {
			if err := CheckRouting(home, allowed.Name, source, content, lookup); err != nil {
				return nil, err
			}
		}
		target, err := ResolveTarget(allowed.Name, home, lookup)
		if err != nil {
			return nil, err
		}
		plan.Files = append(plan.Files, OverlayFile{allowed.Name, source, target, content, allowed.Mode,
			origin[allowed.Name]})
	}
	// The selection adds up: the common one, then this machine's (never another machine's).
	for _, entry := range selections {
		if entry.name != "selection" && (machine == "" || entry.name != "machines."+machine+".selection") {
			continue
		}
		plan.Selection.Retired = append(plan.Selection.Retired, entry.chosen.retired...)
		for _, name := range entry.chosen.components {
			if !slices.Contains(plan.Selection.Components, name) {
				plan.Selection.Components = append(plan.Selection.Components, name)
			}
		}
		carries := slices.ContainsFunc(entry.chosen.retired, func(item RetiredName) bool { return len(item.Carriers) > 0 })
		if len(entry.chosen.components) > 0 || carries {
			plan.Selection.Sections = append(plan.Selection.Sections, entry.name)
		}
	}
	for _, item := range plan.Selection.Retired {
		for _, name := range item.Carriers {
			if !slices.Contains(plan.Selection.RetiredComponents, name) {
				plan.Selection.RetiredComponents = append(plan.Selection.RetiredComponents, name)
			}
		}
	}
	return plan, nil
}

// expandHome is Path.expanduser with the run's HOME.
func expandHome(path string, lookup func(string) (string, bool)) string {
	if path != "~" && !strings.HasPrefix(path, "~/") {
		return path
	}
	home, ok := lookup("HOME")
	if !ok {
		home, _ = os.UserHomeDir()
	}
	return home + path[1:]
}

// ConfiguredMuxBackend is the backend this home's loomux config sets ("" when it sets none, or cannot be read).
func ConfiguredMuxBackend(home string, lookup func(string) (string, bool)) string {
	target, err := MuxConfigSource(home, lookup)
	if err != nil {
		return ""
	}
	data, err := os.ReadFile(target)
	if err != nil || !utf8.Valid(data) {
		return ""
	}
	table, err := py.LoadsTOML(strings.ReplaceAll(string(data), "\r\n", "\n"))
	if err != nil {
		return ""
	}
	backend, _ := table.Value("backend").(string)
	if slices.Contains(MuxBackends, backend) {
		return backend
	}
	return ""
}

// MachineMuxBackend is the backend this machine is told: given (install --mux-backend), else the overlay's mux
// config, else this home's, else the install profile's mux_backend; "" when nothing tells it.
func (a *App) MachineMuxBackend(given string) string {
	if a.Preview {
		return "" // a preview never reads the target home or an overlay (#239)
	}
	if slices.Contains(MuxBackends, given) {
		return given
	}
	if a.Overlay != nil {
		for _, item := range a.Overlay.Files {
			if isMuxConfig(item) {
				backend := ""
				if utf8.Valid(item.Content) {
					if table, err := py.LoadsTOML(string(item.Content)); err == nil {
						backend, _ = table.Value("backend").(string)
					}
				}
				if slices.Contains(MuxBackends, backend) {
					return backend
				}
				return ""
			}
		}
	}
	if backend := ConfiguredMuxBackend(a.Home, a.Lookup); backend != "" {
		return backend
	}
	if a.Profile != nil {
		return a.Profile.MuxBackend
	}
	return ""
}

// SetOverlay loads and checks the overlay this install applies.
func (a *App) SetOverlay(root, machine string) (*OverlayPlan, error) {
	plan, err := LoadOverlay(root, a.Home, machine, a.Lookup, CatalogOf(a.Manifest))
	if err != nil {
		return nil, err
	}
	a.Overlay = plan
	known := ""
	if machine != "" {
		known = " (machine " + machine + ")"
	}
	var names []string
	for _, item := range plan.Files {
		names = append(names, item.TargetName)
	}
	listed := strings.Join(names, ", ")
	if listed == "" {
		listed = "no files"
	}
	a.Runner.Logf("Overlay %s%s: %s", plan.Root, known, listed)
	if machine != "" && !slices.ContainsFunc(plan.Files, func(item OverlayFile) bool { return item.Section != "files" }) {
		a.Runner.Logf("Overlay: no [machines.%s.files] entries; the common [files] apply", machine)
	}
	return plan, nil
}

// OverlaySelection is the overlay's selection (none without an overlay).
func (a *App) OverlaySelection() OverlaySelection {
	if a.Overlay == nil {
		return OverlaySelection{}
	}
	return a.Overlay.Selection
}

// AddOverlaySelection adds the overlay's selection to components, unless the command line chose them.
func (a *App) AddOverlaySelection(components []string, componentsGiven, dependenciesGiven bool) []string {
	selection := a.OverlaySelection()
	var givenFlag, givenKind string
	if componentsGiven {
		givenFlag, givenKind = "--components (or LOOMATIC_PACKAGES)", "components"
	} else if dependenciesGiven {
		givenFlag, givenKind = "--dependencies (or LOOMATIC_DEPENDENCIES)", "dependencies"
	}
	ignored := ""
	if givenFlag != "" {
		ignored = givenFlag + " chooses this run's " + givenKind
	}
	for _, item := range selection.Retired {
		reason := ""
		if len(item.Carriers) > 0 {
			reason = ignored
		}
		manifest.WarnDeprecated(a.stderr, item.Notice(reason))
	}
	if !selection.Any() {
		return components
	}
	var quoted []string
	for _, section := range selection.Sections {
		quoted = append(quoted, "["+section+"]")
	}
	where := strings.Join(quoted, " and ")
	if len(selection.Components) > 0 && componentsGiven {
		a.Runner.Logf("Overlay selection %s: components not added, --components (or LOOMATIC_PACKAGES) chooses them",
			where)
	}
	if len(selection.RetiredComponents) > 0 && givenFlag != "" {
		a.Runner.Logf("Overlay selection %s: components %s for its retired dependency names not added, %s chooses the %s",
			where, strings.Join(selection.RetiredComponents, ", "), givenFlag, givenKind)
	}
	var candidates []string
	if !componentsGiven {
		candidates = append(candidates, selection.Components...)
	}
	if givenFlag == "" {
		candidates = append(candidates, selection.RetiredComponents...)
	}
	if len(candidates) > 0 {
		var added []string
		for _, name := range Dedupe(candidates) {
			if !slices.Contains(components, name) {
				added = append(added, name)
			}
		}
		components = append(slices.Clone(components), added...)
		listed := strings.Join(added, ", ")
		if listed == "" {
			listed = "none new"
		}
		a.Runner.Logf("Overlay selection %s: components %s added to the defaults", where, listed)
	}
	return components
}

// SetMuxBackend plans backend = "<backend>" in this home's mux config: written by ApplyOverlay (backed up, atomic),
// other keys kept; nothing when it already says so. Every refusal happens here, before any write.
func (a *App) SetMuxBackend(backend string) error {
	if !slices.Contains(MuxBackends, backend) {
		return runner.Errorf("--mux-backend %s: expected one of %s", py.ReprString(backend),
			strings.Join(MuxBackends, ", "))
	}
	if a.Overlay != nil && slices.ContainsFunc(a.Overlay.Files, isMuxConfig) {
		return runner.Errorf("--mux-backend and the overlay both write %s: keep one (the overlay's file, or --overlay "+
			"none)", MuxConfig)
	}
	target, err := ResolveTarget(MuxConfig, a.Home, a.Lookup)
	if err != nil {
		return err
	}
	source, err := MuxConfigSource(a.Home, a.Lookup)
	if err != nil {
		return err
	}
	for _, path := range slices.Compact([]string{target, source}) {
		if isLink(path) || (exists(path) && !isFile(path)) {
			return runner.Errorf("--mux-backend: %s is a symlink or not a regular file; set backend = \"%s\" there "+
				"yourself, or replace it with a file", path, backend)
		}
	}
	text := ""
	if exists(source) {
		data, err := os.ReadFile(source)
		if err != nil {
			return runner.Errorf("--mux-backend: cannot read %s (%s)", source, py.OSErrorText(err))
		}
		if !utf8.Valid(data) {
			return runner.Errorf("--mux-backend: cannot read %s ('utf-8' codec can't decode the file)", source)
		}
		text = strings.ReplaceAll(strings.ReplaceAll(string(data), "\r\n", "\n"), "\r", "\n")
	}
	updated, err := ConfigWithBackend(text, backend, source)
	if err != nil {
		return runner.Errorf("--mux-backend: %v", err)
	}
	if updated == text && source == target {
		a.Runner.Logf("Mux backend: %s already sets backend = \"%s\"", target, backend)
		a.MuxBackendFile = nil
		return nil
	}
	a.Runner.Logf("Mux backend: backend = \"%s\" in %s, %s", backend, target, MuxBackendMeaning)
	allowed, _ := allowedTarget(MuxConfig)
	a.MuxBackendFile = &OverlayFile{MuxConfig, target, target, []byte(updated), allowed.Mode, MuxBackendSection}
	return nil
}

// OverlayFiles is the overlay's files, then the mux config --mux-backend writes (never both).
func (a *App) OverlayFiles() []OverlayFile {
	var files []OverlayFile
	if a.Overlay != nil {
		files = append(files, a.Overlay.Files...)
	}
	if a.MuxBackendFile != nil {
		files = append(files, *a.MuxBackendFile)
	}
	return files
}

// OverlayDependents is the installed components rendering from an overlay file this run changes that are not
// selected yet.
func (a *App) OverlayDependents(components []string) []string {
	if a.Overlay == nil {
		return nil
	}
	var extra []string
	for _, item := range a.Overlay.Changed() {
		allowed, _ := allowedTarget(item.TargetName)
		for _, dependent := range allowed.Dependents {
			name, marker := dependent[0], dependent[1]
			if !slices.Contains(components, name) && !slices.Contains(extra, name) && a.Components().Has(name) &&
				exists(filepath.Join(a.Home, marker)) {
				extra = append(extra, name)
			}
		}
	}
	return extra
}

// ApplyOverlay writes the overlay's files (and --mux-backend's mux config): same symlink rules and backups as other
// targets, one atomic rename each.
func (a *App) ApplyOverlay() error {
	for _, item := range a.OverlayFiles() {
		target := item.Target
		if err := a.MaterializeRepoBackedTargetPath(target); err != nil {
			return err
		}
		if isLink(target) && a.PathResolvesWithinRepo(target) {
			if err := a.MaterializeRepoBackedSymlink(target); err != nil {
				return err
			}
		}
		current, hasCurrent := CurrentBytes(target)
		mode := item.Mode
		if hasCurrent {
			info, _ := os.Stat(target)
			mode &= info.Mode().Perm() // never looser than the file it replaces
			if bytes.Equal(current, item.Content) {
				a.Runner.Logf("Overlay file %s unchanged (%s)", target, item.Section)
				continue
			}
		}
		if isDir(target) && !isLink(target) {
			if err := a.BackupPath(target, false); err != nil {
				return err
			}
		} else if lexists(target) {
			if err := a.BackupBeforeReplace(target); err != nil {
				return err
			}
		}
		parent := filepath.Dir(target)
		if !exists(parent) {
			if err := a.EnsureDirectory(parent); err != nil {
				return err
			}
			if parent == filepath.Join(a.Home, ".ssh") && !a.Runner.DryRun {
				if err := os.Chmod(parent, 0o700); err != nil {
					return err
				}
			}
		}
		if item.Section == MuxBackendSection {
			a.Runner.Logf("Writing the mux backend choice to %s (%s)", target, MuxBackendSection)
		} else {
			a.Runner.Logf("Installing overlay file %s from %s (%s)", target, item.Source, item.Section)
		}
		if a.Runner.DryRun {
			continue
		}
		if err := bsync.AtomicWriteBytes(target, item.Content, bsync.Mode(mode)); err != nil {
			return err
		}
	}
	return nil
}
