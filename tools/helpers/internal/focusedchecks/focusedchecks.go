// Package focusedchecks runs the generic checks the changed files call for and says which ran, the port of
// skills/implementation/scripts/focused_checks.py: shellcheck (and shfmt where the project uses it), yq and yamllint,
// actionlint, a TOML parse, hadolint, and one scan with the project's own Semgrep rules (never a remote registry).
// A check that was not run never counts as passing. Read-only.
package focusedchecks

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/whirmill/loomatic/internal/cli"
	"github.com/whirmill/loomatic/tools/helpers/internal/py"
)

const doc = "Run the generic checks that the changed files call for, and say which ran.\n" +
	"\n" +
	"  focused_checks.py [--base REF] [--shfmt | --no-shfmt] [PATH...]\n" +
	"\n" +
	"Without PATH it takes the files changed since the merge base with REF (default:\n" +
	"the remote's default branch), uncommitted and untracked ones included.\n" +
	"\n" +
	"  shell (.sh .bash .ksh, or a sh/bash/dash/ksh shebang)  shellcheck; shfmt -d where\n" +
	"        the project uses shfmt (its own configuration names it; --shfmt forces it)\n" +
	"  YAML  mikefarah/yq -o=json (parses), yamllint (the project's configuration, else\n" +
	"        its relaxed preset, errors only); Go-templated YAML is not run\n" +
	"  TOML  Python's tomllib (parses)\n" +
	"  .github/workflows/*.yml  actionlint as well\n" +
	"  Dockerfile, Containerfile, *.Dockerfile, and Dockerfile.<variant> (no document\n" +
	"        or code suffix) that starts with FROM or ARG  hadolint (the project's\n" +
	"        .hadolint.yaml applies)\n" +
	"  any changed file, where the project ships Semgrep rules in .semgrep/  one\n" +
	"        semgrep scan with those rules only (no registry, metrics or version check;\n" +
	"        the files in .semgrep/ are its fixtures and are left out)\n" +
	"\n" +
	"One line per check: passed, failed (with its diagnostics) or not run (with the\n" +
	"reason); a check that was not run never counts as passing. Read-only: nothing is\n" +
	"formatted, installed or uploaded. The project's own checks (build, tests, type\n" +
	"checks, the consumer's validation of a config) stay yours: they are not run here.\n" +
	"\n" +
	"Exit 1: a check failed; 2: usage or Git error; else 0, which is not \"everything\n" +
	"passed\" when the summary counts checks not run.\n"

var shellSuffixes = map[string]bool{".sh": true, ".bash": true, ".ksh": true}

// The Python's bytes patterns: \s is [ \t\n\r\f\v] there.
var (
	shebang          = regexp.MustCompile(`^#![\t\n\v\f\r ]*(?:/[^\t\n\v\f\r ]*/)?(?:env[\t\n\v\f\r ]+(?:-S[\t\n\v\f\r ]+)?)?(?:[^\t\n\v\f\r ]*/)?(sh|bash|dash|ksh)(?:[\t\n\v\f\r ]|$)`)
	zshShebang       = regexp.MustCompile(`^#!.*\bzsh\b`)
	containerfile    = regexp.MustCompile(`(?i)^(?:(?:Dockerfile|Containerfile)|[^/]+\.(?:Dockerfile|Containerfile))$`)
	variant          = regexp.MustCompile(`(?i)^(?:Dockerfile|Containerfile)\.[^/]+$`)
	firstInstruction = regexp.MustCompile(`(?i)^(?:[ \t]*(?:#[^\n]*)?\r?\n)*[ \t]*(?:FROM|ARG)[ \t]`)
	workflow         = regexp.MustCompile(`^\.github/workflows/[^/]+\.ya?ml$`)
)

var yamllintConfigs = []string{".yamllint", ".yamllint.yaml", ".yamllint.yml"}

// shfmtSources are where a project says that it uses shfmt (git pathspecs).
var shfmtSources = []string{":(glob)**/Makefile", ":(glob)**/package.json", ":(glob)**/.pre-commit-config.yaml",
	":(glob)**/lefthook.y*ml", ":(glob)**/*justfile", ":(glob)**/Taskfile.y*ml",
	":(glob)**/mise.toml", ":(glob)**/.mise.toml", ":(glob).github/workflows/*", ".gitlab-ci.yml"}

// notContainerfileSuffixes are the document and code suffixes of a Dockerfile.<variant> lookalike.
var notContainerfileSuffixes = map[string]bool{".md": true, ".markdown": true, ".rst": true, ".txt": true,
	".json": true, ".py": true, ".dockerignore": true}

// SemgrepRules is the directory of the project's own Semgrep rules.
const SemgrepRules = ".semgrep"

// Timeout bounds each check; OutputLines bounds the diagnostics printed per check.
const (
	Timeout     = 120 * time.Second
	OutputLines = 40
)

// CheckError is a usage or Git error: nothing was checked (exit 2).
type CheckError struct{ Message string }

func (e *CheckError) Error() string { return e.Message }

// Outcome is one check's result.
type Outcome struct {
	State  string // passed, failed, not run
	Check  string
	Path   string
	Detail string
}

// Deps are the command's seams; the zero value is the real process.
type Deps struct {
	Prog           string // argparse's prog: the name the command was run by
	Environ        []string
	Stdout, Stderr io.Writer
	Dir            string // the working directory
}

func (d *Deps) fill() {
	if d.Prog == "" {
		d.Prog = filepath.Base(os.Args[0])
	}
	if d.Environ == nil {
		d.Environ = os.Environ()
	}
	if d.Stdout == nil {
		d.Stdout = os.Stdout
	}
	if d.Stderr == nil {
		d.Stderr = os.Stderr
	}
	if d.Dir == "" {
		d.Dir, _ = os.Getwd()
	}
}

type checker struct{ deps Deps }

// completed is a finished subprocess: its returncode and its output decoded as text (errors="replace").
type completed struct {
	code           int
	stdout, stderr string
	timedOut       bool
}

// exec runs argv (argv[0] on PATH) in dir, capturing its output; stdin is closed when closeStdin is set, and the run
// bounded by timeout when it is positive. A command that cannot start is the OSError the Python would raise.
func (c *checker) exec(argv []string, dir string, closeStdin bool, timeout time.Duration) (completed, error) {
	found := py.Which(argv[0], c.deps.Environ)
	if found == "" {
		return completed{}, &CheckError{fmt.Sprintf("[Errno 2] No such file or directory: %s", py.Repr(argv[0]))}
	}
	ctx := context.Background()
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	command := exec.CommandContext(ctx, found, argv[1:]...)
	command.Args[0] = argv[0]
	command.Dir = dir
	command.Env = c.deps.Environ
	command.WaitDelay = time.Second
	if !closeStdin {
		command.Stdin = os.Stdin
	}
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	if timeout > 0 && ctx.Err() != nil {
		return completed{timedOut: true}, nil
	}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return completed{}, &CheckError{py.Strerror(err)}
	}
	text := func(buffer bytes.Buffer) string { return py.Newlines(py.DecodeReplace(buffer.Bytes())) }
	return completed{code: returnCode(command.ProcessState), stdout: text(stdout), stderr: text(stderr)}, nil
}

func (c *checker) git(root string, args ...string) (string, error) {
	done, err := c.exec(append([]string{"git", "-C", root}, args...), "", false, 0)
	if err != nil {
		return "", err
	}
	if done.code != 0 {
		detail := py.Strip(done.stderr)
		if detail == "" {
			detail = fmt.Sprintf("exit %d", done.code)
		}
		return "", &CheckError{"git " + strings.Join(args, " ") + ": " + detail}
	}
	return done.stdout, nil
}

func (c *checker) defaultBase(root string) (string, error) {
	for _, ref := range []string{"refs/remotes/origin/HEAD", "refs/remotes/origin/main", "refs/remotes/origin/master"} {
		done, err := c.exec([]string{"git", "-C", root, "rev-parse", "--verify", "--quiet", ref + "^{commit}"}, "",
			false, 0)
		if err != nil {
			return "", err
		}
		if done.code == 0 {
			return ref, nil
		}
	}
	return "", &CheckError{"no default branch of origin here: pass --base REF or the paths"}
}

// changedFiles are the files changed since the merge base with base (default: origin's default branch),
// uncommitted and untracked ones included.
func (c *checker) changedFiles(root, base string) ([]string, error) {
	if base == "" {
		found, err := c.defaultBase(root)
		if err != nil {
			return nil, err
		}
		base = found
	}
	since, err := c.git(root, "merge-base", "HEAD", base)
	if err != nil {
		return nil, err
	}
	changed, err := c.git(root, "diff", "--name-only", "--no-renames", "--diff-filter=d", "-z", py.Strip(since))
	if err != nil {
		return nil, err
	}
	untracked, err := c.git(root, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, name := range append(strings.Split(changed, "\x00"), strings.Split(untracked, "\x00")...) {
		if name != "" && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	files := make([]string, len(names))
	for index, name := range names {
		files[index] = py.PurePath(root + "/" + name)
	}
	return files, nil
}

func (c *checker) usesShfmt(root string) (bool, error) {
	done, err := c.exec(append([]string{"git", "-C", root, "grep", "-qw", "shfmt", "--"}, shfmtSources...), "", false, 0)
	return err == nil && done.code == 0, err
}

// run is one check: not run when its tool is missing or it timed out, passed on exit 0, else failed with its output.
func (c *checker) run(check string, command []string, path, root string) (Outcome, error) {
	if py.Which(command[0], c.deps.Environ) == "" {
		return Outcome{"not run", check, path, command[0] + " is not installed"}, nil
	}
	done, err := c.exec(command, root, true, Timeout)
	if err != nil {
		return Outcome{}, err
	}
	if done.timedOut {
		return Outcome{"not run", check, path, fmt.Sprintf("timed out after %d s", int(Timeout.Seconds()))}, nil
	}
	if done.code == 0 {
		// Warnings that do not fail (yamllint with the project's configuration) are still shown.
		detail := ""
		if check == "yamllint" {
			detail = py.Strip(done.stdout)
		}
		return Outcome{"passed", check, path, detail}, nil
	}
	detail := py.Strip(done.stdout + done.stderr)
	if detail == "" {
		detail = fmt.Sprintf("exit %d", done.code)
	}
	return Outcome{"failed", check, path, detail}, nil
}

// returnCode is subprocess's returncode: the exit status, or -N for a process a signal N ended.
func returnCode(state *os.ProcessState) int {
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return -int(status.Signal())
	}
	return state.ExitCode()
}

func (c *checker) mikefarahYq() (bool, error) {
	if py.Which("yq", c.deps.Environ) == "" {
		return false, nil
	}
	done, err := c.exec([]string{"yq", "--version"}, "", false, 0)
	return err == nil && strings.Contains(done.stdout, "mikefarah"), err
}

func (c *checker) shellChecks(path, root string, shfmt bool) ([]Outcome, error) {
	// SC1091 only says that a sourced file was not followed: no defect of this one.
	outcome, err := c.run("shellcheck", []string{"shellcheck", "--format=gcc", "--exclude=SC1091", "--", path}, path, root)
	if err != nil {
		return nil, err
	}
	outcomes := []Outcome{outcome}
	if shfmt {
		outcome, err := c.run("shfmt", []string{"shfmt", "-d", "--", path}, path, root)
		if err != nil {
			return nil, err
		}
		outcomes = append(outcomes, outcome)
	}
	return outcomes, nil
}

func (c *checker) yamlChecks(path, root string, text []byte, yq bool) ([]Outcome, error) {
	if bytes.Contains(text, []byte("{{")) && slices.Contains(py.Parts(path), "templates") {
		return []Outcome{{"not run", "yaml", path, "a Go template, not YAML: render it with its own tool"}}, nil
	}
	var outcomes []Outcome
	add := func(check string, command []string) error {
		outcome, err := c.run(check, command, path, root)
		outcomes = append(outcomes, outcome)
		return err
	}
	if yq {
		if err := add("yq", []string{"yq", "-o=json", ".", "--", path}); err != nil {
			return nil, err
		}
	} else {
		outcomes = append(outcomes, Outcome{"not run", "yq", path, "mikefarah/yq is not installed"})
	}
	preset := []string{"-d", "relaxed", "--no-warnings"}
	for _, name := range yamllintConfigs {
		if info, err := os.Stat(root + "/" + name); err == nil && info.Mode().IsRegular() {
			preset = nil
		}
	}
	if err := add("yamllint", append(append([]string{"yamllint", "-f", "parsable"}, preset...), "--", path)); err != nil {
		return nil, err
	}
	if workflow.MatchString(path) {
		if err := add("actionlint", []string{"actionlint", "-no-color", "--", path}); err != nil {
			return nil, err
		}
	}
	return outcomes, nil
}

// tomlCheck parses the file as TOML (with BurntSushi/toml, the port's one TOML parser).
func tomlCheck(path string, text []byte) Outcome {
	if message := py.UTF8Error(text); message != "" {
		return Outcome{"failed", "tomllib", path, message}
	}
	var document map[string]any
	if _, err := toml.Decode(string(text), &document); err != nil {
		return Outcome{"failed", "tomllib", path, err.Error()}
	}
	return Outcome{State: "passed", Check: "tomllib", Path: path}
}

func isContainerfile(name string, text []byte) bool {
	return containerfile.MatchString(name) || (variant.MatchString(name) &&
		!notContainerfileSuffixes[strings.ToLower(py.Suffix(name))] && firstInstruction.Match(text))
}

// semgrepCheck is one scan of the changed files with the project's own rules, where it ships them.
func (c *checker) semgrepCheck(paths []string, root string) ([]Outcome, error) {
	if info, err := os.Stat(root + "/" + SemgrepRules); err != nil || !info.IsDir() {
		return nil, nil
	}
	var targets []string
	for _, path := range paths {
		if py.Parts(path)[0] != SemgrepRules {
			targets = append(targets, path)
		}
	}
	if len(targets) == 0 {
		return nil, nil
	}
	command := append([]string{"semgrep", "scan", "--config", SemgrepRules, "--error", "--metrics", "off",
		"--disable-version-check", "--quiet", "--emacs", "--"}, targets...)
	outcome, err := c.run("semgrep", command, fmt.Sprintf("%s/ rules on %d file(s)", SemgrepRules, len(targets)), root)
	if err != nil {
		return nil, err
	}
	return []Outcome{outcome}, nil
}

// check runs every check the files call for; it returns the outcomes and the files no generic check covers.
func (c *checker) check(files []string, root string, shfmt bool) ([]Outcome, []string, error) {
	var outcomes []Outcome
	var uncovered, scanned []string
	yq, err := c.mikefarahYq()
	if err != nil {
		return nil, nil, err
	}
	for _, file := range files {
		path := relativeTo(file, root)
		if info, err := os.Lstat(file); err != nil || info.Mode()&os.ModeSymlink != 0 {
			continue // a link, a submodule or a removed file
		}
		if info, err := os.Stat(file); err != nil || !info.Mode().IsRegular() {
			continue
		}
		scanned = append(scanned, path)
		text, err := os.ReadFile(file)
		if err != nil {
			return nil, nil, &CheckError{py.OSError(err, file)}
		}
		suffix := strings.ToLower(py.Suffix(file))
		first, _, _ := bytes.Cut(text, []byte("\n"))
		var found []Outcome
		switch {
		case suffix == ".zsh" || zshShebang.Match(first):
			found = []Outcome{{"not run", "shellcheck", path, "zsh is not supported by shellcheck"}}
		case shellSuffixes[suffix] || shebang.Match(first):
			found, err = c.shellChecks(path, root, shfmt)
		case suffix == ".yaml" || suffix == ".yml":
			found, err = c.yamlChecks(path, root, text, yq)
		case suffix == ".toml":
			found = []Outcome{tomlCheck(path, text)}
		case isContainerfile(py.Name(file), text):
			var outcome Outcome
			outcome, err = c.run("hadolint", []string{"hadolint", "--no-color", "--", path}, path, root)
			found = []Outcome{outcome}
		default:
			uncovered = append(uncovered, path)
		}
		if err != nil {
			return nil, nil, err
		}
		outcomes = append(outcomes, found...)
	}
	semgrep, err := c.semgrepCheck(scanned, root)
	if err != nil {
		return nil, nil, err
	}
	return append(outcomes, semgrep...), uncovered, nil
}

// relativeTo is Path(file).relative_to(root).as_posix().
func relativeTo(file, root string) string {
	if file == root {
		return "."
	}
	return strings.TrimPrefix(file, strings.TrimSuffix(root, "/")+"/")
}

// report prints one line per outcome and the summary; exit 1 when a check failed.
func report(out io.Writer, outcomes []Outcome, uncovered []string, total int) int {
	counts := map[string]int{}
	for _, outcome := range outcomes {
		lines := py.Splitlines(outcome.Detail)
		short := outcome.State == "not run"
		line := fmt.Sprintf("%-8s %-10s %s", outcome.State, outcome.Check, outcome.Path)
		if short {
			line += ": " + outcome.Detail
		}
		fmt.Fprintln(out, line)
		if !short {
			for _, detail := range lines[:min(len(lines), OutputLines)] {
				fmt.Fprintln(out, "    "+detail)
			}
			if len(lines) > OutputLines {
				fmt.Fprintf(out, "    [... %d more lines: run %s itself]\n", len(lines)-OutputLines, outcome.Check)
			}
		}
		counts[outcome.State]++
	}
	fmt.Fprintf(out, "%d file(s): %d passed, %d failed, %d not run; %d without a generic check\n", total,
		counts["passed"], counts["failed"], counts["not run"], len(uncovered))
	if len(uncovered) > 0 {
		line := "no generic check (use the project's own): " + strings.Join(uncovered[:min(len(uncovered), OutputLines)], ", ")
		if len(uncovered) > OutputLines {
			line += fmt.Sprintf(", and %d more", len(uncovered)-OutputLines)
		}
		fmt.Fprintln(out, line)
	}
	if counts["failed"] > 0 {
		return 1
	}
	return 0
}

// isRelativeTo is Path(file).is_relative_to(root).
func isRelativeTo(file, root string) bool {
	return file == root || strings.HasPrefix(file, strings.TrimSuffix(root, "/")+"/")
}

// Main runs focused-checks with argv (without the program name).
func Main(argv []string, deps Deps) int {
	deps.fill()
	paragraphs := strings.SplitN(doc, "\n\n", 3)
	parser := cli.New(deps.Prog, paragraphs[0])
	parser.RawDescription, parser.Epilog = true, paragraphs[2]
	parser.Stdout, parser.Stderr = deps.Stdout, deps.Stderr
	var paths []string
	var base string
	var shfmtOn, shfmtOff bool
	parser.Args(&paths, "paths", cli.Any, "files to check (default: the changed ones)").Metavar("PATH")
	parser.String(&base, "compare with the merge base of HEAD and REF", "--base").Metavar("REF")
	parser.Exclusive(parser.Flag(&shfmtOn, "check shell formatting in any case", "--shfmt"),
		parser.Flag(&shfmtOff, "never check shell formatting", "--no-shfmt"))
	if status, ok := parser.Run(argv); !ok {
		return status
	}
	if len(paths) > 0 && base != "" {
		parser.PrintError("--base selects the changed files: it excludes PATH")
		return cli.ExitUsage
	}
	c := &checker{deps}
	outcomes, uncovered, total, err := func() ([]Outcome, []string, int, error) {
		top, err := c.git(deps.Dir, "rev-parse", "--show-toplevel")
		if err != nil {
			return nil, nil, 0, err
		}
		root := py.Resolve(py.Strip(top), deps.Dir)
		var files []string
		if len(paths) > 0 {
			for _, path := range paths {
				shown := py.PurePath(path)
				// The directory is resolved, the file is not: a link stays visible as one.
				file := strings.TrimSuffix(py.Resolve(parentOf(shown), deps.Dir), "/") + "/" + py.Name(shown)
				if py.Name(shown) == "" {
					file = py.Resolve(parentOf(shown), deps.Dir)
				}
				info, statErr := os.Stat(file)
				if statErr != nil || !info.Mode().IsRegular() || !isRelativeTo(file, root) {
					return nil, nil, 0, &CheckError{shown + ": not a file of " + root}
				}
				files = append(files, file)
			}
		} else if files, err = c.changedFiles(root, base); err != nil {
			return nil, nil, 0, err
		}
		shfmt := shfmtOn
		if !shfmtOn && !shfmtOff {
			if shfmt, err = c.usesShfmt(root); err != nil {
				return nil, nil, 0, err
			}
		}
		outcomes, uncovered, err := c.check(files, root, shfmt)
		return outcomes, uncovered, len(files), err
	}()
	if err != nil {
		fmt.Fprintln(deps.Stderr, "focused_checks: "+err.Error())
		return 2
	}
	return report(deps.Stdout, outcomes, uncovered, total)
}

// parentOf is str(PurePosixPath(path).parent).
func parentOf(path string) string {
	parts := py.Parts(path)
	switch {
	case len(parts) == 0:
		return "."
	case len(parts) == 1 && strings.HasPrefix(parts[0], "/"):
		return parts[0]
	case len(parts) == 1:
		return "."
	}
	parent := parts[:len(parts)-1]
	if strings.HasPrefix(parent[0], "/") {
		return parent[0] + strings.Join(parent[1:], "/")
	}
	return strings.Join(parent, "/")
}
