// Package herdragents is Herdr's agent integrations: the `herdr integration install` step of the herdr component
// (the Python's herdr_agents.py). `herdr integration status` first (read-only, no server), then `herdr integration
// install <target>` only for a target that is not installed or is outdated. The CLI is herdr on PATH; it runs with
// HOME set to the installer's home and without CLAUDE_CONFIG_DIR or CODEX_HOME.
package herdragents

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/whirmill/loomatic/tools/installer/internal/contracts"
	"github.com/whirmill/loomatic/tools/installer/internal/harness"
	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
	"github.com/whirmill/loomatic/tools/installer/internal/paths"
)

var (
	// Switch: unset or 1 runs the step; any other value (empty too) skips it.
	Switch     = paths.KnobName("HERDR_AGENT_SETUP")
	Leaking    = []string{"CLAUDE_CONFIG_DIR", "CODEX_HOME"}
	statusLine = regexp.MustCompile(`^(?P<target>[a-z][a-z-]*)(?: \([^)]*\))?: (?P<state>[a-z][a-z ]*?)(?: \(|$)`)
)

// Targets is Herdr's integration target per default harness, in the registry's order.
func Targets() []string {
	var out []string
	for _, h := range harness.Harnesses {
		out = append(out, h.HerdrTarget)
	}
	return out
}

func byTarget(target string) harness.Harness {
	for _, h := range harness.Harnesses {
		if h.HerdrTarget == target {
			return h
		}
	}
	return harness.Harness{}
}

// Writes is what `herdr integration install` writes for a target.
func Writes(target string) []string { return byTarget(target).HerdrWrites }

// Disabled is why the step is switched off, or "".
func Disabled(environ paths.Environ) string {
	value, ok := paths.Lookup(environ, Switch)
	if !ok || value == "1" {
		return ""
	}
	return Switch + "=" + value
}

// Present is the targets whose harness is set up in this home (its configuration directory exists).
func Present(home string) []string {
	var out []string
	for _, target := range Targets() {
		if info, err := os.Stat(filepath.Join(home, byTarget(target).HerdrHome)); err == nil && info.IsDir() {
			out = append(out, target)
		}
	}
	return out
}

// States is `herdr integration status` lines by target: current, not installed, outdated, ...
func States(output string) map[string]string {
	found := map[string]string{}
	for _, line := range contracts.SplitLines(output) {
		match := statusLine.FindStringSubmatch(strings.TrimSpace(line))
		if match != nil {
			found[match[1]] = match[2]
		}
	}
	return found
}

// Wanted is the targets to install: present here and, by the status, not current.
func Wanted(home, output string) []string {
	known := States(output)
	var out []string
	for _, target := range Present(home) {
		if state, ok := known[target]; ok && state != "current" {
			out = append(out, target)
		}
	}
	return out
}

// CheckTargets refuses a symlink on the way to what Herdr writes.
func CheckTargets(home string, targets []string) error {
	for _, target := range targets {
		for _, relative := range Writes(target) {
			if err := hconfig.SafeTarget(filepath.Join(home, relative), home, "Herdr agent setup", ""); err != nil {
				return err
			}
		}
	}
	return nil
}

// Environment is environ without the leaking variables, HOME the installer's home.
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

// Command is `herdr integration <args>`.
func Command(herdr string, args ...string) []string {
	return append([]string{herdr, "integration"}, args...)
}

// CLI is herdr on the PATH of environ, or "".
func CLI(environ paths.Environ) string {
	path, _ := paths.Lookup(environ, "PATH")
	for _, directory := range strings.Split(path, string(os.PathListSeparator)) {
		if directory == "" {
			directory = "."
		}
		candidate := filepath.Join(directory, "herdr")
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return candidate
		}
	}
	return ""
}
