// Package engramcfg installs the shared Engram memory for Pi, Codex and Claude Code: the skill copies and hook
// registration (the Python's engram_config.py). The memory CLI and its hook are one Go binary, loomem (#334; Go commands
// since #306): the engram-memory component's go sync root builds ~/.local/bin/loomem and links its former names
// agent-memory, pi-memory and agent-memory-hook to it. Hook entries are merged idempotently and never replace unrelated
// hooks; they run `loomem hook <harness>` and fail closed with one line naming the explicit install where loomem is not
// there, and sync drops every earlier sync's form of them (the Go agent-memory-hook, the Python hook on the recorded
// interpreter, the former bare python3). While loomem is not built but agent-memory-hook, the previous release's hook,
// is, a sync keeps that hook's line (KeepsFormerHook). FormerHookEntries says which hook files still run a former hook
// (verify).
package engramcfg

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/whirmill/loomatic/tools/installer/internal/harness"
	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/skills"
)

const (
	SkillSource = "skills/engram-memory/SKILL.md"
	// HookTarget is loomem, built by the component's go sync root (tools/engram/cmd/loomem); the hook is its `hook`
	// command.
	HookTarget = ".local/bin/loomem"
	// GoHookTarget is the Go hook every sync from #306 to #334 ran (agent-memory-hook, a link to loomem for one
	// release): its hook lines are earlier syncs' forms, dropped.
	GoHookTarget = ".local/bin/agent-memory-hook"
	// FormerHookTarget is the Python hook every sync before the Go port installed: its hook lines are earlier
	// syncs' forms, dropped; the file itself is left behind (docs/cleanup.md).
	FormerHookTarget = ".local/share/agent-memory/agent-memory-hook"
	Component        = "engram-memory"
)

// File is one installed file: its repository source, its home-relative target and mode.
type File struct {
	Source, Target string
	Mode           os.FileMode
}

// Files are the files the component installs: the one skill's copies.
var Files = []File{
	{SkillSource, ".codex/skills/engram-memory/SKILL.md", 0o644},
	{SkillSource, harness.Claude.Skills + "/engram-memory/SKILL.md", 0o644},
	// Pi loads the one packaged skill; it is not selected from skills/selection.toml.
	{SkillSource, ".pi/agent/skills/engram-memory/SKILL.md", 0o644},
}

var (
	ClaudeSettings = harness.Claude.Hooks
	CodexHooks     = harness.Codex.Hooks
)

// HookMissing is the one line the hook command prints when the installed hook is not there (or not an executable
// file).
func HookMissing(home string) string {
	return "Loomatic: no loomem at " + filepath.Join(home, HookTarget) + " (the Go command of the " +
		Component + " component, built with the pinned Go): run installer/sync install --yes --components " +
		Component + " from the Loomatic checkout"
}

// FormerGoHookMissing is the line the hook lines of the syncs from #306 to #334 print without agent-memory-hook.
func FormerGoHookMissing(home string) string {
	return "Loomatic: no agent-memory-hook at " + filepath.Join(home, GoHookTarget) + " (a Go command of the " +
		Component + " component, built with the pinned Go): run installer/sync install --yes --components " +
		Component + " from the Loomatic checkout"
}

// guardedCommand is shell: run target with args when it is an executable file; else missing on stderr and exit 2
// (Antigravity: the line on stderr and as an injected system message, exit 0).
func guardedCommand(target, missing, args, kind string) (string, error) {
	if strings.Contains(target, "'") {
		return "", errors.New("Home path cannot be quoted safely for the Engram hook command")
	}
	answer := "printf '%s\\n' '" + missing + "' >&2; "
	if kind == "antigravity" {
		reply := py.NewObject("injectSteps", []any{py.NewObject("systemMessage",
			py.NewObject("systemMessage", missing))})
		answer += "printf '%s\\n' '" + py.MustDumps(reply, py.DumpOptions{}) + "'; exit 0"
	} else {
		answer += "exit 2"
	}
	return "[ -f '" + target + "' ] && [ -x '" + target + "' ] || { " + answer + "; }; '" + target + "' " + args, nil
}

// HookCommand is shell: run the installed loomem's hook for kind (`loomem hook <kind>`); without it (missing, a
// directory, not executable), one line on stderr and exit 2. Antigravity gets the line on stderr and as an injected
// system message, exit 0.
func HookCommand(home, kind string) (string, error) {
	return guardedCommand(filepath.Join(home, HookTarget), HookMissing(home), "hook "+kind, kind)
}

// FormerGoHookCommand is the hook line the syncs from #306 to #334 wrote (agent-memory-hook <kind>), byte for byte: a
// sync keeps it while loomem is not built and agent-memory-hook still is (KeepsFormerHook).
func FormerGoHookCommand(home, kind string) (string, error) {
	return guardedCommand(filepath.Join(home, GoHookTarget), FormerGoHookMissing(home), kind, kind)
}

// executableFile is whether path is an executable regular file (links followed), as the hook lines test it.
func executableFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0
}

// LoomemBuilt is whether home's ~/.local/bin/loomem is an executable regular file.
func LoomemBuilt(home string) bool { return executableFile(filepath.Join(home, HookTarget)) }

// KeepsFormerHook is whether home's Engram hook lines keep running agent-memory-hook (#334, no regression without the
// pinned Go): loomem is not built (and building is not coming, coming: a dry run that would build it) while
// agent-memory-hook, the previous release's hook, still is an executable regular file. A home without either gets the
// loomem line, failing closed until loomem is built.
func KeepsFormerHook(home string, coming bool) bool {
	return !coming && !LoomemBuilt(home) && executableFile(filepath.Join(home, GoHookTarget))
}

// EngramHookCommand is the hook line a sync writes for kind: FormerGoHookCommand while KeepsFormerHook, else
// HookCommand.
func EngramHookCommand(home, kind string, coming bool) (string, error) {
	if KeepsFormerHook(home, coming) {
		return FormerGoHookCommand(home, kind)
	}
	return HookCommand(home, kind)
}

// FormerHookCommand is the command before the recorded interpreter (a bare python3).
func FormerHookCommand(home, kind string) (string, error) {
	target := filepath.Join(home, FormerHookTarget)
	if strings.Contains(target, "'") {
		return "", errors.New("Home path cannot be quoted safely for the Engram hook command")
	}
	return "python3 '" + target + "' " + kind, nil
}

// ManagedHooks is event -> matcher group, running loomem's hook (HookCommand). Claude also checkpoints compaction
// summaries.
func ManagedHooks(home, kind string) (hconfig.Hooks, error) {
	command, err := HookCommand(home, kind)
	if err != nil {
		return nil, err
	}
	return managedHooks(command, kind), nil
}

func managedHooks(command, kind string) hconfig.Hooks {
	hook := py.NewObject("type", "command", "command", command, "timeout", int64(30))
	if kind == "codex" {
		return py.NewObject("SessionStart", py.NewObject("hooks", []any{hook}))
	}
	return py.NewObject(
		"SessionStart", py.NewObject("matcher", "^(startup|resume|clear|compact)$", "hooks", []any{hook}),
		"PostCompact", py.NewObject("hooks", []any{py.DeepCopy(hook)}))
}

// Paths is every target.
func Paths(home string) []string {
	var out []string
	for _, file := range Files {
		out = append(out, filepath.Join(home, file.Target))
	}
	return append(out, filepath.Join(home, ClaudeSettings), filepath.Join(home, CodexHooks))
}

var hookFiles = []struct{ relative, kind, label string }{{ClaudeSettings, "claude", "Claude"},
	{CodexHooks, "codex", "Codex"}}

// Plan is PlanFor without a coming build: the hook lines follow what home has now.
func Plan(repo, home string, preflight bool) ([]hconfig.Write, error) {
	return PlanFor(repo, home, preflight, false)
}

// PlanFor is the pending writes; preflight checks the targets and that both hook files can take the managed hooks
// (valid JSON of the right shape), writing nothing (a repository-backed legacy ~/.codex link is admitted then: the
// Codex component materializes it first). Every hook file gets one Engram line (EngramHookCommand; coming: a dry run
// that would build loomem), every earlier sync's other form of it dropped: loomem's while it is built or no
// agent-memory-hook is, a home of the Python era included (#311 cutover: its former hook's lines are replaced, never
// kept); else the previous release's agent-memory-hook line, kept.
func PlanFor(repo, home string, preflight, coming bool) ([]hconfig.Write, error) {
	allowed := ""
	if preflight {
		allowed = skills.Resolve(repo)
	}
	for _, target := range Paths(home) {
		if err := hconfig.SafeTarget(target, home, "Engram", allowed); err != nil {
			return nil, err
		}
	}
	if preflight {
		// The hook files are checked before anything is built or written (the component builds loomem first).
		for _, entry := range hookFiles {
			labels := hconfig.HookFileLabels(entry.label)
			current, err := hconfig.ReadJSON(filepath.Join(home, entry.relative), labels[0], labels[1])
			if err != nil {
				return nil, err
			}
			managed, err := ManagedHooks(home, entry.kind)
			if err != nil {
				return nil, err
			}
			if _, err := hconfig.MergeHooks(current.Value("hooks"), managed, entry.label); err != nil {
				return nil, err
			}
		}
		return nil, nil
	}
	var desired []hconfig.Write
	for _, file := range Files {
		path := filepath.Join(repo, file.Source)
		info, err := os.Lstat(path)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return nil, fmt.Errorf("Missing or symlinked Engram source file: %s", path)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		desired = append(desired, hconfig.Write{Path: filepath.Join(home, file.Target), Content: data, Mode: file.Mode})
	}
	// Every earlier sync's form of the hook goes but the one written (replaced, never doubled): the Python hook's
	// included.
	scripts := Scripts(home)
	for _, entry := range hookFiles {
		command, err := EngramHookCommand(home, entry.kind, coming)
		if err != nil {
			return nil, err
		}
		write, err := hconfig.HookFileWrite(home, entry.relative, managedHooks(command, entry.kind), entry.label, scripts)
		if err != nil {
			return nil, err
		}
		desired = append(desired, write)
	}
	return hconfig.Pending(desired), nil
}

// Scripts are every form of the hook a sync wrote (absolute paths in home): loomem's, agent-memory-hook's and the
// Python hook's; a sync drops all but the current one.
func Scripts(home string) []string {
	return []string{filepath.Join(home, HookTarget), filepath.Join(home, GoHookTarget),
		filepath.Join(home, FormerHookTarget)}
}

// HookFile is a hook file that registers the Engram hook: its label and home-relative path.
type HookFile struct{ Label, Relative string }

// HookFiles are the hook files the Engram hook lines are in: Claude Code's and Codex's (this component) and
// Antigravity's (its component).
var HookFiles = []HookFile{{"Claude Code", ClaudeSettings}, {"Codex", CodexHooks},
	{"Antigravity", harness.Antigravity.Hooks}}

// HookCheck is what FormerHookEntries found in home's hook files: the labels (HookFiles' order) of those that still
// have a hook line running a former Engram hook (agent-memory-hook, the Go hook before loomem, #334, or the Python
// hook), and of those that could not be read or parsed, so were not checked. A missing file has neither.
type HookCheck struct{ Former, Unchecked []string }

// FormerHookEntries checks home's hook files for a former Engram hook line. No former line and no unchecked file is
// the condition for removing the agent-memory-hook link (docs/cleanup.md): a hook line naming a missing hook injects
// no recall.
func FormerHookEntries(home string) HookCheck {
	scripts := []string{filepath.Join(home, GoHookTarget), filepath.Join(home, FormerHookTarget)}
	var out HookCheck
	for _, file := range HookFiles {
		data, err := os.ReadFile(filepath.Join(home, file.Relative))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		var value any
		if err == nil && utf8.Valid(data) {
			value, err = py.Loads(string(data))
		} else if err == nil {
			err = errors.New("invalid UTF-8")
		}
		if err != nil {
			out.Unchecked = append(out.Unchecked, file.Label)
			continue
		}
		if slices.ContainsFunc(scripts, func(script string) bool { return runsHook(value, script) }) {
			out.Former = append(out.Former, file.Label)
		}
	}
	return out
}

// runsHook is whether a hook file's JSON value has a command naming script, anywhere in it (Claude Code's and Codex's
// hooks object, Antigravity's named groups).
func runsHook(value any, script string) bool {
	mention := hconfig.ScriptMention(script)
	switch typed := value.(type) {
	case *py.Object:
		for _, key := range typed.Keys() {
			item := typed.Value(key)
			if text, ok := item.(string); ok && key == "command" && strings.Contains(text, mention) {
				return true
			}
			if runsHook(item, script) {
				return true
			}
		}
	case []any:
		for _, item := range typed {
			if runsHook(item, script) {
				return true
			}
		}
	}
	return false
}
