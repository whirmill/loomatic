package lane

// #470 PR 1, the re-review (rev475 round 2): an advisor lane's told cursor moves only once its caller has the outcome
// (a local fan-out child's rows taken, never announced or dropped; a remote lane's kept with its pointer, its machine
// reading it from the envelope); --no-deliver is refused outside a forwarded read; CallerAdvisor tells an advisor's
// pane apart whatever LOOMATIC_LANE says, asking the multiplexer nothing without an advisor record; and a wait on an
// advisor lane never sent to judges its checkpoints at once.

import (
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// stagedDecision stages, as a wait or watch of adv-a does, an outcome telling who its first n checkpoints.
func stagedDecision(who string, n int, assigned bool) {
	view := &View{Target: "adv-a", Who: who, Cursor: jsonvalue.NewObject()}
	if assigned {
		view.Record = jsonvalue.NewObject("send_id", "send-1", "sent", 1.0)
	}
	Stage(view, "checkpoint", jsonvalue.NewObject("via", "watch", "texts", []any{"the owner: \"B\""},
		"kinds", []any{"decision"}, "checkpoints", jsonvalue.NewObject("lane", "adv-a", "log", n, "lines", 0)))
}

func TestAnAdvisorsToldCursorMovesOnlyOnceItsCallerTakesTheOutcome(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		pane := advisorLane(e, "adv-a", "idle")
		log := e.statePath("adv-a", ".checkpoints")
		kindCheckpoint(t, log, pane, "decision", "the owner: \"B\"")
		who := e.fake.Own
		saved, savedResult := Forwarded, ForwardResult
		t.Cleanup(func() { Forwarded, ForwardResult, Delivery = saved, savedResult, nil })
		// a --mine watch's local child prints the outcome to its parent: its told cursor stays
		for _, assigned := range []bool{false, true} {
			Forwarded, ForwardResult = &Envelope{Local: true}, jsonvalue.NewObject()
			stagedDecision(who, 1, assigned)
			Commit(true, false)
			Forwarded = nil
			if told := AdviseTold("adv-a", who); told != 0 {
				t.Fatalf("assigned %v: the child moved it to %d", assigned, told)
			}
			rows, _ := jsonvalue.List(ForwardResult.Value("deliveries"))
			if len(rows) != 1 || !jsonvalue.Eq(rows[0].(*jsonvalue.Object).Value("told"), 1) {
				t.Fatalf("assigned %v: rows %v", assigned, rows)
			}
			taken := &Pending{Answer: &Answer{Trailer: jsonvalue.NewObject("deliveries", rows)}, Local: true, Who: who}
			taken.Announce() // the parent's Codex wake fell back to a notification: not delivered
			if told := AdviseTold("adv-a", who); told != 0 {
				t.Fatalf("assigned %v: announced, it moved to %d", assigned, told)
			}
			if !assigned {
				continue // dropped: never taken, it stays (the next watch tells it)
			}
			taken.Take()
			if told := AdviseTold("adv-a", who); told != 1 {
				t.Fatalf("taken: %d", told)
			}
		}
		if code, out, errs := e.run("watch", "adv-a", "--foreground", "--timeout-min", "0.05"); code != 0 || strings.Contains(out, "CHECKPOINT") {
			t.Errorf("told again once taken: %d %s %s", code, out, errs)
		}
		// a remote advisor lane: its machine moves nothing and reads the count its caller ships; the caller keeps it
		Forwarded = &Envelope{Cursors: jsonvalue.NewObject("adv-a", jsonvalue.NewObject("who", who, "told", 7))}
		ForwardResult = jsonvalue.NewObject()
		if told := AdviseTold("adv-a", who); told != 7 {
			t.Errorf("shipped: %d", told)
		}
		stagedDecision(who, 9, false)
		Commit(true, false)
		Forwarded = nil
		if told := AdviseTold("adv-a", who); told != 1 {
			t.Errorf("its machine moved it: %d", told)
		}
		rows, _ := jsonvalue.List(ForwardResult.Value("deliveries"))
		(&Pending{Answer: &Answer{Trailer: jsonvalue.NewObject("deliveries", rows)}, Lanes: []string{"adv-a"}, Who: who}).Take()
		if told := AdviseTold("adv-a", who); told != 9 || !jsonvalue.Eq(cursorOf("adv-a", who).Value("told"), 9) {
			t.Errorf("kept with its pointer: %d %v", told, cursorOf("adv-a", who))
		}
	})
}

func TestNoDeliverIsRefusedOutsideAForwardedRead(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		e.lane("lane-b", "idle")
		result := e.assign("lane-b", "")
		writeText(t, result, "the census\nRESULT: done\n")
		code, out, errs := e.run("result", "lane-b", "--no-deliver")
		if code != 2 || !strings.Contains(errs, "--no-deliver is internal: only a forwarded read of an advisor lane takes it") ||
			strings.Contains(out, "RESULT: done") {
			t.Fatalf("%d %s %s", code, out, errs)
		}
		if code, out, errs := e.run("status"); code != 0 || !strings.Contains(out, "result unread") {
			t.Errorf("%d %s %s", code, out, errs)
		}
	})
}

func TestCallerAdvisorTellsAnAdvisorsPaneApartWhateverLoomaticLaneSays(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		e.lane("lane-b", "idle")
		e.startRecord("lane-b") // this engine's state, as a run reads it
		// no advisor recorded: no multiplexer call
		calls := len(e.fake.callList())
		if lane, _ := CallerAdvisor(nil); lane != "" || len(e.fake.callList()) != calls {
			t.Fatalf("no advisor: %q, calls %v", lane, e.fake.callList()[calls:])
		}
		pane := advisorLane(e, "adv-a", "idle")
		e.startRecord("adv-a")
		// the coordinator's pane, an advisor recorded: one lookup, no advisor
		if lane, _ := CallerAdvisor(nil); lane != "" || len(e.fake.callList()) == calls {
			t.Fatalf("coordinator: %q, calls %d", lane, len(e.fake.callList())-calls)
		}
		back := inLanePane(t, e, "adv-a", pane)
		defer back()
		for _, named := range []string{"adv-a", "", "bogus", "bad name", "lane-b"} {
			t.Setenv("LOOMATIC_LANE", named)
			if lane, record := CallerAdvisor(nil); lane != "adv-a" || !AdviseRecord(record) {
				t.Errorf("LOOMATIC_LANE=%q: %q", named, lane)
			}
		}
		t.Setenv("LOOMATIC_LANE", "bogus")
		if code, out, errs := e.run("send", "lane-b", "go on", "--no-wait"); code != 1 ||
			!strings.HasPrefix(errs, "lane send: refused inside advisor lane adv-a (class advise)") {
			t.Errorf("send: %d %s %s", code, out, errs)
		}
	})
}

func TestAWaitOnAnAdvisorLaneNeverSentToJudgesItsCheckpointsAtOnce(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		// the multiplexer's wait for a state takes its whole bound, as a real one does for an idle pane
		e.fake.onWaitState = func(target string, until []string, timeoutMS int) (string, string) {
			state, failure := e.fake.waitState(target, until, 0)
			if failure == "timeout" {
				// sleep virtual: the multiplexer's bounded wait for a state, on the bubble's clock
				time.Sleep(time.Duration(timeoutMS) * time.Millisecond)
			}
			return state, failure
		}
		pane := advisorLane(e, "adv-a", "idle")
		kindCheckpoint(t, e.statePath("adv-a", ".checkpoints"), pane, "decision", "the owner: \"merge\"")
		started := time.Now()
		code, out, errs := e.run("wait", "adv-a", "--foreground", "--timeout-min", "1")
		if elapsed := time.Since(started); code != 4 || !strings.Contains(out, "OWNER DECISION (relayed by an advisor): the owner: \"merge\"") ||
			elapsed >= time.Duration(ResumeMS)*time.Millisecond {
			t.Errorf("%v: %d %s %s", elapsed, code, out, errs)
		}
	})
}
