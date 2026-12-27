package lane

// #407, PR 6: `lane cleanup` removes the worktree a closed lane left on another machine only when nothing would be
// lost (clean, unused, its commits here or on origin, its .env files archived or discarded), keeps its branch and drops
// the record only after the removal; `lane prune` sweeps the private refs a killed start left, never one a running
// start holds.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/envfiles"
	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// closedWriter is fetchWriter's fix-x closed with a commit on feat/x there: the writer, this machine's clone and the
// commit.
func closedWriter(t *testing.T) (*forwardWriter, string, string) {
	t.Helper()
	w, local := fetchWriter(t)
	commit := fileCommit(t, w.tree, "work.txt", "work\n", "work")
	if closed := w.lane([]string{"close", "fix-x"}, gitEnv...); closed.code != 0 {
		t.Fatal(closed)
	}
	if len(leftBehindHere(t, w.lanes)) != 1 {
		t.Fatal("no record")
	}
	return w, local, commit
}

func (w *forwardWriter) cleanup(local string, extra ...string) laneRun {
	w.t.Helper()
	return w.lane(append([]string{"cleanup", "fix-x", "--repo", local}, extra...), gitEnv...)
}

// kept fails unless the worktree, its branch at commit and the record are all still there.
func (w *forwardWriter) kept(commit string, refused laneRun) {
	w.t.Helper()
	if !exists(w.tree) || revOf(w.t, w.repo, "refs/heads/feat/x") != commit || len(leftBehindHere(w.t, w.lanes)) != 1 {
		w.t.Fatal("a refused cleanup removed something", refused)
	}
	if strings.Contains(fileText(w.calls), " remove ") {
		w.t.Fatal("wt remove ran", fileText(w.calls))
	}
}

func TestALaneCleanupRemovesALeftBehindWorktreeKeepsItsBranchAndDropsTheRecordAfter(t *testing.T) {
	w, local, commit := closedWriter(t)
	if fetched := w.fetch(local); fetched.code != 0 {
		t.Fatal(fetched)
	}
	done := w.cleanup(local)
	if done.code != 0 || !strings.Contains(done.stdout, "fix-x: removed the worktree "+w.tree+" on box2; branch feat/x kept "+
		"there at "+commit[:12]+" (its commits are in feat/x in "+local+"); its record here dropped") {
		t.Fatal(done)
	}
	if exists(w.tree) || strings.Contains(gitTrimmed(t, w.repo, "worktree", "list", "--porcelain"), w.tree) {
		t.Fatal("the worktree is still there")
	}
	if revOf(t, w.repo, "refs/heads/feat/x") != commit {
		t.Fatal("the branch there was deleted or moved")
	}
	if records := leftBehindHere(t, w.lanes); len(records) != 0 {
		t.Fatal("the record is kept", records)
	}
	if calls := fileText(w.calls); !strings.Contains(calls, "wt -C "+realpath(w.repo)+" remove --foreground --no-delete-branch --no-hooks "+w.tree) {
		t.Fatal("not removed with Worktrunk, keeping the branch and running no hook", calls)
	}
	for _, argv := range w.sshArgvs() {
		if joined := strings.Join(argv, " "); strings.Contains(joined, "push") || strings.Contains(joined, "branch -D") {
			t.Error(joined)
		}
	}
	again := w.cleanup(local)
	if again.code == 0 || !strings.Contains(again.stderr, "no lane fix-x on another machine and no left-behind record of it here") {
		t.Fatal(again)
	}
}

func TestALaneCleanupRefusesADirtyUntrackedBusyOrUnfetchedWorktreeAndKeepsItsRecord(t *testing.T) {
	osTest(t, "its process fixture (closedWriter: newForwardWriter) starts in each subtest of its table")
	for _, test := range []struct {
		name  string
		fetch bool
		setup func(t *testing.T, w *forwardWriter)
		said  string
	}{
		{"uncommitted changes there", true, func(t *testing.T, w *forwardWriter) {
			os.WriteFile(w.tree+"/work.txt", []byte("changed\n"), 0o644)
		}, "TREE on box2 has uncommitted changes (1 paths)"},
		{"untracked files there", true, func(t *testing.T, w *forwardWriter) {
			os.WriteFile(w.tree+"/draft.txt", []byte("half done\n"), 0o644)
		}, "TREE on box2 has untracked files (1 paths)"},
		{"a running loomux-job there", true, func(t *testing.T, w *forwardWriter) {
			writeJob(t, filepath.Dir(w.peer), "build", "someone", "running", "herdr", detachedSleep(t), "", 60,
				map[string]any{"summary": "pnpm test", "cwd": w.tree})
		}, "loomux-job build (herdr, running in TREE; stop: LOOMUX_BACKEND=herdr loomux-job stop build) works in TREE on box2"},
		{"a lane running there in it", true, func(t *testing.T, w *forwardWriter) {
			os.Remove(w.base + "/gone") // the fake's mark of fix-x's closed pane: fix-z's is live
			if started := w.writer("fix-z", true, gitEnv...); started.code != 0 {
				t.Fatal(started)
			}
		}, "lane fix-z works in TREE on box2"},
		{"its commits not here nor on origin", false, func(t *testing.T, w *forwardWriter) {}, "feat/x on box2 is at COMMIT, and " +
			"neither a branch or origin/* ref of LOCAL here nor origin there (as box2 knows it) has that commit: lane fetch fix-x brings it here first"},
	} {
		t.Run(test.name, func(t *testing.T) {
			w, local, commit := closedWriter(t)
			if test.fetch {
				if fetched := w.fetch(local); fetched.code != 0 {
					t.Fatal(fetched)
				}
			}
			test.setup(t, w)
			refused := w.cleanup(local)
			said := strings.NewReplacer("TREE", w.tree, "LOCAL", realpath(local), "COMMIT", commit[:12]).Replace(test.said)
			if refused.code == 0 || !strings.Contains(refused.stderr, said) || !strings.Contains(refused.stderr, "nothing removed") {
				t.Fatal(said, refused)
			}
			w.kept(commit, refused)
		})
	}
}

func TestALaneCleanupTakesCommitsOnOriginThereAndRefusesARunningLaneHere(t *testing.T) {
	w, local, commit := closedWriter(t)
	gitIn(t, "-C", w.repo, "update-ref", "refs/remotes/origin/feat/x", commit) // pushed there by the lane
	done := w.cleanup(local)
	if done.code != 0 || !strings.Contains(done.stdout, "(its commits are in origin there)") || exists(w.tree) {
		t.Fatal(done)
	}

	v, other, _ := fetchWriterRunning(t)
	refused := v.lane([]string{"cleanup", "fix-x", "--repo", other}, gitEnv...)
	if refused.code == 0 || !strings.Contains(refused.stderr, "fix-x runs on box2: close it first") || !exists(v.tree) {
		t.Fatal(refused)
	}
}

// fetchWriterRunning is fetchWriter with one commit there, its lane still running.
func fetchWriterRunning(t *testing.T) (*forwardWriter, string, string) {
	w, local := fetchWriter(t)
	return w, local, commitIn(t, w.tree, "work")
}

// envDiverged gives the repository there gitignored .env files: the primary checkout's, and the worktree's with one
// more key.
func envDiverged(t *testing.T, w *forwardWriter) {
	t.Helper()
	common := gitTrimmed(t, w.repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
	os.MkdirAll(filepath.Join(common, "info"), 0o755)
	os.WriteFile(filepath.Join(common, "info", "exclude"), []byte(".env\n.env.*\n"), 0o644)
	os.WriteFile(filepath.Join(w.repo, ".env"), []byte("DATABASE_URL=postgres://dev\n"), 0o600)
	os.WriteFile(filepath.Join(w.tree, ".env"), []byte("DATABASE_URL=postgres://dev\nNEW_KEY=s3ntinel-lane-VALUE\n"), 0o600)
}

func TestALaneCleanupRefusesDivergedEnvFilesUntilArchivedOrDiscarded(t *testing.T) {
	w, local, commit := closedWriter(t)
	if fetched := w.fetch(local); fetched.code != 0 {
		t.Fatal(fetched)
	}
	envDiverged(t, w)
	refused := w.cleanup(local)
	if refused.code == 0 || !strings.Contains(refused.stderr, "the worktree "+w.tree+" on box2 holds .env files that differ from the "+
		"primary checkout "+w.repo+" and are not archived: .env (changed; added keys NEW_KEY)") ||
		!strings.Contains(refused.stderr, "--archive-env") || strings.Contains(refused.stderr+refused.stdout, "s3ntinel") {
		t.Fatal(refused)
	}
	w.kept(commit, refused)

	archived := w.cleanup(local, "--archive-env")
	org, name := envfiles.OriginName(fetchOrigin)
	dir := filepath.Join(w.peerHome, ".local/state/loomatic/env-pending", org, name, "feat%2Fx")
	if archived.code != 0 || !strings.Contains(archived.stdout, "fix-x: archived the .env files .env to "+dir+" on box2") || exists(w.tree) ||
		fileText(filepath.Join(dir, ".env")) != "DATABASE_URL=postgres://dev\nNEW_KEY=s3ntinel-lane-VALUE\n" ||
		strings.Contains(archived.stdout+archived.stderr, "s3ntinel") || len(leftBehindHere(t, w.lanes)) != 0 {
		t.Fatal(archived)
	}

	v, other, _ := closedWriter(t)
	if fetched := v.fetch(other); fetched.code != 0 {
		t.Fatal(fetched)
	}
	envDiverged(t, v)
	discarded := v.cleanup(other, "--discard-env")
	if discarded.code != 0 || !strings.Contains(discarded.stdout, "fix-x: the .env files .env were dropped with the worktree there "+
		"(--discard-env)") || exists(v.tree) || len(leftBehindHere(t, v.lanes)) != 0 {
		t.Fatal(discarded)
	}
	if both := v.lane([]string{"cleanup", "fix-x", "--archive-env", "--discard-env"}); both.code != 2 {
		t.Fatal("--archive-env and --discard-env together are no usage error", both)
	}
}

func TestALaneCleanupRefusesABranchThatMovedThereBetweenItsChecks(t *testing.T) {
	w, local, commit := closedWriter(t)
	if fetched := w.fetch(local); fetched.code != 0 {
		t.Fatal(fetched)
	}
	// The coordinator judged the tip it fetched; the forwarded removal names it, and the branch there is now past it.
	moved := commitIn(t, w.tree, "later")
	spec := map[string]any{"path": w.tree, "branch": "feat/x", "remove": true, "commit": commit}
	refused := w.forwardedCleanup(spec)
	if refused.code == 0 || !strings.Contains(refused.stderr, "feat/x on box2 moved to "+moved[:12]+" since it was checked at "+
		commit[:12]) || !exists(w.tree) {
		t.Fatal(refused)
	}
}

func TestALaneCleanupKeepsTheRecordWhenTheRemovalThereFails(t *testing.T) {
	w, local, commit := closedWriter(t)
	if fetched := w.fetch(local); fetched.code != 0 {
		t.Fatal(fetched)
	}
	failed := w.lane([]string{"cleanup", "fix-x", "--repo", local}, append([]string{"FAKE_WT_REMOVE_FAIL=1"}, gitEnv...)...)
	if failed.code == 0 || !strings.Contains(failed.stderr, "wt remove "+w.tree+" on box2 failed (exit 1): wt: cannot remove "+w.tree) {
		t.Fatal(failed)
	}
	if records := leftBehindHere(t, w.lanes); len(records) != 1 || records[0]["commit"] != commit || !exists(w.tree) {
		t.Fatal("the record went with a removal that failed", records)
	}
	if done := w.cleanup(local); done.code != 0 || exists(w.tree) || len(leftBehindHere(t, w.lanes)) != 0 {
		t.Fatal(done)
	}
}

// forwardedCleanup runs a forwarded cleanup of fix-x on box2 (its own state) with spec as the envelope's payload.
func (w *forwardWriter) forwardedCleanup(spec map[string]any) laneRun {
	w.t.Helper()
	envelope, _ := json.Marshal(map[string]any{"argv": []any{"cleanup", "fix-x"}, "nonce": strings.Repeat("ab", 16),
		"caller": map[string]any{"machine": "mac", "target": "box2"}, "payload": spec})
	var run laneRun
	w.withConstants(map[string]any{"mux_lane.forwarding.MACHINE_LABEL": "box2"}, func() {
		command := exec.Command(w.laneBin, "forwarded", "--interface", "4")
		command.Env = w.env(append([]string{"XDG_STATE_HOME=" + filepath.Dir(w.peer), "HOME=" + w.peerHome, "FAKE_ON_PEER=1",
			"HERDR_PANE_ID="}, gitEnv...)...)
		command.Stdin = strings.NewReader(string(envelope) + "\n")
		var out, errOut strings.Builder
		command.Stdout, command.Stderr = &out, &errOut
		err := command.Run()
		run = laneRun{0, out.String(), errOut.String()}
		if exit, ok := err.(*exec.ExitError); ok {
			run.code = exit.ExitCode()
		} else if err != nil {
			w.t.Fatal(err)
		}
	})
	return run
}

func TestARexHostWritersLeftBehindWorktreeGoesWithLaneCleanup(t *testing.T) {
	r := newRemoteRex(t)
	repo, tree := r.tmp+"/box2-repo", r.tmp+"/wt-feat-x"
	gitRepo(t, repo, "")
	local := fetchRepos(t, repo, tree, r.tmp)
	writeScript(t, r.bin+"/wt", fakeWT)
	env := append([]string{"FAKE_AGENT_MODE=idle", "FAKE_WT_DIR=" + r.tmp, "FAKE_LOG=" + r.tmp + "/wt.log"}, gitEnv...)
	if started := r.lane([]string{"start", "fix-rx", "--kind", "claude", "--machine", "box2", "--cwd", repo, "--wt-branch", "feat/x"}, env...); started.code != 0 {
		t.Fatal(started)
	}
	commit := commitIn(t, tree, "work")
	if closed := r.lane([]string{"close", "fix-rx", "--force"}, env...); closed.code != 0 {
		t.Fatal(closed)
	}
	unfetched := r.lane([]string{"cleanup", "fix-rx", "--repo", local}, env...)
	if unfetched.code == 0 || !strings.Contains(unfetched.stderr, "lane fetch fix-rx brings it here first") || !exists(tree) {
		t.Fatal(unfetched)
	}
	if fetched := r.lane([]string{"fetch", "fix-rx", "--repo", local}, env...); fetched.code != 0 {
		t.Fatal(fetched)
	}
	done := r.lane([]string{"cleanup", "fix-rx", "--repo", local}, env...)
	if done.code != 0 || exists(tree) || revOf(t, repo, "refs/heads/feat/x") != commit || len(leftBehindHere(t, r.lanes)) != 0 {
		t.Fatal(done)
	}
}

// holdRefFile flock-s path as a running start would: the release.
func holdRefFile(t *testing.T, path string) func() {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CREAT|syscall.O_CLOEXEC, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	return func() { syscall.Close(fd) }
}

func TestALanePruneSweepsThePrivateRefsAKilledStartLeftAndKeepsAHeldOne(t *testing.T) {
	w, r := bundleWriter(t)
	tip := unpushed(t, r.local)
	dead, held := "0123456789abcdef", strings.Repeat("ab", 16)
	refs := map[string]string{bundleTmpRefs + dead: dead, BundleRefs + held: held}
	for ref := range refs {
		gitIn(t, "-C", r.local, "update-ref", ref, tip)
	}
	gitIn(t, "-C", r.local, "update-ref", "refs/loomatic/tmp/not-ours", tip)
	release := holdRefFile(t, w.lanes+"/.admission/refs/"+held+".lock")
	defer release()
	dry := w.lane([]string{"prune", "--dry-run", "--repo", r.local})
	if dry.code != 0 || !strings.Contains(dry.stdout, bundleTmpRefs+dead+" at "+tip[:12]+": would remove") ||
		!strings.Contains(dry.stdout, BundleRefs+held+" at "+tip[:12]+": kept: a running start holds it") ||
		len(strings.Split(gitOut(r.local, "for-each-ref", "refs/loomatic/"), "\n")) != 3 {
		t.Fatal(dry)
	}
	swept := w.laneIn(r.local, []string{"prune"})
	if swept.code != 0 || !strings.Contains(swept.stdout, "private refs a killed start left in "+realpath(r.local)) ||
		!strings.Contains(swept.stdout, bundleTmpRefs+dead+" at "+tip[:12]+": removed") ||
		!strings.Contains(swept.stdout, BundleRefs+held+" at "+tip[:12]+": kept: a running start holds it") ||
		!strings.Contains(swept.stdout, "refs/loomatic/tmp/not-ours at "+tip[:12]+": kept: not a name lane makes") {
		t.Fatal(swept)
	}
	if left := gitOut(r.local, "for-each-ref", "--format=%(refname)", "refs/loomatic/"); left != BundleRefs+held+"\nrefs/loomatic/tmp/not-ours" {
		t.Fatal(left)
	}
	release()
	listed := w.lane([]string{"prune", "--json", "--repo", r.local})
	shown := map[string]any{}
	if err := json.Unmarshal([]byte(listed.stdout), &shown); err != nil || listed.code != 0 {
		t.Fatal(listed, err)
	}
	private, _ := shown["private_refs"].(map[string]any)
	if rows := anyList(private["refs"]); len(rows) != 2 || gitOut(r.local, "for-each-ref", "--format=%(refname)", "refs/loomatic/") != "refs/loomatic/tmp/not-ours" {
		t.Fatal(shown)
	}
	if refused := w.lane([]string{"prune", "--repo", w.base + "/nowhere"}); refused.code == 0 || !strings.Contains(refused.stderr, "is no Git checkout here") {
		t.Fatal(refused)
	}
}

func TestAPruneThereKeepsTheBundleRefOfAStartStillRunning(t *testing.T) {
	w, r := bundleWriter(t)
	unpushed(t, r.local)
	gate := w.base + "/gate"
	command := exec.Command(w.laneBin, startArgsOn("fix-x", r.clone, "--wt-branch", "feat/y", "--base", "feat/local")...)
	command.Dir = r.local
	command.Env = w.env(append(append([]string{"FAKE_WT_DIR=" + w.base}, bundleEnv...), "FAKE_WT_GATE="+gate)...)
	// A file, not a pipe: the lane's fake agent there may outlive the start and would hold a pipe's write end.
	out, err := os.Create(w.base + "/start.out")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	command.Stdout, command.Stderr = out, out
	output := func() string { return fileText(w.base + "/start.out") }
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	defer func() {
		os.WriteFile(gate, nil, 0o644)
		select {
		case <-done:
		case <-time.After(60 * time.Second):
			command.Process.Kill()
		}
	}()
	deadline := time.Now().Add(30 * time.Second)
	for !exists(gate+".reached") && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond) // sleep poll: until the gate is reached
	}
	ref := gitOut(r.clone, "for-each-ref", "--format=%(refname)", BundleRefs)
	if ref == "" {
		t.Fatal("no bundle ref while the start runs", output())
	}
	var pruned laneRun
	w.withConstants(map[string]any{"mux_lane.forwarding.MACHINE_LABEL": "box2"}, func() {
		pruned = w.lane([]string{"prune", "--repo", r.clone}, "XDG_STATE_HOME="+filepath.Dir(w.peer), "HOME="+w.peerHome)
	})
	if pruned.code != 0 || !strings.Contains(pruned.stdout, ref+" at ") || !strings.Contains(pruned.stdout, "kept: a running start holds it") ||
		gitOut(r.clone, "for-each-ref", "--format=%(refname)", BundleRefs) != ref {
		t.Fatal("a prune there removed the ref of a running start", pruned)
	}
	os.WriteFile(gate, nil, 0o644)
	select {
	case err := <-done:
		done <- err // for the deferred end
		if err != nil {
			t.Fatal(err, output())
		}
	case <-time.After(60 * time.Second):
		t.Fatal("the start never ended", output())
	}
	if left := gitOut(r.clone, "for-each-ref", "refs/loomatic/"); left != "" {
		t.Fatal("the start left its ref", left)
	}
}

func TestAPruneKeepsTheCoordinatorsBundleRefWhileItsBundleIsMade(t *testing.T) {
	osTest(t, "it starts a real child process (gitOut)")
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("GIT_ALLOW_PROTOCOL", "file")
	r := newBundleRepos(t, t.TempDir())
	unpushed(t, r.local)
	var during []*PrivateRef
	var sweepErr error
	kept := bundleRefMade
	bundleRefMade = func(repo, ref string) { during, sweepErr = SweepPrivateRefs(repo, false) }
	defer func() { bundleRefMade = kept }()
	bundle, err := MakeBaseBundle(r.local, "feat/y", "feat/local")
	if err != nil || bundle == nil || sweepErr != nil {
		t.Fatal(err, sweepErr)
	}
	if len(during) != 1 || !strings.HasPrefix(during[0].Ref, bundleTmpRefs) || during[0].Removed || during[0].Reason != "kept: a running start holds it" {
		t.Fatal("a prune removed the ref a bundle was being made of", during)
	}
	if left := gitOut(r.local, "for-each-ref", "refs/loomatic/"); left != "" {
		t.Fatal("the bundle's ref is left", left)
	}
	if locks, _ := filepath.Glob(filepath.Join(refLocksDir(), "*.lock")); len(locks) != 0 {
		t.Fatal("its lock file is left", locks)
	}
}

// A worker lane removes nothing on a saved machine, as it clones and sends .env files nowhere: only a root or a
// coordinator lane runs cleanup.
func TestALaneCleanupIsRefusedInsideAWorkerLane(t *testing.T) {
	w, local, commit := closedWriter(t)
	if fetched := w.fetch(local); fetched.code != 0 {
		t.Fatal(fetched)
	}
	refused := w.lane([]string{"cleanup", "fix-x", "--repo", local}, append(append([]string{}, gitEnv...), "LOOMATIC_LANE=worker")...)
	if refused.code == 0 || !strings.Contains(refused.stderr, "refused inside lane worker") ||
		!strings.Contains(refused.stderr, "removes left-behind worktrees on saved machines") {
		t.Fatal(refused)
	}
	w.kept(commit, refused)
}

// #581: a lane that ran here and was closed has nothing to clean up, which is no failure. A name nobody closed here (a
// typo), a lane that still runs, a filter that matches nothing and a record that cannot be read are.
func TestALaneCleanupOfALaneClosedHereExitsZero(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		e.lane("lane-a", "idle")
		e.updateStart("lane-a", func(data *jsonvalue.Object) { data.Set("generation", "0a1b") })
		refused := func(when, said string, argv ...string) {
			t.Helper()
			if code, out, errs := e.run(append([]string{"cleanup"}, argv...)...); code != 1 || out != "" || !strings.Contains(errs, said) {
				t.Errorf("%s: %d %q %q", when, code, out, errs)
			}
		}
		cleaned := func(when string) {
			t.Helper()
			if code, out, errs := e.run("cleanup", "lane-a"); code != 0 || errs != "" ||
				out != "lane-a ran on this machine and is closed: it left no worktree on another one; nothing removed\n" {
				t.Errorf("%s: %d %q %q", when, code, out, errs)
			}
		}
		refused("still open", "lane-a runs on this machine", "lane-a")
		if code, out, errs := e.run("close", "lane-a"); code != 0 {
			t.Fatal(out, errs)
		}
		cleaned("closed here")
		refused("a typo", "no lane lane-b on another machine and no left-behind record of it here", "lane-b")
		refused("a filter", "no left-behind record of lane-a matching", "lane-a", "--branch", "feat/x")
		for _, path := range []string{e.statePath("lane-a", ".lane"), PointerPath("lane-a"), PendingPath("lane-a"),
			LeftBehindDir() + "/0123.json"} {
			os.MkdirAll(filepath.Dir(path), 0o755)
			os.WriteFile(path, []byte("{half"), 0o644)
			refused("unreadable", path+" cannot be read", "lane-a")
			os.Remove(path)
		}
		cleaned("closed here, again")
	})
}
