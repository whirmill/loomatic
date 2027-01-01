package lane

// #479, PR #513's review: the no-net line once per command (a reroute that resends the brief), on a send made while a
// wait delivered the outcome before, on a machine or wait that did not answer, never leaked from an earlier watch in
// the process, not covered by a settling --mine watch; never when no gap opens (a settled wait or watch, an
// owner-facing start); a --mine watch's timeout; keyed on the caller's backend, not the lane's.

import (
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

const noNetMark = "runs no hook on a lane's state"

// noNetCount checks out has the line want times ("" lane: the caller's lanes) where the backend has no hook, never
// where it has one.
func noNetCount(t *testing.T, step, backend, out, lane string, want int) {
	t.Helper()
	if shared.HasCapability(backend, shared.PaneStateHook) {
		want = 0
	}
	if got := strings.Count(out, noNetMark); got != want || (want > 0 && !strings.Contains(out, noNetLine(lane))) {
		t.Errorf("%s on %s: %d gap lines, want %d:\n%s", step, backend, got, want, out)
	}
}

// rerouteScene is a backend's fixture as the reroute scenario drives it.
type rerouteScene struct {
	lane    func(args []string, extra ...string) laneRun
	cwd     string
	task    string
	backend string
}

const rerouteNoNetTable = "[roles.review]\nclass = \"review\"\n\n[[roles.review.routes]]\nkind = \"claude\"\nmodel = \"claude-opus-5-5\"\n\n" +
	"[[roles.review.routes]]\nkind = \"codex\"\nmodel = \"gpt-6.2-sol\"\n"

// rerouteNoNet: a briefed lane rerouted (it restarts, then resends its brief with --no-wait) says the gap once.
func rerouteNoNet(t *testing.T, s rerouteScene, env ...string) {
	t.Helper()
	if started := s.lane([]string{"start", "rev-g", "--role", "review", "--author", "other", "--cwd", s.cwd}, env...); started.code != 0 {
		t.Fatal(started)
	}
	os.WriteFile(s.task, []byte(rerouteTask), 0o644)
	if brief := s.lane([]string{"brief", "rev-g", "--task", s.task, "--read-only"}, env...); brief.code != 0 {
		t.Fatal(brief)
	}
	done := s.lane([]string{"reroute", "rev-g", "--reason", "test"}, env...)
	if done.code != 0 || !strings.Contains(done.stdout, "sent (--no-wait)") {
		t.Fatal(done)
	}
	noNetCount(t, "reroute", s.backend, done.stdout, "rev-g", 1)
}

func TestARexRerouteSaysTheNoNetGapOnce(t *testing.T) {
	f := newRexFixture(t)
	config := f.tmp + "/config"
	os.MkdirAll(config+"/loomux", 0o755)
	os.WriteFile(config+"/loomux/routing.toml", []byte(rerouteNoNetTable), 0o644)
	rerouteNoNet(t, rerouteScene{lane: f.lane, cwd: f.cwd, task: f.tmp + "/task.md", backend: "rex"},
		"XDG_CONFIG_HOME="+config, "FAKE_AGENT_MODE=idle")
}

func TestAHerdrRerouteSaysNoNoNetGap(t *testing.T) {
	l := newLifecycle(t)
	table := l.routing(rerouteNoNetTable, true)
	rerouteNoNet(t, rerouteScene{lane: l.lane, cwd: l.cwd, task: l.base + "/task.md", backend: "herdr"}, table)
}

// A send --no-wait while a wait delivers the outcome of the send before reads the wait's settling mark (no line): the
// wait then says the gap for that send, which works with no wait armed. A wait on a settled lane says none.
func TestAWaitSentToWhileItSettledSaysTheNoNetGap(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		e.lane("lane-z", "idle")
		os.WriteFile(e.assign("lane-z", ""), []byte("done\nRESULT: done\n"), 0o644)
		if code, out, errs := e.run("wait", "lane-z", "--foreground", "--timeout-min", "0.02"); code != 0 ||
			!strings.Contains(out, "RESULT: done") {
			t.Fatalf("settled: %d %s %s", code, out, errs)
		} else {
			noNetCount(t, "a settled wait", e.name, out, "lane-z", 0)
		}
		e.lane("lane-a", "idle")
		os.WriteFile(e.assign("lane-a", ""), []byte("done\nRESULT: done\n"), 0o644)
		record := RecordFile("lane-a")
		before := readBytes(t, record)
		meta, _ := LaneMeta("lane-a")
		savedWait := waitMessage
		t.Cleanup(func() { waitMessage = savedWait })
		wait, _ := WaitMarker(meta, e.fake.Own)
		settling := false
		waitMessage = func(lane string, minutes float64, note string, closeOnDone, checkpoints bool,
			snapshot *jsonvalue.Object, view *View) string {
			message := savedWait(lane, minutes, note, closeOnDone, checkpoints, snapshot, view)
			settling = settlingPid(wait, int64(os.Getpid())) // a send --no-wait now reads the mark set
			swapFile(t, record, aNewerSend(t, before))
			return message
		}
		code, out, errs := e.run("wait", "lane-a", "--foreground", "--timeout-min", "0.02")
		if code != 0 || !settling || !strings.Contains(out, "RESULT: done") ||
			!strings.Contains(out, "was sent to while this wait delivered the outcome above") {
			t.Fatalf("settling %v: %d %s %s", settling, code, out, errs)
		}
		noNetCount(t, "a wait sent to while it settled", e.name, out, "lane-a", 1)
	})
}

// A wait on a lane of a machine that does not answer (no ssh here) and a watch whose machine's call fails leave the
// lane working with no wait: the gap is said.
func TestAWaitOrWatchWhoseMachineDidNotAnswerSaysTheNoNetGap(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		farLane(t, e, "far-b")
		code, out, errs := e.run("wait", "far-b", "--foreground", "--timeout-min", "0.02")
		if !strings.Contains(out, "lane wait far-b on box2:") || !strings.Contains(out, "Not a lane result") {
			t.Fatalf("wait: %d %s %s", code, out, errs)
		}
		noNetCount(t, "a wait whose machine did not answer", e.name, out, "far-b", 1)
		savedCall := fanOutCall
		t.Cleanup(func() { fanOutCall = savedCall })
		fanOutCall = func(Target, *Command, CallOptions) (*Answer, error) {
			return nil, &LaneError{Message: "ssh: connect to host box2 port 22: Connection refused"}
		}
		code, out, errs = e.run("watch", "far-b", "--foreground", "--timeout-min", "0.02")
		if !strings.Contains(out, "lane watch on box2:") {
			t.Fatalf("watch: %d %s %s", code, out, errs)
		}
		noNetCount(t, "a watch whose machine did not answer", e.name, out, "", 1)
	})
}

// waitRound's last case, a failure that is no timeout, no gone pane and no server that did not answer: the lane may
// still work.
func TestAWaitThatFailedSaysTheNoNetGap(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		e.lane("lane-a", "working")
		e.fake.onWaitState = func(string, []string, int) (string, string) { return "", "odd failure" }
		t.Cleanup(func() { e.fake.onWaitState = nil })
		code, out, errs := e.run("wait", "lane-a", "--foreground", "--timeout-min", "0.02")
		if !strings.Contains(out, "the wait failed (odd failure)") {
			t.Fatalf("%d %s %s", code, out, errs)
		}
		noNetCount(t, "a wait that failed", e.name, out, "lane-a", 1)
	})
}

// A watch run after a wait that left its lane working, in the same process, says no gap when its lane settled.
func TestAWatchDoesNotInheritAnEarlierCommandsNoNetGap(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		e.lane("lane-a", "idle")
		result := e.assign("lane-a", "")
		os.WriteFile(result, []byte("done\nRESULT: done\n"), 0o644)
		var buffer strings.Builder
		keptOut := stdout
		stdout = &buffer
		t.Cleanup(func() { stdout = keptOut })
		resetCtx()
		loadConfig()
		LauncherBackend, Caller = e.name, e.fake.Own
		LeftWorking = true // what an earlier wait of the process that timed out left
		code, err := WatchMain(&WatchArgs{Lanes: []string{"lane-a"}, TimeoutMin: 0.05, Foreground: true})
		if err != nil || code != 0 || !strings.Contains(buffer.String(), "RESULT: done") ||
			!strings.Contains(buffer.String(), "nothing left to watch") {
			t.Fatalf("%d %v %s", code, err, buffer.String())
		}
		noNetCount(t, "a settled watch after a wait that left its lane working", e.name, buffer.String(), "", 0)
	})
}

// A --mine watch whose lane marker says it settles covers no wait that ends with the lane working: the gap is said.
func TestASettlingMineWatchDoesNotSilenceAWaitsNoNetGap(t *testing.T) {
	osTest(t, "a real process stands for the caller's --mine watch (mineMarkerOf): lane reads its command line with ps")
	eachBackend(t, func(t *testing.T, e *engine) {
		e.lane("lane-a", "working")
		e.assign("lane-a", "")
		_, watcher := mineMarkerOf(t, e, false)
		meta, _ := LaneMeta("lane-a")
		marker, _ := WatchMarker(meta, e.fake.Own)
		writeJSONFile(t, marker, jsonvalue.NewObject("pid", watcher, "lane", "lane-a", "lanes", []any{"lane-a"},
			"by", e.fake.Own))
		if code, out, errs := e.run("wait", "lane-a", "--foreground", "--timeout-min", "0.01"); code != 0 ||
			!strings.Contains(out, "wait timed out") {
			t.Fatalf("covered: %d %s %s", code, out, errs)
		} else {
			noNetCount(t, "a wait a live --mine watch covers", e.name, out, "lane-a", 0)
		}
		writeJSONFile(t, SettlingMarker(marker), jsonvalue.NewObject("pid", watcher))
		code, out, errs := e.run("wait", "lane-a", "--foreground", "--timeout-min", "0.01")
		if code != 0 || !strings.Contains(out, "wait timed out") {
			t.Fatalf("settling: %d %s %s", code, out, errs)
		}
		noNetCount(t, "a wait whose --mine watch settles", e.name, out, "lane-a", 1)
	})
}

// No gap opens: a watch whose lanes all settled, an owner-facing coordinator lane's start. A --mine watch that times
// out with lanes working says it.
func TestNoNoNetGapWhereNoneOpensAndOneOnAMineWatchsTimeout(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		t.Setenv("LANE_MAX_DEPTH", "3")
		e.lane("lane-s", "idle")
		result := e.assign("lane-s", "")
		os.WriteFile(result, []byte("done\nRESULT: done\n"), 0o644)
		code, out, errs := e.run("watch", "lane-s", "--foreground", "--timeout-min", "0.05")
		if code != 0 || !strings.Contains(out, "Re-arm: nothing left to watch") {
			t.Fatalf("settled watch: %d %s %s", code, out, errs)
		}
		noNetCount(t, "a settled watch", e.name, out, "", 0)
		checks := e.logins()
		code, out, errs = e.start(checks, "own-a", append([]string{"--owner-facing"}, explicitCoordinator...)...)
		if code != 0 || !strings.Contains(out, "it answers to the owner") {
			t.Fatalf("owner-facing: %d %s %s", code, out, errs)
		}
		noNetCount(t, "an owner-facing start", e.name, out, "own-a", 0)
		code, out, errs = e.start(checks, "sub-a", explicitCoordinator...)
		if code != 0 {
			t.Fatalf("plain: %d %s %s", code, out, errs)
		}
		noNetCount(t, "a coordinator lane's start", e.name, out, "sub-a", 1)
		os.RemoveAll(LaneDir("lane-s")) // closed: only sub-a, working, is the caller's
		e.setAgent(e.fake.NamedAgent("sub-a"), "working")
		e.assign("sub-a", "")
		code, out, errs = e.run("watch", "--mine", "--foreground", "--timeout-min", "0.02")
		if code != 0 || !strings.Contains(out, "no event from") {
			t.Fatalf("--mine timeout: %d %s %s", code, out, errs)
		}
		noNetCount(t, "a --mine watch's timeout", e.name, out, "", 1)
	})
}

// The line keys on the caller's machine backend (the launcher's), the lane's only without one.
func TestTheNoNetLineKeysOnTheCallersBackend(t *testing.T) {
	saved := []string{LauncherBackend, Backend}
	savedForwarded := Forwarded
	t.Cleanup(func() { LauncherBackend, Backend, Forwarded = saved[0], saved[1], savedForwarded })
	Forwarded = nil
	for _, c := range []struct {
		launcher, lane string
		says           bool
	}{
		{"herdr", "rex", false}, // a Herdr caller on a Rex lane: its laneguard is the net
		{"rex", "herdr", true},  // a Rex caller on a Herdr lane: nothing notifies it
		{"rex", "rex", true},
		{"herdr", "herdr", false},
		{"", "rex", true},
		{"", "herdr", false},
		{"", "", false},
	} {
		LauncherBackend, Backend = c.launcher, c.lane
		if got := NoNetLine("lane-a"); (got != "") != c.says || (c.says && got != noNetLine("lane-a")) {
			t.Errorf("caller %q, lane %q: %q", c.launcher, c.lane, got)
		}
	}
	Forwarded, LauncherBackend = &Envelope{}, "rex"
	if got := NoNetLine("lane-a"); got != "" {
		t.Errorf("a forwarded command: %q", got)
	}
}

// The line goes just before a watch's last Re-arm: line (a fan-out with an older machine's own Re-arm line first).
func TestTheNoNetLineGoesBeforeTheLastReArmLine(t *testing.T) {
	for _, c := range []struct{ message, want string }{
		{"a\nRe-arm: lane watch x --timeout-min 1\nb\nRe-arm: lane watch y --timeout-min 1",
			"a\nRe-arm: lane watch x --timeout-min 1\nb\nGAP\nRe-arm: lane watch y --timeout-min 1"},
		{"a\nRe-arm: lane watch x --timeout-min 1", "a\nGAP\nRe-arm: lane watch x --timeout-min 1"},
		{"no event from x", "no event from x\nGAP"},
	} {
		if got := beforeRearm(c.message, "GAP"); got != c.want {
			t.Errorf("%q: %q", c.message, got)
		}
	}
}

// A --mine watch over machines whose watches never answer times out with its lanes still working: the gap is said.
func TestAMineWatchOverMachinesThatTimesOutSaysTheNoNetGap(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		e.lane("here-a", "working")
		e.assign("here-a", "")
		farLane(t, e, "far-b")
		release := make(chan struct{})
		var once sync.Once
		free := func() { once.Do(func() { close(release) }) }
		e.unblock(free)
		code, out, errs := mineFanOut(t, e, func(bool, int, []string) (*Answer, error) {
			<-release // no answer before its deadline: stopped once it passed
			return &Answer{Code: -15}, nil
		}, func() {
			// sleep virtual: past its 0.5-minute deadline, on the bubble's clock
			time.Sleep(31 * time.Second) // past its 0.5-minute deadline (the bubble's clock)
			free()
		})
		if code != 0 || !strings.Contains(out, "no event from") {
			t.Fatalf("%d %s %s", code, out, errs)
		}
		noNetCount(t, "a --mine watch over machines that timed out", e.name, out, "", 1)
	})
}

// #581: a start names no gap when its caller's Pi starts a listener right after it: its extension says so in a variable
// that names that very Pi, and the start runs below it, for a lane here or on another machine.
func TestAStartBelowAPiThatListensNextNamesNoGap(t *testing.T) {
	own := int64(os.Getpid())
	eachBackend(t, func(t *testing.T, e *engine) {
		e.lane("lane-a", "idle")
		e.lane("lane-o", "idle")
		e.updateStart("lane-o", func(data *jsonvalue.Object) { data.Set("coordinator", "w7:p7") })
		farLane(t, e, "far-b")
		others := farLane(t, e, "far-o")
		writeJSONFile(t, others, readJSON(others).Set("coordinator", "w7:p7"))
		pi := &processRow{9004242, 0, 0, 900, "pi"}
		look := func(name, lane, value string, covered bool) {
			t.Helper()
			t.Setenv(piListener, value)
			e.ps.setRow(own, &processRow{9007001, 0, 0, 1000, "lane start " + lane})
			e.ps.setRow(9007001, &processRow{9007002, 0, 0, 990, "/bin/bash -c lane start " + lane})
			e.ps.setRow(9007002, pi)
			e.ps.setRow(9007003, &processRow{9004242, 0, 0, 900, "pi"})
			e.statePath(lane, ".lane")
			LauncherBackend = e.name
			if line := startGap(lane, false, false); (line != "") != (!covered && e.name == "rex") {
				t.Errorf("%s: %q", name, line)
			}
		}
		look("its Pi listens next", "lane-a", "9007002:900", true)
		look("its start time read a little off", "lane-a", "9007002:898", true)
		look("on another machine", "far-b", "9007002:900", true)
		look("another coordinator's, on another machine", "far-o", "9007002:900", false)
		look("another coordinator's", "lane-o", "9007002:900", false)
		look("no word of one (a script, another tool, the user's own start)", "lane-a", "", false)
		look("a bare pid", "lane-a", "9007002", false)
		look("no pid", "lane-a", "pi:900", false)
		look("another live Pi's", "lane-a", "9007003:900", false)
		look("a Pi that ended", "lane-a", "9007009:900", false)
		pi = &processRow{9004242, 0, 0, 900 + startToleranceS + 1, "zsh"} // the pid a dead Pi left, reused above this start
		look("a reused pid", "lane-a", "9007002:900", false)
		pi = &processRow{9004242, 0, 0, 900, "pi"}
		e.ps.deaf = true
		look("ps does not answer", "lane-a", "9007002:900", false)
	})
}

// What Pi told one command goes no further: not to a local forwarded child, nor to a lane's harness.
func TestWhatPiToldAStartGoesNoFurther(t *testing.T) {
	f := newRexFixture(t)
	record := f.start("lane-a", "claude", "idle", piListener+"=9007002:900")
	if seen := f.agentEnv(record["pane_id"].(string))[piListener]; seen != nil {
		t.Errorf("the lane's harness got %v", seen)
	}
	t.Setenv(piListener, "9007002:900")
	for _, entry := range childEnv() {
		if strings.HasPrefix(entry, piListener+"=") {
			t.Error("a local child got", entry)
		}
	}
}
