// Package antigravitycfg is the Antigravity CLI (agy) root harness: exact source whitelist, settings leaves and hook
// groups (the Python's antigravity_config.py). settings.json gets only the baseline's top-level leaves; hooks.json
// gets six named groups this component owns (loomatic-*); Rex's rex skill stub is copied into the skills only while
// Rex has set itself up in this home. Every other key and group is kept.
package antigravitycfg

import (
	"errors"
	"path/filepath"

	"github.com/whirmill/loomatic/tools/installer/internal/billing"
	"github.com/whirmill/loomatic/tools/installer/internal/engramcfg"
	"github.com/whirmill/loomatic/tools/installer/internal/harness"
	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/rexagents"
	"github.com/whirmill/loomatic/tools/installer/internal/skills"
)

const (
	EngramGroup   = "loomatic-engram"
	RootOnlyGroup = "loomatic-root-only"
	NotifyGroup   = "loomatic-root-notify"
	SessionGroup  = "loomatic-lane-session"
	// LaneGuardGroup is the lane guard (#478): PreToolUse on run_command, judged by loomux in a lane only.
	LaneGuardGroup = "loomatic-lane-guard"
	// StopGuardGroup is the turn-end guard (#557): Stop, judged by loomux in a root or a coordinator lane only.
	StopGuardGroup = "loomatic-stop-guard"
	CommandTools   = "^run_command$"
	QuestionTools  = "ask_question"
	// SubagentTools are native subagents, the native swarm and native workflows, by tool name as agy 1.5.28 names
	// them (unchanged in 1.6.1), grouped and anchored.
	SubagentTools = "^(invoke_subagent|define_subagent|manage_subagents|send_message|" +
		"swarm|post_message|read_board|swarm_wait|run_workflow)$"
	Deny = `{"decision":"deny","reason":"Root-only harness: no native subagents. Delegate to a separate ` +
		`root session through Rex or Herdr (orchestration skill)."}`
)

var (
	SettingsSource = harness.Antigravity.SettingsSource
	Settings       = harness.Antigravity.Settings
	Hooks          = harness.Antigravity.Hooks
	// ExtraSkills are skills whose canonical source lives with their own component.
	ExtraSkills = []hconfig.Extra{{Source: engramcfg.SkillSource, Name: "engram-memory"}}
)

// SourceFiles is the managed files; optional: the enabled optional skills (nil: the ones this home has installed).
func SourceFiles(repo, home string, optional *skills.Optional) ([]hconfig.Pair, error) {
	return hconfig.HarnessFiles(repo, home, harness.Antigravity, optional, ExtraSkills)
}

// Paths is every target.
func Paths(repo, home string) ([]string, error) {
	pairs, err := SourceFiles(repo, home, nil)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, pair := range pairs {
		out = append(out, pair.Target)
	}
	return append(out, filepath.Join(home, rexagents.AntigravityStub), filepath.Join(home, Settings),
		filepath.Join(home, Hooks)), nil
}

// MergeSettings owns the baseline's top-level leaves only; the machine's billing override wins over the baseline.
func MergeSettings(current, baseline, override *py.Object) (*py.Object, error) {
	for _, key := range baseline.Keys() {
		switch baseline.Value(key).(type) {
		case *py.Object, []any:
			return nil, errors.New("Antigravity settings baseline must hold top-level leaves only")
		}
	}
	result := harness.MergeLeaves(current, baseline)
	if override != nil && override.Len() > 0 {
		billing.ApplyAntigravity(result, override)
	}
	return result, nil
}

// BillingNotes is the Antigravity billing defaults this home's billing override changes.
func BillingNotes(repo, home string) ([]string, error) {
	baseline, err := hconfig.ReadJSON(filepath.Join(repo, SettingsSource), "Antigravity settings baseline", "")
	if err != nil {
		return nil, err
	}
	return billing.HarnessNotes(home, "antigravity", baseline)
}

func command(text string, timeout int64) *py.Object {
	return py.NewObject("type", "command", "command", text, "timeout", timeout)
}

// ManagedHooks is the named hook groups this component owns, in Antigravity's hooks.json shape. Its Engram group runs
// `loomem hook antigravity`.
func ManagedHooks(home string) (*py.Object, error) {
	engram, err := engramcfg.HookCommand(home, "antigravity")
	if err != nil {
		return nil, err
	}
	notify, err := hconfig.NotifyCommand(home, "agy")
	if err != nil {
		return nil, err
	}
	session, err := hconfig.LaneSessionCommand(home, "agy")
	if err != nil {
		return nil, err
	}
	guard, err := hconfig.LaneGuardCommand(home, "agy")
	if err != nil {
		return nil, err
	}
	stop, err := hconfig.AgyStopGuardCommand(home)
	if err != nil {
		return nil, err
	}
	return py.NewObject(
		EngramGroup, py.NewObject("SessionStart", []any{command(engram, 30)}),
		RootOnlyGroup, py.NewObject("PreToolUse", []any{py.NewObject("matcher", SubagentTools, "hooks",
			[]any{command("printf '%s\\n' "+shlexQuote(Deny), 5)})}),
		NotifyGroup, py.NewObject("PreToolUse", []any{py.NewObject("matcher", QuestionTools, "hooks",
			[]any{command(notify, 10)})}),
		SessionGroup, py.NewObject("PreInvocation", []any{command(session, 10)}),
		LaneGuardGroup, py.NewObject("PreToolUse", []any{py.NewObject("matcher", CommandTools, "hooks",
			[]any{command(guard, 10)})}),
		StopGuardGroup, py.NewObject("Stop", []any{command(stop, 10)}),
	), nil
}

// shlexQuote is Python's shlex.quote.
func shlexQuote(text string) string { return hconfig.ShlexQuote(text) }

// MergeHooks is current with the managed groups set over it (an Engram group running the former Python hook included:
// replaced, #311 cutover).
func MergeHooks(current *py.Object, home string) (*py.Object, error) {
	managed, err := ManagedHooks(home)
	if err != nil {
		return nil, err
	}
	return py.DeepCopy(current).(*py.Object).Update(managed), nil
}

// Plan is the pending writes; preflight checks every target and both JSON files, and writes nothing.
func Plan(repo, home string, preflight bool, optional *skills.Optional) ([]hconfig.Write, error) {
	pairs, err := SourceFiles(repo, home, optional)
	if err != nil {
		return nil, err
	}
	settings, hooks := filepath.Join(home, Settings), filepath.Join(home, Hooks)
	stub := rexagents.AntigravityStubWrite(home)
	var targets []string
	for _, pair := range pairs {
		targets = append(targets, pair.Target)
	}
	if stub != nil {
		targets = append(targets, stub.Path)
	}
	for _, target := range append(targets, settings, hooks) {
		if err := hconfig.SafeTarget(target, home, "Antigravity", ""); err != nil {
			return nil, err
		}
	}
	currentSettings, err := hconfig.ReadJSON(settings, "Antigravity settings.json", "")
	if err != nil {
		return nil, err
	}
	baseline, err := hconfig.ReadJSON(filepath.Join(repo, SettingsSource), "Antigravity settings baseline", "")
	if err != nil {
		return nil, err
	}
	overrides, err := billing.LoadOverrides(home)
	if err != nil {
		return nil, err
	}
	mergedSettings, err := MergeSettings(currentSettings, baseline, overrides["antigravity"])
	if err != nil {
		return nil, err
	}
	currentHooks, err := hconfig.ReadJSON(hooks, "Antigravity hooks.json", "")
	if err != nil {
		return nil, err
	}
	mergedHooks, err := MergeHooks(currentHooks, home)
	if err != nil {
		return nil, err
	}
	if preflight {
		return nil, nil
	}
	desired, err := hconfig.HarnessFileWrites(repo, home, harness.Antigravity, pairs)
	if err != nil {
		return nil, err
	}
	if stub != nil {
		desired = append(desired, *stub)
	}
	for _, entry := range []struct {
		path            string
		current, merged *py.Object
	}{{settings, currentSettings, mergedSettings}, {hooks, currentHooks, mergedHooks}} {
		write, err := hconfig.JSONWrite(entry.path, entry.current, entry.merged, 0o600)
		if err != nil {
			return nil, err
		}
		desired = append(desired, write)
	}
	return hconfig.Pending(desired), nil
}
