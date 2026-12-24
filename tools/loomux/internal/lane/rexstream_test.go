package lane

// tools/mux/tests/lane/test_lane_rex_stream.py, part 1 (RexStreamRulesTest): the Rex stream rules against a spy rex:
// what each event costs in rex calls.

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
)

const streamBlock = "block:01-lane"

// rexLine is one `rex events --all --json` line: a block event of the test session.
func rexLine(block, name string, payload map[string]any) string {
	data, _ := json.Marshal(map[string]any{"type": "session_event", "payload": map[string]any{"session_id": rexSession, "event": map[string]any{
		"type": "block_event", "payload": map[string]any{"block_id": block, "name": name, "payload": payload}}}})
	return string(data)
}

// stampAt is an updated_at as Rex writes it (nanoseconds).
func rexStamp(second, micro int) string {
	return fmt.Sprintf("2026-12-07T10:00:%02d.%06d123+00:00", second, micro)
}

func reportLine(block, state, stamp string, fields map[string]string) string {
	record := map[string]any{"state": state, "app": "pi", "updated_at": stamp}
	child := fields["child"]
	if child != "" {
		record["id"] = child
	}
	for _, key := range []string{"msg", "kind"} {
		if fields[key] != "" {
			record[key] = fields[key]
		}
	}
	return rexLine(block, "program_status_changed", map[string]any{"id": child, "record": record, "reason": "report"})
}

// fakeClock is time.monotonic and time.sleep: sleeping moves the clock.
type fakeClock struct {
	now     time.Time
	onSleep func(span time.Duration) // a test's sleep in place of moving the clock (nil: move it)
}

func newFakeClock() *fakeClock      { return &fakeClock{now: time.Unix(1000, 0)} }
func (c *fakeClock) Now() time.Time { return c.now }

// Sleep is the patched time.sleep: onSleep when a test set one, else advance.
func (c *fakeClock) Sleep(span time.Duration) {
	if c.onSleep != nil {
		c.onSleep(span)
		return
	}
	c.advance(span)
}

// advance is FakeClock.sleep itself: the clock moves by span.
func (c *fakeClock) advance(span time.Duration) { c.now = c.now.Add(max(0, span)) }

// silentStream carries nothing: Next(timeout) moves the fake clock by the timeout.
type silentStream struct{ clock *fakeClock }

func (s *silentStream) Next(timeout float64) (*provider.Event, error) {
	s.clock.Sleep(seconds(timeout))
	return nil, nil
}
func (s *silentStream) WakeOn(*provider.Waker) {}
func (s *silentStream) Follow([]string) bool   { return true }
func (s *silentStream) Close()                 {}

type rexSpy struct {
	t       *testing.T
	backend *RexBackend
	records []map[string]any
	process map[string]any
	closed  bool
	calls   [][]string
	globs   int
	answer  func(args []string) (*jsonvalue.Object, error) // the spy's rex_json, replaceable
	run     func(args []string) (string, error)            // its rex_run
	stream  provider.EventStream                           // what a wait subscribes to (nil: no stream)
}

func newRexSpy(t *testing.T) *rexSpy {
	s := &rexSpy{t: t, backend: NewRexBackend(), process: map[string]any{"child": map[string]any{"pid": 10, "name": "python3"},
		"foreground": map[string]any{"pid": 11, "name": "pi"}, "last_exit": nil}}
	s.answer = s.defaultAnswer
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	unsetenv(t, "LANE_FILE_BACKSTOP_S")
	resetCtx()
	loadConfig()
	t.Cleanup(resetCtx)
	s.run = func(args []string) (string, error) { s.calls = append(s.calls, args); return "", nil }
	provider.ForgetLooked()
	savedRun, savedJSON, savedRecords, savedStream := rexRunCall, rexJSONCall, rexLaneRecords, rexStreamOf
	rexJSONCall = func(_ float64, _ bool, args ...string) (*jsonvalue.Object, error) { return s.answer(args) }
	rexRunCall = func(args []string, _ float64, _ bool, _ string, _ []string) (string, error) { return s.run(args) }
	rexLaneRecords = func(string) []LaneRecordPair { s.globs++; return nil }
	rexStreamOf = func([]string, string) (provider.EventStream, error) {
		if s.stream == nil {
			return nil, &eventsError{"no stream"}
		}
		return s.stream, nil
	}
	t.Cleanup(func() {
		rexRunCall, rexJSONCall, rexLaneRecords, rexStreamOf = savedRun, savedJSON, savedRecords, savedStream
		provider.ForgetLooked()
		lookTimes = map[string]float64{}
	})
	return s
}

func (s *rexSpy) defaultAnswer(args []string) (*jsonvalue.Object, error) {
	s.calls = append(s.calls, args)
	if s.closed {
		return nil, rexError("rex block call failed (agent_not_found)", rexNotFound, "agent_not_found")
	}
	var data any = map[string]any{}
	switch {
	case len(args) > 1 && args[0] == "block" && args[1] == "call" && lastOf(args) == "program_status":
		records := []any{}
		for _, record := range s.records {
			records = append(records, record)
		}
		data = map[string]any{"records": records}
	case len(args) > 1 && args[0] == "block" && args[1] == "call" && lastOf(args) == "process":
		data = s.process
	case len(args) > 1 && args[0] == "block" && args[1] == "inspect":
		data = map[string]any{"session_id": rexSession}
	}
	raw, _ := json.Marshal(data)
	return jsonvalue.DecodeObject(string(raw)), nil
}

func (s *rexSpy) statusCalls() int {
	count := 0
	for _, call := range s.calls {
		if lastOf(call) == "program_status" {
			count++
		}
	}
	return count
}

func rootRecord(state, stamp string) map[string]any {
	return map[string]any{"state": state, "app": "pi", "updated_at": stamp}
}

func scripted(lines ...string) *provider.RexStream {
	return provider.ScriptedRexStream([]string{streamBlock}, lines...)
}

// wait is the backend's settle wait (until nil) or a wait for until, on stream.
func (s *rexSpy) wait(stream provider.EventStream, until []string, timeoutMS int) (string, string) {
	s.stream = stream
	return s.backend.WaitState(streamBlock, until, timeoutMS)
}

func (s *rexSpy) useClock() *fakeClock {
	clock := newFakeClock()
	savedNow, savedSleep := rexNow, rexSleep
	rexNow, rexSleep = clock.Now, clock.Sleep
	s.t.Cleanup(func() { rexNow, rexSleep = savedNow, savedSleep })
	return clock
}

func stampSeconds(stamp string) float64 {
	parsed := provider.ParseStamp(stamp)
	return float64(parsed.UnixNano()) / 1e9
}

func TestAHarnessErrorReadOffTheScreenCarriesNoReportTime(t *testing.T) {
	s := newRexSpy(t)
	s.records = []map[string]any{rootRecord("working", rexStamp(1, 0))}
	if look := s.backend.Look(streamBlock, false, jsonvalue.NewObject()); look.State != "working" {
		t.Fatal(look)
	}
	if at := s.backend.LookTime(streamBlock); at == nil || *at != stampSeconds(rexStamp(1, 0)) {
		t.Fatal(at)
	}
	s.records = nil
	s.run = func(args []string) (string, error) {
		s.calls = append(s.calls, args)
		if args[0] == "capture" {
			return "● Working on it\n■ stream error: unexpected status 401 Unauthorized\n", nil
		}
		return "", nil
	}
	look := s.backend.Look(streamBlock, false, jsonvalue.NewObject())
	if look.State != "idle" || look.Error != "" || !strings.Contains(look.Note, "401") || s.backend.LookTime(streamBlock) != nil {
		t.Error(look)
	}
}

func TestTwentyWorkingReportsThenIdleTakeAtMostTwoStatusCalls(t *testing.T) {
	s := newRexSpy(t)
	s.records = []map[string]any{rootRecord("working", rexStamp(1, 0))}
	var lines []string
	for n := range 20 {
		lines = append(lines, reportLine(streamBlock, "working", rexStamp(2+n, 0), map[string]string{"msg": fmt.Sprintf("tool %d", n)}))
	}
	lines = append(lines, reportLine(streamBlock, "idle", rexStamp(30, 0), nil))
	if state, note := s.wait(scripted(lines...), nil, 3000); state != "idle" || note != "" || s.statusCalls() != 1 {
		t.Error(state, note, s.calls)
	}
}

func TestAStaleQueuedIdleOlderThanTheLooksWorkingDoesNotEndASettleWait(t *testing.T) {
	s := newRexSpy(t)
	s.records = []map[string]any{rootRecord("working", rexStamp(5, 0))}
	if state, note := s.wait(scripted(reportLine(streamBlock, "idle", rexStamp(4, 0), nil)), nil, 600); state != "" || note != "timeout" || s.statusCalls() != 1 {
		t.Error(state, note, s.statusCalls())
	}
}

func TestAnEqualTimestampIsKeptAndAStrictlyOlderOneDropped(t *testing.T) {
	s := newRexSpy(t)
	provider.Looked(streamBlock, jsonvalue.DecodeObject(jsonvalue.Dump(rootRecord("working", rexStamp(5, 7)))))
	older := reportLine(streamBlock, "idle", rexStamp(5, 6), nil)
	equal := reportLine(streamBlock, "idle", rexStamp(5, 7), nil)
	stream := scripted(older, equal)
	event, _ := stream.Next(0.5)
	if event == nil || event.Kind != "state" || event.State != "idle" || !event.UpdatedAt.Equal(provider.ParseStamp(rexStamp(5, 7)).Time) {
		t.Fatal(event)
	}
	if next, _ := stream.Next(0.05); next != nil {
		t.Fatal("the older one was delayed:", next)
	}
	s.records = []map[string]any{rootRecord("working", rexStamp(5, 7))}
	if state, note := s.wait(scripted(older, equal), nil, 3000); state != "idle" || note != "" || s.statusCalls() != 1 {
		t.Fatal(state, note, s.statusCalls())
	}
	for _, stamp := range []string{"2026-12-07T10:00:05.000007999+00:00", "2026-12-07T10:00:05.000007999Z", "2026-12-07T11:00:05.000007500+01:00"} {
		if !provider.ParseStamp(stamp).Equal(provider.ParseStamp(rexStamp(5, 7)).Time) {
			t.Error("not equal:", stamp)
		}
		if event, _ := scripted(reportLine(streamBlock, "idle", stamp, nil)).Next(0.5); event == nil || event.Kind != "state" || event.State != "idle" {
			t.Error(stamp, event)
		}
	}
	if event, _ := scripted(reportLine(streamBlock, "idle", "2026-12-07T11:00:05.000006999+01:00", nil)).Next(0.05); event != nil {
		t.Error("an earlier one kept:", event)
	}
}

func TestChildRecordsCostNoRexCall(t *testing.T) {
	s := newRexSpy(t)
	var children []string
	for n := range 5 {
		children = append(children, reportLine(streamBlock, "working", rexStamp(10+n, 0), map[string]string{"child": fmt.Sprintf("lane-x%d", n)}))
	}
	if event, _ := scripted(children...).Next(0.05); event != nil || len(s.calls) != 0 {
		t.Fatal(event, s.calls)
	}
	s.records = []map[string]any{rootRecord("working", rexStamp(1, 0)), {"id": "lane-x", "state": "idle", "updated_at": rexStamp(50, 0)}}
	if state, note := s.wait(scripted(children...), nil, 400); state != "" || note != "timeout" || s.statusCalls() != 1 {
		t.Fatal(state, note, s.statusCalls())
	}
	if root := provider.RootStatus(jsonvalue.DecodeObject(`{"records": [{"id": "lane-x", "state": "idle", "updated_at": "` + rexStamp(50, 0) + `"}]}`)); root != nil {
		t.Fatal(root)
	}
	inner := rexLine(streamBlock, "program_status_changed", map[string]any{"reason": "report", "record": map[string]any{"id": "lane-x", "state": "idle", "app": "pi",
		"updated_at": rexStamp(60, 0)}})
	if event, _ := scripted(inner).Next(0.05); event != nil {
		t.Error(event)
	}
}

func TestARemovalOfChildIDsOnlyCostsNoLookAndAnyOtherRemovalLooks(t *testing.T) {
	s := newRexSpy(t)
	if event, _ := scripted(rexLine(streamBlock, "program_status_removed", map[string]any{"ids": []any{"lane-x"}, "reason": "clear"})).Next(0.05); event != nil || len(s.calls) != 0 {
		t.Fatal(event)
	}
	for _, payload := range []map[string]any{{"ids": []any{""}, "reason": "clear"}, {"ids": []any{"lane-x", ""}}, {"ids": []any{}}, {"ids": "lane-x"},
		{"reason": "owner_exited"}, {}} {
		event, _ := scripted(rexLine(streamBlock, "program_status_removed", payload)).Next(0.5)
		if event == nil || event.Kind != "changed" || strings.Join(event.Panes, ",") != streamBlock {
			t.Error(payload, event)
		}
	}
	s.records = []map[string]any{rootRecord("working", rexStamp(1, 0))}
	if state, note := s.wait(scripted(rexLine(streamBlock, "program_status_removed", map[string]any{"ids": []any{"lane-x"}})), nil, 400); state != "" || note != "timeout" ||
		s.statusCalls() != 1 {
		t.Fatal(state, note)
	}
	s.calls = nil
	s.process = map[string]any{"child": map[string]any{"pid": 10, "name": "zsh"}, "foreground": map[string]any{"pid": 10, "name": "zsh"}}
	statuses := 0
	answer := s.answer
	s.answer = func(args []string) (*jsonvalue.Object, error) {
		if lastOf(args) == "program_status" {
			statuses++
			if statuses > 1 {
				s.records = nil
			}
		}
		return answer(args)
	}
	stream := scripted()
	stream.Push(rexLine(streamBlock, "program_status_removed", map[string]any{"ids": []any{""}, "reason": "clear"}))
	if state, note := s.wait(stream, nil, 3000); state != "" || note != "pane_gone" || statuses != 2 {
		t.Error(state, note, statuses)
	}
}

func TestAnErrorRootSettlesAsFailedAndBlockedKeepsItsNote(t *testing.T) {
	s := newRexSpy(t)
	s.records = []map[string]any{rootRecord("working", rexStamp(1, 0))}
	if state, note := s.wait(scripted(reportLine(streamBlock, "error", rexStamp(2, 0), map[string]string{"msg": "provider overloaded"})), nil, 3000); state != "failed" ||
		note != "provider overloaded" || s.statusCalls() != 1 {
		t.Fatal(state, note)
	}
	s.calls = nil
	provider.ForgetLooked()
	dialog := reportLine(streamBlock, "blocked", rexStamp(3, 0), map[string]string{"msg": "Allow Bash?", "kind": "permission"})
	if state, note := s.wait(scripted(dialog), nil, 3000); state != "blocked" || note != "permission: Allow Bash?" {
		t.Fatal(state, note)
	}
	s.records = []map[string]any{rootRecord("idle", rexStamp(1, 0))}
	if state, note := s.wait(scripted(dialog), []string{"working"}, 3000); state != "blocked" || note != "permission: Allow Bash?" {
		t.Error(state, note)
	}
}

// StartAgent opens its stream through the rex_stream seam, as every other Rex wait (backend_rex.py's start_agent
// builds the same RexStream the tests replace; review B of PR #323).
func TestStartAgentOpensItsStreamThroughTheSeam(t *testing.T) {
	osTest(t, "it writes a failing rex script on PATH, run as a real child process only should the seam be bypassed")
	s := newRexSpy(t)
	bin := t.TempDir()
	writeScript(t, bin+"/rex", "#!/bin/sh\nexit 1\n") // never the real rex, should the seam be bypassed
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	opened := 0
	rexStreamOf = func([]string, string) (provider.EventStream, error) { opened++; return nil, &eventsError{"no stream"} }
	s.answer = func([]string) (*jsonvalue.Object, error) { return nil, Fail("rex down") }
	s.backend.StartAgent("lane-a", "pi", "block:01", nil, []string{"pi"})
	if opened != 1 {
		t.Fatalf("the seam opened %d streams", opened)
	}
}
