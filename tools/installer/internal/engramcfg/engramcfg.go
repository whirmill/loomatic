// Package engramcfg installs the shared Engram memory for Pi, Codex and Claude Code: the skill copies and hook
// registration (the Python's engram_config.py). The memory CLI and its hook are Go commands (#306): the engram-memory
// component's go sync roots build agent-memory, its pi-memory alias and agent-memory-hook into ~/.local/bin. Hook
// entries are merged idempotently and never replace unrelated hooks; they run the installed hook and fail closed with
// one line naming the explicit install where it is not there, and sync drops every earlier sync's form of them (the
// Python hook on the recorded interpreter, the former bare python3).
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
	// HookTarget is the Go hook, built by the component's go sync root (tools/engram/cmd/agent-memory-hook).
	HookTarget = ".local/bin/agent-memory-hook"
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
	return "Loomatic: no agent-memory-hook at " + filepath.Join(home, HookTarget) + " (a Go command of the " +
		Component + " component, built with the pinned Go): run python3 installer/sync.py install --yes --components " +
		Component + " from the Loomatic checkout"
}

// HookCommand is shell: run the installed hook for kind; without it (missing, a directory, not executable), one line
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
	return "[ -f '" + target + "' ] && [ -x '" + target + "' ] || { " + answer + "; }; '" + target + "' " + kind, nil
}

// FormerHookCommand is the command before the recorded interpreter (a bare python3).
func FormerHookCommand(home, kind string) (string, error) {
	target := filepath.Join(home, FormerHookTarget)
	if strings.Contains(target, "'") {
		return "", errors.New("Home path cannot be quoted safely for the Engram hook command")
	}
	return "python3 '" + target + "' " + kind, nil
}

// RunsFormerHook is whether value (a harness's hooks in any shape: Claude's and Codex's event groups, Antigravity's
// named group) holds a hook running the former Python hook as an earlier sync wrote it (HookInvocation's managed form).
func RunsFormerHook(value any, home string) bool {
	switch v := value.(type) {
	case *py.Object:
		if v == nil {
			return false
		}
		if command, ok := v.Value("command").(string); ok &&
			hconfig.HookInvocation(command, []string{filepath.Join(home, FormerHookTarget)}, home) == "managed" {
			return true
		}
		for _, key := range v.Keys() {
			if RunsFormerHook(v.Value(key), home) {
				return true
			}
		}
	case []any:
		for _, item := range v {
			if RunsFormerHook(item, home) {
				return true
			}
		}
	}
	return false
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
// admitted then: the Codex component materializes it first). keepFormerHook (a configuration-only sync that cannot
// build the Go commands, in a home with the former Python hook: App.KeepFormerEngramHook): a hook file running the
// former hook keeps its hooks as they are; one that does not gets the Go hook's lines.
func Plan(repo, home string, preflight, keepFormerHook bool) ([]hconfig.Write, error) {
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
	scripts := []string{filepath.Join(home, HookTarget), filepath.Join(home, FormerHookTarget)}
	for _, entry := range []struct{ relative, kind, label string }{{ClaudeSettings, "claude", "Claude"},
		{CodexHooks, "codex", "Codex"}} {
		if keepFormerHook {
			labels := hconfig.HookFileLabels(entry.label)
			current, err := hconfig.ReadJSON(filepath.Join(home, entry.relative), labels[0], labels[1])
			if err != nil {
				return nil, err
			}
			if RunsFormerHook(current.Value("hooks"), home) {
				continue
			}
		}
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
