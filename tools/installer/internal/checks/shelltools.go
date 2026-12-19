package checks

// check_agent_shell_tools.py: an opt-in smoke of the agent toolbelt; fixtures only, no project-wide scans.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

// ShellTool is a tool with a version floor.
type ShellTool struct {
	Name           string
	VersionCommand []string
	VersionRegex   *regexp.Regexp
	MinimumVersion string
}

// ShellTools is the agent-shell tools with their floors, in order.
var ShellTools = []ShellTool{
	{"uv", []string{"uv", "--version"}, regexp.MustCompile(`^uv ([0-9]+\.[0-9]+\.[0-9]+)(?:\s|$)`), "0.13.9"},
	{"yq", []string{"yq", "-V"},
		regexp.MustCompile(`yq \(https://github\.com/mikefarah/yq/\) version v([0-9]+\.[0-9]+\.[0-9]+)\s*$`), "4.54.3"},
	{"shellcheck", []string{"shellcheck", "--version"}, regexp.MustCompile(`version: ([0-9]+\.[0-9]+\.[0-9]+)\s`),
		"0.11.0"},
	{"shfmt", []string{"shfmt", "--version"}, regexp.MustCompile(`^v?([0-9]+\.[0-9]+\.[0-9]+)\s*$`), "3.14.1"},
	{"actionlint", []string{"actionlint", "-version"}, regexp.MustCompile(`^([0-9]+\.[0-9]+\.[0-9]+)\s`), "1.7.12"},
	{"ast-grep", []string{"ast-grep", "--version"}, regexp.MustCompile(`^ast-grep ([0-9]+\.[0-9]+\.[0-9]+)\s*$`),
		"0.51.3"},
	{"glab", []string{"glab", "version"}, regexp.MustCompile(`^glab ([0-9]+\.[0-9]+\.[0-9]+)(?:\s|$)`), "1.131.0"},
	{"semgrep", []string{"env", "SEMGREP_ENABLE_VERSION_CHECK=0", "SEMGREP_SEND_METRICS=off", "semgrep", "--version"},
		regexp.MustCompile(`(?m)^\s*([0-9]+\.[0-9]+\.[0-9]+)\s*$`), "1.186.0"},
}

var shellSearch = []struct {
	name     string
	commands []string
}{{"ripgrep", []string{"rg"}}, {"fd", []string{"fd", "fdfind"}}, {"jq", []string{"jq"}}, {"fzf", []string{"fzf"}},
	{"gh", []string{"gh"}}}

func versionTuple(text string) []int {
	var out []int
	for _, part := range strings.Split(text, ".") {
		number, _ := strconv.Atoi(part)
		out = append(out, number)
	}
	return out
}

// AcceptedVersion is the tool's version when the output matches and it is at least the floor, else "".
func AcceptedVersion(tool ShellTool, output string) string {
	found := tool.VersionRegex.FindStringSubmatch(output)
	if found == nil {
		return ""
	}
	if slices.Compare(versionTuple(found[1]), versionTuple(tool.MinimumVersion)) >= 0 {
		return found[1]
	}
	return ""
}

type smokeError struct{ message string }

func (e *smokeError) Error() string { return e.message }

// AgentShellTools is check_agent_shell_tools.py.
func AgentShellTools(_ []string, deps Deps) (code int) {
	defer func() {
		if recovered := recover(); recovered != nil {
			if failure, ok := recovered.(*smokeError); ok {
				fmt.Fprintln(deps.Stderr, failure.message)
				code = 1
				return
			}
			panic(recovered)
		}
	}()
	fail := func(format string, args ...any) { panic(&smokeError{fmt.Sprintf(format, args...)}) }
	check := func(ok bool, what string) {
		if !ok {
			fail("AssertionError: %s", what)
		}
	}
	directory, err := os.MkdirTemp("", "agent-shell-smoke-")
	if err != nil {
		fail("%v", err)
	}
	defer os.RemoveAll(directory)
	var environment []string
	for _, entry := range deps.environ() {
		name, _, _ := strings.Cut(entry, "=")
		if !strings.Contains(name, "TOKEN") && !strings.Contains(name, "API_KEY") && !strings.Contains(name, "SECRET") {
			environment = append(environment, entry)
		}
	}
	environment = append(environment, "UV_OFFLINE=1", "UV_PYTHON_DOWNLOADS=never",
		"UV_CACHE_DIR="+filepath.Join(directory, "uv-cache"), "DO_NOT_TRACK=1", "SEMGREP_SEND_METRICS=off",
		"SEMGREP_ENABLE_VERSION_CHECK=0", "SEMGREP_SETTINGS_FILE="+filepath.Join(directory, "semgrep-settings.yml"),
		"GLAB_CONFIG_DIR="+filepath.Join(directory, "glab-config"), "GLAB_CHECK_UPDATE=false")
	which := func(name string) string {
		return hconfig.LookPath(name, lastValue(environment, "PATH"))
	}
	runChecked := func(command []string, expected int) string {
		done := run(command, environment, directory, 90*time.Second)
		if done.Err != nil || done.TimedOut || done.Code != expected {
			stderr := done.Stderr
			if len(stderr) > 1500 {
				stderr = stderr[len(stderr)-1500:]
			}
			fail("%s smoke exit %d, expected %d: %s", command[0], done.Code, expected, stderr)
		}
		return done.Stdout
	}
	loads := func(text string) any {
		value, err := py.Loads(text)
		if err != nil {
			fail("JSONDecodeError: %v", err)
		}
		return value
	}
	results := []any{}
	for _, search := range shellSearch {
		command := ""
		for _, name := range search.commands {
			if command = which(name); command != "" {
				break
			}
		}
		if command == "" {
			fail("Required command missing from PATH: %s", search.name)
		}
		results = append(results, py.NewObject().Set("tool", search.name).Set("path", command).Set("status", "PRESENT"))
	}
	for _, tool := range ShellTools {
		command := which(tool.Name)
		if command == "" {
			if tool.Name == "semgrep" {
				results = append(results, py.NewObject().Set("tool", tool.Name).Set("status", "optional-absent"))
				continue
			}
			fail("Required command missing from PATH: %s", tool.Name)
		}
		probe := slices.Clone(tool.VersionCommand)
		index := 0
		if probe[0] == "env" {
			index = 1
			for strings.Contains(probe[index], "=") {
				index++
			}
		}
		argv := append(append(append([]string{}, probe[:index]...), command), probe[index+1:]...)
		version := strings.TrimSpace(runChecked(argv, 0))
		accepted := AcceptedVersion(tool, version)
		if accepted == "" {
			fail("Wrong version or implementation for %s: %s", tool.Name, version)
		}
		results = append(results, py.NewObject().Set("tool", tool.Name).Set("path", command).Set("version", accepted).
			Set("status", "PASS"))
	}
	write := func(path, text string) {
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			fail("%v", err)
		}
	}
	tree := filepath.Join(directory, "tree")
	if err := os.MkdirAll(filepath.Join(tree, "src/handlers"), 0o777); err != nil {
		fail("%v", err)
	}
	write(filepath.Join(tree, "src/handlers/user_controller.py"), "def handle(user):\n    return user\n")
	write(filepath.Join(tree, "README.md"), "fixture\n")
	rg := strings.Fields(runChecked([]string{"rg", "-l", "def handle", tree}, 0))
	check(len(rg) == 1 && rg[0] == filepath.Join(tree, "src/handlers/user_controller.py"), py.Repr(rg))
	fd := which("fd")
	if fd == "" {
		fd = "fdfind"
	}
	listing := runChecked([]string{fd, "-t", "f", ".", tree}, 0)
	ranked, _ := runIn([]string{"fzf", "--filter", "usrctl", "--scheme=path"}, environment, directory, listing)
	first := strings.Split(ranked.stdout, "\n")[0]
	check(ranked.code == 0 && strings.HasSuffix(first, "user_controller.py"), "fzf ranking")
	jsonFixture := filepath.Join(directory, "fixture.json")
	write(jsonFixture, `{"items": ["one", "two"]}`)
	check(py.Equal(loads(runChecked([]string{"jq", "-c", "{n: .items | length}", jsonFixture}, 0)),
		py.NewObject().Set("n", int64(2))), "jq")
	runChecked([]string{"gh", "--version"}, 0)
	python := hconfig.BootstrapPython(lastValue(environment, "PATH"))
	if python == "" {
		fail("uv venv needs a python3 3.11+ on PATH")
	}
	runChecked([]string{"uv", "venv", "--offline", "--no-project", "--python", python, filepath.Join(directory, "venv")}, 0)
	_, err = os.Lstat(filepath.Join(directory, "venv/bin/python"))
	check(err == nil, "venv python")
	fixture := filepath.Join(directory, "config.yml")
	write(fixture, "enabled: true\nname: \"false\"\nitems: [one, two]\n")
	check(py.Equal(loads(runChecked([]string{"yq", "-o=json", ".", fixture}, 0)),
		py.NewObject().Set("enabled", true).Set("name", "false").Set("items", []any{"one", "two"})), "yq")
	script := filepath.Join(directory, "example.sh")
	write(script, "#!/bin/sh\nvalue=\"hello\"\nprintf \"%s\\n\" \"$value\"\n")
	check(len(py.Iter(py.Dict(loads(runChecked([]string{"shellcheck", "--format=json1", script}, 0))).Value("comments"))) == 0,
		"shellcheck clean")
	write(script, "#!/bin/sh\nvalue=$1\necho $value\n")
	found := false
	for _, item := range py.Iter(py.Dict(loads(runChecked([]string{"shellcheck", "--format=json1", script}, 1))).Value("comments")) {
		found = found || py.Equal(py.Dict(item).Value("code"), int64(2086))
	}
	check(found, "shellcheck SC2086")
	write(script, "if true;then\necho ok\nfi\n")
	check(strings.Contains(runChecked([]string{"shfmt", "-d", script}, 1), "+if true; then"), "shfmt diff")
	write(script, "if true; then\n\techo ok\nfi\n")
	check(runChecked([]string{"shfmt", "-d", script}, 0) == "", "shfmt clean")
	source := filepath.Join(directory, "structural.py")
	write(source, "def fixture(value):\n    return eval(value)\n")
	pattern := []string{"ast-grep", "run", "--pattern", "eval($X)", "--lang", "python", "--json=compact", source}
	var names []string
	for _, match := range py.Iter(loads(runChecked(pattern, 0))) {
		variables := py.Dict(py.Dict(py.Dict(py.Dict(match).Value("metaVariables")).Value("single")).Value("X"))
		names = append(names, py.Str(variables.Value("text")))
	}
	check(len(names) == 1 && names[0] == "value", "ast-grep match")
	write(source, "def fixture(value):\n    return str(value)\n")
	check(len(py.Iter(loads(runChecked(pattern, 1)))) == 0, "ast-grep no match")
	workflow := filepath.Join(directory, "workflow.yml")
	text := "name: fixture\non: push\njobs:\n  check:\n    runs-on: ubuntu-latest\n    steps:\n      - run: printf \"ok\\n\"\n"
	write(workflow, text)
	lint := []string{"actionlint", "-no-color", "-format", "{{json .}}", workflow}
	check(!py.Truthy(loads(runChecked(lint, 0))), "actionlint clean")
	write(workflow, strings.Replace(text, `printf "ok\n"`, `echo "${{ invalid_context.value }}"`, 1))
	check(py.Truthy(loads(runChecked(lint, 1))), "actionlint finding")
	completion := runChecked([]string{"glab", "completion", "-s", "bash"}, 0)
	completionFile := filepath.Join(directory, "glab-completion.sh")
	write(completionFile, completion)
	runChecked([]string{"bash", "-n", completionFile}, 0)
	if which("semgrep") != "" {
		rules := filepath.Join(directory, "rules.yml")
		write(rules, "rules:\n  - id: fixture-eval\n    languages: [python]\n    message: fixture marker\n    severity: "+
			"WARNING\n    pattern: eval(...)\n")
		target := filepath.Join(directory, "fixture.py")
		scan := []string{"semgrep", "scan", "--config", rules, "--json", "--metrics", "off", "--disable-version-check",
			"--no-git-ignore", target}
		write(target, "def fixture(value):\n    return eval(value)\n")
		report := py.Dict(loads(runChecked(scan, 0)))
		check(len(py.Iter(report.Value("results"))) == 1 && !py.Truthy(report.Value("errors")), "semgrep finding")
		write(target, "def fixture(value):\n    return str(value)\n")
		report = py.Dict(loads(runChecked(scan, 0)))
		check(!py.Truthy(report.Value("results")) && !py.Truthy(report.Value("errors")), "semgrep clean")
	}
	report := py.NewObject().Set("scope", "local temporary fixtures; no model calls or authentication").
		Set("tools", results)
	fmt.Fprintln(deps.Stdout, py.MustDumps(report, py.DumpOptions{Indent: 2}))
	return 0
}

func lastValue(environ []string, name string) string {
	for index := len(environ) - 1; index >= 0; index-- {
		if value, ok := strings.CutPrefix(environ[index], name+"="); ok {
			return value
		}
	}
	return ""
}
