package lane

// tools/mux/tests/lane/test_lane_rex_stream.py, part 4 (FewerCallsWatchRexTest): polled and degraded watches, a live
// Rex stream, start_agent's rounds.

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
)

func TestDegradedModeOpensNoStreamPerRound(t *testing.T) {
	w := newRexWatch(t)
	w.script = &scriptStream{clock: w.clock}
	var dies func() (*provider.Event, error)
	dies = func() (*provider.Event, error) {
		w.script.at(w.clock.now.Add(time.Second), dies)
		return nil, provider.Coded("rex events ended (the server went away?)", provider.EventsUnavailable)
	}
	w.script.at(w.second(3), dies)
	sends := []float64{2.0, 3.0}
	wakerWait = func(_ *provider.Waker, wait time.Duration) bool {
		before := w.clock.now
		w.clock.advance(wait)
		for _, second := range []float64{10, 20} {
			if mark := w.second(second); before.Before(mark) && !mark.After(w.clock.now) {
				w.send("lane-b", sends[0])
				sends = sends[1:]
			}
		}
		return false
	}
	watch, message, _ := w.watch(watchedLanes, 0.5)
	if !strings.Contains(message, "no event from") || len(w.opened) != 1+Reconnects || !w.opened[0].closed || watch.trackers["lane-b"].Since != 3.0 {
		t.Error(message, len(w.opened), watch.trackers["lane-b"].Since)
	}
}

func TestAWatchWithNoWakerPollsAtTheUnwokenTick(t *testing.T) {
	w := newRexWatch(t)
	tracker, err := NewWatch([]string{"lane-a"}, 0.5, DefaultCaller).tracker("lane-a")
	if err != nil {
		t.Fatal(err)
	}
	unwoken := 1.0
	stream := &scriptStream{clock: w.clock}
	held := &Held{UnwokenTick: &unwoken, Stream: stream}
	var pauses []float64
	w.clock.onSleep = func(span time.Duration) {
		pauses = append(pauses, span.Seconds())
		w.clock.advance(span)
	}
	news := w.second(3.2)
	tick := WatchTickS
	found, why, _, err := FollowHere([]*Tracker{tracker}, w.clock.now.Add(30*time.Second), func() bool { return !w.clock.now.Before(news) },
		&tick, false, held)
	if err != nil || len(found) != 0 || why != "stopped" || !stream.closed || len(pauses) == 0 || maxOf(pauses) > 1.0 || w.clock.now.Sub(news).Seconds() >= 1.0+1e-9 {
		t.Error(found, why, err, stream.closed, pauses, w.clock.now.Sub(news))
	}
}

func maxOf(values []float64) float64 {
	top := values[0]
	for _, value := range values {
		top = max(top, value)
	}
	return top
}

func TestAPolledWatchDropsTheHeldStreamEvenWhenItsFirstPollEndsIt(t *testing.T) {
	w := newRexWatch(t)
	os.WriteFile(w.resultOf("lane-a"), []byte("Done.\nRESULT: done\n"), 0o644)
	w.states[watchedBlocks["lane-a"]] = "idle"
	tracker, err := NewWatch([]string{"lane-a"}, 0.5, DefaultCaller).tracker("lane-a")
	if err != nil {
		t.Fatal(err)
	}
	stream := &scriptStream{clock: w.clock}
	found, why, _, err := FollowHere([]*Tracker{tracker}, w.clock.now.Add(30*time.Second), nil, nil, false, &Held{Stream: stream})
	if err != nil || len(found) != 1 || found[0].Verdict.Kind != OutcomeResult || !stream.closed {
		t.Error(found, why, err, stream.closed)
	}
}

// runDue is a sleep on the fake clock that runs the actions of script it passes (their events go nowhere).
func (w *rexWatch) runDue(span time.Duration, script *scriptStream) {
	w.clock.advance(span)
	for len(script.actions) > 0 && !script.actions[0].at.After(w.clock.now) {
		first := script.actions[0]
		script.actions = script.actions[1:]
		first.action()
	}
}

func TestAPolledWatchReportsTwoLanesThatFinishInTheSameSecond(t *testing.T) {
	w := newRexWatch(t)
	timetable := &scriptStream{clock: w.clock}
	timetable.at(w.second(4.9), w.finishes("lane-a"))
	timetable.at(w.second(4.95), w.finishes("lane-b"))
	w.clock.onSleep = func(span time.Duration) { w.runDue(span, timetable) }
	wakerWait = func(_ *provider.Waker, wait time.Duration) bool { w.runDue(wait, timetable); return false }
	_, message, _ := w.watch([]string{"lane-a", "lane-b"}, 0.5)
	if len(w.opened) != 0 || !strings.Contains(message, "Summary (2 events):\n") || !strings.Contains(message, "result-lane-a.md ends with 'RESULT: done'") ||
		!strings.Contains(message, "result-lane-b.md ends with 'RESULT: done'") || w.elapsed() > 5+1e-6 {
		t.Error(len(w.opened), message, w.elapsed())
	}
}

// liveStream is a scripted RexStream that records what the watch asks of it.
type liveStream struct {
	*provider.RexStream
	waker    *provider.Waker
	followed [][]string
	closed   bool
}

func (l *liveStream) WakeOn(waker *provider.Waker) { l.waker = waker; l.RexStream.WakeOn(waker) }
func (l *liveStream) Follow(blocks []string) bool {
	l.followed = append(l.followed, blocks)
	return l.RexStream.Follow(blocks)
}
func (l *liveStream) Close() { l.closed = true; l.RexStream.Close() }

func TestAWatchAcrossThreeSendsKeepsOneLiveRexStreamWokenByItsLines(t *testing.T) {
	w := newRexWatch(t)
	laneNow, laneSleep = time.Now, time.Sleep
	block := watchedBlocks["lane-a"]
	live := &liveStream{RexStream: provider.ScriptedRexStream(nil)}
	rexStreamOf = func(panes []string, _ string) (provider.EventStream, error) {
		live.RexStream.Follow(panes)
		w.opened = append(w.opened, nil)
		return live, nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, number := range []float64{2, 3, 4} {
			time.Sleep(300 * time.Millisecond) // sleep fake: the scripted sends' pace on the live stream
			w.send("lane-a", number)
			live.Push(reportLine(block, "working", rexStamp(10+int(number), 0), nil))
		}
		time.Sleep(300 * time.Millisecond) // sleep fake: the scripted sends' pace on the live stream
		os.WriteFile(w.resultOf("lane-a"), []byte("Done.\nRESULT: done\n"), 0o644)
		w.setState(block, "idle")
		live.Push(reportLine(block, "idle", rexStamp(20, 0), nil))
	}()
	began := time.Now()
	watch, message, _ := w.watch([]string{"lane-a"}, 1)
	took := time.Since(began)
	<-done
	if !strings.Contains(message, "ends with 'RESULT: done'") || len(w.opened) != 1 || live.waker != watch.waker || !live.closed ||
		watch.trackers["lane-a"].Since != 4.0 || len(live.followed) != 0 || took >= 5*time.Second || w.statusCalls() > 4+1 {
		t.Error(message, len(w.opened), live.waker == watch.waker, live.closed, watch.trackers["lane-a"].Since, live.followed, took, w.statusCalls())
	}
	t.Logf("[rex-calls] live RexStream watch across 3 sends: %d stream, %d program_status, %.2f s", len(w.opened), w.statusCalls(), took.Seconds())
}

func TestStartAgentAsksOneProcessAndOneCapturePerRound(t *testing.T) {
	w := newRexWatch(t)
	block := watchedBlocks["lane-a"]
	rexJSONCall = func(_ float64, _ bool, args ...string) (*jsonvalue.Object, error) {
		if lastOf(args) == "program_status" {
			w.calls = append(w.calls, args)
			return jsonvalue.DecodeObject(`{"records": []}`), nil
		}
		return w.answer(args)
	}
	rexRunCall = func(args []string, _ float64, _ bool, _ string, _ []string) (string, error) {
		w.calls = append(w.calls, args)
		if args[0] == "capture" {
			return "pi v1\n> \n", nil
		}
		return "", nil
	}
	savedNow, savedSleep, savedQuiet := rexNow, rexSleep, QuietReadyS
	rexNow, rexSleep, QuietReadyS = w.clock.Now, w.clock.Sleep, 2.0
	t.Cleanup(func() { rexNow, rexSleep, QuietReadyS = savedNow, savedSleep, savedQuiet })
	rexStreamOf = func([]string, string) (provider.EventStream, error) { return &silentStream{w.clock}, nil }
	NewRexBackend().StartAgent("lane-a", "pi", block, nil, nil)
	rounds, processes, captures := w.statusCalls(), 0, 0
	for _, call := range w.calls {
		if lastOf(call) == "process" {
			processes++
		}
		if call[0] == "capture" {
			captures++
		}
	}
	if rounds < 5 || processes != rounds || captures != rounds {
		t.Error(rounds, processes, captures, w.calls)
	}
	t.Logf("[rex-calls] start_agent (silent harness, 2 s still): %d rounds, %d process, %d capture", rounds, processes, captures)
}
