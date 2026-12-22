package lane

// `lane fetch <lane>` (#407): bring the branch of a lane on another machine (running, or closed and left behind there)
// into this machine's refs/heads/<branch>, fast-forward only. Its machine checks first (a forwarded `fetch`: the
// worktree clean, no other lane or loomux-job in it, no divergence); then `git bundle create` there, streamed back over
// SSH, and `git fetch <bundle> refs/heads/<branch>:refs/heads/<branch>` here, which never moves a branch other than
// forward and never one checked out in a worktree here. No push, remote, hook or update-ref.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// FetchArgs are `lane fetch`'s arguments.
type FetchArgs struct {
	Lane, Branch, Repo, Machine, Path string
	RepoGiven                         bool
}

// fetchGitS bounds each local git call of a fetch.
const fetchGitS = 120.0

// FetchBundleMax bounds the bundle a fetch brings back, in bytes: 256 MiB (a module constant; the test kit's override).
func FetchBundleMax() int64 {
	return int64(shared.ConstantFloat("mux_lane.fetching.BUNDLE_MAX_BYTES", 256<<20))
}

// commitIDs is the full commit ids of a list value.
func commitIDs(value any) []string {
	var out []string
	for _, item := range textList(value) {
		if commitID.MatchString(item) {
			out = append(out, item)
		}
	}
	return out
}

// fetchSource is where a fetch reads from: a lane's pointer, else a left-behind record.
type fetchSource struct {
	target         Target
	path, branch   string
	expect         *jsonvalue.Object // the instance a live pointer binds; nil for a closed lane
	origin, commit string            // a record's, as its close saw them
}

// sourceOf is the fetch source of args.Lane: its pointer (a lane running on another machine with its own branch),
// else its left-behind records, narrowed by --branch, --machine and --path, then to the repository of ours (this
// machine's clone's origin: a record of another repository is never taken). Several left: refused, each named.
func sourceOf(args FetchArgs, ours string) (*fetchSource, error) {
	lane, branch := args.Lane, args.Branch
	matches := func(machine, path, theirs string) bool {
		return (branch == "" || theirs == branch) && (args.Machine == "" || machine == args.Machine) &&
			(args.Path == "" || filepath.Clean(path) == filepath.Clean(args.Path))
	}
	if pointer := Pointer(lane); pointer != nil && matches(jsonvalue.Str(pointer.Value("machine")), pointer.Str("cwd"),
		pointer.Str("branch")) {
		if !pointer.Truthy("branch") || !pointer.Truthy("cwd") {
			return nil, Fail("%s runs on %s without its own branch (--wt-branch): nothing to fetch", lane,
				pointer.Str("machine"))
		}
		return &fetchSource{target: TargetOf(pointer), path: pointer.Str("cwd"), branch: pointer.Str("branch"),
			expect: Expected(pointer)}, nil
	}
	file, err := pickLeftBehind(recordPick{lane: lane, branch: branch, machine: args.Machine, path: args.Path,
		ours: ours, nothing: "nothing fetched", here: "its branch is here already"})
	if err != nil {
		return nil, err
	}
	record := file.record
	return &fetchSource{target: Target{record.Str("machine"), record.Str("backend"), record.Str("target"), false},
		path: record.Str("path"), branch: record.Str("branch"), origin: record.Str("origin"),
		commit: record.Str("commit")}, nil
}

// recordPick is which left-behind record of a lane a command takes: narrowed by branch, machine and path, then to
// the repository of ours (this machine's clone's origin); nothing ends each refusal, here says why a lane running on
// this machine has no record.
type recordPick struct {
	lane, branch, machine, path, ours, nothing, here string
}

// pickLeftBehind is the one left-behind record of pick (with its file); several left: refused, each named.
func pickLeftBehind(pick recordPick) (*leftBehindFile, error) {
	lane, branch, nothing := pick.lane, pick.branch, pick.nothing
	var found, elsewhere []leftBehindFile
	for _, file := range leftBehindFiles() {
		record := file.record
		if record.Str("lane") != lane || (branch != "" && record.Str("branch") != branch) ||
			(pick.machine != "" && jsonvalue.Str(record.Value("machine")) != pick.machine) ||
			(pick.path != "" && filepath.Clean(record.Str("path")) != filepath.Clean(pick.path)) {
			continue
		}
		if theirs, known := recordOrigin(record); pick.ours != "" && known && theirs != "" && theirs != pick.ours {
			elsewhere = append(elsewhere, file) // a clone of another repository: not this one's
			continue
		}
		found = append(found, file)
	}
	records := func(files []leftBehindFile) []*jsonvalue.Object {
		var out []*jsonvalue.Object
		for _, file := range files {
			out = append(out, file.record)
		}
		return out
	}
	if len(found) == 0 {
		if pending := PendingPointer(lane); pending != nil {
			return nil, Fail("its start on %s is not confirmed yet: %s status resolves it; %s", lane,
				pending.Str("machine"), nothing)
		}
		if len(elsewhere) > 0 {
			return nil, Fail("%s left %s of another repository than this clone's (%s): run it in that repository's "+
				"clone, or pass --repo PATH; %s", lane, recordsText(records(elsewhere)), pick.ours, nothing)
		}
		if branch != "" || pick.machine != "" || pick.path != "" {
			return nil, Fail("no left-behind record of %s matching --branch, --machine or --path here (%s prune lists "+
				"them); %s", lane, Tool, nothing)
		}
		if StartRecord(lane) != nil {
			return nil, Fail("%s runs on this machine: %s", lane, pick.here)
		}
		return nil, Fail("no lane %s on another machine and no left-behind record of it here (%s prune lists them); "+
			"%s", lane, Tool, nothing)
	}
	if len(found) > 1 {
		branches := map[string]bool{}
		for _, file := range found {
			branches[file.record.Str("branch")] = true
		}
		if len(branches) > 1 {
			return nil, Fail("%s left several branches behind (%s): pass --branch B; %s", lane,
				recordsText(records(found)), nothing)
		}
		return nil, Fail("%s left %s behind in several places (%s): pass --machine M or --path P; %s",
			lane, found[0].record.Str("branch"), recordsText(records(found)), nothing)
	}
	return &found[0], nil
}

// recordsText is records as one line each, joined.
func recordsText(records []*jsonvalue.Object) string {
	var lines []string
	for _, record := range records {
		lines = append(lines, leftBehindText(record))
	}
	return strings.Join(lines, "; ")
}

// gitHere runs git in repo here: exit code, stdout, stderr; an error when it could not run.
func gitHere(repo string, args ...string) (int, string, string, error) {
	return runText(append([]string{"git", "-C", repo}, args...), seconds(fetchGitS),
		append(os.Environ(), "GIT_TERMINAL_PROMPT=0"))
}

// checkedOutIn is the worktree here that has branch checked out ("" for none).
func checkedOutIn(repo, branch string) (string, error) {
	code, out, errOut, err := gitHere(repo, "worktree", "list", "--porcelain")
	if err != nil || code != 0 {
		return "", Fail("git worktree list in %s failed: %s", repo, orDefault(tail(collapseSpaces(errOut), 200),
			errText(err)))
	}
	tree := ""
	for _, line := range splitLines(out) {
		if path, ok := strings.CutPrefix(line, "worktree "); ok {
			tree = path
		} else if line == "branch refs/heads/"+branch {
			return tree, nil
		}
	}
	return "", nil
}

// Fetch is `lane fetch` on the coordinator's machine.
func Fetch(args FetchArgs) (int, error) {
	lane := args.Lane
	if !LaneName.MatchString(lane) {
		return 0, Fail("%s is not a lane name", jsonvalue.Quote(lane))
	}
	where := orDefault(args.Repo, ".")
	code, out, errOut, err := gitHere(where, "rev-parse", "--show-toplevel")
	var notRepo error
	repo, ours := "", ""
	if err != nil || code != 0 {
		notRepo = Fail("%s is no Git checkout here (%s): run it in this machine's clone of the lane's repository, or "+
			"pass --repo PATH; nothing fetched", where, orDefault(tail(collapseSpaces(errOut), 200), errText(err)))
	} else {
		repo = strings.TrimSpace(out)
		ours = shared.NormalizeRemote(GitOrigin(repo))
	}
	source, err := sourceOf(args, ours)
	if err != nil {
		return 0, err
	}
	if notRepo != nil {
		return 0, notRepo
	}
	branch, machine := source.branch, source.target.Label
	if !BranchName.MatchString(branch) || strings.Contains(branch, "..") || !cleanPath(source.path) {
		return 0, Fail("the pointer or record of %s names branch %s in %s, which this does not accept; nothing fetched",
			lane, jsonvalue.Quote(branch), jsonvalue.Quote(source.path))
	}
	if tree, err := checkedOutIn(repo, branch); err != nil {
		return 0, err
	} else if tree != "" {
		return 0, Fail("%s is checked out in %s here: a fetch never moves a checked-out branch; switch that worktree "+
			"to another branch first; nothing fetched", branch, tree)
	}
	if source.origin != "" && ours != source.origin {
		return 0, originRefusal(lane, machine, source.origin, repo, ours)
	}
	local := commitOf(repo, "refs/heads/"+branch)
	haves := []any{}
	for _, rev := range []string{"refs/heads/" + branch, "refs/remotes/origin/" + branch, "refs/remotes/origin/HEAD",
		"HEAD"} {
		if commit := commitOf(repo, rev); commit != "" && !containsAny(haves, commit) {
			haves = append(haves, commit)
		}
	}
	command := NewCommand("fetch", lane)
	command.Fetch = jsonvalue.NewObject("path", source.path, "branch", branch, "local", strOrNone(local), "haves", haves)
	if source.expect != nil {
		command.Lanes = []string{lane}
		command.Expect.Set(lane, source.expect)
	}
	answer, err := Call(source.target, command, CallOptions{Timeout: ShortS(), Relay: true})
	if err != nil {
		return 0, err
	}
	switch refused := answer.Refused(); {
	case refused == "stale":
		return 0, Fail("its pointer here is stale (the lane is gone on %s, or the name is another lane's there): %s "+
			"close %s drops it and keeps a left-behind record; nothing fetched", machine, Tool, lane)
	case refused == "envelope" && strings.Contains(answer.Trailer.Str("message"), "is not a forwarded command"):
		return 0, Fail("the lane on %s predates %s fetch: sync the mux component there (installer/sync install --yes "+
			"--skip-dependency-install); nothing fetched", machine, Tool)
	case refused != "":
		return 0, Fail("%s refused the fetch: %s; nothing fetched", machine, answer.Trailer.Str("message"))
	}
	if answer.Code != 0 {
		return answer.Code, nil // its reason is on stderr, from there
	}
	info := answer.Trailer.Object("fetch")
	commit := info.Str("commit")
	if !commitID.MatchString(commit) {
		return 0, Fail("%s named no commit of %s; nothing fetched", machine, branch)
	}
	theirs := info.Str("origin")
	if theirs != "" && ours != theirs {
		return 0, originRefusal(lane, machine, theirs, repo, ours)
	}
	if theirs == "" && !args.RepoGiven {
		return 0, Fail("the repository of %s on %s has no network origin, so this machine cannot tell its clone: name "+
			"it with --repo PATH; nothing fetched", lane, machine)
	}
	if local == commit {
		fmt.Fprintf(stdout, "%s: %s is up to date here at %s (%s on %s)\n", lane, branch, cut(commit, 12),
			source.path, machine)
		return 0, nil
	}
	if code, _, _, err := gitHere(repo, "cat-file", "-e", commit+"^{commit}"); err == nil && code == 0 {
		// Its commit is here already (its branch was made from this clone's HEAD): nothing to bring over SSH.
		return fetchInto(lane, source, repo, ".", local, commit)
	}
	sent := map[string]bool{}
	for _, have := range haves {
		sent[have.(string)] = true
	}
	var negatives []string
	for _, have := range commitIDs(info.Value("haves")) {
		if sent[have] && !contains(negatives, have) {
			negatives = append(negatives, have) // only what this machine sent: never a list that machine made up
		}
	}
	return fetchBundle(lane, source, repo, local, commit, negatives)
}

// originRefusal is a fetch into a clone of another repository.
func originRefusal(lane, machine, theirs, repo, ours string) error {
	return Fail("%s's repository on %s has origin %s, %s here has %s: run it in this machine's clone of %s, or pass "+
		"--repo PATH; nothing fetched", lane, machine, theirs, repo, orDefault(ours, "no network origin"), theirs)
}

func containsAny(items []any, value string) bool {
	for _, item := range items {
		if item == value {
			return true
		}
	}
	return false
}

// errBundleMax is a bundle over FetchBundleMax.
var errBundleMax = errors.New("bundle over its bound")

// cappedFile is a file that takes at most left more bytes (over: it refused some).
type cappedFile struct {
	file *os.File
	left int64
	over bool
}

func (c *cappedFile) Write(data []byte) (int, error) {
	if int64(len(data)) > c.left {
		c.over = true
		return 0, errBundleMax
	}
	written, err := c.file.Write(data)
	c.left -= int64(written)
	return written, err
}

// fetchBundle brings commit of the source's branch here: a bundle made there (negatives: commits this machine has),
// streamed over SSH into a 0600 file of a scratch directory, at most FetchBundleMax bytes, then fetched into
// refs/heads/<branch> fast-forward only.
func fetchBundle(lane string, source *fetchSource, repo, local, commit string, negatives []string) (int, error) {
	branch, machine := source.branch, source.target.Label
	remote := []string{"git", "-C", source.path, "bundle", "create", "--quiet", "-", "refs/heads/" + branch}
	if len(negatives) > 0 {
		remote = append(append(remote, "--not"), negatives...)
	}
	scratch, err := os.MkdirTemp("", "lane-fetch-")
	if err != nil {
		return 0, Fail("cannot make a scratch directory here: %s; nothing fetched", osErrorText(err))
	}
	defer os.RemoveAll(scratch)
	bundle := filepath.Join(scratch, "branch.bundle")
	file, err := os.OpenFile(bundle, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, Fail("cannot write the bundle here: %s; nothing fetched", osErrorText(err))
	}
	capped := &cappedFile{file: file, left: FetchBundleMax()}
	made, err := shared.SSHRun(source.target.SSHTarget, remote, shared.SSHCall{Label: machine, Login: true, Held: true,
		Timeout: ShortS(), Capture: true, Input: []byte{}, Stdout: capped})
	closeErr := file.Close()
	if capped.over {
		bound := fmt.Sprintf("%d bytes", FetchBundleMax())
		if FetchBundleMax()%(1<<20) == 0 {
			bound = fmt.Sprintf("%d MiB", FetchBundleMax()>>20)
		}
		return 0, Fail("the bundle of %s from %s is over %s: bring that branch by hand (push it to its origin, "+
			"then git fetch here); nothing fetched", branch, machine, bound)
	}
	if err != nil {
		return 0, Fail("%s; nothing fetched", errText(err))
	}
	if made.Code != 0 {
		return 0, Fail("git bundle create on %s failed (exit %d): %s; nothing fetched", machine, made.Code,
			orDefault(tail(collapseSpaces(made.Stderr), 300), "no output"))
	}
	if closeErr != nil {
		return 0, Fail("cannot write the bundle here: %s; nothing fetched", osErrorText(closeErr))
	}
	code, heads, errOut, err := gitHere(repo, "bundle", "list-heads", bundle, "refs/heads/"+branch)
	if err != nil || code != 0 {
		return 0, Fail("the bundle from %s is unreadable here: %s; nothing fetched", machine,
			orDefault(tail(collapseSpaces(errOut), 300), errText(err)))
	}
	if strings.TrimSpace(heads) != commit+" refs/heads/"+branch {
		return 0, Fail("%s moved on %s while it was fetched (now %s, checked at %s): run %s fetch %s again; nothing "+
			"fetched", branch, machine, orDefault(cut(strings.TrimSpace(heads), 12), "absent"), cut(commit, 12), Tool,
			lane)
	}
	return fetchInto(lane, source, repo, bundle, local, commit)
}

// fetchInto fetches commit from from (a bundle, or "." when this clone has it) into refs/heads/<branch>,
// fast-forward only: git refuses any other move and a branch checked out in a worktree here.
func fetchInto(lane string, source *fetchSource, repo, from, local, commit string) (int, error) {
	branch, machine := source.branch, source.target.Label
	refspec := "refs/heads/" + branch + ":refs/heads/" + branch
	if from == "." {
		refspec = commit + ":refs/heads/" + branch
	}
	// --no-auto-gc: no maintenance left running in the background after this command.
	code, _, errOut, err := gitHere(repo, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--no-auto-gc", from,
		refspec)
	if err != nil || code != 0 {
		return 0, Fail("git fetch refused %s here (fast-forward only): %s; nothing changed here", branch,
			orDefault(tail(collapseSpaces(errOut), 300), errText(err)))
	}
	if after := commitOf(repo, "refs/heads/"+branch); after != commit {
		return 0, Fail("%s here is at %s after the fetch, not %s: check it by hand", branch, orDefault(cut(after, 12),
			"nothing"), cut(commit, 12))
	}
	how := "created at " + cut(commit, 12)
	if local != "" {
		how = fmt.Sprintf("fast-forwarded %s..%s", cut(local, 12), cut(commit, 12))
	}
	fmt.Fprintf(stdout, "%s: %s %s in %s, from %s on %s\n", lane, branch, how, repo, source.path, machine)
	return 0, nil
}

// FetchThere is a forwarded `fetch` on the lane's machine: it checks the worktree and the branch and names the
// commit and the coordinator's commits it has (the bundle's negatives); it changes nothing.
func FetchThere(lane string) (int, error) {
	spec := Forwarded.Fetch
	path, branch := spec.Str("path"), spec.Str("branch")
	if path == "" || branch == "" {
		return 0, Fail("the forwarded fetch names no path or branch; nothing fetched")
	}
	if !BranchName.MatchString(branch) || strings.Contains(branch, "..") || !cleanPath(path) {
		return 0, Fail("the forwarded fetch names branch %s in %s, which this does not accept; nothing fetched",
			jsonvalue.Quote(branch), jsonvalue.Quote(path))
	}
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		return 0, Fail("%s is no directory on %s (its worktree was removed?): nothing to fetch", path, ThisMachine())
	}
	commit := commitOf(path, "refs/heads/"+branch)
	if commit == "" {
		return 0, Fail("no branch %s in %s on %s: nothing to fetch", branch, path, ThisMachine())
	}
	// Untracked files count whatever this machine's status.showUntrackedFiles says.
	code, out, errOut, err := runText([]string{"git", "-C", path, "status", "--porcelain", "--untracked-files=normal"},
		30*time.Second, nil)
	if err != nil || code != 0 {
		return 0, Fail("git status in %s on %s failed: %s; nothing fetched", path, ThisMachine(),
			orDefault(tail(collapseSpaces(errOut), 200), errText(err)))
	}
	if changed := len(splitLines(strings.TrimRight(out, "\n"))); strings.TrimSpace(out) != "" {
		return 0, Fail("%s on %s has uncommitted changes (%d paths): commit them there first, then fetch again; "+
			"nothing fetched", path, ThisMachine(), changed)
	}
	self := lane // a running lane's own pane is no other holder; a closed lane's name may be another's now
	if Forwarded.Expect.Len() == 0 {
		self = ""
	}
	holder, err := CwdTaken(self, path, nil)
	if err == nil && holder == "" {
		holder, err = ServiceIn(path)
	}
	if err != nil {
		if !isLane(err) {
			return 0, err
		}
		return 0, Fail("cannot tell whether a loomux-job or loomux-service works in %s on %s (%s); nothing fetched", path, ThisMachine(),
			errText(err))
	}
	if holder != "" {
		return 0, Fail("%s works in %s on %s: fetch once it ends; nothing fetched", holder, path, ThisMachine())
	}
	known := func(rev string) bool {
		code, _, _, err := runText([]string{"git", "-C", path, "cat-file", "-e", rev + "^{commit}"}, 10*time.Second, nil)
		return err == nil && code == 0
	}
	ancestor := func(older, newer string) bool {
		code, _, _, err := runText([]string{"git", "-C", path, "merge-base", "--is-ancestor", older, newer},
			30*time.Second, nil)
		return err == nil && code == 0
	}
	local := spec.Str("local")
	if local != "" && !commitID.MatchString(local) {
		return 0, Fail("the forwarded fetch names an invalid commit %s; nothing fetched", jsonvalue.Quote(local))
	}
	if local != "" && local != commit && (!known(local) || !ancestor(local, commit)) {
		return 0, Fail("%s has diverged: %s on %s is %s, the coordinator's %s is not in it: a fetch is fast-forward "+
			"only; reconcile them by hand; nothing fetched", branch, branch, ThisMachine(), cut(commit, 12),
			cut(local, 12))
	}
	negatives := []any{}
	for _, have := range commitIDs(spec.Value("haves")) {
		if have != commit && known(have) && !ancestor(commit, have) && !containsAny(negatives, have) {
			negatives = append(negatives, have)
		}
	}
	ForwardResult.Set("fetch", jsonvalue.NewObject("commit", commit, "origin",
		strOrNone(shared.NormalizeRemote(GitOrigin(path))), "path", path, "branch", branch, "haves", negatives))
	return 0, nil
}
