package lane

// #479: on Rex (no pane-state-hook, so no lane guard) an armed wait or watch is a working lane's only net; where a
// command leaves one with no wait armed it says so in one line naming `lane watch --mine`. Herdr's laneguard plugin
// is the net there: no line.

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// noNetScene is a backend's fixture as the gap scenario drives it.
type noNetScene struct {
	lanes string
	lane  func(args []string, extra ...string) laneRun
	spawn func(args []string, extra ...string) *spawned
	start func(name string) laneRun
	task  func(name string) laneRun // a send --no-wait that leaves the lane working
	gaps  bool                      // whether the backend lacks pane-state-hook (prints the line)
}

// noNetLine is the line for lane ("" for the caller's lanes) on Rex.
func noNetLine(lane string) string {
	subject := "your lanes block or end"
	if lane != "" {
		subject = lane + " blocks or ends"
	}
	return "Rex runs no hook on a lane's state (capability pane-state-hook): only an armed wait or watch tells you " +
		"when " + subject + "; arm lane watch --mine as its own background command and keep it armed."
}

// noNetGap: a start, a send --no-wait nothing covers, a wait or watch that times out or ends on a checkpoint (its
// lanes left working) print the line where the backend has no hook, once each; a --mine watch that follows the lane
// covers a start, a send --no-wait and an ended wait (no line).
func noNetGap(t *testing.T, s noNetScene) {
	t.Helper()
	says := func(step string, done laneRun, lane string, want ...string) {
		t.Helper()
		for _, text := range want {
			if !strings.Contains(done.stdout, text) {
				t.Errorf("%s: no %q:\n%s", step, text, done)
			}
		}
		count := strings.Count(done.stdout, "runs no hook on a lane's state")
		if !s.gaps && count != 0 {
			t.Errorf("%s: a gap line without the gap:\n%s", step, done)
		} else if s.gaps && (count != 1 || !strings.Contains(done.stdout, noNetLine(lane))) {
			t.Errorf("%s: want one %q:\n%s", step, noNetLine(lane), done)
		}
	}
	quiet := func(step string, done laneRun, want ...string) {
		t.Helper()
		for _, text := range want {
			if !strings.Contains(done.stdout, text) {
				t.Errorf("%s: no %q:\n%s", step, text, done)
			}
		}
		if strings.Contains(done.stdout, "runs no hook on a lane's state") {
			t.Errorf("%s: a gap line while a --mine watch covers it:\n%s", step, done)
		}
	}
	says("start", s.start("lane-a"), "lane-a", "started lane-a")
	says("send --no-wait", s.task("lane-a"), "lane-a", "No wait is armed: lane wait lane-a, or lane watch.")

	watch := s.spawn([]string{"watch", "--mine", "--foreground", "--timeout-min", "1"})
	if !waitUntil(20*time.Second, func() bool { return armedBy(s.lanes, "lane-a", watch) }) {
		watch.command.Process.Kill()
		t.Fatalf("the --mine watch never armed: %s", watch.wait(t, 5*time.Second))
	}
	quiet("start under --mine", s.start("lane-b"), "started lane-b")
	quiet("send under --mine", s.task("lane-b"), fmt.Sprintf("Your watch (pid %d) carries on.", watch.command.Process.Pid))
	quiet("wait under --mine", s.lane([]string{"wait", "lane-a", "--foreground", "--timeout-min", "0.02"}),
		"the 0.02-minute wait timed out")
	if !watch.running() {
		t.Fatal("the --mine watch ended early:", watch.wait(t, time.Second))
	}
	watch.stop(t)

	says("wait timed out", s.lane([]string{"wait", "lane-a", "--foreground", "--timeout-min", "0.02"}), "lane-a",
		"the 0.02-minute wait timed out")
	says("watch timed out", s.lane([]string{"watch", "lane-a", "--foreground", "--timeout-min", "0.02"}), "",
		"no event from lane-a")
	checkpoint := func(lane, text string) {
		appendLine(s.lanes+"/"+lane+"/.meta/checkpoints", jsonvalue.Dump(jsonvalue.NewObject("time",
			time.Now().Format("2006-01-02T15:04:05-0700"), "pane", "p", "text", text)))
	}
	checkpoint("lane-a", "need a decision")
	checkpointed := s.lane([]string{"wait", "lane-a", "--foreground", "--timeout-min", "0.5"})
	if checkpointed.code != CheckpointExit {
		t.Errorf("wait on a checkpoint: exit %d", checkpointed.code)
	}
	says("wait on a checkpoint", checkpointed, "lane-a", "CHECKPOINT need a decision")
	checkpoint("lane-b", "pick a port")
	watched := s.lane([]string{"watch", "lane-a", "lane-b", "--foreground", "--timeout-min", "0.5"})
	if watched.code != CheckpointExit {
		t.Errorf("watch on a checkpoint: exit %d", watched.code)
	}
	says("watch with lanes left", watched, "", "pick a port", "Re-arm: lane watch lane-a lane-b")
	if !strings.HasSuffix(strings.TrimSpace(watched.stdout), "Re-arm: lane watch lane-a lane-b --timeout-min 0.5") {
		t.Errorf("a watch's output ends with its Re-arm line:\n%s", watched)
	}
}

func TestRexDeclaresTheNoNetGapWhereItOpens(t *testing.T) {
	f := newRexFixture(t)
	noNetGap(t, noNetScene{lanes: f.lanes, lane: f.lane, spawn: f.spawn, gaps: true,
		start: func(name string) laneRun {
			done := f.lane([]string{"start", name, "--kind", "claude", "--cwd", f.cwd}, "FAKE_AGENT_MODE=idle")
			if done.code != 0 {
				t.Fatalf("%s%s", done, f.startEvidence(name))
			}
			return done
		},
		task: func(name string) laneRun {
			done := f.lane([]string{"send", name, "work:60:" + f.tmp + "/" + name + ".md:RESULT: done", "--no-wait"})
			if done.code != 0 {
				t.Fatal(done)
			}
			return done
		}})
}

func TestHerdrPrintsNoNoNetLineItsLaneGuardIsTheNet(t *testing.T) {
	l := newLifecycle(t)
	l.constants["mux_lane.config.WATCH_POLL_S"] = 0.2
	noNetGap(t, noNetScene{lanes: l.lanes(), lane: l.lane,
		spawn: func(args []string, extra ...string) *spawned {
			return l.spawn(args, append([]string{"LANE_IDLE_GRACE_S=600"}, extra...)...)
		},
		start: func(name string) laneRun {
			done := l.start(name, l.cwdArgs("claude"))
			if done.code != 0 {
				t.Fatal(done)
			}
			return done
		},
		task: func(name string) laneRun {
			done := l.lane([]string{"send", name, "go", "--no-wait", "--new-result"})
			if done.code != 0 {
				t.Fatal(done)
			}
			l.setStatus(name, "working")
			return done
		}})
}

// noNetForwarded: a lane on another machine of the same backend: its machine never prints the line (the caller's
// does), so a start, a send --no-wait, a wait and a watch that time out print it once on Rex, never on Herdr.
func noNetForwarded(t *testing.T, lane string, run func(args []string, extra ...string) laneRun, start, task func() laneRun,
	working string, gaps bool) {
	t.Helper()
	once := func(step string, done laneRun, subject string, want string) {
		t.Helper()
		count := strings.Count(done.stdout, "runs no hook on a lane's state")
		if !strings.Contains(done.stdout, want) || (gaps && (count != 1 || !strings.Contains(done.stdout,
			noNetLine(subject)))) || (!gaps && count != 0) {
			t.Errorf("%s (want %q, gap line %v):\n%s", step, want, gaps, done)
		}
	}
	once("start", start(), lane, "forwarded to box2")
	once("send --no-wait", task(), lane, "No wait is armed: lane wait "+lane+", or lane watch.")
	// the shortest windows: their timeout is the outcome under test, not its length
	once("wait timed out", run([]string{"wait", lane, "--foreground", "--timeout-min", "0.02"}, working), lane,
		"timed out")
	once("watch timed out", run([]string{"watch", lane, "--foreground", "--timeout-min", "0.02"}, working), "",
		"no event from "+lane)
}

func TestARexCoordinatorGetsOneNoNetLineForALaneOnARexHost(t *testing.T) {
	r := newForwardedRex(t)
	noNetForwarded(t, "fwd-r", r.lane,
		func() laneRun {
			return r.lane([]string{"start", "fwd-r", "--kind", "claude", "--machine", "box2", "--cwd", r.cwd})
		},
		func() laneRun {
			r.nameResult("fwd-r", r.tmp+"/fwd-r-result.md") // a result file: a wait waits for its RESULT: line
			return r.lane([]string{"send", "fwd-r", "go", "--no-wait"})
		},
		"FAKE_AGENT_MODE=working", true)
}

func TestAHerdrCoordinatorGetsNoNoNetLineForALaneOnAHerdrMachine(t *testing.T) {
	f := newForward(t)
	noNetForwarded(t, "fwd-h", f.lane,
		func() laneRun { return f.start("fwd-h", nil) },
		func() laneRun {
			f.nameResult("fwd-h", f.base+"/fwd-h-result.md")
			return f.lane([]string{"send", "fwd-h", "go", "--no-wait"})
		},
		"FAKE_STATE=working", false)
}
