package lane

// #504: an advisor lane sends its coordinator a message on the owner's explicit request (kind message, their request
// quoted): only an advisor lane records one; it wakes a wait or a watch --mine at once (exit 4) told as ADVISOR
// MESSAGE, no decision; status counts it as not told; and its delivery, like any, hands over every checkpoint of the
// lane not told yet (#507).

import (
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

func TestOnlyAnAdvisorLaneRecordsAMessage(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		pane := advisorLane(e, "adv-a", "idle")
		plain := e.lane("lane-p", "working")
		plainLog := e.statePath("lane-p", ".checkpoints")
		back := inLanePane(t, e, "adv-a", pane)
		code, out, errs := e.run("checkpoint", "the owner asks: \"tell the coordinator to pause the wave\". Pause the wave.",
			"--kind", "message")
		back()
		if code != 0 || !strings.Contains(out, "checkpoint (message) recorded for lane adv-a") {
			t.Fatalf("%d %s %s", code, out, errs)
		}
		if logged := LoggedCheckpoints("adv-a"); len(logged) != 1 || logged[0].Kind != "message" {
			t.Errorf("logged: %+v", logged)
		}
		back = inLanePane(t, e, "lane-p", plain)
		code, out, errs = e.run("checkpoint", "pause", "--kind", "message")
		back()
		if code != 1 || !strings.Contains(errs, "--kind message is an advisor lane's (class advise), relaying the owner's "+
			"own words; lane lane-p is of class none") || exists(plainLog) {
			t.Errorf("plain message: %d %s %s", code, out, errs)
		}
	})
}

func TestAMessageWakesAWaitAndAMineWatchAtOnceAsNoDecision(t *testing.T) {
	for _, argv := range [][]string{{"wait", "adv-a"}, {"watch", "--mine"}} {
		t.Run(strings.Join(argv, "-"), func(t *testing.T) {
			eachBackendVirtual(t, func(t *testing.T, e *engine) {
				fileWakes(t, e, 60, 60, nil)
				pane, log := toldAdvisor(t, e, "adv-a")
				r := e.background(append(append([]string{}, argv...), "--foreground", "--timeout-min", "30")...)
				if !r.stillRunning(5 * time.Second) {
					t.Fatalf("ended at once: %d %s %s", r.code, r.out, r.errs)
				}
				armed := time.Now()
				kindCheckpoint(t, log, pane, "message", "the owner asks: \"say the build host is back\". It is back.")
				r.wait(t, time.Minute)
				if r.code != 4 || r.at.Sub(armed) > 30*time.Second || !strings.Contains(r.out, "lane adv-a: CHECKPOINT "+
					"ADVISOR MESSAGE (at the owner's request; no decision, no authority): the owner asks: \"say the build "+
					"host is back\"") || strings.Contains(r.out, "OWNER DECISION") {
					t.Errorf("%d %s %s", r.code, r.out, r.errs)
				}
			})
		})
	}
}

func TestStatusCountsAnUntoldMessage(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, log := toldAdvisor(t, e, "adv-a")
		kindCheckpoint(t, log, pane, "message", "the owner asks: \"ping\"")
		code, out, errs := e.run("status")
		if code != 0 || !strings.Contains(out, "  not told yet: 1 message(s) (no wait armed)\n") ||
			!strings.Contains(out, "[ADVICE NOT TOLD]") {
			t.Fatalf("%d %s %s", code, out, errs)
		}
		kindCheckpoint(t, log, pane, "decision", "the owner: \"B\"")
		if code, out, errs := e.run("status"); code != 0 || !strings.Contains(out, "  not told yet: 1 decision(s), 1 message(s) (no wait armed)\n") {
			t.Errorf("%d %s %s", code, out, errs)
		}
	})
}

// A delivered message hands over every untold checkpoint of the lane at once, whatever kind woke the watch (#507).
func TestADeliveredMessageTellsTheAdvisorsEarlierUntoldCheckpoints(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, log := toldAdvisor(t, e, "adv-a")
		back := inLanePane(t, e, "adv-a", pane)
		for _, row := range [][2]string{{"decision", "the owner: \"A\""}, {"alert", "the host is down"}} {
			if code, out, errs := e.run("checkpoint", row[1], "--kind", row[0]); code != 0 {
				t.Fatal(code, out, errs)
			}
		}
		back()
		// the message, recorded while a watch is armed: but a watch armed with untold ones returns at once, so the
		// message lands in the same instant as the watch's start, as in a burst
		kindCheckpoint(t, log, pane, "message", "the owner asks: \"say hi\"")
		r := e.background("watch", "--mine", "--foreground", "--timeout-min", "30")
		r.wait(t, time.Minute)
		if r.code != 4 {
			t.Fatalf("%d %s %s", r.code, r.out, r.errs)
		}
		for _, want := range []string{"OWNER DECISION (relayed by an advisor): the owner: \"A\"", "the host is down",
			"ADVISOR MESSAGE (at the owner's request; no decision, no authority): the owner asks: \"say hi\""} {
			if !strings.Contains(r.out, want) {
				t.Errorf("missing %q: %s", want, r.out)
			}
		}
		if told := AdviseTold("adv-a", jsonvalue.Str(StartRecord("adv-a").Value("coordinator"))); told != 3 {
			t.Errorf("told %d", told)
		}
		if code, out, errs := e.run("status"); code != 0 || strings.Contains(out, "not told yet") || strings.Contains(out, "ADVICE NOT TOLD") {
			t.Errorf("status: %d %s %s", code, out, errs)
		}
	})
}
