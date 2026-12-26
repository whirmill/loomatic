package checks

// check_claude_runtime.py: the claude component's lean context, probed with the installed, pinned Claude Code's
// /context (no model call, no session saved, only the baseline's settings, from a temporary directory).

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

const claudeMiseKey = "aqua:anthropics/claude-code"

// ClaudeSession is the calling Claude session's own variables: a nested probe starts as a fresh session.
var ClaudeSession = []string{"CLAUDECODE", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_CHILD_SESSION",
	"CLAUDE_CODE_ENTRYPOINT", "CLAUDE_CODE_MESSAGING_SOCKET", "CLAUDE_CODE_MESSAGING_TOKEN", "CLAUDE_CONFIG_DIR"}

// PinnedClaude is the installed claude when it is the pinned version and signed in, else "" and why.
func PinnedClaude(deps Deps) (string, string, error) {
	pinned, err := misePin(deps.Root, claudeMiseKey)
	if err != nil {
		return "", "", err
	}
	claude := deps.which("claude")
	if claude == "" {
		return "", "claude is not installed", nil
	}
	failed := func(detail string) (string, string, error) {
		return "", "claude --version or auth status failed (" + detail + ")", nil
	}
	version := run([]string{claude, "--version"}, deps.environ(), "", 30*time.Second)
	if version.TimedOut {
		return failed(fmt.Sprintf("Command '['%s', '--version']' timed out after 30 seconds", claude))
	}
	if version.Err != nil {
		return failed(version.Err.Error())
	}
	found := versionRegex.FindStringSubmatch(version.Stdout)
	if found == nil || found[1] != pinned {
		return "", fmt.Sprintf("installed claude %s is not the pinned %s",
			py.ReprString(truncate(strings.TrimSpace(version.Stdout), 40)), pinned), nil
	}
	status := run([]string{claude, "auth", "status", "--json"}, deps.environ(), "", 30*time.Second)
	if status.TimedOut || status.Err != nil {
		return failed("auth status")
	}
	report, err := py.Loads(status.Stdout)
	if err != nil {
		return failed(err.Error())
	}
	object, ok := report.(*py.Object)
	if !ok {
		return failed("'" + py.TypeName(report) + "' object has no attribute 'get'")
	}
	if object.Value("loggedIn") != true {
		return "", "claude is not signed in", nil
	}
	return claude, "claude " + pinned, nil
}

// signedInAccount is the config directory and organization id of the signed-in account, never printed.
func signedInAccount(claude string, deps Deps) (string, string) {
	status := run([]string{claude, "auth", "status", "--json"}, deps.environ(), "", 30*time.Second)
	object := py.NewObject()
	if value, err := py.Loads(status.Stdout); err == nil && status.Err == nil && !status.TimedOut {
		if parsed, ok := value.(*py.Object); ok {
			object = parsed
		}
	}
	config, _ := object.Value("configDirectory").(string)
	if config == "" {
		config = filepath.Join(deps.home(), ".claude")
	}
	org, _ := object.Value("orgId").(string)
	return config, org
}

// SyncedSkills is the names of the skills claude.ai syncs into Claude Code, from the sync manifests (names only).
func SyncedSkills(config, org string) []string {
	manifests, _ := filepath.Glob(filepath.Join(config, "skills/synced/*/manifest.json"))
	sort.Strings(manifests)
	var own []string
	for _, path := range manifests {
		if org != "" && strings.HasPrefix(filepath.Base(filepath.Dir(path)), org+"_") {
			own = append(own, path)
		}
	}
	if len(own) == 0 {
		own = manifests
	}
	names := map[string]bool{}
	for _, manifest := range own {
		data, err := os.ReadFile(manifest)
		if err != nil {
			continue
		}
		value, err := py.Loads(string(data))
		object, ok := value.(*py.Object)
		if err != nil || !ok {
			continue
		}
		for _, skill := range py.Iter(object.Value("skills")) {
			if entry, ok := skill.(*py.Object); ok {
				if name, ok := entry.Value("name").(string); ok {
					names[name] = true
				}
			}
		}
	}
	var out []string
	for name := range names {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// Uncovered is the synced skills without an override under both their names.
func Uncovered(overrides *py.Object, synced []string) []string {
	var out []string
	for _, name := range synced {
		if !overrides.Has(name) || !overrides.Has("anthropic-skills:"+name) {
			out = append(out, "anthropic-skills:"+name)
		}
	}
	return out
}

// ListedSkills is the skill names in the Skills table of /context output.
func ListedSkills(context string) []string {
	_, section, ok := strings.Cut(context, "### Skills")
	if !ok {
		return nil
	}
	section, _, _ = strings.Cut(section, "\n### ")
	var out []string
	for _, line := range strings.Split(strings.ReplaceAll(section, "\r\n", "\n"), "\n") {
		cells := strings.Split(line, "|")
		if len(cells) > 3 {
			name := strings.TrimSpace(cells[1])
			if name != "" && name != "Skill" && !strings.Contains(line, "---") {
				out = append(out, name)
			}
		}
	}
	return out
}

// ReadStream is the /context text and the init message's slash commands and tools from stream-json output.
func ReadStream(stream string) (string, map[string]bool, map[string]bool) {
	var text []string
	commands, tools := map[string]bool{}, map[string]bool{}
	for _, line := range strings.Split(stream, "\n") {
		if !strings.HasPrefix(line, "{") {
			continue
		}
		value, err := py.Loads(line)
		if err != nil {
			py.Raise("JSONDecodeError", "%s", err.Error())
		}
		message := py.Dict(value)
		switch {
		case py.Equal(message.Value("type"), "system") && py.Equal(message.Value("subtype"), "init"):
			commands, tools = map[string]bool{}, map[string]bool{}
			for _, name := range py.Iter(py.GetOr(message, "slash_commands", []any{})) {
				commands[py.Str(name)] = true
			}
			for _, name := range py.Iter(py.GetOr(message, "tools", []any{})) {
				tools[py.Str(name)] = true
			}
		case py.Equal(message.Value("type"), "assistant"):
			for _, block := range py.Iter(py.Dict(message.Value("message")).Value("content")) {
				entry := py.Dict(block)
				if py.Equal(entry.Value("type"), "text") {
					text = append(text, py.Str(py.GetOr(entry, "text", "")))
				}
			}
		}
	}
	return strings.Join(text, "\n"), commands, tools
}

// OfferedDenied is the tools the session offers although the settings deny them by bare name, each once, in the rules'
// order; a server rule (mcp__<server>) denies every tool of that server, listed by name.
func OfferedDenied(settings *py.Object, tools map[string]bool) []string {
	var out []string
	add := func(name string) {
		if tools[name] && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	for _, rule := range py.Iter(py.Dict(settings.Value("permissions")).Value("deny")) {
		text := py.Str(rule)
		if strings.Contains(text, "(") {
			continue
		}
		add(text)
		if server, ok := strings.CutPrefix(text, "mcp__"); !ok || server == "" || strings.Contains(server, "__") {
			continue
		}
		var served []string
		for name := range tools {
			if strings.HasPrefix(name, text+"__") {
				served = append(served, name)
			}
		}
		sort.Strings(served)
		for _, name := range served {
			add(name)
		}
	}
	return out
}

// Unreachable is the listed skills the overrides hide from the model although the user cannot type them.
func Unreachable(overrides *py.Object, listed []string, commands map[string]bool) []string {
	var out []string
	for _, name := range listed {
		if py.Equal(overrides.Value(name), "user-invocable-only") && !commands[name] {
			out = append(out, name)
		}
	}
	return out
}

type exitError struct{ message string }

func (e *exitError) Error() string { return e.message }

// claudeProbe is the skills /context lists to the model under these settings, and the session's commands and tools.
func claudeProbe(claude, settings string, deps Deps) ([]string, map[string]bool, map[string]bool, error) {
	var env []string
	for _, entry := range deps.environ() {
		name, _, _ := strings.Cut(entry, "=")
		if !slices.Contains(ClaudeSession, name) {
			env = append(env, entry)
		}
	}
	env = append(env, "ENABLE_CLAUDEAI_MCP_SERVERS=false")
	directory, err := os.MkdirTemp("", "claude-runtime-")
	if err != nil {
		return nil, nil, nil, err
	}
	defer os.RemoveAll(directory)
	done := run([]string{claude, "-p", "/context", "--setting-sources", "", "--no-session-persistence", "--no-chrome",
		"--settings", settings, "--output-format", "stream-json", "--verbose"}, env, directory, 180*time.Second)
	if done.TimedOut {
		return nil, nil, nil, &exitError{"claude /context did not finish within 180 s"}
	}
	context, commands, tools := "", map[string]bool{}, map[string]bool{}
	if done.Code == 0 && done.Err == nil {
		context, commands, tools = ReadStream(done.Stdout)
	}
	if !strings.Contains(context, "## Context Usage") || len(commands) == 0 || len(tools) == 0 {
		return nil, nil, nil, &exitError{fmt.Sprintf("claude /context gave no table, slash commands or tools (exit %d): %s",
			done.Code, truncate(strings.TrimSpace(done.Stdout+done.Stderr), 300))}
	}
	return ListedSkills(context), commands, tools, nil
}

// ClaudeRuntime is check_claude_runtime.py.
func ClaudeRuntime(_ []string, deps Deps) int {
	fail := func(message string) int {
		fmt.Fprintln(deps.Stderr, message)
		return 1
	}
	claude, reason, err := PinnedClaude(deps)
	if err != nil {
		return fail(err.Error())
	}
	if claude == "" {
		return fail(reason + "; install the claude component's CLI first (an explicit install, installer/mise.toml)")
	}
	baselinePath := filepath.Join(deps.Root, "dotfiles/claude/.claude/settings.json")
	data, err := os.ReadFile(baselinePath)
	if err != nil {
		return fail(err.Error())
	}
	value, err := py.Loads(string(data))
	if err != nil {
		return fail(err.Error())
	}
	baseline := py.Dict(value)
	overrides := py.Dict(baseline.Value("skillOverrides"))
	skills, _, tools, err := claudeProbe(claude, baselinePath, deps)
	if err != nil {
		return fail(err.Error())
	}
	var listed []string
	for _, name := range skills {
		if !py.Equal(overrides.Value(name), "name-only") {
			listed = append(listed, name)
		}
	}
	cleared := baseline.Copy()
	cleared.Set("skillOverrides", py.NewObject())
	allSkills, commands, _, err := claudeProbe(claude, py.MustDumps(cleared, py.DumpOptions{}), deps)
	if err != nil {
		return fail(err.Error())
	}
	lost := Unreachable(overrides, allSkills, commands)
	offered := OfferedDenied(baseline, tools)
	config, org := signedInAccount(claude, deps)
	if missing := Uncovered(overrides, SyncedSkills(config, org)); len(missing) > 0 {
		fmt.Fprintf(deps.Stderr, "[check_claude_runtime] WARNING claude.ai syncs these skills, which skillOverrides "+
			"does not hide from the model: %s. Add each, under its plain and its anthropic-skills: name, to "+
			"dotfiles/claude/.claude/settings.json as user-invocable-only, or decide to keep it (docs/claude-code.md).\n",
			strings.Join(missing, ", "))
	}
	if len(listed) > 0 {
		fmt.Fprintf(deps.Stderr, "Claude Code lists these skills to the model: %s. Add each to skillOverrides in "+
			"dotfiles/claude/.claude/settings.json as user-invocable-only, or decide to keep it (docs/claude-code.md).\n",
			strings.Join(listed, ", "))
	}
	if len(lost) > 0 {
		fmt.Fprintf(deps.Stderr, "Claude Code cannot run these as /name, so user-invocable-only makes them "+
			"unreachable: %s. Set each to name-only in dotfiles/claude/.claude/settings.json (docs/claude-code.md).\n",
			strings.Join(lost, ", "))
	}
	if len(offered) > 0 {
		fmt.Fprintf(deps.Stderr, "Claude Code still offers these tools that the baseline denies: %s. Check the tool "+
			"names against this version's tools reference (docs/claude-code.md).\n", strings.Join(offered, ", "))
	}
	if len(listed) > 0 || len(lost) > 0 || len(offered) > 0 {
		return 1
	}
	fmt.Fprintf(deps.Stdout, "[check_claude_runtime] %s: the baseline lists no Claude Code skill to the model in full, "+
		"every skill it hides is a slash command, and no tool it denies is offered\n", reason)
	return 0
}
