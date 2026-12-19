// Package verify is `sync.py verify`: the installed-runtime probes of installer/checks, with --live the live ones
// (the Python's verify.py). The probes ported to Go (installer/internal/checks) run as `<this binary> check NAME`; the
// ones that stay Python until their unit's port (check_herdr_runtime.py, check_provider_smoke.py, the Codex adapters)
// run on the first python3 3.11+ on PATH, and are skipped (never passing) without one; the Pi probes run on node.
package verify

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/whirmill/loomatic/internal/cli"
	"github.com/whirmill/loomatic/tools/installer/internal/checks"
	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
	"github.com/whirmill/loomatic/tools/installer/internal/paths"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

const (
	Prefix    = "[verify] "
	Failed    = Prefix + "FAILED "
	Retry     = Prefix + "RETRY "
	Flaky     = Prefix + "FLAKY "
	FlakyEnd  = " (failed once, passed on retry)"
	CIRefusal = 3
	engine    = "installer/lib/loomatic_installer/"
	checksDir = "installer/checks/"
	// Description is the command's description.
	Description = "`sync.py verify`: the installed-runtime probes of installer/checks (7f), with --live the live ones " +
		"(stage 15)."
)

// Deps is what a run reads from its process.
type Deps struct {
	Root           string
	Self           string // this binary, which runs the Go probes (`Self check NAME`)
	Home           string // "": $HOME
	Environ        []string
	Stdout, Stderr io.Writer
	// Python is the interpreter of the Python probes ("": hconfig.BootstrapPython on Environ's PATH).
	Python string
	// Runtime overrides the Go probes' queries (tests): nil for the real ones.
	PinnedClaude          func() (bool, string)
	MissingRexCLI         func() string
	ProviderTerminalCheck func(name string) string
}

var (
	harnessConfig = []string{engine + "harness_config.py", engine + "harness/"}
	// laneEngine is the lane engine `lane` runs and the packages it imports, with the one binary's entry (#310).
	laneEngine = loomuxPackages("lane", "lanesession", "heavy", "job", "provider", "pty", "pyjson", "shared")
	// muxJob is loomux-job, which Pi's job_wait runs: the dispatcher, the job and service cores, the runners and the
	// providers they use.
	muxJob = loomuxPackages("dispatch", "job", "service", "entries", "provider", "pty", "pyjson", "shared")
	// mux is the mux component's sources both backends' checks cover: not gitff, the fakes or the documentation.
	mux = append(loomuxPackages("autoname", "dispatch", "entries", "heavy", "job", "lane", "lanesession", "notify",
		"provider", "pty", "pyjson", "service", "shared", "smoke"), "skills/orchestration/")
)

// loomuxPackages is the loomux binary's entry (tools/loomux/cmd/loomux/), then the unit's packages named
// (tools/loomux/internal/<name>/).
func loomuxPackages(names ...string) []string {
	out := []string{"tools/loomux/cmd/loomux/"}
	for _, name := range names {
		out = append(out, "tools/loomux/internal/"+name+"/")
	}
	return out
}

func join(parts ...[]string) []string {
	var out []string
	for _, part := range parts {
		out = append(out, part...)
	}
	return out
}

// Entry is a probe's selection: the path prefixes and the words of a pin-file diff that call for it.
type Entry struct {
	Name     string
	Prefixes []string
	Words    []string
}

// Runtime is the runtime probes in order.
var Runtime = []Entry{
	{"pi", join([]string{"dotfiles/pi/", "pi-packages/", "skills/", "contracts/", "tools/engram/cmd/",
		"tools/engram/internal/memory/", "tools/engram/internal/hook/", "tools/engram/internal/pyjson/"},
		laneEngine, muxJob,
		[]string{checksDir + "check_pi_", engine + "pi_config.py", engine + "skill_selection.py",
			"tests/pi-testkit/pi_sdk.mjs", "tests/pi-testkit/lane_markers.mjs", "tools/helpers/bin/safe-run"},
		harnessConfig), []string{"pi-coding-agent"}},
	{"claude", join([]string{"dotfiles/claude/", "skills/", "contracts/", engine + "claude_config.py",
		engine + "skill_selection.py", checksDir + "check_claude_runtime.py"}, harnessConfig),
		[]string{"claude-code"}},
	{"worktrunk", join([]string{"dotfiles/worktrunk/", engine + "worktrunk_config.py",
		checksDir + "check_worktrunk_runtime.py", "tests/testkit/src/lane_markers.py", "tools/helpers/cmd/wt-hydrate/",
		"tools/helpers/internal/wthydrate/"},
		harnessConfig), []string{"worktrunk"}},
	{"herdr", join([]string{"dotfiles/herdr/"}, mux, []string{"tools/loomux/herdr-plugins/",
		"tools/helpers/cmd/via-egress/", "tools/helpers/internal/viaegress/", checksDir + "check_herdr_runtime.py", checksDir + "check_provider_smoke.py",
		checksDir + "checkout_loomux.py"},
		harnessConfig), []string{"herdr"}},
	{"antigravity", join([]string{"dotfiles/antigravity/", "skills/", engine + "antigravity_config.py",
		engine + "skill_selection.py", checksDir + "check_antigravity_runtime.py"}, harnessConfig),
		[]string{"antigravity", "antigravity-cli"}},
	{"rex", join([]string{"dotfiles/rex/"}, mux, []string{"tools/helpers/bin/rex", "tools/helpers/cmd/rex-app-settings/",
		"tools/helpers/internal/rexappsettings/", engine + "rex_", checksDir + "check_rex_runtime.py"}, harnessConfig), []string{"rex"}},
}

// LiveOnly is the components with a live probe only.
var LiveOnly = []Entry{{"codex", join([]string{"dotfiles/codex/", "skills/", "contracts/",
	engine + "codex_source_inventory.py", engine + "render_codex_config.py", engine + "skill_selection.py",
	engine + "bootstrap_app/codex.py", "tests/repo/check_codex_", "tests/repo/codex_prompt_skills.py",
	checksDir + "check_codex_", checksDir + "codex_live.py"}, harnessConfig), []string{"codex"}}}

// Live is component -> its live probes, in order.
var Live = []struct {
	Name   string
	Probes [][]string
}{
	{"claude", [][]string{{"check_claude_auth.py"}}},
	{"pi", [][]string{{"check_pi_credentials.py"}}},
	{"codex", [][]string{{"check_codex_agents.py", "--runtime-models"}, {"check_codex_plugins.py"},
		{"check_codex_skills.py"}}},
	{"herdr", [][]string{{"check_provider_smoke.py", "--provider", "herdr", "--write"}}},
	{"rex", [][]string{{"check_provider_smoke.py", "--provider", "rex", "--write"}}},
}

// livePaths: check_provider_smoke.py imports checkout_loomux.py (the loomux binary built from the checkout).
var livePaths = map[string][]string{"claude": {checksDir + "check_claude_auth.py"},
	"rex": {checksDir + "check_provider_smoke.py", checksDir + "checkout_loomux.py"}}

// Backends is the multiplexer backends' probes.
var Backends = []string{"rex", "herdr"}

var (
	pinFiles = []string{"installer/manifest.toml", "installer/mise.toml"}
	commands = map[string]string{"worktrunk": "wt", "antigravity": "agy"}
	piChecks = []string{"check_pi_runtime.mjs", "check_pi_packages.mjs", "check_pi_engram_extension.mjs",
		"check_pi_render.mjs", "check_pi_background.mjs"}
	profileName = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
)

// LiveTable is the live probes' selection table: Runtime's and LiveOnly's entries with livePaths added.
func LiveTable() []Entry {
	var out []Entry
	for _, entry := range append(slices.Clone(Runtime), LiveOnly...) {
		for _, live := range Live {
			if live.Name == entry.Name {
				out = append(out, Entry{entry.Name, append(slices.Clone(entry.Prefixes), livePaths[entry.Name]...),
					entry.Words})
			}
		}
	}
	return out
}

// Retries is whether a failure gets its one retry, and what passed only on it.
type Retries struct {
	Enabled bool
	Flaky   []string
}

// FlakySummary is the closing FLAKY lines.
func FlakySummary(flaky []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, name := range flaky {
		if !seen[name] {
			seen[name] = true
			out = append(out, Flaky+name+FlakyEnd)
		}
	}
	return out
}

// ProbeEnvironment is the probes' environment (the notice under loomux's name and its former one, read for one release,
// #310).
func ProbeEnvironment(environ []string) []string {
	return append(slices.Clone(environ), "PYTHONDONTWRITEBYTECODE=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"LOOMATIC_REX_AGENT_SETUP=0", "LOOMATIC_HERDR_AGENT_SETUP=0", "LOOMUX_NOTICE_TTY=none", "MUX_NOTICE_TTY=none")
}

// CheckName is a probe's label: its script's file name (the whole command without one).
func CheckName(command []string) string {
	for _, arg := range command[1:] {
		if strings.HasSuffix(arg, ".py") || strings.HasSuffix(arg, ".mjs") {
			return filepath.Base(arg)
		}
	}
	return strings.Join(command, " ")
}

// ProbeFailed is a failed probe (after its retry), or git failing to list the changes.
type ProbeFailed struct {
	Command []string
	Code    int
	Stderr  string
}

func (e *ProbeFailed) Error() string {
	return fmt.Sprintf("Command %s returned non-zero exit status %d.", py.Repr(e.Command), e.Code)
}

type runner struct {
	deps    Deps
	env     []string
	retries *Retries
	out     io.Writer
	err     io.Writer
}

func (r *runner) lookup(name string) (string, bool) {
	return paths.MapEnviron(environMap(r.deps.Environ))(name)
}

func environMap(environ []string) map[string]string {
	out := map[string]string{}
	for _, entry := range environ {
		name, value, _ := strings.Cut(entry, "=")
		out[name] = value
	}
	return out
}

func (r *runner) which(name string) string {
	value, _ := r.lookup("PATH")
	return hconfig.LookPath(name, value)
}

// changedPaths is ChangedPaths and runProbe, when set, replaces run whole (variables: the suites' stand-ins for
// the Python's patches of changed_paths and run).
var (
	changedPaths = ChangedPaths
	runProbe     func(r *runner, command []string, quiet bool) error
)

// run is a probe; with enabled retries a failure is retried once at once.
func (r *runner) run(command []string, quiet bool) error {
	if runProbe != nil {
		return runProbe(r, command, quiet)
	}
	attempt := func() int {
		process := exec.Command(command[0], command[1:]...)
		process.Dir, process.Env = r.deps.Root, r.env
		var stdout, stderr strings.Builder
		if quiet {
			process.Stdout, process.Stderr = &stdout, &stderr
		} else {
			process.Stdout, process.Stderr = r.out, r.err
		}
		err := process.Run()
		code := 0
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code = exit.ExitCode()
		} else if err != nil {
			fmt.Fprintf(r.err, "%v\n", err)
			code = 1
		}
		if quiet && code != 0 {
			io.WriteString(r.out, stdout.String())
			io.WriteString(r.err, stderr.String())
		}
		return code
	}
	fmt.Fprintf(r.out, "%sRunning: %s\n", Prefix, strings.Join(command, " "))
	code := attempt()
	if code != 0 && r.retries != nil && r.retries.Enabled {
		name := CheckName(command)
		fmt.Fprintf(r.out, "%s%s (exit %d); retrying it once\n", Retry, name, code)
		code = attempt()
		if code == 0 {
			r.retries.Flaky = append(r.retries.Flaky, name)
			fmt.Fprintf(r.out, "%spassed %s on retry\n", Prefix, name)
		}
	}
	if code != 0 {
		fmt.Fprintf(r.out, "%s%s (exit %d)\n", Failed, CheckName(command), code)
		return &ProbeFailed{Command: command, Code: code}
	}
	return nil
}

// probeCommand is a probe's command line: a Go probe through this binary, a Python one on python3 ("" when there is
// none).
func (r *runner) probeCommand(script string, arguments ...string) []string {
	if _, ok := checks.Probes[script]; ok {
		return append([]string{r.deps.Self, "check", filepath.Join(r.deps.Root, checksDir, script)}, arguments...)
	}
	python := r.deps.Python
	if python == "" {
		path, _ := r.lookup("PATH")
		python = hconfig.BootstrapPython(path)
	}
	if python == "" {
		return nil
	}
	return append([]string{python, filepath.Join(r.deps.Root, checksDir, script)}, arguments...)
}

// InstallRecord is this home's install record (format 1), nil when missing or unreadable.
func InstallRecord(home string) *py.Object {
	data, err := os.ReadFile(filepath.Join(home, paths.InstallRecord))
	if err != nil {
		return nil
	}
	value, err := py.Loads(string(data))
	record, ok := value.(*py.Object)
	if err != nil || !ok || !py.Equal(record.Value("format"), int64(1)) {
		return nil
	}
	return record
}

// HomeComponents is the components the record lists; nil without a readable record.
func HomeComponents(home string) map[string]bool {
	record := InstallRecord(home)
	if record == nil {
		return nil
	}
	out := map[string]bool{}
	if py.Truthy(record.Value("components")) {
		for _, name := range py.Iter(record.Value("components")) {
			if text, ok := name.(string); ok {
				out[text] = true
			}
		}
	}
	return out
}

// HomeBackends is the multiplexer backends this home has, from its install record; nil without one.
func HomeBackends(home, root string) map[string]bool {
	record := InstallRecord(home)
	if record == nil {
		return nil
	}
	found := map[string]bool{}
	if py.Truthy(record.Value("components")) {
		for _, name := range py.Iter(record.Value("components")) {
			if text, ok := name.(string); ok && slices.Contains(Backends, text) {
				found[text] = true
			}
		}
	}
	if profile, ok := record.Value("profile").(string); ok && profileName.MatchString(profile) {
		if data, err := os.ReadFile(filepath.Join(root, "installer/profiles", profile+".toml")); err == nil {
			if table, err := py.LoadsTOML(string(data)); err == nil {
				if backend, ok := table.Value("mux_backend").(string); ok && slices.Contains(Backends, backend) {
					found[backend] = true
				}
			}
		}
	}
	return found
}

// Changes is the changed paths and the pin files' diff.
type Changes struct {
	Paths []string
	Diff  string
}

// ChangedPaths is the paths changed since the merge base of ref and HEAD (uncommitted and untracked included) and
// the pin files' diff; with HEAD at that base, since HEAD's first parent.
func ChangedPaths(root, ref string) (*Changes, error) {
	git := []string{"git", "-C", root, "-c", "core.quotePath=false"}
	out := func(args ...string) (string, error) {
		command := exec.Command(git[0], append(git[1:], args...)...)
		var stdout, stderr strings.Builder
		command.Stdout, command.Stderr = &stdout, &stderr
		if err := command.Run(); err != nil {
			code := 1
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				code = exit.ExitCode()
			}
			return "", &ProbeFailed{Command: append(slices.Clone(git), args...), Code: code, Stderr: stderr.String()}
		}
		return stdout.String(), nil
	}
	base, err := out("merge-base", ref, "HEAD")
	if err != nil {
		return nil, err
	}
	base = strings.TrimSpace(base)
	head, err := out("rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	if base == strings.TrimSpace(head) {
		if parent, err := out("rev-parse", "--verify", "--quiet", "HEAD^1"); err == nil && strings.TrimSpace(parent) != "" {
			base = strings.TrimSpace(parent)
		}
	}
	names := map[string]bool{}
	for _, args := range [][]string{{"diff", "--name-only", "-z", base}, {"ls-files", "-z", "--others",
		"--exclude-standard"}} {
		listed, err := out(args...)
		if err != nil {
			return nil, err
		}
		for _, name := range strings.Split(listed, "\x00") {
			if name != "" {
				names[name] = true
			}
		}
	}
	diff, err := out(append([]string{"diff", base, "--"}, pinFiles...)...)
	if err != nil {
		return nil, err
	}
	var paths []string
	for name := range names {
		paths = append(paths, name)
	}
	sort.Strings(paths)
	return &Changes{paths, diff}, nil
}

// wordMentioned reports a whole-word (no word character or "-" around it) mention of word in line.
func wordMentioned(line, word string) bool {
	isWord := func(r rune) bool { return r == '_' || r == '-' || unicode.IsLetter(r) || unicode.IsDigit(r) }
	for start := 0; ; {
		index := strings.Index(line[start:], word)
		if index < 0 {
			return false
		}
		index += start
		end := index + len(word)
		before, after := ' ', ' '
		if index > 0 {
			before = []rune(line[:index])[len([]rune(line[:index]))-1]
		}
		if end < len(line) {
			after = []rune(line[end:])[0]
		}
		if !isWord(before) && !isWord(after) {
			return true
		}
		start = index + 1
	}
}

// Selected is the probes of table the changed paths (or a pin-file diff naming the tool) call for.
func Selected(changes *Changes, table []Entry) []string {
	var lines []string
	for _, line := range strings.Split(strings.ReplaceAll(changes.Diff, "\r\n", "\n"), "\n") {
		if line != "" && (line[0] == '+' || line[0] == '-') && !strings.HasPrefix(line, "+++") &&
			!strings.HasPrefix(line, "---") {
			lines = append(lines, line)
		}
	}
	var out []string
	for _, entry := range table {
		hit := false
		for _, line := range lines {
			for _, word := range entry.Words {
				hit = hit || wordMentioned(line, word)
			}
		}
		for _, path := range changes.Paths {
			for _, prefix := range entry.Prefixes {
				hit = hit || strings.HasPrefix(path, prefix)
			}
		}
		if hit {
			out = append(out, entry.Name)
		}
	}
	return out
}

func (r *runner) pinnedClaude() (bool, string) {
	if r.deps.PinnedClaude != nil {
		return r.deps.PinnedClaude()
	}
	claude, reason, err := checks.PinnedClaude(r.checkDeps())
	if err != nil {
		return false, err.Error()
	}
	return claude != "", reason
}

func (r *runner) missingRexCLI() string {
	if r.deps.MissingRexCLI != nil {
		return r.deps.MissingRexCLI()
	}
	return checks.MissingRexCLI("", r.checkDeps())
}

func (r *runner) checkDeps() checks.Deps {
	return checks.Deps{Root: r.deps.Root, Stdout: r.out, Stderr: r.err, Environ: r.deps.Environ}
}

// providerTerminalReason is the provider smoke's terminal guard (check_provider_smoke.py, which stays Python).
func (r *runner) providerTerminalReason(name string) string {
	if r.deps.ProviderTerminalCheck != nil {
		return r.deps.ProviderTerminalCheck(name)
	}
	python := r.deps.Python
	if python == "" {
		path, _ := r.lookup("PATH")
		python = hconfig.BootstrapPython(path)
	}
	if python == "" {
		return "python3 3.11+ is not on PATH (check_provider_smoke.py, the live provider probe, stays Python)"
	}
	code := "import os, sys\nsys.dont_write_bytecode = True\nsys.path.insert(0, sys.argv[1])\n" +
		"from check_provider_smoke import provider_write_terminal_reason as reason\n" +
		"print(reason(sys.argv[2], os.environ) or '')\n"
	command := exec.Command(python, "-c", code, filepath.Join(r.deps.Root, checksDir), name)
	command.Env = r.deps.Environ
	output, err := command.Output()
	if err != nil {
		return fmt.Sprintf("check_provider_smoke.py's terminal guard failed (%v)", err)
	}
	return strings.TrimSpace(string(output))
}

// RuntimeChecks is the probes the changes since ref need (every one when ref is ""), then with live the live
// ones; (passed, skipped).
func (r *runner) RuntimeChecks(ref string, live bool) ([]string, []string, error) {
	var passed, skipped []string
	home := r.deps.Home
	backends := HomeBackends(home, r.deps.Root)
	var changes *Changes
	if ref != "" {
		var err error
		if changes, err = changedPaths(r.deps.Root, ref); err != nil {
			return nil, nil, err
		}
	}
	var names []string
	if changes != nil {
		names = Selected(changes, Runtime)
	} else {
		for _, entry := range Runtime {
			names = append(names, entry.Name)
		}
	}
	skip := func(name, line string) {
		fmt.Fprintln(r.out, Prefix+line)
		skipped = append(skipped, name)
	}
	for _, name := range names {
		if slices.Contains(Backends, name) && backends != nil && !backends[name] {
			skip(name, fmt.Sprintf("Skipped %s runtime check: this home's install record has no %s backend", name, name))
			continue
		}
		command := commands[name]
		if command == "" {
			command = name
		}
		switch {
		case name == "pi":
			if r.which("node") == "" || r.which("pi") == "" {
				skip(name, "Skipped Pi runtime checks: node or pi is not installed")
				continue
			}
			for _, check := range piChecks {
				if err := r.run([]string{"node", filepath.Join(r.deps.Root, checksDir, check)}, true); err != nil {
					return nil, nil, err
				}
			}
		case name == "claude":
			if ok, reason := r.pinnedClaude(); !ok {
				skip(name, "Skipped check_claude_runtime.py: "+reason)
				continue
			}
			if err := r.run(r.probeCommand("check_claude_runtime.py"), false); err != nil {
				return nil, nil, err
			}
		case name == "rex" && r.which("rex") != "" && r.missingRexCLI() != "":
			skip(name, "Skipped check_rex_runtime.py: "+r.missingRexCLI())
			continue
		case r.which(command) == "":
			skip(name, fmt.Sprintf("Skipped %s runtime check: %s is not installed", name, command))
			continue
		default:
			probe := r.probeCommand("check_" + name + "_runtime.py")
			if probe == nil {
				skip(name, fmt.Sprintf("Skipped %s runtime check: python3 3.11+ is not on PATH (check_%s_runtime.py "+
					"stays Python until its unit's Go port)", name, name))
				continue
			}
			if err := r.run(probe, false); err != nil {
				return nil, nil, err
			}
		}
		passed = append(passed, name)
	}
	if live {
		if err := r.liveChecks(changes, home, backends, &passed, &skipped); err != nil {
			return nil, nil, err
		}
	}
	fmt.Fprintln(r.out, RuntimeSummary(ref, passed, skipped))
	return passed, skipped, nil
}

// LiveReason is why component name's live probes do not run on this home ("": they run).
func (r *runner) LiveReason(name string, components, backends map[string]bool) string {
	if slices.Contains(Backends, name) {
		switch {
		case backends == nil:
			return "this home has no install record naming its components"
		case !backends[name]:
			return "this home's install record has no " + name + " backend"
		}
		if name == "rex" && r.which("rex") != "" {
			if why := r.missingRexCLI(); why != "" {
				return why
			}
		}
		if why := r.providerTerminalReason(name); why != "" {
			return why
		}
	} else if components == nil {
		return "this home has no install record naming its components"
	} else if !components[name] {
		return "this home's install record does not select the " + name + " component"
	}
	if r.which(name) == "" {
		return name + " is not installed"
	}
	return ""
}

func (r *runner) liveChecks(changes *Changes, home string, backends map[string]bool, passed, skipped *[]string) error {
	var names []string
	if changes != nil {
		names = Selected(changes, LiveTable())
	} else {
		for _, entry := range Live {
			names = append(names, entry.Name)
		}
	}
	components := HomeComponents(home)
	for _, entry := range Live {
		if !slices.Contains(names, entry.Name) {
			continue
		}
		label := entry.Name + " live"
		if entry.Name == "codex" {
			label = entry.Name
		}
		if why := r.LiveReason(entry.Name, components, backends); why != "" {
			fmt.Fprintf(r.out, "%sSkipped %s live check: %s\n", Prefix, entry.Name, why)
			*skipped = append(*skipped, label)
			continue
		}
		var commands [][]string
		for _, probe := range entry.Probes {
			command := r.probeCommand(probe[0], probe[1:]...)
			if command == nil {
				break
			}
			commands = append(commands, command)
		}
		if len(commands) != len(entry.Probes) {
			fmt.Fprintf(r.out, "%sSkipped %s live check: python3 3.11+ is not on PATH (%s stays Python until its unit's "+
				"Go port)\n", Prefix, entry.Name, entry.Probes[0][0])
			*skipped = append(*skipped, label)
			continue
		}
		for _, command := range commands {
			if err := r.run(command, false); err != nil {
				return err
			}
		}
		*passed = append(*passed, label)
	}
	return nil
}

// RuntimeSummary is the runtime line.
func RuntimeSummary(ref string, passed, skipped []string) string {
	scope := ""
	if ref != "" {
		scope = " for paths changed since " + ref
	}
	if len(passed) == 0 && len(skipped) == 0 {
		return Prefix + "No runtime checks selected" + scope
	}
	ran := "none ran"
	if len(passed) > 0 {
		ran = "passed: " + strings.Join(passed, ", ")
	}
	rest := ""
	if len(skipped) > 0 {
		rest = "; skipped (not passing): " + strings.Join(skipped, ", ")
	}
	return Prefix + "Runtime checks" + scope + ": " + ran + rest
}

// Summary is the closing line; passed nil: it failed (at failed, else "it did not finish").
func Summary(passed, skipped []string, finished bool, failed string) string {
	if !finished {
		if failed != "" {
			return Prefix + "FAILED at " + failed
		}
		return Prefix + "FAILED (it did not finish)"
	}
	if len(passed) > 0 || len(skipped) > 0 {
		ran := "none"
		if len(passed) > 0 {
			ran = strings.Join(passed, ", ")
		}
		rest := ""
		if len(skipped) > 0 {
			rest = "; skipped (not passing): " + strings.Join(skipped, ", ")
		}
		return Prefix + "passed (runtime checks passed: " + ran + rest + ")"
	}
	return Prefix + "passed (no runtime check selected)"
}

// Main is `sync.py verify [--changed [REF]] [--no-retry] [--live]`.
func Main(argv []string, prog string, deps Deps) int {
	parser := cli.New(prog, Description)
	parser.Stdout, parser.Stderr = deps.Stdout, deps.Stderr
	var changed string
	var noRetry, live bool
	changedOption := parser.OptionalValue(&changed, "origin/main", "only the probes the changes since REF call for "+
		"(default origin/main); without it, every probe", "--changed").Metavar("REF")
	parser.Flag(&noRetry, "fail on a probe's first failure (no retry)", "--no-retry")
	parser.Flag(&live, "also the live probes, on a workstation only (refused when CI or GITHUB_ACTIONS is set): "+
		"provider smoke with --write on its running server (never started), claude auth status, Pi's local "+
		"credentials and the Codex diagnostics, for the components this home has", "--live")
	if code, ok := parser.Run(argv); !ok {
		return code
	}
	if deps.Environ == nil {
		deps.Environ = os.Environ()
	}
	environ := environMap(deps.Environ)
	if live {
		_, ci := environ["CI"]
		_, actions := environ["GITHUB_ACTIONS"]
		if ci || actions {
			fmt.Fprintf(deps.Stderr, "%srefusing --live: CI or GITHUB_ACTIONS is set (%s --live runs on a workstation "+
				"only; bare verify is the CI one)\n", Prefix, prog)
			return CIRefusal
		}
	}
	if deps.Home == "" {
		deps.Home = environ["HOME"]
		if deps.Home == "" {
			deps.Home, _ = os.UserHomeDir()
		}
	}
	ref := "" // an empty REF, as Python's falsy one, selects every probe
	if changedOption.Given() {
		ref = changed
	}
	retries := &Retries{Enabled: !noRetry}
	r := &runner{deps: deps, env: ProbeEnvironment(deps.Environ), retries: retries, out: deps.Stdout, err: deps.Stderr}
	closing := Summary(nil, nil, false, "")
	code := func() int {
		passed, skipped, err := r.RuntimeChecks(ref, live)
		if err != nil {
			var failed *ProbeFailed
			if errors.As(err, &failed) && failed.Command[0] == "git" {
				detail := strings.TrimSpace(failed.Stderr)
				if detail == "" {
					detail = failed.Error()
				}
				fmt.Fprintf(deps.Stderr, "%scannot list the changes since %s: %s\n", Prefix, ref, detail)
				closing = Summary(nil, nil, false, "the changes since "+ref)
				return 2
			}
			if errors.As(err, &failed) {
				closing = Summary(nil, nil, false, CheckName(failed.Command))
				return 1
			}
			fmt.Fprintln(deps.Stderr, err)
			return 1
		}
		closing = Summary(passed, skipped, true, "")
		return 0
	}()
	for _, line := range FlakySummary(retries.Flaky) {
		fmt.Fprintln(deps.Stdout, line)
	}
	fmt.Fprintln(deps.Stdout, closing)
	return code
}
