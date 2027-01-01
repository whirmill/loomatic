package forgetask

// finish: the verified merge and what follows it here (the former Python's forge/finishing.py, removed by #307).

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// loomux-job's backends and its finished states (loomux's job FINAL): forge never imports loomux.
var (
	jobBackends = []string{"rex", "herdr"}
	jobFinal    = []string{"done", "failed", "stopped", "gone"}
)

const muxMissing = 127 // loomux-job's exit when a backend's tool is not installed

func (a *app) fastForward(repo *Repo, branch, path, mergedSHA string) (string, error) {
	if _, err := a.git(path, "fetch", repo.Remote, branch); err != nil {
		return "", err
	}
	upstream := "refs/remotes/" + repo.Remote + "/" + branch
	ancestor, err := a.run(path, false, "git", "merge-base", "--is-ancestor", "HEAD", upstream)
	if err != nil {
		return "", err
	}
	if ancestor.code != 0 {
		return "", stopf("local %s in %s has diverged from %s/%s; not forcing or rebasing", branch, path, repo.Remote,
			branch)
	}
	if _, err := a.git(path, "merge", "--ff-only", upstream); err != nil {
		return "", err
	}
	local, err := a.git(path, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	remote, err := a.remoteSHA(repo.Remote, branch, path)
	if err != nil {
		return "", err
	}
	if local != remote {
		return "", divergedTip(branch, local, repo.Remote, remote)
	}
	contains, err := a.run(path, false, "git", "merge-base", "--is-ancestor", mergedSHA, "HEAD")
	if err != nil {
		return "", err
	}
	if contains.code != 0 {
		return "", divergedTip(branch, local, repo.Remote, remote)
	}
	return local, nil
}

func divergedTip(branch, local, remote, remoteSHA string) error {
	if remoteSHA == "" {
		remoteSHA = "missing"
	}
	return stopf("%s at %s does not equal %s/%s (%s) or lacks the merge", branch, cut(local, 12), remote, branch,
		cut(remoteSHA, 12))
}

// realpath is os.path.realpath: symlinks resolved where the path exists, the rest kept.
func realpath(path string) string {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	if resolved, err := filepath.EvalSymlinks(absolute); err == nil {
		return resolved
	}
	parent := filepath.Dir(absolute)
	if parent == absolute {
		return absolute
	}
	return filepath.Join(realpath(parent), filepath.Base(absolute))
}

// isRelativeTo is PurePath.is_relative_to.
func isRelativeTo(path, base string) bool {
	return path == base || strings.HasPrefix(path, strings.TrimSuffix(base, "/")+"/")
}

// jobHolding is a running loomux-job, of any owner, whose resolved cwd is path or lies inside it: its description, else
// "". It asks `loomux-job status --json` on each backend when loomux-job is installed (its former name mux-job, #310,
// is not asked); a Stop when one cannot answer, since a worktree in use must not be removed.
func (a *app) jobHolding(path string) (string, error) {
	tool := which("loomux-job", a.environ)
	if tool == "" {
		return "", nil
	}
	name := filepath.Base(tool)
	tree := realpath(path)
	for _, backend := range jobBackends {
		code, stdout, stderr, err := a.jobStatus(tool, backend)
		if err != nil {
			return "", stopf("cannot tell whether a %[1]s uses %[2]s (%[1]s status, %[3]s: %[4]s); the worktree was kept: "+
				"rerun finish once %[1]s status answers", name, path, backend, err)
		}
		if code == muxMissing {
			continue
		}
		var rows []any
		valid := false
		if code == 0 {
			if data, decodeErr := jsonvalue.Decode([]byte(stdout)); decodeErr == nil {
				if document, ok := data.(object); ok {
					rows, valid = get(document, "jobs").([]any)
				}
			}
		}
		for _, row := range rows {
			if _, ok := row.(object); !ok {
				valid = false
			}
		}
		if !valid {
			detail := stderr
			if detail == "" {
				detail = stdout
			}
			detail = cutLast(squash(detail), 200)
			if detail == "" {
				detail = fmt.Sprintf("exit %d", code)
			}
			return "", stopf("cannot tell whether a %[1]s uses %[2]s (%[1]s status, %[3]s: %[4]s); the worktree was kept: "+
				"rerun finish once %[1]s status answers", name, path, backend, detail)
		}
		for _, row := range rows {
			cwd, isText := get(row, "cwd").(string)
			state := get(row, "state")
			if final, ok := state.(string); ok && slices.Contains(jobFinal, final) || !isText || cwd == "" {
				continue
			}
			if isRelativeTo(realpath(cwd), tree) {
				job := str(get(row, "name"))
				return fmt.Sprintf("%s %s (%s, %s in %s; stop it with %s=%s %s stop %s, or wait for it)", name, job,
					backend, str(state), cwd, "LOOMUX_BACKEND", backend, name, job), nil
			}
		}
	}
	return "", nil
}

// jobStatus runs `loomux-job status --json` on one backend (LOOMUX_BACKEND), bounded.
func (a *app) jobStatus(tool, backend string) (int, string, string, error) {
	ctx, cancel := context.WithTimeout(a.ctx, seconds(a.jobStatusSeconds))
	defer cancel()
	environ := withEnv(a.environ, "LOOMUX_BACKEND", backend)
	command, err := a.prepare(ctx, "", environ, []string{tool, "status", "--json"})
	if err != nil {
		return 0, "", "", errors.New(pyOSError(err))
	}
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	command.WaitDelay = time.Second
	runErr := command.Run()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return 0, "", "", fmt.Errorf("Command '%s' timed out after %s seconds", repr([]any{tool, "status", "--json"}),
			str(a.jobStatusSeconds))
	}
	if command.ProcessState == nil {
		return 0, "", "", errors.New(pyOSError(runErr))
	}
	return exitCode(command.ProcessState), translateNewlines(stdout.String()), translateNewlines(stderr.String()), nil
}

func (a *app) removeWorktree(repo *Repo, branch, head, path, defaultPath string, deleteBranches bool) ([]string, error) {
	var lines []string
	if path != "" {
		if err := a.requireClean(path, "feature"); err != nil {
			return nil, err
		}
		holder, err := a.jobHolding(path)
		if err != nil {
			return nil, err
		}
		if holder != "" {
			return nil, stopf("the worktree %s is in use by %s; it was kept: rerun finish once the job ended", path, holder)
		}
		envLines, err := a.envGuard(path)
		if err != nil {
			return nil, err
		}
		lines = append(lines, envLines...)
		argv := []string{"wt", "-C", defaultPath, "remove", "--foreground"}
		if !deleteBranches {
			argv = append(argv, "--no-delete-branch")
		}
		if _, err := a.run("", true, append(argv, branch)...); err != nil {
			return nil, err
		}
		trees, err := a.worktrees(defaultPath)
		if err != nil {
			return nil, err
		}
		if _, listed := trees[branch]; listed {
			return nil, stopf("the worktree %s is still listed after wt remove", path)
		}
		lines = append(lines, fmt.Sprintf("Worktree %s removed; you may need to cd %s", path, defaultPath))
	} else {
		lines = append(lines, "Worktree none for the branch")
	}
	if !deleteBranches {
		return append(lines, fmt.Sprintf("Branch   %s kept, local and remote", branch)), nil
	}
	hasLocal := func() (bool, error) {
		out, err := a.run(defaultPath, false, "git", "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
		return err == nil && out.code == 0, err
	}
	if path == "" {
		local, err := hasLocal()
		if err != nil {
			return nil, err
		}
		if local {
			if _, err := a.run(defaultPath, false, "git", "branch", "-d", branch); err != nil {
				return nil, err
			}
		}
	}
	localKept, err := hasLocal()
	if err != nil {
		return nil, err
	}
	// One push that deletes the remote branch only while it is still at --head (the lease); a push landing on it in
	// the meantime keeps it. The lease guards this deletion alone; nothing is forced.
	ref := "refs/heads/" + branch
	// Deliberate: only with --delete-branches, after the merge is verified, leased to --head.
	// nosemgrep: irreversible-git-in-code-go
	pushed, err := a.run(defaultPath, false, "git", "push", "--force-with-lease="+ref+":"+head, repo.Remote, ":"+ref)
	if err != nil {
		return nil, err
	}
	remote, err := a.remoteSHAHook(repo.Remote, branch, defaultPath)
	if err != nil {
		return nil, err
	}
	if remote == head {
		detail := pushed.stderr
		if detail == "" {
			detail = pushed.stdout
		}
		return nil, stopf("deleting %s/%s at --head failed:\n%s", repo.Remote, branch, pyStrip(detail))
	}
	local := "deleted"
	if localKept {
		local = "kept (not merged)"
	}
	remoteState := "kept (moved past --head)"
	if remote == "" {
		remoteState = "deleted or absent"
	}
	return append(lines, fmt.Sprintf("Branch   local %s; remote %s", local, remoteState)), nil
}

// remoteSHAHook is remoteSHA, through the test seam that replays a stale read.
func (a *app) remoteSHAHook(remote, branch, cwd string) (string, error) {
	if a.remoteSHASeam != nil {
		return a.remoteSHASeam(remote, branch, cwd)
	}
	return a.remoteSHA(remote, branch, cwd)
}

// afterDevelopMerge: after a merge into the develop branch no issue is closed, no machine fast-forwarded and no
// post_merge run (main has not changed); only this machine's develop is brought to the merge, and the PR's issues get
// the `integrated` Status.
func (a *app) afterDevelopMerge(repo *Repo, pr any, develop, defaultBranch, path, defaultPath, mergedSHA string) ([]string, error) {
	var where string
	if path != "" {
		local, err := a.fastForward(repo, develop, path, mergedSHA)
		if err != nil {
			return nil, err
		}
		where = fmt.Sprintf("%s == %s/%s == %s in %s", develop, repo.Remote, develop, cut(local, 12), path)
	} else {
		if _, err := a.git(defaultPath, "fetch", repo.Remote,
			"+refs/heads/"+develop+":refs/remotes/"+repo.Remote+"/"+develop); err != nil {
			return nil, err
		}
		tip, err := a.git(defaultPath, "rev-parse", repo.Remote+"/"+develop)
		if err != nil {
			return nil, err
		}
		where = fmt.Sprintf("%s/%s fetched at %s", repo.Remote, develop, cut(tip, 12))
	}
	lines := append([]string{"Develop  " + where}, a.integratedIssues(repo, pr)...)
	return append(lines,
		fmt.Sprintf("Issue    none closed, no machine fast-forwarded and no post_merge run: %s has not changed", defaultBranch),
		fmt.Sprintf("Promote  the change reaches %s with the stage's promotion PR (%s -> %s)", defaultBranch, develop,
			defaultBranch)), nil
}

// afterPromotion brings the develop branch up to the promotion merge, so the next promotion's head contains the default
// branch's tip (expectedJobsVerdict refuses it otherwise, #672): a push of the merge commit, tried only when it is a
// fast-forward of the fetched develop and leased to that tip, so a develop moved or deleted since is refused; then a
// fast-forward of the worktree on develop, when clean. Anything else is left as it is with the manual step. The merge
// stands, so a failure is reported in the line, never returned.
func (a *app) afterPromotion(repo *Repo, develop, defaultBranch, defaultPath, mergedSHA string) string {
	upstream := repo.Remote + "/" + develop
	path := ""
	trees, treesErr := a.worktrees(defaultPath) // read again: the merge and its checks took a while
	if treesErr == nil {
		path = trees[develop]
	}
	reason := func(err error) string { return cut(squash(err.Error()), 300) }
	left := func(why string) string {
		where := path
		if where == "" {
			where = "a worktree on " + develop
		}
		return fmt.Sprintf("Develop  left as it is: %s; by hand, in %s: `git fetch %s`, `git merge --ff-only %s`, "+
			"`git merge %s/%s`, `git push %s %s`", why, where, repo.Remote, upstream, repo.Remote, defaultBranch,
			repo.Remote, develop)
	}
	// Asked first: a push would create a develop branch that is missing on the remote.
	tip, err := a.remoteSHA(repo.Remote, develop, defaultPath)
	if err != nil {
		return left(reason(err))
	}
	if tip == "" {
		return left(fmt.Sprintf("%s has no %s branch (see Branch)", repo.Remote, develop))
	}
	tracking := "refs/remotes/" + upstream
	if _, err := a.git(defaultPath, "fetch", repo.Remote, "+refs/heads/"+develop+":"+tracking); err != nil {
		return left(reason(err))
	}
	if tip, err = a.git(defaultPath, "rev-parse", tracking); err != nil {
		return left(reason(err))
	}
	contained, err := a.run(defaultPath, false, "git", "merge-base", "--is-ancestor", mergedSHA, tip)
	if err != nil {
		return left(reason(err))
	}
	how := "it already contained the promotion merge"
	if contained.code != 0 {
		forward, err := a.run(defaultPath, false, "git", "merge-base", "--is-ancestor", tip, mergedSHA)
		if err != nil {
			return left(reason(err))
		}
		if forward.code != 0 {
			return left(fmt.Sprintf("%s at %s does not fast-forward to the promotion merge %s", upstream, cut(tip, 12),
				cut(mergedSHA, 12)))
		}
		// The lease makes the push conditional on the tip just proved an ancestor of the merge: a plain push would
		// recreate a develop deleted since the fetch. It can rewrite nothing, the merge contains the only tip it accepts.
		ref := "refs/heads/" + develop
		// nosemgrep: irreversible-git-in-code-go
		pushed, err := a.run(defaultPath, false, "git", "push", "--force-with-lease="+ref+":"+tip, repo.Remote,
			mergedSHA+":"+ref)
		if err != nil {
			return left(reason(err))
		}
		if pushed.code != 0 {
			why := fmt.Sprintf("the push to %s was refused (%s)", upstream, cut(squash(pushed.stderr), 300))
			if now, err := a.remoteSHA(repo.Remote, develop, defaultPath); err == nil && now == "" {
				why += fmt.Sprintf("; %s has no %s branch now (see Branch)", repo.Remote, develop)
			}
			return left(why)
		}
		tip, how = mergedSHA, "fast-forwarded to the promotion merge"
	}
	remote := fmt.Sprintf("%s == %s", upstream, cut(tip, 12))
	// The manual step when the worktree on develop is not known.
	find := fmt.Sprintf("then, by hand, in the worktree that has %s checked out (`git worktree list`), when clean: "+
		"`git merge --ff-only %s`", develop, upstream)
	if treesErr != nil {
		return fmt.Sprintf("Develop  %s (%s); its worktree was not looked for (%s): %s", remote, how, reason(treesErr), find)
	}
	if path == "" {
		return fmt.Sprintf("Develop  %s (%s); no worktree has %s checked out", remote, how, develop)
	}
	why, switched := a.forwardWorktree(path, develop, upstream, tip)
	if switched {
		return fmt.Sprintf("Develop  %s (%s); the worktree %s was left as it is (%s): %s", remote, how, path, why, find)
	}
	if why != "" {
		return fmt.Sprintf("Develop  %s (%s); the worktree %s was left as it is (%s): then, by hand, `git -C %s merge "+
			"--ff-only %s`", remote, how, path, why, path, upstream)
	}
	return fmt.Sprintf("Develop  %s == %s in %s (%s)", develop, remote, path, how)
}

// forwardWorktree fast-forwards the clean worktree at path, on develop, to tip, upstream's commit: why it did not, else
// "". switched: the worktree left develop since it was listed, so what it has checked out now is not to be moved.
func (a *app) forwardWorktree(path, develop, upstream, tip string) (why string, switched bool) {
	reason := func(err error) string { return cut(squash(err.Error()), 300) }
	// The slow read first: the branch is checked as close to the merge as it can be.
	dirty, err := a.git(path, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return reason(err), false
	}
	branch, err := a.run(path, false, "git", "symbolic-ref", "-q", "HEAD") // exit 1: detached
	if err != nil {
		return reason(err), false
	}
	if pyStrip(branch.stdout) != "refs/heads/"+develop {
		return "it no longer has " + develop + " checked out", true
	}
	head, err := a.git(path, "rev-parse", "HEAD")
	if err != nil {
		return reason(err), false
	}
	if head == tip {
		return "", false
	}
	if dirty != "" {
		return "not clean", false
	}
	behind, err := a.run(path, false, "git", "merge-base", "--is-ancestor", head, tip)
	if err != nil {
		return reason(err), false
	}
	if behind.code != 0 {
		return "it has commits " + upstream + " lacks", false
	}
	if _, err := a.git(path, "merge", "--ff-only", tip); err != nil {
		return reason(err), false
	}
	return "", false
}

// integratedIssues moves each open issue the PR closes or refers to into the `integrated` Status, one line each;
// nothing without that step or a linked Project. The merge stands, so a failure is reported in its line, never
// returned.
func (a *app) integratedIssues(repo *Repo, pr any) []string {
	status, ok := repo.Status.get("integrated")
	if !ok {
		return nil
	}
	numbers := integratedNumbers(repo, pr)
	if len(numbers) == 0 {
		return nil
	}
	project, projectErr := a.linkedProject(repo)
	if projectErr == nil && project == nil {
		return nil
	}
	var lines []string
	for _, number := range numbers {
		moved, err := "", projectErr
		if err == nil {
			moved, err = a.integrate(repo, project, number, status)
		}
		if err != nil {
			moved = fmt.Sprintf("Status %s not set: %s", repr(status), cut(squash(err.Error()), 300))
		}
		lines = append(lines, fmt.Sprintf("Issue    #%d %s", number, moved))
	}
	return lines
}

// integrate sets one issue's Status. An issue that is not open keeps its own: a rerun after the promotion must not
// move a Done issue back.
func (a *app) integrate(repo *Repo, project any, number int, status string) (string, error) {
	issue, err := a.viewIssue(repo, number)
	if err != nil {
		return "", err
	}
	if !pyEq(item(issue, "state"), "OPEN") {
		return "not open; Status left as it is", nil
	}
	return a.setStatus(project, str(item(issue, "id")), status)
}

func (a *app) finish(repo *Repo, args *Args) ([]string, error) {
	settings, err := a.ghJSON("repo", "view", repo.Slug, "--json",
		"defaultBranchRef,deleteBranchOnMerge,mergeCommitAllowed,squashMergeAllowed,rebaseMergeAllowed")
	if err != nil {
		return nil, err
	}
	defaultBranch := itemStr(item(settings, "defaultBranchRef"), "name")
	pr, err := a.viewPR(repo, args.PR)
	if err != nil {
		return nil, err
	}
	branch := itemStr(pr, "headRefName")
	headOID := itemStr(pr, "headRefOid")
	if utf8Len(args.Head) >= 7 && strings.HasPrefix(headOID, strings.ToLower(args.Head)) {
		args.Head = headOID
	}
	if headOID != args.Head {
		return nil, stopf("PR head is %s, not the reviewed --head %s; verify again", cut(headOID, 12), cut(args.Head, 12))
	}
	state := itemStr(pr, "state")
	if state == "CLOSED" {
		return nil, stopf("PR #%d is closed without merge", args.PR)
	}
	base := itemStr(pr, "baseRefName")
	if args.ConfigFromHead {
		// A PR merged into the default branch put its config there; one merged into develop did not, so its head is
		// read again on a resume.
		if state == "MERGED" && base == defaultBranch {
			repo.Source += " (--config-from-head unused: the PR is merged, the default branch holds its config)"
		} else if repo, err = a.headConfig(repo, pr, args.Head, args.Repo); err != nil {
			return nil, err
		}
		a.announce(repo)
	}
	// A PR into the configured develop branch merges there only: main gets it with the stage's promotion PR.
	develop := ""
	if repo.Develop != "" && base == repo.Develop {
		develop = repo.Develop
	}
	if base != defaultBranch && develop == "" {
		also := ""
		if repo.Develop != "" {
			also = " or the develop branch " + repo.Develop
		}
		return nil, stopf("PR #%d targets %s, not the default branch %s%s; ask the user", args.PR, base, defaultBranch, also)
	}
	// The promotion PR (develop -> default branch): the long-lived develop branch and its worktree outlive it.
	promotion := repo.Develop != "" && branch == repo.Develop && develop == ""
	if promotion && args.DeleteBranches {
		return nil, stopf("PR #%d is the promotion PR of the long-lived %s branch, which is never deleted; rerun without "+
			"--delete-branches", args.PR, branch)
	}
	trees, err := a.worktrees("")
	if err != nil {
		return nil, err
	}
	defaultPath := trees[defaultBranch]
	if defaultPath == "" {
		return nil, stopf("no worktree has %s checked out", defaultBranch)
	}
	if err := a.requireClean(defaultPath, "default"); err != nil {
		return nil, err
	}
	developPath := ""
	if develop != "" {
		developPath = trees[develop]
	}
	if developPath != "" {
		if err := a.requireClean(developPath, "develop"); err != nil {
			return nil, err
		}
	}
	featurePath := trees[branch]
	if featurePath != "" {
		what := "feature"
		if promotion {
			what = "develop"
		}
		if err := a.requireClean(featurePath, what); err != nil {
			return nil, err
		}
	}
	// The .env guard before anything is merged: the removal at the end would stop on the same files.
	a.archiveEnv, a.discardEnv = args.ArchiveEnv, args.DiscardEnv
	if !promotion {
		if err := a.envPreflight(featurePath, args); err != nil {
			return nil, err
		}
	}
	localOut, err := a.run("", false, "git", "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	if err != nil {
		return nil, err
	}
	if local := pyStrip(localOut.stdout); local != "" && local != args.Head && state != "MERGED" {
		return nil, stopf("local %s is at %s, not --head; unpushed or diverged work", branch, cut(local, 12))
	}
	lines := []string{"PR       " + str(item(pr, "url"))}
	var merged string
	if state == "MERGED" {
		merged = str(items(pr, "mergeCommit", "oid")) + " (already merged)"
		lines = append(lines, "Checks   not re-read (already merged)")
	} else {
		deletes := truthy(item(settings, "deleteBranchOnMerge"))
		if deletes && promotion {
			return nil, stopf("%s deletes head branches on merge, so merging this promotion PR would delete the "+
				"long-lived %s branch; ask the user to turn that setting off (this script never changes repository "+
				"settings)", repo.Slug, branch)
		}
		if deletes && !args.DeleteBranches {
			return nil, stopf("%s deletes head branches on merge and --delete-branches was not given; ask the user "+
				"(this script never changes repository settings)", repo.Slug)
		}
		if decision := item(pr, "reviewDecision"); pyEq(decision, "CHANGES_REQUESTED") || pyEq(decision, "REVIEW_REQUIRED") {
			return nil, stopf("review decision is %s", str(decision))
		}
		if pyEq(item(pr, "mergeable"), "CONFLICTING") {
			return nil, stopf("the PR conflicts with its base")
		}
		if promotion || repo.Develop == "" {
			// Into the default branch (with a develop policy only the promotion PR reaches it), before anything changes:
			// the Project must be in step with the issues first (#520).
			audited, err := a.finishAudit(repo, pr)
			if err != nil {
				return nil, err
			}
			lines = append(lines, audited)
		}
		if truthy(item(pr, "isDraft")) {
			if _, err := a.run("", true, "gh", "pr", "ready", strconv.Itoa(args.PR), "-R", repo.Slug); err != nil {
				return nil, err
			}
			lines = append(lines, "Ready    marked ready for review")
		}
		verdict, err := a.checksVerdict(repo, args.PR, args.AllowNoChecks, develop != "")
		if err != nil {
			return nil, err
		}
		lines = append(lines, "Checks   "+verdict)
		if len(repo.ExpectedJobs) > 0 && develop == "" {
			// Opt-in: the path-filtered jobs the PR's changes call for passed on the head (none run into develop).
			jobs, err := a.expectedJobsVerdict(repo, pr, args.Head)
			if err != nil {
				return nil, err
			}
			lines = append(lines, jobs...)
		}
		if merged, err = a.merge(repo, pr, settings, args.Head, develop == ""); err != nil {
			return nil, err
		}
	}
	lines = append(lines, "Merged   "+merged)
	mergedSHA := pyFields(merged)[0]
	if develop != "" {
		after, err := a.afterDevelopMerge(repo, pr, develop, defaultBranch, developPath, defaultPath, mergedSHA)
		if err != nil {
			return nil, err
		}
		removed, err := a.removeWorktree(repo, branch, args.Head, featurePath, defaultPath, args.DeleteBranches)
		if err != nil {
			return nil, err
		}
		return append(append(lines, after...), removed...), nil
	}
	closed, err := a.closeIssues(repo, pr, merged)
	if err != nil {
		return nil, err
	}
	lines = append(lines, closed...)
	localDefault, err := a.fastForward(repo, defaultBranch, defaultPath, mergedSHA)
	if err != nil {
		return nil, err
	}
	lines = append(lines, fmt.Sprintf("Default  %s == %s/%s == %s in %s", defaultBranch, repo.Remote, defaultBranch,
		cut(localDefault, 12), defaultPath))
	if promotion {
		// Before the post-merge loop, which takes minutes a feature PR could land in develop in.
		lines = append(lines, a.afterPromotion(repo, branch, defaultBranch, defaultPath, mergedSHA))
	}
	var here chan string
	if repo.PostMerge != nil {
		here = make(chan string, 1)
		go func() { here <- a.postMergeHere(repo, defaultPath, localDefault) }()
	}
	machineLines, synced, syncErr := a.syncMachines(repo, defaultPath, localDefault)
	if here != nil {
		hereLine := <-here
		if syncErr != nil {
			return nil, syncErr
		}
		machineLines = append(machineLines, hereLine)
		ran := strings.TrimPrefix(hereLine, "PostMerge here: ")
		entry := Synced{Name: "here", Checkouts: []string{defaultPath}}
		if strings.HasPrefix(ran, "skipped (") {
			entry = Synced{Name: "here", Skipped: skipReason(ran)}
		}
		synced = append([]Synced{entry}, synced...)
	}
	if syncErr != nil {
		return nil, syncErr
	}
	lines = append(lines, machineLines...)
	// Opt-in, after the post-merge loop: the explicit install command when the merge touched a package list.
	lines = append(lines, a.packageNotice(repo.Packages, defaultPath, mergedSHA, synced)...)
	if promotion {
		// Reported as observed, not assumed: a promotion merged elsewhere (a resume) may have lost the remote branch
		// to GitHub's head-branch deletion.
		remoteOut, err := a.run(defaultPath, false, "git", "ls-remote", repo.Remote, "refs/heads/"+branch)
		if err != nil {
			return nil, err
		}
		localOut, err := a.run(defaultPath, false, "git", "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
		if err != nil {
			return nil, err
		}
		remoteTip := len(pyFields(remoteOut.stdout)) > 0
		hasLocal := pyStrip(localOut.stdout) != ""
		var where []string
		if hasLocal {
			where = append(where, "local")
		}
		if remoteTip {
			where = append(where, "remote")
		}
		branchLine := ""
		if len(where) > 0 {
			branchLine = fmt.Sprintf("Branch   %s kept, %s", branch, strings.Join(where, " and "))
		}
		if !remoteTip {
			locally := ""
			if hasLocal {
				locally = " (kept locally)"
			}
			branchLine = fmt.Sprintf("Branch   %s MISSING on %s%s: restore it with `git push %s %s:refs/heads/%s` and "+
				"check that the repository does not delete head branches on merge", branch, repo.Remote, locally,
				repo.Remote, args.Head, branch)
		}
		kept := featurePath
		if kept == "" {
			kept = "none"
		}
		return append(lines, fmt.Sprintf("Worktree %s kept: %s is the long-lived develop branch", kept, branch),
			branchLine), nil
	}
	removed, err := a.removeWorktree(repo, branch, args.Head, featurePath, defaultPath, args.DeleteBranches)
	if err != nil {
		return nil, err
	}
	return append(lines, removed...), nil
}

func utf8Len(text string) int { return len([]rune(text)) }
