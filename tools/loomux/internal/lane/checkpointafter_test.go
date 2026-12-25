package lane

// #476: a checkpoint a lane records after its send's result was delivered ends an armed wait, a watch of the lane and
// a --mine watch at once, as it does before the result, for every lane (#475 did it for advisor lanes only); each
// checkpoint is told once, and a new send's result still outranks the checkpoints recorded since that send.

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// pollWaitState makes the fake's bounded wait for a state take its timeout on the bubble's clock (the fake's returns
// at once): the poll path's wait, without events.
func pollWaitState(e *engine) {
	e.fake.onWaitState = func(target string, until []string, timeoutMS int) (string, string) {
		state, failure := e.fake.waitState(target, until, 0)
		if failure == "timeout" {
			// sleep virtual: the multiplexer's bounded wait for a state, on the bubble's clock (its callers run in a bubble)
			time.Sleep(time.Duration(timeoutMS) * time.Millisecond)
		}
		return state, failure
	}
}

func TestACheckpointAfterADeliveredResultEndsAWaitAWatchAndAMineWatchOnce(t *testing.T) {
	for _, argv := range [][]string{{"wait", "lane-a"}, {"watch", "lane-a"}, {"watch", "--mine"}} {
		for _, streams := range []bool{true, false} {
			name := argv[0] + " " + argv[1] + " poll"
			if streams {
				name = argv[0] + " " + argv[1] + " events"
			}
			t.Run(name, func(t *testing.T) {
				eachBackendVirtual(t, func(t *testing.T, e *engine) {
					if streams {
						fileWakes(t, e, 60, 60, nil)
					}
					e.fake.Streams = streams
					if !streams {
						pollWaitState(e)
					}
					pane, result := sentWorking(t, e, "lane-a")
					os.WriteFile(result, []byte("my work\nRESULT: done\n"), 0o644)
					e.setAgent(pane, "idle")
					short := append(append([]string{}, argv...), "--foreground", "--timeout-min", "0.05")
					long := append(append([]string{}, argv...), "--foreground", "--timeout-min", "30")
					if code, out, errs := e.run(short...); code != 0 || !strings.Contains(out, "ends with 'RESULT: done'") {
						t.Fatalf("its result: %d %s %s", code, out, errs)
					}
					log := e.statePath("lane-a", ".checkpoints")
					var told []string
					for _, c := range []struct{ kind, text string }{
						{"question", "which base, develop or main?"},
						{"summary", "the second half is done"},
						{"alert", "the disk is almost full"},
					} {
						r := e.background(long...)
						if !r.stillRunning(20 * time.Second) { // nothing new: the delivered result and the checkpoints told
							t.Fatalf("%s: it ended with nothing new: %d %s %s", c.kind, r.code, r.out, r.errs)
						}
						armed := time.Now()
						kindCheckpoint(t, log, pane, c.kind, c.text)
						r.wait(t, time.Minute)
						if r.code != 4 || !strings.Contains(r.out, "lane lane-a: CHECKPOINT "+c.text) ||
							r.at.Sub(armed) > 30*time.Second || strings.Contains(r.out, "ends with 'RESULT: done'") {
							t.Fatalf("%s: %d %s %s", c.kind, r.code, r.out, r.errs)
						}
						for _, before := range told {
							if strings.Contains(r.out, before) {
								t.Errorf("%s: %q told again: %s", c.kind, before, r.out)
							}
						}
						told = append(told, c.text)
					}
				})
			})
		}
	}
}

func TestANewSendsResultStillOutranksTheCheckpointsRecordedSinceIt(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, result := sentWorking(t, e, "lane-a")
		os.WriteFile(result, []byte("first\nRESULT: done\n"), 0o644)
		e.setAgent(pane, "idle")
		if code, out, errs := e.run("wait", "lane-a", "--foreground", "--timeout-min", "0.05"); code != 0 {
			t.Fatalf("its first result: %d %s %s", code, out, errs)
		}
		log := e.statePath("lane-a", ".checkpoints")
		kindCheckpoint(t, log, pane, "summary", "after the first result")
		if code, out, errs := e.run("send", "lane-a", "again", "--no-wait", "--new-result"); code != 0 {
			t.Fatal(out, errs)
		}
		record, _ := e.assignment(pane, "lane-a")
		next := jsonvalue.Str(record.Value("result_path"))
		e.setAgent(pane, "working")
		kindCheckpoint(t, log, pane, "summary", "half of the second")
		os.WriteFile(next, []byte("second\nRESULT: done\n"), 0o644)
		e.setAgent(pane, "idle")
		code, out, errs := e.run("wait", "lane-a", "--foreground", "--timeout-min", "0.05")
		if code != 0 || !strings.Contains(out, next+" ends with 'RESULT: done'") ||
			!strings.Contains(out, "Checkpoints since the send: half of the second.") ||
			strings.Contains(out, "after the first result") {
			t.Fatalf("the new result: %d %s %s", code, out, errs)
		}
		r := e.background("wait", "lane-a", "--foreground", "--timeout-min", "30")
		if !r.stillRunning(20 * time.Second) { // its checkpoint was told with its result
			t.Errorf("it ended again: %d %s %s", r.code, r.out, r.errs)
		}
	})
}

func TestStatusShowsACheckpointAfterADeliveredResultAsNotToldUntilAWaitTellsIt(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, result := sentWorking(t, e, "lane-a")
		log := e.statePath("lane-a", ".checkpoints")
		kindCheckpoint(t, log, pane, "summary", "the first half is done") // told with the result below
		os.WriteFile(result, []byte("my work\nRESULT: done\n"), 0o644)
		e.setAgent(pane, "idle")
		if code, out, errs := e.run("wait", "lane-a", "--foreground", "--timeout-min", "0.05"); code != 0 ||
			!strings.Contains(out, "Checkpoints since the send: the first half is done.") {
			t.Fatalf("its result: %d %s %s", code, out, errs)
		}
		if code, out, errs := e.run("status"); code != 0 || strings.Contains(out, "not told yet") {
			t.Fatalf("the result's own checkpoint owed: %d %s %s", code, out, errs)
		}
		kindCheckpoint(t, log, pane, "alert", "the disk is almost full")
		for range 2 { // status tells nothing
			if code, out, errs := e.run("status"); code != 0 || !strings.Contains(out, "  not told yet: checkpoint (no wait armed)\n") {
				t.Fatalf("after the result: %d %s %s", code, out, errs)
			}
		}
		if code, out, errs := e.run("wait", "lane-a", "--foreground", "--timeout-min", "0.05"); code != 4 ||
			!strings.Contains(out, "CHECKPOINT the disk is almost full") || strings.Contains(out, "the first half") {
			t.Fatalf("its alert: %d %s %s", code, out, errs)
		}
		if code, out, errs := e.run("status"); code != 0 || strings.Contains(out, "not told yet") {
			t.Errorf("told: %d %s %s", code, out, errs)
		}
	})
}

func TestAResultReadTellsTheCheckpointsSinceTheSendOnceAndALaterWatchOnlyNewOnes(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, result := sentWorking(t, e, "lane-a")
		log := e.statePath("lane-a", ".checkpoints")
		kindCheckpoint(t, log, pane, "summary", "step 1 done")
		os.WriteFile(result, []byte("my work\nRESULT: done\n"), 0o644)
		e.setAgent(pane, "idle")
		if code, out, errs := e.run("result", "lane-a"); code != 0 || !strings.Contains(out, "RESULT: done") ||
			!strings.Contains(out, "Checkpoints since the send: step 1 done.") {
			t.Fatalf("its read: %d %s %s", code, out, errs)
		}
		if code, out, errs := e.run("status"); code != 0 || strings.Contains(out, "not told yet") {
			t.Fatalf("still owed: %d %s %s", code, out, errs)
		}
		if code, out, errs := e.run("result", "lane-a"); code != 0 || strings.Contains(out, "Checkpoints since the send") {
			t.Fatalf("told again by a read: %d %s %s", code, out, errs)
		}
		for _, argv := range [][]string{{"wait", "lane-a"}, {"watch", "--mine"}} {
			r := e.background(append(argv, "--foreground", "--timeout-min", "30")...)
			if !r.stillRunning(20 * time.Second) {
				t.Fatalf("%v: the read's checkpoint told again: %d %s %s", argv, r.code, r.out, r.errs)
			}
			text := "which base, round " + argv[0] + "?"
			kindCheckpoint(t, log, pane, "question", text)
			r.wait(t, time.Minute)
			if r.code != 4 || !strings.Contains(r.out, "CHECKPOINT "+text) || strings.Contains(r.out, "step 1 done") {
				t.Fatalf("%v: %d %s %s", argv, r.code, r.out, r.errs)
			}
		}
	})
}

func TestAResultReadOfAnAdvisorLaneLeavesItsDecisionsToItsToldCursor(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, result := sentWorking(t, e, "adv-a")
		e.updateStart("adv-a", func(data *jsonvalue.Object) { data.Set("role", "advisor").Set("role_class", "advise") })
		kindCheckpoint(t, e.statePath("adv-a", ".checkpoints"), pane, "decision", "the owner: \"keep the limit\"")
		os.WriteFile(result, []byte("my advice\nRESULT: done\n"), 0o644)
		e.setAgent(pane, "idle")
		if code, out, errs := e.run("result", "adv-a"); code != 0 || !strings.Contains(out, "RESULT: done") ||
			strings.Contains(out, "Checkpoints since the send") {
			t.Fatalf("its read: %d %s %s", code, out, errs)
		}
		code, out, errs := e.run("wait", "adv-a", "--foreground", "--timeout-min", "0.05")
		if code != 4 || strings.Count(out, "the owner: \"keep the limit\"") != 1 {
			t.Fatalf("its decision: %d %s %s", code, out, errs)
		}
	})
}

func TestAResultReadOfAnOlderResultNeverTellsNorHidesTheCurrentSendsCheckpoints(t *testing.T) {
	for _, older := range []string{"the addendum's file before its result", "an earlier result by --file"} {
		t.Run(older, func(t *testing.T) {
			eachBackendVirtual(t, func(t *testing.T, e *engine) {
				fileWakes(t, e, 60, 60, nil)
				pane, first := sentWorking(t, e, "lane-a")
				os.WriteFile(first, []byte("which port?\nRESULT: BLOCKED which port?\n"), 0o644)
				e.setAgent(pane, "idle")
				if code, out, errs := e.run("wait", "lane-a", "--foreground", "--timeout-min", "0.05"); code != 0 {
					t.Fatalf("its first result: %d %s %s", code, out, errs)
				}
				argv := []string{"send", "lane-a", "use 8080", "--no-wait"} // an addendum: the same result file
				if older != "the addendum's file before its result" {
					argv = append(argv, "--new-result")
				}
				if code, out, errs := e.run(argv...); code != 0 {
					t.Fatal(code, out, errs)
				}
				e.setAgent(pane, "working")
				kindCheckpoint(t, e.statePath("lane-a", ".checkpoints"), pane, "question", "8080 is in use, try 8081?")
				read := []string{"result", "lane-a"}
				if older != "the addendum's file before its result" {
					read = append(read, "--file", first)
				}
				if code, out, errs := e.run(read...); code != 0 || !strings.Contains(out, "RESULT: BLOCKED which port?") ||
					strings.Contains(out, "Checkpoints since the send") {
					t.Fatalf("the read: %d %s %s", code, out, errs)
				}
				if code, out, errs := e.run("status"); code != 0 || !strings.Contains(out, "  not told yet: checkpoint") {
					t.Fatalf("status: %d %s %s", code, out, errs)
				}
				if code, out, errs := e.run("wait", "lane-a", "--foreground", "--timeout-min", "0.05"); code != 4 ||
					!strings.Contains(out, "CHECKPOINT 8080 is in use, try 8081?") {
					t.Fatalf("its question: %d %s %s", code, out, errs)
				}
			})
		})
	}
}
