package lane

// tools/mux/tests/lane/test_lane_wait_record.py, part 4: a result or checkpoint before the lane exits, bare panes'
// own loomux-jobs, the fan-out's re-arm, the delivery row, a forwarded watch's replacement marker and late commits.

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
)

func TestAResultWrittenBeforeTheLaneExitsOutranksGone(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fake := e.fake
		wroteThenExited := func(pane, path string) {
			os.WriteFile(path, []byte(waitResult), 0o644)
			fake.Vanish(pane)
		}
		waited := func(how string, setup func(pane, path string)) {
			pane, path := task(t, e, fmt.Sprintf("bare-%d", fake.paneCount()))
			setup(pane, path)
			code, out, errs := e.run("wait", pane, "--foreground", "--timeout-min", "0.05")
			if code != 0 || !strings.Contains(out, path+" ends with 'RESULT: done'") || strings.Contains(out, "its pane exited or was closed") {
				t.Errorf("%s: %s %s", how, out, errs)
			}
		}
		waited("a reconnect", func(pane, path string) {
			fake.Drops, fake.OnDrop = 1, func() { wroteThenExited(pane, path) }
		})
		waited("the pre-wait", func(pane, path string) {
			_, directory := recordOf(e, pane, "")
			UpdateAssignment(directory, e.where(pane), func(data *jsonvalue.Object) { data.Set("submitted", "unconfirmed") }, "")
			fake.onWaitState = func(target string, until []string, timeoutMS int) (string, string) {
				if strings.Join(until, ",") == "working" {
					wroteThenExited(pane, path)
				}
				return fake.waitState(target, until, timeoutMS)
			}
		})
		fake.onWaitState = nil
		waited("the polling round", func(pane, path string) {
			fake.Streams = false
			fake.onWaitState = func(target string, until []string, timeoutMS int) (string, string) {
				if strings.Join(until, ",") == "blocked" {
					wroteThenExited(pane, path)
				}
				return fake.waitState(target, until, timeoutMS)
			}
		})
		waited("the polling round, then a dialog", func(pane, path string) {
			fake.Streams = false
			fake.onWaitState = func(target string, until []string, timeoutMS int) (string, string) {
				if strings.Join(until, ",") == "blocked" && !exists(path) {
					os.WriteFile(path, []byte(waitResult), 0o644)
					e.setPane(pane, func(p *fakes.Pane) { p.Agent, p.Note = strPtr("blocked"), strPtr("allow this?") })
				}
				return fake.waitState(target, until, timeoutMS)
			}
		})
	})
}

func TestACheckpointRecordedBeforeTheLaneExitsIsGivenBeforeGone(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		pane := e.lane("lane-x", "idle")
		e.run("send", "lane-x", "task", "--no-wait")
		e.fake.Drops, e.fake.OnDrop = 1, func() {
			checkpointLine(e, "lane-x", "the last step")
			e.fake.Vanish(pane)
		}
		if code, out, errs := e.run("wait", "lane-x", "--foreground", "--timeout-min", "0.05"); code != 4 || !strings.Contains(out, "CHECKPOINT the last step") {
			t.Fatal(code, out, errs)
		}
		if _, out, errs := e.run("wait", "lane-x", "--foreground", "--timeout-min", "0.05"); !strings.Contains(out, "its pane exited or was closed") {
			t.Error(out, errs)
		}
	})
}

func TestAnUnnamedBarePaneWithNoResultFileIsJudgedByTheEngine(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		pane := e.fake.AddPane("editor", "")
		e.setAgent(pane, "idle")
		e.run("send", pane, "task", "--no-wait")
		if record, _ := recordOf(e, pane, ""); record == nil || record.Value("result_path") != nil {
			t.Fatal(record)
		}
		e.setAgent(pane, "idle")
		savedRows, savedJob := muxJobRows, trackerJob
		t.Cleanup(func() { muxJobRows, trackerJob = savedRows, savedJob })
		muxJobRows = func() ([]*jsonvalue.Object, error) {
			return []*jsonvalue.Object{jsonvalue.NewObject("name", "build", "owner_pane", pane, "state", "running", "duration_s", 5.0)}, nil
		}
		trackerJob = func(lane, target string, since float64) *Job { return OwnMuxJob(lane, target, since) }
		if code, out, errs := e.run("wait", pane, "--foreground", "--timeout-min", "0.005"); code != 0 || !strings.Contains(out, "wait timed out") {
			t.Error(out, errs)
		}
	})
}

func TestABarePaneNamedLikeALaneFiltersMuxJobsByItsPane(t *testing.T) {
	stateDirFixture(t)
	saved := muxJobRows
	t.Cleanup(func() { muxJobRows = saved })
	muxJobRows = func() ([]*jsonvalue.Object, error) {
		return []*jsonvalue.Object{jsonvalue.NewObject("name", "theirs", "owner_lane", "editor", "owner_generation", "g1", "state", "running"),
			jsonvalue.NewObject("name", "mine", "owner_pane", "ws1:p9", "state", "running", "duration_s", 3.0)}, nil
	}
	if found := OwnMuxJob("editor", "ws1:p9", 1.0); found == nil || found.Command != "mine" {
		t.Error(found)
	}
}

func TestAWatchOverMachinesRearmsInOneLineOnlyWhenEveryReportingGroupNamesItsLanes(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		remote := jsonvalue.NewObject("machine", "box2", "backend", "herdr", "target", "box2")
		savedPointer, savedCall := fanOutPointer, fanOutCall
		t.Cleanup(func() { fanOutPointer, fanOutCall = savedPointer, savedCall })
		fanOutPointer = func(lane string) *jsonvalue.Object {
			if strings.HasPrefix(lane, "far") {
				return remote
			}
			return nil
		}
		watched := func(answers map[string]*Answer) []string {
			fanOutCall = func(target Target, command *Command, _ CallOptions) (*Answer, error) {
				if !target.Local {
					// sleep virtual: the other machine answers later, on the bubble's clock
					time.Sleep(300 * time.Millisecond)
				}
				return answers[command.Lanes[0]], nil
			}
			text, _, _ := FanOutWatch([]string{"here-a", "far-b"}, 1.0)
			var rearms []string
			for _, line := range strings.Split(text, "\n") {
				if strings.HasPrefix(line, "Re-arm:") {
					rearms = append(rearms, line)
				}
			}
			return rearms
		}
		told := &Answer{Code: 4, Stdout: "CHECKPOINT here-a\nRe-arm: lane watch here-a --timeout-min 1\n", Trailer: jsonvalue.NewObject("rearm", []any{"here-a"})}
		older := &Answer{Code: 4, Stdout: "CHECKPOINT far-b\nRe-arm: lane watch far-b --timeout-min 1\n", Trailer: jsonvalue.NewObject()}
		if got := watched(map[string]*Answer{"here-a": told, "far-b": older}); strings.Join(got, "|") !=
			"Re-arm: lane watch here-a --timeout-min 1|Re-arm: lane watch far-b --timeout-min 1" {
			t.Fatal(got)
		}
		newer := &Answer{Code: 4, Stdout: "CHECKPOINT far-b\nRe-arm: lane watch far-b --timeout-min 1\n", Trailer: jsonvalue.NewObject("rearm", []any{"far-b"})}
		if got := watched(map[string]*Answer{"here-a": told, "far-b": newer}); strings.Join(got, "|") != "Re-arm: lane watch here-a far-b --timeout-min 1" {
			t.Fatal(got)
		}
		refused := &Answer{Code: 3, Trailer: jsonvalue.NewObject("error", "stale", "message", "far-b: not the lane started")}
		local := &Answer{Code: 0}
		fanOutCall = func(target Target, command *Command, _ CallOptions) (*Answer, error) {
			if target.Local {
				time.Sleep(300 * time.Millisecond) // sleep virtual: this machine answers later, on the bubble's clock
			}
			return map[string]*Answer{"here-a": local, "far-b": refused}[command.Lanes[0]], nil
		}
		text, code, _ := FanOutWatch([]string{"here-a", "far-b"}, 1.0)
		if code != 1 || !strings.Contains(text, "lane watch on box2") || strings.Contains(text, "\nRe-arm:") || strings.HasPrefix(text, "Re-arm:") {
			t.Error(code, text)
		}
	})
}

func TestADeliveryRowNamesItsBackendHarnessAndCheckpointKind(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		e.lane("lane-u", "idle")
		e.run("send", "lane-u", "task", "--no-wait")
		checkpointLine(e, "lane-u", "half way")
		if code, out, errs := e.run("wait", "lane-u", "--foreground", "--timeout-min", "0.02"); code != 4 {
			t.Fatal(out, errs)
		}
		var delivered []string
		for _, line := range strings.Split(strings.TrimSpace(fileText(UsagePath())), "\n") {
			row := map[string]any{}
			json.Unmarshal([]byte(line), &row)
			if row["ev"] == "deliver" {
				delivered = append(delivered, fmt.Sprint(row["backend"], "/", row["kind"], "/", row["outcome"], "/", row["checkpoint_kind"]))
			}
		}
		want := fmt.Sprint(e.name, "/", e.startRecord("lane-u").Value("kind"), "/checkpoint/summary")
		if strings.Join(delivered, ",") != want {
			t.Error(delivered, want)
		}
	})
}

func TestAWatchOnALaneOfAnotherMachineIsToldItsReplacementApartFromAWait(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		var seen [][]string
		saved := []any{watchPointer, anyForwarded, fanOutWatch, watchCheckedLane}
		t.Cleanup(func() {
			watchPointer, anyForwarded = saved[0].(func(string) *jsonvalue.Object), saved[1].(func([]string) bool)
			fanOutWatch, watchCheckedLane = saved[2].(func([]string, float64) (string, int, []*Pending)), saved[3].(func(string) (*jsonvalue.Object, error))
		})
		watchPointer = func(string) *jsonvalue.Object { return jsonvalue.NewObject("machine", "box2") }
		anyForwarded = func([]string) bool { return true }
		fanOutWatch = func([]string, float64) (string, int, []*Pending) {
			seen = append(seen, append([]string(nil), ReplacedMarkers...))
			return "lane watch: no event", 0, nil
		}
		watchCheckedLane = func(string) (*jsonvalue.Object, error) { return nil, nil }
		if code, out, errs := e.run("watch", "far-a", "--foreground", "--timeout-min", "0.01"); code != 0 {
			t.Fatal(out, errs)
		}
		if len(seen) != 1 || strings.Join(seen[0], ",") != e.statePath("far-a", ".watch.replaced") ||
			contains(seen[0], ReplacedMarker(e.statePath("far-a", ".pid"))) {
			t.Error(seen)
		}
	})
}

func TestALateCommitOfTheSameCallerNeverMovesItsCheckpointCountsBack(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		pane, _ := task(t, e, "bare-a")
		Backend = e.name // as Main chooses it (task's record read reset the context)
		found := ViewOf(pane, e.fake.Own, nil, true)
		if !advance(found, jsonvalue.NewObject("checkpoints", jsonvalue.NewObject("log", 2, "lines", 0))) ||
			!advance(found, jsonvalue.NewObject("checkpoints", jsonvalue.NewObject("log", 1, "lines", 0))) {
			t.Fatal("not advanced")
		}
		kept, _ := ReadCursor(found.Directory, e.fake.Own, found.SendID())
		if checkpoints, _ := kept.Value("checkpoints").(*jsonvalue.Object); checkpoints == nil || !sameRecord(checkpoints, jsonvalue.NewObject("log", 2, "lines", 0)) {
			t.Error(kept)
		}
	})
}
