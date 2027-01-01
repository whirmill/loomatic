package lane

// #679: a start forwarded to another machine that fails and keeps its worktree there (its trailer's checkout intent is
// retained or unknown) leaves a left-behind record here before its pending pointer goes, so `lane cleanup` here
// reports and resolves it, with the intent there. Both backends' process fixtures, Claude lanes.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// intentSide is one backend's fixture with a repository on box2 (feat/x checked out in tree) and its clone here.
type intentSide struct {
	t                *testing.T
	lanes, peerLanes string
	repo, tree       string // on box2
	local, bin       string
	constants        map[string]any
	run              func(args []string, extra ...string) laneRun
	env              []string
}

func eachIntentSide(t *testing.T, body func(t *testing.T, k *intentSide)) {
	t.Run("herdr", func(t *testing.T) {
		w := newForwardWriter(t)
		body(t, &intentSide{t: t, lanes: w.lanes, peerLanes: w.peer, repo: w.repo, tree: w.tree,
			local: fetchRepos(t, w.repo, w.tree, w.base), bin: w.bin, constants: w.constants, run: w.lane,
			env: append([]string{"FAKE_WT_DIR=" + w.base}, gitEnv...)})
	})
	t.Run("rex", func(t *testing.T) {
		r := newRemoteRex(t)
		repo, tree := gitRepo(t, r.tmp+"/box2-repo", ""), r.tmp+"/wt-feat-x"
		writeScript(t, r.bin+"/wt", fakeWT)
		body(t, &intentSide{t: t, lanes: r.lanes, peerLanes: r.peerLanes, repo: repo, tree: tree,
			local: fetchRepos(t, repo, tree, r.tmp), bin: r.bin, constants: r.constants, run: r.lane,
			env: append([]string{"FAKE_AGENT_MODE=idle", "FAKE_WT_DIR=" + r.tmp, "FAKE_LOG=" + r.tmp + "/wt.log"}, gitEnv...)})
	})
}

func (k *intentSide) lane(args ...string) laneRun {
	k.t.Helper()
	return k.run(args, k.env...)
}

func (k *intentSide) start(branch string) laneRun {
	k.t.Helper()
	return k.lane("start", "wr-k", "--kind", "claude", "--machine", "box2", "--cwd", k.repo, "--wt-branch", branch)
}

func (k *intentSide) cleanup() laneRun {
	k.t.Helper()
	return k.lane("cleanup", "wr-k", "--repo", k.local)
}

// busy has a loomux-job of box2 work in the worktree, so a start there fails after it took it; the returned func ends it.
func (k *intentSide) busy() func() {
	k.t.Helper()
	writeJob(k.t, filepath.Dir(k.peerLanes), "build", "someone", "running", "herdr", detachedSleep(k.t), "", 60,
		map[string]any{"cwd": k.tree})
	return func() { os.RemoveAll(filepath.Dir(k.peerLanes) + "/loomux-job") }
}

// brokenWT is a wt whose `switch` fails without naming a worktree; its `remove` is fakeWT's.
func (k *intentSide) brokenWT() {
	writeScript(k.t, k.bin+"/wt", strings.Replace(fakeWT, "branch=\"\"; prev=\"\"\n", "echo 'wt: broken' >&2; exit 1\n", 1))
}

// intentsThere are lane's intents on box2.
func (k *intentSide) intentsThere(lane string) []string {
	found, _ := filepath.Glob(k.peerLanes + "/.checkouts/" + lane + "/*.json")
	return found
}

// held is the one left-behind record here, of the failed start's intent in state; the start's pointers are gone.
func (k *intentSide) held(failed laneRun, state string) map[string]any {
	k.t.Helper()
	records := leftBehindHere(k.t, k.lanes)
	if failed.code == 0 || len(records) != 1 || exists(k.lanes+"/wr-k/.meta/forward-pending.json") ||
		exists(k.lanes+"/wr-k/.meta/forward.json") || len(k.intentsThere("wr-k")) != 1 {
		k.t.Fatal(failed, records, k.intentsThere("wr-k"))
	}
	record, id := records[0], strings.TrimSuffix(filepath.Base(k.intentsThere("wr-k")[0]), ".json")
	if record["lane"] != "wr-k" || record["machine"] != "box2" || record["branch"] != "feat/x" ||
		realpath(record["path"].(string)) != realpath(k.tree) || record["origin"] != fetchedOrigin(k.t, k.local) ||
		record["origin_known"] != true || record["commit"] != revOf(k.t, k.repo, "refs/heads/feat/x") ||
		record["intent"] != id || record["intent_state"] != state {
		k.t.Fatal(record)
	}
	if !strings.Contains(failed.stdout, "left behind by the failed start: wr-k: feat/x at ") ||
		!strings.Contains(failed.stdout, "(checkout intent "+id+", "+state+"); lane cleanup wr-k removes it there") {
		k.t.Fatal(failed)
	}
	return record
}

// fetchedOrigin is the normalized origin of the clone at path.
func fetchedOrigin(t *testing.T, path string) string {
	t.Helper()
	origin, _ := localOrigin(path)
	if origin == "" {
		t.Fatal("no origin")
	}
	return origin
}

// resolved cleans up here: the worktree, its record and its intent there go; the branch stays.
func (k *intentSide) resolved() {
	k.t.Helper()
	commit := revOf(k.t, k.repo, "refs/heads/feat/x")
	done := k.cleanup()
	if done.code != 0 || exists(k.tree) || len(leftBehindHere(k.t, k.lanes)) != 0 || len(k.intentsThere("wr-k")) != 0 ||
		revOf(k.t, k.repo, "refs/heads/feat/x") != commit ||
		!strings.Contains(done.stdout, "wr-k: removed the worktree ") {
		k.t.Fatal(done, k.intentsThere("wr-k"))
	}
}

func TestARemoteStartsRetainedCheckoutIsHeldHereUntilLaneCleanup(t *testing.T) {
	osTest(t, "the forwarding process fixtures of both backends")
	eachIntentSide(t, func(t *testing.T, k *intentSide) {
		release := k.busy()
		k.held(k.start("feat/x"), intentRetained)
		if listed := k.lane("prune"); !strings.Contains(listed.stdout, "by a start that failed (checkout intent ") {
			t.Fatal(listed)
		}
		if refused := k.cleanup(); refused.code == 0 || !strings.Contains(refused.stderr, "loomux-job build") ||
			!exists(k.tree) || len(leftBehindHere(t, k.lanes)) != 1 || len(k.intentsThere("wr-k")) != 1 {
			t.Fatal("a cleanup that cannot remove the worktree keeps its record and its intent", refused)
		}
		release()
		k.resolved()
	})
}

func TestARemoteStartsUnknownCheckoutIsHeldHereWhenItsWorktreeIsFoundThere(t *testing.T) {
	osTest(t, "the forwarding process fixtures of both backends")
	eachIntentSide(t, func(t *testing.T, k *intentSide) {
		k.brokenWT()
		k.held(k.start("feat/x"), intentUnknown)
		k.resolved() // the intent there took the path found, so the cleanup matched it
	})
}

// strippingTarget is a saved machine's lane older than #679: the real one, its intent without commit and origin.
const strippingTarget = "#!/bin/bash\nset -o pipefail\nlane \"$@\" | sed -E '/checkout_intent/s/,\"(commit|origin)\":" +
	"(\"[^\"]*\"|null)//g'\n"

func TestARemoteStartsCheckoutNotFoundThereLeavesNoRecordAndNamesTheCleanupThere(t *testing.T) {
	osTest(t, "the forwarding process fixtures of both backends")
	check := func(t *testing.T, k *intentSide, failed laneRun, state string) {
		t.Helper()
		if failed.code == 0 || len(leftBehindHere(t, k.lanes)) != 0 || len(k.intentsThere("wr-k")) != 1 ||
			exists(k.lanes+"/wr-k/.meta/forward-pending.json") ||
			!strings.Contains(failed.stdout, "wr-k: its failed start left a checkout intent ("+state+") on box2, with no worktree "+
				"this can record") || !strings.Contains(failed.stdout, "run lane cleanup wr-k on box2") {
			t.Fatal(failed, leftBehindHere(t, k.lanes))
		}
	}
	t.Run("no worktree", func(t *testing.T) {
		eachIntentSide(t, func(t *testing.T, k *intentSide) {
			k.brokenWT()
			check(t, k, k.start("feat/none"), intentUnknown)
		})
	})
	t.Run("the primary checkout", func(t *testing.T) {
		eachIntentSide(t, func(t *testing.T, k *intentSide) {
			k.brokenWT()
			check(t, k, k.start("main"), intentUnknown)
		})
	})
	t.Run("an older target", func(t *testing.T) {
		eachIntentSide(t, func(t *testing.T, k *intentSide) {
			k.busy()
			writeScript(t, k.bin+"/older-lane", strippingTarget)
			k.constants["mux_lane.forwarding.REMOTE_TOOL"] = "older-lane"
			check(t, k, k.start("feat/x"), intentRetained)
		})
	})
}

func TestARemoteStartThatRunsLeavesNoRecordAndReplacesTheFailedOnes(t *testing.T) {
	osTest(t, "the forwarding process fixtures of both backends")
	eachIntentSide(t, func(t *testing.T, k *intentSide) {
		release := k.busy()
		k.held(k.start("feat/x"), intentRetained)
		release()
		started := k.start("feat/x")
		if started.code != 0 || len(leftBehindHere(t, k.lanes)) != 0 || !exists(k.lanes+"/wr-k/.meta/forward.json") ||
			strings.Contains(started.stdout, "left behind by the failed start") {
			t.Fatal(started, leftBehindHere(t, k.lanes))
		}
	})
}

func TestACleanupDropsOnlyTheIntentOfItsLaneBranchAndPathThere(t *testing.T) {
	osTest(t, "the forwarding process fixtures of both backends")
	eachIntentSide(t, func(t *testing.T, k *intentSide) {
		release := k.busy()
		k.held(k.start("feat/x"), intentRetained)
		release()
		others := map[string]map[string]any{
			"wr-k/00000000000000a1":  {"branch": "feat/x", "path": k.tree + "-other"}, // another path's (gone too)
			"wr-k/00000000000000a2":  {"branch": "feat/other", "path": k.tree},        // another branch's
			"wr-k/00000000000000a3":  {"branch": "feat/x"},                            // names no path
			"other/00000000000000a4": {"branch": "feat/x", "path": k.tree},            // another lane's
		}
		for name, fields := range others {
			lane, id, _ := strings.Cut(name, "/")
			record := map[string]any{"v": 1, "lane": lane, "start_id": id, "state": intentRetained, "repo": k.repo, "created": 1}
			for key, value := range fields {
				record[key] = value
			}
			os.MkdirAll(k.peerLanes+"/.checkouts/"+lane, 0o755)
			writeJSONFile(t, k.peerLanes+"/.checkouts/"+name+".json", record)
		}
		done := k.cleanup()
		if done.code != 0 || exists(k.tree) || len(k.intentsThere("wr-k")) != 3 {
			t.Fatal(done, k.intentsThere("wr-k"))
		}
		for name := range others {
			if !exists(k.peerLanes + "/.checkouts/" + name + ".json") {
				t.Error("dropped", name)
			}
		}
	})
}

func TestARemoteStartWhoseRecordCannotBeWrittenKeepsItsPendingPointerUntilItCan(t *testing.T) {
	osTest(t, "the forwarding process fixtures of both backends")
	eachIntentSide(t, func(t *testing.T, k *intentSide) {
		k.busy()
		blocked := k.lanes + "/.left-behind"
		os.MkdirAll(k.lanes, 0o755)
		os.WriteFile(blocked, nil, 0o644) // no directory can be made there
		failed := k.start("feat/x")
		pending := k.lanes + "/wr-k/.meta/forward-pending.json"
		if failed.code == 0 || !exists(pending) || !strings.Contains(failed.stderr, "its left-behind record could not be written") {
			t.Fatal(failed)
		}
		if still := k.lane("status", "--all"); !exists(pending) {
			t.Fatal("dropped with no record", still)
		}
		os.Remove(blocked)
		told := k.lane("status", "--all")
		records := leftBehindHere(t, k.lanes)
		if exists(pending) || len(records) != 1 || records[0]["intent_state"] != intentRetained ||
			!strings.Contains(told.stdout+told.stderr, "made no lane there but kept its worktree") {
			t.Fatal(told, records)
		}
	})
}

// keepingTarget is a saved machine's lane whose first start fails on a quota error with its worktree kept
// ($KEPT_PATH), and whose later ones are refused at their login before anything is made, with no intent to say.
const keepingTarget = "#!/bin/sh\nline=$(cat)\ncase \"$line\" in\n*'\"argv\": [\"start\"'*)\n" +
	"  nonce=$(printf '%s\\n' \"$line\" | sed -n 's/^{\"interface\": [0-9]*, \"nonce\": \"\\([0-9a-f]*\\)\".*/\\1/p')\n" +
	"  if [ ! -e \"$TOUCHED_MARK\" ]; then : > \"$TOUCHED_MARK\"\n" +
	"    echo 'lane start: came up on its quota error' >&2\n" +
	"    printf '\\036lane-forwarded {\"interface\": 4, \"code\": 1, \"startup_quota\": \"window\", \"records\": {}, \"quota\": [], " +
	"\"checkout_intent\": {\"start_id\": \"00000000000000b1\", \"state\": \"retained\", \"branch\": \"feat/q\", \"path\": \"%s\", " +
	"\"commit\": null, \"origin\": null}, \"nonce\": \"%s\"}\\n' \"$KEPT_PATH\" \"$nonce\"\n  else\n" +
	"    echo 'lane start: not logged in' >&2\n" +
	"    printf '\\036lane-forwarded {\"interface\": 4, \"code\": 1, \"created\": false, \"login_failed\": true, \"records\": {}, " +
	"\"quota\": [], \"nonce\": \"%s\"}\\n' \"$nonce\"\n  fi\n  exit 1 ;;\nesac\nprintf '%s\\n' \"$line\" | exec lane \"$@\"\n"

func TestARemoteStartRemembersTheCheckoutAnEarlierAttemptOfItsWalkKept(t *testing.T) {
	osTest(t, "the forwarding process fixtures of both backends")
	eachSeatSide(t, func(t *testing.T, s *seatSide) {
		s.tables(fallbackRoutes, peerRoutes)
		base := t.TempDir()
		writeScript(t, s.bin+"/keeping-lane", keepingTarget)
		s.withConstants(map[string]any{"mux_lane.forwarding.REMOTE_TOOL": "keeping-lane"}, func() {
			failed := s.lane([]string{"start", "rev-q", "--role", "review", "--author", "other", "--cwd", s.cwd, "--machine", "box2",
				"--wt-branch", "feat/q"}, "TOUCHED_MARK="+base+"/touched", "KEPT_PATH=/box2/wt-feat-q")
			records := leftBehindHere(t, s.lanes)
			if failed.code == 0 || !strings.Contains(failed.stderr, "not logged in") || len(records) != 1 ||
				records[0]["path"] != "/box2/wt-feat-q" || records[0]["intent"] != "00000000000000b1" {
				t.Fatal(failed, records)
			}
		})
	})
}
