// Package engramcfg installs the shared Engram memory for Pi, Codex and Claude Code: files and hook registration
// (the Python's engram_config.py). Hook entries are merged idempotently and never replace unrelated hooks; they run
// the hook on the recorded interpreter (HookPython), and sync drops every earlier sync's form of them.
package engramcfg

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/whirmill/loomatic/installer/internal/harness"
	"github.com/whirmill/loomatic/installer/internal/hconfig"
	"github.com/whirmill/loomatic/installer/internal/py"
	"github.com/whirmill/loomatic/installer/internal/skills"
)

const (
	CLISource   = "tools/engram/lib/engram_memory.py"
	SkillSource = "skills/engram-memory/SKILL.md"
	HookTarget  = ".local/share/agent-memory/agent-memory-hook"
)

// AppModules are the CLI's modules, exact files only.
var AppModules = []string{"__init__.py", "archive.py", "base.py", "binary.py", "commands.py", "config.py",
	"doctor.py", "notes.py", "relevance.py", "rekey.py", "store.py", "sync.py", "sync_state.py", "text.py"}

// File is one installed file: its repository source, its home-relative target and mode.
type File struct {
	Source, Target string
	Mode           os.FileMode
}

// Files are the files the component installs, modules first (a hook that starts meanwhile never finds a new entry
// point without them).
var Files = func() []File {
	var files []File
	lib := CLISource[:strings.LastIndex(CLISource, "/")]
	for _, name := range AppModules {
		files = append(files, File{lib + "/engram_app/" + name, ".local/share/agent-memory/engram_app/" + name, 0o644})
	}
	return append(files,
		File{CLISource, ".local/share/agent-memory/engram_memory.py", 0o644},
		File{"tools/engram/hooks/agent-memory-hook", HookTarget, 0o755},
		File{"tools/engram/bin/agent-memory", ".local/bin/agent-memory", 0o755},
		File{"tools/engram/bin/pi-memory", ".local/bin/pi-memory", 0o755},
		File{SkillSource, ".codex/skills/engram-memory/SKILL.md", 0o644},
		File{SkillSource, harness.Claude.Skills + "/engram-memory/SKILL.md", 0o644},
		File{SkillSource, ".pi/agent/skills/engram-memory/SKILL.md", 0o644},
	)
}()

var (
	ClaudeSettings = harness.Claude.Hooks
	CodexHooks     = harness.Codex.Hooks
)

// HookCommand is the hook on the recorded interpreter; without it, one line on stderr and exit 2. Antigravity gets
// the line on stderr and as an injected system message, exit 0.
func HookCommand(home, kind string) (string, error) {
	target := filepath.Join(home, HookTarget)
	if strings.Contains(target, "'") {
		return "", errors.New("Home path cannot be quoted safely for the Engram hook command")
	}
	if kind == "antigravity" {
		reply := py.NewObject("injectSteps", []any{py.NewObject("systemMessage",
			py.NewObject("systemMessage", hconfig.HookPythonMissing(home)))})
		notice := hconfig.HookPythonNotice(home, reply)
		return hconfig.HookPythonCommand(home, target, []string{kind}, &notice)
	}
	return hconfig.HookPythonCommand(home, target, []string{kind}, nil)
}

// FormerHookCommand is the command before the recorded interpreter (a bare python3).
func FormerHookCommand(home, kind string) (string, error) {
	target := filepath.Join(home, HookTarget)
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
// admitted then: the Codex component materializes it first).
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
	script := []string{filepath.Join(home, HookTarget)}
	for _, entry := range []struct{ relative, kind, label string }{{ClaudeSettings, "claude", "Claude"},
		{CodexHooks, "codex", "Codex"}} {
		managed, err := ManagedHooks(home, entry.kind)
		if err != nil {
			return nil, err
		}
		// Every earlier sync's form of the hook goes (replaced, never doubled).
		write, err := hconfig.HookFileWrite(home, entry.relative, managed, entry.label, script)
		if err != nil {
			return nil, err
		}
		desired = append(desired, write)
	}
	return hconfig.Pending(desired), nil
}
