package forgetask

// Errors, the repository record and bounded git and gh calls (the former Python's forge/core.py, removed by #307).

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

const configPath = ".agents/forge.toml"

var (
	defaultStatus = [][2]string{{"start", "In progress"}, {"merged", "Done"}}
	methods       = []string{"merge", "squash", "rebase"}
)

const (
	pollTries = 6
	// gh's agent hint ("use gh event listen instead of polling"): dropped from all gh output.
	ghHintStart = "hint: if you need to wait for"
	ghHintEnd   = "Event subscriptions are in preview"
)

// Stop is a condition that needs a human; nothing after it was done (exit 1, "needs a human: <message>").
type Stop struct{ Message string }

func (s *Stop) Error() string { return s.Message }

func stopf(format string, args ...any) error { return &Stop{fmt.Sprintf(format, args...)} }

// ExpectedJobs is one [[expected_jobs]] entry: when a changed path matches Paths, each job must have passed on the
// head.
type ExpectedJobs struct {
	Workflow string   // the workflow file, e.g. .github/workflows/unit.yml (a run's `path`)
	Jobs     []string // job names as the run's jobs listing names them (each matrix instance its own)
	Paths    []string // GitHub `paths` filter patterns, in order; a leading ! negates
}

// PackageNotice is [post_merge.packages]: when the merged diff touches Paths, finish prints Command for each synced
// machine.
type PackageNotice struct {
	Paths   []string
	Command string
}

// MachineSkip is [post_merge.skip]: the post-merge loop skips a machine whose File (a JSON object under its home)
// has Key set to one of Values.
type MachineSkip struct {
	File, Key string
	Values    []string
}

// PostMerge is [post_merge]: the command run after the fast-forwards and its timeout in seconds.
type PostMerge struct {
	Command string
	Timeout float64
}

// Repo is the repository and its policy.
type Repo struct {
	Slug, Remote, Top string
	MergeMethod       string // "" when unset
	Project           string // "" when unset
	Status            *ordered
	MergeQueue        bool
	RequiredChecks    []string
	PostMerge         *PostMerge
	BaseRef           string // refs/remotes/<remote>/<default branch>, as fetched
	Source            string // the Config line: where the policy was read
	Warning           string
	MergeAuthor       string // "git": the merge commit's author email is this checkout's user.email
	Develop           string // the long-lived branch feature PRs target (opt-in)
	ExpectedJobs      []ExpectedJobs
	Packages          *PackageNotice
	MachineSkip       *MachineSkip
}

// ordered is a dict of strings in insertion order (a [status] table).
type ordered struct {
	keys   []string
	values map[string]string
}

func newOrdered() *ordered { return &ordered{values: map[string]string{}} }

func (o *ordered) set(key, value string) {
	if _, ok := o.values[key]; !ok {
		o.keys = append(o.keys, key)
	}
	o.values[key] = value
}

func (o *ordered) get(key string) (string, bool) {
	value, ok := o.values[key]
	return value, ok
}

// stripGHHint is text without gh's agent hint block: from its `hint: if you need to wait for` line through the
// `Event subscriptions are in preview` line (or the end of the hint's indented lines).
func stripGHHint(text string) string {
	if !strings.Contains(text, ghHintStart) {
		return text
	}
	lines := splitKeepEnds(text)
	var kept strings.Builder
	for index := 0; index < len(lines); {
		if !strings.HasPrefix(lines[index], ghHintStart) {
			kept.WriteString(lines[index])
			index++
			continue
		}
		index++
		for index < len(lines) && lines[index] != "" && (lines[index][0] == ' ' || lines[index][0] == '\t') {
			index++
			if strings.Contains(lines[index-1], ghHintEnd) {
				break
			}
		}
	}
	return kept.String()
}

// result is a finished command: its exit status and output (text, newlines translated as Python's text mode does).
type result struct {
	code           int
	stdout, stderr string
}

// app is one run: the environment, working directory and streams commands use.
type app struct {
	ctx     context.Context
	environ []string
	dir     string
	stdout  io.Writer
	stderr  io.Writer
	sleep   func(time.Duration)
	command string // the subcommand, for messages

	archiveEnv, discardEnv bool // finish's .env guard (envguard.go)

	pollSeconds      float64
	openIssuesLimit  int
	machineLocate    float64
	machineFF        float64
	postMergeGrace   float64
	listTimeout      float64
	muxMargin        float64
	resolveTimeout   float64
	jobStatusSeconds float64

	// Test seams, set only by this package's tests: the post-merge SSH call and the remote-branch read after the
	// deletion push.
	sshHook       func(target, script string, timeout float64) (*result, error)
	remoteSHASeam func(remote, branch, cwd string) (string, error)
}

func (a *app) getenv(key string) string {
	value, _ := lookupEnv(a.environ, key)
	return value
}

func lookupEnv(environ []string, key string) (string, bool) {
	value, found := "", false
	for _, entry := range environ {
		if k, v, ok := strings.Cut(entry, "="); ok && k == key {
			value, found = v, true
		}
	}
	return value, found
}

// withEnv is environ with key set to value.
func withEnv(environ []string, key, value string) []string {
	out := make([]string, 0, len(environ)+1)
	for _, entry := range environ {
		if k, _, _ := strings.Cut(entry, "="); k != key {
			out = append(out, entry)
		}
	}
	return append(out, key+"="+value)
}

// lookPath finds name as Python's subprocess does: a name with a slash as it is, else the first executable regular
// file of that name on environ's PATH.
func lookPath(name string, environ []string) (string, error) {
	if strings.Contains(name, "/") {
		return name, nil
	}
	path, ok := lookupEnv(environ, "PATH")
	if !ok {
		path = "/bin:/usr/bin"
	}
	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			dir = "."
		}
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", &os.PathError{Op: "exec", Path: name, Err: syscall.ENOENT}
}

// which is shutil.which(name) on environ's PATH ("" when absent).
func which(name string, environ []string) string {
	found, err := lookPath(name, environ)
	if err != nil {
		return ""
	}
	return found
}

// pyOSError is str() of the OSError Python raises for err ("[Errno 2] No such file or directory: 'gh'").
func pyOSError(err error) string {
	var pathError *fs.PathError
	var errno syscall.Errno
	if errors.As(err, &errno) {
		text := errno.Error()
		if text != "" {
			text = strings.ToUpper(text[:1]) + text[1:]
		}
		if errors.As(err, &pathError) {
			return fmt.Sprintf("[Errno %d] %s: %s", int(errno), text, jsonvalue.Repr(pathError.Path))
		}
		return fmt.Sprintf("[Errno %d] %s", int(errno), text)
	}
	return err.Error()
}

// translateNewlines is Python's universal newlines (text=True): \r\n and \r read as \n.
func translateNewlines(text string) string {
	return strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
}

// start prepares argv: the executable found on the run's PATH, cwd checked as Python's child would check it.
func (a *app) prepare(ctx context.Context, cwd string, environ []string, argv []string) (*exec.Cmd, error) {
	for _, arg := range argv {
		if strings.ContainsRune(arg, 0) {
			return nil, errors.New("embedded null byte")
		}
	}
	path, err := lookPath(argv[0], environ)
	if err != nil {
		return nil, err
	}
	dir := cwd
	if dir == "" {
		dir = a.dir
	}
	if dir != "" {
		if info, err := os.Stat(dir); err != nil {
			return nil, &os.PathError{Op: "chdir", Path: cwd, Err: errnoOf(err)}
		} else if !info.IsDir() {
			return nil, &os.PathError{Op: "chdir", Path: cwd, Err: syscall.ENOTDIR}
		}
	}
	command := exec.CommandContext(ctx, path, argv[1:]...)
	command.Args[0] = argv[0]
	command.Dir, command.Env = dir, environ
	return command, nil
}

func errnoOf(err error) error {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return errno
	}
	return syscall.ENOENT
}

// exitCode is Popen.returncode: the exit status, or -N for a signal.
func exitCode(state *os.ProcessState) int {
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return -int(status.Signal())
	}
	return state.ExitCode()
}

// run is the Python's run(): argv with its output captured (gh's hint dropped), a Stop when it cannot start
// ("<name> is not available: ...") or, with check, when it fails.
func (a *app) run(cwd string, check bool, argv ...string) (*result, error) {
	command, err := a.prepare(a.ctx, cwd, a.environ, argv)
	if err != nil {
		return nil, stopf("%s is not available: %s", argv[0], pyOSError(err))
	}
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil && command.ProcessState == nil {
		return nil, stopf("%s is not available: %s", argv[0], pyOSError(err))
	}
	out := &result{exitCode(command.ProcessState), translateNewlines(stdout.String()),
		translateNewlines(stderr.String())}
	if argv[0] == "gh" {
		out.stdout, out.stderr = stripGHHint(out.stdout), stripGHHint(out.stderr)
	}
	if check && out.code != 0 {
		detail := out.stderr
		if detail == "" {
			detail = out.stdout
		}
		return nil, stopf("`%s` failed: %s", strings.Join(argv[:min(4, len(argv))], " "), pyStrip(detail))
	}
	return out, nil
}

// git runs git with check and returns its stripped stdout.
func (a *app) git(cwd string, args ...string) (string, error) {
	out, err := a.run(cwd, true, append([]string{"git"}, args...)...)
	if err != nil {
		return "", err
	}
	return pyStrip(out.stdout), nil
}

// ghJSON is json.loads of gh's output (a malformed document is the Python's JSONDecodeError).
func (a *app) ghJSON(args ...string) (any, error) {
	out, err := a.run("", true, append([]string{"gh"}, args...)...)
	if err != nil {
		return nil, err
	}
	return loads(out.stdout), nil
}

// loads is json.loads, raising the Python's JSONDecodeError on a malformed document.
func loads(text string) any {
	value, err := jsonvalue.Decode([]byte(text))
	if err != nil {
		raise("json.decoder.JSONDecodeError", "%s", err)
	}
	return value
}

// variable is one GraphQL variable, in the order given (an int is passed with -F).
type variable struct {
	key   string
	value any
}

func (a *app) graphql(query string, variables ...variable) (any, error) {
	args := []string{"api", "graphql", "-f", "query=" + query}
	for _, v := range variables {
		switch value := v.value.(type) {
		case int:
			args = append(args, "-F", fmt.Sprintf("%s=%d", v.key, value))
		default:
			args = append(args, "-f", fmt.Sprintf("%s=%s", v.key, value))
		}
	}
	data, err := a.ghJSON(args...)
	if err != nil {
		return nil, err
	}
	return item(data, "data"), nil
}

// worktrees maps branch name -> worktree path.
func (a *app) worktrees(cwd string) (map[string]string, error) {
	out, err := a.git(cwd, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	trees := map[string]string{}
	path := ""
	for _, line := range pySplitLines(out) {
		if rest, ok := strings.CutPrefix(line, "worktree "); ok {
			path = rest
		} else if rest, ok := strings.CutPrefix(line, "branch refs/heads/"); ok && path != "" {
			trees[rest] = path
		}
	}
	return trees, nil
}

func (a *app) requireClean(path, what string) error {
	dirty, err := a.git(path, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return err
	}
	if dirty != "" {
		return stopf("the %s worktree %s is not clean:\n%s", what, path, dirty)
	}
	return nil
}

// remoteSHA is the remote branch's commit ("" when absent).
func (a *app) remoteSHA(remote, branch, cwd string) (string, error) {
	out, err := a.run(cwd, true, "git", "ls-remote", remote, "refs/heads/"+branch)
	if err != nil {
		return "", err
	}
	if fields := strings.Fields(out.stdout); len(fields) > 0 {
		return fields[0], nil
	}
	return "", nil
}

// poll reads until done or POLL_TRIES reads, sleeping the poll interval between them.
func poll[T any](a *app, read func() (T, error), done func(T) bool) (T, error) {
	value, err := read()
	if err != nil {
		return value, err
	}
	for range pollTries - 1 {
		if done(value) {
			break
		}
		a.sleep(seconds(a.pollSeconds))
		if err := a.ctx.Err(); err != nil { // interrupted: Main exits 130
			return value, err
		}
		if value, err = read(); err != nil {
			return value, err
		}
	}
	return value, nil
}

func seconds(value float64) time.Duration { return time.Duration(value * float64(time.Second)) }

var (
	remotePattern = regexp.MustCompile(`^(?i:(?:[a-z][a-z0-9+.-]*://)?(?:[^@/\s]+@)?([^/:\s]+)(?::\d+)?[:/](.+?)(?:\.git)?/*)$`)
	remoteName    = regexp.MustCompile(`^[a-z0-9._-]+(/[a-z0-9._-]+)+$`)
)

// normalizeRemote is `host/owner/repo`, lowercase, for a network remote; "" for a local path or file URL (the same as
// engram's and the lane engine's, mirrored because forge-task is installed on its own).
func normalizeRemote(url string) string {
	if url == "" || strings.HasPrefix(url, "file:") || strings.HasPrefix(url, "/") || strings.HasPrefix(url, ".") {
		return ""
	}
	match := remotePattern.FindStringSubmatch(pyStrip(url))
	if match == nil {
		return ""
	}
	name := strings.ToLower(match[1] + "/" + match[2])
	if remoteName.MatchString(name) && !strings.Contains(name, "..") {
		return name
	}
	return ""
}
