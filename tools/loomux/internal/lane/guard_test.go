package lane

// tools/mux/tests/lane/test_lane_guard.py: the lane guard in process against the in-memory fake provider; a lane
// with no armed wait.

import (
	"os"
	"strings"
	"testing"
)

func TestABlockedLaneWithoutAWaitNotifiesOncePerEvent(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newGuardScene)")
	s := newGuardScene(t)
	told := s.fire("w1:p4", "blocked", "")
	if len(told) != 1 || told[0].title != "Lane fix-auth is blocked" ||
		!strings.HasPrefix(told[0].body, "No lane wait is armed on fix-auth. Read the dialog in full: fake read fix-auth;") ||
		!strings.HasSuffix(told[0].body, "then re-arm: lane wait fix-auth.") {
		t.Fatal(told)
	}
	if last := s.fake.Notices[len(s.fake.Notices)-1]; last.Sound != "request" || last.Here || !last.Whole {
		t.Error(last)
	}
}

func TestAMovedLaneIsFoundByItsLabel(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newGuardScene)")
	s := newGuardScene(t)
	s.pane("w2:p9", "fix-auth", "", "")
	if told := s.fire("w2:p9", "blocked", ""); len(told) != 1 {
		t.Error(told)
	}
}

func TestAnArmedWaitOtherStatesAndOtherPanesStaySilent(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newGuardScene)")
	s := newGuardScene(t)
	s.arm("fix-auth", ".pid")
	if told := s.fire("w1:p4", "blocked", ""); len(told) != 0 {
		t.Fatal(told)
	}
	s.record("fix-auth", ".pid", map[string]any{"pid": 999999, "until_file": nil})
	if told := s.fire("w1:p4", "blocked", ""); len(told) != 1 {
		t.Fatal("a dead wait counted", told)
	}
	for _, status := range []string{"idle", "working", "done", "unknown"} {
		if told := s.fire("w1:p4", status, ""); len(told) != 0 {
			t.Error(status, told)
		}
	}
	if told := s.fire("w1:p7", "blocked", ""); len(told) != 0 {
		t.Error(told)
	}
}

func TestAPidFileCountsOnlyForAWaitOnThatLane(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newGuardScene)")
	s := newGuardScene(t)
	s.arm("fix-auth", ".pid", "lane", "wait", "fix-auth-2")
	if told := s.fire("w1:p4", "blocked", ""); len(told) != 1 {
		t.Fatal(told)
	}
	s.arm("fix-auth", ".pid", "lane", "status")
	if told := s.fire("w1:p4", "blocked", ""); len(told) != 1 {
		t.Fatal(told)
	}
	s.arm("fix-auth", ".pid", "lane", "send", "fix-auth", "x")
	if told := s.fire("w1:p4", "blocked", ""); len(told) != 0 {
		t.Error(told)
	}
}

func TestALaneForwardedFromAnotherMachineIsFoundByItsStartRecord(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newGuardScene)")
	s := newGuardScene(t)
	forwarded := map[string]any{"lane": "fix-db", "pane_id": "w3:p2", "machine_label": "box2", "coordinator": "w9:p1", "coordinator_machine": "mac"}
	s.record("fix-db", ".lane", forwarded)
	told := s.fire("w3:p2", "blocked", "")
	if len(told) != 1 || told[0].title != "Lane fix-db is blocked on box2 (coordinator: mac)" || !strings.Contains(told[0].body, "fake read fix-db on box2") ||
		!strings.Contains(told[0].body, "lane wait fix-db") {
		t.Fatal(told)
	}
	s.arm("fix-db", ".remote-pid", "lane", "status")
	if told = s.fire("w3:p2", "blocked", ""); len(told) != 1 {
		t.Fatal(told)
	}
	s.arm("fix-db", ".remote-pid", "lane", "forwarded", "--interface", "1")
	if told = s.fire("w3:p2", "blocked", ""); len(told) != 0 {
		t.Fatal(told)
	}
	os.Remove(s.file("fix-db", ".remote-pid"))
	result := s.base + "/fix-db-result.md"
	forwarded["result_file"] = result
	s.record("fix-db", ".lane", forwarded)
	s.pane("w3:p2", "fix-db", "", "")
	s.assign("fix-db", result, now()-60, true, true)
	os.WriteFile(result, []byte("RESULT: done\n"), 0o644)
	told = s.fire("w3:p2", "idle", "")
	if len(told) != 1 || told[0].title != "Lane fix-db has a result nobody is waiting for" ||
		!strings.HasPrefix(told[0].body, result+" on box2 (coordinator: mac) ends with 'RESULT: done'") ||
		s.told("fix-db") != [2]any{digestOf(t, result), nil} {
		t.Fatal(told, s.told("fix-db"))
	}
	os.WriteFile(result, []byte("RESULT: done, again\n"), 0o644)
	s.deliver("fix-db", result)
	if told = s.fire("w3:p2", "idle", ""); len(told) != 0 {
		t.Error(told)
	}
}

func TestAStartRecordOfALaneOnAnotherMachineNeverMatchesAPaneHere(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newGuardScene)")
	s := newGuardScene(t)
	s.record("far", ".lane", map[string]any{"pane_id": "w1:p9", "machine": "box2", "target": "me@box"})
	s.pane("w1:p9", "far", "", "")
	if told := s.fire("w1:p9", "blocked", ""); len(told) != 0 {
		t.Error(told)
	}
}

func TestTheRecordPaneWinsOverALabel(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newGuardScene)")
	s := newGuardScene(t)
	s.record("other", ".lane", map[string]any{"pane_id": "w1:p8"})
	s.pane("w1:p8", "fix-auth", "", "")
	if told := s.fire("w1:p8", "blocked", ""); len(told) != 1 || told[0].title != "Lane other is blocked" {
		t.Error(told)
	}
}

func TestAFreshResultNobodyWaitsForNotifiesOnce(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newGuardScene)")
	s := newGuardScene(t)
	result := s.base + "/result.md"
	s.record("fix-auth", ".lane", map[string]any{"pane_id": "w1:p4", "kind": "codex", "result_file": s.base + "/start-result.md"})
	s.assign("fix-auth", result, now()-60, true, true)
	if told := s.fire("w1:p4", "idle", ""); len(told) != 0 {
		t.Fatal(told)
	}
	os.WriteFile(result, []byte("findings\nRESULT: done\n"), 0o644)
	told := s.fire("w1:p4", "idle", "")
	if len(told) != 1 || told[0].title != "Lane fix-auth has a result nobody is waiting for" ||
		!strings.Contains(told[0].body, result+" ends with 'RESULT: done' and no lane wait is armed") ||
		!strings.Contains(told[0].body, "lane close fix-auth") || !strings.Contains(told[0].body, "Pane: fake read fix-auth.") ||
		s.told("fix-auth") != [2]any{digestOf(t, result), nil} || exists(s.lanes+"/fix-auth.announced") || exists(s.lanes+"/fix-auth.seen") {
		t.Fatal(told)
	}
	if told = s.fire("w1:p4", "done", ""); len(told) != 0 {
		t.Fatal(told)
	}
	os.WriteFile(result, []byte("findings\nRESULT: BLOCKED which port?\n"), 0o644)
	if told = s.fire("w1:p4", "idle", ""); len(told) != 1 {
		t.Fatal(told)
	}
	os.WriteFile(result, []byte("findings\nRESULT: done, delivered\n"), 0o644)
	s.deliver("fix-auth", result)
	if told = s.fire("w1:p4", "idle", ""); len(told) != 0 {
		t.Fatal(told)
	}
	s.assign("fix-auth", result, now()+60, false, true)
	if told = s.fire("w1:p4", "idle", ""); len(told) != 0 {
		t.Error(told)
	}
}

func TestTheResultFileAsAnAddendumFoundItIsNeverAnnounced(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newGuardScene)")
	s := newGuardScene(t)
	result := s.base + "/result.md"
	s.coordinate(map[string]string{"fix-auth": "idle"}, map[string]map[string]any{"fix-auth": {"pane_id": "w1:p4", "kind": "codex"}})
	s.assign("fix-auth", result, now()-60, true, true)
	os.WriteFile(result, []byte("first pass\nRESULT: done\n"), 0o644)
	s.assign("fix-auth", result, 0, false, true)
	if told := s.fire("w1:p4", "idle", ""); len(told) != 0 || s.told("fix-auth") != [2]any{nil, nil} ||
		len((&Guard{s.fake}).unwaitedLanes("w1:p1")) != 0 {
		t.Fatal(told)
	}
	os.WriteFile(result, []byte("second pass\nRESULT: done\n"), 0o644)
	if told := s.fire("w1:p4", "idle", ""); len(told) != 1 || told[0].title != "Lane fix-auth has a result nobody is waiting for" {
		t.Error(told)
	}
}

func TestALaterSendWithTheSameResultTextIsAnnouncedAgain(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newGuardScene)")
	s := newGuardScene(t)
	result, second := s.base+"/result.md", s.base+"/result-2.md"
	s.record("fix-auth", ".lane", map[string]any{"pane_id": "w1:p4", "result_file": result})
	s.assign("fix-auth", result, now()-120, true, false)
	os.WriteFile(result, []byte("RESULT: done\n"), 0o644)
	s.deliver("fix-auth", result)
	if told := s.fire("w1:p4", "idle", ""); len(told) != 0 {
		t.Fatal(told)
	}
	s.assign("fix-auth", second, now()-30, true, false)
	os.WriteFile(second, []byte("RESULT: done\n"), 0o644)
	told := s.fire("w1:p4", "idle", "")
	if len(told) != 1 || told[0].title != "Lane fix-auth has a result nobody is waiting for" || !strings.HasPrefix(told[0].body, second+" ends with") ||
		s.told("fix-auth") != [2]any{digestOf(t, second), nil} {
		t.Fatal(told)
	}
	if told = s.fire("w1:p4", "done", ""); len(told) != 0 {
		t.Error(told)
	}
}
