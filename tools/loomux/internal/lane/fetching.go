package lane

// `lane fetch <lane>` (#407): bring the branch of a lane on another machine (running, or closed and left behind there)
// into this machine's refs/heads/<branch>, fast-forward only. Its machine checks first (a forwarded `fetch`: the
// worktree clean, no other lane or loomux-job in it, no divergence); then `git bundle create` there, streamed back over
// SSH, and `git fetch <bundle> refs/heads/<branch>:refs/heads/<branch>` here, which never moves a branch other than
// forward and never one checked out in a worktree here. No push, remote, hook or update-ref.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// FetchArgs are `lane fetch`'s arguments.
type FetchArgs struct {
	Lane, Branch, Repo string
	RepoGiven          bool
}

// fetchGitS bounds each local git call of a fetch.
const fetchGitS = 120.0

// commitID is a full commit id: the only revisions a fetch passes between machines.
var commitID = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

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

// sourceOf is lane's fetch source: its pointer (a lane running on another machine with its own branch), else its
// left-behind records (the newest of branch, when given).
func sourceOf(lane, branch string) (*fetchSource, error) {
	if pointer := Pointer(lane); pointer != nil && (branch == "" || pointer.Str("branch") == branch) {
		if !pointer.Truthy("branch") || !pointer.Truthy("cwd") {
			return nil, Fail("%s runs on %s without its own branch (--wt-branch): nothing to fetch", lane,
				pointer.Str("machine"))
		}
		return &fetchSource{target: TargetOf(pointer), path: pointer.Str("cwd"), branch: pointer.Str("branch"),
			expect: Expected(pointer)}, nil
	}
	var found []*jsonvalue.Object
	branches := map[string]bool{}
	for _, record := range LeftBehind() {
		if record.Str("lane") == lane && (branch == "" || record.Str("branch") == branch) {
			found = append(found, record)
			branches[record.Str("branch")] = true
		}
	}
	if len(found) == 0 {
		if pending := PendingPointer(lane); pending != nil {
			return nil, Fail("its start on %s is not confirmed yet: %s status resolves it; nothing fetched", lane,
				pending.Str("machine"))
		}
		if branch != "" {
			return nil, Fail("no left-behind record of %s with branch %s here (%s prune lists them); nothing fetched",
				lane, branch, Tool)
		}
		if StartRecord(lane) != nil {
			return nil, Fail("%s runs on this machine: its branch is here already", lane)
		}
		return nil, Fail("no lane %s on another machine and no left-behind record of it here (%s prune lists them); "+
			"nothing fetched", lane, Tool)
	}
	if len(branches) > 1 {
		var lines []string
		for _, record := range found {
			lines = append(lines, leftBehindText(record))
		}
		return nil, Fail("%s left several branches behind (%s): pass --branch B; nothing fetched", lane,
			strings.Join(lines, "; "))
	}
	record := found[len(found)-1]
	return &fetchSource{target: Target{record.Str("machine"), record.Str("backend"), record.Str("target"), false},
		path: record.Str("path"), branch: record.Str("branch"), origin: record.Str("origin"),
		commit: record.Str("commit")}, nil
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
	source, err := sourceOf(lane, args.Branch)
	if err != nil {
		return 0, err
	}
	branch, machine := source.branch, source.target.Label
	where := orDefault(args.Repo, ".")
	code, out, errOut, err := gitHere(where, "rev-parse", "--show-toplevel")
	if err != nil || code != 0 {
		return 0, Fail("%s is no Git checkout here (%s): run it in this machine's clone of the lane's repository, or "+
			"pass --repo PATH; nothing fetched", where, orDefault(tail(collapseSpaces(errOut), 200), errText(err)))
	}
	repo := strings.TrimSpace(out)
	if tree, err := checkedOutIn(repo, branch); err != nil {
		return 0, err
	} else if tree != "" {
		return 0, Fail("%s is checked out in %s here: a fetch never moves a checked-out branch; switch that worktree "+
			"to another branch first; nothing fetched", branch, tree)
	}
	ours := shared.NormalizeRemote(GitOrigin(repo))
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
	return fetchBundle(lane, source, repo, local, commit, info)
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

// fetchBundle brings commit of the source's branch here: a bundle made there, streamed back over SSH, fetched into
// refs/heads/<branch> fast-forward only.
func fetchBundle(lane string, source *fetchSource, repo, local, commit string, info *jsonvalue.Object) (int, error) {
	branch, machine := source.branch, source.target.Label
	remote := []string{"git", "-C", source.path, "bundle", "create", "--quiet", "-", "refs/heads/" + branch}
	if negatives := commitIDs(info.Value("haves")); len(negatives) > 0 {
		remote = append(append(remote, "--not"), negatives...)
	}
	made, err := shared.SSHRun(source.target.SSHTarget, remote, shared.SSHCall{Label: machine, Login: true, Held: true,
		Timeout: ShortS(), Capture: true, Input: []byte{}})
	if err != nil {
		return 0, Fail("%s; nothing fetched", errText(err))
	}
	if made.Code != 0 {
		return 0, Fail("git bundle create on %s failed (exit %d): %s; nothing fetched", machine, made.Code,
			orDefault(tail(collapseSpaces(made.Stderr), 300), "no output"))
	}
	scratch, err := os.MkdirTemp("", "lane-fetch-")
	if err != nil {
		return 0, Fail("cannot make a scratch directory here: %s; nothing fetched", osErrorText(err))
	}
	defer os.RemoveAll(scratch)
	bundle := filepath.Join(scratch, "branch.bundle")
	if err := os.WriteFile(bundle, []byte(made.Stdout), 0o600); err != nil {
		return 0, Fail("cannot write the bundle here: %s; nothing fetched", osErrorText(err))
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
	code, _, errOut, err = gitHere(repo, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", bundle,
		"refs/heads/"+branch+":refs/heads/"+branch)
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
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		return 0, Fail("%s is no directory on %s (its worktree was removed?): nothing to fetch", path, ThisMachine())
	}
	commit := commitOf(path, "refs/heads/"+branch)
	if commit == "" {
		return 0, Fail("no branch %s in %s on %s: nothing to fetch", branch, path, ThisMachine())
	}
	code, out, errOut, err := runText([]string{"git", "-C", path, "status", "--porcelain"}, 30*time.Second, nil)
	if err != nil || code != 0 {
		return 0, Fail("git status in %s on %s failed: %s; nothing fetched", path, ThisMachine(),
			orDefault(tail(collapseSpaces(errOut), 200), errText(err)))
	}
	if changed := len(splitLines(strings.TrimRight(out, "\n"))); strings.TrimSpace(out) != "" {
		return 0, Fail("%s on %s has uncommitted changes (%d paths): commit them there first, then fetch again; "+
			"nothing fetched", path, ThisMachine(), changed)
	}
	holder, err := CwdTaken(lane, path, nil)
	if err != nil {
		if !isLane(err) {
			return 0, err
		}
		return 0, Fail("cannot tell whether a loomux-job works in %s on %s (%s); nothing fetched", path, ThisMachine(),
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
