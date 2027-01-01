// Package picfg is the small portable Pi whitelist and non-destructive settings merge (the Python's pi_config.py).
// Sync never removes what the baseline no longer manages: an entry or key the baseline dropped stays in the installed
// settings until the user removes it (docs/cleanup.md).
package picfg

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/whirmill/loomatic/tools/installer/internal/harness"
	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
	"github.com/whirmill/loomatic/tools/installer/internal/paths"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/skills"
)

const (
	PackagesSource = "pi-packages"
	// InstalledPackages is where Pi's local packages are installed, relative to the home.
	InstalledPackages = ".pi/agent/packages"
	GPUPackage        = "./packages/pi-gpu"
	GPUExtension      = "index.ts"
	SafeRunSource     = "tools/helpers/bin/safe-run"
	AskUserSource     = "dotfiles/pi/.config/rpiv-ask-user-question/config.json"
	AskUserConfig     = ".config/rpiv-ask-user-question/config.json"
)

// GPUKits are the GPU kit providers.
var GPUKits = []string{"colab", "vast", "azure"}

// FormerGPUExtensions are the per-kit extensions the one pi-gpu extension replaces (#227).
var FormerGPUExtensions = []string{"colab/index.ts", "vast/index.ts", "azure/index.ts"}

// Package is a Pi package directory and its installed files, from the package root (exact files only).
type Package struct {
	Name  string
	Files []string
}

// LoomuxPackages are the Pi packages that call loomux or one of its command names (lane, loomux-job): installed with
// the loomux of their own checkout (#649). The first is lane's client.
var LoomuxPackages = []string{"pi-loomatic-core", "pi-agy-acp", "pi-gpu"}

// PackageFiles are the Pi packages' installed files, in order.
var PackageFiles = []Package{
	{"pi-gpu", []string{"package.json", "README.md", "gpu-job.ts", "index.ts"}},
	{"pi-loomatic-core", []string{"package.json", "README.md", "pi-aliases.ts", "pi-failure.ts", "index.ts", "blocked.ts", "root-notify.ts",
		"lane-guard.ts", "activity.ts", "herdr-status.ts", "wake.ts", "listener.ts", "background.ts", "background-ui.ts", "sanitize-context.ts", "lane-prompt.ts",
		"rex-status.ts"}},
	{"pi-render", []string{"package.json", "package-lock.json", "README.md", "NOTICE", "index.ts", "src/agy-steps.ts", "src/chrome.ts",
		"src/diff.ts", "src/highlight.ts", "src/renderers.ts", "src/view.ts"}},
	{"pi-engram-memory", []string{"package.json", "README.md", "extensions/engram.ts"}},
	{"pi-agy-acp", []string{"package.json", "README.md", "index.ts", "acp.ts", "provider.ts", "steps.ts", "gemini-dir.ts"}},
}

// WebAccessConflicts are the search selection keys the managed default replaces: the managed searchRouting needs no
// top-level provider (pi-web-access routes only without one), so a local provider, the former managed "duckduckgo"
// included, goes too.
var WebAccessConflicts = []string{"provider", "searchProvider", "searchRouting"}

func secretName(name string) bool {
	if name == "" || !(unicode.IsLetter(rune(name[0])) || name[0] == '_') {
		return false
	}
	cased := false
	for _, r := range name {
		if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_') {
			return false
		}
		if unicode.IsLower(r) {
			return false
		}
		if unicode.IsUpper(r) {
			cased = true
		}
	}
	return cased
}

// Secret is a loaded secret.
type Secret struct{ Name, Value string }

// LoadSecrets reads only names from env (KEY=VALUE, the run's environment; nil: this process's) and
// ~/.config/zsh/secrets.zsh; never logs shell output or values. The secrets file, when present, is sourced in an
// isolated zsh run with env (it may override the environment); empty values and the template's "replace-me"
// placeholders are dropped.
func LoadSecrets(home string, names []string, label string, env []string) ([]Secret, error) {
	environ := paths.ListEnviron(env)
	if label == "" {
		label = "Pi API keys"
	}
	for _, name := range names {
		if !secretName(name) {
			return nil, errors.New("Secret names must be UPPER_CASE identifiers")
		}
	}
	values := make([]string, len(names))
	for index, name := range names {
		values[index], _ = paths.Lookup(environ, name)
	}
	secrets := filepath.Join(home, ".config/zsh/secrets.zsh")
	if _, err := os.Stat(secrets); err == nil {
		path, _ := paths.Lookup(environ, "PATH")
		shell := hconfig.LookPath("zsh", path)
		if shell == "" {
			return nil, fmt.Errorf("zsh is required to load %s from local secrets", label)
		}
		// A parent shell may carry the guard without recently added keys.
		var references []string
		for _, name := range names {
			references = append(references, `"${`+name+`:-}"`)
		}
		script := `unset ZSH_SECRETS_CONFIG_LOADED; source "$1" >/dev/null 2>&1 || exit 1; printf "` +
			strings.Repeat(`%s\0`, len(names)) + `" ` + strings.Join(references, " ")
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		// The script is built only from names checked above as UPPER_CASE identifiers; the secrets file is $1.
		// nosemgrep: subprocess-shell-true-go
		cmd := exec.CommandContext(ctx, shell, "-fc", script, "pi-bootstrap", secrets)
		cmd.Env = env // the run's environment (nil: this process's), as the values read above
		var stdout bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &bytes.Buffer{}
		if err := cmd.Run(); err != nil {
			return nil, fmt.Errorf("Could not load %s from local secrets; output suppressed", label)
		}
		if !utf8.Valid(stdout.Bytes()) {
			return nil, fmt.Errorf("Invalid %s reader output; output suppressed", label)
		}
		parts := strings.Split(stdout.String(), "\x00")
		if len(parts) != len(names)+1 || parts[len(parts)-1] != "" {
			return nil, fmt.Errorf("Invalid %s reader output; output suppressed", label)
		}
		values = parts[:len(names)]
	}
	var out []Secret
	for index, name := range names {
		value := strings.TrimSpace(values[index])
		if value != "" && value != "replace-me" {
			out = append(out, Secret{name, value})
		}
	}
	return out, nil
}

// LoadAPIKeys reads only the supported Pi API keys, by Pi provider, in order.
func LoadAPIKeys(home string, env []string) ([]Secret, error) {
	providers := map[string]string{"OPENROUTER_API_KEY": "openrouter", "ANTHROPIC_API_KEY": "anthropic",
		"ZAI_API_KEY": "zai"}
	found, err := LoadSecrets(home, []string{"OPENROUTER_API_KEY", "ANTHROPIC_API_KEY", "ZAI_API_KEY"}, "", env)
	if err != nil {
		return nil, err
	}
	for index := range found {
		found[index].Name = providers[found[index].Name]
	}
	return found, nil
}

// MergeAPIKeys updates supplied API credentials (provider -> key), preserving unrelated provider state.
func MergeAPIKeys(current *py.Object, keys []Secret) *py.Object {
	result := py.DeepCopy(current).(*py.Object)
	for _, key := range keys {
		metadata := py.NewObject()
		if previous, ok := py.AsDict(result.Value(key.Name)); ok && py.Equal(previous.Value("type"), "api_key") {
			metadata = previous
		}
		result.Set(key.Name, metadata.Copy().Set("type", "api_key").Set("key", key.Value))
	}
	return result
}

// Root is a source, its target and whether it is a directory.
type Root struct {
	Source, Target string
	Directory      bool
}

// SourceRoots is the Pi component's files: the agent files, the packages' exact files, the shared skills of the
// selection (optional: the enabled optional skills; nil: the ones this home has installed) and safe-run. The agent
// root itself is never synced.
func SourceRoots(repo, home string, optional *skills.Optional) ([]Root, error) {
	source := filepath.Join(repo, "dotfiles/pi/.pi/agent")
	target := filepath.Join(home, ".pi/agent")
	var roots []Root
	for _, name := range []string{"AGENTS.md", "prompts/review.md", "prompts/plan.md", "prompts/handoff.md",
		"themes/claude-dark-teal.json", "themes/merino-dark.json"} {
		roots = append(roots, Root{filepath.Join(source, name), filepath.Join(target, name), false})
	}
	for _, pkg := range PackageFiles {
		for _, name := range pkg.Files {
			roots = append(roots, Root{filepath.Join(repo, PackagesSource, pkg.Name, name),
				filepath.Join(target, "packages", pkg.Name, name), false})
		}
	}
	entries, err := skills.Whitelist(repo, home, optional)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		roots = append(roots, Root{entry.Source, filepath.Join(target, "skills", entry.Skill, entry.Relative), false})
	}
	return append(roots, Root{filepath.Join(repo, SafeRunSource),
		filepath.Join(home, ".local/bin", filepath.Base(SafeRunSource)), false}), nil
}

// SourceOf is a settings package entry's source: the string itself, or an object's string "source"; "" otherwise.
func SourceOf(item any) (string, bool) {
	if text, ok := item.(string); ok {
		return text, true
	}
	if object, ok := py.AsDict(item); ok {
		text, ok := object.Value("source").(string)
		return text, ok
	}
	return "", false
}

// WithGPUExtensions is the pi-gpu entry also loading extensions: added to its filter, in order, other options kept,
// the former per-kit extensions dropped. An entry without a filter already loads the package's extension.
func WithGPUExtensions(item any, extensions []string) any {
	object, ok := py.AsDict(item)
	if !ok {
		return item
	}
	current, ok := object.Value("extensions").([]any)
	if !ok {
		return item
	}
	var kept []any
	for _, path := range current {
		if !slices.ContainsFunc(FormerGPUExtensions, func(former string) bool { return py.Equal(path, former) }) {
			kept = append(kept, path)
		}
	}
	return object.Copy().Set("extensions", dedupe(append(kept, py.Strings(extensions)...)))
}

func dedupe(items []any) []any {
	out := []any{}
	for _, item := range items {
		if !slices.ContainsFunc(out, func(existing any) bool { return py.Equal(existing, item) }) {
			out = append(out, item)
		}
	}
	return out
}

// EnableGPUKit is settings with the pi-gpu extension enabled, as a kit's component installs it.
func EnableGPUKit(settings *py.Object, kit string) (*py.Object, error) {
	if !slices.Contains(GPUKits, kit) {
		return nil, fmt.Errorf("Unknown GPU kit provider %s", kit)
	}
	packages, ok := py.GetOr(settings, "packages", []any{}).([]any)
	if !ok {
		return nil, errors.New("Pi packages must be an array")
	}
	result := []any{}
	seen := false
	for _, item := range packages {
		if source, ok := SourceOf(item); ok && source == GPUPackage {
			if seen {
				continue
			}
			item, seen = WithGPUExtensions(item, []string{GPUExtension}), true
		}
		result = append(result, item)
	}
	if !seen {
		result = append(result, py.NewObject("source", GPUPackage, "extensions", []any{GPUExtension}))
	}
	return settings.Copy().Set("packages", result), nil
}

// PackageIdentity is an npm source without its version.
func PackageIdentity(source string) string {
	name, ok := strings.CutPrefix(source, "npm:")
	if !ok {
		return source
	}
	if index := strings.LastIndex(name, "@"); index > 0 {
		name = name[:index]
	}
	return "npm:" + name
}

func identityOf(item any) string {
	source, ok := SourceOf(item)
	if !ok {
		py.Raise("AttributeError", "'NoneType' object has no attribute 'startswith'")
	}
	return PackageIdentity(source)
}

// MergeSettings updates owned keys, preserving unrelated entries and package options.
func MergeSettings(current, baseline *py.Object) (*py.Object, error) {
	result := py.DeepCopy(current).(*py.Object)
	if _, ok := py.AsDict(py.GetOr(result, "modelThinkingLevels", py.NewObject())); !ok {
		return nil, errors.New("Pi modelThinkingLevels must be an object")
	}
	levels := result.SetDefault("modelThinkingLevels", py.NewObject()).(*py.Object)
	levels.Update(py.Dict(item(baseline, "modelThinkingLevels")))
	for _, field := range []string{"defaultProvider", "defaultModel", "defaultThinkingLevel", "showHardwareCursor"} {
		result.Set(field, item(baseline, field))
	}
	// Pi's own record that its one-time fullscreen Radius intro was shown.
	if baseline.Has("radiusIntroShown") {
		result.Set("radiusIntroShown", baseline.Value("radiusIntroShown"))
	}
	// Optional: a baseline without steeringMode leaves the installed choice alone.
	if baseline.Has("steeringMode") {
		result.Set("steeringMode", baseline.Value("steeringMode"))
	}
	// Optional: a baseline without a theme leaves the installed choice alone.
	if baseline.Has("theme") {
		result.Set("theme", baseline.Value("theme"))
	}
	enabled, err := harness.StringArray(py.GetOr(result, "enabledModels", []any{}), "Pi enabledModels")
	if err != nil {
		return nil, err
	}
	baselineModels, _ := py.StringList(item(baseline, "enabledModels"))
	result.Set("enabledModels", py.Strings(harness.UnionStrings(baselineModels, enabled)))
	localSkills, err := harness.StringArray(py.GetOr(result, "skills", []any{}), "Pi skills")
	if err != nil {
		return nil, err
	}
	managedSkills, _ := py.StringList(py.GetOr(baseline, "skills", []any{}))
	// Managed exclusions keep vendor-installed skills project-scoped; local entries stay.
	result.Set("skills", py.Strings(harness.UnionStrings(localSkills, managedSkills)))
	packages, ok := py.GetOr(result, "packages", []any{}).([]any)
	if !ok {
		return nil, errors.New("Pi packages must be an array")
	}
	baselinePackages := py.Iter(item(baseline, "packages"))
	replacements := map[string]any{}
	for _, entry := range baselinePackages {
		replacements[identityOf(entry)] = entry
	}
	updated := []any{}
	seen := map[string]bool{}
	for _, entry := range packages {
		source, ok := SourceOf(entry)
		if !ok {
			return nil, errors.New("Pi package entries need a string source")
		}
		replacement, found := replacements[PackageIdentity(source)]
		if found && py.Truthy(replacement) {
			identity := identityOf(replacement)
			if seen[identity] {
				continue
			}
			if source == GPUPackage {
				// the GPU kits' activation: the entry stays as the kits' components and the user left it
			} else if managed, isDict := py.AsDict(replacement); isDict {
				// Preserve package options except the explicitly managed resource filters.
				base := py.NewObject()
				if object, ok := py.AsDict(entry); ok {
					base = object
				}
				entry = base.Merged(managed)
			} else if _, isText := entry.(string); isText {
				entry = replacement
			} else {
				entry = entry.(*py.Object).Copy().Set("source", replacement)
			}
			seen[identity] = true
		}
		updated = append(updated, entry)
	}
	for _, entry := range baselinePackages {
		if !seen[identityOf(entry)] {
			updated = append(updated, entry)
		}
	}
	// A package that left the baseline is kept like a local one.
	result.Set("packages", updated)
	return result, nil
}

// item is baseline[key] (KeyError when absent, as Python's subscript).
func item(object *py.Object, key string) any {
	value, ok := object.Get(key)
	if !ok {
		py.Raise("KeyError", "%s", py.ReprString(key))
	}
	return value
}

// LoadSettings is a Pi JSON file (settings, models, web-search, auth) as an object ({} when absent).
func LoadSettings(path string) (*py.Object, error) {
	return hconfig.ReadJSON(path, "Pi settings", "an object")
}

// MergeModels seeds selected metadata without replacing credentials or local providers; a model the baseline dropped
// stays like any local one, and providers are never removed.
func MergeModels(current, baseline *py.Object) (*py.Object, error) {
	result := py.DeepCopy(current).(*py.Object)
	providers, ok := py.AsDict(result.SetDefault("providers", py.NewObject()))
	if !ok {
		return nil, errors.New("Pi model providers must be an object")
	}
	managedProviders := py.Dict(item(baseline, "providers"))
	for _, name := range managedProviders.Keys() {
		managed := py.Dict(managedProviders.Value(name))
		provider, isDict := py.AsDict(providers.SetDefault(name, py.NewObject()))
		if !isDict {
			return nil, fmt.Errorf("Invalid Pi model provider: %s", name)
		}
		if _, ok := py.GetOr(provider, "models", []any{}).([]any); !ok {
			return nil, fmt.Errorf("Invalid Pi model provider: %s", name)
		}
		for _, key := range managed.Keys() {
			if key != "models" {
				provider.SetDefault(key, managed.Value(key))
			}
		}
		existing := py.GetOr(provider, "models", []any{}).([]any)
		for _, model := range existing {
			object, isDict := py.AsDict(model)
			if _, isText := object.Value("id").(string); !isDict || !isText {
				return nil, fmt.Errorf("Invalid Pi model entries: %s", name)
			}
		}
		byID := py.NewObject()
		for _, model := range py.Iter(item(managed, "models")) {
			byID.Set(py.Text(py.Get(model, "id")), model)
		}
		merged := []any{}
		for _, model := range existing {
			object := model.(*py.Object)
			id := object.Value("id").(string)
			out := object.Copy()
			if managedModel, ok := byID.Get(id); ok {
				out.Update(py.Dict(managedModel))
				byID.Delete(id)
			}
			merged = append(merged, out)
		}
		for _, id := range byID.Keys() {
			merged = append(merged, byID.Value(id))
		}
		provider.Set("models", merged)
	}
	return result, nil
}

// MergeWebAccess applies managed pi-web-access defaults over a local web-search.json.
func MergeWebAccess(current, baseline *py.Object) *py.Object {
	result := py.NewObject()
	for _, key := range current.Keys() {
		if !slices.Contains(WebAccessConflicts, key) {
			result.Set(key, py.DeepCopy(current.Value(key)))
		}
	}
	// Tables merge key by key at every depth; any other managed value replaces the local one whole.
	_ = harness.DeepMerge(result, baseline, "")
	return result
}

// MergeAskUserQuestion: managed top-level keys (guidance) replace local ones whole; local keys stay.
func MergeAskUserQuestion(current, baseline *py.Object) *py.Object {
	return harness.MergeLeaves(current, baseline)
}
