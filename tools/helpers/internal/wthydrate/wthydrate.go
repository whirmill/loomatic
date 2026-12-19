// Package wthydrate hydrates the current Worktrunk worktree, the port of tools/helpers/bin/wt-hydrate: it copies what
// .worktreeinclude selects (never a secret or a virtual environment, never overwriting a file, never skipping
// Worktrunk's approvals), then runs the locked installs of the worktree root's lockfiles, the whole run inside one
// lane-heavy slot.
package wthydrate

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"slices"
	"strings"
	"syscall"

	"github.com/whirmill/loomatic/internal/cli"
	"github.com/whirmill/loomatic/internal/jsonout"
	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/helpers/internal/py"
)

// Exit codes.
const (
	ExitFail        = 1
	ExitUsage       = 2
	ExitUnavailable = 69
)

// Limiter is the heavy-slot limiter (mux component, Rex and Herdr); SlotEnv is what a command in a slot gets from it.
const (
	Limiter = "lane-heavy"
	SlotEnv = "LANE_HEAVY_SLOT"
)

// Deny are the gitignore-style excludes added to every copy: secrets, credentials and virtual environments.
var Deny = []string{
	// Environment and credential files
	".env", ".env.*", "*.env", ".envrc", ".netrc", ".npmrc", ".pypirc", ".git-credentials", ".pgpass",
	"*.pem", "*.key", "*.p12", "*.pfx", "*.jks", "*.keystore", "*.kdbx", "*.tfvars", "*.tfstate",
	"*.tfstate.*", "id_rsa*", "id_ecdsa*", "id_ed25519*", "id_dsa*", "credentials*", "*secret*",
	"*kubeconfig*", ".aws/", ".ssh/", ".gnupg/", ".docker/", ".kube/", ".secrets/",
	// Virtual environments hold absolute paths: recreated by `uv sync --locked`, never copied
	".venv/", "venv/", ".virtualenv/", ".direnv/", ".tox/", ".nox/", ".conda/", "__pypackages__/",
}

// prune are the directories not walked when screening a planned directory (installed packages ship test keys).
var prune = map[string]bool{"node_modules": true, ".git": true}

var jsLocks = []struct{ name, tool string }{
	{"pnpm-lock.yaml", "pnpm"},
	{"package-lock.json", "npm"},
	{"npm-shrinkwrap.json", "npm"},
	{"yarn.lock", "yarn"},
}

var otherLocks = []string{"bun.lock", "bun.lockb", "poetry.lock", "Pipfile.lock", "pdm.lock", "Cargo.lock",
	"Gemfile.lock", "composer.lock", "go.sum"}

const doc = "Hydrate the current Worktrunk worktree: copy what .worktreeinclude selects, then run a locked install.\n" +
	"\n" +
	"  wt-hydrate [--from BRANCH] [--dry-run] [--no-copy] [--no-install]\n" +
	"\n" +
	"Lane worktrees are made with `wt switch --no-hooks`, so they start without\n" +
	"dependencies; lane start never hydrates them. Run this explicitly, in the\n" +
	"worktree, when a task needs its dependencies:\n" +
	"\n" +
	"  lane-heavy wt-hydrate\n" +
	"\n" +
	"1. Copy: `wt step copy-ignored --require-include` from the primary worktree\n" +
	"   (or --from BRANCH) into this one. Nothing is copied without a\n" +
	"   .worktreeinclude in the source, and only gitignored files it selects are.\n" +
	"   Secrets and virtual environments are never copied, whatever the file says:\n" +
	"   the patterns in DENY are added to the user's own\n" +
	"   `step.copy-ignored.exclude` (Worktrunk's project and per-project excludes\n" +
	"   still apply). Worktrunk copies a selected directory whole, its excludes\n" +
	"   reaching only the entries themselves, so every planned directory is walked\n" +
	"   first (node_modules and .git are not entered: installed packages ship test\n" +
	"   keys) and one holding a DENY name or a pyvenv.cfg is left out whole, named\n" +
	"   in the output. Existing files are never overwritten and Worktrunk's\n" +
	"   approvals are never skipped (no --force, no --yes).\n" +
	"2. Install, from the lockfiles at the worktree root, never unlocked or updating:\n" +
	"   pnpm-lock.yaml: pnpm install --frozen-lockfile\n" +
	"   package-lock.json or npm-shrinkwrap.json: npm ci\n" +
	"   yarn.lock: yarn install --immutable (Yarn 2+: .yarnrc.yml or packageManager\n" +
	"     yarn@2+), else yarn install --frozen-lockfile\n" +
	"   uv.lock: uv sync --locked\n" +
	"   A package.json or pyproject.toml without its lockfile installs nothing (it is\n" +
	"   reported); two JavaScript lockfiles are ambiguous and refused before any\n" +
	"   step runs. Package managers run with stdin closed.\n" +
	"\n" +
	"The whole run holds one heavy slot: outside one (LANE_HEAVY_SLOT unset) it\n" +
	"re-runs itself as `lane-heavy -- wt-hydrate ...` (mux component), and without\n" +
	"lane-heavy it refuses, exit 69. --dry-run takes no slot: it prints the planned copy and install\n" +
	"commands and changes nothing.\n" +
	"\n" +
	"Exit: 0 done, 1 a step failed or was refused, 2 usage, 69 no heavy-slot limiter;\n" +
	"a slot wait that expires exits 75 (the limiter's).\n"

// HydrateError is a step that failed or was refused (exit 1).
type HydrateError struct{ Message string }

func (e *HydrateError) Error() string { return e.Message }

func refuse(format string, args ...any) error { return &HydrateError{fmt.Sprintf(format, args...)} }

// Deps are the command's seams; the zero value is the real process.
type Deps struct {
	Environ        []string
	Stdout, Stderr io.Writer
	Executable     string                                      // this command, re-run under the limiter
	Exec           func(path string, argv, env []string) error // replaces the process; returns only on failure
}

func (d *Deps) fill() {
	if d.Environ == nil {
		d.Environ = os.Environ()
	}
	if d.Stdout == nil {
		d.Stdout = os.Stdout
	}
	if d.Stderr == nil {
		d.Stderr = os.Stderr
	}
	if d.Executable == "" {
		d.Executable, _ = os.Executable()
	}
	if d.Exec == nil {
		d.Exec = syscall.Exec
	}
}

type hydrator struct{ deps Deps }

func (h *hydrator) say(message string) { fmt.Fprintln(h.deps.Stdout, "wt-hydrate: "+message) }

// run runs a command (argv[0] found on PATH) in dir with stdin closed, capturing its output when capture is set
// (else it goes to this command's stdout and stderr); the exit status is Python's returncode (-N for a signal).
func (h *hydrator) run(argv []string, dir string, capture bool) (int, string, string) {
	found := py.Which(argv[0], h.deps.Environ)
	if found == "" {
		py.Raise("FileNotFoundError", "[Errno 2] No such file or directory: %s", py.Repr(argv[0]))
	}
	command := exec.Command(found, argv[1:]...)
	command.Args[0] = argv[0]
	command.Dir = dir
	command.Env = h.deps.Environ
	var stdout, stderr bytes.Buffer
	if capture {
		command.Stdout, command.Stderr = &stdout, &stderr
	} else {
		command.Stdout, command.Stderr = h.deps.Stdout, h.deps.Stderr
	}
	err := command.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		py.Raise("OSError", "%s", py.Strerror(err))
	}
	return returnCode(command.ProcessState), stdout.String(), stderr.String()
}

// returnCode is subprocess's returncode: the exit status, or -N for a process a signal N ended.
func returnCode(state *os.ProcessState) int {
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return -int(status.Signal())
	}
	return state.ExitCode()
}

// wtJSON runs wt with argv in dir and returns the JSON object it printed.
func (h *hydrator) wtJSON(argv []string, dir string) (*jsonvalue.Object, error) {
	code, stdout, stderr := h.run(append([]string{"wt"}, argv...), dir, true)
	shown := strings.Join(argv, " ")
	if code != 0 {
		detail := stderr
		if detail == "" {
			detail = stdout
		}
		return nil, refuse("wt %s failed (exit %d): %s", shown, code, py.Strip(detail))
	}
	value, err := jsonvalue.Decode([]byte(stdout))
	if err != nil {
		return nil, refuse("wt %s printed no JSON: %v", shown, err)
	}
	object, ok := value.(*jsonvalue.Object)
	if !ok {
		return nil, refuse("wt %s printed %s, not an object", shown, py.TypeName(value))
	}
	return object, nil
}

// userExcludes is the user-level step.copy-ignored.exclude: --config-set replaces that list, so it is carried over.
func (h *hydrator) userExcludes(root string) ([]string, error) {
	shown, err := h.wtJSON([]string{"config", "show", "--format", "json"}, root)
	if err != nil {
		return nil, err
	}
	empty := func() any { return jsonvalue.NewObject() }
	config := py.Or(py.Get(py.Or(py.Get(shown, "user"), empty()), "config"), empty())
	value := py.GetOr(py.Or(py.Get(py.Or(py.Get(config, "step"), empty()), "copy-ignored"), empty()), "exclude", []any{})
	items, ok := value.([]any)
	var patterns []string
	for _, item := range items {
		text, isText := item.(string)
		ok = ok && isText
		patterns = append(patterns, text)
	}
	if !ok {
		return nil, refuse("user config step.copy-ignored.exclude must be a list of strings")
	}
	return patterns, nil
}

// excludeOverride is the --config-set value: JSON strings without ASCII escaping are TOML basic strings.
func excludeOverride(patterns []string) string {
	items := make([]string, len(patterns))
	for index, item := range patterns {
		text, err := jsonout.Marshal(item, jsonout.Options{UTF8: true})
		if err != nil {
			panic(err)
		}
		items[index] = string(text)
	}
	return "step.copy-ignored.exclude=[" + strings.Join(items, ", ") + "]"
}

// CopyArgv is wt's copy-ignored command line.
func CopyArgv(patterns []string, source string, dryRun bool) []string {
	argv := []string{"--config-set", excludeOverride(patterns), "step", "copy-ignored", "--require-include",
		"--format", "json"}
	if source != "" {
		argv = append(argv, "--from", source)
	}
	if dryRun {
		argv = append(argv, "--dry-run")
	}
	return argv
}

type entry struct{ path, kind string }

// entries are the (path, kind) pairs of wt's entry list.
func entries(result *jsonvalue.Object) ([]entry, error) {
	raw := py.GetOr(result, "entries", []any{})
	items, ok := raw.([]any)
	if !ok {
		return nil, refuse("wt step copy-ignored printed no entry list")
	}
	var found []entry
	for _, item := range items {
		if object, isObject := item.(*jsonvalue.Object); isObject {
			found = append(found, entry{py.Str(py.GetOr(object, "path", "")), py.Str(py.GetOr(object, "kind", ""))})
		}
	}
	return found, nil
}

// Denied is the Deny pattern a file or directory name matches (patterns ending in / match directories only).
func Denied(name string, isDir bool) string {
	for _, pattern := range Deny {
		if directory, ok := strings.CutSuffix(pattern, "/"); ok {
			if matched, _ := path.Match(directory, name); isDir && matched {
				return pattern
			}
		} else if matched, _ := path.Match(pattern, name); matched {
			return pattern
		}
	}
	return ""
}

// joinPath is Path(base) / name: an absolute name replaces base.
func joinPath(base, name string) string {
	if strings.HasPrefix(name, "/") {
		return py.PurePath(name)
	}
	return py.PurePath(base + "/" + name)
}

// relativeTo is str(Path(target).relative_to(base)).
func relativeTo(target, base string) string {
	if target == base {
		return "."
	}
	prefix := strings.TrimSuffix(base, "/") + "/"
	if rest, ok := strings.CutPrefix(target, prefix); ok {
		return rest
	}
	py.Raise("ValueError", "%s is not in the subpath of %s", py.Repr(target), py.Repr(base))
	return ""
}

// Forbidden is why a planned entry must not be copied, or "". Worktrunk copies a selected directory whole and its
// excludes never reach inside it, so every planned directory is walked.
func Forbidden(source, planned, kind string) string {
	isDir := kind == "dir"
	if hit := Denied(py.Name(planned), isDir); hit != "" {
		return planned + " matches " + hit
	}
	if !isDir || slices.ContainsFunc(py.Parts(planned), func(part string) bool { return prune[part] }) {
		return ""
	}
	return walk(source, joinPath(source, planned))
}

// walk is the os.walk of here (top-down, directories sorted and pruned, symbolic links to directories not entered,
// unreadable directories skipped): the first denied directory or file name, or a pyvenv.cfg.
func walk(source, here string) string {
	listing, err := os.ReadDir(here)
	if err != nil {
		return ""
	}
	var dirs, files []string
	for _, item := range listing {
		isDir := item.IsDir()
		if item.Type()&os.ModeSymlink != 0 {
			info, err := os.Stat(here + "/" + item.Name())
			isDir = err == nil && info.IsDir()
		}
		switch {
		case !isDir:
			files = append(files, item.Name())
		case !prune[item.Name()]:
			dirs = append(dirs, item.Name())
		}
	}
	for _, name := range dirs {
		if hit := Denied(name, true); hit != "" {
			return relativeTo(joinPath(here, name), source) + " matches " + hit
		}
	}
	for _, name := range files {
		if name == "pyvenv.cfg" {
			return relativeTo(here, source) + " is a virtual environment"
		}
		if hit := Denied(name, false); hit != "" {
			return relativeTo(joinPath(here, name), source) + " matches " + hit
		}
	}
	for _, name := range dirs {
		next := joinPath(here, name)
		if info, err := os.Lstat(next); err == nil && info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if reason := walk(source, next); reason != "" {
			return reason
		}
	}
	return ""
}

type refusal struct{ path, kind, reason string }

// screen lists every planned entry that must not be copied.
func screen(source string, planned []entry) []refusal {
	var found []refusal
	for _, item := range planned {
		if reason := Forbidden(source, item.path, item.kind); reason != "" {
			found = append(found, refusal{item.path, item.kind, reason})
		}
	}
	return found
}

func sortedPaths(items []entry) []string {
	paths := make([]string, len(items))
	for index, item := range items {
		paths[index] = item.path
	}
	slices.Sort(paths)
	return paths
}

func (h *hydrator) copy(root, source string, dryRun bool) error {
	if py.Which("wt", h.deps.Environ) == "" {
		return refuse("copy refused: wt is not on PATH (the worktrunk component's, installer/mise.toml)")
	}
	patterns, err := h.userExcludes(root)
	if err != nil {
		return err
	}
	patterns = append(patterns, Deny...)
	plan, err := h.wtJSON(CopyArgv(patterns, source, true), root)
	if err != nil {
		return err
	}
	if !py.Truthy(py.Get(plan, "entries")) {
		reason := py.Or(py.Or(py.Get(plan, "reason"), py.Get(plan, "outcome")), "nothing selected")
		h.say("copy: nothing to copy (" + py.Str(reason) + ")")
		return nil
	}
	origin := py.PurePath(py.Str(py.GetOr(plan, "from", "")))
	if info, err := os.Stat(origin); !strings.HasPrefix(origin, "/") || err != nil || !info.IsDir() {
		return refuse("copy refused: wt named no source worktree (%s)", origin)
	}
	planned, err := entries(plan)
	if err != nil {
		return err
	}
	if refused := screen(origin, planned); len(refused) > 0 {
		for _, item := range refused {
			h.say("copy: not copying " + item.path + ": " + item.reason)
		}
		for _, item := range refused {
			if item.kind == "dir" {
				patterns = append(patterns, "/"+item.path+"/")
			} else {
				patterns = append(patterns, "/"+item.path)
			}
		}
		if plan, err = h.wtJSON(CopyArgv(patterns, source, true), root); err != nil {
			return err
		}
		if planned, err = entries(plan); err != nil {
			return err
		}
		if left := screen(origin, planned); len(left) > 0 {
			reasons := make([]string, len(left))
			for index, item := range left {
				reasons[index] = item.reason
			}
			return refuse("copy refused: still planned: %s", strings.Join(reasons, "; "))
		}
	}
	paths := sortedPaths(planned)
	if len(paths) == 0 {
		h.say("copy: nothing to copy after excludes")
		return nil
	}
	if dryRun {
		h.say("copy: would copy from " + origin + ": " + strings.Join(paths, ", "))
		return nil
	}
	done, err := h.wtJSON(CopyArgv(patterns, source, false), root)
	if err != nil {
		return err
	}
	copiedEntries, err := entries(done)
	if err != nil {
		return err
	}
	copied := sortedPaths(copiedEntries)
	list := strings.Join(copied, ", ")
	if list == "" {
		list = "none"
	}
	h.say(fmt.Sprintf("copy: %s from %s: %s (%s files, %s written)", py.Str(py.GetOr(done, "outcome", "done")), origin,
		list, py.Str(py.GetOr(done, "files", jsonvalue.Number("0"))), py.Str(py.GetOr(done, "written", jsonvalue.Number("0")))))
	var outside []string
	for _, item := range copied {
		if !slices.Contains(paths, item) && !slices.Contains(outside, item) {
			outside = append(outside, item)
		}
	}
	if len(outside) > 0 {
		return refuse("copy: wt copied entries outside the screened plan: %s", strings.Join(outside, ", "))
	}
	return nil
}

func isFile(name string) bool {
	info, err := os.Stat(name)
	return err == nil && info.Mode().IsRegular()
}

// yarnBerry is whether the root uses Yarn 2+: a .yarnrc.yml, or package.json's packageManager yarn@2 or later.
func yarnBerry(root string) bool {
	if isFile(root + "/.yarnrc.yml") {
		return true
	}
	data, err := os.ReadFile(root + "/package.json")
	if err != nil {
		return false
	}
	text, err := py.ReadText(data)
	if err != nil {
		return false
	}
	manifest, err := jsonvalue.Decode([]byte(text))
	if err != nil {
		return false
	}
	object, ok := manifest.(*jsonvalue.Object)
	if !ok {
		return false
	}
	value, _ := object.Get("packageManager")
	spec, ok := value.(string)
	if !ok || !strings.HasPrefix(spec, "yarn@") {
		return false
	}
	major, _, _ := strings.Cut(strings.TrimPrefix(spec, "yarn@"), ".")
	if major == "" || strings.Trim(major, "0123456789") != "" {
		return false
	}
	significant := strings.TrimLeft(major, "0")
	return len(significant) > 1 || (significant != "" && significant[0] >= '2')
}

// Install is one locked install: its lockfile and command.
type Install struct {
	Lockfile string
	Argv     []string
}

// PlanInstalls are the locked installs for the lockfiles at the worktree root, and notes on what is not installed.
func PlanInstalls(root string) ([]Install, []string, error) {
	var installs []Install
	var notes []string
	type lock struct{ name, tool string }
	var js []lock
	tools := map[string]bool{}
	for _, item := range jsLocks {
		if isFile(root + "/" + item.name) {
			js = append(js, lock{item.name, item.tool})
			tools[item.tool] = true
		}
	}
	if len(tools) > 1 {
		names := make([]string, len(js))
		for index, item := range js {
			names[index] = item.name
		}
		return nil, nil, refuse("install refused: several JavaScript lockfiles (%s); keep the one the project uses",
			strings.Join(names, ", "))
	}
	switch {
	case len(js) > 0:
		var argv []string
		switch js[0].tool {
		case "pnpm":
			argv = []string{"pnpm", "install", "--frozen-lockfile"}
		case "npm":
			argv = []string{"npm", "ci"}
		default:
			mode := "--frozen-lockfile"
			if yarnBerry(root) {
				mode = "--immutable"
			}
			argv = []string{"yarn", "install", mode}
		}
		installs = append(installs, Install{js[0].name, argv})
	case isFile(root + "/package.json"):
		notes = append(notes, "package.json has no lockfile: not installed (never an unlocked install)")
	}
	if isFile(root + "/uv.lock") {
		installs = append(installs, Install{"uv.lock", []string{"uv", "sync", "--locked"}})
	} else if isFile(root + "/pyproject.toml") {
		notes = append(notes, "pyproject.toml has no uv.lock: not installed (never an unlocked install)")
	}
	for _, name := range otherLocks {
		if isFile(root + "/" + name) {
			notes = append(notes, name+": not handled by wt-hydrate")
		}
	}
	return installs, notes, nil
}

func (h *hydrator) install(root string, dryRun bool) error {
	installs, notes, err := PlanInstalls(root)
	if err != nil {
		return err
	}
	for _, note := range notes {
		h.say("install: " + note)
	}
	if len(installs) == 0 {
		h.say("install: no supported lockfile")
		return nil
	}
	var missing []string
	for _, item := range installs {
		if py.Which(item.Argv[0], h.deps.Environ) == "" {
			missing = append(missing, item.Argv[0])
		}
	}
	if len(missing) > 0 {
		return refuse("install refused: not on PATH: %s", strings.Join(missing, ", "))
	}
	for _, item := range installs {
		command := strings.Join(item.Argv, " ") // shlex.join of plain words
		if dryRun {
			h.say("install: would run " + command + " (" + item.Lockfile + ")")
			continue
		}
		h.say("install: " + command + " (" + item.Lockfile + ")")
		if code, _, _ := h.run(item.Argv, root, false); code != 0 {
			return refuse("install failed: %s exited %d", command, code)
		}
	}
	return nil
}

// worktreeRoot is the top of the Git worktree the command runs in.
func (h *hydrator) worktreeRoot() (string, error) {
	code, stdout, _ := h.run([]string{"git", "rev-parse", "--show-toplevel"}, "", true)
	if code != 0 || py.Strip(stdout) == "" {
		return "", refuse("not inside a Git worktree")
	}
	return py.PurePath(py.Strip(stdout)), nil
}

// Main runs wt-hydrate with argv (without the program name).
func Main(argv []string, deps Deps) (code int) {
	deps.fill()
	defer func() {
		if recovered := recover(); recovered != nil {
			unexpected, ok := recovered.(*py.Unexpected)
			if !ok {
				panic(recovered)
			}
			fmt.Fprintf(deps.Stderr, "wt-hydrate: unexpected %s\n", unexpected)
			code = 1
		}
	}()
	description, epilog, _ := strings.Cut(doc, "\n\n")
	parser := cli.New("wt-hydrate", description)
	parser.RawDescription, parser.Epilog = true, epilog
	parser.Stdout, parser.Stderr = deps.Stdout, deps.Stderr
	var source string
	var dryRun, noCopy, noInstall bool
	parser.String(&source, "copy from this branch's worktree (default: the primary worktree)", "--from").Metavar("BRANCH")
	parser.Flag(&dryRun, "print the plan; take no slot, change nothing", "--dry-run")
	parser.Flag(&noCopy, "skip the .worktreeinclude copy", "--no-copy")
	parser.Flag(&noInstall, "skip the lockfile install", "--no-install")
	if status, ok := parser.Run(argv); !ok {
		if status != 0 {
			return ExitUsage
		}
		return 0
	}
	if slot, _ := py.Getenv(deps.Environ, SlotEnv); !dryRun && slot == "" {
		limiter := py.Which(Limiter, deps.Environ)
		if limiter == "" {
			fmt.Fprintf(deps.Stderr, "wt-hydrate: %s not found (mux component); hydration runs only under the "+
				"heavy-slot limiter\n", Limiter)
			return ExitUnavailable
		}
		err := deps.Exec(limiter, append([]string{Limiter, "--", deps.Executable}, argv...), deps.Environ)
		fmt.Fprintf(deps.Stderr, "wt-hydrate: cannot run %s: %s\n", limiter, py.Strerror(err))
		return ExitFail
	}
	h := &hydrator{deps}
	err := func() error {
		root, err := h.worktreeRoot()
		if err != nil {
			return err
		}
		if !noInstall {
			if _, _, err := PlanInstalls(root); err != nil { // an ambiguous lockfile set is refused before any copy
				return err
			}
		}
		if !noCopy {
			if err := h.copy(root, source, dryRun); err != nil {
				return err
			}
		}
		if !noInstall {
			return h.install(root, dryRun)
		}
		return nil
	}()
	if err != nil {
		fmt.Fprintln(deps.Stderr, "wt-hydrate: "+err.Error())
		return ExitFail
	}
	return 0
}
