package lane

// #470 PR 1, the review round (rev475) and plan section 10: what an advisor reads is delivered to nobody; a wait on an
// advisor lane listens past its delivered result; the advisor's pane is told apart without LOOMATIC_LANE; decisions
// recorded before any send are told once by a wait, a watch or a --mine watch, then no longer owed; status counts
// them without a redundant "checkpoint"; and an advisor lane's `lane status` lists its coordinator's lanes, as that
// coordinator was told them, read-only.

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// stateFiles is every file of the state directory but the lanes' logs, each with its content: what a read-only
// command must leave as it is.
func stateFiles(t *testing.T) string {
	var all []string
	filepath.Walk(StateDir(), func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && !strings.HasSuffix(path, ".log") {
			all = append(all, path+"="+fileText(path))
		}
		return nil
	})
	sort.Strings(all)
	return strings.Join(all, "\n")
}

func TestAnAdvisorsResultReadDeliversNothingAndItsCoordinatorIsStillTold(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		pane := advisorLane(e, "adv-a", "idle")
		e.lane("lane-b", "idle")
		result := e.assign("lane-b", "")
		os.WriteFile(result, []byte("the census\nRESULT: done\n"), 0o644)
		unread := "  result: " + result + ": RESULT: done  "
		if code, out, errs := e.run("status"); code != 0 || !strings.Contains(out, "[result unread (no wait armed)]") ||
			!strings.Contains(out, "  not told yet: result (no wait armed)\n") {
			t.Fatalf("before: %d %s %s %s", code, out, errs, unread)
		}
		before := stateFiles(t)
		back := inLanePane(t, e, "adv-a", pane)
		code, out, errs := e.run("result", "lane-b")
		back()
		if code != 0 || !strings.Contains(out, result+": complete: ends with 'RESULT: done'") {
			t.Fatalf("read: %d %s %s", code, out, errs)
		}
		if after := stateFiles(t); after != before {
			t.Errorf("the advisor's read wrote:\n%s\n---\n%s", before, after)
		}
		if code, out, errs := e.run("status"); code != 0 || !strings.Contains(out, "[result unread (no wait armed)]") ||
			!strings.Contains(out, "  not told yet: result (no wait armed)\n") {
			t.Errorf("after the advisor's read: %d %s %s", code, out, errs)
		}
		// the coordinator's own read is delivered: the test sees a delivery
		if code, out, errs := e.run("result", "lane-b"); code != 0 {
			t.Fatal(code, out, errs)
		}
		if code, out, errs := e.run("status"); code != 0 || strings.Contains(out, "result unread") {
			t.Errorf("after the coordinator's read: %d %s %s", code, out, errs)
		}
	})
}

func TestAWaitOnAnAdvisorLaneEndsOnItsDecisionAfterItsResultWasDelivered(t *testing.T) {
	for _, streams := range []bool{true, false} {
		name := "poll"
		if streams {
			name = "events"
		}
		t.Run(name, func(t *testing.T) {
			eachBackendVirtual(t, func(t *testing.T, e *engine) {
				if streams {
					fileWakes(t, e, 60, 60, nil)
				}
				e.fake.Streams = streams
				if !streams { // the poll's bounded wait for a state, on the bubble's clock (the fake's returns at once)
					e.fake.onWaitState = func(target string, until []string, timeoutMS int) (string, string) {
						state, failure := e.fake.waitState(target, until, 0)
						if failure == "timeout" {
							// sleep virtual: the multiplexer's bounded wait for a state, on the bubble's clock
							time.Sleep(time.Duration(timeoutMS) * time.Millisecond)
						}
						return state, failure
					}
				}
				pane, result := sentWorking(t, e, "adv-a")
				e.updateStart("adv-a", func(data *jsonvalue.Object) { data.Set("role", "advisor").Set("role_class", "advise") })
				os.WriteFile(result, []byte("my advice\nRESULT: done\n"), 0o644)
				e.setAgent(pane, "idle")
				if code, out, errs := e.run("wait", "adv-a", "--foreground", "--timeout-min", "0.05"); code != 0 ||
					!strings.Contains(out, "ends with 'RESULT: done'") {
					t.Fatalf("its result: %d %s %s", code, out, errs)
				}
				log := e.statePath("adv-a", ".checkpoints")
				r := e.background("wait", "adv-a", "--foreground", "--timeout-min", "30")
				if !r.stillRunning(5 * time.Second) {
					t.Fatalf("it ended on a delivered result: %d %s %s", r.code, r.out, r.errs)
				}
				e.setAgent(pane, "working")
				if !r.stillRunning(5 * time.Second) {
					t.Fatalf("it ended on the owner's turn: %d %s %s", r.code, r.out, r.errs)
				}
				e.setAgent(pane, "idle")
				if !r.stillRunning(20 * time.Second) {
					t.Fatalf("it ended once the owner's turn settled: %d %s %s", r.code, r.out, r.errs)
				}
				armed := time.Now()
				kindCheckpoint(t, log, pane, "decision", "the owner: \"keep the limit\". It drops the raise.")
				r.wait(t, time.Minute)
				if r.code != 4 || !strings.Contains(r.out, "lane adv-a: CHECKPOINT OWNER DECISION (relayed by an advisor): the "+
					"owner: \"keep the limit\"") || r.at.Sub(armed) > 30*time.Second {
					t.Errorf("its decision: %d %s %s", r.code, r.out, r.errs)
				}
			})
		})
	}
}

func TestAnAdvisorsPaneIsToldApartWithoutLoomaticLane(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		other := e.lane("lane-b", "idle")
		// no advisor lane recorded: the check asks the multiplexer nothing
		calls := len(e.calls("own_pane"))
		if code, out, errs := e.run("route"); code == -1 || len(e.calls("own_pane")) != calls {
			t.Fatalf("a root paid a pane lookup: %d %s %s %v", code, out, errs, e.calls("own_pane"))
		}
		pane := advisorLane(e, "adv-a", "idle")
		// the coordinator, beside an advisor lane, is no advisor
		if code, out, errs := e.run("send", "lane-b", "go on", "--no-wait"); code != 0 {
			t.Fatalf("the coordinator: %d %s %s", code, out, errs)
		}
		prompts := len(e.paneView(other).Prompts)
		for _, unnamed := range []string{"", "1"} {
			back := inLanePane(t, e, "adv-a", pane)
			os.Unsetenv("LOOMATIC_LANE")
			if unnamed != "" {
				t.Setenv("LOOMATIC_LANE_SHIMS", unnamed) // a lane's environment whose name is gone
			}
			for _, argv := range [][]string{{"send", "lane-b", "go on", "--no-wait"}, {"close", "lane-b"},
				{"wait", "lane-b", "--foreground", "--timeout-min", "0.05"}} {
				code, out, errs := e.run(argv...)
				if code != 1 || !strings.HasPrefix(errs, "lane "+argv[0]+": refused inside advisor lane adv-a (class advise)") {
					t.Errorf("shims %q, %v: %d %q %q", unnamed, argv, code, out, errs)
				}
			}
			back()
			os.Unsetenv("LOOMATIC_LANE_SHIMS")
		}
		if len(e.paneView(other).Prompts) != prompts || e.paneView(other) == nil {
			t.Error("a refused command reached lane-b")
		}
	})
}

func TestDecisionsBeforeAnySendAreToldOnceByAWaitAWatchAndAMineWatch(t *testing.T) {
	for _, argv := range [][]string{{"wait", "adv-a"}, {"watch", "adv-a"}, {"watch", "--mine"}} {
		t.Run(argv[0]+" "+argv[1], func(t *testing.T) {
			eachBackendVirtual(t, func(t *testing.T, e *engine) {
				fileWakes(t, e, 60, 60, nil)
				pane := advisorLane(e, "adv-a", "idle") // started, never sent to: the owner talks to it directly
				log := e.statePath("adv-a", ".checkpoints")
				kindCheckpoint(t, log, pane, "decision", "the owner: \"no paid runners\"")
				if code, out, errs := e.run("status"); code != 0 || !strings.Contains(out, "  not told yet: 1 decision(s) (no wait armed)\n") {
					t.Fatalf("before: %d %s %s", code, out, errs)
				}
				run := append(append([]string{}, argv...), "--foreground", "--timeout-min", "0.05")
				code, out, errs := e.run(run...)
				if code != 4 || !strings.Contains(out, "CHECKPOINT OWNER DECISION (relayed by an advisor): the owner: \"no paid runners\"") {
					t.Fatalf("told: %d %s %s", code, out, errs)
				}
				if code, out, errs := e.run("status"); code != 0 || strings.Contains(out, "not told yet") {
					t.Errorf("still owed: %d %s %s", code, out, errs)
				}
				if code, out, errs := e.run(run...); code != 0 || strings.Contains(out, "CHECKPOINT") {
					t.Errorf("told again: %d %s %s", code, out, errs)
				}
				// the next one, while it follows
				r := e.background(append(append([]string{}, argv...), "--foreground", "--timeout-min", "30")...)
				if !r.stillRunning(5 * time.Second) {
					t.Fatalf("it ended with nothing new: %d %s %s", r.code, r.out, r.errs)
				}
				kindCheckpoint(t, log, pane, "decision", "the owner: \"ship it\"")
				r.wait(t, time.Minute)
				if r.code != 4 || !strings.Contains(r.out, "the owner: \"ship it\"") || strings.Contains(r.out, "no paid runners") {
					t.Errorf("the next: %d %s %s", r.code, r.out, r.errs)
				}
			})
		})
	}
}

func TestStatusCountsAnAdvisorsDecisionsAndAlertsWithoutARedundantCheckpoint(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		pane, _ := sentWorking(t, e, "adv-a") // a consultation still running: no RESULT: line
		e.updateStart("adv-a", func(data *jsonvalue.Object) { data.Set("role", "advisor").Set("role_class", "advise") })
		log := e.statePath("adv-a", ".checkpoints")
		kindCheckpoint(t, log, pane, "decision", "the owner: \"A\"")
		code, out, errs := e.run("status")
		if code != 0 || !strings.Contains(out, "  not told yet: 1 decision(s) (no wait armed)\n") || strings.Contains(out, "checkpoint,") {
			t.Fatalf("%d %s %s", code, out, errs)
		}
		kindCheckpoint(t, log, pane, "alert", "the host is down")
		if code, out, errs := e.run("status"); code != 0 || !strings.Contains(out, "  not told yet: 1 decision(s), 1 alert(s) (no wait armed)\n") {
			t.Errorf("%d %s %s", code, out, errs)
		}
	})
}

func TestAnAdvisorLanesStatusListsItsCoordinatorsLanes(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		pane := advisorLane(e, "adv-a", "idle")
		e.lane("lane-a", "working")
		result := e.assign("lane-a", "")
		os.WriteFile(result, []byte("done\nRESULT: done\n"), 0o644)
		subPane := e.lane("sub-c", "working")
		e.updateStart("sub-c", func(data *jsonvalue.Object) {
			data.Set("role", "coordinator").Set("role_class", "coordinator").Set("orchestrate", true)
		})
		e.lane("lane-d", "idle")
		e.updateStart("lane-d", func(data *jsonvalue.Object) { data.Set("coordinator", subPane).Set("parent", "sub-c").Set("depth", 2) })
		e.lane("lane-o", "working")
		e.updateStart("lane-o", func(data *jsonvalue.Object) { data.Set("coordinator", "w7:p7") })
		before := stateFiles(t)
		back := inLanePane(t, e, "adv-a", pane)
		code, out, errs := e.run("status")
		jsonCode, jsonOut, _ := e.run("status", "--json")
		allCode, allOut, _ := e.run("status", "--all")
		back()
		for _, lane := range []string{"adv-a", "lane-a", "sub-c", "lane-d"} {
			if !strings.Contains(out, "\n"+lane+"  ") {
				t.Errorf("%s not listed", lane)
			}
		}
		// as its coordinator was told: lane-a's result is unread there; nothing is the advisor's to act on
		if code != 0 || strings.Contains(out, "lane-o") || !strings.Contains(out, "[result unread (no wait armed)]") ||
			!strings.Contains(out, "[NO WAIT ARMED]") || strings.Contains(out, "warning:") ||
			strings.Index(out, "\nsub-c  ") > strings.Index(out, "\nlane-d  ") {
			t.Fatalf("%d %s %s", code, out, errs)
		}
		if rows := jsonRows(t, jsonOut); jsonCode != 0 || len(rows) != 4 {
			t.Errorf("json: %d %s", jsonCode, jsonOut)
		}
		if allCode != 0 || !strings.Contains(allOut, "\nlane-o  ") || strings.Contains(allOut, "warning:") {
			t.Errorf("--all: %d %s", allCode, allOut)
		}
		if after := stateFiles(t); after != before {
			t.Errorf("status wrote:\n%s\n---\n%s", before, after)
		}
	})
}
