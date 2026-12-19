// Package engramcfg installs the shared Engram memory for Pi, Codex and Claude Code: the skill copies and hook
// registration (the Python's engram_config.py). The memory CLI and its hook are one Go binary, loomem (#334; Go commands
// since #306): the engram-memory component's go sync root builds ~/.local/bin/loomem and links its former names
// agent-memory, pi-memory and agent-memory-hook to it. Hook entries are merged idempotently and never replace unrelated
// hooks; they run `loomem hook <harness>` and fail closed with one line naming the explicit install where loomem is not
// there, and sync drops every earlier sync's form of them (the Go agent-memory-hook, the Python hook on the recorded
// interpreter, the former bare python3). FormerHookEntries says which hook files still run agent-memory-hook (verify).
package engramcfg

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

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

// HookCommand is shell: run the installed loomem's hook for kind (`loomem hook <kind>`); without it (missing, a directory, not executable), one line
// on stderr and exit 2. Antigravity gets the line on stderr and as an injected system message, exit 0.
func HookCommand(home, kind string) (string, error) {
	target := filepath.Join(home, HookTarget)
	if strings.Contains(target, "'") {
		return "", errors.New("Home path cannot be quoted safely for the Engram hook command")
	}
	missing := HookMissing(home)
	answer := "printf '%s\\n' '" + missing + "' >&2; "
	if kind == "antigravity" {
		reply := py.NewObject("injectSteps", []any{py.NewObject("systemMessage",
			py.NewObject("systemMessage", missing))})
		answer += "printf '%s\\n' '" + py.MustDumps(reply, py.DumpOptions{}) + "'; exit 0"
	} else {
		answer += "exit 2"
	}
	return "[ -f '" + target + "' ] && [ -x '" + target + "' ] || { " + answer + "; }; '" + target + "' hook " + kind, nil
}

// FormerHookCommand is the command before the recorded interpreter (a bare python3).
func FormerHookCommand(home, kind string) (string, error) {
	target := filepath.Join(home, FormerHookTarget)
	if strings.Contains(target, "'") {
		return "", errors.New("Home path cannot be quoted safely for the Engram hook command")
	}
	return "python3 '" + target + "' " + kind, nil
}

// ManagedHooks is event -> matcher group. Claude also checkpoints compaction summaries.
func ManagedHooks(home, kind string) (hconfig.Hooks, error) {
	command, err := HookCommand(home, kind)
	if err != nil {
		return nil, err
	}
	hook := py.NewObject("type", "command", "command", command, "timeout", int64(30))
	if kind == "codex" {
		return py.NewObject("SessionStart", py.NewObject("hooks", []any{hook})), nil
	}
	return py.NewObject(
		"SessionStart", py.NewObject("matcher", "^(startup|resume|clear|compact)$", "hooks", []any{hook}),
		"PostCompact", py.NewObject("hooks", []any{py.DeepCopy(hook)})), nil
}

// Paths is every target.
func Paths(home string) []string {
	var out []string
	for _, file := range Files {
		out = append(out, filepath.Join(home, file.Target))
	}
	return append(out, filepath.Join(home, ClaudeSettings), filepath.Join(home, CodexHooks))
}

// Plan is the pending writes; preflight checks the targets only (a repository-backed legacy ~/.codex link is
// admitted then: the Codex component materializes it first). Every hook file gets the Go hook's lines, a home of the
// Python era too (#311 cutover: its former hook's lines are replaced, never kept).
func Plan(repo, home string, preflight bool) ([]hconfig.Write, error) {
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
	// Every earlier sync's form of the hook goes (replaced, never doubled): the Python hook's included.
	scripts := Scripts(home)
	for _, entry := range []struct{ relative, kind, label string }{{ClaudeSettings, "claude", "Claude"},
		{CodexHooks, "codex", "Codex"}} {
		managed, err := ManagedHooks(home, entry.kind)
		if err != nil {
			return nil, err
		}
		write, err := hconfig.HookFileWrite(home, entry.relative, managed, entry.label, scripts)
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

// FormerHookEntries is the labels of home's hook files that still have a hook line running agent-memory-hook (the Go
// hook before loomem, #334), in HookFiles' order; a missing or unreadable file has none. None left is the condition for
// removing the agent-memory-hook link (docs/cleanup.md): a hook line naming a missing file fails silently.
func FormerHookEntries(home string) []string {
	former := filepath.Join(home, GoHookTarget)
	var out []string
	for _, file := range HookFiles {
		data, err := os.ReadFile(filepath.Join(home, file.Relative))
		if err != nil {
			continue
		}
		value, err := py.Loads(string(data))
		if err != nil {
			continue
		}
		if runsHook(value, former) {
			out = append(out, file.Label)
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
