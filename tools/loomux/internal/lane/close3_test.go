package lane

// tools/mux/tests/lane/test_lane_close.py, part 3: finalization, the claim, --close-on-done, coordinators, orphans and
// LaneCloseJobsTests.

import (
	"encoding/json"
	"os"
	"strings"
	"syscall"
	"testing"
)

func (l *lifecycle) usageEvents(lane string) []string {
	var events []string
	for _, row := range usageRowsOf(l.lanes(), lane) {
		events = append(events, row.Value("ev").(string))
	}
	return events
}

func TestCloseFinalizationPreservesAReplacementAndCheckpoints(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-r", l.cwdArgs("claude"))
	path := l.lanes() + "/lane-r/.meta/checkpoints"
	os.WriteFile(path, []byte("checkpoints\n"), 0o644)
	done := l.lane([]string{"close", "lane-r"}, "FAKE_RECORD_HOOK=close:replace")
	if done.code != 1 || !strings.Contains(done.stdout, "start record changed") ||
		l.record("lane-r")["generation"] != "foreign-generation" || !contains(l.paneIDs(), "w2:p4") ||
		fileText(path) != "checkpoints\n" || len(l.archives()) != 0 || strings.Join(l.usageEvents("lane-r"), ",") != "start" {
		t.Error(done)
	}
}

func TestCloseFinalizationWithRemovedRecordContinuesOtherNames(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-r", l.cwdArgs("claude"))
	l.start("lane-next", l.cwdArgs("claude"))
	done := l.lane([]string{"close", "lane-r", "lane-next"}, "FAKE_RECORD_HOOK=close:remove")
	for _, name := range l.archives() {
		if strings.HasPrefix(name, "lane-r-") {
			t.Errorf("archived %s", name)
		}
	}
	if done.code != 0 || !strings.Contains(done.stdout, "already gone") || strings.Join(l.labels(), ",") != "coordinator" {
		t.Error(done)
	}
}

func TestCloseClaimDoesNotWedgeOnFailureOrProcessExit(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-r", l.cwdArgs("claude"))
	l.heldClaim("lane-r", func() {
		if done := l.lane([]string{"close", "lane-r"}); !strings.Contains(done.stdout, "another start or close owns this lane") ||
			len(l.callsOf("pane close")) != 0 {
			t.Fatal(done)
		}
	})
	if failed := l.lane([]string{"close", "lane-r"}, "FAKE_CLOSE=fail"); !strings.Contains(failed.stdout, "failed (refused)") {
		t.Fatal(failed)
	}
	self, _ := os.Executable()
	if interrupted := runProgram(t, self, nil, l.env("LANE_TEST_CLAIM_EXIT=lane-r")); interrupted.code != 9 {
		t.Fatal(interrupted)
	}
	if done := l.lane([]string{"close", "lane-r"}); done.code != 0 {
		t.Error(done)
	}
}

func TestCloseOnDoneClosesOnlyAfterResultDone(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-b", l.cwdArgs("claude"))
	l.nameResult("lane-b", l.resultFile("RESULT: BLOCKED which database?\n"))
	if kept := l.lane([]string{"wait", "lane-b", "--close-on-done"}); !strings.Contains(kept.stdout, "--close-on-done: left open") ||
		!contains(l.labels(), "lane-b") {
		t.Fatal(kept)
	}
	if read := l.lane([]string{"result", "lane-b"}); read.code != 0 {
		t.Fatal(read)
	}
	l.nameResult("lane-b", l.resultFile("findings\n**RESULT: done**\n"))
	closed := l.lane([]string{"wait", "lane-b", "--close-on-done"})
	if !strings.Contains(closed.stdout, "The lane is idle.") || !strings.Contains(closed.stdout,
		"--close-on-done: lane-b: pane w1:p2 closed and released") || strings.Join(l.labels(), ",") != "coordinator" {
		t.Error(closed)
	}
}

func TestCloseOnDoneNeverClosesAnUnknownLaneAndWaitsForAKnownState(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-u", l.cwdArgs("codex"), "FAKE_STATUS=unknown")
	l.nameResult("lane-u", l.resultFile("findings\nRESULT: done\n"))
	kept := l.lane([]string{"wait", "lane-u", "--close-on-done"})
	if kept.code != 0 || !strings.Contains(kept.stdout, "--close-on-done: left open: its state stayed unknown") ||
		!strings.Contains(kept.stdout, "lane close lane-u --wait, or --force") || !contains(l.labels(), "lane-u") ||
		len(l.callsOf("pane close")) != 0 {
		t.Fatal(kept)
	}
	if read := l.lane([]string{"result", "lane-u"}); read.code != 0 {
		t.Fatal(read)
	}
	l.nameResult("lane-u", l.resultFile("more findings\nRESULT: done\n"))
	closed := l.lane([]string{"wait", "lane-u", "--close-on-done"}, "FAKE_UNKNOWN_SETTLES=idle")
	if !strings.Contains(closed.stdout, "The lane is idle.") || !strings.Contains(closed.stdout,
		"--close-on-done: lane-u: pane w1:p2 closed and released") || strings.Join(l.labels(), ",") != "coordinator" {
		t.Error(closed)
	}
}

func TestCloseOnDoneDeliversOutcomeButDoesNotCloseAReplacementDuringWait(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-r", l.cwdArgs("claude"))
	path := l.nameResult("lane-r", l.cwd+"/result.md")
	done := l.lane([]string{"wait", "lane-r", "--timeout-min", "0.1", "--close-on-done"}, "FAKE_RECORD_HOOK=file-wait:replace",
		"FAKE_RESULT_PATH="+path)
	if done.code != 0 || !strings.Contains(done.stdout, "ends with 'RESULT: done'") || !strings.Contains(done.stdout,
		"start record changed") || len(l.callsOf("pane close")) != 0 || l.record("lane-r")["generation"] != "foreign-generation" ||
		strings.Join(l.usageEvents("lane-r"), ",") != "start,arm,deliver" {
		t.Errorf("%s %v", done, l.usageEvents("lane-r"))
	}
}

func TestAnotherLiveCoordinatorsLaneIsDrivenAndClosedAndStatusShowsItsCoordinator(t *testing.T) {
	l := newLifecycle(t)
	state := map[string]any{}
	json.Unmarshal([]byte(fileText(l.state)), &state)
	state["panes"] = append(anyList(state["panes"]), map[string]any{"pane_id": "w1:p9", "tab_id": "w1:t9", "workspace_id": "w1",
		"label": "other", "agent_session": map[string]any{"value": "other-session"}})
	writeJSONFile(t, l.state, state)
	l.start("lane-o", l.cwdArgs("claude"), "CLAUDE_CODE_SESSION_ID=other-session")
	if l.record("lane-o")["coordinator"] != "w1:p9" {
		t.Fatal(l.record("lane-o"))
	}
	if listed := l.lane([]string{"status", "--json"}); strings.TrimSpace(listed.stdout) != "[]" {
		t.Fatal(listed)
	}
	if listed := l.lane([]string{"status", "--all"}); !strings.Contains(listed.stdout, "  coordinator: w1:p9") {
		t.Fatal(listed)
	}
	sent := l.lane([]string{"send", "lane-o", "hello", "--no-wait"})
	if sent.code != 0 || strings.Contains(sent.stderr, "warning") || strings.Join(l.usageEvents("lane-o"), ",") != "start,send" ||
		l.record("lane-o")["coordinator"] != "w1:p9" {
		t.Fatal(sent)
	}
	checkpoints := l.lanes() + "/lane-o/.meta/checkpoints"
	os.WriteFile(checkpoints, []byte(`{"text": "x"}`+"\n"), 0o644)
	closed := l.lane([]string{"close", "lane-o"})
	var archived string
	for _, name := range l.archives() {
		if strings.HasPrefix(name, "lane-o-") {
			archived = l.lanes() + "/.archive/" + name
		}
	}
	if closed.code != 0 || !strings.Contains(closed.stdout, "lane-o: pane w1:p3 closed and released") || exists(checkpoints) ||
		!strings.Contains(fileText(archived+"/.meta/log"), "closed pane w1:p3") {
		t.Fatal(closed)
	}
	l.start("lane-p", l.cwdArgs("claude"), "CLAUDE_CODE_SESSION_ID=other-session")
	l.nameResult("lane-p", l.resultFile("RESULT: done\n"))
	auto := l.lane([]string{"wait", "lane-p", "--close-on-done"})
	if _, err := os.Lstat(l.lanes() + "/lane-p"); !strings.Contains(auto.stdout, "ends with 'RESULT: done'") ||
		!strings.Contains(auto.stdout, "--close-on-done: lane-p: pane ") || !strings.Contains(auto.stdout, "closed and released") ||
		err == nil {
		t.Error(auto)
	}
}

func TestAnOrphanedLaneIsMarkedAndClosesFreely(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-r", l.cwdArgs("claude"))
	l.nameResult("lane-r", l.resultFile("RESULT: done\n"))
	record := l.record("lane-r")
	record["coordinator"] = "w1:p77"
	writeJSONFile(t, l.lanes()+"/lane-r/.meta/lane.json", record)
	writeJSONFile(t, l.lanes()+"/lane-r.sent", map[string]any{"time": nowSeconds() - 60})
	rows := jsonRows(t, l.lane([]string{"status", "--json"}).stdout)
	if len(rows) != 1 || rows[0]["orphaned"] != true || strings.Join(stringsOf(rows[0]["marks"]), "|") !=
		"orphaned (coordinator pane w1:p77 gone)|result unread (no wait armed)" {
		t.Fatalf("rows %v", rows)
	}
	if text := l.lane([]string{"status"}).stdout; !strings.Contains(text,
		"[orphaned (coordinator pane w1:p77 gone)]  [result unread (no wait armed)]") {
		t.Error(text)
	}
	if closed := l.lane([]string{"close", "lane-r"}); !strings.Contains(closed.stdout, "lane-r: pane w1:p2 closed and released") {
		t.Error(closed)
	}
}

func TestHerdrBackendLanesExportTheirGenerationForMuxJob(t *testing.T) {
	l := newLifecycle(t)
	if done := l.start("lane-j", l.cwdArgs("claude")); done.code != 0 {
		t.Fatal(done)
	}
	var typed string
	for _, pane := range l.panes() {
		if pane["label"] == "lane-j" {
			typed, _ = anyList(pane["typed"])[0].(string)
		}
	}
	if generation := l.record("lane-j")["generation"].(string); !strings.Contains(typed, " LOOMATIC_LANE_GENERATION="+generation+" ") {
		t.Errorf("%q", typed)
	}
}

func TestCloseListsItsRunningJobsWithTheirStopCommandAndLeavesThemRunning(t *testing.T) {
	l := newLifecycle(t)
	xdg := l.base + "/xdg"
	if done := l.start("lane-j", l.cwdArgs("claude")); done.code != 0 {
		t.Fatal(done)
	}
	generation := l.record("lane-j")["generation"].(string)
	pid := detachedSleep(t)
	writeJob(t, xdg, "build", "lane-j", "running", "herdr", pid, "", 60, map[string]any{"summary": "pnpm test",
		"owner_generation": generation})
	writeJob(t, xdg, "old", "lane-j", "running", "herdr", detachedSleep(t), "", 60, map[string]any{"summary": "pnpm test",
		"owner_generation": "an-earlier-start"})
	writeJob(t, xdg, "theirs", "lane-z", "running", "herdr", detachedSleep(t), "", 60, map[string]any{"summary": "pnpm test"})
	writeJob(t, xdg, "lint", "lane-j", "failed", "herdr", 0, "", 60, map[string]any{"owner_generation": generation})
	done := l.lane([]string{"close", "lane-j"})
	if done.code != 0 || !strings.Contains(done.stdout, "lane-j: pane w1:p2 closed and released; its loomux-job left running: build (running ") ||
		!strings.Contains(done.stdout, ", pnpm test; stop: LOOMUX_BACKEND=herdr loomux-job stop build)") {
		t.Fatal(done)
	}
	for _, other := range []string{"old", "theirs", "lint"} {
		if strings.Contains(done.stdout, other+" (") {
			t.Errorf("%s listed", other)
		}
	}
	if contains(l.labels(), "lane-j") || exists(xdg+"/lane/lane-j/.meta/lane.json") || syscall.Kill(pid, 0) != nil ||
		exists(xdg+"/lane/lane-j/jobs") {
		t.Error("closed lane or job")
	}
	for _, name := range []string{"build", "old", "theirs", "lint"} {
		if !exists(xdg + "/loomux-job/herdr/" + name + ".json") {
			t.Errorf("%s record gone", name)
		}
	}
	l.start("lane-k", l.cwdArgs("claude"))
	if other := l.lane([]string{"close", "lane-k"}); other.code != 0 || strings.Contains(other.stdout, "left running") {
		t.Error(other)
	}
}
