package lane

// #407, PR 4 part A's review: every close of a lane on another machine leaves a record (wait and send
// --close-on-done too); a branch has one holder across machines (a lane running there, right after a supersede, a
// start not confirmed or in flight, a third machine), and every uncertainty (an unknown origin, an older target)
// refuses; what another machine reports is validated; a fetch takes the record of this clone's repository, is bounded
// and refuses a worktree a service, untracked files or a same-named lane work in.

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

const (
	otherOrigin     = "https://forge.invalid/acme/other.git"
	otherOriginName = "forge.invalid/acme/other"
	// tamperLane is a remote lane that rewrites its own answer with $TAMPER_SED: another machine's crafted trailer.
	tamperLane = "#!/bin/sh\nlane \"$@\" | sed -e \"$TAMPER_SED\"\n"
	fakeHave   = "0123456789abcdef0123456789abcdef01234567"
)

// closeOnDone settles fix-x's result (RESULT: done) and runs `wait fix-x --close-on-done` through run.
func closeOnDone(t *testing.T, base string, nameResult func(string, string) string, run func([]string, ...string) laneRun,
	extra ...string) laneRun {
	t.Helper()
	result := nameResult("fix-x", base+"/result.md")
	if sent := run([]string{"send", "fix-x", "go", "--no-wait"}, extra...); sent.code != 0 {
		t.Fatal(sent)
	}
	time.Sleep(1100 * time.Millisecond) // sleep mtime: a later mtime than the send's
	os.WriteFile(result, []byte("findings\nRESULT: done\n"), 0o644)
	return run([]string{"wait", "fix-x", "--foreground", "--timeout-min", "0.3", "--close-on-done"}, extra...)
}

// onlyRecord is the one left-behind record here, checked against its lane's machine, path, commit and origin.
func onlyRecord(t *testing.T, lanes, path string, commit any) map[string]any {
	t.Helper()
	records := leftBehindHere(t, lanes)
	if len(records) != 1 {
		t.Fatal(records)
	}
	record := records[0]
	for key, want := range map[string]any{"lane": "fix-x", "machine": "box2", "branch": "feat/x", "path": path,
		"commit": commit, "origin": fetchOriginName, "origin_known": true} {
		if record[key] != want {
			t.Errorf("%s: %v, want %v (%v)", key, record[key], want, record)
		}
	}
	return record
}

func TestAWaitCloseOnDoneOfAForwardedWriterLeavesARecordBeforeItsPointerGoes(t *testing.T) {
	w, local := fetchWriter(t)
	commit := commitIn(t, w.tree, "work")
	done := closeOnDone(t, w.base, w.nameResult, w.lane, gitEnv...)
	if done.code != 0 || !strings.Contains(done.stdout, "--close-on-done") || exists(w.lanes+"/fix-x/.meta/forward.json") {
		t.Fatal(done)
	}
	onlyRecord(t, w.lanes, w.tree, commit)
	if !exists(w.tree) || revOf(t, w.repo, "refs/heads/feat/x") != commit {
		t.Fatal("the close removed its worktree or branch there")
	}
	if fetched := w.fetch(local); fetched.code != 0 || revOf(t, local, "refs/heads/feat/x") != commit {
		t.Fatal(fetched)
	}
	here := w.lane([]string{"start", "fix-h", "--kind", "claude", "--cwd", local, "--wt-branch", "feat/x"},
		append([]string{"FAKE_WT_DIR=" + w.base + "/here"}, gitEnv...)...)
	if here.code == 0 || !strings.Contains(here.stderr, "is left on box2 by lane fix-x") {
		t.Fatal(here)
	}
}

func TestAWaitCloseOnDoneWhoseRecordCannotBeWrittenKeepsThePointer(t *testing.T) {
	w, _ := fetchWriter(t)
	commit := commitIn(t, w.tree, "work")
	os.WriteFile(w.lanes+"/.left-behind", []byte("not a directory\n"), 0o644)
	done := closeOnDone(t, w.base, w.nameResult, w.lane, gitEnv...)
	if !strings.Contains(done.stderr, "fix-x: its left-behind record could not be written") ||
		!strings.Contains(done.stderr, "its pointer stays; lane close fix-x writes it") || !exists(w.lanes+"/fix-x/.meta/forward.json") {
		t.Fatal(done)
	}
	os.Remove(w.lanes + "/.left-behind")
	closed := w.lane([]string{"close", "fix-x"}, gitEnv...) // gone there: its stale pointer goes, its record stays
	if !strings.Contains(closed.stdout, "its pointer here was stale") || exists(w.lanes+"/fix-x/.meta/forward.json") {
		t.Fatal(closed)
	}
	onlyRecord(t, w.lanes, w.tree, nil) // gone there before it said its commit
	if !exists(w.tree) || revOf(t, w.repo, "refs/heads/feat/x") != commit {
		t.Fatal("its worktree or branch there went")
	}
}

func TestARexHostWritersWaitCloseOnDoneLeavesARecord(t *testing.T) {
	r := newForwardedRex(t)
	repo, tree := r.tmp+"/box2-repo", r.tmp+"/wt-feat-x"
	gitRepo(t, repo, "")
	local := fetchRepos(t, repo, tree, r.tmp)
	writeScript(t, r.bin+"/wt", fakeWT)
	env := append([]string{"FAKE_AGENT_MODE=idle", "FAKE_WT_DIR=" + r.tmp, "FAKE_LOG=" + r.tmp + "/wt.log"}, gitEnv...)
	if started := r.lane([]string{"start", "fix-x", "--kind", "claude", "--machine", "box2", "--cwd", repo, "--wt-branch", "feat/x"}, env...); started.code != 0 {
		t.Fatal(started)
	}
	commit := commitIn(t, tree, "work")
	done := closeOnDone(t, r.tmp, r.nameResult, r.lane, env...)
	if done.code != 0 || !strings.Contains(done.stdout, "--close-on-done") || exists(r.lanes+"/fix-x/.meta/forward.json") {
		t.Fatal(done)
	}
	onlyRecord(t, r.lanes, tree, commit)
	if fetched := r.lane([]string{"fetch", "fix-x", "--repo", local}, env...); fetched.code != 0 || revOf(t, local, "refs/heads/feat/x") != commit {
		t.Fatal(fetched)
	}
}

// startHere is a start of feat/x in this machine's clone local.
func (w *forwardWriter) startHere(lane, local string) laneRun {
	w.t.Helper()
	return w.lane([]string{"start", lane, "--kind", "claude", "--cwd", local, "--wt-branch", "feat/x"},
		append([]string{"FAKE_WT_DIR=" + w.base + "/here-" + lane}, gitEnv...)...)
}

// refusedHere checks that a start of feat/x here was refused before it made anything, for said.
func (w *forwardWriter) refusedHere(lane string, done laneRun, said ...string) {
	w.t.Helper()
	if done.code == 0 || exists(w.lanes+"/"+lane+"/.meta/lane.json") || exists(w.base+"/here-"+lane) {
		w.t.Fatal(done)
	}
	for _, words := range append(said, "one holder per branch across machines") {
		if !strings.Contains(done.stderr, words) {
			w.t.Fatal(words, done)
		}
	}
}

// refusedThere checks that a start of feat/x forwarded to box2 was refused there before it made anything, for said.
func (w *forwardWriter) refusedThere(lane string, done laneRun, said ...string) {
	w.t.Helper()
	if done.code == 0 || exists(w.peer+"/"+lane+"/.meta/lane.json") || exists(w.lanes+"/"+lane+"/.meta/forward.json") {
		w.t.Fatal(done)
	}
	for _, words := range append(said, "one holder per branch across machines", "nothing was created there") {
		if !strings.Contains(done.stderr, words) {
			w.t.Fatal(words, done)
		}
	}
}

func TestALaneRunningOnAnotherMachineHoldsItsBranchAlsoRightAfterASupersede(t *testing.T) {
	w, local := fetchWriter(t)
	w.refusedHere("fix-h", w.startHere("fix-h", local), "--wt-branch feat/x of "+fetchOriginName+" is held on box2 by lane fix-x (in "+w.tree+")")
	if closed := w.lane([]string{"close", "fix-x"}, gitEnv...); closed.code != 0 {
		t.Fatal(closed)
	}
	again := w.writer("fix-y", false, gitEnv...) // its record superseded: the new lane's pointer holds the branch now
	if again.code != 0 || len(leftBehindHere(t, w.lanes)) != 0 {
		t.Fatal(again, leftBehindHere(t, w.lanes))
	}
	if pointer := readMap(t, w.lanes+"/fix-y/.meta/forward.json"); pointer["origin"] != fetchOriginName {
		t.Fatal("its pointer does not name its repository", pointer)
	}
	w.refusedHere("fix-g", w.startHere("fix-g", local), "is held on box2 by lane fix-y")
}

// holdFlightOf is a start of lane to machine in flight here, its entry held as a running attempt holds it.
func holdFlightOf(t *testing.T, lanes, lane, machine string) {
	t.Helper()
	os.MkdirAll(lanes+"/.admission", 0o755)
	path := fmt.Sprintf("%s/.admission/%s.1.abcd.json", lanes, lane)
	entry := map[string]any{"lane": lane, "pid": 1, "machine": machine, "t": nowSeconds(), "branch": "feat/x", "cwd": "/srv/repo"}
	writeJSONFile(t, path, entry)
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	if err != nil || syscall.Flock(fd, syscall.LOCK_EX) != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Close(fd); os.Remove(path) })
}

func TestAStartToAMachineIsRefusedWhileAThirdMachineHoldsItsBranch(t *testing.T) {
	osTest(t, "its process fixture (newForwardWriter) starts after its first statement")
	pointer := func(origin any) map[string]any {
		found := map[string]any{"machine": "box3", "backend": "herdr", "target": "me@box3", "pane_id": "w1:p9",
			"generation": "g3", "started": 1.0, "kind": "claude", "branch": "feat/x", "cwd": "/srv/wt-feat-x", "forwarded": 1.0}
		if origin != "none" {
			found["origin"] = origin
		}
		return found
	}
	for _, test := range []struct {
		name  string
		setup func(t *testing.T, w *forwardWriter)
		said  string
	}{
		{"a lane running there", func(t *testing.T, w *forwardWriter) {
			writeLaneJSON(t, w.lanes+"/fix-z/.meta/forward.json", pointer(fetchOriginName))
		}, "is held on box3 by lane fix-z (in /srv/wt-feat-x)"},
		{"a lane running there whose pointer predates its origin", func(t *testing.T, w *forwardWriter) {
			writeLaneJSON(t, w.lanes+"/fix-z/.meta/forward.json", pointer("none"))
		}, "is held on box3 by lane fix-z (in /srv/wt-feat-x) (its repository's origin is unknown there, so it may be this one)"},
		{"a start there not confirmed", func(t *testing.T, w *forwardWriter) {
			writeLaneJSON(t, w.lanes+"/fix-z/.meta/forward-pending.json", map[string]any{"machine": "box3", "backend": "herdr",
				"target": "me@box3", "nonce": strings.Repeat("cd", 16), "branch": "feat/x", "cwd": "/srv/repo", "pending": 1.0})
		}, "is held on box3 by the unconfirmed start of fix-z"},
		{"a start in flight to there", func(t *testing.T, w *forwardWriter) {
			holdFlightOf(t, w.lanes, "fix-z", "box3")
		}, "is held on box3 by the start of fix-z in flight"},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := newForwardWriter(t)
			local := fetchRepos(t, w.repo, w.tree, w.base)
			test.setup(t, w)
			w.refusedThere("fix-t", w.writer("fix-t", false, gitEnv...), "--wt-branch feat/x of "+fetchOriginName+" "+test.said)
			w.refusedHere("fix-h", w.startHere("fix-h", local), test.said)
		})
	}
	t.Run("a lane there of another repository", func(t *testing.T) {
		w := newForwardWriter(t)
		fetchRepos(t, w.repo, w.tree, w.base)
		writeLaneJSON(t, w.lanes+"/fix-z/.meta/forward.json", pointer(otherOriginName))
		if started := w.writer("fix-t", false, gitEnv...); started.code != 0 {
			t.Fatal(started)
		}
	})
}

func TestAStalePointerWithoutAnOriginLeavesARecordThatStillHoldsItsBranch(t *testing.T) {
	w, local := fetchWriter(t)
	path := w.lanes + "/fix-x/.meta/forward.json"
	pointer := readMap(t, path)
	delete(pointer, "origin") // a pointer written before its machine reported its origin
	writeJSONFile(t, path, pointer)
	os.RemoveAll(w.peer + "/fix-x") // the lane went on box2 without this machine
	if closed := w.lane([]string{"close", "fix-x"}, gitEnv...); !strings.Contains(closed.stdout, "its pointer here was stale") {
		t.Fatal(closed)
	}
	records := leftBehindHere(t, w.lanes)
	if len(records) != 1 || records[0]["origin"] != nil || records[0]["origin_known"] != false {
		t.Fatal(records)
	}
	w.refusedHere("fix-h", w.startHere("fix-h", local), "is left on box2 by lane fix-x",
		"(its repository's origin is unknown there, so it may be this one)",
		"start it there (--machine box2); lane fetch fix-x copies its commits here, the record keeps holding the branch")
}

func TestACloseThatEndsAfterANewStartThereWritesNoRecordOverItsPointer(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	writeLaneJSON(t, StateDir()+"/fix-y/.meta/forward.json", map[string]any{"machine": "box2", "backend": "herdr",
		"target": "me@box", "pane_id": "w1:p3", "generation": "g3", "branch": "feat/x", "cwd": "/srv/wt-feat-x",
		"origin": fetchOriginName})
	closed := jsonvalue.NewObject("machine", "box2", "backend", "herdr", "target", "me@box", "pane_id", "w1:p2",
		"generation", "g2", "branch", "feat/x", "cwd", "/srv/wt-feat-x", "origin", fetchOriginName)
	if err := LeaveBehind("fix-x", closed, nil); err != nil {
		t.Fatal(err)
	}
	if records := LeftBehind(); len(records) != 0 {
		t.Fatal("a record of fix-x next to fix-y's pointer there:", records)
	}
}

func TestATargetOnTheInterfaceBeforeHoldersIsRefusedAStart(t *testing.T) {
	f := newForward(t)
	// The branch is left on a third machine: the start carries that holder (start.holders), so it needs interface 4;
	// a start carrying none is still sent at 3 (TestABundledStartFailsClosedOnAMachineOfAnOlderInterfaceEitherWay).
	os.MkdirAll(f.lanes+"/.left-behind", 0o755)
	writeJSONFile(t, f.lanes+"/.left-behind/box3.json", map[string]any{"lane": "fix-x", "machine": "box3", "branch": "feat/y",
		"path": "/srv/wt-feat-y", "origin": nil, "origin_known": false, "commit": nil, "left": 1.0})
	f.withConstants(map[string]any{"mux_lane.forwarding.REMOTE_TOOL": "other-lane"}, func() {
		refused := f.lane(startArgsOn("fix-y", f.worktree, "--wt-branch", "feat/y"), "FAKE_INTERFACE=3")
		if refused.code != 1 || !strings.Contains(refused.stderr, "box2 speaks forwarding interface 3, this machine "+strconv.Itoa(ForwardInterface())+": sync the mux "+
			"component on box2") || exists(f.pendingPath("fix-y")) || exists(f.peer+"/fix-y") {
			t.Error(refused)
		}
	})
}

func TestAStartWhoseTargetReportsAnotherBranchIsNotTakenAsItsPointer(t *testing.T) {
	w := newForwardWriter(t)
	fetchRepos(t, w.repo, w.tree, w.base)
	writeScript(t, w.bin+"/tamper-lane", tamperLane)
	w.withConstants(map[string]any{"mux_lane.forwarding.REMOTE_TOOL": "tamper-lane"}, func() {
		done := w.writer("fix-x", false, append([]string{`TAMPER_SED=s|"branch": *"feat/x"|"branch":"main"|g`}, gitEnv...)...)
		if done.code == 0 || !strings.Contains(done.stderr, `fix-x on box2 reported branch 'main', not 'feat/x': its pointer is not written`) ||
			exists(w.lanes+"/fix-x/.meta/forward.json") || !exists(w.pendingPath("fix-x")) {
			t.Fatal(done)
		}
	})
}

func TestARecordTakesOnlyAValidCommitAndOriginFromItsMachineAndKeepsThePointersPath(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	pointer := jsonvalue.NewObject("machine", "box2", "backend", "herdr", "target", "me@box", "pane_id", "w1:p2",
		"generation", "g2", "branch", "feat/x", "cwd", "/srv/wt-feat-x", "origin", fetchOriginName)
	crafted := jsonvalue.NewObject("branch", "feat/x", "commit", "\x1b[31mnot a commit", "origin", "evil.invalid/a/b\x1b[0m",
		"path", "=/etc")
	if err := LeaveBehind("fix-x", pointer, crafted); err != nil {
		t.Fatal(err)
	}
	records := LeftBehind()
	if len(records) != 1 {
		t.Fatal(records)
	}
	record := records[0]
	if record.Value("commit") != nil || record.Str("origin") != fetchOriginName || record.Str("path") != "/srv/wt-feat-x" {
		t.Fatal(jsonvalue.Dump(record))
	}
}

func TestALeftBehindRecordNeverShadowsALaneRestartedThereUnderTheSameName(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	closed := jsonvalue.NewObject("machine", "box2", "backend", "herdr", "target", "me@box", "pane_id", "w1:p2",
		"generation", "g2", "branch", "feat/x", "cwd", "/srv/wt-feat-x", "origin", fetchOriginName)
	// fix-x restarted there in the same worktree since: its pointer is another instance (pane, generation).
	restarted := jsonvalue.NewObject("pane_id", "w1:p3", "generation", "g3", "branch", "feat/x", "cwd",
		"/srv/wt-feat-x", "origin", fetchOriginName)
	if err := WritePointer("fix-x", Target{"box2", "herdr", "me@box", false}, restarted, ""); err != nil {
		t.Fatal(err)
	}
	if err := LeaveBehind("fix-x", closed, nil); err != nil {
		t.Fatal(err)
	}
	if records := LeftBehind(); len(records) != 0 {
		t.Fatal("a record of the closed instance was written beside the restarted lane", records)
	}
	// The pointer being closed is itself still there (its record comes before DropPointer): the record is written.
	if err := WritePointer("fix-x", Target{"box2", "herdr", "me@box", false}, closed, ""); err != nil {
		t.Fatal(err)
	}
	if err := LeaveBehind("fix-x", closed, nil); err != nil {
		t.Fatal(err)
	}
	if records := LeftBehind(); len(records) != 1 || records[0].Str("generation") != "g2" {
		t.Fatal("the closing lane's own pointer stopped its record", records)
	}
	// A closing pointer whose identity cannot be told (SameIdentity fails on itself) is still taken for the one closing:
	// when unsure, the record is written.
	malformed := []struct {
		name, key string
		value     any
	}{
		{"an empty generation", "generation", ""},
		{"a null generation", "generation", nil},
		{"a null start", "started", nil},
		{"a pane that is no text", "pane_id", 7.0},
	}
	for _, item := range malformed {
		t.Run(item.name, func(t *testing.T) {
			t.Setenv("XDG_STATE_HOME", t.TempDir())
			pointer := jsonvalue.NewObject("machine", "box2", "backend", "herdr", "target", "me@box", "pane_id", "w1:p2",
				"branch", "feat/x", "cwd", "/srv/wt-feat-x", "origin", fetchOriginName)
			if item.key != "started" {
				pointer.Set("generation", "g2")
			}
			pointer.Set(item.key, item.value)
			if err := WritePointer("fix-x", Target{"box2", "herdr", "me@box", false}, pointer, ""); err != nil {
				t.Fatal(err)
			}
			if Pointer("fix-x") == nil {
				t.Fatal("the pointer is not one")
			}
			if err := LeaveBehind("fix-x", pointer, nil); err != nil {
				t.Fatal(err)
			}
			if records := LeftBehind(); len(records) != 1 || records[0].Str("branch") != "feat/x" {
				t.Fatal("a pointer of a malformed identity lost its record", records)
			}
		})
	}
}

func TestAFetchPassesOnlyTheCommitsThisMachineSentAsTheBundlesNegatives(t *testing.T) {
	w, local := fetchWriter(t)
	commit := commitIn(t, w.tree, "work")
	writeScript(t, w.bin+"/tamper-lane", tamperLane)
	w.withConstants(map[string]any{"mux_lane.forwarding.REMOTE_TOOL": "tamper-lane"}, func() {
		fetched := w.lane([]string{"fetch", "fix-x", "--repo", local}, append([]string{`TAMPER_SED=s|"haves": *\["|"haves":["` +
			fakeHave + `","|`}, gitEnv...)...)
		if fetched.code != 0 || revOf(t, local, "refs/heads/feat/x") != commit {
			t.Fatal(fetched)
		}
	})
	for _, argv := range w.sshArgvs() {
		if strings.Contains(strings.Join(argv, " "), fakeHave) {
			t.Fatal("a commit that machine made up reached the bundle", argv)
		}
	}
}

func TestAFetchRefusesAPointerWithABranchItDoesNotAccept(t *testing.T) {
	w, local := fetchWriter(t)
	path := w.lanes + "/fix-x/.meta/forward.json"
	pointer := readMap(t, path)
	pointer["branch"] = "feat/../main"
	writeJSONFile(t, path, pointer)
	before := len(w.sshArgvs())
	refused := w.fetch(local)
	if refused.code == 0 || !strings.Contains(refused.stderr, `names branch 'feat/../main' in `) ||
		!strings.Contains(refused.stderr, "which this does not accept; nothing fetched") || len(w.sshArgvs()) != before {
		t.Fatal(refused)
	}
}

// otherRepos makes box2's clone of otherOrigin with its worktree of feat/x at tree, and this machine's clone of it at
// local.
func otherRepos(t *testing.T, repo, tree, local string) {
	t.Helper()
	gitRepo(t, repo, "")
	gitIn(t, "-C", repo, "checkout", "-q", "-b", "main")
	commitIn(t, repo, "other one")
	gitIn(t, "-C", repo, "remote", "add", "origin", otherOrigin)
	gitIn(t, "-C", repo, "worktree", "add", "-q", "-b", "feat/x", tree)
	gitIn(t, "clone", "-q", repo, local)
	gitIn(t, "-C", local, "remote", "set-url", "origin", otherOrigin)
}

func TestTheSameLaneAndBranchLeftInTwoRepositoriesAreEachFetchable(t *testing.T) {
	w, local := fetchWriter(t)
	first := commitIn(t, w.tree, "work in repo")
	if closed := w.lane([]string{"close", "fix-x"}, gitEnv...); closed.code != 0 {
		t.Fatal(closed)
	}
	repo, tree, otherLocal := w.base+"/other", w.base+"/b/wt-feat-x", w.base+"/other-local"
	otherRepos(t, repo, tree, otherLocal)
	started := w.lane([]string{"start", "fix-x", "--kind", "claude", "--cwd", repo, "--wt-branch", "feat/x", "--machine", "box2"},
		append([]string{"FAKE_WT_DIR=" + w.base + "/b"}, gitEnv...)...)
	if started.code != 0 {
		t.Fatal(started)
	}
	second := commitIn(t, tree, "work in other")
	if closed := w.lane([]string{"close", "fix-x"}, gitEnv...); closed.code != 0 {
		t.Fatal(closed)
	}
	if records := leftBehindHere(t, w.lanes); len(records) != 2 {
		t.Fatal(records)
	}
	if fetched := w.fetch(local); fetched.code != 0 || revOf(t, local, "refs/heads/feat/x") != first {
		t.Fatal(fetched)
	}
	if fetched := w.fetch(otherLocal); fetched.code != 0 || revOf(t, otherLocal, "refs/heads/feat/x") != second {
		t.Fatal(fetched)
	}
	// The same lane, branch and repository in two places there: refused, each named, until --path picks one.
	for _, record := range leftBehindHere(t, w.lanes) {
		if record["origin"] == fetchOriginName {
			record["path"] = w.base + "/elsewhere/wt-feat-x"
			writeJSONFile(t, w.lanes+"/.left-behind/elsewhere.json", record)
		}
	}
	ambiguous := w.fetch(local)
	if ambiguous.code == 0 || !strings.Contains(ambiguous.stderr, "fix-x left feat/x behind in several places") ||
		!strings.Contains(ambiguous.stderr, "pass --machine M or --path P") {
		t.Fatal(ambiguous)
	}
	third := commitIn(t, w.tree, "more work")
	if chosen := w.fetch(local, "--path", w.tree); chosen.code != 0 || revOf(t, local, "refs/heads/feat/x") != third {
		t.Fatal(chosen)
	}
}

func TestAFetchIsBoundedAndBringsNothingOverSSHWhenItsCommitIsHereAlready(t *testing.T) {
	w, local := fetchWriter(t)
	tip := revOf(t, w.tree, "HEAD") // feat/x made from main, which this clone has
	created := w.fetch(local)
	if created.code != 0 || revOf(t, local, "refs/heads/feat/x") != tip {
		t.Fatal(created)
	}
	for _, argv := range w.sshArgvs() {
		if strings.Contains(strings.Join(argv, " "), "bundle create") {
			t.Fatal("a bundle came over SSH for a commit this clone has", argv)
		}
	}
	commitIn(t, w.tree, "work")
	w.withConstants(map[string]any{"mux_lane.fetching.BUNDLE_MAX_BYTES": 64.0}, func() {
		refused := w.fetch(local)
		if refused.code == 0 || !strings.Contains(refused.stderr, "the bundle of feat/x from box2 is over 64 bytes") ||
			!strings.Contains(refused.stderr, "nothing fetched") || revOf(t, local, "refs/heads/feat/x") != tip {
			t.Fatal(refused)
		}
	})
	leftovers, _ := filepath.Glob(filepath.Join(os.TempDir(), "lane-fetch-*"))
	for _, path := range leftovers {
		if info, err := os.Stat(path); err == nil && time.Since(info.ModTime()) < time.Minute {
			t.Error("a scratch directory stayed", path)
		}
	}
}

func TestALaneFetchRefusesAServiceUntrackedFilesItsStatusHidesAndASameNamedLaneInItsWorktree(t *testing.T) {
	osTest(t, "its process fixture (fetchWriter: newForwardWriter) starts in each subtest of its table")
	for _, test := range []struct {
		name  string
		setup func(t *testing.T, w *forwardWriter)
		said  string
	}{
		{"a running loomux-service there", func(t *testing.T, w *forwardWriter) {
			writeLaneJSON(t, filepath.Dir(w.peer)+"/herdr-service/dev.json", map[string]any{"cwd": w.tree,
				"command": []any{"pnpm", "dev"}, "runner_pid": detachedSleep(t), "token": "t1"})
		}, "loomux-service dev (herdr, running, detached"},
		{"untracked files its status hides", func(t *testing.T, w *forwardWriter) {
			gitIn(t, "-C", w.tree, "config", "status.showUntrackedFiles", "no")
			os.WriteFile(w.tree+"/draft.txt", []byte("half done\n"), 0o644)
		}, "has uncommitted changes (1 paths): commit them there first"},
		{"a lane of the same name there this machine has no pointer of", func(t *testing.T, w *forwardWriter) {
			os.Remove(w.lanes + "/fix-x/.meta/forward.json") // a record of fix-x left behind, another fix-x running there
			os.MkdirAll(w.lanes+"/.left-behind", 0o755)
			writeJSONFile(t, w.lanes+"/.left-behind/fix-x.json", map[string]any{"lane": "fix-x", "machine": "box2",
				"backend": "herdr", "target": "me@box", "origin": fetchOriginName, "origin_known": true, "branch": "feat/x",
				"path": w.tree, "commit": nil, "left": nowSeconds()})
		}, "lane fix-x works in " + "TREE"},
	} {
		t.Run(test.name, func(t *testing.T) {
			w, local := fetchWriter(t)
			commitIn(t, w.tree, "work one")
			if done := w.fetch(local); done.code != 0 {
				t.Fatal(done)
			}
			commitIn(t, w.tree, "work two")
			test.setup(t, w)
			before := revOf(t, local, "refs/heads/feat/x")
			refused := w.fetch(local)
			said := strings.NewReplacer("TREE", w.tree).Replace(test.said)
			shown := refused.stdout + refused.stderr
			if refused.code == 0 || !strings.Contains(shown, said) || !strings.Contains(shown, "nothing fetched") ||
				revOf(t, local, "refs/heads/feat/x") != before {
				t.Fatal(said, refused)
			}
		})
	}
}
