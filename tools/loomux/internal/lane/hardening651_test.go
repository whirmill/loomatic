package lane

// #651 hardening, in process on both fakes: a reroute's close and brief resend are bound to the instance they read
// (another generation of the name is never closed or prompted), a command forwarded here consumes its pointer's
// expectation at the point of mutation, a reroute never restarts a lane as another class, and the retained-checkout
// intent's state is monotonic.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// boundChain is a review role of a claude and a pi route (a reroute walks to the second) and an ops role of class read
// with the same two routes.
const boundChain = "[roles.review]\nclass = \"review\"\n\n[[roles.review.routes]]\nkind = \"claude\"\nmodel = \"claude-opus-5-5\"\n\n" +
	"[[roles.review.routes]]\nkind = \"pi\"\nmodel = \"openai-codex/gpt-6.2-sol\"\n\n" +
	"[roles.ops]\nclass = \"read\"\n\n[[roles.ops.routes]]\nkind = \"claude\"\nmodel = \"claude-opus-5-5\"\n\n" +
	"[[roles.ops.routes]]\nkind = \"pi\"\nmodel = \"openai-codex/gpt-6.2-sol\"\n"

// restoreReroute puts the reroute's close and start seams back after the test.
func restoreReroute(t *testing.T) {
	savedClose, savedStart := rerouteClose, rerouteStart
	t.Cleanup(func() { rerouteClose, rerouteStart = savedClose, savedStart })
}

func TestARerouteNeverClosesAnotherGenerationOfTheName(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks := e.logins()
		e.routing(boundChain)
		if code, out, errs := e.start(checks, "rev-b", "--role", "review", "--author", "google"); code != 0 {
			t.Fatal(code, out, errs)
		}
		restoreReroute(t)
		closeNow, startNow := rerouteClose, rerouteStart
		started := 0
		rerouteStart = func(p *parsed, args *StartArgs) (int, error) { started++; return startNow(p, args) }
		rerouteClose = func(args CloseArgs) (int, error) {
			// Between the reroute's read and its close the name was closed and started again: another generation.
			e.updateStart("rev-b", func(data *jsonvalue.Object) { data.Set("generation", "another-generation") })
			return closeNow(args)
		}
		e.fake.resetCalls()
		code, out, errs := e.run("reroute", "rev-b", "--reason", "a test")
		if code != 1 || !strings.Contains(out, "rev-b: not the instance this close is bound to (pane ") ||
			!strings.Contains(errs, "rev-b was not closed (above): nothing was restarted") || started != 0 ||
			len(e.calls("close_lane", "open_lane", "start_agent")) != 0 ||
			e.startRecord("rev-b").Str("generation") != "another-generation" {
			t.Errorf("%d %s%s; calls %v", code, out, errs, e.calls("close_lane", "open_lane", "start_agent"))
		}
	})
}

func TestARerouteResendsItsBriefOnlyToTheInstanceItStarted(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks := e.logins()
		e.routing(boundChain)
		if code, out, errs := e.start(checks, "rev-s", "--role", "review", "--author", "google"); code != 0 {
			t.Fatal(code, out, errs)
		}
		if code, out, errs := e.run("brief", "rev-s", "--task", briefTask(t, e.base), "--read-only"); code != 0 {
			t.Fatal(code, out, errs)
		}
		restoreReroute(t)
		startNow := rerouteStart
		rerouteStart = func(p *parsed, args *StartArgs) (int, error) {
			code, err := startNow(p, args)
			// After the restart, before its resend: the name is another instance again.
			e.updateStart("rev-s", func(data *jsonvalue.Object) { data.Set("generation", "another-generation") })
			return code, err
		}
		e.fake.resetCalls()
		code, out, errs := e.run("reroute", "rev-s", "--reason", "a test")
		if code == 0 || !strings.Contains(errs, "refused: rev-s: not the instance this send is bound to (pane ") ||
			len(e.calls("start_agent")) != 1 || len(e.calls("submit")) != 0 {
			t.Errorf("%d %s%s; calls %v", code, out, errs, e.calls("start_agent", "submit"))
		}
	})
}

// forwardedHere runs argv as a command another machine forwarded here, whose envelope expects lane's instance expected:
// (exit status, stdout, stderr).
func forwardedHere(t *testing.T, e *engine, lane string, expected *jsonvalue.Object, argv ...string) (int, string, string) {
	t.Helper()
	p := buildParser()
	if code, ok := p.top.Run(argv); !ok {
		t.Fatalf("exit %d", code)
	}
	saved, launcher, result := Forwarded, LauncherBackend, ForwardResult
	defer func() { Forwarded, LauncherBackend, ForwardResult = saved, launcher, result }()
	LauncherBackend = e.name
	Forwarded = &Envelope{Caller: jsonvalue.NewObject("machine", "mac", "pane", "w9:p1"),
		Expect: jsonvalue.NewObject(lane, expected)}
	ForwardResult = jsonvalue.NewObject()
	var out, errs strings.Builder
	keptOut, keptErr := stdout, stderr
	stdout, stderr = &out, &errs
	defer func() { stdout, stderr = keptOut, keptErr }()
	if argv[0] == "send" {
		return p.sendOrWait("send"), out.String(), errs.String()
	}
	code, err := p.dispatch(argv[0])
	if err != nil {
		errs.WriteString(errText(err))
		if code == 0 {
			code = 1
		}
	}
	return code, out.String(), errs.String()
}

// A close or send forwarded here acts on the instance its caller's pointer binds, checked at the point of mutation:
// a replacement made after the envelope's own check (staleLanes, before dispatch) is left alone.
func TestACommandForwardedHereConsumesItsExpectationAtTheMutation(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks := e.logins()
		if code, out, errs := e.start(checks, "lane-f", "--kind", "claude"); code != 0 {
			t.Fatal(code, out, errs)
		}
		expected := Expected(e.startRecord("lane-f"))
		e.updateStart("lane-f", func(data *jsonvalue.Object) { data.Set("generation", "another-generation") })
		e.fake.resetCalls()
		code, out, errs := forwardedHere(t, e, "lane-f", expected, "send", "lane-f", "hello", "--no-wait")
		if code == 0 || !strings.Contains(errs, "its start record is not the instance this send is bound to") ||
			len(e.calls("submit")) != 0 {
			t.Errorf("send: %d %s%s; calls %v", code, out, errs, e.fake.callList())
		}
		code, out, errs = forwardedHere(t, e, "lane-f", expected, "close", "lane-f")
		if code == 0 || !strings.Contains(out, "lane-f: its start record is not the instance this close is bound to") ||
			len(e.calls("close_lane")) != 0 || e.startRecord("lane-f").Str("generation") != "another-generation" {
			t.Errorf("close: %d %s%s; calls %v", code, out, errs, e.fake.callList())
		}
		// The instance it binds is closed as before.
		code, out, errs = forwardedHere(t, e, "lane-f", Expected(e.startRecord("lane-f")), "close", "lane-f")
		if code != 0 || len(e.calls("close_lane")) != 1 || e.startRecord("lane-f") != nil {
			t.Errorf("close of the bound instance: %d %s%s", code, out, errs)
		}
	})
}

// A lane here restarts here: its restart is --local (placement never decides it) and names no machine; the restart's
// start is the only one, after the close.
func TestARerouteOfALaneHereRestartsItHere(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks := e.logins()
		e.routing(boundChain)
		if code, out, errs := e.start(checks, "ops-l", "--role", "ops"); code != 0 {
			t.Fatal(code, out, errs)
		}
		restoreReroute(t)
		var restarted []*StartArgs
		rerouteClose = func(CloseArgs) (int, error) { return 0, nil }
		rerouteStart = func(_ *parsed, args *StartArgs) (int, error) { restarted = append(restarted, args); return 7, nil }
		code, out, errs := e.run("reroute", "ops-l", "--reason", "a test")
		if code != 7 || len(restarted) != 1 || !restarted[0].Local || restarted[0].Machine != "" ||
			restarted[0].BoundTarget != nil || restarted[0].BoundClass != ClassRead {
			t.Errorf("%d %s%s %+v", code, out, errs, restarted)
		}
	})
}

func TestARerouteNeverRestartsALaneAsAnotherClass(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks := e.logins()
		e.routing(boundChain)
		if code, out, errs := e.start(checks, "ops-c", "--role", "ops"); code != 0 {
			t.Fatal(code, out, errs)
		}
		before := jsonvalue.Dump(e.startRecord("ops-c"))
		e.routing(strings.Replace(boundChain, "class = \"read\"", "class = \"write\"", 1))
		e.fake.resetCalls()
		code, out, errs := e.run("reroute", "ops-c", "--reason", "a test")
		if code != 1 || !strings.Contains(errs, "ops-c started as class read, but role ops is of class write now") ||
			!strings.Contains(errs, "nothing was done") || len(e.calls("close_lane", "open_lane", "start_agent")) != 0 ||
			jsonvalue.Dump(e.startRecord("ops-c")) != before {
			t.Errorf("%d %s%s", code, out, errs)
		}
	})
}

// The intent of one start (its walk's attempts share it) only moves forward: unknown, then retained once a worktree
// is kept; a later attempt that touches nothing never downgrades it; only a lane that runs supersedes it.
func TestARetainedCheckoutIntentIsMonotonic(t *testing.T) {
	lanes := stateDirFixture(t)
	const id = "0123456789abcdef"
	path := intentPath("wr-m", id)
	if _, existed, err := noteIntent("wr-m", id, intentUnknown, jsonvalue.NewObject("branch", "feat/m", "repo", "/r")); err != nil ||
		existed {
		t.Fatal(existed, err)
	}
	if !strings.HasPrefix(path, lanes+"/.checkouts/wr-m/") || readJSON(path).Str("state") != intentUnknown {
		t.Fatal(path, readJSON(path))
	}
	noteIntent("wr-m", id, "", jsonvalue.NewObject("path", "/r/wt-m"))
	if written, _, err := noteIntent("wr-m", id, intentRetained, nil); err != nil || written.Str("state") != intentRetained {
		t.Fatal(written, err)
	}
	// a later attempt of the walk: written again before it touches anything, then failing before any checkout
	written, existed, err := noteIntent("wr-m", id, intentUnknown, nil)
	dropUntouched("wr-m", id)
	if err != nil || !existed || written.Str("state") != intentRetained || written.Value("attempts") != int64(2) ||
		readJSON(path).Str("path") != "/r/wt-m" {
		t.Fatal(written, err, readJSON(path))
	}
	// a fresh intent no attempt touched is dropped; one with a path is not
	noteIntent("wr-n", id, intentUnknown, jsonvalue.NewObject("branch", "feat/n"))
	dropUntouched("wr-n", id)
	if exists(intentPath("wr-n", id)) || !exists(path) {
		t.Fatal("dropUntouched")
	}
	if written, _, err := noteIntent("wr-m", id, intentLive, nil); err != nil || written != nil || exists(path) {
		t.Fatal(written, err)
	}
}

// swapClassOnce makes AsyncList (read between the start's class check and its final Plan) rewrite role ops to class
// write once: the table changed between the start's two reads of it.
func swapClassOnce(t *testing.T, e *engine) *int {
	t.Helper()
	saved := AsyncList
	t.Cleanup(func() { AsyncList = saved })
	swapped := 0
	AsyncList = func() bool {
		if swapped == 0 {
			e.routing(strings.Replace(boundChain, "class = \"read\"", "class = \"write\"", 1))
		}
		swapped++
		return false
	}
	return &swapped
}

// The class a start runs as is the one its checks read: a table rewritten between the class check and the final
// Plan is refused, a reroute's restart by its bound class and any other start as a changed table (#651).
func TestAStartRunsOnlyAsTheClassItsChecksRead(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks := e.logins()
		e.routing(boundChain)
		if code, out, errs := e.start(checks, "ops-t", "--role", "ops"); code != 0 {
			t.Fatal(code, out, errs)
		}
		swapped := swapClassOnce(t, e)
		e.fake.resetCalls()
		code, out, errs := e.run("reroute", "ops-t", "--reason", "a test")
		if code == 0 || *swapped != 1 || !strings.Contains(errs, "role ops is of class write now, not the class read its "+
			"lane started as: a reroute never restarts a lane as another class; nothing was started") ||
			len(e.calls("open_lane", "start_agent")) != 0 || e.startRecord("ops-t") != nil {
			t.Errorf("reroute: %d %s%s; calls %v", code, out, errs, e.calls("close_lane", "open_lane", "start_agent"))
		}
		e.routing(boundChain)
		swapped = swapClassOnce(t, e)
		code, out, errs = e.start(checks, "ops-u", "--role", "ops")
		if code == 0 || *swapped != 1 || !strings.Contains(errs, "role ops changed class while it was read (read, then "+
			"write): run the command again; nothing was started") || len(e.calls("open_lane", "start_agent")) != 0 ||
			e.startRecord("ops-u") != nil {
			t.Errorf("start: %d %s%s; calls %v", code, out, errs, e.fake.callList())
		}
	})
}

// reconciled is one reconcileIntents pass over lane's intents: how many are left and what it printed.
func reconciled(t *testing.T, lane string) (int, string) {
	t.Helper()
	var out strings.Builder
	kept := stdout
	stdout = &out
	defer func() { stdout = kept }()
	left, err := reconcileIntents(lane, "")
	if err != nil {
		t.Fatal(err)
	}
	return left, out.String()
}

// Cleanup drops an intent only on a proven absence of its checkout: a checkout it cannot look at (an ancestor it may
// not search) is kept and reported; once it is gone, the intent is dropped.
func TestCleanupDropsACheckoutIntentOnlyWhenItsCheckoutIsProvablyAbsent(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root searches any directory")
	}
	stateDirFixture(t)
	const id = "0123456789abcdef"
	locked := t.TempDir() + "/locked"
	tree := locked + "/wt-i"
	if err := os.MkdirAll(tree, 0o755); err != nil {
		t.Fatal(err)
	}
	noteIntent("wr-i", id, intentUnknown, jsonvalue.NewObject("branch", "feat/i", "repo", "/r", "path", tree))
	noteIntent("wr-i", id, intentRetained, nil)
	os.Chmod(locked, 0o000)
	t.Cleanup(func() { os.Chmod(locked, 0o755) })
	left, out := reconciled(t, "wr-i")
	if left != 1 || !exists(intentPath("wr-i", id)) || strings.Contains(out, "resolved") ||
		!strings.Contains(out, tree+" cannot be looked at (") || !strings.Contains(out, "--drop-intent "+id+"; kept") {
		t.Fatal(left, out)
	}
	os.Chmod(locked, 0o755)
	if !isDir(tree) {
		t.Fatal("the checkout was touched")
	}
	os.RemoveAll(tree)
	if left, out := reconciled(t, "wr-i"); left != 0 || exists(intentPath("wr-i", id)) ||
		!strings.Contains(out, "resolved: no checkout of it is there; dropped") {
		t.Fatal(left, out)
	}
}

// An intent whose path was never recorded (its start was killed before) is the live lane's once git finds its
// branch's worktree where that lane runs: resolved and dropped, not reported as a leftover.
func TestCleanupResolvesAnIntentWithoutAPathAsTheLiveLanesCheckout(t *testing.T) {
	osTest(t, "git makes a repository and a worktree of its branch")
	stateDirFixture(t)
	const id = "0123456789abcdef"
	base := t.TempDir()
	repo, tree := base+"/repo", base+"/wt-n"
	gitIn(t, "init", "-q", repo)
	commitIn(t, repo, "first")
	gitIn(t, "-C", repo, "worktree", "add", "-q", "-b", "feat/n", tree)
	noteIntent("wr-n", id, intentUnknown, jsonvalue.NewObject("branch", "feat/n", "repo", repo))
	record := StatePath("wr-n", ".lane")
	os.MkdirAll(filepath.Dir(record), 0o755)
	if err := os.WriteFile(record, []byte(`{"cwd": "`+tree+`", "pane_id": "w1:p1"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	left, out := reconciled(t, "wr-n")
	if left != 0 || exists(intentPath("wr-n", id)) ||
		!strings.Contains(out, "resolved: the checkout is the live lane wr-n's (pane w1:p1); dropped") || !isDir(tree) {
		t.Fatal(left, out)
	}
}

// removeIntent reports an intent it could not read again as not removed, never as gone.
func TestRemoveIntentKeepsAnIntentItCannotReadAgain(t *testing.T) {
	stateDirFixture(t)
	const id = "0123456789abcdef"
	written, _, err := noteIntent("wr-r", id, intentUnknown, jsonvalue.NewObject("branch", "feat/r", "path", "/r"))
	if err != nil {
		t.Fatal(err)
	}
	path := intentPath("wr-r", id)
	os.WriteFile(path, []byte("{not json"), 0o644)
	if why := removeIntent(intent{path: path, record: written}); why != "it cannot be read now" || !exists(path) {
		t.Fatal(why)
	}
}

// A bound close of a lane here never resolves a pending pointer: a start of the name forwarded to another machine
// after the bound instance was read (its record gone, its pending pointer written) is refused, neither resolved nor
// closed there, and nothing is restarted.
func TestABoundCloseNeverResolvesAPendingStartOfTheName(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks := e.logins()
		e.routing(boundChain)
		if code, out, errs := e.start(checks, "rev-p", "--role", "review", "--author", "google"); code != 0 {
			t.Fatal(code, out, errs)
		}
		restoreReroute(t)
		saved := boundChecked
		t.Cleanup(func() { boundChecked = saved })
		pending := `{"machine": "box2", "nonce": "` + strings.Repeat("ab", 16) + `", "branch": "feat/p"}`
		replaced := 0
		boundChecked = func(name string) {
			// Between the bound check and the pending pointer's read: closed here, started again on box2.
			replaced++
			os.Remove(StatePath(name, ".lane")) // in the running command's context (e.statePath would reset it)
			os.WriteFile(PendingPath(name), []byte(pending), 0o644)
		}
		startNow, started := rerouteStart, 0
		rerouteStart = func(p *parsed, args *StartArgs) (int, error) { started++; return startNow(p, args) }
		e.fake.resetCalls()
		code, out, errs := e.run("reroute", "rev-p", "--reason", "a test")
		if code != 1 || replaced != 1 || started != 0 || !strings.Contains(out, "rev-p: not the instance this close is "+
			"bound to (pane ") || !strings.Contains(out, "a start of the name forwarded to box2 is pending since it was "+
			"read; left untouched") || !strings.Contains(errs, "rev-p was not closed (above): nothing was restarted") ||
			fileText(PendingPath("rev-p")) != pending || len(e.calls("close_lane", "open_lane", "start_agent")) != 0 {
			t.Errorf("%d %s%s; calls %v", code, out, errs, e.fake.callList())
		}
	})
}

// The help of reroute and quota tells what a panel seat's reroute does since #651: a restart as a seat of its vendor.
func TestTheHelpTellsAPanelSeatReroutesAsASeatOfItsVendor(t *testing.T) {
	for _, command := range []string{"reroute", "quota"} {
		text := CommandHelp[command]
		if !strings.Contains(text, "seat restarts as a seat of its vendor") || strings.Contains(text, "seat is refused") ||
			strings.Contains(text, "seat's: a new one") {
			t.Errorf("%s: %s", command, text)
		}
	}
}

// A reroute keeps its brief fields only in the pointer of the instance it started, checked and written under the
// records lock: a replacement's pointer is never stamped with them.
func TestAReroutesBriefFieldsGoOnlyToThePointerOfItsInstance(t *testing.T) {
	stateDirFixture(t)
	path := PointerPath("fix-k")
	os.MkdirAll(filepath.Dir(path), 0o755)
	const replacement = `{"machine": "box2", "pane_id": "w1:p9", "generation": "another-generation"}`
	os.WriteFile(path, []byte(replacement), 0o644)
	bound := jsonvalue.NewObject("machine", "box2", "pane_id", "w1:p2", "generation", "the-restart")
	fields := jsonvalue.NewObject("brief", "/b.md", "brief_result", "/r.md")
	if kept, err := KeepBriefBound("fix-k", fields, bound); err != nil || kept || fileText(path) != replacement {
		t.Fatal(kept, err, fileText(path))
	}
	os.WriteFile(path, []byte(`{"machine": "box2", "pane_id": "w1:p2", "generation": "the-restart"}`), 0o644)
	if kept, err := KeepBriefBound("fix-k", fields, bound); err != nil || !kept || readJSON(path).Str("brief") != "/b.md" ||
		readJSON(path).Str("pane_id") != "w1:p2" {
		t.Fatal(kept, err, fileText(path))
	}
}

// A bound send (here: one forwarded here) checks its instance again at the submission itself, under the claim it
// holds through the submission: a replacement made after its early checks is refused, nothing submitted; a close of
// the name while it submits finds the lane owned and leaves it.
func TestABoundSendRechecksItsInstanceAtTheSubmission(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks := e.logins()
		if code, out, errs := e.start(checks, "lane-g", "--kind", "claude"); code != 0 {
			t.Fatal(code, out, errs)
		}
		expected := Expected(e.startRecord("lane-g"))
		saved := beforeBoundSubmit
		t.Cleanup(func() { beforeBoundSubmit = saved })
		replaced := 0
		beforeBoundSubmit = func(lane string) { // past the send's early checks, before its submission: replaced
			replaced++
			// in the running command's context (e.updateStart would reset it)
			UpdateRecord(StatePath(lane, ".lane"), func(data *jsonvalue.Object) bool {
				data.Set("generation", "another-generation")
				return true
			}, false, nil)
		}
		e.fake.resetCalls()
		code, out, errs := forwardedHere(t, e, "lane-g", expected, "send", "lane-g", "hello", "--no-wait")
		if code == 0 || replaced != 1 || !strings.Contains(errs, "its start record is not the instance this send is bound "+
			"to") || len(e.calls("submit")) != 0 {
			t.Errorf("replaced: %d %s%s; replaced %d, calls %v", code, out, errs, replaced, e.fake.callList())
		}
		beforeBoundSubmit = saved

		expected = Expected(e.startRecord("lane-g"))
		var closed string
		e.fake.onSubmit = func(lane, text string) (*string, string, string) {
			_, message, err := func() (bool, string, error) {
				var out strings.Builder
				kept := stdout
				stdout = &out
				defer func() { stdout = kept }()
				_, err := Close(CloseArgs{Names: []string{lane}, Force: true})
				return false, out.String(), err
			}()
			if closed = message; err != nil {
				closed += errText(err)
			}
			return e.fake.submit(lane, text)
		}
		e.fake.resetCalls()
		code, out, errs = forwardedHere(t, e, "lane-g", expected, "send", "lane-g", "hello", "--no-wait")
		e.fake.onSubmit = nil
		if code != 0 || len(e.calls("submit")) != 1 || len(e.calls("close_lane")) != 0 ||
			!strings.Contains(closed, "lane-g: another start or close owns this lane; left untouched") ||
			e.startRecord("lane-g").Str("generation") != "another-generation" {
			t.Errorf("close while submitting: %d %s%s; close said %q; calls %v", code, out, errs, closed, e.fake.callList())
		}
	})
}
