// Package worktrunkcfg is Worktrunk for Pi, Codex and Claude Code: shared user config, hook registration and
// wt-hydrate (the Python's worktrunk_config.py). Claude Code and Codex get the hooks of the official Worktrunk
// plugins, wired straight to the pinned wt binary. Hook entries are merged idempotently and never replace unrelated
// hooks. wt-hydrate is installed into ~/.local/bin beside wt.
package worktrunkcfg

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/whirmill/loomatic/installer/internal/harness"
	"github.com/whirmill/loomatic/installer/internal/hconfig"
	"github.com/whirmill/loomatic/installer/internal/py"
	"github.com/whirmill/loomatic/installer/internal/skills"
)

const (
	ConfigSource  = "dotfiles/worktrunk/.config/worktrunk/config.toml"
	ConfigTarget  = ".config/worktrunk/config.toml"
	HydrateSource = "tools/helpers/bin/wt-hydrate"
	HydrateTarget = ".local/bin/wt-hydrate"
	ClaudeHook    = "wt config plugins claude hook"
	ClaudeMarker  = ClaudeHook + " || true"
	CodexWorking  = "wt config state marker set 🤖 || true"
	CodexWaiting  = "wt config state marker set 💬 || true"
	CodexClear    = "wt config state marker clear || true"
)

var (
	ClaudeSettings = harness.Claude.Hooks
	CodexHooks     = harness.Codex.Hooks
)

type groupOptions struct {
	matcher *string
	timeout int64
	async   bool
}

func group(command string, options groupOptions) *py.Object {
	hook := py.NewObject("type", "command", "command", command)
	if options.timeout != 0 {
		hook.Set("timeout", options.timeout)
	}
	if options.async {
		hook.Set("async", true)
	}
	out := py.NewObject("hooks", []any{hook})
	if options.matcher != nil {
		out.Set("matcher", *options.matcher)
	}
	return out
}

func matcher(text string) *string { return &text }

// ManagedHooks is event -> matcher group, as in the official plugins.
func ManagedHooks(kind string) hconfig.Hooks {
	if kind == "codex" {
		return py.NewObject(
			"UserPromptSubmit", group(CodexWorking, groupOptions{}),
			"PermissionRequest", group(CodexWaiting, groupOptions{matcher: matcher("")}),
			"Stop", group(CodexWaiting, groupOptions{}),
			"SessionEnd", group(CodexClear, groupOptions{timeout: 3}))
	}
	return py.NewObject(
		// Marker-only events run asynchronously; SessionEnd stays synchronous so exit cleans up.
		"UserPromptSubmit", group(ClaudeMarker, groupOptions{async: true}),
		"Notification", group(ClaudeMarker, groupOptions{matcher: matcher(""), async: true}),
		"PreToolUse", group(ClaudeMarker, groupOptions{matcher: matcher("AskUserQuestion")}),
		"PermissionRequest", group(ClaudeMarker, groupOptions{matcher: matcher("")}),
		"Stop", group(ClaudeMarker, groupOptions{async: true}),
		"SessionEnd", group(ClaudeMarker, groupOptions{matcher: matcher("")}),
		// Failures must surface: a worktree that Worktrunk did not create is a bug.
		"WorktreeCreate", group(ClaudeHook, groupOptions{}),
		"WorktreeRemove", group(ClaudeHook, groupOptions{}))
}

// Paths is every target.
func Paths(home string) []string {
	return []string{filepath.Join(home, ConfigTarget), filepath.Join(home, HydrateTarget),
		filepath.Join(home, ClaudeSettings), filepath.Join(home, CodexHooks)}
}

// Plan is the pending writes; preflight checks the targets only.
func Plan(repo, home string, preflight bool) ([]hconfig.Write, error) {
	allowed := ""
	if preflight {
		allowed = skills.Resolve(repo)
	}
	for _, target := range Paths(home) {
		if err := hconfig.SafeTarget(target, home, "Worktrunk", allowed); err != nil {
			return nil, err
		}
	}
	if preflight {
		return nil, nil
	}
	var desired []hconfig.Write
	for _, file := range []struct {
		source, target string
		mode           os.FileMode
	}{{ConfigSource, ConfigTarget, 0o644}, {HydrateSource, HydrateTarget, 0o755}} {
		source := filepath.Join(repo, file.source)
		info, err := os.Lstat(source)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return nil, fmt.Errorf("Missing or symlinked Worktrunk source file: %s", source)
		}
		content, err := os.ReadFile(source)
		if err != nil {
			return nil, err
		}
		if file.target == HydrateTarget {
			// wt-hydrate starts on the hooks' interpreter link, as the other launchers in ~/.local/bin.
			content = hconfig.InstalledLauncher(content, home)
		}
		desired = append(desired, hconfig.Write{Path: filepath.Join(home, file.target), Content: content, Mode: file.mode})
	}
	// The commands never changed form: no former one to drop.
	for _, entry := range []struct{ relative, kind, label string }{{ClaudeSettings, "claude", "Claude"},
		{CodexHooks, "codex", "Codex"}} {
		write, err := hconfig.HookFileWrite(home, entry.relative, ManagedHooks(entry.kind), entry.label, nil)
		if err != nil {
			return nil, err
		}
		desired = append(desired, write)
	}
	return hconfig.Pending(desired), nil
}
