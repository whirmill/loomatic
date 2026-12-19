// Package rexagents is Rex's agent skill and hooks: the `rex skill setup` step of the rex component (the Python's
// rex_agents.py). After its sync the rex component runs `rex skill setup` for Claude Code, Codex and Pi, with HOME set
// to the installer's home and without CLAUDE_CONFIG_DIR or CODEX_HOME. Rex does not support Antigravity: its
// component copies the stub Rex wrote into ~/.gemini/config/skills/rex when present.
package rexagents

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/whirmill/loomatic/tools/installer/internal/harness"
	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
	"github.com/whirmill/loomatic/tools/installer/internal/paths"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

const (
	Shim       = ".local/bin/rex"
	SharedStub = ".agents/skills/rex/SKILL.md"
	StubLimit  = 64 * 1024
	Missing    = 127 // the shim's exit code when no Rex CLI exists
)

var (
	AntigravityStub = harness.Antigravity.Skills + "/rex/SKILL.md"
	StubMarker      = []byte(`Installed by "rex skill setup"`)
	// Switch: unset or 1 runs the step; any other value (empty too) skips it.
	Switch  = paths.KnobName("REX_AGENT_SETUP")
	Leaking = []string{"CLAUDE_CONFIG_DIR", "CODEX_HOME"}
	// Targets is what `rex skill setup --agent claude --agent codex --agent pi` writes in the home.
	Targets = []string{harness.Claude.Skills + "/rex/SKILL.md", harness.Claude.Hooks, harness.Codex.Hooks, SharedStub}
)

// Agents are the harnesses of `rex skill setup`.
func Agents() []string {
	var out []string
	for _, h := range harness.Harnesses {
		if h.RexAgent {
			out = append(out, h.Key)
		}
	}
	return out
}

// Disabled is why the step is switched off (LOOMATIC_REX_AGENT_SETUP=<value>), or "" when it runs.
func Disabled(environ paths.Environ) string {
	value, ok := paths.Lookup(environ, Switch)
	if !ok || value == "1" {
		return ""
	}
	return Switch + "=" + value
}

func executable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0
}

// CLI is the Rex CLI to run: the home's shim, else $REX_BIN_DIR/rex; "" when neither is executable.
func CLI(home string, environ paths.Environ) string {
	candidates := []string{filepath.Join(home, Shim)}
	if dir, _ := paths.Lookup(environ, "REX_BIN_DIR"); dir != "" {
		candidates = append(candidates, filepath.Join(dir, "rex"))
	}
	for _, path := range candidates {
		if executable(path) {
			return path
		}
	}
	return ""
}

// CheckTargets refuses a symlink on the way to what Rex writes.
func CheckTargets(home string) error {
	for _, relative := range Targets {
		if err := hconfig.SafeTarget(filepath.Join(home, relative), home, "Rex agent setup", ""); err != nil {
			return err
		}
	}
	return nil
}

// Command is the setup command (--autostart=false: setup needs no server, and the installer never starts one).
func Command(rex string, dryRun bool) []string {
	command := []string{rex, "skill", "setup"}
	for _, agent := range Agents() {
		command = append(command, "--agent", agent)
	}
	command = append(command, "--session-naming=false", "--json", "--autostart=false")
	if dryRun {
		command = append(command, "--dry-run")
	}
	return command
}

// Environment is environ (KEY=VALUE entries) without the leaking variables, HOME the installer's home.
func Environment(home string, environ []string) []string {
	var out []string
	for _, entry := range environ {
		key, _, _ := strings.Cut(entry, "=")
		if slices.Contains(Leaking, key) || key == "HOME" {
			continue
		}
		out = append(out, entry)
	}
	return append(out, "HOME="+home)
}

// Summary is one line from `rex skill setup --json`: each step's kind, agents and change.
func Summary(output string) (string, error) {
	report, err := py.Loads(output)
	if err != nil {
		var decode *py.JSONError
		msg := err.Error()
		if errors.As(err, &decode) {
			msg = decode.Msg
		}
		return "", fmt.Errorf("rex skill setup printed no JSON report (%s)", msg)
	}
	object, isDict := py.AsDict(report)
	var steps []any
	ok := false
	if isDict {
		steps, ok = object.Value("steps").([]any)
	}
	for _, step := range steps {
		if _, isDict := py.AsDict(step); !isDict {
			ok = false
		}
	}
	if !ok {
		return "", errors.New("rex skill setup reported no steps")
	}
	var parts []string
	review := false
	for _, item := range steps {
		step := item.(*py.Object)
		harnesses, isList := step.Value("harnesses").([]any)
		if !isList {
			harnesses = nil
		}
		names := make([]string, len(harnesses))
		for index, name := range harnesses {
			names[index] = py.Str(name)
		}
		joined := strings.Join(names, "+")
		if joined == "" {
			joined = "?"
		}
		change := py.Str(py.GetOr(step, "change", "?"))
		reason := ""
		if py.Truthy(step.Value("reason")) {
			reason = " (" + py.Str(step.Value("reason")) + ")"
		}
		parts = append(parts, fmt.Sprintf("%s %s %s%s", py.Str(py.GetOr(step, "kind", "?")), joined, change, reason))
		hasCodex := slices.ContainsFunc(harnesses, func(name any) bool { return py.Equal(name, "codex") })
		if py.Equal(step.Value("kind"), "hook") && hasCodex && (change == "created" || change == "updated") {
			review = true
		}
	}
	label := "Rex agent setup"
	if py.Truthy(object.Value("dry_run")) {
		label = "Rex agent setup (dry run)"
	}
	line := label + ": " + strings.Join(parts, ", ")
	if len(parts) == 0 {
		line = label + ": nothing to do"
	}
	if review {
		line += "; Codex asks once to review the new hook, and approving it is yours"
	}
	return line, nil
}

// AntigravityStubWrite is the Antigravity copy of the stub Rex wrote, or nil when Rex has not set itself up in this
// home (no stub, a symlink, an oversized file or a rex skill Rex did not write).
func AntigravityStubWrite(home string) *hconfig.Write {
	source := filepath.Join(home, SharedStub)
	info, err := os.Lstat(source)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() > StubLimit {
		return nil
	}
	content, err := os.ReadFile(source)
	if err != nil || !bytes.Contains(content, StubMarker) {
		return nil
	}
	return &hconfig.Write{Path: filepath.Join(home, AntigravityStub), Content: content, Mode: 0o644}
}
