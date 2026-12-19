// Package verify is `installer/sync verify`: the installed-runtime probes, with --live the live ones. Loomatic's own
// probes are Go (tools/installer/internal/checks), run as `<this binary> check NAME` under their former script names,
// the Codex live diagnostics included (#311: no probe runs a Python); the Pi and GPU kit probes (installer/checks/*.mjs)
// run on node.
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
	"github.com/whirmill/loomatic/tools/installer/internal/engramcfg"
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
	engine    = "tools/installer/internal/" // the installer's packages
	checksDir = "installer/checks/"
	// jsonValues is the shared JSON values package (internal/jsonvalue) that replaced loomux's and engram's own pyjson
	// copies: it calls for the checks they did.
	jsonValues = "internal/jsonvalue/"
	// Description is the command's description.
	Description = "`installer/sync verify`: the installed-runtime probes of installer/checks (7f), with --live the live ones " +
		"(stage 15)."
)

// Deps is what a run reads from its process.
type Deps struct {
	Root           string
	Self           string // this binary, which runs the Go probes (`Self check NAME`)
	Home           string // "": $HOME
	Environ        []string
	Stdout, Stderr io.Writer
	// Runtime overrides the Go probes' queries (tests): nil for the real ones.
	PinnedClaude          func() (bool, string)
	MissingRexCLI         func() string
	ProviderTerminalCheck func(name string) string
}

var (
	harnessConfig = []string{engine + "hconfig/", engine + "harness/"}
	// laneEngine is the lane engine `lane` runs and the packages it imports, with the one binary's entry (#310).
	laneEngine = append(loomuxPackages("lane", "lanesession", "heavy", "job", "provider", "pty", "shared"), jsonValues)
	// muxJob is loomux-job, which Pi's job_wait runs: the dispatcher, the job and service cores, the runners and the
	// providers they use.
	muxJob = append(loomuxPackages("dispatch", "job", "service", "entries", "provider", "pty", "shared"), jsonValues)
	// mux is the mux component's sources both backends' checks cover: not gitff, the fakes or the documentation.
	mux = append(loomuxPackages("autoname", "dispatch", "entries", "heavy", "job", "lane", "lanesession", "notify",
		"provider", "pty", "service", "shared", "smoke"), jsonValues, "skills/orchestration/")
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
		"tools/engram/internal/memory/", "tools/engram/internal/hook/", jsonValues},
		laneEngine, muxJob,
		[]string{checksDir + "check_pi_", engine + "picfg/", engine + "skills/",
			"tests/pi-testkit/pi_sdk.mjs", "tests/pi-testkit/lane_markers.mjs", "tools/helpers/bin/safe-run"},
		harnessConfig), []string{"pi-coding-agent"}},
	{"claude", join([]string{"dotfiles/claude/", "skills/", "contracts/", engine + "claudecfg/",
		engine + "skills/", engine + "checks/claude.go"}, harnessConfig),
		[]string{"claude-code"}},
	{"worktrunk", join([]string{"dotfiles/worktrunk/", engine + "worktrunkcfg/",
		engine + "checks/worktrunk.go", "tools/helpers/cmd/wt-hydrate/",
		"tools/helpers/internal/wthydrate/"},
		harnessConfig), []string{"worktrunk"}},
	{"herdr", join([]string{"dotfiles/herdr/"}, mux, []string{"tools/loomux/herdr-plugins/",
		"tools/helpers/cmd/via-egress/", "tools/helpers/internal/viaegress/", engine + "checks/provider.go"},
		harnessConfig), []string{"herdr"}},
	{"antigravity", join([]string{"dotfiles/antigravity/", "skills/", engine + "antigravitycfg/",
		engine + "skills/", engine + "checks/antigravity.go"}, harnessConfig),
		[]string{"antigravity", "antigravity-cli"}},
	{"rex", join([]string{"dotfiles/rex/"}, mux, []string{"tools/helpers/bin/rex", "tools/helpers/cmd/rex-app-settings/",
		"tools/helpers/internal/rexappsettings/", engine + "rexagents/", engine + "checks/rex.go"}, harnessConfig), []string{"rex"}},
}

// LiveOnly is the components with a live probe only.
var LiveOnly = []Entry{{"codex", join([]string{"dotfiles/codex/", "skills/", "contracts/",
	engine + "codexinv/", engine + "codexcfg/", engine + "skills/", engine + "app/codex.go", engine + "checks/codex.go"},
	harnessConfig), []string{"codex"}}}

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

// livePaths: the Claude auth and Pi credential probes are checks/live.go; the provider smoke (and the loomux binary it
// builds from the checkout) is checks/provider.go.
var livePaths = map[string][]string{"claude": {engine + "checks/live.go"}, "pi": {engine + "checks/live.go"},
	"rex": {engine + "checks/provider.go"}}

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

// probeCommand is a probe's command line: a Go probe, through this binary.
func (r *runner) probeCommand(script string, arguments ...string) []string {
	return append([]string{r.deps.Self, "check", script}, arguments...)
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

// providerTerminalReason is the provider smoke's terminal guard (checks.ProviderWriteTerminalReason).
func (r *runner) providerTerminalReason(name string) string {
	if r.deps.ProviderTerminalCheck != nil {
		return r.deps.ProviderTerminalCheck(name)
	}
	environ := environMap(r.deps.Environ)
	return checks.ProviderWriteTerminalReason(name, func(key string) string { return environ[key] })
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
			if err := r.run(r.probeCommand("check_"+name+"_runtime.py"), false); err != nil {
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
		for _, probe := range entry.Probes {
			if err := r.run(r.probeCommand(probe[0], probe[1:]...), false); err != nil {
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

// EngramHookLines is the report on the Engram hook lines of home (#334), one line each: the hook files that still run
// agent-memory-hook (the Go hook before `loomem hook <harness>`, or the Python hook of that name; a sync rewrites
// them) and those it could not read or parse (not checked); else, where the install record lists the engram-memory
// component, that ~/.local/bin/loomem is not built, or that the lines are rewritten: only then is the condition for
// removing the agent-memory-hook link met (docs/cleanup.md). None when there is nothing to report.
func EngramHookLines(home string) []string {
	check := engramcfg.FormerHookEntries(home)
	var out []string
	if len(check.Former) > 0 {
		out = append(out, Prefix+"Engram hook lines still running agent-memory-hook: "+strings.Join(check.Former, ", ")+
			" (installer/sync install --yes --skip-dependency-install rewrites them to `loomem hook <harness>` once "+
			"loomem is built); keep the agent-memory-hook link until none does (docs/cleanup.md)")
	}
	if len(check.Unchecked) > 0 {
		out = append(out, Prefix+"Engram hook lines not checked: "+strings.Join(check.Unchecked, ", ")+" (unreadable "+
			"or not valid JSON); keep the agent-memory-hook link until they are checked (docs/cleanup.md)")
	}
	if len(out) > 0 || !HomeComponents(home)[engramcfg.Component] {
		return out
	}
	if !engramcfg.LoomemBuilt(home) {
		return []string{Prefix + "Engram hook lines run `loomem hook <harness>`, but " +
			filepath.Join(home, engramcfg.HookTarget) + " is not an executable file (installer/sync install --yes " +
			"--components " + engramcfg.Component + " builds it): they inject no recall until then; keep the " +
			"agent-memory-hook link (docs/cleanup.md)"}
	}
	return []string{Prefix + "Engram hook lines: rewritten, none runs agent-memory-hook (they run " +
		"`loomem hook <harness>`)"}
}

// Main is `installer/sync verify [--changed [REF]] [--no-retry] [--live]`.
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
	for _, line := range EngramHookLines(deps.Home) {
		fmt.Fprintln(deps.Stdout, line)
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
