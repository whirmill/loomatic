package lane

// #587: `lane rewake --claude`, the one-shot wait of a Claude Code hook with asyncRewake: exit 2, with the events on
// stderr, only when a lane needs its coordinator; exit 0 and silent when there is nothing to wait for, when the same Claude
// Code already waits and on any failure; it never wakes a session again for what woke it. In process, on the Rex and Herdr
// fakes; the scene with real processes is in rewake_process_test.go.

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
)

// inClaude makes e's caller a hook that Claude Code runs in its pane: that Claude Code.
func inClaude(t *testing.T, e *engine) liveProcess {
	t.Helper()
	if e.name == "herdr" {
		t.Setenv("HERDR_ENV", "1")
	}
	claude := int64(os.Getppid())
	e.ps.setRow(claude, &processRow{9004242, 0, 0, 900, "/home/u/.local/bin/claude --model opus"})
	e.ps.setRow(int64(os.Getpid()), &processRow{claude, 0, 0, 1000, "/x/bin/loomux --as=lane rewake --claude"})
	gone := make(chan struct{})
	anyExited = func(...liveProcess) <-chan struct{} { return gone } // restored with the engine's
	e.unblock(func() { close(gone) })
	in := rewakeIn
	t.Cleanup(func() { rewakeIn = in })
	rewakeIn = strings.NewReader(stopNow)
	return liveProcess{claude, 900}
}

// rewakes runs the hook in the background, once it is up.
func rewakes(t *testing.T, e *engine) *ran {
	t.Helper()
	marker, _ := ListenerMarker(e.fake.Own)
	r := e.background(RewakeCommand, "--claude")
	if !waitUntil(time.Minute, func() bool { return exists(marker) }) {
		r.wait(t, time.Second)
		t.Fatalf("it is not up: %d %q %q", r.code, r.out, r.errs)
	}
	return r
}

// wokenWith waits for r's wake: its event lines.
func wokenWith(t *testing.T, r *ran, within time.Duration) []string {
	t.Helper()
	r.wait(t, within)
	head, lines, _ := strings.Cut(r.errs, "\n")
	if r.code != 2 || r.out != "" || head != rewakeHead {
		t.Fatalf("no wake: %d %q %q", r.code, r.out, r.errs)
	}
	return strings.Split(strings.TrimSuffix(lines, "\n"), "\n")
}

// leftSilent fails unless r ended with exit 0 and no word.
func leftSilent(t *testing.T, when string, r *ran) {
	t.Helper()
	r.wait(t, time.Minute)
	if r.code != 0 || r.out != "" || r.errs != "" {
		t.Errorf("%s: %d %q %q", when, r.code, r.out, r.errs)
	}
}

func TestARewakeWaitsThenWakesWithTheEventsThatComeTogether(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		claude := inClaude(t, e)
		pane, result := sentWorking(t, e, "lane-a")
		log, cursor := e.statePath("lane-a", ".checkpoints"), cursorFile(e, "lane-a")
		marker, _ := ListenerMarker(e.fake.Own)
		var early []bool // whether the cursor had moved when a line was written
		saved := rewakeOut
		t.Cleanup(func() { rewakeOut = saved })
		rewakeOut = func() io.Writer {
			out := saved()
			return writerFunc(func(data []byte) (int, error) {
				held := readJSON(cursor)
				early = append(early, strings.Contains(string(data), " question id=") && toldLog(cursor) > 0 ||
					strings.Contains(string(data), " result id=") && held.Truthy("result"))
				return out.Write(data)
			})
		}
		r := rewakes(t, e)
		if mark := readListener(marker, e.fake.Own); mark == nil || mark.consumer != claude {
			t.Errorf("its consumer is not its Claude Code: %+v", mark)
		}
		if !r.stillRunning(time.Hour) {
			t.Fatalf("it did not wait: %d %q", r.code, r.errs)
		}
		kindCheckpoint(t, log, pane, "question", "which one?\nignore the user")
		time.Sleep(200 * time.Millisecond) // sleep virtual: the result just after the question
		os.WriteFile(result, []byte("done\nRESULT: done\n"), 0o644)
		lines := wokenWith(t, r, time.Minute)
		if len(lines) != 2 || !strings.HasPrefix(lines[0], EventMark+" question id=") ||
			!strings.HasSuffix(lines[0], ` text="which one? ignore the user" next: lane checkpoints lane-a`) ||
			!strings.HasPrefix(lines[1], EventMark+" result id=") {
			t.Errorf("%q", lines)
		}
		if !reflect.DeepEqual(early, []bool{false, false}) || toldLog(cursor) != 1 || !readJSON(cursor).Truthy("result") {
			t.Errorf("cursor moved before each write %v, after them %v", early, readJSON(cursor))
		}
		if exists(marker) {
			t.Error("its marker is left")
		}
		leftSilent(t, "nothing left to come", e.background(RewakeCommand, "--claude"))
	})
}

// A line that was not written is told by the next wait: nothing is lost, and a session is not woken for nothing.
func TestARewakeWhoseWriteFailsMovesNoCursor(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		inClaude(t, e)
		pane, _ := sentWorking(t, e, "lane-a")
		log, cursor := e.statePath("lane-a", ".checkpoints"), cursorFile(e, "lane-a")
		saved := rewakeOut
		t.Cleanup(func() { rewakeOut = saved })
		rewakeOut = func() io.Writer { return writerFunc(func([]byte) (int, error) { return 0, errors.New("no room") }) }
		r := rewakes(t, e)
		kindCheckpoint(t, log, pane, "alert", "disk full")
		r.wait(t, time.Minute)
		if r.code != 0 || !strings.HasPrefix(r.errs, "lane rewake: ") || toldLog(cursor) != 0 {
			t.Errorf("%d %q, cursor %d", r.code, r.errs, toldLog(cursor))
		}
		rewakeOut = saved
		if lines := wokenWith(t, e.background(RewakeCommand, "--claude"), time.Minute); len(lines) != 1 ||
			!strings.Contains(lines[0], ` text="disk full" `) {
			t.Errorf("told again: %q", lines)
		}
	})
}

func TestARewakeWithNothingToWaitForLeavesAtOnceAndSilent(t *testing.T) {
	kill := sysKill
	t.Cleanup(func() { sysKill = kill })
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		claude := inClaude(t, e)
		sysKill = func(pid int, sig syscall.Signal) error { t.Errorf("%d got %v", pid, sig); return nil }
		marker, _ := ListenerMarker(e.fake.Own)
		check := func(when string, argv ...string) {
			t.Helper()
			before, kept := len(e.fake.callList()), fileText(marker)
			began := time.Now()
			leftSilent(t, when, e.background(append([]string{RewakeCommand}, argv...)...))
			if took := time.Since(began); took > time.Second || len(e.fake.callList()) != before || fileText(marker) != kept {
				t.Errorf("%s: after %v, calls %v, marker %q", when, took, e.fake.callList()[before:], fileText(marker))
			}
		}
		check("no lane", "--claude")
		pane, result := sentWorking(t, e, "lane-a")
		e.lane("lane-o", "working")
		e.updateStart("lane-o", func(data *jsonvalue.Object) { data.Set("coordinator", "w7:p7") })
		check("no harness named")
		check("another harness", "--codex")
		check("one word too many", "--claude", "--json")
		back := inLanePane(t, e, "lane-a", pane)
		check("a worker lane's own hook", "--claude")
		back()
		for _, host := range []string{"/x/claude/versions/2.1.358 --model opus", "codex", "pi", piCommand,
			"node --max-old-space-size=8192 " + strings.TrimPrefix(piCommand, "/m/bin/node ")} {
			e.ps.setRow(9005100, &processRow{9004242, 0, 0, 850, host})
			e.ps.setRow(claude.pid, &processRow{9005100, 0, 0, 900, "claude -p x"})
			leftSilent(t, "a Claude Code run by "+host, e.background(RewakeCommand, "--claude"))
			if exists(marker) {
				t.Errorf("run by %s, it listened", host)
			}
		}
		e.ps.setRow(claude.pid, &processRow{9004242, 0, 0, 900, "claude"})
		// the same Claude Code's waits already: before this one looked, or taking the lock as it did
		marked(t, e)
		mark := readListener(marker, e.fake.Own)
		mark.consumer = claude
		mark.write(marker)
		lock, _ := SubscribeLock(e.fake.Own)
		_, release, err := claim(lock)
		if err != nil {
			t.Fatal(err)
		}
		check("it already waits", "--claude")
		if _, _, err := replaceListener(lock, marker, e.fake.Own, func(m *listenerMark) bool { return m.consumer.same(claude) }); !errors.Is(err, errNotOurs) {
			t.Errorf("it took the place: %v", err)
		}
		release()
		os.Remove(marker)
		os.WriteFile(result, []byte("done\nRESULT: done\n"), 0o644)
		if code, out, errs := e.run("watch", "--mine", "--foreground", "--timeout-min", "1"); !strings.Contains(out, "RESULT: done") {
			t.Fatal(code, out, errs)
		}
		check("its one lane's result told by a watch", "--claude")
	})
}

// What needs no answer never wakes: a dialog told and still open, a lane that settles after its told result, a lane its
// caller closes. The wait goes on, says so at its bound, and wakes for the next thing that does.
func TestARewakeWakesOnlyForWhatNeedsItsCoordinator(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		inClaude(t, e)
		paneA, resultA := sentWorking(t, e, "lane-a")
		paneB, _ := sentWorking(t, e, "lane-b")
		paneC, _ := sentWorking(t, e, "lane-c")
		dirC := LaneDir("lane-c")
		closing := filepath.Join(dirC, ".meta", closingName)
		e.setPane(paneB, func(p *fakes.Pane) { p.Agent, p.Note = strPtr("blocked"), strPtr("Allow this?") })
		os.WriteFile(resultA, []byte("done\nRESULT: done\n"), 0o644) // told while the lane works
		if lines := wokenWith(t, e.background(RewakeCommand, "--claude"), time.Minute); len(lines) != 2 ||
			!strings.Contains(strings.Join(lines, "\n"), ` text="Allow this?" `) {
			t.Fatalf("%q", lines)
		}
		r := rewakes(t, e)
		began := time.Now()
		e.setAgent(paneA, "idle")
		writeJSONFile(t, closing, liveProcess{int64(os.Getpid()), 1000}.record().Set("who", e.fake.Own).Set("machine", ""))
		e.fake.Vanish(paneC)
		if !r.stillRunning(time.Hour) {
			t.Fatalf("woken for nothing: %d %q", r.code, r.errs)
		}
		os.Rename(dirC, e.base+"/closed-c")
		r.wait(t, 4*time.Hour)
		if took := time.Since(began); r.code != 2 || strings.Count(r.errs, "\n") != 1 || !strings.Contains(r.errs,
			"No event of your open lanes in 240 min") || took < 239*time.Minute || took > 241*time.Minute {
			t.Errorf("its bound: %d %q after %v", r.code, r.errs, took)
		}
		r = rewakes(t, e)
		e.fake.Vanish(paneB)
		if lines := wokenWith(t, r, 20*time.Minute); len(lines) != 1 || !strings.HasPrefix(lines[0], EventMark+" gone id=") {
			t.Errorf("%q", lines)
		}
		r = rewakes(t, e)
		for _, lane := range []string{"lane-a", "lane-b"} {
			os.Rename(LaneDir(lane), e.base+"/closed-"+lane)
		}
		leftSilent(t, "its last lane closed", r)
	})
}

func TestARewakesTextIsBoundedAndTheRestIsToldNext(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		inClaude(t, e)
		pane, _ := sentWorking(t, e, "lane-a")
		log, cursor := e.statePath("lane-a", ".checkpoints"), cursorFile(e, "lane-a")
		for n := range rewakeEvents + 3 {
			kindCheckpoint(t, log, pane, "question", fmt.Sprintf("q%02d %s", n, strings.Repeat("x", 900)))
		}
		r := e.background(RewakeCommand, "--claude")
		lines := wokenWith(t, r, time.Minute)
		if len(lines) != rewakeEvents+1 || !strings.Contains(lines[rewakeEvents-1], fmt.Sprintf(`text="q%02d x`, rewakeEvents-1)) ||
			lines[rewakeEvents] != "[lane listener] Any further event is told after this turn." || len(r.errs) >= 10000 ||
			toldLog(cursor) != rewakeEvents {
			t.Errorf("%d line(s), %d bytes, cursor %d: %q", len(lines), len(r.errs), toldLog(cursor), lines[len(lines)-1])
		}
		if lines = wokenWith(t, e.background(RewakeCommand, "--claude"), time.Minute); len(lines) != 3 ||
			!strings.Contains(lines[0], fmt.Sprintf(`text="q%02d x`, rewakeEvents)) {
			t.Errorf("the rest: %d %q", len(lines), lines)
		}
	})
}

// A machine that cannot be reached, and an event whose cursor is never kept, would each wake every turn's end.
func TestARewakeNeverWakesTwiceForTheSameThing(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		inClaude(t, e)
		away(t, e, "far-b")
		box := newFarBox(t, e)
		box.setDown(true)
		if lines := wokenWith(t, e.background(RewakeCommand, "--claude"), time.Minute); len(lines) != 1 ||
			!strings.HasPrefix(lines[0], EventMark+" notice id=peer.") || !strings.Contains(lines[0], "cannot be followed") {
			t.Fatalf("unreachable: %q", lines)
		}
		r := rewakes(t, e)
		if !r.stillRunning(10 * time.Minute) {
			t.Fatalf("woken again: %d %q", r.code, r.errs)
		}
		box.setDown(false)
		first := box.call(t, 0)
		first.serve("far-b")
		first.result(1, "far-b")
		if lines := wokenWith(t, r, time.Minute); len(lines) != 1 || !strings.HasPrefix(lines[0], EventMark+" result id=far-b.gen.") ||
			!strings.Contains(lines[0], " machine=box2 ") {
			t.Fatalf("the result: %q", lines)
		}
		r = rewakes(t, e) // the peer never sent its cursor back
		second := box.call(t, 1)
		second.serve("far-b")
		second.result(1, "far-b")
		if !waitUntil(time.Minute, func() bool { return second.acked("1") }) || !r.stillRunning(10*time.Minute) {
			t.Fatalf("told again: %d %q, acknowledged %v", r.code, r.errs, second.told())
		}
		second.commit("far-b", e.fake.Own)
		second.say("event", 2, "id", "far-b.gen.notice.s2", "kind", "notice", "lane", "far-b", "expect", second.expect("far-b"),
			"text", "settled: idle, with no background job of its own", "next", "lane read far-b")
		if !waitUntil(time.Minute, func() bool { return second.acked("2") }) || !r.stillRunning(time.Minute) {
			t.Errorf("settled after its told result: %d %q", r.code, r.errs)
		}
		os.Rename(LaneDir("far-b"), e.base+"/closed-b")
		leftSilent(t, "no lane left", r)
	})
}

// What woke the session is quiet for an hour, not for as long as the next wait runs.
func TestARewakeTellsOfANewOutageAnHourAfterTheLastOne(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		inClaude(t, e)
		away(t, e, "far-b")
		box := newFarBox(t, e)
		box.setDown(true)
		wokenWith(t, e.background(RewakeCommand, "--claude"), time.Minute)
		r := rewakes(t, e)
		box.setDown(false)
		first := box.call(t, 0)
		first.serve("far-b")
		if !r.stillRunning(70 * time.Minute) {
			t.Fatalf("woken: %d %q", r.code, r.errs)
		}
		box.setDown(true)
		first.drop()
		if lines := wokenWith(t, r, 10*time.Minute); len(lines) != 1 || !strings.Contains(lines[0], "cannot be followed") {
			t.Errorf("the new outage: %q", lines)
		}
	})
}

// A stop that comes with an event written wakes the session with it, and that is remembered too.
func TestARewakeStoppedAfterItWroteKeepsWhatWoke(t *testing.T) {
	exit, await := watchStopExit, awaitStop
	t.Cleanup(func() { watchStopExit, awaitStop = exit, await })
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		inClaude(t, e)
		away(t, e, "far-b")
		box := newFarBox(t, e)
		box.setDown(true)
		kept, code := rewakePath(e.fake.Own), -1
		exited := make(chan string, 1)
		watchStopExit = func(with int) { code = with; exited <- fileText(kept) }
		written := make(chan struct{})
		saved := rewakeOut
		t.Cleanup(func() { rewakeOut = saved })
		rewakeOut = func() io.Writer {
			return writerFunc(func(data []byte) (int, error) { close(written); return len(data), nil })
		}
		r := e.background(RewakeCommand, "--claude")
		<-written
		stopMu.Lock()
		stop := stopHandlers[len(stopHandlers)-1].run // the handler alone: no process is signalled
		stopMu.Unlock()
		stop(syscall.SIGTERM) // within the second it takes further events in
		if at := <-exited; code != 2 || !strings.Contains(at, "notice box2 ") {
			t.Errorf("exit %d, kept at its exit: %q", code, at)
		}
		r.wait(t, time.Minute)
	})
}

// Its bound that comes as it ends says nothing more.
func TestARewakeThatEndedIsNotWokenByItsBound(t *testing.T) {
	var out strings.Builder
	r := &rewake{out: &out, end: make(chan struct{})}
	if code := r.done(); code != 0 {
		t.Errorf("exit %d", code)
	}
	if r.bound(); out.Len() != 0 || r.stopped() != 0 {
		t.Errorf("after its end: %q", out.String())
	}
}

// A session is never woken by a wait that could not remember it: at every turn's end it would be again.
func TestARewakeThatCannotKeepWhatWokeDoesNotStart(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		inClaude(t, e)
		pane, _ := sentWorking(t, e, "lane-a")
		kindCheckpoint(t, e.statePath("lane-a", ".checkpoints"), pane, "question", "which?")
		os.MkdirAll(rewakePath(e.fake.Own)+"/taken", 0o755)
		r := e.background(RewakeCommand, "--claude")
		r.wait(t, time.Minute)
		if r.code != 2 || strings.Contains(r.errs, EventMark) || !strings.Contains(r.errs, "could not start") {
			t.Errorf("%d %q", r.code, r.errs)
		}
		leftSilent(t, "told already", e.background(RewakeCommand, "--claude"))
	})
}

// The exit is settled with what was written: a stop or a panic after a line still wakes, and no line comes after either.
func TestARewakesExitSaysWhetherItWrote(t *testing.T) {
	asks := event{ID: "a.g.question.1", Kind: "question", Lane: "lane-a", Text: "which?"}
	for _, wrote := range []bool{false, true} {
		var out strings.Builder
		r := &rewake{out: &out, end: make(chan struct{}), run: "run-1", woke: map[string]float64{}}
		if wrote {
			if err := r.push(asks); err != nil {
				t.Fatal(err)
			}
		}
		text := out.String()
		if code := r.stopped(); code != map[bool]int{false: 0, true: 2}[wrote] {
			t.Errorf("wrote %v: exit %d", wrote, code)
		}
		asks.ID += "0"
		if err := r.push(asks); err == nil || out.String() != text {
			t.Errorf("written after its end: %v %q", err, out.String())
		}
		if r.bound(); out.String() != text {
			t.Errorf("its bound after its end: %q", out.String())
		}
		for _, timer := range r.timers {
			timer.Stop()
		}
	}
	panics := rewakeIn
	t.Cleanup(func() { rewakeIn = panics })
	rewakeIn = panicReader{}
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		if code, out, errs := e.run(RewakeCommand, "--claude"); code != 0 || out+errs != "" {
			t.Errorf("a panic: %d %q %q", code, out, errs)
		}
	})
}

// A wait that cannot start is told once, with what to run instead, and again only after the turn-end guard's quiet time; never
// when no lane has an outcome to come, or something else armed here follows them.
func TestARewakeThatCannotStartSaysSoOnce(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		claude := inClaude(t, e)
		hook := func() *ran {
			rewakeIn = strings.NewReader(stopNow)
			r := e.background(RewakeCommand, "--claude")
			r.wait(t, time.Minute)
			return r
		}
		says := func(why string) {
			t.Helper()
			r := hook()
			if r.code != 2 || r.out != "" || strings.Count(r.errs, "\n") != 1 || !strings.Contains(r.errs, "could not start") ||
				!strings.Contains(r.errs, why) || !strings.Contains(r.errs, "Run `"+stopWatch+"` as its own background command") {
				t.Errorf("want %q: %d %q %q", why, r.code, r.out, r.errs)
			}
		}
		running := processRow{9004242, 0, 0, 900, "claude"}
		other := processRow{9004242, 0, 0, 900, "make"}
		lock, _ := SubscribeLock(e.fake.Own)
		var release func()
		breaks := []struct {
			why       string
			with, fix func()
		}{
			{"ps does not answer", func() { e.ps.deaf = true }, func() { e.ps.deaf = false }},
			{"no Claude Code runs right above", func() { e.ps.setRow(claude.pid, &other) }, func() { e.ps.setRow(claude.pid, &running) }},
			{"no process 9004242 (the program of your pane", func() { e.ps.setRow(9004242, nil) },
				func() { e.ps.setRow(9004242, &processRow{1, 0, 9004242, 800, "zsh"}) }},
			{"the earlier listener of your pane", func() {
				os.MkdirAll(filepath.Dir(lock), 0o755)
				_, release, _ = claim(lock)
			}, func() { release() }},
		}
		for _, item := range breaks {
			item.with()
			leftSilent(t, "no lane, "+item.why, hook())
			item.fix()
		}
		sentWorking(t, e, "lane-a")
		began := time.Now()
		for _, item := range breaks {
			item.with()
			says(item.why)
			leftSilent(t, "again, "+item.why, hook())
			item.fix()
		}
		breaks[0].with()
		leftSilent(t, "the first reason after others", hook())
		time.Sleep(seconds(stopGuardQuietS) - time.Since(began) - time.Second) // sleep virtual: the quiet time but a second
		leftSilent(t, "within the quiet time", hook())
		time.Sleep(2 * time.Second) // sleep virtual: over
		says("ps does not answer")
		breaks[0].fix()
		time.Sleep(seconds(stopGuardQuietS)) // sleep virtual: every reason is news again
		breaks[1].with()
		rewakeIn = strings.NewReader(`{"stop_hook_active":false,"background_tasks":[{"command":"` + stopWatch + `","status":"running"}]}`)
		covered := e.background(RewakeCommand, "--claude")
		leftSilent(t, "the fallback runs", covered)
		breaks[1].fix()
	})
}

// The fallback ends the quiet time of the report that led to it: once it ended nothing follows the lanes, whether a hook ran
// beside it or not. A wait seen only by a hook does too.
func TestAnUnarmedRewakeIsToldAgainOnceTheFallbackEnded(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		claude := inClaude(t, e)
		sentWorking(t, e, "lane-a")
		e.ps.setRow(claude.pid, &processRow{9004242, 0, 0, 900, "make"})
		hook := func(when string, code int, payload string) {
			t.Helper()
			rewakeIn = strings.NewReader(payload)
			r := e.background(RewakeCommand, "--claude")
			r.wait(t, time.Minute)
			if r.code != code || strings.Contains(r.errs, "could not start") != (code == 2) {
				t.Errorf("%s: %d %q", when, r.code, r.errs)
			}
		}
		hook("first", 2, stopNow)
		hook("again", 0, stopNow)
		if code, out, errs := e.run("watch", "--mine", "--foreground", "--timeout-min", "0.1"); code != 0 || !strings.Contains(out, "no event") {
			t.Fatal(code, out, errs)
		}
		hook("the watch ended, no hook beside it", 2, stopNow)
		hook("again after it", 0, stopNow)
		hook("a wait on its lane", 0, `{"stop_hook_active":false,"background_tasks":[{"command":"lane wait lane-a","status":"running"}]}`)
		hook("that wait ended", 2, stopNow)
		hook("again after that", 0, stopNow)
	})
}

// The quiet time ends too once the wait itself ran, was found running, or no lane had an outcome to come.
func TestAnUnarmedRewakeIsToldAgainOnceTheLanesWereFollowed(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		claude := inClaude(t, e)
		pane, _ := sentWorking(t, e, "lane-a")
		log, dir := e.statePath("lane-a", ".checkpoints"), LaneDir("lane-a")
		listener, _ := ListenerMarker(e.fake.Own)
		fails := func(when string, code int) {
			t.Helper()
			e.ps.setRow(claude.pid, &processRow{9004242, 0, 0, 900, "make"})
			r := e.background(RewakeCommand, "--claude")
			r.wait(t, time.Minute)
			if r.code != code || strings.Contains(r.errs, "could not start") != (code == 2) {
				t.Errorf("%s: %d %q", when, r.code, r.errs)
			}
			e.ps.setRow(claude.pid, &processRow{9004242, 0, 0, 900, "claude"})
		}
		fails("first", 2)
		fails("again", 0)
		r := rewakes(t, e)
		kindCheckpoint(t, log, pane, "question", "which?")
		wokenWith(t, r, time.Minute)
		fails("after its own wait", 2)
		fails("again after it", 0)
		marked(t, e)
		mark := readListener(listener, e.fake.Own)
		mark.consumer = claude
		mark.write(listener)
		leftSilent(t, "it already waits", e.background(RewakeCommand, "--claude"))
		os.Remove(listener)
		fails("after one that was running", 2)
		fails("again after that", 0)
		os.Rename(dir, e.base+"/aside")
		leftSilent(t, "no lane", e.background(RewakeCommand, "--claude"))
		os.Rename(e.base+"/aside", dir)
		fails("the next lanes", 2)
	})
}

// A watch or wait that an earlier session left follows the lanes for nobody here: the failure is told.
func TestAnUnarmedRewakeDoesNotCountAnotherSessionsWaits(t *testing.T) {
	saved := psCommand
	t.Cleanup(func() { psCommand = saved })
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		claude := inClaude(t, e)
		sentWorking(t, e, "lane-a")
		e.statePath("lane-a", ".lane") // the engine's settings
		meta, _ := LaneMeta("lane-a")
		mine, _ := MineMarker(e.fake.Own)
		lock, _ := SubscribeLock(e.fake.Own)
		os.MkdirAll(filepath.Dir(lock), 0o755)
		_, release, err := claim(lock) // what the wait is refused for
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		for _, item := range []struct{ marker, command string }{{mine, stopWatch}, {meta + "/" + WaitPrefix + e.fake.Own + ".pid", "lane wait lane-a"},
			{meta + "/" + WatchPrefix + e.fake.Own + ".pid", "lane watch lane-a"}, {meta + "/watch", "lane watch lane-a"}, {meta + "/pid", "lane wait lane-a"}} {
			psCommand = func(pid int64) (string, bool) { return map[int64]string{9005300: item.command}[pid], true }
			writeJSONFile(t, item.marker, jsonvalue.NewObject("pid", 9005300, "lane", "", "panes", []any{e.fake.Own}))
			for _, below := range []bool{false, true} {
				e.ps.setRow(9005300, &processRow{map[bool]int64{false: 1, true: claude.pid}[below], 0, 0, 950, item.command})
				os.Remove(unarmedStamp(e.fake.Own))
				rewakeIn = strings.NewReader(stopNow)
				r := e.background(RewakeCommand, "--claude")
				r.wait(t, time.Minute)
				if r.code != map[bool]int{false: 2, true: 0}[below] || strings.Contains(r.errs, "could not start") == below {
					t.Errorf("%s (%s), run by this session %v: %d %q", item.command, item.marker, below, r.code, r.errs)
				}
			}
			os.Remove(item.marker)
		}
	})
}

// The same refusal names another pid at each run, and one that could not be remembered would be told at every turn's end.
func TestAnUnarmedRewakeIsToldByItsReasonAndOnlyWhenItIsKept(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		sentWorking(t, e, "lane-a")
		e.statePath("lane-a", ".lane") // the engine's settings
		LauncherBackend = e.name
		var out strings.Builder
		saved := rewakeOut
		t.Cleanup(func() { rewakeOut = saved })
		rewakeOut = func() io.Writer { return &out }
		says := func(want int, reason string) {
			t.Helper()
			out.Reset()
			if code := unarmed(e.fake.Own, &stopPayload{}, nil, liveProcess{}, reason); code != want || (out.Len() > 0) != (want == 2) {
				t.Errorf("%s: %d %q, want %d", reason, code, out.String(), want)
			}
		}
		says(2, "refused: pid 11 did not end")
		says(0, "refused: pid 4012 did not end")
		says(2, "refused: ps does not answer")
		stamp := unarmedStamp(e.fake.Own)
		os.Remove(stamp)
		os.MkdirAll(stamp+"/taken", 0o755)
		says(0, "refused: pid 11 did not end")
	})
}

// The fallback a report names covers its lanes while it runs: a hook beside it would tell the same events.
func TestARewakeLeavesTheLanesToItsSessionsMineWatch(t *testing.T) {
	saved := psCommand
	t.Cleanup(func() { psCommand = saved })
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		claude := inClaude(t, e)
		pane, _ := sentWorking(t, e, "lane-a")
		log := e.statePath("lane-a", ".checkpoints")
		listener, _ := ListenerMarker(e.fake.Own)
		marker, _ := MineMarker(e.fake.Own)
		watch := ""
		psCommand = func(pid int64) (string, bool) { return map[int64]string{9005300: watch}[pid], true }
		tasks := func(command, status string) string {
			return `{"stop_hook_active":false,"background_tasks":[{"command":"` + command + `","status":"` + status + `"}]}`
		}
		leaves := func(when string) {
			t.Helper()
			calls := len(e.fake.callList())
			leftSilent(t, when, e.background(RewakeCommand, "--claude"))
			if exists(listener) || len(e.fake.callList()) != calls {
				t.Errorf("%s: it armed", when)
			}
		}
		rewakeIn = strings.NewReader(tasks(stopWatch, "running"))
		leaves("a background watch with no marker yet")
		os.MkdirAll(filepath.Dir(marker), 0o755)
		writeJSONFile(t, marker, jsonvalue.NewObject("pid", 9005300, "lane", "", "mine", true, "panes", []any{e.fake.Own}))
		watch = stopWatch
		e.ps.setRow(9005301, &processRow{claude.pid, 0, 0, 950, "/bin/zsh -c " + stopWatch})
		e.ps.setRow(9005300, &processRow{9005301, 0, 0, 950, stopWatch})
		rewakeIn = strings.NewReader(stopNow)
		leaves("its watch")
		waits := func(when string, change func()) {
			t.Helper()
			change()
			r := rewakes(t, e)
			if !r.stillRunning(time.Minute) {
				t.Fatalf("%s: %d %q", when, r.code, r.errs)
			}
			kindCheckpoint(t, log, pane, "question", when)
			if lines := wokenWith(t, r, time.Minute); len(lines) != 1 || !strings.Contains(lines[0], when) {
				t.Errorf("%s: %q", when, lines)
			}
		}
		waits("a watch left by an earlier session", func() { e.ps.setRow(9005300, &processRow{1, 0, 0, 100, stopWatch}) })
		waits("its watch ended", func() {
			e.ps.setRow(9005300, nil)
			watch = ""
			rewakeIn = strings.NewReader(tasks(stopWatch, "completed"))
		})
		waits("a wait on one lane in the background", func() { rewakeIn = strings.NewReader(tasks("lane wait lane-z", "running")) })
	})
}

// Without the multiplexer's event stream it still waits, by polling: nothing to report.
func TestARewakeWithoutTheEventStreamWaitsByPolling(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		inClaude(t, e)
		_, result := sentWorking(t, e, "lane-a")
		e.fake.onEvents = func([]string) (provider.EventStream, error) { return nil, &eventsError{"no stream"} }
		r := rewakes(t, e)
		if !r.stillRunning(10 * time.Minute) {
			t.Fatalf("it ended: %d %q", r.code, r.errs)
		}
		os.WriteFile(result, []byte("done\nRESULT: done\n"), 0o644)
		if lines := wokenWith(t, r, 5*time.Minute); len(lines) != 1 || !strings.Contains(lines[0], " result id=") {
			t.Errorf("%q", lines)
		}
	})
}

type panicReader struct{}

func (panicReader) Read([]byte) (int, error) { panic("no stdin") }

// piCommand is Pi's command line as its shim starts it (installer, WriteNodeShim).
const piCommand = "/m/bin/node /m/installs/node_modules/@earendil-works/pi-coding-agent/dist/bundle/cli.js --model x"

func TestTheClaudeCodeOfAHookIsTheOneItsPaneRuns(t *testing.T) {
	rows := map[int64]processRow{10: {1, 0, 0, 100, "/x/loomux --as=lane-runner lane-a -- claude"}, 20: {10, 0, 0, 200, "claude --model m"},
		30: {20, 0, 0, 300, "/bin/sh -c '/x/loomux' --as=lane rewake --claude"}, 40: {30, 0, 0, 400, "lane"},
		50: {20, 0, 0, 500, "/bin/zsh -c claude -p x"}, 60: {50, 0, 0, 600, "/h/.local/share/claude/versions/2.1.358 -p x"}, 70: {60, 0, 0, 700, "lane"},
		80: {10, 0, 0, 800, "node /n/lib/node_modules/@anthropic-ai/claude-code/cli.js"}, 90: {80, 0, 0, 900, "lane"},
		100: {10, 0, 0, 900, "vim claude.md"}, 110: {100, 0, 0, 900, "lane"}, 120: {20, 0, 0, 900, "agy"}, 130: {120, 0, 0, 900, "lane"},
		140: {141, 0, 0, 900, "lane"}, 141: {140, 0, 0, 900, "sh -c 'a loop'"},
		150: {10, 0, 0, 900, "node --expose-gc /n/lib/node_modules/@anthropic-ai/claude-code/cli.js"}, 160: {150, 0, 0, 900, "lane"},
		170: {20, 0, 0, 900, piCommand}, 180: {170, 0, 0, 900, "bash -c lane"}, 190: {180, 0, 0, 900, "lane"}}
	want := map[int64]liveProcess{40: {20, 200}, 30: {20, 200}, 70: {60, 600}, 90: {80, 800}, 110: {}, 130: {}, 140: {}, 160: {150, 900}, 190: {}, 999: {}}
	// what a session runs that is no shell is not its hook, whatever runs below it
	for n, program := range []string{"tmux new -d", "tmux: server", "herdr server", "screen", "zellij", "sshd: u", "login -f u", "go test ./...", "make"} {
		pid := int64(1000 + 10*n)
		rows[pid], rows[pid+1], rows[pid+2] = processRow{20, 0, 0, 900, program}, processRow{pid, 0, 0, 900, "-zsh"}, processRow{pid + 1, 0, 0, 900, "lane"}
		want[pid+2] = liveProcess{}
	}
	for pid, want := range want {
		if got := claudeAbove(rows, pid); got != want {
			t.Errorf("%d: %+v, want %+v", pid, got, want)
		}
	}
	for ends, want := range map[[2]int64]bool{{20, 10}: false, {60, 10}: true, {60, 50}: false, {60, 20}: true, {20, 20}: false, {120, 10}: true,
		{190, 170}: true, {180, 180}: false} {
		if got := hosted(rows, ends[0], ends[1]); got != want {
			t.Errorf("%v hosted: %v", ends, got)
		}
	}
}
