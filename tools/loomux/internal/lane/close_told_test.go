package lane

// A lane whose RESULT: done its coordinator was told already: wait --close-on-done closes it once it settles, and
// status marks it [DONE, NOT CLOSED] while it stays open idle.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// tellResult runs a plain wait that tells lane's result to the caller and leaves the lane open.
func (l *lifecycle) tellResult(lane string) {
	l.t.Helper()
	told := l.lane([]string{"wait", lane})
	if told.code != 0 || !strings.Contains(told.stdout, "ends with") || !contains(l.labels(), lane) {
		l.t.Fatal(told)
	}
}

// toldWhile rewrites the caller's cursors of lane as if the result had been told while the lane was in state (a
// listener tells a result written before the lane's turn ends: `RESULT: done (lane working)`).
func (l *lifecycle) toldWhile(lane, state string) {
	l.t.Helper()
	cursors, _ := filepath.Glob(filepath.Join(l.lanes(), lane, ".meta", "cursor-*"))
	if len(cursors) == 0 {
		l.t.Fatal("no cursor")
	}
	for _, path := range cursors {
		cursor := map[string]any{}
		if err := json.Unmarshal([]byte(fileText(path)), &cursor); err != nil {
			l.t.Fatal(err)
		}
		if _, ok := cursor["result"].(string); !ok {
			l.t.Fatalf("no told result in %s: %v", path, cursor)
		}
		cursor["state"] = state
		writeJSONFile(l.t, path, cursor)
	}
}

func TestWaitCloseOnDoneClosesALaneWhoseDoneResultWasToldWhileItWasIdle(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-t", l.cwdArgs("claude"))
	l.nameResult("lane-t", l.resultFile("findings\nRESULT: done\n"))
	l.tellResult("lane-t")
	closed := l.lane([]string{"wait", "lane-t", "--close-on-done", "--timeout-min", "0.05"})
	if closed.code != 0 || !strings.Contains(closed.stdout, "told to you before: not given again") ||
		!strings.Contains(closed.stdout, "--close-on-done: lane-t: pane w1:p2 closed and released") ||
		strings.Join(l.labels(), ",") != "coordinator" {
		t.Fatal(closed)
	}
}

func TestWaitCloseOnDoneClosesALaneWhoseDoneResultWasToldWhileItWasWorking(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-w", l.cwdArgs("claude"))
	l.nameResult("lane-w", l.resultFile("findings\nRESULT: done\n"))
	l.tellResult("lane-w")
	l.toldWhile("lane-w", "working")
	l.setStatus("lane-w", "working")
	closed := l.lane([]string{"wait", "lane-w", "--close-on-done", "--timeout-min", "0.05"})
	if closed.code != 0 || !strings.Contains(closed.stdout, "The lane is idle.") ||
		!strings.Contains(closed.stdout, "--close-on-done: lane-w: pane w1:p2 closed and released") ||
		strings.Join(l.labels(), ",") != "coordinator" {
		t.Fatal(closed)
	}
}

func TestWaitCloseOnDoneSaysWhyItLeavesOpenALaneWhoseToldResultIsNotDone(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-k", l.cwdArgs("claude"))
	l.nameResult("lane-k", l.resultFile("RESULT: BLOCKED which database?\n"))
	l.tellResult("lane-k")
	kept := l.lane([]string{"wait", "lane-k", "--close-on-done", "--timeout-min", "0.05"})
	if kept.code != 0 || !strings.Contains(kept.stdout, "--close-on-done: left open (its result is not RESULT: done)") ||
		!strings.Contains(kept.stdout, "Relay the answer") || !contains(l.labels(), "lane-k") ||
		len(l.callsOf("pane close")) != 0 {
		t.Fatal(kept)
	}
}

func TestStatusMarksAnIdleLaneWhoseDoneResultWasToldAndNotClosed(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-s", l.cwdArgs("claude"))
	l.nameResult("lane-s", l.resultFile("findings\nRESULT: done\n"))
	if unread := l.lane([]string{"status"}); strings.Contains(unread.stdout, "DONE, NOT CLOSED") {
		t.Fatal(unread)
	}
	l.tellResult("lane-s")
	shown := l.lane([]string{"status"})
	if shown.code != 0 || !strings.Contains(shown.stdout, "[DONE, NOT CLOSED]") ||
		!strings.Contains(shown.stdout, "close it once you accept that result (lane close lane-s)") {
		t.Fatal(shown)
	}
	if row := l.statusRows()["lane-s"]; !contains(stringList(row["marks"]), "DONE, NOT CLOSED") {
		t.Fatal(row)
	}
	if sent := l.lane([]string{"send", "lane-s", "one more check", "--no-wait"}); sent.code != 0 {
		t.Fatal(sent)
	}
	l.setStatus("lane-s", "idle")
	if followUp := l.lane([]string{"status"}); followUp.code != 0 || strings.Contains(followUp.stdout, "DONE, NOT CLOSED") {
		t.Fatal(followUp)
	}
}

func TestStatusNeverMarksAToldBlockedResultAsDoneNotClosed(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-b", l.cwdArgs("claude"))
	l.nameResult("lane-b", l.resultFile("RESULT: BLOCKED which database?\n"))
	l.tellResult("lane-b")
	if shown := l.lane([]string{"status"}); shown.code != 0 || strings.Contains(shown.stdout, "DONE, NOT CLOSED") {
		t.Fatal(shown)
	}
}

func TestACloseRefusedOnAWorkingLaneNamesTheWaitThatClosesItOnceSettled(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-r", l.cwdArgs("claude"))
	l.setStatus("lane-r", "working")
	refused := l.lane([]string{"close", "lane-r"})
	if refused.code == 0 || !strings.Contains(refused.stdout, "lane wait lane-r --close-on-done closes it when it settles") ||
		!contains(l.labels(), "lane-r") {
		t.Fatal(refused)
	}
}

func TestAForwardedRowKeepsDoneNotClosedUnderAWatchAndDropsItForAWait(t *testing.T) {
	_, warnings := DoneNotClosedFlags("lane-f", "idle")
	row := func() *jsonvalue.Object {
		return jsonvalue.NewObject("lane", "lane-f", "wait_armed", false, "marks", []any{DoneNotClosed},
			"warnings", []any{warnings[0], "other"})
	}
	// a watch or listener here (AnyWait, not LaneWaitArmed) closes nothing: the mark stays
	if watched := jsonvalue.Dump(forwardedArmed(row(), true, true)); !strings.Contains(watched, DoneNotClosed) {
		t.Errorf("watched here: %s", watched)
	}
	if waited := jsonvalue.Dump(withoutMark(row(), DoneNotClosed, doneNotClosedWarning)); strings.Contains(waited, DoneNotClosed) ||
		strings.Contains(waited, doneNotClosedWarning) || !strings.Contains(waited, "\"other\"") {
		t.Errorf("waited here: %s", waited)
	}
	if marks, _ := DoneNotClosedFlags("lane-f", "unknown"); len(marks) != 0 {
		t.Error(marks)
	}
}

// A watch follows every open lane and closes none: it leaves [DONE, NOT CLOSED] shown (a live listener the same).
func TestARunningWatchLeavesDoneNotClosedShown(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-v", l.cwdArgs("claude"))
	l.nameResult("lane-v", l.resultFile("findings\nRESULT: done\n"))
	l.tellResult("lane-v")
	l.constants["mux_lane.config.WATCH_POLL_S"] = 0.2
	watcher := l.spawn([]string{"watch", "lane-v", "--timeout-min", "0.3"}, "LANE_IDLE_GRACE_S=600")
	defer watcher.stop(t)
	waitUntil(10*time.Second, func() bool { return exists(watchMarkerPath(l.lanes(), "lane-v")) })
	if row := l.statusRows()["lane-v"]; row["wait_armed"] != true || !contains(stringList(row["marks"]), DoneNotClosed) {
		t.Fatal(row)
	}
}

// A lane left open by a --close-on-done wait on its told result (not RESULT: done): its settle is recorded as told.
func TestALaneLeftOpenOnAToldResultIsNotToldSettledAgain(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-o", l.cwdArgs("claude"))
	l.nameResult("lane-o", l.resultFile("RESULT: BLOCKED which database?\n"))
	l.tellResult("lane-o")
	l.toldWhile("lane-o", "working")
	l.setStatus("lane-o", "working")
	if kept := l.lane([]string{"wait", "lane-o", "--close-on-done", "--timeout-min", "0.05"}); kept.code != 0 ||
		!strings.Contains(kept.stdout, "The lane is idle.") || !contains(l.labels(), "lane-o") {
		t.Fatal(kept)
	}
	// its settle is the caller's now (once per send): a later wait, watch or listener does not tell it again
	cursors, _ := filepath.Glob(filepath.Join(l.lanes(), "lane-o", ".meta", "cursor-*"))
	for _, path := range cursors {
		cursor := map[string]any{}
		json.Unmarshal([]byte(fileText(path)), &cursor)
		if !contains(stringList(cursor["reported"]), "settled") {
			t.Fatal(cursor)
		}
	}
}

// Both backends: a result told by `lane result` is marked, then closed by wait --close-on-done.
func TestAToldDoneLaneIsMarkedThenClosedOnEachBackend(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fromClaudeCode(t)
		e.startedLane("lane-e")
		file := e.newTask("lane-e", "go")
		os.WriteFile(file, []byte("RESULT: done\n"), 0o644)
		if _, out, _ := e.run("result", "lane-e"); !strings.Contains(out, "complete") {
			t.Fatal(out)
		}
		if _, out, _ := e.run("status"); !strings.Contains(out, "[DONE, NOT CLOSED]") {
			t.Fatal(out)
		}
		code, out, errs := e.run("wait", "lane-e", "--close-on-done", "--timeout-min", "0.05")
		if code != 0 || !strings.Contains(out, "told to you before: not given again") ||
			!strings.Contains(out, "--close-on-done: lane-e: pane") || !strings.Contains(out, "closed and released") {
			t.Fatal(code, out, errs)
		}
	})
}

// A forwarded watch's .remote-pid marker hides no [DONE, NOT CLOSED]; a forwarded wait's, or an older one naming no
// command, does.
func TestARemoteWatchMarkerIsNoLaneWait(t *testing.T) {
	dir := t.TempDir()
	for _, test := range []struct {
		body  string
		waits bool
	}{
		{`{"pid": 1, "lane": "far-a", "command": "watch"}`, false},
		{`{"pid": 1, "lane": "far-a", "command": "wait"}`, true},
		{`{"pid": 1, "lane": "far-a"}`, true},
	} {
		path := filepath.Join(dir, "far-a.remote-pid")
		os.WriteFile(path, []byte(test.body), 0o644)
		if got := remoteMarkerWaits(path); got != test.waits {
			t.Errorf("%s: %v", test.body, got)
		}
	}
	if remoteMarkerWaits(filepath.Join(dir, "absent")) {
		t.Error("absent")
	}
}
