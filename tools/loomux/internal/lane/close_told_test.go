package lane

// A lane whose RESULT: done its coordinator was told already: wait --close-on-done closes it once it settles, and
// status marks it [DONE, NOT CLOSED] while it stays open idle.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	if kept.code != 0 || !strings.Contains(kept.stdout, "--close-on-done: left open") ||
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
	l.nameResult("lane-s", l.resultFile("findings\nRESULT: done\nfollow-up asked\n"))
	if followUp := l.lane([]string{"status"}); strings.Contains(followUp.stdout, "DONE, NOT CLOSED") {
		t.Fatal(followUp)
	}
	os.Remove(l.cwd + "/result.md")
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

func TestAForwardedRowDropsDoneNotClosedWhenAWaitHereFollowsTheLane(t *testing.T) {
	_, warnings := DoneNotClosedFlags("lane-f", "idle")
	row := func() *jsonvalue.Object {
		return jsonvalue.NewObject("lane", "lane-f", "wait_armed", false, "marks", []any{DoneNotClosed},
			"warnings", []any{warnings[0], "other"})
	}
	if here := jsonvalue.Dump(forwardedArmed(row(), true, false)); strings.Contains(here, DoneNotClosed) ||
		strings.Contains(here, doneNotClosedWarning) || !strings.Contains(here, "\"other\"") {
		t.Errorf("armed here: %s", here)
	}
	if none := jsonvalue.Dump(forwardedArmed(row(), false, false)); !strings.Contains(none, DoneNotClosed) {
		t.Errorf("armed nowhere: %s", none)
	}
	if marks, _ := DoneNotClosedFlags("lane-f", "unknown"); len(marks) != 0 {
		t.Error(marks)
	}
}
