package checks

// check_worktrunk_runtime.py: the installed wt's hooks as Claude Code and Codex call them, in a temporary repository.

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

const worktrunkBranch = "test/runtime-check"

// WithoutLaneMarkers is environ without the lane variables, the PATH entries of a lane's shims and the lane guard's
// Git config pairs (the test kit's lane_markers.without_lane_markers).
func WithoutLaneMarkers(environ []string) []string {
	env := py.NewObject()
	for _, entry := range environ {
		name, value, _ := strings.Cut(entry, "=")
		lane := false
		for _, prefix := range []string{"LOOMATIC_LANE", "DOTFILES_LANE"} {
			lane = lane || name == prefix || strings.HasPrefix(name, prefix+"_")
		}
		if !lane {
			env.Set(name, value)
		}
	}
	if path, ok := env.Value("PATH").(string); ok && env.Has("PATH") {
		var kept []string
		for _, entry := range strings.Split(path, string(os.PathListSeparator)) {
			if entry != "" {
				if info, err := os.Stat(filepath.Join(entry, "lane-shim.sh")); err == nil && info.Mode().IsRegular() {
					continue
				}
			}
			kept = append(kept, entry)
		}
		env.Set("PATH", strings.Join(kept, string(os.PathListSeparator)))
	}
	countText := py.Str(py.GetOr(env, "GIT_CONFIG_COUNT", ""))
	count := -1
	if countText != "" && strings.Trim(countText, "0123456789") == "" {
		count, _ = strconv.Atoi(countText)
	}
	if count >= 0 && count <= 1000 {
		type pair struct{ key, value *string }
		var pairs []pair
		for index := 0; index < count; index++ {
			var key, value *string
			if text, ok := env.Value(fmt.Sprintf("GIT_CONFIG_KEY_%d", index)).(string); ok {
				key = &text
			}
			if text, ok := env.Value(fmt.Sprintf("GIT_CONFIG_VALUE_%d", index)).(string); ok {
				value = &text
			}
			if key != nil && (strings.HasPrefix(*key, "hook.loomatic-lane-guard.") ||
				strings.HasPrefix(*key, "hook.dotfiles-lane-guard.")) {
				continue
			}
			pairs = append(pairs, pair{key, value})
		}
		for _, name := range env.Keys() {
			for _, prefix := range []string{"GIT_CONFIG_KEY_", "GIT_CONFIG_VALUE_"} {
				if suffix, ok := strings.CutPrefix(name, prefix); ok {
					parts := strings.Split(name, "_")
					if last := parts[len(parts)-1]; last != "" && strings.Trim(last, "0123456789") == "" {
						_ = suffix
						env.Delete(name)
					}
				}
			}
		}
		if len(pairs) > 0 {
			env.Set("GIT_CONFIG_COUNT", strconv.Itoa(len(pairs)))
			for index, item := range pairs {
				if item.key != nil {
					env.Set(fmt.Sprintf("GIT_CONFIG_KEY_%d", index), *item.key)
				}
				if item.value != nil {
					env.Set(fmt.Sprintf("GIT_CONFIG_VALUE_%d", index), *item.value)
				}
			}
		} else {
			env.Delete("GIT_CONFIG_COUNT")
		}
	}
	var out []string
	for _, name := range env.Keys() {
		out = append(out, name+"="+py.Str(env.Value(name)))
	}
	return out
}

type commandResult struct {
	code           int
	stdout, stderr string
}

func runIn(argv []string, env []string, dir, input string) (commandResult, error) {
	command := exec.Command(argv[0], argv[1:]...)
	command.Env, command.Dir = env, dir
	if input != "" {
		command.Stdin = strings.NewReader(input)
	}
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	result := commandResult{stdout: stdout.String(), stderr: stderr.String()}
	if exit, ok := err.(*exec.ExitError); ok {
		result.code = exit.ExitCode()
		return result, nil
	}
	return result, err
}

// WorktrunkRuntime is check_worktrunk_runtime.py.
func WorktrunkRuntime(_ []string, deps Deps) int {
	fail := func(format string, args ...any) int {
		fmt.Fprintf(deps.Stderr, format+"\n", args...)
		return 1
	}
	pin, err := misePin(deps.Root, "aqua:max-sixty/worktrunk")
	if err != nil {
		return fail("%v", err)
	}
	config := filepath.Join(deps.Root, "dotfiles/worktrunk/.config/worktrunk/config.toml")
	wt := deps.which("wt")
	if wt == "" {
		return fail("wt is not on PATH; install the worktrunk component's wt first (an explicit install, " +
			"installer/mise.toml)")
	}
	versionRun, err := runIn([]string{wt, "--version"}, deps.environ(), "", "")
	if err != nil || versionRun.code != 0 {
		return fail("Command '['%s', '--version']' returned non-zero exit status %d.", wt, versionRun.code)
	}
	version := strings.TrimSpace(versionRun.stdout)
	if version != "wt v"+pin {
		return fail("Installed %s differs from the pinned wt v%s", py.ReprString(version), pin)
	}
	raw, err := os.MkdirTemp("", "wt-runtime-")
	if err != nil {
		return fail("%v", err)
	}
	defer os.RemoveAll(raw)
	base, _ := filepath.EvalSymlinks(raw)
	repo := filepath.Join(base, "demo")
	if err := os.Mkdir(repo, 0o777); err != nil {
		return fail("%v", err)
	}
	env := append(WithoutLaneMarkers(deps.environ()), "GIT_CONFIG_GLOBAL="+filepath.Join(base, "gitconfig"),
		"GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid",
		"GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
	if err := os.WriteFile(filepath.Join(base, "gitconfig"), []byte("[commit]\n  gpgsign = false\n"), 0o644); err != nil {
		return fail("%v", err)
	}
	for _, argv := range [][]string{{"git", "init", "-q", "-b", "main", repo},
		{"git", "-C", repo, "commit", "-q", "--allow-empty", "-m", "fixture"}} {
		if done, err := runIn(argv, env, "", ""); err != nil || done.code != 0 {
			return fail("Command %s returned non-zero exit status %d.", py.Repr(argv), done.code)
		}
	}
	hook := func(event *py.Object) commandResult {
		payload := py.NewObject().Set("session_id", "runtime-check").Set("cwd", repo)
		payload.Update(event)
		done, _ := runIn([]string{wt, "--config", config, "config", "plugins", "claude", "hook"}, env, repo,
			py.MustDumps(payload, py.DumpOptions{}))
		return done
	}
	marker := func() string {
		done, _ := runIn([]string{"git", "-C", repo, "config", "--get", "worktrunk.state.main.marker"}, env, "", "")
		return done.stdout
	}
	results := py.NewObject()
	created := hook(py.NewObject().Set("hook_event_name", "WorktreeCreate").Set("name", worktrunkBranch))
	expected := filepath.Join(filepath.Dir(repo), "demo."+strings.ReplaceAll(worktrunkBranch, "/", "-"))
	var lines []string
	for _, line := range strings.Split(created.stdout, "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	if info, err := os.Stat(expected); created.code != 0 || len(lines) == 0 ||
		filepath.Clean(strings.TrimSpace(lines[len(lines)-1])) != expected || err != nil || !info.IsDir() {
		return fail("WorktreeCreate did not create %s: %s%s", expected, created.stdout, created.stderr)
	}
	branchRun, _ := runIn([]string{"git", "-C", expected, "branch", "--show-current"}, env, "", "")
	if branch := strings.TrimSpace(branchRun.stdout); branch != worktrunkBranch {
		return fail("WorktreeCreate checked out %s, expected %s", py.ReprString(branch), py.ReprString(worktrunkBranch))
	}
	results.Set("WorktreeCreate", filepath.Base(expected))
	entered := hook(py.NewObject().Set("hook_event_name", "PermissionRequest").Set("tool_name", "EnterWorktree").
		Set("tool_input", py.NewObject().Set("path", expected)))
	output := entered.stdout
	if output == "" {
		output = "{}"
	}
	parsed, err := py.Loads(output)
	if err != nil {
		return fail("%v", err)
	}
	decision := py.Dict(py.GetOr(py.Dict(py.GetOr(py.Dict(parsed), "hookSpecificOutput", py.NewObject())), "decision",
		py.NewObject()))
	if entered.code != 0 || !py.Equal(decision.Value("behavior"), "allow") {
		return fail("EnterWorktree into the template path was not approved: %s%s", entered.stdout, entered.stderr)
	}
	other := hook(py.NewObject().Set("hook_event_name", "PermissionRequest").Set("tool_name", "Bash").
		Set("tool_input", py.NewObject().Set("command", "true")))
	if other.code != 0 || strings.Contains(other.stdout, `"allow"`) {
		return fail("A non-worktree permission request was approved: %s%s", other.stdout, other.stderr)
	}
	results.Set("PermissionRequest", "allow only EnterWorktree")
	working := hook(py.NewObject().Set("hook_event_name", "UserPromptSubmit").Set("prompt", "fixture"))
	if working.code != 0 || !strings.Contains(marker(), "🤖") {
		return fail("Claude working marker not set: %s", working.stderr)
	}
	for _, step := range []struct{ command, marker string }{{"set 💬", "💬"}, {"clear", ""}} {
		argv := append([]string{wt, "config", "state", "marker"}, strings.Fields(step.command)...)
		if done, err := runIn(argv, env, repo, ""); err != nil || done.code != 0 {
			return fail("Command %s returned non-zero exit status %d.", py.Repr(argv), done.code)
		}
		current := marker()
		if (step.marker != "" && !strings.Contains(current, step.marker)) || (step.marker == "" && current != "") {
			return fail("Codex marker command `%s` left %s", step.command, py.ReprString(current))
		}
	}
	results.Set("markers", "claude hook and codex commands")
	removed := hook(py.NewObject().Set("hook_event_name", "WorktreeRemove").Set("worktree_path", expected))
	if _, err := os.Lstat(expected); removed.code != 0 || err == nil {
		return fail("WorktreeRemove left %s: %s%s", expected, removed.stdout, removed.stderr)
	}
	results.Set("WorktreeRemove", "removed")
	report := py.NewObject().Set("status", "PASS").Set("wt", strings.TrimPrefix(version, "wt v")).Set("checks", results)
	fmt.Fprintln(deps.Stdout, py.MustDumps(report, py.DumpOptions{Indent: 2}))
	return 0
}
