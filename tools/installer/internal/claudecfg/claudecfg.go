// Package claudecfg is the exact Claude Code source whitelist and the non-destructive native settings plan (the
// Python's claude_config.py). The settings merge also owns the root notifier's hook groups and the background-launch
// guard's `^Bash$` PreToolUse group (`loomux --as=bg-guard`). A key, rule or hook group the baseline no longer manages
// stays until the user removes it (docs/cleanup.md).
package claudecfg

import (
	"errors"
	"path/filepath"
	"slices"

	"github.com/whirmill/loomatic/tools/installer/internal/billing"
	"github.com/whirmill/loomatic/tools/installer/internal/harness"
	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
	"github.com/whirmill/loomatic/tools/installer/internal/paths"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/skills"
)

// Theme is the managed custom theme, Merino Dark (Rex's dark theme), which the settings baseline selects
// ("theme": "custom:merino-dark"); Claude Code reads ~/.claude/themes/<slug>.json.
const Theme = ".claude/themes/merino-dark.json"

// SourceFiles is the managed files; optional: the enabled optional skills (nil: the ones this home has installed).
func SourceFiles(repo, home string, optional *skills.Optional) ([]hconfig.Pair, error) {
	pairs, err := hconfig.HarnessFiles(repo, home, harness.Claude, optional, nil)
	if err != nil {
		return nil, err
	}
	return append(pairs, hconfig.Pair{Source: filepath.Join(repo, "dotfiles/claude", Theme), Target: filepath.Join(home, Theme)}), nil
}

// Paths is the managed targets and the settings file.
func Paths(repo, home string) ([]string, error) {
	pairs, err := SourceFiles(repo, home, nil)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, pair := range pairs {
		out = append(out, pair.Target)
	}
	return append(out, filepath.Join(home, harness.Claude.Settings)), nil
}

// Root-only orchestration and Engram: the baseline's values reasserted after a billing override.
const RootOnlyDeny = "Agent"

var RootOnlyLeaves = []string{"autoMemoryEnabled"}

// MergeSettings owns baseline leaves only and preserves unrelated permissions, hooks and plugins; then the machine's
// billing override over the baseline, and last the baseline's root-only values again, which no override changes.
func MergeSettings(current, baseline, override *py.Object) (*py.Object, error) {
	if py.Truthy(current.Value("apiKeyHelper")) {
		return nil, errors.New("Preserving local Claude apiKeyHelper; remove it manually before subscription setup")
	}
	result := py.DeepCopy(current).(*py.Object)
	currentPermissions := py.GetOr(current, "permissions", py.NewObject())
	baselinePermissions := py.GetOr(baseline, "permissions", py.NewObject())
	unions := map[string][]string{}
	var fields []string
	for _, field := range []string{"allow", "deny"} {
		var previous any = []any{}
		if object, ok := py.AsDict(currentPermissions); ok {
			previous = py.GetOr(object, field, []any{})
		}
		rules, err := harness.StringArray(previous, "Claude permissions."+field)
		if err != nil {
			return nil, err
		}
		var managed any
		if object, ok := py.AsDict(baselinePermissions); ok {
			managed = object.Value(field)
		}
		if managed == nil {
			continue
		}
		managedRules, err := harness.StringArray(managed, "Managed Claude permissions."+field)
		if err != nil {
			return nil, err
		}
		unions[field] = harness.UnionStrings(rules, managedRules)
		fields = append(fields, field)
	}
	if err := harness.DeepMerge(result, baseline, "Claude"); err != nil {
		return nil, err
	}
	for _, field := range fields {
		result.Value("permissions").(*py.Object).Set(field, py.Strings(unions[field]))
	}
	if override != nil && override.Len() > 0 {
		billing.ApplyClaude(result, override)
	}
	for _, key := range RootOnlyLeaves {
		if baseline.Has(key) {
			result.Set(key, py.DeepCopy(baseline.Value(key)))
		}
	}
	if slices.Contains(unions["deny"], RootOnlyDeny) {
		permissions := result.Value("permissions").(*py.Object)
		deny := permissions.Value("deny").([]any)
		if !slices.ContainsFunc(deny, func(item any) bool { return py.Equal(item, RootOnlyDeny) }) {
			permissions.Set("deny", append(deny, RootOnlyDeny))
		}
	}
	env := py.Dict(py.GetOr(result, "env", py.NewObject()))
	for _, key := range env.Keys() {
		if _, ok := env.Value(key).(string); !ok {
			return nil, errors.New("Claude env values must be strings")
		}
	}
	return result, nil
}

// BillingNotes is the Claude billing defaults this home's billing override changes (install log, doctor).
func BillingNotes(repo, home string) ([]string, error) {
	baseline, err := hconfig.ReadSettings(filepath.Join(repo, harness.Claude.SettingsSource))
	if err != nil {
		return nil, err
	}
	return billing.HarnessNotes(home, "claude", baseline)
}

// Plan is the pending writes of the Claude component.
func Plan(repo, home string, optional *skills.Optional, environ paths.Environ) ([]hconfig.Write, error) {
	if configured, ok := lookup(environ, "CLAUDE_CONFIG_DIR"); ok && configured != "" &&
		skills.Resolve(expandUser(configured)) != skills.Resolve(filepath.Join(home, ".claude")) {
		return nil, errors.New("CLAUDE_CONFIG_DIR differs from --home/.claude; select the intended home or unset it " +
			"before sync")
	}
	pairs, err := SourceFiles(repo, home, optional)
	if err != nil {
		return nil, err
	}
	settings := filepath.Join(home, harness.Claude.Settings)
	// Validate every destination and all settings before the first write.
	for _, pair := range pairs {
		if err := hconfig.SafeTarget(pair.Target, home, "", ""); err != nil {
			return nil, err
		}
	}
	if err := hconfig.SafeTarget(settings, home, "", ""); err != nil {
		return nil, err
	}
	current, err := hconfig.ReadSettings(settings)
	if err != nil {
		return nil, err
	}
	baseline, err := hconfig.ReadSettings(filepath.Join(repo, harness.Claude.SettingsSource))
	if err != nil {
		return nil, err
	}
	overrides, err := billing.LoadOverrides(home)
	if err != nil {
		return nil, err
	}
	merged, err := MergeSettings(current, baseline, overrides["claude"])
	if err != nil {
		return nil, err
	}
	loomux, err := hconfig.LoomuxHooks(home)
	if err != nil {
		return nil, err
	}
	// Every earlier sync's form of the notifier and the guard goes (replaced, never doubled), in one call: a second
	// call would drop the first one's loomux hook (DropHookMatching keeps only the commands it is given).
	merged, err = hconfig.WithHooks(merged, loomux, "Claude", home, []string{filepath.Join(home, hconfig.Notifier), filepath.Join(home, hconfig.Loomux)},
		"~/"+harness.Claude.Hooks+" hooks")
	if err != nil {
		return nil, err
	}
	desired, err := hconfig.HarnessFileWrites(repo, home, harness.Claude, pairs)
	if err != nil {
		return nil, err
	}
	write, err := hconfig.JSONWrite(settings, current, merged, 0o600)
	if err != nil {
		return nil, err
	}
	return hconfig.Pending(append(desired, write)), nil
}

func lookup(environ paths.Environ, key string) (string, bool) {
	if environ == nil {
		environ = paths.OSEnviron
	}
	return environ(key)
}

// expandUser is Path.expanduser for ~ and ~/...
func expandUser(path string) string { return paths.ExpandUser(path) }
