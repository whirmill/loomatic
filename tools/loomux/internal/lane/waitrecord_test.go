package lane

// tools/mux/tests/lane/test_lane_wait_record.py: the wait engine on the assignment record (#234 B4), in process
// against the fake provider, on each backend in turn.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
)

const waitResult = "findings\nRESULT: done\n"

// recordOf is the target's current assignment record (a bare pane's, or lane's) and its directory.
func recordOf(e *engine, target, lane string) (*jsonvalue.Object, string) {
	pane := target
	if lane != "" {
		pane = e.fake.NamedAgent(lane)
	}
	return e.assignment(pane, lane)
}

// runAsCaller runs the next commands from terminal pane ("": from none, the default caller).
func runAsCaller(t *testing.T, e *engine, pane string) {
	if pane == "" {
		unsetenv(t, paneEnvOf[e.name])
	} else {
		t.Setenv(paneEnvOf[e.name], pane)
	}
}

// task is a bare agent sent a task with a new result file: its pane and result file.
func task(t *testing.T, e *engine, name string) (string, string) {
	t.Helper()
	pane := e.bare(name, "idle")
	if code, out, errs := e.run("send", name, "task", "--no-wait", "--new-result"); code != 0 {
		t.Fatal(out, errs)
	}
	record, _ := recordOf(e, pane, "")
	if record == nil || !record.Truthy("result_path") {
		t.Fatal("no result path")
	}
	return pane, record.Value("result_path").(string)
}

// checkpointLine is a checkpoint the lane recorded.
func checkpointLine(e *engine, lane, text string) {
	path := e.statePath(lane, ".checkpoints")
	os.MkdirAll(filepath.Dir(path), 0o755)
	data, _ := json.Marshal(map[string]any{"time": time.Now().Format("2006-01-02T15:04:05-0700"), "pane": "x", "kind": "summary", "text": text})
	appendLine(path, string(data))
}

// setAgent sets the pane's agent state on the fake, under its pane lock: a background run may be reading it (#517).
func (e *engine) setAgent(pane, state string) {
	e.fake.panes.Lock()
	defer e.fake.panes.Unlock()
	e.table(pane).Agent = strPtr(state)
}

func TestWaitRearmsTheCurrentPathAndNeverAllocates(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		pane, path := task(t, e, "bare-a")
		e.setAgent(pane, "idle")
		os.WriteFile(path, []byte(waitResult), 0o644)
		if code, out, errs := e.run("wait", pane, "--foreground", "--timeout-min", "0.02"); code != 0 || !strings.Contains(out, path+" ends with 'RESULT: done'") {
			t.Fatal(out, errs)
		}
		lanePane := e.lane("lane-a", "idle")
		e.run("send", "lane-a", "task", "--no-wait", "--new-result")
		record, _ := recordOf(e, lanePane, "lane-a")
		reserved, _ := ReservedDir("lane-a")
		resultPath := record.Value("result_path").(string)
		if dirNames(reserved) != filepath.Base(resultPath) {
			t.Fatal(dirNames(reserved))
		}
		e.setAgent(lanePane, "idle")
		os.WriteFile(resultPath, []byte(waitResult), 0o644)
		if code, out, errs := e.run("wait", "lane-a", "--foreground", "--timeout-min", "0.02"); code != 0 ||
			!strings.Contains(out, resultPath+" ends with 'RESULT: done'") || dirNames(reserved) != filepath.Base(resultPath) {
			t.Error(out, errs)
		}
	})
}

func TestAResultReadOnceIsSilentOnALateIdle(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		pane, path := task(t, e, "bare-a")
		os.WriteFile(path, []byte(waitResult), 0o644)
		e.setAgent(pane, "idle")
		if _, out, errs := e.run("wait", pane, "--foreground", "--timeout-min", "0.02"); !strings.Contains(out, "ends with 'RESULT: done'") {
			t.Fatal(out, errs)
		}
		record, directory := recordOf(e, pane, "")
		cursor, _ := ReadCursor(directory, e.fake.Own, record.Value("send_id"))
		if record.Value("delivered") != digestOf(t, path) || cursor.Value("result") != digestOf(t, path) || cursor.Value("kind") != "result" {
			t.Fatal(record, cursor)
		}
		e.fake.Pending = []*provider.Event{{Kind: "state", Panes: []string{pane}, State: "idle", HasState: true},
			{Kind: "state", Panes: []string{pane}, State: "done", HasState: true}}
		if code, out, errs := e.run("wait", pane, "--foreground", "--timeout-min", "0.005"); code != 0 || !strings.Contains(out, "wait timed out") ||
			strings.Contains(out, "RESULT: done") || strings.Contains(out, "settled") {
			t.Error(out, errs)
		}
	})
}

func TestAResultToldWhileTheLaneStillWorksLeavesItsSettleToTheNextWait(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		pane, path := task(t, e, "bare-a")
		os.WriteFile(path, []byte(waitResult), 0o644)
		e.setAgent(pane, "working")
		if _, out, errs := e.run("wait", pane, "--foreground", "--timeout-min", "0.02"); !strings.Contains(out, "ends with 'RESULT: done'") ||
			!strings.Contains(out, "still working") {
			t.Fatal(out, errs)
		}
		record, directory := recordOf(e, pane, "")
		cursor, _ := ReadCursor(directory, e.fake.Own, record.Value("send_id"))
		if record.Value("delivered") != digestOf(t, path) || cursor.Value("result") != digestOf(t, path) || cursor.Value("state") != "working" {
			t.Fatal(cursor)
		}
		e.setAgent(pane, "idle")
		if code, out, errs := e.run("wait", pane, "--foreground", "--timeout-min", "0.02"); code != 0 || !strings.Contains(out, "settled") ||
			strings.Contains(out, "RESULT: done") {
			t.Error(out, errs)
		}
	})
}

func TestAnAnnouncedResultIsReturnedByTheNextWait(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		pane, path := task(t, e, "bare-a")
		e.setAgent(pane, "idle")
		os.WriteFile(path, []byte(waitResult), 0o644)
		_, directory := recordOf(e, pane, "")
		UpdateAssignment(directory, e.where(pane), func(data *jsonvalue.Object) { data.Set("announced", digestOf(t, path)) }, "")
		if code, out, errs := e.run("wait", pane, "--foreground", "--timeout-min", "0.02"); code != 0 || !strings.Contains(out, path+" ends with 'RESULT: done'") {
			t.Fatal(out, errs)
		}
		if after, _ := recordOf(e, pane, ""); after.Value("announced") != digestOf(t, path) || after.Value("delivered") != digestOf(t, path) {
			t.Error(after)
		}
	})
}

func TestANewSendClearsAnnouncedAndDelivered(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		t.Setenv("LANE_GUARD_SETTLE_S", "0")
		pane := e.lane("lane-a", "idle")
		settle := func(path string) []string {
			os.WriteFile(path, []byte(waitResult), 0o644)
			e.setAgent(pane, "idle")
			e.fake.Notices = nil
			Hook(e.fake, "pane.agent_status_changed", pane, "idle")
			var titles []string
			for _, notice := range e.fake.Notices {
				titles = append(titles, notice.Title)
			}
			return titles
		}
		nobody := "Lane lane-a has a result nobody is waiting for"
		e.run("send", "lane-a", "task", "--no-wait", "--new-result")
		first, _ := recordOf(e, pane, "lane-a")
		path := first.Value("result_path").(string)
		if titles := settle(path); strings.Join(titles, "|") != nobody {
			t.Fatal(titles)
		}
		told := func() [2]any {
			record, _ := recordOf(e, pane, "lane-a")
			return [2]any{record.Value("announced"), record.Value("delivered")}
		}
		if told() != [2]any{digestOf(t, path), nil} || len(settle(path)) != 0 {
			t.Fatal(told())
		}
		if code, out, errs := e.run("wait", "lane-a", "--foreground", "--timeout-min", "0.02"); code != 0 || !strings.Contains(out, path+" ends with 'RESULT: done'") ||
			told() != [2]any{digestOf(t, path), digestOf(t, path)} {
			t.Fatal(out, errs)
		}
		e.run("send", "lane-a", "next task", "--no-wait", "--new-result")
		record, _ := recordOf(e, pane, "lane-a")
		second := record.Value("result_path").(string)
		if jsonvalue.Eq(record.Value("send_id"), first.Value("send_id")) || told() != [2]any{nil, nil} || second == path {
			t.Fatal(record)
		}
		if titles := settle(second); strings.Join(titles, "|") != nobody || told() != [2]any{digestOf(t, second), nil} {
			t.Error(titles, told())
		}
	})
}

func TestStaleAssignmentDataIsRejectedAfterThePaneIDIsReused(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		pane, path := task(t, e, "bare-a")
		e.setAgent(pane, "idle")
		os.WriteFile(path, []byte(waitResult), 0o644)
		if _, out, _ := e.run("wait", pane, "--foreground", "--timeout-min", "0.02"); !strings.Contains(out, path+" ends with 'RESULT: done'") {
			t.Fatal(out)
		}
		e.fake.Reuse(pane, "editor", "")
		e.setAgent(pane, "idle")
		if code, out, errs := e.run("wait", pane, "--foreground", "--timeout-min", "0.02"); code != 0 || !strings.Contains(out, "settled: idle") ||
			strings.Contains(out, path) {
			t.Error(out, errs)
		}
	})
}

func TestTwoCallersKeepTheirOwnCheckpointCursors(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		e.lane("lane-c", "idle")
		e.run("send", "lane-c", "task", "--no-wait")
		checkpointLine(e, "lane-c", "half way")
		if code, out, errs := e.run("wait", "lane-c", "--foreground", "--timeout-min", "0.02"); code != 4 || !strings.Contains(out, "CHECKPOINT half way") {
			t.Fatal(code, out, errs)
		}
		if code, out, _ := e.run("wait", "lane-c", "--foreground", "--timeout-min", "0.005"); code != 0 || !strings.Contains(out, "wait timed out") {
			t.Fatal(out)
		}
		runAsCaller(t, e, e.fake.AddPane("second-coordinator", ""))
		if code, out, errs := e.run("wait", "lane-c", "--foreground", "--timeout-min", "0.02"); code != 4 || !strings.Contains(out, "CHECKPOINT half way") {
			t.Error(code, out, errs)
		}
	})
}

var _ = fakes.New
