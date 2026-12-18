package lane

// tools/mux/tests/lane/test_lane_core.py's LaneTests: send and wait on Herdr against the fake herdr CLI (polling).

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tools/mux/internal/pyjson"
)

const settledWait = "herdr agent wait %s --until idle --until done --until blocked --until unknown --timeout %d"

func settledCall(lane string, ms int) string {
	return "herdr agent wait " + lane + " --until idle --until done --until blocked --until unknown --timeout " +
		strconv.Itoa(ms)
}

func TestSendSubmitsWithTheActivityGateThenWaitsInTwoPhases(t *testing.T) {
	f := newHerdrCLIFixture(t)
	done := f.lane([]string{"send", "lane-a", "do it", "--timeout-min", "2", "--no-detach"}, "CODEX_THREAD_ID=thread-1",
		"FAKE_SUBMIT=stalled")
	lines := f.lines()
	if done.code != 0 || len(lines) != 7 {
		t.Fatalf("%s\n%q", done, lines)
	}
	if !reflect.DeepEqual(lines[:2], identityCalls("lane-a")) ||
		lines[2] != "herdr agent prompt lane-a do it --wait --until working --until blocked --timeout 60000" ||
		lines[3] != "herdr agent wait lane-a --until working --timeout 20000" || lines[4] != settledCall("lane-a", 120000) ||
		lines[5] != "herdr agent read lane-a --source recent-unwrapped" ||
		!strings.HasPrefix(lines[6], "codex queue --thread thread-1 --message Herdr lane lane-a settled: done.") ||
		!strings.Contains(f.log("lane-a"), "settled: done") {
		t.Errorf("%q", lines)
	}
}

func TestForegroundPrintsTheOutcomeForClaudeAndPi(t *testing.T) {
	f := newHerdrCLIFixture(t)
	done := f.lane([]string{"wait", "lane-f", "--foreground", "--timeout-min", "1"})
	if done.code != 0 || !strings.Contains(done.stdout, "Herdr lane lane-f settled: done.") {
		t.Fatal(done)
	}
	for _, line := range f.lines() {
		if strings.HasPrefix(line, "codex") {
			t.Errorf("codex called: %q", f.lines())
		}
	}
}

func TestStalledSubmissionIsWaitedOnAndReported(t *testing.T) {
	f := newHerdrCLIFixture(t)
	done := f.lane([]string{"send", "lane-s", "x", "--foreground"}, "FAKE_SUBMIT=stalled")
	for _, want := range []string{"settled: done.", "agent_prompt_stalled", "inspect before resending"} {
		if !strings.Contains(done.stdout, want) {
			t.Errorf("no %q: %s", want, done)
		}
	}
}

func TestHerdrAConfirmedSubmissionLetsARearmedWaitSkipThePreWait(t *testing.T) {
	f := newHerdrCLIFixture(t)
	f.lane([]string{"send", "lane-c", "x", "--foreground", "--timeout-min", "1"})
	want := append(identityCalls("lane-c"), "herdr agent prompt lane-c x --wait --until working --until blocked --timeout 60000",
		settledCall("lane-c", 60000), "herdr agent read lane-c --source recent-unwrapped")
	if !reflect.DeepEqual(f.lines(), want) {
		t.Fatalf("%q", f.lines())
	}
	result := f.newTask("lane-c", "x")
	if f.record("lane-c")["submitted"] != "working" {
		t.Fatal(f.record("lane-c"))
	}
	began := time.Now()
	waited := f.lane([]string{"wait", "lane-c", "--foreground", "--timeout-min", "1"}, "FAKE_STATUS=idle", "FAKE_RESUME=timeout",
		"FAKE_WAIT=idle", "FAKE_RESULT_FILE="+result, "FAKE_RESULT_TEXT=RESULT: done")
	if !strings.Contains(waited.stdout, "ends with 'RESULT: done'. The lane is idle.") ||
		contains(f.lines(), "herdr agent wait lane-c --until working --timeout 20000") {
		t.Fatalf("%s\n%q", waited, f.lines())
	}
	first := append(identityCalls("lane-c"), "herdr agent get lane-c", "herdr agent read lane-c --source recent-unwrapped",
		"herdr pane process-info --pane w1:p1", "herdr agent wait lane-c --until blocked --timeout 5000")
	if lines := f.lines(); len(lines) < 6 || !reflect.DeepEqual(lines[:6], first) || time.Since(began) > 5*time.Second {
		t.Errorf("%q after %v", lines, time.Since(began))
	}
}

func TestAnUnconfirmedLegacyOrDialogSubmissionKeepsThePreWait(t *testing.T) {
	f := newHerdrCLIFixture(t)
	resume := "herdr agent wait lane-u --until working --timeout 20000"
	if sent := f.lane([]string{"send", "lane-u", "x", "--no-wait"}, "FAKE_SUBMIT=stalled"); sent.code != 0 ||
		f.record("lane-u")["submitted"] != "unconfirmed" {
		t.Fatal(sent)
	}
	want := append(identityCalls("lane-u"), resume)
	check := func(label string) {
		os.Remove(f.calls)
		f.lane([]string{"wait", "lane-u", "--foreground", "--timeout-min", "1"})
		if lines := f.lines(); len(lines) < 3 || !reflect.DeepEqual(lines[:3], want) {
			t.Errorf("%s: %q", label, lines)
		}
	}
	check("unconfirmed")
	path := f.recordPath("lane-u")
	for _, test := range []struct{ submitted, last any }{{nil, nil}, {"blocked", nil}, {"working", "blocked"}} {
		record := f.record("lane-u")
		record["submitted"] = test.submitted
		writeJSONFile(t, path, record)
		cursor := filepath.Join(filepath.Dir(path), "cursor-w9:p9")
		os.Remove(cursor)
		if test.last != nil {
			writeJSONFile(t, cursor, map[string]any{"caller": "w9:p9", "send_id": record["send_id"], "sent": record["sent"],
				"kind": test.last})
		}
		check(pyjson.Repr(test.submitted) + "/" + pyjson.Repr(test.last))
	}
}

func TestHerdrSendNoWaitThenAnImmediateWaitGivesNoFalseSettle(t *testing.T) {
	f := newHerdrCLIFixture(t)
	result := f.newTask("lane-n", "x")
	if f.record("lane-n")["submitted"] != "working" {
		t.Fatal(f.record("lane-n"))
	}
	waited := f.lane([]string{"wait", "lane-n", "--foreground", "--timeout-min", "1"}, "FAKE_STATUS=idle", "FAKE_RESUME=timeout",
		"FAKE_WAIT=idle", "FAKE_RESULT_FILE="+result, "FAKE_RESULT_TEXT=RESULT: done")
	polls := 0
	for _, line := range f.lines() {
		if line == "herdr agent wait lane-n --until blocked --timeout 5000" {
			polls++
		}
	}
	if !strings.Contains(waited.stdout, "ends with 'RESULT: done'. The lane is idle.") ||
		strings.Contains(waited.stdout, "settled") || strings.Contains(waited.stdout, "quiet") || polls != 2 ||
		contains(f.lines(), "herdr agent wait lane-n --until working --timeout 20000") {
		t.Errorf("%s\n%q", waited, f.lines())
	}
}

func TestASendWritesItsAssignmentRecordAndAUsageRow(t *testing.T) {
	f := newHerdrCLIFixture(t)
	if sent := f.lane([]string{"send", "lane-s", "the prompt text", "--no-wait", "--new-result"}, "HERDR_PANE_ID=w1:p7"); sent.code != 0 {
		t.Fatal(sent)
	}
	record := f.record("lane-s")
	if _, prior := record["prior_result"]; record["submitted"] != "working" || prior ||
		filepath.Dir(record["result_path"].(string)) != f.state+"/lane/lane-s" || exists(f.state+"/lane/lane-s.sent") ||
		exists(f.state+"/lane/lane-s.events") {
		t.Fatalf("record %v", record)
	}
	rows := usageRowsOf(f.state+"/lane", "lane-s")
	if len(rows) != 1 || rows[0].Value("ev") != "send" || rows[0].Value("send_id") != record["send_id"] ||
		rows[0].Value("caller") != "w1:p7" || rows[0].Value("outcome") != "working" || rows[0].Value("armed") != false ||
		strings.Contains(fileText(f.state+"/lane/events.jsonl"), "the prompt text") {
		t.Fatalf("rows %v", rows)
	}
	if failed := f.lane([]string{"send", "lane-s", "x", "--no-wait"}, "FAKE_SUBMIT=blocked", "HERDR_PANE_ID=w1:p7"); failed.code != 1 {
		t.Fatal(failed)
	}
	rows = usageRowsOf(f.state+"/lane", "lane-s")
	if rows[len(rows)-1].Value("outcome") != "failed" || f.record("lane-s")["send_id"] != record["send_id"] {
		t.Errorf("rows %v", rows)
	}
}

func TestALaneOnADialogGetsNothingAndNoWait(t *testing.T) {
	f := newHerdrCLIFixture(t)
	done := f.lane([]string{"send", "lane-d", "x", "--foreground"}, "FAKE_SUBMIT=blocked")
	if !strings.Contains(done.stdout, "is waiting on a dialog, nothing was sent") || len(f.lines()) != 3 ||
		!reflect.DeepEqual(f.lines()[:2], identityCalls("lane-d")) {
		t.Fatalf("%s %q", done, f.lines())
	}
	if detached := f.lane([]string{"send", "lane-d", "x", "--thread", "t"}, "FAKE_SUBMIT=blocked"); detached.code != 1 ||
		!strings.Contains(detached.stderr, "waiting on a dialog") {
		t.Error(detached)
	}
}

func TestTimeoutAsksToInspectAndRearm(t *testing.T) {
	f := newHerdrCLIFixture(t)
	f.lane([]string{"wait", "lane-b", "--thread", "t", "--timeout-min", "0.5", "--no-detach"}, "FAKE_WAIT=timeout")
	lines := f.lines()
	queue := lines[len(lines)-1]
	if !strings.Contains(queue, "the 0.5-minute wait timed out") || !strings.Contains(queue, "re-arm with lane wait lane-b or report") {
		t.Errorf("%q", queue)
	}
}

func TestALaneThatNeverResumesStillGetsTheSettledWait(t *testing.T) {
	f := newHerdrCLIFixture(t)
	f.lane([]string{"wait", "lane-r", "--thread", "t", "--no-detach"}, "FAKE_RESUME=timeout", "FAKE_WAIT=blocked")
	lines := f.lines()
	if len(lines) < 4 || !reflect.DeepEqual(lines[:2], identityCalls("lane-r")) || lines[3] != settledCall("lane-r", 3600000) ||
		!strings.Contains(lines[len(lines)-1], "settled: blocked") {
		t.Errorf("%q", lines)
	}
}

func TestAMissingLaneIsReportedWithoutTheSettledWait(t *testing.T) {
	f := newHerdrCLIFixture(t)
	f.lane([]string{"wait", "lane-g", "--thread", "t", "--no-detach"}, "FAKE_RESUME=missing")
	lines := f.lines()
	if len(lines) != 4 || !reflect.DeepEqual(lines[:2], identityCalls("lane-g")) ||
		!strings.Contains(lines[3], "its pane exited or was closed") {
		t.Errorf("%q", lines)
	}
}

func TestASettledWaitOnAHarnessErrorIsFailed(t *testing.T) {
	f := newHerdrCLIFixture(t)
	os.Rename(f.bin+"/herdr", f.bin+"/herdr-real")
	writeScript(t, f.bin+"/herdr", "#!/bin/sh\nif [ \"$1 $2\" = \"agent read\" ]; then echo \"herdr $*\" >> \"$FAKE_LOG\"; "+
		"printf \"● Working on it\\n■ stream error: unexpected status 401 Unauthorized\\n› Ask Codex to do anything\\n\"; exit 0; fi\n"+
		"exec \""+f.bin+"/herdr-real\" \"$@\"\n")
	done := f.lane([]string{"wait", "lane-e", "--foreground"}, "FAKE_WAIT=idle")
	if !strings.Contains(done.stdout, "settled on a harness error: '■ stream error: unexpected status 401 Unauthorized'") ||
		!contains(f.lines(), "herdr agent read lane-e --source recent-unwrapped") {
		t.Errorf("%s %q", done, f.lines())
	}
}

func TestAResultFileWaitIgnoresIdleAndEndsAtTheFinalResultLine(t *testing.T) {
	f := newHerdrCLIFixture(t)
	result := f.newTask("lane-u", "", "FAKE_SUBMIT=stalled")
	os.WriteFile(result, []byte("RESULT: an earlier draft\nstill working\n"), 0o644)
	done := f.lane([]string{"wait", "lane-u", "--foreground", "--timeout-min", "0.25"}, "FAKE_RESULT_FILE="+result,
		"FAKE_RESULT_TEXT=```\nfindings\n**RESULT: done**, see above\n```\n")
	lines := f.lines()
	polls := 0
	for _, line := range lines {
		if line == "herdr agent wait lane-u --until blocked --timeout 5000" {
			polls++
		}
	}
	if !strings.Contains(done.stdout, result+" ends with '**RESULT: done**, see above'. The lane is done.") || polls != 2 ||
		contains(lines, settledCall("lane-u", 3600000)) || contains(lines, settledCall("lane-u", 15000)) ||
		lines[len(lines)-1] != settledCall("lane-u", 300000) || !strings.Contains(f.log("lane-u"), "result="+result) {
		t.Errorf("%s\n%q", done, lines)
	}
}

func TestAnAnsweredResultDoesNotEndTheWaitAfterTheNextSend(t *testing.T) {
	f := newHerdrCLIFixture(t)
	result := f.newTask("lane-x", "")
	os.WriteFile(result, []byte("RESULT: BLOCKED need the database name\n"), 0o644)
	if told := f.lane([]string{"wait", "lane-x", "--foreground", "--timeout-min", "0.5"}); !strings.Contains(told.stdout,
		"ends with 'RESULT: BLOCKED need the database name'") {
		t.Fatal(told)
	}
	os.Remove(f.calls)
	done := f.lane([]string{"send", "lane-x", "use db main", "--foreground"}, "FAKE_RESULT_FILE="+result,
		"FAKE_RESULT_TEXT=RESULT: done")
	lines := f.lines()
	if !strings.Contains(done.stdout, "ends with 'RESULT: done'") || !reflect.DeepEqual(lines[:2], identityCalls("lane-x")) ||
		!strings.HasPrefix(lines[2], "herdr agent prompt lane-x use db main") {
		t.Errorf("%s\n%q", done, lines)
	}
}

func TestACompleteResultFileOnlyWaitsForTheTurnToEnd(t *testing.T) {
	f := newHerdrCLIFixture(t)
	result := f.newTask("lane-z", "go")
	os.WriteFile(result, []byte("RESULT: done\n"), 0o644)
	done := f.lane([]string{"wait", "lane-z", "--foreground"})
	if !strings.Contains(done.stdout, "ends with 'RESULT: done'. The lane is done.") ||
		f.record("lane-z")["delivered"] != fileDigest(t, result) ||
		!reflect.DeepEqual(f.lines(), append(identityCalls("lane-z"), settledCall("lane-z", 300000))) {
		t.Errorf("%s\n%q", done, f.lines())
	}
}

func TestALaneStillWorkingAfterItsResultLineIsReportedWithCloseWait(t *testing.T) {
	f := newHerdrCLIFixture(t)
	result := f.newTask("lane-z", "")
	os.WriteFile(result, []byte("RESULT: done\n"), 0o644)
	done := f.lane([]string{"wait", "lane-z", "--foreground"}, "FAKE_WAIT=timeout")
	if !strings.Contains(done.stdout, "ends with 'RESULT: done'. The lane is still working 5 min later") ||
		!strings.Contains(done.stdout, "lane close lane-z --wait") {
		t.Error(done)
	}
}

func TestAReusedLaneIgnoresThePreviousResultEvenWhenTouched(t *testing.T) {
	f := newHerdrCLIFixture(t)
	result := f.newTask("lane-t", "task 1")
	os.WriteFile(result, []byte("RESULT: done\n"), 0o644)
	done := f.lane([]string{"send", "lane-t", "task 2", "--foreground", "--timeout-min", "0.05", "--new-result"},
		"FAKE_RESULT_FILE="+result, "FAKE_RESULT_TEXT=RESULT: done")
	if !strings.Contains(done.stdout, "the 0.05-minute wait timed out") || f.record("lane-t")["result_path"] == result {
		t.Error(done)
	}
}

func TestAResultFileWaitEndsAtBlockedAFailureOrTheTimeout(t *testing.T) {
	f := newHerdrCLIFixture(t)
	missing := f.newTask("lane-v", "")
	if blocked := f.lane([]string{"wait", "lane-v", "--foreground"}, "FAKE_BLOCKED=blocked"); !strings.Contains(blocked.stdout,
		"settled: blocked") || !strings.Contains(blocked.stdout, "goes to the user with your question tool") {
		t.Error(blocked)
	}
	if gone := f.lane([]string{"wait", "lane-v", "--foreground"}, "FAKE_BLOCKED=missing"); !strings.Contains(gone.stdout,
		"its pane exited or was closed before "+missing+" ended with a RESULT: line") {
		t.Error(gone)
	}
	f.newTask("lane-w", "")
	if late := f.lane([]string{"wait", "lane-w", "--foreground", "--timeout-min", "0.02"}); !strings.Contains(late.stdout,
		"the 0.02-minute wait timed out") || !strings.Contains(late.stdout, "re-arm with lane wait lane-w or report") {
		t.Error(late)
	}
}

func TestUntilFileIsAnUnknownOptionOnSendAndWait(t *testing.T) {
	f := newHerdrCLIFixture(t)
	path := f.base + "/result.md"
	for _, argv := range [][]string{{"send", "lane-y", "go", "--until-file", path, "--no-wait"},
		{"wait", "lane-y", "--until-file", path, "--foreground", "--timeout-min", "0.01"}} {
		if done := f.lane(argv); done.code != 2 || !strings.Contains(done.stderr, "unrecognized arguments: --until-file") {
			t.Error(done)
		}
	}
	if len(f.lines()) != 0 {
		t.Errorf("%q", f.lines())
	}
}

func TestMissingBinariesAreLoggedNotLost(t *testing.T) {
	f := newHerdrCLIFixture(t)
	done := f.lane([]string{"wait", "lane-h", "--thread", "t", "--no-detach"}, "PATH="+f.base+"/empty")
	log := f.log("lane-h")
	if done.code != 0 || !strings.Contains(log, "the wait failed") || !strings.Contains(log, "codex queue failed") ||
		!strings.Contains(log, "Herdr notification failed") {
		t.Errorf("%s\n%s", done, log)
	}
}

func TestRearmingReplacesTheRunningDetachedWait(t *testing.T) {
	f := newHerdrCLIFixture(t)
	release := f.base + "/release"
	defer writeScript(t, release, "")
	if first := f.lane([]string{"wait", "lane-i", "--thread", "t"}, "FAKE_HOLD="+release); first.code != 0 {
		t.Fatal(first)
	}
	waitFor15(func() bool { return len(f.waitPids()) > 0 })
	pids := f.waitPids()
	if len(pids) != 1 {
		t.Fatalf("%v", pids)
	}
	old, _ := pyjson.Int(pyjson.ReadObject(pids[0]).Value("pid"))
	if second := f.lane([]string{"wait", "lane-i", "--thread", "t"}); second.code != 0 {
		t.Fatal(second)
	}
	waitFor15(func() bool {
		for _, line := range f.lines() {
			if strings.HasPrefix(line, "codex queue") {
				return true
			}
		}
		return false
	})
	waitFor15(func() bool { return strings.Contains(f.log("lane-i"), "stopped by SIGTERM") })
	writeScript(t, release, "")
	waits := map[int]bool{}
	for _, match := range regexp.MustCompile(`armed lane=lane-i .*?pid=(\d+)`).FindAllStringSubmatch(f.log("lane-i"), -1) {
		pid, _ := strconv.Atoi(match[1])
		waits[pid] = true
	}
	if len(waits) != 2 {
		t.Fatalf("%s", f.log("lane-i"))
	}
	waitFor15(func() bool {
		for pid := range waits {
			if processAlive(pid) {
				return false
			}
		}
		return true
	})
	queues := 0
	for _, line := range f.lines() {
		if strings.HasPrefix(line, "codex queue") {
			queues++
		}
	}
	log := f.log("lane-i")
	if queues != 1 || !strings.Contains(log, "replaced the earlier wait pid="+strconv.FormatInt(old, 10)) ||
		!strings.Contains(log, "replaced by a newer `lane wait`") {
		t.Errorf("%d queues %q\n%s", queues, f.lines(), log)
	}
	for pid := range waits {
		if processAlive(pid) {
			t.Errorf("%d still runs", pid)
		}
	}
}

func TestAHerdrCallStoppedBeforeItsWaitIsTheWaitStoppedNotAFailure(t *testing.T) {
	f := newHerdrCLIFixture(t)
	done := f.lane([]string{"wait", "lane-replaced", "--foreground"}, "FAKE_STOP=replaced", "FAKE_SHELL_PID=")
	if done.code != 5 || !strings.Contains(done.stdout, "replaced by a newer `lane wait`") ||
		strings.Contains(done.stdout+f.log("lane-replaced"), "the wait failed") ||
		!strings.Contains(f.log("lane-replaced"), "stopped by SIGTERM") || exists(f.state+"/lane/lane-replaced/.meta/pid") {
		t.Errorf("%s\n%s", done, f.log("lane-replaced"))
	}
}

func writeJSONFile(t *testing.T, path string, value any) {
	t.Helper()
	data := pyjson.Dump(value)
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}
