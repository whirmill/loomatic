package lane

// #679: a start forwarded to another machine that fails and keeps its worktree there (its trailer's checkout intent is
// retained or unknown) leaves a left-behind record here before its pending pointer goes, so `lane cleanup` here
// reports and resolves it, with the intent there. Both backends' process fixtures, Claude lanes.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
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
	seat             *seatSide // the same fixture with routing tables
	wtDir            string    // where its wt makes worktrees
}

func eachIntentSide(t *testing.T, body func(t *testing.T, k *intentSide)) {
	t.Run("herdr", func(t *testing.T) {
		w := newForwardWriter(t)
		body(t, &intentSide{t: t, lanes: w.lanes, peerLanes: w.peer, repo: w.repo, tree: w.tree,
			local: fetchRepos(t, w.repo, w.tree, w.base), bin: w.bin, constants: w.constants, run: w.lane,
			env: gitEnv, seat: herdrSeatSide(t, w.forward), wtDir: w.base})
	})
	t.Run("rex", func(t *testing.T) {
		r := newRemoteRex(t)
		repo, tree := gitRepo(t, r.tmp+"/box2-repo", ""), r.tmp+"/wt-feat-x"
		writeScript(t, r.bin+"/wt", fakeWT)
		body(t, &intentSide{t: t, lanes: r.lanes, peerLanes: r.peerLanes, repo: repo, tree: tree,
			local: fetchRepos(t, repo, tree, r.tmp), bin: r.bin, constants: r.constants, run: r.lane,
			env:  append([]string{"FAKE_AGENT_MODE=idle", "FAKE_LOG=" + r.tmp + "/wt.log"}, gitEnv...),
			seat: rexSeatSide(t, r), wtDir: r.tmp})
	})
}

func (k *intentSide) lane(args ...string) laneRun {
	k.t.Helper()
	return k.run(args, k.environ()...)
}

func (k *intentSide) environ(extra ...string) []string {
	return append(append([]string{"FAKE_WT_DIR=" + k.wtDir}, k.env...), extra...)
}

// linked has wt make and name its worktrees through a symlink.
func (k *intentSide) linked() {
	link := k.t.TempDir() + "/worktrees"
	if err := os.Symlink(k.wtDir, link); err != nil {
		k.t.Fatal(err)
	}
	k.wtDir = link
}

// fixedWT puts fakeWT back after brokenWT.
func (k *intentSide) fixedWT() { writeScript(k.t, k.bin+"/wt", fakeWT) }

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
		record["path"] != realpath(k.tree) || record["origin"] != fetchedOrigin(k.t, k.local) ||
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
			!strings.Contains(failed.stdout, "wr-k: its failed start left a checkout intent ("+state+") on box2 with no left-behind "+
				"record here (no worktree of it was found there, or that machine's lane is older): run lane cleanup wr-k on box2") {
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
	for _, test := range []struct{ name, state string }{{"retained", intentRetained}, {"unknown", intentUnknown}} {
		for _, linked := range []bool{false, true} {
			name := test.name
			if linked {
				name += " through a symlink"
			}
			t.Run(name, func(t *testing.T) {
				eachIntentSide(t, func(t *testing.T, k *intentSide) {
					if linked {
						k.linked()
					}
					again := k.fixedWT
					if test.state == intentRetained {
						again = k.busy()
					} else {
						k.brokenWT()
					}
					k.held(k.start("feat/x"), test.state)
					again()
					started := k.start("feat/x")
					if started.code != 0 || len(leftBehindHere(t, k.lanes)) != 0 ||
						readMap(t, k.lanes+"/wr-k/.meta/forward.json")["cwd"] != realpath(k.tree) ||
						strings.Contains(started.stdout, "left behind by the failed start") {
						t.Fatal(started, leftBehindHere(t, k.lanes))
					}
				})
			})
		}
	}
}

// A worktree another live lane works in is no checkout a failed start left (review B2): box2 does not place it, whoever
// started that lane, and when it cannot tell, neither.
func TestARemoteStartNeverRecordsAWorktreeAnotherLaneWorksIn(t *testing.T) {
	osTest(t, "the forwarding process fixtures of both backends")
	onBranch := func(k *intentSide) laneRun {
		return k.lane("start", "wr-a", "--kind", "claude", "--machine", "box2", "--cwd", k.repo, "--wt-branch", "feat/x")
	}
	inTree := func(k *intentSide) laneRun {
		return k.lane("start", "wr-a", "--kind", "claude", "--machine", "box2", "--cwd", k.tree)
	}
	for _, test := range []struct {
		name         string
		first        func(k *intentSide) laneRun
		known, found bool // this machine has the lane's pointer; the worktree is the one git lists (wt failed)
	}{{"another coordinator's", onBranch, false, false}, {"another coordinator's, found by git", onBranch, false, true},
		{"ours with no branch", inTree, true, false}, {"ours, found by git", onBranch, true, true}} {
		t.Run(test.name, func(t *testing.T) {
			eachIntentSide(t, func(t *testing.T, k *intentSide) {
				if first := test.first(k); first.code != 0 {
					t.Fatal(first)
				}
				if !test.known {
					os.RemoveAll(k.lanes + "/wr-a")
				}
				if test.found {
					k.brokenWT()
				}
				failed := k.start("feat/x")
				if failed.code == 0 || len(leftBehindHere(t, k.lanes)) != 0 || len(k.intentsThere("wr-k")) != 1 ||
					!strings.Contains(failed.stdout, "(its worktree is held by lane wr-a there): run lane cleanup wr-k on box2") {
					t.Fatal(failed, leftBehindHere(t, k.lanes))
				}
			})
		})
	}
	t.Run("a lane there cannot be read", func(t *testing.T) {
		eachIntentSide(t, func(t *testing.T, k *intentSide) {
			k.brokenWT()
			os.MkdirAll(k.peerLanes+"/wr-z/.meta", 0o755)
			os.WriteFile(k.peerLanes+"/wr-z/.meta/lane.json", []byte("{"), 0o644)
			failed := k.start("feat/x")
			if failed.code == 0 || len(leftBehindHere(t, k.lanes)) != 0 ||
				!strings.Contains(failed.stdout, "held by a lane whose state cannot be told there") {
				t.Fatal(failed, leftBehindHere(t, k.lanes))
			}
		})
	})
}

func TestACleanupDropsOnlyTheIntentOfItsLaneBranchAndPathThere(t *testing.T) {
	osTest(t, "the forwarding process fixtures of both backends")
	eachIntentSide(t, func(t *testing.T, k *intentSide) {
		release := k.busy()
		k.held(k.start("feat/x"), intentRetained)
		release()
		others := map[string]map[string]any{
			"wr-k/00000000000000a1":  {"branch": "feat/x", "path": k.tree + "-other"},       // another path's (gone too)
			"wr-k/00000000000000a2":  {"branch": "feat/other", "path": k.tree},              // another branch's
			"wr-k/00000000000000a3":  {"branch": "feat/x"},                                  // names no path
			"wr-k/00000000000000a6":  {"branch": "feat/x", "path": k.tree, "lane": "other"}, // its record names another lane
			"other/00000000000000a4": {"branch": "feat/x", "path": k.tree},                  // another lane's
		}
		spelled := k.t.TempDir() + "/up"
		os.Symlink(filepath.Dir(realpath(k.tree)), spelled)
		writeJSONFile(t, k.peerLanes+"/.checkouts/wr-k/00000000000000a5.json", map[string]any{"v": 1, "lane": "wr-k",
			"start_id": "00000000000000a5", "state": intentRetained, "repo": k.repo, "created": 1, "branch": "feat/x",
			"path": spelled + "/" + filepath.Base(k.tree)}) // the same worktree, through a symlink: dropped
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
		if done.code != 0 || exists(k.tree) || len(k.intentsThere("wr-k")) != 4 {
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
// ($KEPT_PATH; $DROP_FILE, when given, is removed meanwhile). Its later ones, by $LATER: "" are refused at their login
// before anything is made (with $LATER_INTENT in the answer); "lost" never run, with no answer; "ran" run, and their
// answer is lost. Any other command is the real lane's.
const keepingTarget = "#!/bin/sh\nline=$(cat)\ncase \"$line\" in\n*'\"argv\": [\"start\"'*)\n" +
	"  nonce=$(printf '%s\\n' \"$line\" | sed -n 's/^{\"interface\": [0-9]*, \"nonce\": \"\\([0-9a-f]*\\)\".*/\\1/p')\n" +
	"  if [ ! -e \"$TOUCHED_MARK\" ]; then : > \"$TOUCHED_MARK\"\n" +
	"    [ -z \"$DROP_FILE\" ] || rm -f \"$DROP_FILE\"\n" +
	"    echo 'lane start: came up on its quota error' >&2\n" +
	"    printf '\\036lane-forwarded {\"interface\": 4, \"code\": 1, \"startup_quota\": \"window\", \"records\": {}, \"quota\": [], " +
	"\"checkout_intent\": {\"start_id\": \"00000000000000b1\", \"state\": \"retained\", \"branch\": \"feat/x\", \"path\": \"%s\", " +
	"\"commit\": null, \"origin\": null}, \"nonce\": \"%s\"}\\n' \"$KEPT_PATH\" \"$nonce\"\n" +
	"  elif [ \"$LATER\" = lost ]; then echo 'the connection dropped' >&2\n" +
	"  elif [ \"$LATER\" = ran ]; then printf '%s\\n' \"$line\" | lane \"$@\" > /dev/null 2>&1; echo 'the connection dropped' >&2\n" +
	"  else\n    echo 'lane start: not logged in' >&2\n" +
	"    printf '\\036lane-forwarded {\"interface\": 4, \"code\": 1, \"created\": false, \"login_failed\": true, \"records\": {}, " +
	"%s\"quota\": [], \"nonce\": \"%s\"}\\n' \"$LATER_INTENT\" \"$nonce\"\n  fi\n  exit 1 ;;\nesac\n" +
	"printf '%s\\n' \"$line\" | exec lane \"$@\"\n"

// walk starts wr-k on box2 by its role's two routes, with keepingTarget answering the first as a start that kept path.
func (k *intentSide) walk(path string, extra ...string) laneRun {
	k.t.Helper()
	k.seat.tables(fallbackRoutes, peerRoutes)
	writeScript(k.t, k.bin+"/keeping-lane", keepingTarget)
	k.constants["mux_lane.forwarding.REMOTE_TOOL"] = "keeping-lane"
	defer delete(k.constants, "mux_lane.forwarding.REMOTE_TOOL")
	return k.seat.lane([]string{"start", "wr-k", "--role", "review", "--author", "other", "--cwd", k.repo, "--machine", "box2",
		"--wt-branch", "feat/x"}, k.environ(append([]string{"TOUCHED_MARK=" + k.t.TempDir() + "/touched", "KEPT_PATH=" + path},
		extra...)...)...)
}

func TestARemoteStartRemembersTheCheckoutAnEarlierAttemptOfItsWalkKept(t *testing.T) {
	osTest(t, "the forwarding process fixtures of both backends")
	const later = "\"checkout_intent\": {\"start_id\": \"00000000000000b1\", \"state\": \"unknown\", \"branch\": \"feat/x\", " +
		"\"path\": null, \"commit\": null, \"origin\": null"
	for _, test := range []struct {
		name  string
		extra []string
		held  bool
	}{{"said nothing of it later", nil, false}, {"named no worktree later", []string{"LATER_INTENT=" + later + "}, "}, false},
		{"held by another lane later", []string{"LATER_INTENT=" + later + ", \"held_by\": \"lane wr-a\"}, "}, true}} {
		t.Run(test.name, func(t *testing.T) {
			eachIntentSide(t, func(t *testing.T, k *intentSide) {
				failed := k.walk("/box2/wt-feat-x", test.extra...)
				records := leftBehindHere(t, k.lanes)
				if failed.code == 0 || !strings.Contains(failed.stderr, "not logged in") {
					t.Fatal(failed)
				}
				if test.held {
					if len(records) != 0 || !strings.Contains(failed.stdout, "held by lane wr-a there") {
						t.Fatal(failed, records)
					}
				} else if len(records) != 1 || records[0]["path"] != "/box2/wt-feat-x" || records[0]["intent"] != "00000000000000b1" {
					t.Fatal(failed, records)
				}
			})
		})
	}
	t.Run("its pending pointer gone meanwhile", func(t *testing.T) {
		eachIntentSide(t, func(t *testing.T, k *intentSide) {
			failed := k.walk("/box2/wt-feat-x", "DROP_FILE="+k.lanes+"/wr-k/.meta/forward-pending.json")
			if records := leftBehindHere(t, k.lanes); failed.code == 0 || len(records) != 1 || records[0]["machine"] != "box2" {
				t.Fatal(failed, records)
			}
		})
	})
}

// An earlier attempt's checkout is no leftover while a later one may run there (review B1): the pending pointer notes
// it, and its resolution writes the record only once no lane of the start is there.
func TestAnUnconfirmedRemoteStartRecordsAnEarlierCheckoutOnlyOnceItsLaneIsAbsent(t *testing.T) {
	osTest(t, "the forwarding process fixtures of both backends")
	for _, test := range []struct{ name, later string }{{"it never ran", "lost"}, {"it ran", "ran"}} {
		t.Run(test.name, func(t *testing.T) {
			eachIntentSide(t, func(t *testing.T, k *intentSide) {
				lost := k.walk(realpath(k.tree), "LATER="+test.later)
				pending := k.lanes + "/wr-k/.meta/forward-pending.json"
				if lost.code == 0 || !exists(pending) || len(leftBehindHere(t, k.lanes)) != 0 ||
					!strings.Contains(lost.stderr, "is not confirmed") || strings.Contains(lost.stdout, "left behind") {
					t.Fatal(lost, leftBehindHere(t, k.lanes))
				}
				if fetched := k.lane("fetch", "wr-k", "--repo", k.local); fetched.code == 0 ||
					!strings.Contains(fetched.stderr, "not confirmed") {
					t.Fatal(fetched)
				}
				told := k.lane("status", "--all")
				records, ran := leftBehindHere(t, k.lanes), exists(k.lanes+"/wr-k/.meta/forward.json")
				if exists(pending) || ran != (test.later == "ran") || (len(records) == 1) == ran {
					t.Fatal(told, records)
				}
				if !ran && (records[0]["path"] != realpath(k.tree) || !strings.Contains(told.stdout+told.stderr, "kept its worktree")) {
					t.Fatal(told, records)
				}
			})
		})
	}
}

// This machine's own guard (review B2): a lane with a pointer here in that worktree holds it, whatever branch its
// pointer names, though box2 placed the intent.
func TestALaneHereInTheWorktreeKeepsARemoteStartFromRecordingIt(t *testing.T) {
	osTest(t, "the forwarding process fixtures of both backends")
	eachIntentSide(t, func(t *testing.T, k *intentSide) {
		if first := k.lane("start", "wr-a", "--kind", "claude", "--machine", "box2", "--cwd", k.tree); first.code != 0 {
			t.Fatal(first)
		}
		failed := k.walk(realpath(k.tree))
		if failed.code == 0 || len(leftBehindHere(t, k.lanes)) != 0 ||
			!strings.Contains(failed.stdout, "(a lane with a pointer here works in its worktree)") {
			t.Fatal(failed, leftBehindHere(t, k.lanes))
		}
	})
}

// A worktree whose repository has no primary checkout to tell (a separate Git directory, a submodule) is not placed:
// `lane cleanup` always refuses one (review NB5).
func TestAReportedIntentPlacesNoCheckoutLaneCleanupAlwaysRefuses(t *testing.T) {
	osTest(t, "git repositories on disk")
	stateDirFixture(t)
	repo := realpath(t.TempDir()) + "/repo"
	gitIn(t, "init", "-q", "-b", "feat/s", "--separate-git-dir", t.TempDir()+"/store", repo)
	commitIn(t, repo, "one")
	said := reportedIntent(jsonvalue.NewObject("lane", "wr-s", "start_id", "0123456789abcdef", "state", intentUnknown,
		"branch", "feat/s", "repo", repo), "")
	if said.Value("path") != nil || said.Truthy("held_by") || intentPlaced(said) {
		t.Fatal(jsonvalue.Dump(said))
	}
}

func TestAForwardedCleanupRefusesWhatIsNoLaneName(t *testing.T) {
	stateDirFixture(t)
	saved := Forwarded
	defer func() { Forwarded = saved }()
	Forwarded = &Envelope{Payload: jsonvalue.NewObject("path", "/box2/wt", "branch", "feat/x")}
	if _, err := CleanupThere(".."); err == nil || !strings.Contains(errText(err), "is not a lane name") {
		t.Fatal(err)
	}
}
