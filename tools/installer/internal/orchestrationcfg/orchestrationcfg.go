// Package orchestrationcfg is root-session orchestration (Rex or Herdr): the shared skill and the Codex lane hooks
// (the Python's orchestration_config.py). The skill is copied to the native skill roots; Codex gets the lane session
// hook as a SessionStart hook and the lane guard (#478) as a PreToolUse hook in ~/.codex/hooks.json; Codex's other
// hooks are kept.
package orchestrationcfg

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/whirmill/loomatic/tools/installer/internal/harness"
	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
	"github.com/whirmill/loomatic/tools/installer/internal/skills"
)

const Skill = "skills/orchestration/SKILL.md"

// File is one installed file.
type File struct {
	Source, Target string
	Mode           os.FileMode
}

var (
	Files = []File{{Skill, ".agents/skills/orchestration/SKILL.md", 0o644},
		{Skill, harness.Claude.Skills + "/orchestration/SKILL.md", 0o644}}
	CodexHooks = harness.Codex.Hooks
)

// Paths is every target.
func Paths(home string) []string {
	var out []string
	for _, file := range Files {
		out = append(out, filepath.Join(home, file.Target))
	}
	return append(out, filepath.Join(home, CodexHooks))
}

// Plan is the pending writes; preflight checks the targets only.
func Plan(repo, home string, preflight bool) ([]hconfig.Write, error) {
	allowed := ""
	if preflight {
		allowed = skills.Resolve(repo)
	}
	for _, target := range Paths(home) {
		if err := hconfig.SafeTarget(target, home, "Orchestration", allowed); err != nil {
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
			return nil, fmt.Errorf("Missing or symlinked orchestration source file: %s", path)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		desired = append(desired, hconfig.Write{Path: filepath.Join(home, file.Target), Content: data, Mode: file.Mode})
	}
	hooks, err := hconfig.CodexLaneHooks(home)
	if err != nil {
		return nil, err
	}
	// Every earlier sync's form of the session hook and the lane guard goes (replaced, never doubled).
	write, err := hconfig.HookFileWrite(home, CodexHooks, hooks, "Codex",
		[]string{filepath.Join(home, hconfig.LaneSession), filepath.Join(home, hconfig.Loomux)})
	if err != nil {
		return nil, err
	}
	return hconfig.Pending(append(desired, write)), nil
}
