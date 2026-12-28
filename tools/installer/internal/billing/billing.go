// Package billing holds the harness billing settings: the installer's prudent defaults and their machine-local
// overrides (issue #160; the Python's billing_config.py).
//
// Claude Code and Antigravity read ~/.config/loomatic/billing.local.toml (Local), one table per harness ([claude],
// [antigravity]), read only by the installer's mergers. Only the leaves of their tables are taken; any other key or
// value is refused before anything is written (fail closed). A credential variable is never a value here:
// [claude.env] only says whether the installer blanks it (true) or leaves it to the environment (false). Codex keeps
// its own ~/.codex/config.local.toml: the leaves of CodexLeaves it changes are reported as overridden billing
// defaults, and a value re-enabling native subagents or memories is reported as not applied.
package billing

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/whirmill/loomatic/tools/installer/internal/harness"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

const (
	Local = ".config/loomatic/billing.local.toml"
	Shown = "~/" + Local
)

var (
	ClaudeEfforts = []string{"low", "medium", "high", "xhigh", "max"}
	ClaudeLogins  = []string{"claudeai", "console"}
	// ClaudeCredentialEnv are the variables the Claude baseline blanks, so a shell's API key or provider switch never
	// bills a session.
	ClaudeCredentialEnv = []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL",
		"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY"}
)

// Check is one leaf's check and the values it names.
type Check struct {
	OK  func(any) bool
	Doc string
}

func oneOf(choices []string) Check {
	var quoted []string
	for _, choice := range choices {
		quoted = append(quoted, py.ReprString(choice))
	}
	return Check{func(value any) bool {
		text, ok := value.(string)
		return ok && slices.Contains(choices, text)
	}, strings.Join(quoted, " or ")}
}

var boolean = Check{func(value any) bool { _, ok := value.(bool); return ok }, "true or false"}

var models = Check{func(value any) bool {
	if _, ok := value.(string); ok {
		return true
	}
	_, ok := value.([]any)
	_, all := py.StringList(value)
	return ok && all
}, "a model name or a list of them"}

// Leaf is a billing leaf an override may set.
type Leaf struct {
	Key   string
	Check Check
}

// ClaudeLeaves and AntigravityLeaves are the billing leaves an override may set, per harness.
var (
	ClaudeLeaves = []Leaf{{"maxEffortLevel", oneOf(ClaudeEfforts)}, {"fastMode", boolean},
		{"forceLoginMethod", oneOf(ClaudeLogins)}, {"fallbackModel", models}}
	AntigravityLeaves = []Leaf{{"useG1Credits", boolean}}
)

// Harnesses are the harnesses with a billing table (the registry's billing flag), in its order.
func Harnesses() []string {
	var out []string
	for _, h := range harness.Harnesses {
		if h.Billing {
			out = append(out, h.Key)
		}
	}
	return out
}

func leaves(key string) []Leaf {
	if key == "claude" {
		return ClaudeLeaves
	}
	return AntigravityLeaves
}

// CodexLeaves are Codex's billing leaves in its baseline config.toml.
var CodexLeaves = []string{"forced_login_method", "model_provider", "service_tier", "model_reasoning_effort",
	"plan_mode_reasoning_effort"}

// RootOnly is a root-only or Engram setting Codex's render reapplies last: (path, the value that wins). Drop removes
// the setting instead of writing Value (a deprecated key whose mere presence Codex warns about, and another row covers):
// an overlay still cannot apply any other value, and the notes report it with Reason, the row that covers it.
type RootOnly struct {
	Path   []string
	Value  any
	Drop   bool
	Reason string
}

// agentsOff is the Drop rows' reason for the deprecated multi-agent keys.
const agentsOff = "agents.enabled = False turns native agents off"

// CodexRootOnly is the one table of root-only and Engram settings. Codex 0.180.0 (#626): [agents].enabled = false turns
// every multi-agent version off, V1's fallback and a model's selected version included, unless
// [features].multi_agent_v2 is on (kept off here); [features].multi_agent, deprecated, only controls the V1 fallback
// and warns at every start when set, so the render drops it, and its legacy alias collab (codex-rs/features legacy.rs).
var CodexRootOnly = []RootOnly{{Path: []string{"agents", "enabled"}, Value: false},
	{Path: []string{"features", "multi_agent"}, Value: false, Drop: true, Reason: agentsOff},
	{Path: []string{"features", "collab"}, Value: false, Drop: true, Reason: agentsOff},
	{Path: []string{"features", "multi_agent_v2"}, Value: false}, {Path: []string{"features", "memories"}, Value: false},
	{Path: []string{"memories", "generate_memories"}, Value: false},
	{Path: []string{"memories", "use_memories"}, Value: false}}

// Overrides are the checked overrides per harness, in the file's harness order.
type Overrides map[string]*py.Object

// LoadOverrides is the checked billing overrides of home's Local, per harness (none without the file). An error for
// an unreadable file, an unknown table, a non-billing key or a bad value, naming the key, never a value.
func LoadOverrides(home string) (Overrides, error) {
	path := filepath.Join(home, Local)
	if _, err := os.Lstat(path); err != nil {
		return Overrides{}, nil
	}
	data, err := os.ReadFile(path)
	kind := ""
	switch {
	case err != nil:
		kind = osErrorName(err)
	case !utf8.Valid(data):
		kind = "UnicodeDecodeError"
	}
	if kind != "" {
		return nil, fmt.Errorf("%s: unreadable billing overrides (%s); nothing written", Shown, kind)
	}
	text := strings.ReplaceAll(strings.ReplaceAll(string(data), "\r\n", "\n"), "\r", "\n")
	return ParseOverrides(text)
}

// osErrorName is the Python exception class an OSError would have been.
func osErrorName(err error) string {
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "FileNotFoundError"
	case errors.Is(err, os.ErrPermission):
		return "PermissionError"
	}
	var pathError *os.PathError
	if errors.As(err, &pathError) && strings.Contains(pathError.Err.Error(), "is a directory") {
		return "IsADirectoryError"
	}
	return "OSError"
}

// ParseOverrides is Local's text, checked as LoadOverrides says (the overlay checks a source with it too).
func ParseOverrides(text string) (Overrides, error) {
	data, err := py.LoadsTOML(text)
	if err != nil {
		return nil, fmt.Errorf("%s: unreadable billing overrides (TOMLDecodeError); nothing written", Shown)
	}
	known := Harnesses()
	var unknown []string
	for _, key := range data.Keys() {
		if !slices.Contains(known, key) {
			unknown = append(unknown, key)
		}
	}
	sort.Strings(unknown)
	if len(unknown) > 0 {
		return nil, fmt.Errorf("%s: unknown table(s) %s (one table per harness: %s; Codex keeps "+
			"~/.codex/config.local.toml); nothing written", Shown, strings.Join(unknown, ", "), strings.Join(known, ", "))
	}
	overrides := Overrides{}
	for _, key := range known {
		value, ok := data.Get(key)
		if !ok || value == nil {
			continue
		}
		table, ok := py.AsDict(value)
		if !ok {
			return nil, fmt.Errorf("%s: %s must be a table, [%s]; nothing written", Shown, key, key)
		}
		var allowed []string
		for _, leaf := range leaves(key) {
			allowed = append(allowed, leaf.Key)
		}
		if key == "claude" {
			allowed = append(allowed, "env")
		}
		for _, name := range table.Keys() {
			if !slices.Contains(allowed, name) {
				return nil, fmt.Errorf("%s: [%s] %s is no billing setting, refused (billing settings: %s); nothing "+
					"written", Shown, key, name, strings.Join(allowed, ", "))
			}
			if name == "env" {
				if err := checkClaudeEnv(table.Value(name)); err != nil {
					return nil, err
				}
				continue
			}
			for _, leaf := range leaves(key) {
				if leaf.Key == name && !leaf.Check.OK(table.Value(name)) {
					return nil, fmt.Errorf("%s: [%s] %s must be %s; nothing written", Shown, key, name, leaf.Check.Doc)
				}
			}
		}
		overrides[key] = table.Copy()
	}
	return overrides, nil
}

func checkClaudeEnv(value any) error {
	table, ok := py.AsDict(value)
	if !ok {
		return fmt.Errorf("%s: [claude.env] must be a table; nothing written", Shown)
	}
	for _, name := range table.Keys() {
		if !slices.Contains(ClaudeCredentialEnv, name) {
			return fmt.Errorf("%s: [claude.env] %s is no billing setting, refused (the blanked variables: %s); "+
				"nothing written", Shown, name, strings.Join(ClaudeCredentialEnv, ", "))
		}
		if _, ok := table.Value(name).(bool); !ok {
			// A credential never goes in an overlay: only whether the installer blanks the variable.
			return fmt.Errorf("%s: [claude.env] %s must be true (blanked) or false (left to the environment), never "+
				"a value; nothing written", Shown, name)
		}
	}
	return nil
}

// ApplyClaude sets the Claude override's leaves over the merged settings, in place: a leaf replaces the
// baseline's, an env variable set false is no longer blanked (removed while it holds the blank the baseline wrote).
func ApplyClaude(result, override *py.Object) {
	for _, key := range override.Keys() {
		value := override.Value(key)
		if key == "env" {
			env, isDict := py.AsDict(result.Value("env"))
			table := value.(*py.Object)
			for _, name := range table.Keys() {
				if table.Value(name) == false && isDict && py.Equal(env.Value(name), "") {
					env.Delete(name)
				}
			}
			continue
		}
		result.Set(key, value)
	}
}

// ApplyAntigravity is result.update(override).
func ApplyAntigravity(result, override *py.Object) { result.Update(override) }

func leaf(data *py.Object, path []string) (bool, any) {
	var node any = data
	for _, part := range path {
		object, ok := py.AsDict(node)
		if !ok || !object.Has(part) {
			return false, nil
		}
		node = object.Value(part)
	}
	return true, node
}

// CodexNotes is what ~/.codex/config.local.toml changes of the billing defaults (overridden) and of root-only (not
// applied).
func CodexNotes(baseline, overlay *py.Object) []string {
	if overlay == nil || overlay.Len() == 0 {
		return nil
	}
	var notes []string
	for _, key := range CodexLeaves {
		if overlay.Has(key) && (!baseline.Has(key) || !py.Equal(overlay.Value(key), baseline.Value(key))) {
			fallback := "Codex's own"
			if baseline.Has(key) {
				fallback = py.Repr(baseline.Value(key))
			}
			notes = append(notes, fmt.Sprintf("billing: Codex %s = %s overrides the default %s "+
				"(~/.codex/config.local.toml)", key, py.Repr(overlay.Value(key)), fallback))
		}
	}
	for _, entry := range CodexRootOnly {
		present, wanted := leaf(overlay, entry.Path)
		if present && !py.Equal(wanted, entry.Value) {
			kept := "keep it " + py.Repr(entry.Value)
			if entry.Drop {
				kept = "keep it unset"
				if entry.Reason != "" {
					kept += " (" + entry.Reason + ")"
				}
			}
			notes = append(notes, fmt.Sprintf("billing: Codex %s = %s in ~/.codex/config.local.toml is not applied: "+
				"root-only orchestration and Engram %s", strings.Join(entry.Path, "."), py.Repr(wanted), kept))
		}
	}
	return notes
}

// HarnessNotes is the billing defaults of a harness ("claude", "antigravity") that Local overrides.
func HarnessNotes(home, key string, baseline *py.Object) ([]string, error) {
	overrides, err := LoadOverrides(home)
	if err != nil {
		return nil, err
	}
	h, _ := harness.ByKey(key)
	var notes []string
	override := overrides[key]
	for _, name := range override.Keys() {
		value := override.Value(name)
		if name == "env" {
			table := value.(*py.Object)
			for _, variable := range table.Keys() {
				if table.Value(variable) == false {
					notes = append(notes, fmt.Sprintf("billing: %s env.%s is left to the environment, not blanked (%s)",
						h.Label, variable, Shown))
				}
			}
		} else if !py.Equal(baseline.Value(name), value) {
			notes = append(notes, fmt.Sprintf("billing: %s %s = %s overrides the default %s (%s)", h.Label, name,
				py.Repr(value), py.Repr(baseline.Value(name)), Shown))
		}
	}
	return notes, nil
}
