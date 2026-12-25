package lane

// tools/mux/tests/lane/test_lane_wait_record.py, part 2: the default caller, a result judged by its assignment,
// addenda, a rewrite while the wait settles, and when the cursor and `delivered` are written.

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
)

func TestTheSharedDefaultCallerReplaysRatherThanLoses(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		runAsCaller(t, e, "")
		pane := e.lane("lane-d", "idle")
		e.run("send", "lane-d", "task", "--no-wait")
		checkpointLine(e, "lane-d", "half way")
		for range 2 {
			if code, out, errs := e.run("wait", "lane-d", "--foreground", "--timeout-min", "0.02"); code != 4 || !strings.Contains(out, "CHECKPOINT half way") {
				t.Fatal(code, out, errs)
			}
		}
		target, path := task(t, e, "bare-a")
		e.setAgent(target, "idle")
		os.WriteFile(path, []byte(waitResult), 0o644)
		if code, out, errs := e.run("wait", target, "--foreground", "--timeout-min", "0.02"); code != 0 || !strings.Contains(out, "ends with 'RESULT: done'") ||
			strings.Contains(out, "already delivered") {
			t.Fatal(out, errs)
		}
		if code, out, errs := e.run("wait", target, "--foreground", "--timeout-min", "0.02"); code != 0 ||
			!strings.Contains(out, "ends with 'RESULT: done' (already delivered before: given again)") {
			t.Fatal(out, errs)
		}
		record, directory := recordOf(e, target, "")
		cursor, _ := CursorPath(directory, "default")
		if record.Value("delivered") != digestOf(t, path) || exists(cursor) || deref(e.paneView(pane).Agent) != "working" {
			t.Error(record, cursor)
		}
	})
}

func TestAResultIsJudgedByItsAssignmentNotItsFileTime(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		pane, path := task(t, e, "bare-a")
		record, _ := recordOf(e, pane, "")
		e.setAgent(pane, "idle")
		os.WriteFile(path, []byte(waitResult), 0o644)
		before := time.Unix(0, int64((floatOf(record.Value("sent"))-60)*1e9))
		os.Chtimes(path, before, before)
		if code, out, errs := e.run("wait", pane, "--foreground", "--timeout-min", "0.02"); code != 0 || !strings.Contains(out, path+" ends with 'RESULT: done'") {
			t.Error(out, errs)
		}
	})
}

func TestAnOldResultLineIsNeverTakenAsFresh(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		pane, path := task(t, e, "bare-a")
		e.setAgent(pane, "idle")
		os.WriteFile(path, []byte(waitResult), 0o644)
		if code, out, _ := e.run("wait", pane, "--foreground", "--timeout-min", "0.02"); code != 0 || !strings.Contains(out, "ends with 'RESULT: done'") {
			t.Fatal(out)
		}
		if code, _, _ := e.run("send", pane, "also this", "--no-wait"); code != 0 || deref(e.paneView(pane).Agent) != "working" {
			t.Fatal("the addendum")
		}
		if code, out, _ := e.run("wait", pane, "--foreground", "--timeout-min", "0.005"); code != 0 || !strings.Contains(out, "wait timed out") ||
			strings.Contains(out, "RESULT: done") {
			t.Fatal(out)
		}
		e.setAgent(pane, "blocked")
		e.setPane(pane, func(p *fakes.Pane) { p.Note = strPtr("allow edits?") })
		if code, out, _ := e.run("wait", pane, "--foreground", "--timeout-min", "0.02"); code != 0 || !strings.Contains(out, "settled: blocked") ||
			!strings.Contains(out, "allow edits?") || strings.Contains(out, "RESULT: done") {
			t.Fatal(out)
		}
		e.setPane(pane, func(p *fakes.Pane) { p.Note = nil })
		os.WriteFile(path, []byte("findings, amended\nRESULT: done\n"), 0o644)
		e.setAgent(pane, "idle")
		if code, out, _ := e.run("wait", pane, "--foreground", "--timeout-min", "0.02"); code != 0 || !strings.Contains(out, path+" ends with 'RESULT: done'.") ||
			strings.Contains(out, "already delivered") {
			t.Error(out)
		}
	})
}

// addendumWaitsForTheLanesAnswer: an addendum sent while the result file ends with old: its own wait does not end on
// it, and the lane's rewrite is the addendum's answer.
func addendumWaitsForTheLanesAnswer(t *testing.T, e *engine, pane, path, old string) {
	t.Helper()
	if code, out, _ := e.run("send", pane, "use 8080", "--foreground", "--timeout-min", "0.005"); code != 0 || !strings.Contains(out, "wait timed out") ||
		strings.Contains(out, old) {
		t.Fatal(out)
	}
	record, _ := recordOf(e, pane, "")
	if atSend, _ := record.Value("at_send").(*jsonvalue.Object); atSend == nil || atSend.Value("digest") != digestOf(t, path) {
		t.Fatal(record)
	}
	e.setAgent(pane, "blocked")
	if code, out, _ := e.run("wait", pane, "--foreground", "--timeout-min", "0.02"); code != 0 || !strings.Contains(out, "settled: blocked") || strings.Contains(out, old) {
		t.Fatal(out)
	}
	os.WriteFile(path, []byte("port 8080 in use\nRESULT: done\n"), 0o644)
	e.setAgent(pane, "idle")
	if code, out, _ := e.run("wait", pane, "--foreground", "--timeout-min", "0.02"); code != 0 || !strings.Contains(out, path+" ends with 'RESULT: done'.") {
		t.Error(out)
	}
}

func TestAMidFlightAddendumNeverEndsOnTheResultBeforeIt(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		pane, path := task(t, e, "bare-a")
		os.WriteFile(path, []byte("first pass\nRESULT: done\n"), 0o644)
		addendumWaitsForTheLanesAnswer(t, e, pane, path, "first pass")
	})
}

func TestASecondCallerAnsweringAResultNeverGetsItBack(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		pane, path := task(t, e, "bare-a")
		e.setAgent(pane, "idle")
		os.WriteFile(path, []byte("RESULT: BLOCKED which port?\n"), 0o644)
		if code, out, _ := e.run("wait", pane, "--foreground", "--timeout-min", "0.02"); code != 0 || !strings.Contains(out, "RESULT: BLOCKED which port?") {
			t.Fatal(out)
		}
		runAsCaller(t, e, e.fake.AddPane("second-coordinator", ""))
		addendumWaitsForTheLanesAnswer(t, e, pane, path, "which port?")
	})
}

func TestTheDefaultCallerAnsweringAResultNeverGetsItBack(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		runAsCaller(t, e, "")
		pane, path := task(t, e, "bare-a")
		e.setAgent(pane, "idle")
		os.WriteFile(path, []byte("RESULT: BLOCKED which port?\n"), 0o644)
		if code, out, _ := e.run("wait", pane, "--foreground", "--timeout-min", "0.02"); code != 0 || !strings.Contains(out, "RESULT: BLOCKED which port?") {
			t.Fatal(out)
		}
		addendumWaitsForTheLanesAnswer(t, e, pane, path, "which port?")
	})
}

func TestAWaitReportsAndDeliversTheFileAsItIsOnceSettled(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		pane, path := task(t, e, "bare-a")
		os.WriteFile(path, []byte("RESULT: done\n"), 0o644)
		e.setAgent(pane, "idle")
		e.fake.onWaitState = func(target string, until []string, timeoutMS int) (string, string) {
			if strings.Join(until, ",") == strings.Join(SettledUntil, ",") {
				os.WriteFile(path, []byte("RESULT: BLOCKED need X\n"), 0o644)
			}
			return e.fake.waitState(target, until, timeoutMS)
		}
		code, out, errs := e.run("wait", pane, "--foreground", "--timeout-min", "0.02", "--close-on-done")
		record, _ := recordOf(e, pane, "")
		if code != 0 || !strings.Contains(out, "ends with 'RESULT: BLOCKED need X'") || strings.Contains(out, "'RESULT: done'") || !strings.Contains(out, "left open") ||
			record.Value("delivered") != digestOf(t, path) || e.paneView(pane) == nil {
			t.Error(out, errs)
		}
	})
}

func TestACursorIsWrittenOnlyWhileTheRecordHoldsTheJudgedSend(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		own := e.fake.Own
		later := func(first, then []string, reuse bool) {
			name := fmt.Sprintf("bare-%d", e.fake.paneCount())
			pane := e.bare(name, "idle")
			if code, out, errs := e.run(append(append([]string{"send", name}, first...), "--no-wait")...); code != 0 {
				t.Fatal(out, errs)
			}
			old := ViewOf(pane, own, nil, true)
			if reuse {
				e.fake.Reuse(pane, "editor again", "")
				e.setPane(pane, func(p *fakes.Pane) { p.Agent, p.AgentName = strPtr("idle"), strPtr(name) })
			}
			if code, out, errs := e.run(append(append([]string{"send", name}, then...), "--no-wait")...); code != 0 {
				t.Fatal(out, errs)
			}
			fresh := ViewOf(pane, own, nil, true)
			sameWhere := (fresh.Where == nil) == (old.Where == nil) && (fresh.Where == nil || *fresh.Where == *old.Where)
			if fresh.Record == nil || (sameWhere && jsonvalue.Eq(fresh.SendID(), old.SendID()) && jsonvalue.Eq(fresh.RecordSent(), old.RecordSent())) {
				t.Fatal("the same send")
			}
			advance(fresh, jsonvalue.NewObject("checkpoints", jsonvalue.NewObject("log", 7, "lines", 0)))
			advance(old, jsonvalue.NewObject("result", strings.Repeat("0", 64), "line", "RESULT: done", "state", "idle"))
			kept, _ := ReadCursor(fresh.Directory, own, fresh.SendID())
			if checkpoints, _ := kept.Value("checkpoints").(*jsonvalue.Object); checkpoints == nil || !sameRecord(checkpoints, jsonvalue.NewObject("log", 7, "lines", 0)) ||
				kept.Has("result") {
				t.Errorf("%v %v %v: %v", first, then, reuse, kept)
			}
		}
		later([]string{"task", "--new-result"}, []string{"next", "--new-result"}, false)
		later([]string{"task", "--new-result"}, []string{"also this"}, false)
		later([]string{"task", "--new-result"}, []string{"task", "--new-result"}, true)
	})
}

// brokenWriter is a reader gone (BrokenPipeError on print).
type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

func TestDeliveredAndTheCursorAreWrittenOnlyOnceTheOutcomeIsPrinted(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		pane, path := task(t, e, "bare-a")
		e.setAgent(pane, "idle")
		os.WriteFile(path, []byte(waitResult), 0o644)
		func() {
			keptOut, keptErr := stdout, stderr
			stdout, stderr = brokenWriter{}, &bytes.Buffer{}
			defer func() { stdout, stderr = keptOut, keptErr }()
			Main([]string{"wait", pane, "--foreground", "--timeout-min", "0.02"}, e.name)
		}()
		record, directory := recordOf(e, pane, "")
		if cursor, _ := ReadCursor(directory, e.fake.Own, record.Value("send_id")); record.Value("delivered") != nil || cursor.Len() != 0 {
			t.Fatal(record, cursor)
		}
		if code, out, errs := e.run("wait", pane, "--foreground", "--timeout-min", "0.02"); code != 0 || !strings.Contains(out, "ends with 'RESULT: done'") {
			t.Fatal(out, errs)
		}
		record, _ = recordOf(e, pane, "")
		if cursor, _ := ReadCursor(directory, e.fake.Own, record.Value("send_id")); record.Value("delivered") != digestOf(t, path) || cursor.Value("result") != digestOf(t, path) {
			t.Error(record, cursor)
		}
	})
}
