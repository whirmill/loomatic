package lane

// The lane's repository: origin, fresh main, worktrees (checkouts.py).

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/entries"
	"github.com/whirmill/loomatic/tools/loomux/internal/job"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/service"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// jobFinal are loomux-job's finished states.
var jobFinal = []string{"done", "failed", "stopped", "gone"}

// runText runs argv (stdin closed) bounded by timeout: exit code, stdout, stderr; err when it cannot start or timed
// out (subprocess.run's OSError and SubprocessError).
func runText(argv []string, timeout time.Duration, env []string) (int, string, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	command := exec.CommandContext(ctx, argv[0], argv[1:]...)
	command.Env = env
	var out, errOut bytes.Buffer
	command.Stdout, command.Stderr = &out, &errOut
	err := command.Run()
	if ctx.Err() != nil {
		return -1, out.String(), errOut.String(), fmt.Errorf("Command '%s' timed out after %s seconds",
			jsonvalue.Repr(argv), jsonvalue.FormatG(timeout.Seconds()))
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return provider.ExitCode(exit.ProcessState), out.String(), errOut.String(), nil
	}
	if err != nil {
		return -1, "", "", err
	}
	return 0, out.String(), errOut.String(), nil
}

// GitOrigin is the raw remote.origin.url of the repository at path ("" for none).
func GitOrigin(path string) string {
	code, out, _, err := runText([]string{"git", "-C", path, "config", "--get", "remote.origin.url"}, 10*time.Second,
		nil)
	if err != nil || code != 0 {
		return ""
	}
	return strings.TrimSpace(out)
}

// PrimaryCheckout is the primary checkout (main worktree) of the repository at path ("" for none).
func PrimaryCheckout(path string) string {
	code, out, _, err := runText([]string{"git", "-C", path, "rev-parse", "--path-format=absolute", "--git-common-dir"},
		10*time.Second, nil)
	common := strings.TrimSpace(out)
	if err != nil || code != 0 || common == "" || filepath.Base(common) != ".git" {
		return ""
	}
	return realpath(filepath.Dir(common))
}

// PrimaryBranch is the branch checked out in the primary checkout of the repository at path ("" for none).
func PrimaryBranch(path string) string {
	primary := PrimaryCheckout(path)
	if primary == "" {
		return ""
	}
	code, out, _, err := runText([]string{"git", "-C", primary, "symbolic-ref", "--quiet", "--short", "HEAD"},
		10*time.Second, nil)
	if err != nil || code != 0 {
		return ""
	}
	return strings.TrimSpace(out)
}

// runGroup runs argv in a session of its own (so a timeout kills its whole group): exit code, stdout, stderr.
func runGroup(argv []string, timeout time.Duration, env []string, stdoutTo bool) (int, string, string, bool, error) {
	command := exec.Command(argv[0], argv[1:]...)
	command.Env = env
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	var out, errOut bytes.Buffer
	if stdoutTo {
		command.Stdout = &out
	}
	command.Stderr = &errOut
	if err := command.Start(); err != nil {
		return 0, "", "", false, err
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	select {
	case <-done:
	case <-time.After(timeout):
		syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
		<-done
		return 0, out.String(), errOut.String(), true, nil
	}
	return provider.ExitCode(command.ProcessState), out.String(), errOut.String(), false, nil
}

// FreshMain fast-forwards the primary checkout of cwd's repository with git-ff-default: its line, never fatal.
func FreshMain(cwd string, busy [][2]string, ownPane string) string {
	tool, err := exec.LookPath("git-ff-default")
	if err != nil {
		return "fresh main skipped (git-ff-default not installed)"
	}
	primary := ""
	if len(busy) > 0 {
		primary = PrimaryCheckout(cwd)
	}
	for _, entry := range busy {
		if primary != "" && realpath(entry[1]) == primary {
			return fmt.Sprintf("fresh main skipped (%s is in use by lane %s)", primary, entry[0])
		}
	}
	env := append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if ownPane != "" {
		env = append(env, "HERDR_PANE_ID="+ownPane)
	}
	code, out, errOut, timedOut, err := runGroup([]string{tool, cwd}, seconds(FreshMainS), env, true)
	if err != nil {
		return fmt.Sprintf("fresh main: git-ff-default failed (%s)", osErrorText(err))
	}
	if timedOut {
		return fmt.Sprintf("fresh main: git-ff-default timed out after %s s", jsonvalue.FormatG(FreshMainS))
	}
	var lines []string
	for _, line := range splitLines(out) {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	text := cut(strings.Join(lines, "; "), 300)
	if code == 0 {
		return "fresh main: " + orDefault(text, "(no output)")
	}
	detail := orDefault(text, orDefault(tail(collapseSpaces(errOut), 300), "no output"))
	return fmt.Sprintf("fresh main: git-ff-default exit %d: %s", code, detail)
}

// LaneFreshMain is FreshMain here, skipped when a recorded lane here works in the primary checkout.
func LaneFreshMain(cwd, exclude, ownPane string) string {
	var busy [][2]string
	for _, row := range LaneRecords(".lane") {
		if row.Lane != exclude && !row.Record.Truthy("machine") && row.Record.Truthy("cwd") {
			busy = append(busy, [2]string{row.Lane, jsonvalue.Str(row.Record.Value("cwd"))})
		}
	}
	return FreshMain(cwd, busy, ownPane)
}

const originFetchS = 60.0

// OriginBranch is whether origin has branch, after fetching it into origin/<branch>: (found, note).
func OriginBranch(repo, branch string) (bool, string) {
	if GitOrigin(repo) == "" {
		return false, ""
	}
	ref := "refs/remotes/origin/" + branch
	env := append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	code, _, errOut, timedOut, err := runGroup([]string{"git", "-C", repo, "fetch", "--quiet", "--no-tags", "origin",
		"+refs/heads/" + branch + ":" + ref}, seconds(originFetchS), env, false)
	switch {
	case err != nil:
		errOut, code = osErrorText(err), -1
	case timedOut:
		errOut, code = fmt.Sprintf("timed out after %s s", jsonvalue.FormatG(originFetchS)), -1
	}
	if code == 0 {
		return true, ""
	}
	if strings.Contains(errOut, "couldn't find remote ref") {
		return false, ""
	}
	known, _, _, failure := runText([]string{"git", "-C", repo, "show-ref", "--verify", "--quiet", ref},
		30*time.Second, nil)
	found := failure == nil && known == 0
	detail := orDefault(tail(collapseSpaces(errOut), 200), fmt.Sprintf("exit %d", code))
	fallback := "no origin/" + branch + " known"
	if found {
		fallback = "using the origin/" + branch + " already fetched"
	}
	return found, fmt.Sprintf("fetch of origin/%s failed (%s); %s", branch, detail, fallback)
}

// UpstreamOf is the upstream (short name) of the local branch ("" for none).
func UpstreamOf(repo, branch string) string {
	code, out, _, err := runText([]string{"git", "-C", repo, "for-each-ref", "--format=%(upstream:short)",
		"refs/heads/" + branch}, 30*time.Second, nil)
	if err != nil || code != 0 {
		return ""
	}
	return strings.TrimSpace(out)
}

// worktreeNames refuses a --wt-branch or --base this does not accept.
func worktreeNames(branch string, base *string) error {
	if !BranchName.MatchString(branch) || strings.Contains(branch, "..") {
		return Fail("--wt-branch %s is no branch name this accepts (%s)", jsonvalue.Quote(branch), BranchNamePattern)
	}
	if base != nil && (!BranchName.MatchString(*base) || strings.Contains(*base, "..")) {
		return Fail("--base %s is no ref this accepts (%s)", jsonvalue.Quote(*base), BranchNamePattern)
	}
	return nil
}

// commitOf is the commit rev names in repo ("" for none).
func commitOf(repo, rev string) string {
	code, out, _, err := runText([]string{"git", "-C", repo, "rev-parse", "--verify", "--quiet", rev + "^{commit}"},
		30*time.Second, nil)
	if err != nil || code != 0 {
		return ""
	}
	return strings.TrimSpace(out)
}

// ForwardedBase checks a forwarded --wt-branch start's --base before anything is made (#407), so its every refusal
// says nothing was created. --base origin/<ref> is fetched first (its own branch's too): the coordinator named the base
// it sees, this clone's origin refs may lag it, and a stale origin/<ref> origin no longer has is no base. A new branch
// that origin already has takes no other --base (MakeWorktree tracks it); a new branch's --base must name a commit
// here. A branch that exists here at another commit than --base's is refused: a forwarded start neither moves it nor
// ignores --base (a local start still says "--base ignored").
func ForwardedBase(repo, branch string, base *string) error {
	if err := worktreeNames(branch, base); err != nil || base == nil || *base == "" {
		return err
	}
	code, _, _, err := runText([]string{"git", "-C", repo, "show-ref", "--verify", "--quiet", "refs/heads/" + branch},
		30*time.Second, nil)
	if err != nil {
		return Fail("git show-ref %s in %s: %s", branch, repo, osErrorText(err))
	}
	existing := code == 0
	own := *base == "origin/"+branch // a new branch's own origin/<branch>: MakeWorktree fetches it again and says why
	if ref, ok := strings.CutPrefix(*base, "origin/"); ok && ref != "" {
		found, note := OriginBranch(repo, ref)
		if !found {
			why := "origin has no branch " + ref
			if note != "" {
				why = note
			}
			return Fail("--base %s: %s in %s; nothing was created", *base, why, repo)
		}
		if note != "" && (existing || !own) {
			fmt.Fprintln(stdout, "warning: "+note)
		}
	}
	at := commitOf(repo, *base)
	if at == "" {
		return Fail("--base %s names no commit in %s; nothing was created", *base, repo)
	}
	if !existing {
		if !own {
			return onOriginAlready(repo, branch, *base)
		}
		return nil
	}
	return branchAt(repo, branch, *base, at)
}

// onOriginAlready refuses a forwarded start of a new branch origin already has with another --base: two candidate
// bases (MakeWorktree would track origin's).
func onOriginAlready(repo, branch, base string) error {
	if tracked, _ := OriginBranch(repo, branch); tracked {
		return Fail("--wt-branch %s exists on origin (origin/%s) and --base %s names another base: two "+
			"candidate bases. Drop --base to track origin/%s, or pick another branch name; nothing was created",
			branch, branch, base, branch)
	}
	return nil
}

// branchAt is the refusal of a forwarded start whose --wt-branch exists in repo at another commit than at, the commit
// --base names (nil when the branch is absent or there).
func branchAt(repo, branch, base, at string) error {
	tip := commitOf(repo, "refs/heads/"+branch)
	if tip != "" && tip != at {
		return Fail("--wt-branch %s already exists in %s at %s, and --base %s is %s: a forwarded start neither moves "+
			"the branch nor ignores --base. Drop --base to reuse the branch as it is, or pick another branch name; "+
			"nothing was created", branch, repo, cut(tip, 12), base, cut(at, 12))
	}
	return nil
}

// MakeWorktree is the Worktrunk worktree of branch in the repository at repo, on this machine.
func MakeWorktree(repo, branch string, base *string) (*jsonvalue.Object, error) {
	if err := worktreeNames(branch, base); err != nil {
		return nil, err
	}
	tool, err := exec.LookPath("wt")
	if err != nil {
		return nil, Fail("wt (Worktrunk) is not installed on the lane's machine")
	}
	code, _, _, err := runText([]string{"git", "-C", repo, "show-ref", "--verify", "--quiet", "refs/heads/" + branch},
		30*time.Second, nil)
	if err != nil {
		return nil, Fail("git show-ref %s in %s: %s", branch, repo, osErrorText(err))
	}
	existing := code == 0
	tracked, note := false, ""
	if !existing {
		tracked, note = OriginBranch(repo, branch)
	}
	if tracked && base != nil && *base != "origin/"+branch {
		return nil, Fail("--wt-branch %s exists on origin (origin/%s) and --base %s names another base: two "+
			"candidate bases. Drop --base to track origin/%s, or pick another branch name", branch, branch, *base,
			branch)
	}
	create := !existing && !tracked
	argv := []string{tool, "-C", repo, "switch"}
	if create {
		argv = append(argv, "--create")
	}
	argv = append(argv, branch)
	if base != nil && *base != "" && create {
		argv = append(argv, "--base", *base)
	}
	argv = append(argv, "--no-cd", "--no-hooks", "--format", "json")
	code, out, errOut, err := runText(argv, 180*time.Second, nil)
	if err != nil {
		return nil, Fail("wt switch %s in %s: %s", branch, repo, osErrorText(err))
	}
	payload := jsonvalue.DecodeObject(orDefault(out, "{}"))
	if payload == nil || !payload.Truthy("path") {
		detail := tail(collapseSpaces(orDefault(errOut, out)), 300)
		return nil, Fail("wt switch %s in %s failed (exit %d): %s", branch, repo, code, orDefault(detail, "no result"))
	}
	action := payload.Value("action")
	if !jsonvalue.Truthy(action) {
		action = "created"
		if existing {
			action = "existing"
		}
	}
	resultBranch := payload.Value("branch")
	if !jsonvalue.Truthy(resultBranch) {
		resultBranch = branch
	}
	baseOut := payload.Value("base_branch")
	if !jsonvalue.Truthy(baseOut) {
		baseOut = payload.Value("from_remote")
	}
	if !jsonvalue.Truthy(baseOut) {
		baseOut = nil
		if tracked {
			baseOut = "origin/" + branch
		}
	}
	result := jsonvalue.NewObject("path", payload.Value("path"), "action", action, "branch", resultBranch,
		"base", baseOut, "base_ignored", base != nil && *base != "" && existing, "upstream", UpstreamOf(repo, branch))
	if note != "" {
		result.Set("note", note)
	}
	return result, nil
}

// JobBackends are loomux-job's record directories, one per backend.
var JobBackends = []string{"rex", "herdr"}

// JobRows is every job of this machine as `loomux-job status --json` reports it, both backends, each row with its
// "backend"; a backend with no record is not asked. A LaneError when one cannot answer.
func JobRows() ([]*jsonvalue.Object, error) {
	var rows []*jsonvalue.Object
	for _, backend := range JobBackends {
		if len(shared.StateGlob(shared.StateDirs(stateHomeOf(), "loomux-job", backend), "*.json")) == 0 {
			continue
		}
		code, stdoutText, stderrText, err := jobStatus(backend)
		if err != nil {
			return nil, Fail("loomux-job status (%s) failed: %s", backend, errText(err))
		}
		var found []any
		ok := false
		if code == 0 {
			payload, err := jsonvalue.DecodeString(stdoutText)
			if err != nil {
				return nil, Fail("loomux-job status (%s) failed: %s", backend, errText(err))
			}
			object, isObject := payload.(*jsonvalue.Object)
			if !isObject {
				return nil, Fail("loomux-job status (%s) failed: '%s' object has no attribute 'get'", backend, jsonvalue.TypeName(payload))
			}
			found, ok = jsonvalue.List(object.Value("jobs"))
		}
		if !ok {
			detail := tail(collapseSpaces(orDefault(stderrText, stdoutText)), 200)
			return nil, Fail("loomux-job status (%s) failed (exit %d): %s", backend, code, orDefault(detail, "no answer"))
		}
		for _, item := range found {
			if row, ok := item.(*jsonvalue.Object); ok && row.Truthy("name") {
				rows = append(rows, merge(row, jsonvalue.NewObject("backend", backend)))
			}
		}
	}
	return rows, nil
}

// jobStatus is `loomux-job status --json` on backend, run in process: (exit status, stdout, stderr, why it could not run)
// (a seam: the Python test patches checkouts.subprocess.run).
var jobStatus = func(backend string) (int, string, string, error) {
	var out, errOut bytes.Buffer
	core := job.New(provider.New(backend, "loomux-job"), "", nil)
	core.Stdout, core.Stderr = &out, &errOut
	code := core.Main([]string{"status", "--json"})
	return code, out.String(), errOut.String(), nil
}

// stateHomeOf is ${XDG_STATE_HOME:-~/.local/state}.
func stateHomeOf() string {
	if state := os.Getenv("XDG_STATE_HOME"); state != "" {
		return state
	}
	return filepath.Join(userHome(), ".local/state")
}

// RunningJobs is JobRows that are not finished.
func RunningJobs() ([]*jsonvalue.Object, error) {
	rows, err := JobRows()
	if err != nil {
		return nil, err
	}
	var out []*jsonvalue.Object
	for _, row := range rows {
		if state, _ := row.Value("state").(string); !contains(jobFinal, state) {
			out = append(out, row)
		}
	}
	return out, nil
}

// ServiceIn is the loomux-service working in path here ("" for none): a record of either backend whose cwd lies in
// path, its state neither stopped, gone nor exited. A LaneError when a state cannot be told (fail closed).
func ServiceIn(path string) (string, error) {
	for _, backend := range JobBackends {
		core := entries.Service(backend)
		for _, name := range core.Store.Names() {
			data := core.Store.Read(name)
			if data == nil || !Within(data.Value("cwd"), path) {
				continue
			}
			state, _, err := serviceState(core, name, data)
			if err != nil {
				return "", Fail("loomux-service %s (%s) status failed: %s", name, backend, errText(err))
			}
			if state == "stopped" || strings.HasPrefix(state, "gone") || strings.HasPrefix(state, "exited") {
				continue
			}
			return fmt.Sprintf("loomux-service %s (%s, %s in %s; stop: LOOMUX_BACKEND=%s loomux-service stop %s)", name,
				backend, state, jsonvalue.Str(data.Value("cwd")), backend, name), nil
		}
	}
	return "", nil
}

// serviceState is a service record's state (service.Core.StateOf; a seam).
var serviceState = func(core *service.Core, name string, data service.Record) (string, bool, error) {
	return core.StateOf(name, data)
}

// Within is whether path, resolved, is tree (resolved) or lies inside it.
func Within(path any, tree string) bool {
	text, ok := path.(string)
	if !ok || text == "" {
		return false
	}
	_, inside := relativeTo(realpath(text), realpath(tree))
	return inside
}

// CwdTaken is who holds cwd here: another live lane recorded in it, else a running loomux-job in it; "" for nobody.
func CwdTaken(name, cwd string, down []string) (string, error) {
	same := func(recorded any) bool {
		text, ok := recorded.(string)
		return ok && (text == cwd || realpath(text) == realpath(cwd))
	}
	seed := map[string]map[string]bool{}
	for _, backend := range down {
		seed[backend] = nil
	}
	here := NewLocalPanes(seed)
	for _, row := range LaneRecords(".lane") {
		if row.Lane == name || row.Record.Truthy("machine") || !same(row.Record.Value("cwd")) {
			continue
		}
		backend := orDefault(RecordBackend(row.Record), "herdr")
		if pane, ok := row.Record.Value("pane_id").(string); ok && here.Live(backend)[pane] {
			return "lane " + row.Lane, nil
		}
	}
	return jobIn(cwd)
}

// jobIn is the running loomux-job here whose cwd is cwd or inside it ("" for none).
func jobIn(cwd string) (string, error) {
	jobs, err := RunningJobs()
	if err != nil {
		return "", err
	}
	for _, row := range jobs {
		if Within(row.Value("cwd"), cwd) {
			backend := jsonvalue.Str(row.Value("backend"))
			return fmt.Sprintf("loomux-job %s (%s, %s in %s; stop: LOOMUX_BACKEND=%s loomux-job stop %s)",
				jsonvalue.Str(row.Value("name")), backend, jsonvalue.Str(row.Value("state")), jsonvalue.Str(row.Value("cwd")),
				backend, jsonvalue.Str(row.Value("name"))), nil
		}
	}
	return "", nil
}
