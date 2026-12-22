package lane

// `lane cleanup <lane>` (#407): remove the worktree a closed lane left on another machine (its left-behind record),
// only when nothing would be lost. Its machine checks (a forwarded `cleanup`): the worktree is clean (no uncommitted
// change, no untracked file), no lane, start, loomux-job or loomux-service works in it, and its development .env files
// do not diverge from the primary checkout's (else --archive-env or --discard-env, as `forge-task finish` does). This
// machine checks that every commit of its branch is here (on a branch or an origin/* ref of this clone) or on origin
// there. Then its machine checks everything again, under its start admission lock, with the branch pinned to the
// commit this machine judged, and removes the worktree with Worktrunk (`wt remove --no-delete-branch --no-hooks`): the
// branch is never deleted. The record goes only after the removal succeeded.

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/whirmill/loomatic/internal/envfiles"
	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// CleanupArgs are `lane cleanup`'s arguments.
type CleanupArgs struct {
	Lane, Branch, Repo, Machine, Path string
	RepoGiven, ArchiveEnv, DiscardEnv bool
}

// cleanupRemoveS bounds the worktree's removal there (wt remove in the foreground).
const cleanupRemoveS = 180.0

// Cleanup is `lane cleanup` on the coordinator's machine.
func Cleanup(args CleanupArgs) (int, error) {
	lane := args.Lane
	if !LaneName.MatchString(lane) {
		return 0, Fail("%s is not a lane name", jsonvalue.Quote(lane))
	}
	if args.ArchiveEnv && args.DiscardEnv {
		return 0, argError("--archive-env and --discard-env exclude each other")
	}
	where := orDefault(args.Repo, ".")
	code, out, errOut, err := gitHere(where, "rev-parse", "--show-toplevel")
	var notRepo error
	repo, ours := "", ""
	if err != nil || code != 0 {
		notRepo = Fail("%s is no Git checkout here (%s): run it in this machine's clone of the lane's repository, or "+
			"pass --repo PATH; nothing removed", where, runFailure(errOut, code, err))
	} else {
		repo = strings.TrimSpace(out)
		ours = shared.NormalizeRemote(GitOrigin(repo))
	}
	if pointer := Pointer(lane); pointer != nil {
		return 0, Fail("%s runs on %s: close it first (%s close %s keeps its worktree and branch there and records "+
			"them), then clean up; nothing removed", lane, jsonvalue.Str(pointer.Value("machine")), Tool, lane)
	}
	file, err := pickLeftBehind(recordPick{lane: lane, branch: args.Branch, machine: args.Machine, path: args.Path,
		ours: ours, nothing: "nothing removed", here: "it left no worktree on another machine"})
	if err != nil {
		return 0, err
	}
	if notRepo != nil {
		return 0, notRepo
	}
	record := file.record
	branch, path, machine := record.Str("branch"), record.Str("path"), jsonvalue.Str(record.Value("machine"))
	if !BranchName.MatchString(branch) || strings.Contains(branch, "..") || !cleanPath(path) {
		return 0, Fail("the record of %s names branch %s in %s, which this does not accept; nothing removed", lane,
			jsonvalue.Quote(branch), jsonvalue.Quote(path))
	}
	if theirs := record.Str("origin"); theirs != "" && ours != theirs {
		return 0, cleanupOriginRefusal(lane, machine, theirs, repo, ours)
	}
	target := Target{machine, record.Str("backend"), record.Str("target"), false}
	spec := jsonvalue.NewObject("path", path, "branch", branch, "remove", false, "archive_env", args.ArchiveEnv,
		"discard_env", args.DiscardEnv)
	info, code, err := cleanupCall(target, lane, spec)
	if err != nil || code != 0 {
		return code, err
	}
	commit := info.Str("commit")
	if !commitID.MatchString(commit) {
		return 0, Fail("%s named no commit of %s; nothing removed", machine, branch)
	}
	theirs := info.Str("origin")
	if theirs != "" && ours != theirs {
		return 0, cleanupOriginRefusal(lane, machine, theirs, repo, ours)
	}
	if theirs == "" && !args.RepoGiven {
		return 0, Fail("the repository of %s on %s has no network origin, so this machine cannot tell its clone: name "+
			"it with --repo PATH; nothing removed", lane, machine)
	}
	holder := containedHere(repo, commit)
	if holder == "" && !info.Truthy("on_origin") {
		return 0, Fail("%s on %s is at %s, and neither a branch or origin/* ref of %s here nor origin there (as %s "+
			"knows it) has that commit: %s fetch %s brings it here first; nothing removed", branch, machine,
			cut(commit, 12), repo, machine, Tool, lane)
	}
	spec.Set("remove", true).Set("commit", commit)
	info, code, err = cleanupCall(target, lane, spec)
	if err != nil || code != 0 {
		return code, err
	}
	if !info.Truthy("removed") || info.Str("commit") != commit {
		return 0, Fail("%s did not confirm the removal of %s; its record is kept here", machine, path)
	}
	for _, line := range textList(info.Value("env")) {
		fmt.Fprintf(stdout, "%s: %s\n", lane, line)
	}
	where = "origin there"
	if holder != "" {
		where = holder + " in " + repo
	}
	kept := dropLeftBehind(file)
	fmt.Fprintf(stdout, "%s: removed the worktree %s on %s; branch %s kept there at %s (its commits are in %s); %s\n",
		lane, path, machine, branch, cut(commit, 12), where, kept)
	return 0, nil
}

// runFailure is why a command failed: its stderr's tail, else its error, else its exit code (an error is never
// assumed when it ran and exited non-zero).
func runFailure(errOut string, code int, err error) string {
	if text := tail(collapseSpaces(errOut), 300); text != "" {
		return text
	}
	if err != nil {
		return errText(err)
	}
	return fmt.Sprintf("exit %d", code)
}

// cleanupHere is how a forwarded cleanup names this machine: as its coordinator does.
func cleanupHere() string {
	if Forwarded != nil {
		return orDefault(Forwarded.Caller.Str("target"), ThisMachine())
	}
	return ThisMachine()
}

// cleanupOriginRefusal is a cleanup judged from a clone of another repository.
func cleanupOriginRefusal(lane, machine, theirs, repo, ours string) error {
	return Fail("%s's repository on %s has origin %s, %s here has %s: run it in this machine's clone of %s, or pass "+
		"--repo PATH; nothing removed", lane, machine, theirs, repo, orDefault(ours, "no network origin"), theirs)
}

// cleanupCall forwards one cleanup step to target: its answer's cleanup object, or the exit code its machine's
// refusal ended with (its reason on stderr, from there).
func cleanupCall(target Target, lane string, spec *jsonvalue.Object) (*jsonvalue.Object, int, error) {
	command := NewCommand("cleanup", lane)
	command.Payload = spec
	answer, err := Call(target, command, CallOptions{Timeout: ShortS() + cleanupRemoveS, Relay: true})
	if err != nil {
		return nil, 0, err
	}
	if err := olderTarget(target, answer, "cleanup"); err != nil {
		return nil, 0, err
	}
	if refused := answer.Refused(); refused != "" {
		return nil, 0, Fail("%s refused the cleanup: %s; nothing removed", target.Label,
			answer.Trailer.Str("message"))
	}
	if answer.Code != 0 {
		return nil, answer.Code, nil
	}
	info, ok := answer.Trailer.Value("cleanup").(*jsonvalue.Object)
	if !ok {
		return nil, 0, Fail("%s sent no cleanup answer; nothing removed", target.Label)
	}
	return info, 0, nil
}

// containedHere is the branch or origin/* ref of repo that contains commit ("" for none, or a commit not here).
func containedHere(repo, commit string) string {
	if code, _, _, err := gitHere(repo, "cat-file", "-e", commit+"^{commit}"); err != nil || code != 0 {
		return ""
	}
	code, out, _, err := gitHere(repo, "for-each-ref", "--count=1", "--contains", commit, "--format=%(refname:short)",
		"refs/heads/", "refs/remotes/origin/")
	if err != nil || code != 0 {
		return ""
	}
	return strings.TrimSpace(out)
}

// dropLeftBehind removes the record file once its worktree is gone (#407), unless it changed meanwhile: what the
// line says of it.
func dropLeftBehind(file *leftBehindFile) string {
	said := "its record here dropped"
	RecordsLocked(nil, true, func() error {
		now := readJSON(file.path)
		if now == nil || jsonvalue.Dump(now) != jsonvalue.Dump(file.record) {
			said = "its record here changed meanwhile and is kept (" + Tool + " prune lists it)"
			return nil
		}
		if err := os.Remove(file.path); err != nil {
			said = "its record here could not be removed (" + osErrorText(err) + ")"
		}
		return nil
	})
	return said
}

// CleanupThere is a forwarded `cleanup` on the lane's machine: it checks the worktree and its branch and names the
// commit; with remove (and the commit the coordinator judged), it checks again under this machine's start admission
// lock and removes the worktree, keeping its branch.
func CleanupThere(lane string) (int, error) {
	spec := Forwarded.Payload
	if spec == nil {
		return 0, Fail("the forwarded cleanup names no worktree; nothing removed")
	}
	path, branch := spec.Str("path"), spec.Str("branch")
	if !BranchName.MatchString(branch) || strings.Contains(branch, "..") || !cleanPath(path) {
		return 0, Fail("the forwarded cleanup names branch %s in %s, which this does not accept; nothing removed",
			jsonvalue.Quote(branch), jsonvalue.Quote(path))
	}
	remove, archive, discard := spec.Value("remove") == true, spec.Value("archive_env") == true,
		spec.Value("discard_env") == true
	expected := spec.Str("commit")
	if archive && discard {
		return 0, Fail("the forwarded cleanup asks to archive and discard the .env files at once; nothing removed")
	}
	if remove && !commitID.MatchString(expected) {
		return 0, Fail("the forwarded cleanup names no valid commit to remove at; nothing removed")
	}
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		return 0, Fail("%s is no directory on %s (removed by hand?): nothing to clean up; the record is kept", path,
			cleanupHere())
	}
	return 0, AdmissionLocked("", func() error {
		checked, err := cleanupChecks(lane, path, branch)
		if err != nil {
			return err
		}
		if remove && checked.commit != expected {
			return Fail("%s on %s moved to %s since it was checked at %s: run %s cleanup %s again; nothing removed",
				branch, cleanupHere(), cut(checked.commit, 12), cut(expected, 12), Tool, lane)
		}
		lines, unlock, err := cleanupEnv(path, remove, archive, discard)
		if err != nil {
			return err
		}
		defer unlock()
		answer := jsonvalue.NewObject("path", path, "branch", branch, "commit", checked.commit, "origin",
			strOrNone(shared.NormalizeRemote(GitOrigin(path))), "on_origin", onOrigin(path, checked.commit))
		if remove {
			if err := removeWorktree(checked.primary, path, branch, checked.commit); err != nil {
				return err
			}
			answer.Set("removed", true).Set("env", stringsAny(lines))
		}
		ForwardResult.Set("cleanup", answer)
		return nil
	})
}

// cleanupChecked is what the checks of a worktree found: its branch's commit and its primary checkout.
type cleanupChecked struct{ commit, primary string }

// cleanupChecks refuses a worktree whose removal would lose something or disturb someone: not the root of a linked
// worktree with branch checked out, uncommitted or untracked changes, a start of that branch or in it in flight, a
// lane, loomux-job or loomux-service in it (one whose state cannot be told refuses too).
func cleanupChecks(lane, path, branch string) (*cleanupChecked, error) {
	here := cleanupHere()
	code, out, errOut, err := runText([]string{"git", "-C", path, "rev-parse", "--show-toplevel"}, 30*time.Second, nil)
	if err != nil || code != 0 {
		return nil, Fail("%s on %s is no Git worktree (%s); nothing removed", path, here,
			runFailure(errOut, code, err))
	}
	if realpath(strings.TrimSpace(out)) != realpath(path) {
		return nil, Fail("%s on %s is inside the worktree %s, not its root; nothing removed", path, here,
			strings.TrimSpace(out))
	}
	primary := PrimaryCheckout(path)
	if primary == "" || primary == realpath(path) {
		return nil, Fail("%s on %s is its repository's primary checkout, which a cleanup never removes; nothing "+
			"removed", path, here)
	}
	code, out, _, err = runText([]string{"git", "-C", path, "symbolic-ref", "-q", "HEAD"}, 30*time.Second, nil)
	if head := strings.TrimSpace(out); err != nil || code != 0 || head != "refs/heads/"+branch {
		return nil, Fail("%s on %s has %s checked out, not %s: it is no longer that lane's worktree; nothing removed",
			path, here, orDefault(strings.TrimPrefix(head, "refs/heads/"), "a detached HEAD"), branch)
	}
	commit := commitOf(path, "refs/heads/"+branch)
	if commit == "" {
		return nil, Fail("no branch %s in %s on %s; nothing removed", branch, path, here)
	}
	// Untracked files count whatever this machine's status.showUntrackedFiles says.
	code, out, errOut, err = runText([]string{"git", "-C", path, "status", "--porcelain", "--untracked-files=normal"},
		30*time.Second, nil)
	if err != nil || code != 0 {
		return nil, Fail("git status in %s on %s failed: %s; nothing removed", path, here,
			runFailure(errOut, code, err))
	}
	changed, untracked := 0, 0
	for _, line := range splitLines(strings.TrimRight(out, "\n")) {
		switch {
		case strings.HasPrefix(line, "??"):
			untracked++
		case strings.TrimSpace(line) != "":
			changed++
		}
	}
	if changed > 0 {
		return nil, Fail("%s on %s has uncommitted changes (%d paths): commit them there (then %s fetch %s), or "+
			"discard them by hand; nothing removed", path, here, changed, Tool, lane)
	}
	if untracked > 0 {
		return nil, Fail("%s on %s has untracked files (%d paths): commit or remove them there first; nothing removed",
			path, here, untracked)
	}
	for _, row := range FlightEntries(false) {
		if row.Entry.Str("branch") == branch || Within(row.Entry.Value("cwd"), path) {
			return nil, Fail("a start of %s is in flight on %s with branch %s or in %s: clean up once it ended; nothing "+
				"removed", row.Lane, here, branch, path)
		}
	}
	holder, err := CwdTaken("", path, nil)
	if err == nil && holder == "" {
		holder, err = ServiceIn(path)
	}
	if err != nil {
		if !isLane(err) {
			return nil, err
		}
		return nil, Fail("cannot tell whether a loomux-job or loomux-service works in %s on %s (%s); nothing removed",
			path, here, errText(err))
	}
	if holder != "" {
		return nil, Fail("%s works in %s on %s: clean up once it ends; nothing removed", holder, path, here)
	}
	return &cleanupChecked{commit, primary}, nil
}

// onOrigin is whether an origin/* ref of the clone at path (as it last fetched origin) contains commit.
func onOrigin(path, commit string) bool {
	code, out, _, err := runText([]string{"git", "-C", path, "for-each-ref", "--count=1", "--contains", commit,
		"--format=%(refname)", "refs/remotes/origin/"}, 30*time.Second, nil)
	return err == nil && code == 0 && strings.TrimSpace(out) != ""
}

// cleanupEnv is `forge-task finish`'s .env guard (#411) for a cleanup: the worktree's development .env files that
// differ from the primary checkout's and are not archived refuse it, unless --archive-env (archived there first, at
// the removal; staging and production files are never archived and still refuse) or --discard-env (dropped with the
// worktree, and said). At the removal it holds the worktree's wt-env lock (unlock) until the worktree is gone. Only
// file paths and key names reach a message.
func cleanupEnv(path string, remove, archive, discard bool) ([]string, func(), error) {
	none := func() {}
	here := cleanupHere()
	refuse := func(err error) ([]string, func(), error) {
		if discard {
			return nil, none, nil // --discard-env never blocks the removal
		}
		return nil, none, Fail("cannot compare the .env files of %s on %s with the primary checkout's (%s); nothing "+
			"removed", path, here, errText(err))
	}
	if discard && !remove {
		return nil, none, nil
	}
	home := os.Getenv("HOME")
	if home == "" {
		return refuse(fmt.Errorf("HOME is not set"))
	}
	repo, err := envfiles.Locate(envGit, path)
	if err != nil {
		return refuse(err)
	}
	if repo.IsPrimary() {
		return nil, none, nil
	}
	unlock := none
	if remove {
		release, err := envfiles.Lock(home, repo.Worktree)
		if err != nil {
			return refuse(fmt.Errorf("its wt-env lock: %s", errText(err)))
		}
		unlock = release
	}
	fail := func(err error) ([]string, func(), error) {
		unlock()
		return nil, none, err
	}
	report, err := envfiles.Compare(envGit, repo, home)
	if err != nil {
		if discard {
			return nil, unlock, nil
		}
		unlock()
		return refuse(err)
	}
	left := report.Unarchived()
	if discard {
		if len(left) == 0 {
			return nil, unlock, nil
		}
		return []string{"the .env files " + envPathsOf(left) + " were dropped with the worktree there (--discard-env)"},
			unlock, nil
	}
	if err := envDivergence(path, repo, left, archive); err != nil {
		return fail(err)
	}
	if !remove || len(left) == 0 {
		return nil, unlock, nil
	}
	archived, skipped, dir, err := envfiles.Archive(home, repo, report, time.Now())
	if err != nil {
		return fail(Fail("archiving the .env files of %s on %s failed (%s); nothing removed", path, here, errText(err)))
	}
	if len(skipped) > 0 {
		return fail(envDivergence(path, repo, skipped, true))
	}
	if len(archived) == 0 {
		return nil, unlock, nil
	}
	paths := make([]string, len(archived))
	for index, file := range archived {
		paths[index] = file.Path
	}
	return []string{fmt.Sprintf("archived the .env files %s to %s on %s (wt-env pending lists them there)",
		strings.Join(paths, ", "), dir, here)}, unlock, nil
}

// envDivergence refuses unarchived diverged .env files: all of them without --archive-env, the staging and production
// ones (never archived) with it.
func envDivergence(path string, repo *envfiles.Repo, left []envfiles.Diff, archive bool) error {
	var restricted []envfiles.Diff
	for _, file := range left {
		if file.Restricted {
			restricted = append(restricted, file)
		}
	}
	switch {
	case len(left) == 0:
		return nil
	case !archive:
		return Fail("the worktree %s on %s holds .env files that differ from the primary checkout %s and are not "+
			"archived: %s; run %s cleanup again with --archive-env (archives them there, wt-env archive) or "+
			"--discard-env (drops them with the worktree); nothing removed", path, cleanupHere(), repo.Primary,
			envDescription(left), Tool)
	case len(restricted) > 0:
		return Fail("the worktree %s on %s holds staging or production .env files that differ from the primary "+
			"checkout %s: %s; they are never archived: move them out by hand there or run %s cleanup again with "+
			"--discard-env; nothing removed", path, cleanupHere(), repo.Primary, envDescription(restricted), Tool)
	}
	return nil
}

// envDescription is the diverged files with their state and key names (never a value).
func envDescription(files []envfiles.Diff) string {
	parts := make([]string, len(files))
	for index, file := range files {
		detail := []string{file.State}
		if len(file.Added) > 0 {
			detail = append(detail, "added keys "+strings.Join(file.Added, " "))
		}
		if len(file.Changed) > 0 {
			detail = append(detail, "changed keys "+strings.Join(file.Changed, " "))
		}
		if file.Restricted {
			detail = append(detail, "staging or production, never archived")
		}
		parts[index] = file.Path + " (" + strings.Join(detail, "; ") + ")"
	}
	return strings.Join(parts, ", ")
}

func envPathsOf(files []envfiles.Diff) string {
	paths := make([]string, len(files))
	for index, file := range files {
		paths[index] = file.Path
	}
	return strings.Join(paths, ", ")
}

// removeWorktree removes the worktree at path of the repository whose primary checkout is primary, with Worktrunk
// (`wt remove --foreground --no-delete-branch --no-hooks`: it refuses a dirty worktree itself), then checks that it
// is no longer listed and that branch is still at commit.
func removeWorktree(primary, path, branch, commit string) error {
	here := cleanupHere()
	tool, err := exec.LookPath("wt")
	if err != nil {
		return Fail("wt (Worktrunk) is not installed on %s; nothing removed", here)
	}
	code, out, errOut, err := runText([]string{tool, "-C", primary, "remove", "--foreground", "--no-delete-branch",
		"--no-hooks", path}, seconds(cleanupRemoveS), nil)
	if err != nil || code != 0 {
		return Fail("wt remove %s on %s failed (exit %d): %s; check the worktree by hand there", path, here, code,
			runFailure(orDefault(errOut, out), code, err))
	}
	code, out, _, err = runText([]string{"git", "-C", primary, "worktree", "list", "--porcelain"}, 30*time.Second, nil)
	if err != nil || code != 0 {
		return Fail("git worktree list in %s on %s failed after wt remove: check %s by hand there", primary, here, path)
	}
	for _, line := range splitLines(out) {
		if listed, ok := strings.CutPrefix(line, "worktree "); ok && realpath(listed) == realpath(path) {
			return Fail("the worktree %s on %s is still listed after wt remove: check it by hand there", path, here)
		}
	}
	if after := commitOf(primary, "refs/heads/"+branch); after != commit {
		return Fail("%s on %s is at %s after the removal, not %s: check it by hand there", branch, here,
			orDefault(cut(after, 12), "nothing"), cut(commit, 12))
	}
	return nil
}
