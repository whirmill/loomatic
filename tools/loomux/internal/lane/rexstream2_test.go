package lane

// tools/mux/tests/lane/test_lane_rex_stream.py, part 2 (RexStreamRulesTest): the submission, a passed record, a
// destroyed session, the backstop and Codex reports.

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
)

func objectOf(value map[string]any) *jsonvalue.Object {
	data, _ := json.Marshal(value)
	return jsonvalue.DecodeObject(string(data))
}

func (s *rexSpy) awaitSubmitted(before map[string]any, stream provider.EventStream) string {
	s.t.Helper()
	held := stream
	shown, err := s.backend.awaitSubmitted(streamBlock, objectOf(before), &held)
	if err != nil {
		s.t.Fatal(err)
	}
	return shown
}

func TestAwaitSubmittedWithAStateEventTakesAtMostOneStatusCall(t *testing.T) {
	s := newRexSpy(t)
	before := rootRecord("idle", rexStamp(1, 0))
	provider.Looked(streamBlock, objectOf(before))
	if shown := s.awaitSubmitted(before, scripted(reportLine(streamBlock, "working", rexStamp(2, 0), nil))); shown != "working" || s.statusCalls() != 0 {
		t.Fatal(shown, s.calls)
	}
	if shown := s.awaitSubmitted(before, scripted(reportLine(streamBlock, "blocked", rexStamp(3, 0), map[string]string{"msg": "Allow?", "kind": "permission"}))); shown != "blocked" {
		t.Fatal(shown)
	}
	s.records = nil
	s.process = map[string]any{"child": map[string]any{"pid": 10, "name": "zsh"}, "foreground": map[string]any{"pid": 10, "name": "zsh"}}
	exited := scripted(reportLine(streamBlock, "working", rexStamp(4, 0), map[string]string{"child": "lane-x"}),
		rexLine(streamBlock, "program_status_removed", map[string]any{"ids": []any{""}, "reason": "clear"}))
	if shown := s.awaitSubmitted(before, exited); shown != "exited" || s.statusCalls() != 1 {
		t.Error(shown, s.statusCalls())
	}
}

func TestARexErrorOnceThePromptIsGoingInIsUnconfirmedAndOneBeforeItIsNotSent(t *testing.T) {
	s := newRexSpy(t)
	s.records = []map[string]any{rootRecord("idle", rexStamp(1, 0))}
	savedSettle := PasteSettleS
	PasteSettleS = 0
	t.Cleanup(func() { PasteSettleS = savedSettle })
	run := s.run
	for _, step := range [][]string{{"api", "call", "block.event"}, {"send-key"}} {
		s.run = func(args []string) (string, error) {
			if len(args) >= len(step) && strings.Join(args[:len(step)], " ") == strings.Join(step, " ") {
				s.calls = append(s.calls, args)
				return "", rexError("rex "+args[0]+" failed (rex_unresponsive)", 1, "rex_unresponsive")
			}
			return run(args)
		}
		failure, _, shown := s.backend.Submit(streamBlock, "do it")
		if shown != "unconfirmed" || failure == nil || !strings.Contains(*failure, "(rex_unresponsive) once its text was going in") ||
			!strings.Contains(*failure, "inspect the lane before resending") {
			t.Error(step, failure, shown)
		}
	}
	s.run = run
	s.answer = func(args []string) (*jsonvalue.Object, error) {
		s.calls = append(s.calls, args)
		if lastOf(args) == "program_status" {
			return nil, rexError("rex block call failed (rex_unresponsive)", 1, "rex_unresponsive")
		}
		return s.defaultAnswer(args)
	}
	failure, _, shown := s.backend.Submit(streamBlock, "do it")
	if shown != "" || failure == nil || !strings.Contains(*failure, "the prompt failed (rex_unresponsive)") {
		t.Error(failure, shown)
	}
}

func TestAwaitSubmittedJudgesAnEqualTimeAlikeOnTheStreamAndByALook(t *testing.T) {
	s := newRexSpy(t)
	before := rootRecord("idle", rexStamp(1, 5))
	provider.Looked(streamBlock, objectOf(before))
	again := reportLine(streamBlock, "idle", "2026-12-07T10:00:01.000005999+00:00", nil)
	newer := reportLine(streamBlock, "idle", rexStamp(1, 6), nil)
	if shown := s.awaitSubmitted(before, scripted(again, newer)); shown != "working" || s.statusCalls() != 0 {
		t.Fatal(shown, s.calls)
	}
	s.records = []map[string]any{before}
	savedSubmit := SubmitS
	SubmitS = 0.3
	t.Cleanup(func() { SubmitS = savedSubmit })
	if shown := s.awaitSubmitted(before, scripted(again)); shown != "" {
		t.Fatal("stream:", shown)
	}
	if shown := s.awaitSubmitted(before, nil); shown != "" {
		t.Fatal("look:", shown)
	}
	if shown := s.awaitSubmitted(before, scripted(reportLine(streamBlock, "working", rexStamp(1, 5), nil))); shown != "working" {
		t.Error(shown)
	}
}

func TestAwaitSubmittedLooksEveryFiveSecondsOfSilence(t *testing.T) {
	s := newRexSpy(t)
	clock := s.useClock()
	before := rootRecord("idle", rexStamp(1, 0))
	s.records = []map[string]any{before}
	savedSubmit := SubmitS
	SubmitS = 20
	t.Cleanup(func() { SubmitS = savedSubmit })
	if shown := s.awaitSubmitted(before, &silentStream{clock}); shown != "" || submitBackstopS != 5.0 || s.statusCalls() != 4 {
		t.Error(shown, s.statusCalls(), s.calls)
	}
}

func TestBlockOfHonoursAPassedRecord(t *testing.T) {
	s := newRexSpy(t)
	record := jsonvalue.NewObject("backend", "rex", "pane_id", streamBlock, "kind", "pi")
	if block, found := s.backend.BlockOf(streamBlock, record); block != streamBlock || found != record {
		t.Fatal(block, found)
	}
	s.records = []map[string]any{rootRecord("working", rexStamp(1, 0))}
	if look := s.backend.Look(streamBlock, false, record); look.State != "working" || s.globs != 0 {
		t.Fatal(look, s.globs)
	}
	s.backend.BlockOf(streamBlock, nil)
	if s.globs != 1 {
		t.Fatal(s.globs)
	}
	empty := jsonvalue.NewObject()
	if block, found := s.backend.BlockOf(streamBlock, empty); block != streamBlock || found != empty {
		t.Fatal(block, found)
	}
	if look := s.backend.Look(streamBlock, false, empty); look.State != "working" || s.globs != 1 {
		t.Fatal(look, s.globs)
	}
	clock := s.useClock()
	if state, note := s.wait(&silentStream{clock}, nil, 3*60_000); state != "" || note != "timeout" || s.globs != 2 || s.statusCalls() != 1+1+4 {
		t.Error(state, note, s.globs, s.statusCalls())
	}
}

// destroyingStream ends its session once it has told it (the session and its blocks gone when the wait looks).
type destroyingStream struct {
	*provider.RexStream
	spy *rexSpy
}

func (d *destroyingStream) Next(timeout float64) (*provider.Event, error) {
	event, err := d.RexStream.Next(timeout)
	d.spy.closed = true
	return event, err
}

func TestSessionDestroyedSurfaces(t *testing.T) {
	s := newRexSpy(t)
	line, _ := json.Marshal(map[string]any{"type": "session_destroyed", "payload": map[string]any{"session_id": rexSession}})
	event, _ := scripted(string(line)).Next(0.5)
	if event == nil || event.Kind != "changed" || strings.Join(event.Panes, ",") != streamBlock || event.Destroyed != rexSession {
		t.Fatal(event)
	}
	s.records = []map[string]any{rootRecord("working", rexStamp(1, 0))}
	if state, note := s.wait(&destroyingStream{scripted(string(line)), s}, nil, 3000); state != "" || note != "pane_gone" || s.statusCalls() != 2 {
		t.Error(state, note, s.statusCalls())
	}
}

func TestASilentBlockIsLookedAtOncePerBackstop(t *testing.T) {
	s := newRexSpy(t)
	clock := s.useClock()
	s.records = []map[string]any{rootRecord("working", rexStamp(1, 0))}
	if FileBackstopS != 60 {
		t.Fatal(FileBackstopS)
	}
	minutes := 5
	if state, note := s.wait(&silentStream{clock}, nil, minutes*60_000); state != "" || note != "timeout" || s.statusCalls() != 1+minutes*60/60 {
		t.Error(state, note, s.statusCalls())
	}
}

func TestCodexRootReportsAreJudgedLikeEveryHarness(t *testing.T) {
	s := newRexSpy(t)
	s.records = []map[string]any{{"state": "working", "app": "codex", "updated_at": rexStamp(1, 0)}}
	done := rexLine(streamBlock, "program_status_changed", map[string]any{"id": "", "reason": "report", "record": map[string]any{"state": "done", "app": "codex",
		"updated_at": rexStamp(2, 0)}})
	if state, note := s.wait(scripted(done), nil, 3000); state != "done" || note != "" || s.statusCalls() != 1 {
		t.Error(state, note, s.statusCalls())
	}
}
