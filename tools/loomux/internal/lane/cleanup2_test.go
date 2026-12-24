package lane

// #407, PR 6 after its review: `lane cleanup` refuses whenever its machine cannot tell that nothing works in the
// worktree or that the path is that lane's worktree (a lane below its root, a multiplexer that cannot be asked, a link,
// a directory its repository does not list), takes no malformed answer, drops the record of a worktree removed by hand
// only once its branch's commits are known to be saved, and `lane prune` sweeps only the private refs lane names.

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// peerLane records a lane on box2 working in cwd (its pane the fake's live one, while no close hid it).
func (w *forwardWriter) peerLane(lane, cwd string, extra map[string]any) {
	w.t.Helper()
	os.MkdirAll(w.peer+"/"+lane+"/.meta", 0o755)
	record := map[string]any{"cwd": cwd, "pane_id": "w1:p2", "backend": "herdr", "workspace_id": "w1"}
	for key, value := range extra {
		record[key] = value
	}
	writeJSONFile(w.t, w.peer+"/"+lane+"/.meta/lane.json", record)
}

func TestALaneCleanupRefusesALaneThereBelowTheRootOrWhosePaneCannotBeTold(t *testing.T) {
	osTest(t, "its process fixture (closedWriter: newForwardWriter) starts in each subtest of its table")
	for _, test := range []struct {
		name  string
		setup func(t *testing.T, w *forwardWriter) []string
		said  string
	}{
		{"a live lane in a subdirectory", func(t *testing.T, w *forwardWriter) []string {
			os.Remove(w.base + "/gone") // the fake's mark of fix-x's closed pane: fix-s's is live
			os.MkdirAll(w.tree+"/sub", 0o755)
			w.peerLane("fix-s", w.tree+"/sub", nil)
			return nil
		}, "lane fix-s works in TREE on box2"},
		{"a lane whose multiplexer cannot list its panes", func(t *testing.T, w *forwardWriter) []string {
			w.peerLane("fix-s", w.tree, nil)
			return []string{"FAKE_PANE_LIST_FAIL=1"}
		}, "cannot tell whether lane fix-s still works in TREE on box2 (its herdr panes cannot be listed)"},
		{"a lane recorded below the root without a pane", func(t *testing.T, w *forwardWriter) []string {
			w.peerLane("fix-s", w.tree+"/sub", map[string]any{"pane_id": nil})
			return nil
		}, "cannot tell whether lane fix-s still works in TREE/sub on box2 (its record names no pane)"},
	} {
		t.Run(test.name, func(t *testing.T) {
			w, local, commit := closedWriter(t)
			if fetched := w.fetch(local); fetched.code != 0 {
				t.Fatal(fetched)
			}
			extra := test.setup(t, w)
			refused := w.lane([]string{"cleanup", "fix-x", "--repo", local}, append(extra, gitEnv...)...)
			said := strings.ReplaceAll(test.said, "TREE", w.tree)
			if refused.code == 0 || !strings.Contains(refused.stderr, said) || !strings.Contains(refused.stderr, "nothing removed") {
				t.Fatal(said, refused)
			}
			w.kept(commit, refused)
		})
	}
}

func TestARexHostCleanupRefusesALaneThereWhosePanesCannotBeListed(t *testing.T) {
	r := newRemoteRex(t)
	repo, tree := r.tmp+"/box2-repo", r.tmp+"/wt-feat-x"
	gitRepo(t, repo, "")
	local := fetchRepos(t, repo, tree, r.tmp)
	writeScript(t, r.bin+"/wt", fakeWT)
	env := append([]string{"FAKE_AGENT_MODE=idle", "FAKE_WT_DIR=" + r.tmp, "FAKE_LOG=" + r.tmp + "/wt.log"}, gitEnv...)
	if started := r.lane([]string{"start", "fix-rx", "--kind", "claude", "--machine", "box2", "--cwd", repo, "--wt-branch", "feat/x"}, env...); started.code != 0 {
		t.Fatal(started)
	}
	commitIn(t, tree, "work")
	if closed := r.lane([]string{"close", "fix-rx", "--force"}, env...); closed.code != 0 {
		t.Fatal(closed)
	}
	if fetched := r.lane([]string{"fetch", "fix-rx", "--repo", local}, env...); fetched.code != 0 {
		t.Fatal(fetched)
	}
	os.MkdirAll(r.peerLanes+"/fix-s/.meta", 0o755)
	writeJSONFile(t, r.peerLanes+"/fix-s/.meta/lane.json", map[string]any{"cwd": tree + "/src", "pane_id": "p9", "backend": "rex"})
	refused := r.lane([]string{"cleanup", "fix-rx", "--repo", local}, append([]string{"FAKE_REX_PEER_LS_FAIL=1"}, env...)...)
	if refused.code == 0 || !strings.Contains(refused.stderr, "cannot tell whether lane fix-s still works in "+tree+"/src on box2 (its rex "+
		"panes cannot be listed)") || !exists(tree) || len(leftBehindHere(t, r.lanes)) != 1 {
		t.Fatal(refused)
	}
}

// spoofOf is a directory beside the worktree with its tracked files and a .git file pointing at its Git directory:
// git takes it for that worktree, its repository does not list it.
func (w *forwardWriter) spoofOf() string {
	w.t.Helper()
	spoof := w.base + "/spoof"
	os.MkdirAll(spoof, 0o755)
	gitDir := gitTrimmed(w.t, w.tree, "rev-parse", "--absolute-git-dir")
	os.WriteFile(spoof+"/.git", []byte("gitdir: "+gitDir+"\n"), 0o644)
	for _, name := range strings.Fields(gitTrimmed(w.t, w.tree, "ls-files")) {
		data, _ := os.ReadFile(filepath.Join(w.tree, name))
		os.WriteFile(filepath.Join(spoof, name), data, 0o644)
	}
	return spoof
}

func TestALaneCleanupThereRefusesALinkAndADirectoryItsRepositoryDoesNotList(t *testing.T) {
	w, local, commit := closedWriter(t)
	if fetched := w.fetch(local); fetched.code != 0 {
		t.Fatal(fetched)
	}
	envDiverged(t, w)
	link := w.base + "/link-feat-x"
	if err := os.Symlink(w.tree, link); err != nil {
		t.Fatal(err)
	}
	spoof := w.spoofOf()
	os.WriteFile(spoof+"/.env", []byte("DATABASE_URL=postgres://dev\nSPOOF_KEY=1\n"), 0o600)
	pending := filepath.Join(w.peerHome, ".local/state/loomatic/env-pending")
	for _, test := range []struct{ path, said string }{
		{link, link + " on box2 is a link, never followed: nothing removed; the record is kept"},
		{spoof, spoof + " on box2 is not a linked worktree its repository " + realpath(w.repo) + " lists: nothing removed"},
	} {
		spec := map[string]any{"path": test.path, "branch": "feat/x", "remove": true, "commit": commit, "archive_env": true}
		refused := w.forwardedCleanup(spec)
		if refused.code == 0 || !strings.Contains(refused.stderr, test.said) {
			t.Fatal(test.said, refused)
		}
		if exists(pending) {
			t.Fatal("a refused cleanup archived .env files", test.path)
		}
		w.kept(commit, refused)
	}
}

// goneHere makes box2's sources root hold its clone (w.repo, as <root>/<owner>/repo), moves this machine's clone out
// of it, and removes the worktree there by hand: this machine's clone and the environment that finds box2's clone.
func (w *forwardWriter) goneHere(local string) (string, []string) {
	w.t.Helper()
	moved := w.t.TempDir() + "/here/local" // not two levels under the sources root: no second clone of the origin
	os.MkdirAll(filepath.Dir(moved), 0o755)
	if err := os.Rename(local, moved); err != nil {
		w.t.Fatal(err)
	}
	if err := os.RemoveAll(w.tree); err != nil {
		w.t.Fatal(err)
	}
	return moved, append(append([]string{}, gitEnv...), "SOURCES_ROOT="+filepath.Dir(w.base))
}

func TestALaneCleanupDropsTheRecordOfAWorktreeRemovedByHandOnlyWhenItsCommitsAreSaved(t *testing.T) {
	w, local, commit := closedWriter(t)
	if fetched := w.fetch(local); fetched.code != 0 {
		t.Fatal(fetched)
	}
	local, env := w.goneHere(local)
	done := w.lane([]string{"cleanup", "fix-x", "--repo", local}, env...)
	if done.code != 0 || !strings.Contains(done.stdout, "fix-x: the worktree was already gone: "+w.tree+" on box2; branch feat/x kept there "+
		"at "+commit[:12]+" (its commits are in feat/x in "+realpath(local)+"); its record here dropped") || len(leftBehindHere(t, w.lanes)) != 0 {
		t.Fatal(done)
	}
	if revOf(t, w.repo, "refs/heads/feat/x") != commit || strings.Contains(fileText(w.calls), " remove ") {
		t.Fatal("the branch there moved or wt remove ran", fileText(w.calls))
	}

	for _, test := range []struct {
		name  string
		fetch bool
		setup func(t *testing.T, v *forwardWriter)
		said  string
	}{
		{"its commits not here nor on origin", false, func(t *testing.T, v *forwardWriter) {},
			"feat/x on box2 is at COMMIT, and neither a branch or origin/* ref of LOCAL here nor origin there"},
		{"its branch deleted there too", true, func(t *testing.T, v *forwardWriter) {
			gitIn(t, "-C", v.repo, "worktree", "prune")
			gitIn(t, "-C", v.repo, "branch", "-q", "-D", "feat/x")
		}, "TREE is gone on box2 and so is its branch feat/x in REPO: whether its commits were saved cannot be told there"},
		{"its branch checked out elsewhere there", true, func(t *testing.T, v *forwardWriter) {
			gitIn(t, "-C", v.repo, "worktree", "prune")
			gitIn(t, "-C", v.repo, "worktree", "add", "-q", v.base+"/moved", "feat/x")
		}, "TREE is gone on box2, but its branch feat/x is checked out in BASE/moved there (moved?)"},
	} {
		t.Run(test.name, func(t *testing.T) {
			v, other, tip := closedWriter(t)
			if test.fetch {
				if fetched := v.fetch(other); fetched.code != 0 {
					t.Fatal(fetched)
				}
			}
			other, env := v.goneHere(other)
			test.setup(t, v)
			refused := v.lane([]string{"cleanup", "fix-x", "--repo", other}, env...)
			said := strings.NewReplacer("TREE", v.tree, "LOCAL", realpath(other), "COMMIT", tip[:12], "REPO", v.repo, "BASE", v.base).Replace(test.said)
			if refused.code == 0 || !strings.Contains(refused.stderr, said) || len(leftBehindHere(t, v.lanes)) != 1 {
				t.Fatal(said, refused)
			}
		})
	}
}

// cleanupRig is an in-process `lane cleanup` of fix-x: a state with fix-x's left-behind record (box2, feat/x, a
// networked origin), this machine's clone of that origin, and its machine's answers to each step from answer.
type cleanupRig struct {
	t                        *testing.T
	local, commit, path, rec string
	specs                    []*jsonvalue.Object
}

func newCleanupRig(t *testing.T) *cleanupRig {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("GIT_ALLOW_PROTOCOL", "file")
	t.Setenv("SOURCES_ROOT", "")
	local := gitRepo(t, t.TempDir()+"/local", fetchOrigin)
	gitIn(t, "-C", local, "checkout", "-q", "-b", "main")
	rig := &cleanupRig{t: t, local: local, commit: commitIn(t, local, "one"), path: "/srv/box2/wt-feat-x"}
	os.MkdirAll(LeftBehindDir(), 0o755)
	rig.rec = filepath.Join(LeftBehindDir(), "fix-x.json")
	writeJSONFile(t, rig.rec, map[string]any{"lane": "fix-x", "machine": "box2", "backend": "herdr", "target": "me@box",
		"branch": "feat/x", "path": rig.path, "origin": fetchOriginName, "origin_known": true, "left": 1.0})
	return rig
}

// answer is box2's answer to a step: the cleanup object it would send, with changes applied.
func (r *cleanupRig) answer(remove bool, changes map[string]any) *jsonvalue.Object {
	info := jsonvalue.NewObject("path", r.path, "branch", "feat/x", "commit", r.commit, "origin", fetchOriginName,
		"on_origin", false, "gone", false)
	if remove {
		info.Set("removed", true).Set("env", []any{})
	}
	for key, value := range changes {
		info.Set(key, value)
	}
	return info
}

// run is `lane cleanup fix-x --repo LOCAL` with box2 answering check and remove: its error and output.
func (r *cleanupRig) run(check, remove map[string]any) (error, string) {
	r.t.Helper()
	kept, out := cleanupCall, stdout
	var buffer bytes.Buffer
	stdout = &buffer
	defer func() { cleanupCall, stdout = kept, out }()
	cleanupCall = func(target Target, lane string, spec *jsonvalue.Object) (*jsonvalue.Object, int, error) {
		r.specs = append(r.specs, jsonvalue.DecodeObject(jsonvalue.Dump(spec)))
		if spec.Value("remove") == true {
			return r.answer(true, remove), 0, nil
		}
		return r.answer(false, check), 0, nil
	}
	_, err := Cleanup(CleanupArgs{Lane: "fix-x", Repo: r.local, RepoGiven: true})
	return err, buffer.String()
}

func TestALaneCleanupTakesNoMalformedAnswerFromItsMachine(t *testing.T) {
	osTest(t, "it starts a real child process (newCleanupRig)")
	elsewhere := strings.Repeat("1234abcd", 5) // a commit neither here nor on origin there
	for _, test := range []struct {
		name          string
		check, remove map[string]any
		removeAsked   bool
		said          string
	}{
		{"on_origin the string false", map[string]any{"commit": elsewhere, "on_origin": "false"}, nil, false,
			"box2 answered the cleanup of feat/x in /srv/box2/wt-feat-x with"},
		{"removed the string false", nil, map[string]any{"removed": "false"}, true,
			"box2 did not confirm the removal of /srv/box2/wt-feat-x; its record is kept here"},
		{"no origin there for a networked repository, --repo given", map[string]any{"origin": nil}, nil, false,
			"fix-x's repository on box2 has no network origin, LOCAL here has origin " + fetchOriginName},
		{"another path", map[string]any{"path": "/srv/box2/elsewhere"}, nil, false, "box2 answered the cleanup of feat/x"},
		{"another branch", map[string]any{"branch": "feat/y"}, nil, false, "box2 answered the cleanup of feat/x"},
		{"the removal of another path", nil, map[string]any{"path": "/srv/box2/elsewhere"}, true,
			"box2 did not confirm the removal of /srv/box2/wt-feat-x"},
		{"gone a string", nil, map[string]any{"gone": "yes"}, true, "box2 did not confirm the removal"},
	} {
		t.Run(test.name, func(t *testing.T) {
			rig := newCleanupRig(t)
			err, out := rig.run(test.check, test.remove)
			said := strings.ReplaceAll(test.said, "LOCAL", realpath(rig.local)) // git names the checkout by its real path (macOS: /private/var)
			if err == nil || !strings.Contains(errText(err), said) || !exists(rig.rec) {
				t.Fatal(said, err, out)
			}
			if asked := len(rig.specs) == 2; asked != test.removeAsked {
				t.Fatal("the removal asked:", asked, rig.specs)
			}
		})
	}
	rig := newCleanupRig(t)
	err, out := rig.run(nil, nil)
	if err != nil || !strings.Contains(out, "fix-x: removed the worktree /srv/box2/wt-feat-x on box2") || exists(rig.rec) {
		t.Fatal(err, out)
	}
	if len(rig.specs) != 2 || rig.specs[0].Str("origin") != fetchOriginName || rig.specs[1].Str("commit") != rig.commit {
		t.Fatal(rig.specs)
	}
}

func TestALaneCleanupRefusesWhileAStartOfThatLaneIsUnconfirmed(t *testing.T) {
	osTest(t, "it starts a real child process (newCleanupRig)")
	rig := newCleanupRig(t)
	os.MkdirAll(filepath.Dir(PendingPath("fix-x")), 0o755)
	writeJSONFile(t, PendingPath("fix-x"), map[string]any{"machine": "box2", "nonce": strings.Repeat("ab", 16), "branch": "feat/x"})
	err, out := rig.run(nil, nil)
	if err == nil || !strings.Contains(errText(err), "a start of fix-x on box2 is not confirmed yet: lane status resolves it") ||
		len(rig.specs) != 0 || !exists(rig.rec) {
		t.Fatal(err, out, rig.specs)
	}
	os.Remove(rig.rec)
	_, err = pickLeftBehind(recordPick{lane: "fix-x", nothing: "nothing fetched"})
	if err == nil || errText(err) != "a start of fix-x on box2 is not confirmed yet: lane status resolves it; nothing fetched" {
		t.Fatal(err)
	}
}

func TestDroppingARecordAlreadyGoneSaysSo(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	file := &leftBehindFile{path: filepath.Join(LeftBehindDir(), "gone.json"), record: jsonvalue.NewObject("lane", "fix-x")}
	if said := dropLeftBehind(file); said != "its record here was already dropped" {
		t.Fatal(said)
	}
}

func TestALanePruneKeepsNestedRefsUnderItsPrivateNamespaces(t *testing.T) {
	osTest(t, "it starts a real child process (gitOut)")
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	repo := gitRepo(t, t.TempDir()+"/repo", "")
	tip := commitIn(t, repo, "one")
	nested := []string{bundleTmpRefs + "beef/beef", BundleRefs + "abcdef/abc", bundleTmpRefs + "0123/0123/0123"}
	for _, ref := range append([]string{bundleTmpRefs + "dead"}, nested...) {
		gitIn(t, "-C", repo, "update-ref", ref, tip)
	}
	swept, err := SweepPrivateRefs(repo, false)
	if err != nil {
		t.Fatal(err)
	}
	reasons := map[string]string{}
	for _, found := range swept {
		reasons[found.Ref] = found.Reason
	}
	for _, ref := range nested {
		if !strings.HasPrefix(reasons[ref], "kept: not a name lane makes") || gitOut(repo, "rev-parse", "--verify", "-q", ref) != tip {
			t.Error(ref, reasons[ref])
		}
	}
	if reasons[bundleTmpRefs+"dead"] != "removed: no running start held it" {
		t.Error(reasons)
	}
}

func TestALanePruneJSONSaysWhenTheClonesPrivateRefsCouldNotBeListed(t *testing.T) {
	osTest(t, "it starts a real child process (commitIn)")
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	repo := gitRepo(t, t.TempDir()+"/repo", "")
	commitIn(t, repo, "one")
	os.WriteFile(filepath.Join(repo, ".git", "packed-refs"), []byte("not a packed ref\n"), 0o644)
	kept, keptErr := stdout, stderr
	var out, errOut bytes.Buffer
	stdout, stderr = &out, &errOut
	defer func() { stdout, stderr = kept, keptErr }()
	code, err := PruneCommand(30, false, true, repo, true)
	shown := map[string]any{}
	if jsonErr := json.Unmarshal(out.Bytes(), &shown); jsonErr != nil || err != nil || code != 1 {
		t.Fatal(code, err, jsonErr, out.String(), errOut.String())
	}
	private, _ := shown["private_refs"].(map[string]any)
	if text, _ := private["error"].(string); !strings.Contains(text, "packed-refs") {
		t.Fatal("a sweep that failed reads as a clean one", shown)
	}
}

// silentGit puts a git first on PATH that fails without a word for the subcommand failing and runs the real one
// otherwise.
func silentGit(t *testing.T, failing string) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	writeScript(t, bin+"/git", "#!/bin/sh\nfor a; do [ \"$a\" = "+failing+" ] && exit 1; done\nexec '"+real+"' \"$@\"\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestAFetchSaysAGitThatFailedSilentlyInsteadOfPanicking(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (silentGit)")
	noPanic := func(t *testing.T, call func() error) error {
		t.Helper()
		var err error
		func() {
			defer func() {
				if caught := recover(); caught != nil {
					t.Fatal("panicked:", caught)
				}
			}()
			err = call()
		}()
		return err
	}
	t.Run("rev-parse here", func(t *testing.T) {
		t.Setenv("XDG_STATE_HOME", t.TempDir())
		silentGit(t, "rev-parse")
		err := noPanic(t, func() error { _, err := Fetch(FetchArgs{Lane: "fix-x", Repo: t.TempDir()}); return err })
		if err == nil {
			t.Fatal("no refusal")
		}
	})
	t.Run("worktree list here", func(t *testing.T) {
		repo := gitRepo(t, t.TempDir()+"/repo", "")
		silentGit(t, "worktree")
		err := noPanic(t, func() error { _, err := checkedOutIn(repo, "feat/x"); return err })
		if err == nil || errText(err) != "git worktree list in "+repo+" failed: exit 1" {
			t.Fatal(err)
		}
	})
	t.Run("status there", func(t *testing.T) {
		repo := gitRepo(t, t.TempDir()+"/repo", "")
		gitIn(t, "-C", repo, "checkout", "-q", "-b", "feat/x")
		commitIn(t, repo, "one")
		silentGit(t, "status")
		kept := Forwarded
		Forwarded = &Envelope{Caller: jsonvalue.NewObject("machine", "mac"), Fetch: jsonvalue.NewObject("path", repo, "branch", "feat/x")}
		defer func() { Forwarded = kept }()
		err := noPanic(t, func() error { _, err := FetchThere("fix-x"); return err })
		if err == nil || !strings.Contains(errText(err), "failed: exit 1; nothing fetched") {
			t.Fatal(err)
		}
	})
}
