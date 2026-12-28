// Package claudecfg is the exact Claude Code source whitelist and the non-destructive native settings plan (the
// Python's claude_config.py). The settings merge also owns the root notifier's hook groups, the background-launch
// guard's `^Bash$` PreToolUse group (`loomux --as=bg-guard`) and the asyncRewake groups of `lane rewake` (Stop,
// SessionStart, PostToolUse), or below RewakeFloor the turn-end guard's Stop group (`lane stop-guard`), and the status
// line helper's statusLine (WithStatusLine, #542). A key, rule or hook group the baseline no longer manages stays until
// the user removes it (docs/cleanup.md).
package claudecfg

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/whirmill/loomatic/tools/installer/internal/billing"
	"github.com/whirmill/loomatic/tools/installer/internal/harness"
	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
	"github.com/whirmill/loomatic/tools/installer/internal/paths"
	"github.com/whirmill/loomatic/tools/installer/internal/pkglists"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/skills"
)

// SourceFiles is the managed files; optional: the enabled optional skills (nil: the ones this home has installed).
// The settings baseline selects Claude Code's own dark theme ("theme": "dark"), so no theme file is synced.
func SourceFiles(repo, home string, optional *skills.Optional) ([]hconfig.Pair, error) {
	return hconfig.HarnessFiles(repo, home, harness.Claude, optional, nil)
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

// Plan is the pending writes of the Claude component; p: whether it may run the installed programs it asks (Rewakes);
// announce: whether it writes them (an install's apply step, not its preflight, a check or a dry run), so that it says
// what it did to the user's own status line (WithStatusLine).
func Plan(repo, home string, optional *skills.Optional, environ paths.Environ, p Probe, announce bool) ([]hconfig.Write,
	error) {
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
	held, err := hconfig.HoldsRewake(current, home)
	if err != nil {
		return nil, err
	}
	rewake, err := Rewakes(repo, home, environ, p, held)
	if err != nil {
		return nil, err
	}
	loomux, err := hconfig.LoomuxHooks(home, rewake)
	if err != nil {
		return nil, err
	}
	// Every earlier sync's form of the notifier and the guards goes (replaced, never doubled), in one call: a second
	// call would drop the first one's loomux hook (DropHookMatching keeps only the commands it is given).
	merged, err = hconfig.WithHooks(merged, loomux, "Claude", home, []string{filepath.Join(home, hconfig.Notifier), filepath.Join(home, hconfig.Loomux)},
		"~/"+harness.Claude.Hooks+" hooks")
	if err != nil {
		return nil, err
	}
	var note func(string) // a check or a dry run writes nothing: it says nothing it did
	if announce {
		note = hconfig.ReportNote
	}
	if merged, err = WithStatusLine(merged, home, nil, note); err != nil {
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

// RewakeFloor is the oldest Claude Code that gets the asyncRewake hooks: the one their waits were tried on (#588).
const RewakeFloor = "2.1.358"

// miseKey is Claude Code's key in installer/mise.toml.
const miseKey = "aqua:anthropics/claude-code"

// versionPart is a version that is a directory or file name of an install's path (mise's, the native installer's);
// versionSaid what `claude --version` begins with.
var (
	versionPart = regexp.MustCompile(`/([0-9]+\.[0-9]+\.[0-9]+)(?:/|$)`)
	versionSaid = regexp.MustCompile(`^\s*([0-9]+\.[0-9]+\.[0-9]+)(?:\s|$)`)
)

// probeTimeout bounds each program that the plan asks something of.
const probeTimeout = 5 * time.Second

// Probe is how a plan settles what only an installed program can answer: whether the claude on PATH and home's loomux are
// new enough for the rewake hooks.
type Probe int

const (
	// ProbeNever: a home that is not the account's own, whose programs are not run, and which the caller's PATH says
	// nothing of. The answer is no.
	ProbeNever Probe = iota
	// ProbeHeld: nothing is written (a check, a dry run), so nothing is run: the answer is what the settings hold now.
	ProbeHeld
	// ProbeRun: a sync of the account's own home runs them.
	ProbeRun
)

func (p Probe) settle(held bool, ask func() bool) bool {
	switch p {
	case ProbeHeld:
		return held
	case ProbeRun:
		return ask()
	}
	return false
}

// Rewakes is whether home gets the rewake hooks in place of the turn-end guard: both its Claude Code and its loomux have
// what they need. held: its settings hold them now.
func Rewakes(repo, home string, environ paths.Environ, p Probe, held bool) (bool, error) {
	claude, err := claudeRewakes(repo, home, environ, p, held)
	return claude && loomuxRewakes(home, p, held), err
}

// claudeRewakes is whether home's Claude Code is RewakeFloor or newer: the version ~/.local/bin/claude leads to (a
// configuration-only sync leaves an older one in place), false when its path names none. Without that link the checkout's
// pin is what an explicit install would bring, not what runs: the claude on environ's PATH must say that version too, and
// where there is none, or it does not say, the answer is false.
func claudeRewakes(repo, home string, environ paths.Environ, p Probe, held bool) (bool, error) {
	link := filepath.Join(home, ".local/bin/claude")
	if _, err := os.Lstat(link); err == nil {
		target, err := filepath.EvalSymlinks(link)
		if err != nil {
			return false, nil // it runs nothing
		}
		found := versionPart.FindAllStringSubmatch(target, -1)
		return len(found) > 0 && atLeast(found[len(found)-1][1], RewakeFloor), nil
	}
	pinned, err := pkglists.MisePin(repo, miseKey)
	if err != nil || !atLeast(pinned, RewakeFloor) {
		return false, err
	}
	path, _ := lookup(environ, "PATH")
	claude := hconfig.LookPath("claude", path)
	return claude != "" && p.settle(held, func() bool {
		said, err := probe(home, path, claude, "--version")
		found := versionSaid.FindStringSubmatch(said)
		return err == nil && found != nil && atLeast(found[1], RewakeFloor)
	}), nil
}

// loomuxRewakes is whether home's loomux runs the hooks' command: outside Rex and Herdr it says nothing and exits 0. An
// older one (its build skipped or not selected) ends it with a usage error, the exit 2 that wakes a session, at every turn
// end. Without a loomux the hooks do nothing, until a sync builds this checkout's.
func loomuxRewakes(home string, p Probe, held bool) bool {
	loomux := filepath.Join(home, hconfig.Loomux)
	if _, err := os.Stat(loomux); err != nil {
		return true
	}
	return p.settle(held, func() bool {
		_, err := probe(home, "/usr/bin:/bin", loomux, strings.Fields(hconfig.RewakeArgs)...)
		return err == nil
	})
}

// quiet is what keeps a claude that is only asked its version from updating itself or calling anyone.
var quiet = []string{"DISABLE_AUTOUPDATER=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "DISABLE_TELEMETRY=1",
	"DISABLE_ERROR_REPORTING=1"}

// probe is program's stdout, run for at most probeTimeout with no input and only home, path and quiet in its environment.
func probe(home, path, program string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	command := exec.CommandContext(ctx, program, args...)
	command.Env = append([]string{"HOME=" + home, "PATH=" + path}, quiet...)
	command.WaitDelay = time.Second // a child that holds its output
	out, err := command.Output()
	return string(out), err
}

// atLeast is whether version, three numbers, is floor or newer; false for any other text.
func atLeast(version, floor string) bool {
	numbers := func(text string) []int {
		var out []int
		for _, part := range strings.Split(text, ".") {
			number, err := strconv.Atoi(part)
			if err != nil {
				return nil
			}
			out = append(out, number)
		}
		return out
	}
	found := numbers(version)
	return len(found) == 3 && slices.Compare(found, numbers(floor)) >= 0
}

func lookup(environ paths.Environ, key string) (string, bool) {
	if environ == nil {
		environ = paths.OSEnviron
	}
	return environ(key)
}

// expandUser is Path.expanduser for ~ and ~/...
func expandUser(path string) string { return paths.ExpandUser(path) }

// WithStatusLine is settings with the managed status line helper (#542, hconfig.StatusLineCommand), which records a lane's
// rate-limit windows for its quota markers. warn (nil: hconfig.ReportEditedHook) says why it left a status line alone;
// note (nil: nothing, as for a check or a dry run, which write nothing) says what it did to the user's own.
//   - No statusLine: the managed one, which prints the rate-limit usage (`5h 42% · 7d 18%`).
//   - The standalone helper or a chain a sync wrote, in any listed form or home (hconfig.ManagedStatusLine,
//     SplitChainedStatusLine): written again in the current form, the user's command taken back from the chain as they
//     left it; an emptied chain becomes the standalone helper (an empty brace group is a syntax error).
//   - A user's own command status line: chained after the helper (hconfig.ChainedStatusLine), its command kept as
//     written, its other keys (padding, refreshInterval) untouched, its input, output and exit status unchanged; a
//     command the chain would break (hconfig.ChainableStatusLine) is left as it is (taken back out of a chain it was
//     in), and reported.
//   - Any other statusLine (not a command one, or one naming the helper in a form no sync wrote): left exactly as it is,
//     and reported.
func WithStatusLine(settings *py.Object, home string, warn, note func(string)) (*py.Object, error) {
	if warn == nil {
		warn = hconfig.ReportEditedHook
	}
	if note == nil {
		note = func(string) {}
	}
	alone, err := hconfig.StatusLineCommand(home)
	if err != nil {
		return nil, err
	}
	prefix, suffix, err := hconfig.ChainedStatusLine(home)
	if err != nil {
		return nil, err
	}
	result := py.DeepCopy(settings).(*py.Object)
	if !result.Has("statusLine") {
		return result.Set("statusLine", py.NewObject("type", "command", "command", alone)), nil
	}
	current, ok := py.AsDict(result.Value("statusLine"))
	command, isText := py.Get(current, "command").(string)
	leftAlone := "Claude statusLine: %s; left as it is, so lane quota markers read Claude's limits from its messages " +
		"only (docs/claude-code.md, status line)"
	set := func(command string) (*py.Object, error) {
		return result.Set("statusLine", current.Copy().Set("command", command)), nil
	}
	if !ok || !py.Equal(current.Value("type"), "command") || !isText || strings.TrimSpace(command) == "" {
		warn(fmt.Sprintf(leftAlone, "not a command status line"))
		return result, nil
	}
	if hconfig.ManagedStatusLine(command) {
		return set(alone)
	}
	user, chained := hconfig.SplitChainedStatusLine(command)
	switch {
	case chained && strings.TrimSpace(user) == "":
		note("Claude statusLine: the command inside its chain is empty; the status line helper alone now runs " +
			"(it prints the rate-limit usage)")
		return set(alone)
	case !chained && strings.Contains(command, hconfig.StatusLineArgs):
		warn(fmt.Sprintf(leftAlone, "its command runs the status line helper in a form no sync wrote"))
		return result, nil
	case !chained:
		user = command
	}
	if why := hconfig.ChainableStatusLine(user); why != "" {
		if chained {
			warn(fmt.Sprintf("Claude statusLine: your command cannot run in the chain: %s; restored as you wrote it, "+
				"so lane quota markers read Claude's limits from its messages only (docs/claude-code.md, status line)", why))
			return set(user)
		}
		warn(fmt.Sprintf(leftAlone, "your command cannot run in the chain: "+why))
		return result, nil
	}
	if !chained {
		note("Claude statusLine: your status line command now runs after the lane status line helper, which passes it " +
			"Claude Code's input unchanged (its output stays yours; docs/claude-code.md, status line)")
	}
	return set(prefix + user + suffix)
}
