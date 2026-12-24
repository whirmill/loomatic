package lane

// tools/mux/tests/lane/test_lane_guard.py, part 2: the announcement race, the settle re-check, how a lane's state is
// asked, and the provider's refusals.

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
)

func TestAResultTheRecordMovedPastBeforeItsAnnouncementStaysSilent(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newGuardScene)")
	s := newGuardScene(t)
	result := s.base + "/result.md"
	s.record("fix-auth", ".lane", map[string]any{"pane_id": "w1:p4", "result_file": result})
	start := s.start("fix-auth")
	handler := &Guard{s.fake}
	var between []func()
	t.Cleanup(func() { judgeFresh = freshResult })
	judgeFresh = func(found *guardAssigned, told ...string) (string, string, string, bool) {
		line, digest, file, ok := freshResult(found, told...)
		for len(between) > 0 {
			next := between[0]
			between = between[1:]
			next()
		}
		return line, digest, file, ok
	}
	run := func() []string {
		s.fake.Notices = nil
		handler.unreadResult("fix-auth", start, false)
		var titles []string
		for _, notice := range s.fake.Notices {
			titles = append(titles, notice.Title)
		}
		return titles
	}
	s.assign("fix-auth", result, now()-60, true, true)
	os.WriteFile(result, []byte("RESULT: done\n"), 0o644)
	between = append(between, func() { s.deliver("fix-auth", result) })
	if titles := run(); len(titles) != 0 || s.told("fix-auth") != [2]any{nil, digestOf(t, result)} {
		t.Fatal(titles, s.told("fix-auth"))
	}
	s.assign("fix-auth", result, now()-30, true, true)
	os.WriteFile(result, []byte("RESULT: done, again\n"), 0o644)
	between = append(between, func() { handler.unreadResult("fix-auth", start, false) })
	if titles := run(); len(titles) != 1 || titles[0] != "Lane fix-auth has a result nobody is waiting for" ||
		s.told("fix-auth") != [2]any{digestOf(t, result), nil} {
		t.Fatal(titles, s.told("fix-auth"))
	}
	s.assign("fix-auth", result, now()-20, true, true)
	os.WriteFile(result, []byte("RESULT: done, a third\n"), 0o644)
	between = append(between, func() { s.assign("fix-auth", result, now()-10, true, true) })
	if titles := run(); len(titles) != 0 || s.told("fix-auth") != [2]any{nil, nil} {
		t.Error(titles, s.told("fix-auth"))
	}
}

func TestALaneWithNoAssignmentRecordIsNeverAnnounced(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newGuardScene)")
	s := newGuardScene(t)
	result := s.base + "/result.md"
	s.record("fix-auth", ".lane", map[string]any{"pane_id": "w1:p4", "kind": "codex", "result_file": result})
	writeJSONFile(t, s.lanes+"/fix-auth.sent", map[string]any{"time": now() - 120})
	os.WriteFile(result, []byte("findings\nRESULT: done\n"), 0o644)
	if told := append(s.fire("w1:p4", "idle", ""), s.fire("w1:p4", "done", "")...); len(told) != 0 {
		t.Fatal(told)
	}
	if exists(s.lanes+"/fix-auth.announced") || exists(s.lanes+"/fix-auth.seen") || exists(s.lanes+"/fix-auth/.meta/assignment.json") {
		t.Error("written")
	}
}

func TestALaneWhoseWaitIsArmedOrThatWorksAgainDuringTheSettleStaysSilent(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newGuardScene)")
	s := newGuardScene(t)
	t.Setenv("LANE_GUARD_SETTLE_S", "1.5")
	pid := s.sleeper("lane", "wait", "fix-auth")
	timer := time.AfterFunc(300*time.Millisecond, func() { writeJSONFile(t, s.file("fix-auth", ".pid"), map[string]any{"pid": pid}) })
	if told := s.fire("w1:p4", "blocked", ""); len(told) != 0 {
		t.Fatal(told)
	}
	timer.Stop()
	os.Remove(s.file("fix-auth", ".pid"))
	name := "fix-auth"
	s.fake.Panes["w1:p4"].AgentName = &name
	time.AfterFunc(300*time.Millisecond, func() { s.setAgent("w1:p4", "working") })
	if told := s.fire("w1:p4", "blocked", ""); len(told) != 0 {
		t.Fatal(told)
	}
	s.setAgent("w1:p4", "blocked")
	t.Setenv("LANE_GUARD_SETTLE_S", "0.2")
	if told := s.fire("w1:p4", "blocked", ""); len(told) != 1 {
		t.Error(told)
	}
}

func TestALaneStateIsAskedByItsAgentNameFirstThenByItsRecordedPane(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newGuardScene)")
	s := newGuardScene(t)
	s.pane("w1:p4", "fix-auth", "working", "")
	if told := s.fire("w1:p4", "blocked", ""); len(told) != 0 {
		t.Fatal(told)
	}
	s.pane("w2:p9", "fix-auth", "blocked", "fix-auth")
	if told := s.fire("w1:p4", "blocked", ""); len(told) != 1 || !s.fake.Called("named_agent_state", "fix-auth") {
		t.Error(told)
	}
}

func TestAProvidersRefusalWithACodeIsNoStateAndOneWithoutEndsTheRunSilently(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newGuardScene)")
	s := newGuardScene(t)
	s.fake.namedState = func(string) (string, error) { return "", provider.Coded("no such agent", "agent_not_found") }
	if told := s.fire("w1:p4", "blocked", ""); len(told) != 1 {
		t.Fatal(told)
	}
	s.fake.namedState = func(string) (string, error) { return "", errors.New("herdr agent: timed out") }
	if told := s.fire("w1:p4", "blocked", ""); len(told) != 0 {
		t.Error(told)
	}
}
