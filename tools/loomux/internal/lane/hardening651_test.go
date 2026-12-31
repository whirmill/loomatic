package lane

// #651 hardening, in process on both fakes: a reroute's close and brief resend are bound to the instance they read
// (another generation of the name is never closed or prompted), a command forwarded here consumes its pointer's
// expectation at the point of mutation, a reroute never restarts a lane as another class, and the retained-checkout
// intent's state is monotonic.

import (
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// boundChain is a review role of a claude and a pi route (a reroute walks to the second) and an ops role of class read
// with the same two routes.
const boundChain = "[[roles.review.routes]]\nkind = \"claude\"\nmodel = \"claude-opus-5-5\"\n\n" +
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
