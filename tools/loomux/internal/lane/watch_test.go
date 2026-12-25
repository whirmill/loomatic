package lane

// tools/mux/tests/lane/test_lane_watch.py: lane watch and wait delivery (Herdr): precedence, replacement, the
// delivered result.

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

func newWatchDelivery(t *testing.T) *herdrWatchWake {
	w := newHerdrWatchWake(t)
	t.Setenv("FAKE_STATES_FLAVOR", "watch") // the children inherit it through gokit.Env
	return w
}

// watchLane is the suite's make_lane: an assignment sent 5 s ago, no submission or checkpoints.
func (w *herdrWatchWake) watchLane(lane, resultFile, state string) {
	w.setState(lane, state)
	record := map[string]any{"pane_id": "w1:p-" + lane, "kind": "claude", "cwd": w.base, "coordinator": "w1:p7"}
	if resultFile != "" {
		record["result_file"] = resultFile
	}
	os.MkdirAll(w.dir+"/"+lane+"/.meta", 0o755)
	writeJSONFile(w.t, w.dir+"/"+lane+"/.meta/lane.json", record)
	assign(w.t, w.dir, lane, now()-5, resultFile, "", nil)
}

func (w *herdrWatchWake) cursorOf(lane, who string) map[string]any {
	cursor := map[string]any{}
	json.Unmarshal([]byte(fileText(w.dir+"/"+lane+"/.meta/cursor-"+who)), &cursor)
	return cursor
}

func (w *herdrWatchWake) delivered(lane string) any {
	return jsonvalue.ReadObject(w.dir + "/" + lane + "/.meta/assignment.json").Value("delivered")
}

func TestJudgeAndTrackerDeliveredStatePrecedence(t *testing.T) {
	t.Setenv("LANE_IDLE_GRACE_S", "300")
	loadConfig()
	t.Cleanup(func() { loadConfig() })
	unsettled := func(text string) bool { return ResultUnsettledOf(jsonvalue.DecodeObject(text)) }
	if unsettled(`{}`) || unsettled(`{"delivered": {"line": "RESULT: done"}}`) || unsettled(`{"delivered": {"line": "RESULT: done", "state": "idle"}}`) ||
		unsettled(`{"delivered": {"line": "RESULT: done", "state": "done"}}`) || !unsettled(`{"delivered": {"line": "RESULT: done", "state": "working"}}`) {
		t.Fatal("ResultUnsettledOf")
	}
	for _, test := range []struct {
		look Observation
		kind Outcome
		ends bool
	}{
		{Observation{State: "working", HasFile: true, Result: "RESULT: done", Delivered: true, ResultUnsettled: true}, "working", false},
		{Observation{State: "idle", HasFile: true, Result: "RESULT: done", Delivered: true, ResultUnsettled: true}, "settled", true},
		{Observation{State: "idle", HasFile: true, Result: "RESULT: done", Delivered: true, ResultUnsettled: true, Reported: map[string]bool{"settled": true}}, "settled", false},
		{Observation{State: "idle", HasFile: true, Result: "RESULT: done", Delivered: true}, "result", false},
		{Observation{State: "idle", HasFile: true, Result: "RESULT: done v2", ResultUnsettled: true, Reported: map[string]bool{"settled": true}}, "result", true},
	} {
		look := NewObservation(test.look.State) // Look's defaults
		look.HasFile, look.Result, look.Delivered, look.ResultUnsettled = test.look.HasFile, test.look.Result, test.look.Delivered,
			test.look.ResultUnsettled
		if test.look.Reported != nil {
			look.Reported = test.look.Reported
		}
		if verdict := Judge(look); verdict.Kind != test.kind || verdict.Ends != test.ends {
			t.Errorf("%+v: %+v", test.look, verdict)
		}
	}
}

func TestLiveGapReplayAndRearmMatrix(t *testing.T) {
	osTest(t, "it signals a real process ((herdrWatchWake).spawnWatch)")
	w := newWatchDelivery(t)
	r1 := w.base + "/r1.md"
	w.watchLane("lane-gap", r1, "working")
	os.WriteFile(r1, []byte("draft\nRESULT: done\n"), 0o644)
	watch := func(lane, minutes string) laneRun {
		return w.lane([]string{"watch", lane, "--foreground", "--timeout-min", minutes})
	}
	if first := watch("lane-gap", "0.1"); first.code != 0 || !strings.Contains(first.stdout, "ends with 'RESULT: done' (lane working)") ||
		w.cursorOf("lane-gap", "w1:p7")["state"] != "working" || w.delivered("lane-gap") != digestOf(t, r1) {
		t.Fatal(first)
	}
	if read := w.lane([]string{"result", "lane-gap"}); read.code != 0 {
		t.Fatal(read)
	}
	second := w.spawnWatch("lane-gap", "--foreground", "--timeout-min", "0.2")
	armed(t, second, w.dir, "lane-gap")
	time.Sleep(150 * time.Millisecond) // sleep absence: the second watch armed: a replay would have ended it by now
	if !second.running() {
		t.Fatal("the watch ended while lane-gap still works")
	}
	w.setState("lane-gap", "idle")
	if done := second.wait(t, 20*time.Second); done.code != 0 || !strings.Contains(done.stdout, "Herdr lane lane-gap settled: idle") ||
		!contains(stringsOf(w.cursorOf("lane-gap", "w1:p7")["reported"]), "settled") {
		t.Fatal(done)
	}
	if third := watch("lane-gap", "0.01"); third.code != 0 || !strings.Contains(third.stdout, "no event from lane-gap") {
		t.Fatal(third)
	}
	os.WriteFile(r1, []byte("revised\nRESULT: done v2\n"), 0o644)
	if fourth := watch("lane-gap", "0.1"); fourth.code != 0 || !strings.Contains(fourth.stdout, "ends with 'RESULT: done v2' (lane idle)") ||
		w.cursorOf("lane-gap", "w1:p7")["state"] != "idle" {
		t.Fatal(fourth)
	}
	if fifth := watch("lane-gap", "0.01"); fifth.code != 0 || !strings.Contains(fifth.stdout, "no event from lane-gap") {
		t.Fatal(fifth)
	}
	w.lane([]string{"result", "lane-gap"})
	if sixth := watch("lane-gap", "0.01"); sixth.code != 0 || !strings.Contains(sixth.stdout, "no event from lane-gap") {
		t.Fatal(sixth)
	}
	r2 := w.base + "/r2.md"
	w.watchLane("lane-now", r2, "working")
	os.WriteFile(r2, []byte("RESULT: done\n"), 0o644)
	if told := watch("lane-now", "0.1"); !strings.Contains(told.stdout, "ends with 'RESULT: done' (lane working)") {
		t.Fatal(told)
	}
	w.lane([]string{"result", "lane-now"})
	w.setState("lane-now", "done")
	began := time.Now()
	if atOnce := watch("lane-now", "0.2"); atOnce.code != 0 || time.Since(began) >= 3*time.Second ||
		!strings.Contains(atOnce.stdout, "Herdr lane lane-now settled: done") {
		t.Error(atOnce)
	}
}
