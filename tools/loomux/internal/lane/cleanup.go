package lane

// `lane cleanup <lane>` (#407): remove the worktree a closed lane left on another machine (its left-behind record),
// only when nothing would be lost. Its machine checks (a forwarded `cleanup`): the worktree is clean (no uncommitted
// change, no untracked file), no lane, start, loomux-job or loomux-service works in it, and its development .env files
// do not diverge from the primary checkout's (else --archive-env or --discard-env, as `forge-task finish` does). This
// machine checks that every commit of its branch is here (on a branch or an origin/* ref of this clone) or on origin
// there. Then its machine checks everything again, under its start admission lock, with the branch pinned to the
// commit this machine judged, and removes the worktree with Worktrunk (`wt remove --no-delete-branch --no-hooks`): the
// branch is never deleted. The record goes only after the removal succeeded. Before that, the lane's retained-checkout
// intents here (#651, intents.go) are reconciled: resolved where provable, reported and kept otherwise (--drop-intent
// ID drops one after a check).

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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
	DropIntent                        string // --drop-intent ID: a retained-checkout intent here, dropped (#651)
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
	if _, err := StartRole(nil, "removes left-behind worktrees on saved machines"); err != nil {
		return 0, err
	}
	// This machine's retained-checkout intents of the lane first (#651): what a start here cut short may have left.
	if args.DropIntent != "" || len(laneIntents(lane)) > 0 {
		if _, err := reconcileIntents(lane, args.DropIntent); err != nil {
			return 0, err
		}
		if args.DropIntent != "" || (args.Branch == "" && args.Machine == "" && args.Path == "" && leftNothing(lane)) {
			return 0, nil // no left-behind record on another machine to go on to
		}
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
	if pending := PendingPointer(lane); pending != nil {
		return 0, Fail("a start of %s on %s is not confirmed yet: %s status resolves it, then clean up; nothing removed",
			lane, jsonvalue.Str(pending.Value("machine")), Tool)
	}
	if path := unreadRecord(lane); path != "" {
		return 0, Fail("%s cannot be read, so nothing tells what %s left: look at that file first; nothing removed", path, lane)
	}
	if args.Branch == "" && args.Machine == "" && args.Path == "" && StartRecord(lane) == nil && leftNothing(lane) &&
		closedHere(lane) {
		fmt.Fprintf(stdout, "%s ran on this machine and is closed: it left no worktree on another one; nothing removed\n",
			lane)
		return 0, nil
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
	// origin: its machine checks its clone's against it too, and finds the clone by it when the worktree is gone.
	spec := jsonvalue.NewObject("path", path, "branch", branch, "remove", false, "archive_env", args.ArchiveEnv,
		"discard_env", args.DiscardEnv, "origin", strOrNone(ours))
	info, code, err := cleanupCall(target, lane, spec)
	if err != nil || code != 0 {
		return code, err
	}
	if err := cleanupAnswered(info, machine, path, branch, ""); err != nil {
		return 0, err
	}
	commit := info.Str("commit")
	// The answer's origin is a string or null; a networked repository on either side must be the same on both.
	theirs, isText := info.Value("origin").(string)
	if (!isText && info.Value("origin") != nil) || theirs != ours {
		return 0, cleanupOriginRefusal(lane, machine, theirs, repo, ours)
	}
	if theirs == "" && !args.RepoGiven {
		return 0, Fail("the repository of %s on %s has no network origin, so this machine cannot tell its clone: name "+
			"it with --repo PATH; nothing removed", lane, machine)
	}
	holder := containedHere(repo, commit)
	if holder == "" && info.Value("on_origin") != true {
		return 0, Fail("%s on %s is at %s, and neither a branch or origin/* ref of %s here nor origin there (as %s "+
			"knows it) has that commit: %s fetch %s brings it here first; nothing removed", branch, machine,
			cut(commit, 12), repo, machine, Tool, lane)
	}
	spec.Set("remove", true).Set("commit", commit)
	info, code, err = cleanupCall(target, lane, spec)
	if err != nil || code != 0 {
		return code, err
	}
	if info.Value("removed") != true || cleanupAnswered(info, machine, path, branch, commit) != nil {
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
	did := "removed the worktree"
	if info.Value("gone") == true {
		did = "the worktree was already gone:"
	}
	fmt.Fprintf(stdout, "%s: %s %s on %s; branch %s kept there at %s (its commits are in %s); %s\n",
		lane, did, path, machine, branch, cut(commit, 12), where, kept)
	return 0, nil
}

// cleanupAnswered refuses an answer of machine's that is not about path and branch, names no commit (or, with commit,
// another one), or has a field of the wrong type: a malformed answer never counts as a check.
func cleanupAnswered(info *jsonvalue.Object, machine, path, branch, commit string) error {
	got := info.Str("commit")
	_, gone := info.Value("gone").(bool)
	_, onOrigin := info.Value("on_origin").(bool)
	if info.Str("path") != path || info.Str("branch") != branch || !commitID.MatchString(got) ||
		(commit != "" && got != commit) || (info.Value("gone") != nil && !gone) || !onOrigin {
		return Fail("%s answered the cleanup of %s in %s with %s, which this does not take; nothing removed", machine,
			branch, path, jsonvalue.Quote(cut(jsonvalue.Dump(info), 300)))
	}
	return nil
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
	named := func(origin string) string {
		if origin == "" {
			return "no network origin"
		}
		return "origin " + origin
	}
	return Fail("%s's repository on %s has %s, %s here has %s: run it in this machine's clone of that repository, or "+
		"pass --repo PATH; nothing removed", lane, machine, named(theirs), repo, named(ours))
}

// cleanupCall forwards one cleanup step to target: its answer's cleanup object, or the exit code its machine's
// refusal ended with (its reason on stderr, from there).
var cleanupCall = func(target Target, lane string, spec *jsonvalue.Object) (*jsonvalue.Object, int, error) {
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
		if _, err := os.Lstat(file.path); errors.Is(err, os.ErrNotExist) {
			said = "its record here was already dropped"
			return nil
		}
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
	if !LaneName.MatchString(lane) {
		return 0, Fail("the forwarded cleanup names %s, which is not a lane name; nothing removed", jsonvalue.Quote(lane))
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
	origin, isText := spec.Value("origin").(string)
	if (!isText && spec.Value("origin") != nil) || (origin != "" && shared.NormalizeRemote(origin) != origin) {
		return 0, Fail("the forwarded cleanup names origin %s, which this does not accept; nothing removed",
			jsonvalue.Quote(jsonvalue.Dump(spec.Value("origin"))))
	}
	return 0, AdmissionLocked("", func() error {
		// Lstat, under the lock (no link swapped in while it is waited for): a link is never followed (the record
		// names the worktree's own path); a parent link is.
		info, err := os.Lstat(path)
		gone := errors.Is(err, os.ErrNotExist)
		if !gone && (err != nil || !info.IsDir()) {
			why := "no directory"
			if err == nil && info.Mode()&os.ModeSymlink != 0 {
				why = "a link, never followed"
			} else if err != nil {
				why = "unreadable (" + osErrorText(err) + ")"
			}
			return Fail("%s on %s is %s: nothing removed; the record is kept", path, cleanupHere(), why)
		}
		check := cleanupChecks
		if gone {
			check = cleanupGone
		}
		checked, err := check(lane, path, branch, origin)
		if err != nil {
			return err
		}
		if remove && checked.commit != expected {
			return Fail("%s on %s moved to %s since it was checked at %s: run %s cleanup %s again; nothing removed",
				branch, cleanupHere(), cut(checked.commit, 12), cut(expected, 12), Tool, lane)
		}
		lines, unlock := []string(nil), func() {}
		if !gone {
			if lines, unlock, err = cleanupEnv(path, remove, archive, discard); err != nil {
				return err
			}
		}
		defer unlock()
		answer := jsonvalue.NewObject("path", path, "branch", branch, "commit", checked.commit, "origin",
			strOrNone(checked.origin), "on_origin", onOrigin(checked.clone, checked.commit), "gone", gone)
		if remove {
			if !gone {
				if err := removeWorktree(checked.primary, checked.listed, branch, checked.commit); err != nil {
					return err
				}
			}
			answer.Set("removed", true).Set("env", stringsAny(lines))
			dropRemoved(lane, path, branch) // the intent of a failed start that kept it (#679)
		}
		ForwardResult.Set("cleanup", answer)
		return nil
	})
}

// cleanupChecked is what the checks of a worktree found: its branch's commit, its primary checkout, the worktree as
// its repository lists it, the clone that has the branch (the worktree, or the primary checkout once it is gone) and
// that clone's normalized origin.
type cleanupChecked struct{ commit, primary, listed, clone, origin string }

// cleanupGone checks a worktree that is no longer there (removed by hand; its caller saw it gone under the admission
// lock): its record may go only when the clone of origin here (found by this machine's sources root) still has the
// branch, checked out in no other worktree, the worktree is not locked (git worktree lock: on a volume not mounted,
// say), no start of it or in that path is in flight and no lane, loomux-job or loomux-service is recorded in it; the
// coordinator then checks the branch's commits are saved.
func cleanupGone(lane, path, branch, origin string) (*cleanupChecked, error) {
	here := cleanupHere()
	if err := cleanupInFlight(path, branch); err != nil {
		return nil, err
	}
	if err := cleanupHolders(path); err != nil {
		return nil, err
	}
	if origin == "" {
		return nil, Fail("%s is gone on %s (removed by hand?) and its repository has no network origin to find its "+
			"clone there by: nothing removed; the record is kept", path, here)
	}
	found, err := localClones(origin)
	if err != nil {
		return nil, Fail("%s is gone on %s (removed by hand?) and its clone of %s cannot be found there (%s): nothing "+
			"removed; the record is kept", path, here, origin, errText(err))
	}
	clone := found.Path()
	if clone == "" {
		return nil, Fail("%s is gone on %s (removed by hand?) and %d clones of %s are under %s there, not one: nothing "+
			"removed; the record is kept", path, here, len(found.Paths), origin, found.Root)
	}
	if err := goneWorktree(clone, path, branch); err != nil {
		return nil, err
	}
	commit := commitOf(clone, "refs/heads/"+branch)
	if commit == "" {
		return nil, Fail("%s is gone on %s and so is its branch %s in %s: whether its commits were saved cannot be told "+
			"there; nothing removed; the record is kept", path, here, branch, clone)
	}
	return &cleanupChecked{commit: commit, primary: clone, clone: clone,
		origin: shared.NormalizeRemote(GitOrigin(clone))}, nil
}

// goneWorktree refuses a worktree removed by hand that clone still lists as locked, or whose branch clone lists checked
// out in any other worktree (one added with --force while the gone one was not pruned included).
func goneWorktree(clone, path, branch string) error {
	here := cleanupHere()
	code, out, errOut, err := gitHere(clone, "worktree", "list", "--porcelain")
	if err != nil || code != 0 {
		return Fail("%s on %s: git worktree list in %s failed: %s; nothing removed; the record is kept", path, here,
			clone, runFailure(errOut, code, err))
	}
	same := func(tree string) bool {
		return filepath.Clean(tree) == filepath.Clean(path) || realpath(tree) == realpath(path)
	}
	for _, stanza := range strings.Split(strings.TrimSpace(out), "\n\n") {
		lines := splitLines(stanza)
		tree, ok := "", false
		if len(lines) > 0 {
			tree, ok = strings.CutPrefix(lines[0], "worktree ")
		}
		if !ok {
			continue
		}
		if same(tree) {
			for _, line := range lines[1:] {
				if line == "locked" || strings.HasPrefix(line, "locked ") {
					return Fail("%s is gone on %s but locked there (git worktree lock: on a volume not mounted?): "+
						"unlock it there first if it may go; nothing removed; the record is kept", path, here)
				}
			}
		} else if contains(lines[1:], "branch refs/heads/"+branch) {
			return Fail("%s is gone on %s, but its branch %s is checked out in %s there (moved?): nothing removed; the "+
				"record is kept", path, here, branch, tree)
		}
	}
	return nil
}

// cleanupChecks refuses a worktree whose removal would lose something or disturb someone: not the root of a linked
// worktree with branch checked out, uncommitted or untracked changes, a start of that branch or in it in flight, a
// lane, loomux-job or loomux-service in it (one whose state cannot be told refuses too), a clone of another origin
// than origin ("" for any).
func cleanupChecks(lane, path, branch, origin string) (*cleanupChecked, error) {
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
	listed, err := linkedWorktree(primary, path, branch)
	if err != nil {
		return nil, err
	}
	theirs := shared.NormalizeRemote(GitOrigin(path))
	if origin != "" && theirs != origin {
		return nil, Fail("%s on %s is a clone of %s, not of %s; nothing removed", path, here,
			orDefault(theirs, "no network origin"), origin)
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
	if err := cleanupInFlight(path, branch); err != nil {
		return nil, err
	}
	if err := cleanupHolders(path); err != nil {
		return nil, err
	}
	return &cleanupChecked{commit: commit, primary: primary, listed: listed, clone: path, origin: theirs}, nil
}

// cleanupInFlight refuses while a start of branch, or in path, is in flight here.
func cleanupInFlight(path, branch string) error {
	for _, row := range FlightEntries(false) {
		if row.Entry.Str("branch") == branch || Within(row.Entry.Value("cwd"), path) {
			return Fail("a start of %s is in flight on %s with branch %s or in %s: clean up once it ended; nothing "+
				"removed", row.Lane, cleanupHere(), branch, path)
		}
	}
	return nil
}

// cleanupHolders refuses while a lane, loomux-job or loomux-service is recorded here in path or below it (one whose
// state cannot be told refuses too).
func cleanupHolders(path string) error {
	here := cleanupHere()
	holder, err := laneIn(path, "")
	if err != nil {
		return err
	}
	if holder == "" {
		holder, err = jobIn(path)
	}
	if err == nil && holder == "" {
		holder, err = ServiceIn(path)
	}
	if err != nil {
		if !isLane(err) {
			return err
		}
		return Fail("cannot tell whether a loomux-job or loomux-service works in %s on %s (%s); nothing removed",
			path, here, errText(err))
	}
	if holder != "" {
		return Fail("%s works in %s on %s: clean up once it ends; nothing removed", holder, path, here)
	}
	return nil
}

// laneIn is the lane recorded here, other than but, in path or below it whose pane is live ("" for none); a lane whose pane cannot be
// told (no pane recorded, or its multiplexer cannot be asked or answers without a pane list) refuses: it may still
// work there. So does a record that cannot be read, or one of this machine's that names no working directory.
func laneIn(path, but string) (string, error) {
	here := NewLocalPanes(nil)
	here.lister = strictLive
	for _, found := range shared.LaneRecords(".lane", nil) {
		if found.Lane == but {
			continue
		}
		record := readJSON(found.Path)
		if record == nil {
			return "", Fail("cannot tell whether lane %s works in %s on %s (its record %s cannot be read): repair or "+
				"remove it there, then clean up; nothing removed", found.Lane, path, cleanupHere(), found.Path)
		}
		row := LaneRecordPair{found.Lane, record}
		if row.Record.Truthy("machine") {
			continue // a lane on another machine
		}
		if cwd, ok := row.Record.Value("cwd").(string); !ok || cwd == "" {
			return "", Fail("cannot tell whether lane %s works in %s on %s (its record names no working directory): "+
				"close it there (%s close %s), then clean up; nothing removed", row.Lane, path, cleanupHere(), Tool,
				row.Lane)
		}
		if !Within(row.Record.Value("cwd"), path) {
			continue // a lane elsewhere here
		}
		backend := orDefault(RecordBackend(row.Record), "herdr")
		pane, _ := row.Record.Value("pane_id").(string)
		live := here.Live(backend)
		if pane == "" || live == nil {
			why := "its " + backend + " panes cannot be listed"
			if pane == "" {
				why = "its record names no pane"
			}
			return "", Fail("cannot tell whether lane %s still works in %s on %s (%s): close it there (%s close %s), "+
				"then clean up; nothing removed", row.Lane, jsonvalue.Str(row.Record.Value("cwd")), cleanupHere(), why,
				Tool, row.Lane)
		}
		if live[pane] {
			return "lane " + row.Lane, nil
		}
	}
	return "", nil
}

// strictLive is the live pane IDs on that multiplexer, nil when it cannot be asked or answers without a pane list (a
// backend with no strict listing counts as one that cannot be asked).
func strictLive(name string) map[string]bool {
	strict, ok := Named(name).(interface {
		StrictPanes() ([]*jsonvalue.Object, error)
	})
	if !ok {
		return nil
	}
	rows, err := strict.StrictPanes()
	if err != nil {
		return nil
	}
	return PaneIDs(rows)
}

// linkedWorktree is path as its repository (primary checkout) lists it among its linked worktrees, with branch
// checked out; a path it does not list (a directory that only points at the repository), the main worktree or a
// locked one refuses.
func linkedWorktree(primary, path, branch string) (string, error) {
	here := cleanupHere()
	code, out, errOut, err := runText([]string{"git", "-C", primary, "worktree", "list", "--porcelain"}, 30*time.Second,
		nil)
	if err != nil || code != 0 {
		return "", Fail("git worktree list in %s on %s failed: %s; nothing removed", primary, here,
			runFailure(errOut, code, err))
	}
	for index, stanza := range strings.Split(strings.TrimSpace(out), "\n\n") {
		lines := splitLines(stanza)
		listed, ok := "", false
		if len(lines) > 0 {
			listed, ok = strings.CutPrefix(lines[0], "worktree ")
		}
		if !ok || realpath(listed) != realpath(path) {
			continue
		}
		if index == 0 {
			break // the main worktree
		}
		for _, line := range lines[1:] {
			if line == "locked" || strings.HasPrefix(line, "locked ") {
				return "", Fail("%s on %s is locked (git worktree lock): unlock it there first if it may go; nothing "+
					"removed", path, here)
			}
		}
		if !contains(lines[1:], "branch refs/heads/"+branch) {
			return "", Fail("%s on %s is listed without %s checked out: it is no longer that lane's worktree; nothing "+
				"removed", path, here, branch)
		}
		return listed, nil
	}
	return "", Fail("%s on %s is not a linked worktree its repository %s lists: nothing removed", path, here, primary)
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
