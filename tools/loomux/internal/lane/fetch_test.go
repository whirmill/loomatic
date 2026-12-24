package lane

// #407, PR 4 part A: `lane fetch` brings a lane's branch back from its machine fast-forward only; a close (and so a
// reroute) of a lane on another machine leaves a record of its worktree and branch, never deletes them; `lane prune`
// lists the records and a start of that branch elsewhere is refused while one holds it.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	fetchOrigin     = "https://forge.invalid/acme/repo.git" // never contacted: GIT_ALLOW_PROTOCOL=file
	fetchOriginName = "forge.invalid/acme/repo"
)

// gitEnv is every git-touching run's environment here: no network protocol, no clone root of the user's.
var gitEnv = []string{"GIT_ALLOW_PROTOCOL=file", "SOURCES_ROOT="}

// fetchRepos makes box2's clone repo (origin fetchOrigin, one commit on main) with its worktree of feat/x at tree,
// and this machine's clone of it (same origin): the local clone's path.
func fetchRepos(t *testing.T, repo, tree, base string) string {
	t.Helper()
	t.Setenv("GIT_ALLOW_PROTOCOL", "file")
	t.Setenv("SOURCES_ROOT", "")
	gitIn(t, "-C", repo, "checkout", "-q", "-b", "main")
	commitIn(t, repo, "one")
	gitIn(t, "-C", repo, "remote", "add", "origin", fetchOrigin)
	gitIn(t, "-C", repo, "worktree", "add", "-q", "-b", "feat/x", tree)
	local := base + "/local"
	gitIn(t, "clone", "-q", repo, local)
	gitIn(t, "-C", local, "remote", "set-url", "origin", fetchOrigin)
	return local
}

// fetchWriter is a forwarded writer fix-x of feat/x running on box2 (Herdr), and this machine's clone.
func fetchWriter(t *testing.T) (*forwardWriter, string) {
	t.Helper()
	w := newForwardWriter(t)
	local := fetchRepos(t, w.repo, w.tree, w.base)
	if started := w.writer("fix-x", false, gitEnv...); started.code != 0 {
		t.Fatal(started)
	}
	if record := w.peerRecord("fix-x"); record["cwd"] != w.tree || record["branch"] != "feat/x" {
		t.Fatal(record)
	}
	return w, local
}

func (w *forwardWriter) fetch(local string, extra ...string) laneRun {
	w.t.Helper()
	return w.lane(append([]string{"fetch", "fix-x", "--repo", local}, extra...), gitEnv...)
}

// leftBehindHere is this machine's left-behind records.
func leftBehindHere(t *testing.T, lanes string) []map[string]any {
	t.Helper()
	found, _ := filepath.Glob(lanes + "/.left-behind/*.json")
	var out []map[string]any
	for _, path := range found {
		out = append(out, readMap(t, path))
	}
	return out
}

func TestALaneFetchBringsAForwardedWritersBranchBackFastForwardOnly(t *testing.T) {
	w, local := fetchWriter(t)
	first := commitIn(t, w.tree, "work one")
	created := w.fetch(local)
	if created.code != 0 || revOf(t, local, "refs/heads/feat/x") != first ||
		!strings.Contains(created.stdout, "fix-x: feat/x created at "+first[:12]+" in "+local+", from "+w.tree+" on box2") {
		t.Fatal(created)
	}
	second := commitIn(t, w.tree, "work two")
	moved := w.fetch(local)
	if moved.code != 0 || revOf(t, local, "refs/heads/feat/x") != second ||
		!strings.Contains(moved.stdout, "fast-forwarded "+first[:12]+".."+second[:12]) {
		t.Fatal(moved)
	}
	if same := w.fetch(local); same.code != 0 || !strings.Contains(same.stdout, "feat/x is up to date here at "+second[:12]) {
		t.Fatal(same)
	}
	for _, argv := range w.sshArgvs() { // no push, no added remote, no hook bypass
		joined := strings.Join(argv, " ")
		if strings.Contains(joined, "push") || strings.Contains(joined, "remote add") || strings.Contains(joined, "--no-verify") {
			t.Error(joined)
		}
	}
	if remotes := gitTrimmed(t, local, "remote"); remotes != "origin" {
		t.Error("a remote was added:", remotes)
	}
}

// gitCommand is git in repo, with no user configuration.
func gitCommand(repo string, args ...string) *exec.Cmd {
	command := exec.Command("git", append([]string{"-C", repo}, args...)...)
	command.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	return command
}

// gitTrimmed is git's trimmed stdout in repo.
func gitTrimmed(t *testing.T, repo string, args ...string) string {
	t.Helper()
	out, err := gitCommand(repo, args...).Output()
	if err != nil {
		t.Fatal(args, err)
	}
	return strings.TrimSpace(string(out))
}

func TestALaneFetchRefusesADirtyOrBusyWorktreeADivergedBranchAndOneCheckedOutHere(t *testing.T) {
	osTest(t, "its process fixture (fetchWriter: newForwardWriter) starts in each subtest of its table")
	for _, test := range []struct {
		name  string
		setup func(t *testing.T, w *forwardWriter, local string)
		said  string
	}{
		{"uncommitted changes there", func(t *testing.T, w *forwardWriter, local string) {
			os.WriteFile(w.tree+"/draft.txt", []byte("half done\n"), 0o644)
		}, "has uncommitted changes (1 paths): commit them there first"},
		{"a running loomux-job there", func(t *testing.T, w *forwardWriter, local string) {
			writeJob(t, filepath.Dir(w.peer), "build", "someone", "running", "herdr", detachedSleep(t), "", 60,
				map[string]any{"summary": "pnpm test", "cwd": w.tree})
		}, "loomux-job build (herdr, running in " + "TREE" + "; stop: LOOMUX_BACKEND=herdr loomux-job stop build) works in"},
		{"a diverged branch here", func(t *testing.T, w *forwardWriter, local string) {
			gitIn(t, "-C", local, "checkout", "-q", "-b", "side", "refs/heads/feat/x")
			commitIn(t, local, "here only")
			gitIn(t, "-C", local, "branch", "-q", "-f", "feat/x", "side")
			gitIn(t, "-C", local, "checkout", "-q", "main")
		}, "feat/x has diverged"},
		{"the branch checked out here", func(t *testing.T, w *forwardWriter, local string) {
			gitIn(t, "-C", local, "checkout", "-q", "feat/x")
		}, "feat/x is checked out in " + "LOCAL" + " here: a fetch never moves a checked-out branch"},
	} {
		t.Run(test.name, func(t *testing.T) {
			w, local := fetchWriter(t)
			commitIn(t, w.tree, "work one")
			if done := w.fetch(local); done.code != 0 {
				t.Fatal(done)
			}
			commitIn(t, w.tree, "work two")
			test.setup(t, w, local)
			before := revOf(t, local, "refs/heads/feat/x")
			refused := w.fetch(local)
			said := strings.NewReplacer("TREE", w.tree, "LOCAL", realpath(local)).Replace(test.said)
			shown := refused.stdout + refused.stderr
			if refused.code == 0 || !strings.Contains(shown, said) || !strings.Contains(shown, "nothing fetched") ||
				revOf(t, local, "refs/heads/feat/x") != before {
				t.Fatal(said, refused)
			}
		})
	}
}

func TestAClosedForwardedWriterLeavesItsWorktreeAndARecordThatFetchAndPruneRead(t *testing.T) {
	w, local := fetchWriter(t)
	commit := commitIn(t, w.tree, "work")
	if closed := w.lane([]string{"close", "fix-x"}, gitEnv...); closed.code != 0 || exists(w.lanes+"/fix-x/.meta/forward.json") {
		t.Fatal(closed)
	}
	if !exists(w.tree) || revOf(t, w.repo, "refs/heads/feat/x") != commit {
		t.Fatal("the close removed its worktree or branch there")
	}
	records := leftBehindHere(t, w.lanes)
	if len(records) != 1 {
		t.Fatal(records)
	}
	record := records[0]
	for key, want := range map[string]any{"lane": "fix-x", "machine": "box2", "branch": "feat/x", "path": w.tree, "commit": commit,
		"origin": fetchOriginName, "backend": "herdr", "target": "me@box"} {
		if record[key] != want {
			t.Errorf("%s: %v, want %v (%v)", key, record[key], want, record)
		}
	}
	pruned := w.lane([]string{"prune"})
	if pruned.code != 0 || !strings.Contains(pruned.stdout, "left behind on other machines") ||
		!strings.Contains(pruned.stdout, "fix-x: feat/x at "+commit[:12]+" on box2 in "+w.tree+" (origin "+fetchOriginName+")") {
		t.Fatal(pruned)
	}
	listed := w.lane([]string{"prune", "--json"})
	shown := map[string]any{}
	if err := json.Unmarshal([]byte(listed.stdout), &shown); err != nil || len(anyList(shown["left_behind"])) != 1 {
		t.Fatal(listed, err)
	}
	if len(leftBehindHere(t, w.lanes)) != 1 {
		t.Fatal("prune removed a record")
	}
	fetched := w.fetch(local)
	if fetched.code != 0 || revOf(t, local, "refs/heads/feat/x") != commit {
		t.Fatal(fetched)
	}
}

func TestARecordedBranchIsRefusedToAStartHereAndOnAThirdMachine(t *testing.T) {
	w, local := fetchWriter(t)
	commitIn(t, w.tree, "work")
	if closed := w.lane([]string{"close", "fix-x"}, gitEnv...); closed.code != 0 {
		t.Fatal(closed)
	}
	here := w.lane([]string{"start", "fix-h", "--kind", "claude", "--cwd", local, "--wt-branch", "feat/x"},
		append([]string{"FAKE_WT_DIR=" + w.base + "/here"}, gitEnv...)...)
	if here.code == 0 || !strings.Contains(here.stderr, "--wt-branch feat/x of "+fetchOriginName+" is left on box2 by lane fix-x") ||
		!strings.Contains(here.stderr, "one holder per branch across machines") || exists(w.lanes+"/fix-h/.meta/lane.json") ||
		exists(w.base+"/here") {
		t.Fatal(here)
	}
	record := leftBehindHere(t, w.lanes)[0]
	record["machine"] = "box3" // the same branch left on a third machine: a start forwarded to box2 carries it there
	third := w.lanes + "/.left-behind/box3.json"
	writeJSONFile(t, third, record)
	refused := w.writer("fix-t", false, gitEnv...)
	if refused.code == 0 || !strings.Contains(refused.stderr, "is left on box3 by lane fix-x") ||
		!strings.Contains(refused.stderr, "nothing was created there") || exists(w.peer+"/fix-t/.meta/lane.json") ||
		exists(w.lanes+"/fix-t/.meta/forward.json") {
		t.Fatal(refused)
	}
	os.Remove(third)
	again := w.writer("fix-y", false, gitEnv...) // its own machine is the holder: started there, the record superseded
	if again.code != 0 || len(leftBehindHere(t, w.lanes)) != 0 {
		t.Fatal(again, leftBehindHere(t, w.lanes))
	}
}

func TestAReusedLaneNameLosesNoBranchItLeftBehind(t *testing.T) {
	w, local := fetchWriter(t)
	commit := commitIn(t, w.tree, "work")
	if closed := w.lane([]string{"close", "fix-x"}, gitEnv...); closed.code != 0 {
		t.Fatal(closed)
	}
	other := w.base + "/wt-feat-y"
	gitIn(t, "-C", w.repo, "worktree", "add", "-q", "-b", "feat/y", other)
	started := w.lane([]string{"start", "fix-x", "--kind", "claude", "--cwd", w.repo, "--wt-branch", "feat/y", "--machine", "box2"},
		append([]string{"FAKE_WT_DIR=" + w.base}, gitEnv...)...)
	if started.code != 0 {
		t.Fatal(started)
	}
	if closed := w.lane([]string{"close", "fix-x"}, gitEnv...); closed.code != 0 {
		t.Fatal(closed)
	}
	if records := leftBehindHere(t, w.lanes); len(records) != 2 {
		t.Fatal(records)
	}
	ambiguous := w.fetch(local)
	if ambiguous.code == 0 || !strings.Contains(ambiguous.stderr, "fix-x left several branches behind") ||
		!strings.Contains(ambiguous.stderr, "pass --branch B") {
		t.Fatal(ambiguous)
	}
	chosen := w.fetch(local, "--branch", "feat/x")
	if chosen.code != 0 || revOf(t, local, "refs/heads/feat/x") != commit {
		t.Fatal(chosen)
	}
}

func TestARerouteOfAForwardedWriterKeepsItsWorktreeAndBranchAndTheirRecord(t *testing.T) {
	w := newForwardWriter(t)
	local := fetchRepos(t, w.repo, w.tree, w.base)
	w.tables(fallbackRoutes, peerRoutes)
	started := w.lane([]string{"start", "fix-x", "--role", "review", "--author", "other", "--cwd", w.repo, "--wt-branch", "feat/x",
		"--machine", "box2"}, append([]string{w.peerConfig(), "FAKE_WT_DIR=" + w.base}, gitEnv...)...)
	if started.code != 0 {
		t.Fatal(started)
	}
	commit := commitIn(t, w.tree, "work")
	w.failedThere("claude/claude-a", "⎿ Usage limit reached")
	// The restart is refused there (a loomux-job now works in its worktree): the close's record keeps them.
	writeJob(t, filepath.Dir(w.peer), "build", "someone", "running", "herdr", detachedSleep(t), "", 60, map[string]any{"cwd": w.tree})
	done := w.lane([]string{"reroute", "fix-x"}, append([]string{w.peerConfig(), "FAKE_RESTARTS=1", "FAKE_WT_DIR=" + w.base}, gitEnv...)...)
	if done.code == 0 || !strings.Contains(done.stderr, "Its worktree and branch are kept on box2, recorded here") {
		t.Fatal(done)
	}
	records := leftBehindHere(t, w.lanes)
	if !exists(w.tree) || revOf(t, w.repo, "refs/heads/feat/x") != commit || len(records) != 1 || records[0]["commit"] != commit {
		t.Fatal(records)
	}
	writeJob(t, filepath.Dir(w.peer), "build", "someone", "done", "herdr", 0, "", 1, map[string]any{"cwd": w.tree}) // it ended
	if fetched := w.fetch(local); fetched.code != 0 || revOf(t, local, "refs/heads/feat/x") != commit {
		t.Fatal(fetched)
	}
}

func TestARexHostWritersCloseLeavesARecordAndFetchBringsItsBranch(t *testing.T) {
	r := newRemoteRex(t)
	repo, tree := r.tmp+"/box2-repo", r.tmp+"/wt-feat-x"
	gitRepo(t, repo, "")
	local := fetchRepos(t, repo, tree, r.tmp)
	writeScript(t, r.bin+"/wt", fakeWT)
	env := append([]string{"FAKE_AGENT_MODE=idle", "FAKE_WT_DIR=" + r.tmp, "FAKE_LOG=" + r.tmp + "/wt.log"}, gitEnv...)
	if started := r.lane([]string{"start", "fix-rx", "--kind", "claude", "--machine", "box2", "--cwd", repo, "--wt-branch", "feat/x"}, env...); started.code != 0 {
		t.Fatal(started)
	}
	first := commitIn(t, tree, "work one")
	live := r.lane([]string{"fetch", "fix-rx", "--repo", local}, env...)
	if live.code != 0 || revOf(t, local, "refs/heads/feat/x") != first {
		t.Fatal(live)
	}
	second := commitIn(t, tree, "work two")
	if closed := r.lane([]string{"close", "fix-rx", "--force"}, env...); closed.code != 0 {
		t.Fatal(closed)
	}
	records := leftBehindHere(t, r.lanes)
	if len(records) != 1 || records[0]["machine"] != "box2" || records[0]["commit"] != second || records[0]["path"] != tree || !exists(tree) {
		t.Fatal(records)
	}
	fetched := r.lane([]string{"fetch", "fix-rx", "--repo", local}, env...)
	if fetched.code != 0 || revOf(t, local, "refs/heads/feat/x") != second {
		t.Fatal(fetched)
	}
}

func TestAStalePointerOfAForwardedWriterStillLeavesARecord(t *testing.T) {
	w, _ := fetchWriter(t)
	os.RemoveAll(w.peer + "/fix-x") // the lane went on box2 without this machine (closed there by hand)
	closed := w.lane([]string{"close", "fix-x"}, gitEnv...)
	if !strings.Contains(closed.stdout, "its pointer here was stale") || exists(w.lanes+"/fix-x/.meta/forward.json") {
		t.Fatal(closed)
	}
	records := leftBehindHere(t, w.lanes)
	if len(records) != 1 || records[0]["branch"] != "feat/x" || records[0]["path"] != w.tree || records[0]["commit"] != nil {
		t.Fatal(records)
	}
}
