package gitff

import (
	"bytes"
	"fmt"
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	localS         = 30.0 // a local git call never needs longer
	rexS           = 10.0 // one Rex CLI call, at most
	rexUnreachable = 4    // rex's exit status when the server could not be reached
	noRex          = 127  // the managed ~/.local/bin/rex shim without a Rex CLI behind it
	terminal       = "com.superlogical.terminal"
)

// skip is a repository left as it is, for the stated reason.
type skip struct{ reason string }

func (s *skip) Error() string { return s.reason }

func skipf(format string, args ...any) *skip { return &skip{fmt.Sprintf(format, args...)} }

// run is one git-ff-default run: its deadline (time.Now's monotonic clock), the in-use lookups.
type run struct {
	deadline time.Time
	infinite bool
}

// left is what is left of the run's budget, at most capS seconds; a skip once it is spent.
func (r *run) left(capS float64) (float64, error) {
	if r.infinite {
		return capS, nil
	}
	remaining := time.Until(r.deadline).Seconds()
	if remaining <= 0 {
		return 0, &skip{"time budget spent (--timeout)"}
	}
	return math.Min(capS, remaining), nil
}

// result is a finished command's exit status and output.
type result struct {
	code           int
	stdout, stderr string
}

// gitEnv is the process environment with git's prompts off and the C locale.
func gitEnv() []string {
	return append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=never", "LC_ALL=C")
}

// git is git in its own session (no terminal to prompt on), killed with its children when the budget runs out.
func (r *run) git(dir string, network bool, args ...string) (result, error) {
	capS := localS
	if network {
		capS = math.Inf(1)
	}
	timeout, err := r.left(capS)
	if err != nil {
		return result{}, err
	}
	command := exec.Command("git", append([]string{"-C", dir}, args...)...)
	command.Env = gitEnv()
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Start(); err != nil {
		return result{}, err // Popen's OSError: Python's traceback
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	var expired <-chan time.Time
	if !math.IsInf(timeout, 1) {
		timer := time.NewTimer(time.Duration(timeout * float64(time.Second)))
		defer timer.Stop()
		expired = timer.C
	}
	select {
	case err = <-done:
	case <-expired:
		syscall.Kill(-command.Process.Pid, syscall.SIGKILL) // git fetch and its ssh too
		<-done
		budget := ""
		if network {
			budget = " (the run budget, --timeout)"
		}
		return result{}, skipf("git %s timed out after %s s%s", args[0], strconv.FormatFloat(math.RoundToEven(timeout),
			'f', 0, 64), budget)
	}
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		return result{}, err
	}
	return result{code, stdout.String(), stderr.String()}, nil
}

// firstLine is a failed git's first meaningful line (hints dropped), at most 200 characters.
func firstLine(r result) string {
	var lines []string
	for _, line := range splitLines(r.stderr + "\n" + r.stdout) {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	var kept []string
	for _, line := range lines {
		if !strings.HasPrefix(line, "hint:") {
			kept = append(kept, line)
		}
	}
	if len(kept) == 0 {
		kept = lines
	}
	text := fmt.Sprintf("exit %d", r.code)
	if len(kept) > 0 {
		text = kept[0]
	}
	if runes := []rune(text); len(runes) > 200 {
		text = string(runes[:200])
	}
	return text
}

// splitLines is str.splitlines for git's output (\n, \r\n and \r).
func splitLines(text string) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	return strings.FieldsFunc(text, func(r rune) bool { return r == '\n' || r == '\r' })
}

// primary is the main working tree of the repository that holds path.
func (r *run) primary(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", &skip{"no such path"}
	}
	where := path
	if !info.IsDir() {
		where = parent(path)
	}
	listing, err := r.git(where, false, "worktree", "list", "--porcelain")
	if err != nil {
		return "", err
	}
	if listing.code != 0 {
		return "", &skip{"not a git repository"}
	}
	block, _, _ := strings.Cut(listing.stdout, "\n\n")
	head := splitLines(block)
	bare := false
	for _, line := range head[min(1, len(head)):] {
		bare = bare || line == "bare"
	}
	if len(head) == 0 || !strings.HasPrefix(head[0], "worktree ") || bare {
		return "", &skip{"bare repository, no checkout"}
	}
	return purePath(strings.TrimPrefix(head[0], "worktree ")), nil
}

// parent is pathlib's Path(path).parent of an absolute path.
func parent(path string) string {
	index := strings.LastIndexByte(path, '/')
	if index <= 0 {
		return "/"
	}
	return path[:index]
}

// defaultBranch is origin/HEAD's branch, else the remote's HEAD (network); "" when neither is known.
func (r *run) defaultBranch(top string) (string, error) {
	local, err := r.git(top, false, "symbolic-ref", "-q", "--short", "refs/remotes/origin/HEAD")
	if err != nil {
		return "", err
	}
	if name := strings.TrimSpace(local.stdout); local.code == 0 && strings.HasPrefix(name, "origin/") {
		return strings.TrimPrefix(name, "origin/"), nil
	}
	remote, err := r.git(top, true, "ls-remote", "--symref", "origin", "HEAD")
	if err != nil {
		return "", err
	}
	for _, line := range splitLines(remote.stdout) {
		if strings.HasPrefix(line, "ref: refs/heads/") && strings.HasSuffix(line, "\tHEAD") {
			return line[len("ref: refs/heads/") : len(line)-len("\tHEAD")], nil
		}
	}
	return "", nil
}

func (r *run) count(top, spec string) (int, error) {
	counted, err := r.git(top, false, "rev-list", "--count", spec)
	if err != nil {
		return 0, err
	}
	text := strings.TrimSpace(counted.stdout)
	number, convErr := strconv.Atoi(text)
	if counted.code != 0 || convErr != nil || strings.ContainsAny(text, "+-") {
		return 0, nil
	}
	return number, nil
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// fastForward updates the checkout's default branch when it is safe; the outcome, or a skip.
func (r *run) fastForward(top string, inUse func() ([]string, error)) (string, error) {
	origin, err := r.git(top, false, "config", "--get", "remote.origin.url")
	if err != nil {
		return "", err
	}
	if origin.code != 0 {
		return "", &skip{"no origin remote"}
	}
	branch, err := r.git(top, false, "symbolic-ref", "-q", "--short", "HEAD")
	if err != nil {
		return "", err
	}
	if branch.code != 0 {
		return "", &skip{"detached HEAD"}
	}
	current := strings.TrimSpace(branch.stdout)
	def, err := r.defaultBranch(top)
	if err != nil {
		return "", err
	}
	if def != "" && current != def { // no fetch: nothing here would be updated
		return "", skipf("on branch %s, default %s", current, def)
	}
	if inUse != nil {
		who, err := inUse()
		if err != nil {
			return "", err
		}
		if len(who) > 0 {
			listed := strings.Join(who[:min(4, len(who))], ", ")
			if len(who) > 4 {
				listed += fmt.Sprintf(" and %d more", len(who)-4)
			}
			return "", skipf("in use by %s; --force updates anyway", listed)
		}
	}
	fetch, err := r.git(top, true, "fetch", "--quiet", "origin")
	if err != nil {
		return "", err
	}
	if fetch.code != 0 {
		return "", skipf("fetch failed: %s", firstLine(fetch))
	}
	if def == "" {
		if def, err = r.defaultBranch(top); err != nil {
			return "", err
		}
	}
	if def == "" {
		return "", &skip{"default branch unknown (no origin/HEAD, remote HEAD unreadable)"}
	}
	if current != def {
		return "", skipf("on branch %s, default %s", current, def)
	}
	upstream := "refs/remotes/origin/" + def
	verify, err := r.git(top, false, "rev-parse", "--verify", "--quiet", upstream)
	if err != nil {
		return "", err
	}
	if verify.code != 0 {
		return "", skipf("origin/%s not fetched", def)
	}
	behind, err := r.count(top, "HEAD.."+upstream)
	if err != nil {
		return "", err
	}
	ahead, err := r.count(top, upstream+"..HEAD")
	if err != nil {
		return "", err
	}
	if behind == 0 {
		extra := ""
		if ahead > 0 {
			extra = fmt.Sprintf(", %d local commit%s ahead", ahead, plural(ahead))
		}
		return fmt.Sprintf("%s up to date (origin/%s%s)", def, def, extra), nil
	}
	if ahead > 0 {
		return "", skipf("%s has diverged from origin/%s: %d local, %d upstream", def, def, ahead, behind)
	}
	merge, err := r.git(top, false, "merge", "--ff-only", "--quiet", upstream)
	if err != nil {
		return "", err
	}
	if merge.code != 0 {
		return "", skipf("git refused the fast-forward: %s", firstLine(merge))
	}
	return fmt.Sprintf("%s fast-forwarded %d commit%s (origin/%s)", def, behind, plural(behind), def), nil
}
