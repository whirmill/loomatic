package lane

// #507: every checkpoint an advisor lane records reaches its coordinator, a burst recorded after the waking watch
// ended included; reading it (`lane checkpoints`, `lane status`) tells nothing, and the checkpoint's message says so;
// a wait or watch armed while some are untold returns at once with all of them; a coordinator whose waits are on other
// lanes is warned of an advisor lane nothing follows; and `lane checkpoint` in an advisor lane counts what its
// coordinator was not told yet.

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// toldAdvisor is an advisor lane sent a consultation whose result its coordinator was told by a watch: its pane and
// checkpoint log, the lane owing nothing.
func toldAdvisor(t *testing.T, e *engine, lane string) (string, string) {
	t.Helper()
	pane, result := sentWorking(t, e, lane)
	e.updateStart(lane, func(data *jsonvalue.Object) { data.Set("role", "advisor").Set("role_class", "advise") })
	os.WriteFile(result, []byte("my advice\nRESULT: done\n"), 0o644)
	e.setAgent(pane, "idle")
	if code, out, errs := e.run("watch", lane, "--foreground", "--timeout-min", "0.05"); code != 0 {
		t.Fatal(code, out, errs)
	}
	return pane, e.statePath(lane, ".checkpoints")
}

// Check 1 (burst) and check 3 (re-arm): the waking watch tells the first; the next watch --mine, wait or watch of the
// lane returns at once with every one recorded after it, each told once.
func TestABurstOfAdvisorDecisionsIsToldWholeAndOnce(t *testing.T) {
	for _, rearm := range [][]string{{"watch", "--mine"}, {"wait", "adv-a"}, {"watch", "adv-a"}} {
		t.Run(strings.Join(rearm, "-"), func(t *testing.T) {
			eachBackendVirtual(t, func(t *testing.T, e *engine) {
				fileWakes(t, e, 60, 60, nil)
				pane, log := toldAdvisor(t, e, "adv-a")
				r := e.background("watch", "--mine", "--foreground", "--timeout-min", "30")
				if !r.stillRunning(5 * time.Second) {
					t.Fatalf("ended at once: %d %s %s", r.code, r.out, r.errs)
				}
				kindCheckpoint(t, log, pane, "decision", "the owner: \"task 1\"")
				r.wait(t, time.Minute)
				if r.code != 4 || !strings.Contains(r.out, "OWNER DECISION (relayed by an advisor): the owner: \"task 1\"") {
					t.Fatalf("first: %d %s %s", r.code, r.out, r.errs)
				}
				// the rest of the burst, recorded once that watch ended
				for n := 2; n <= 6; n++ {
					kindCheckpoint(t, log, pane, "decision", fmt.Sprintf("the owner: \"task %d\"", n))
				}
				started := time.Now()
				argv := append(append([]string{}, rearm...), "--foreground", "--timeout-min", "30")
				r = e.background(argv...)
				r.wait(t, time.Minute)
				if r.code != 4 || r.at.Sub(started) > 5*time.Second || strings.Contains(r.out, "\"task 1\"") {
					t.Fatalf("re-armed: %d %s %s", r.code, r.out, r.errs)
				}
				for n := 2; n <= 6; n++ {
					if !strings.Contains(r.out, fmt.Sprintf("the owner: \"task %d\"", n)) {
						t.Errorf("task %d not told: %s", n, r.out)
					}
				}
				if code, out, errs := e.run("status"); code != 0 || strings.Contains(out, "decision(s)") {
					t.Errorf("status after: %d %s %s", code, out, errs)
				}
			})
		})
	}
}

// Check 2: reading the checkpoints tells nothing; the checkpoint's message promises the next wait or watch, not status.
func TestReadingAnAdvisorsCheckpointsTellsNothingAndItsMessageSaysSo(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, _ := toldAdvisor(t, e, "adv-a")
		back := inLanePane(t, e, "adv-a", pane)
		code, out, errs := e.run("checkpoint", "the owner: \"ship it\". It ends the plan.", "--kind", "decision")
		back()
		if code != 0 || !strings.Contains(out, "no wait is armed on the lane, so nothing wakes its coordinator now: it is "+
			"told the checkpoint at its next lane wait or watch (lane status and lane checkpoints only show it).") ||
			strings.Contains(out, "wait, watch or status") {
			t.Errorf("message: %d %s %s", code, out, errs)
		}
		for _, argv := range [][]string{{"checkpoints", "adv-a"}, {"status"}, {"checkpoints", "adv-a", "--json"}, {"status"}} {
			if code, out, errs := e.run(argv...); code != 0 {
				t.Fatalf("%v: %d %s %s", argv, code, out, errs)
			}
		}
		if code, out, errs := e.run("status"); code != 0 || !strings.Contains(out, "  not told yet: 1 decision(s) (no wait armed)\n") {
			t.Errorf("still untold: %d %s %s", code, out, errs)
		}
	})
}

// Check 4: a coordinator whose only waits are on other lanes is warned of an advisor lane with untold checkpoints that
// nothing follows.
func TestStatusWarnsOfAnAdvisorLaneWithUntoldCheckpointsThatNothingFollows(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, log := toldAdvisor(t, e, "adv-a")
		sentWorking(t, e, "lane-w")
		saved := psCommand
		t.Cleanup(func() { psCommand = saved })
		psCommand = func(pid int64) (string, bool) {
			if pid == 9004242 {
				return "lane wait lane-w --foreground --timeout-min 60", true
			}
			return "", false
		}
		writeJSONFile(t, e.statePath("lane-w", ".watch"), jsonvalue.NewObject("pid", 9004242, "lane", "lane-w"))
		code, out, errs := e.run("status")
		if code != 0 || strings.Contains(out, "adv-a has") || strings.Contains(out, "ADVICE NOT TOLD") {
			t.Fatalf("nothing untold: %d %s %s", code, out, errs)
		}
		kindCheckpoint(t, log, pane, "decision", "the owner: \"A\"")
		kindCheckpoint(t, log, pane, "alert", "the host is down")
		code, out, errs = e.run("status")
		if code != 0 || !strings.Contains(out, "[ADVICE NOT TOLD]") ||
			!strings.Contains(out, "  warning: adv-a has 2 checkpoint(s) you were not told and no wait or watch of yours follows "+
				"it (a wait on another lane, another caller's or one settling on an earlier outcome does not): arm lane watch --mine or lane wait adv-a as its own background command; "+
				"lane checkpoints adv-a only shows them") {
			t.Fatalf("untold: %d %s %s", code, out, errs)
		}
		// a watch armed on it: no warning
		psCommand = func(pid int64) (string, bool) {
			return "lane watch --mine --foreground --timeout-min 60", pid == 9004243
		}
		writeJSONFile(t, e.statePath("adv-a", ".watch"), jsonvalue.NewObject("pid", 9004243, "lane", "adv-a"))
		if code, out, errs := e.run("status"); code != 0 || strings.Contains(out, "ADVICE NOT TOLD") || strings.Contains(out, "adv-a has") {
			t.Errorf("followed: %d %s %s", code, out, errs)
		}
	})
}

// `lane checkpoint` in an advisor lane counts the checkpoints its coordinator was not told yet.
func TestAnAdvisorsCheckpointCountsWhatItsCoordinatorWasNotTold(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, _ := toldAdvisor(t, e, "adv-a")
		back := inLanePane(t, e, "adv-a", pane)
		_, first, _ := e.run("checkpoint", "the owner: \"A\"", "--kind", "decision")
		code, out, errs := e.run("checkpoint", "the owner: \"B\"", "--kind", "decision")
		back()
		if !strings.Contains(first, " Its coordinator was not told 1 checkpoint(s) of this lane yet.") ||
			code != 0 || !strings.Contains(out, " Its coordinator was not told 2 checkpoint(s) of this lane yet.") {
			t.Fatalf("%s\n%d %s %s", first, code, out, errs)
		}
		if code, out, errs := e.run("watch", "adv-a", "--foreground", "--timeout-min", "0.05"); code != 4 {
			t.Fatal(code, out, errs)
		}
		back = inLanePane(t, e, "adv-a", pane)
		code, out, errs = e.run("checkpoint", "the owner: \"C\"", "--kind", "decision")
		back()
		if code != 0 || !strings.Contains(out, " Its coordinator was not told 1 checkpoint(s) of this lane yet.") {
			t.Errorf("after a watch: %d %s %s", code, out, errs)
		}
	})
}
