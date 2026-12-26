package lane

// #549: `lane watch --mine` finds the lanes started, forwarded or closed while it runs on a file event (the state
// directory and each lane directory's start record and pointer), not by a stat of every lane's records each second: a
// lane appears and is joined at once, and while its watcher reports nothing it looks only at its backstop
// (MINE_BACKSTOP_S), here and over machines (its machines' watches started again). On the Rex and Herdr fakes in
// process, on virtual time: the stat poll standing in as the native watcher (it reports what changed), a native
// watcher that reports nothing (silentWatcher: no look but the backstop's), or none (pollOnly: a look every watch tick,
// here and over machines alike). Over machines, every lane gone before its first look ends it at that look.

import (
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// silentWatcher is a native watcher that never reports a change: what its follower sees, it sees by looking.
type silentWatcher struct{}

func (silentWatcher) Mode() string { return "inotify" }
func (silentWatcher) Close()       {}
func (silentWatcher) Next(timeout float64) shared.WatchResult {
	<-time.After(seconds(timeout))
	return shared.WatchTimeout
}

func silent([]string) fileWatcher { return silentWatcher{} }

// pollOnly is the stat poll as this OS's only watcher: a follow opens no file wake on it (openFileWake), so it looks
// by its ticks alone.
type pollOnly struct{ silentWatcher }

func (pollOnly) Mode() string { return "poll" }

func polled([]string) fileWatcher { return pollOnly{} }

// mineBackstop is the --mine watches' backstop in these tests.
const mineBackstop = 20.0

// streamCount is how many event streams w opened so far: the next one opened is w.stream(t, streamCount).
func (w *wakes) streamCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.streams)
}

// armedWith is whether lane's log says a watch armed on exactly lanes.
func armedWith(log string, lanes ...string) bool {
	return strings.Contains(fileText(log), "watch armed lanes="+strings.Join(lanes, ",")+" ")
}

func TestAMineWatchJoinsALaneOnTheFileEventOfItsDirectoryOrItsStartRecord(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		w := fileWakes(t, e, 60, 60, nil)
		setConstants(t, map[string]any{"mux_lane.config.MINE_BACKSTOP_S": mineBackstop})
		sentWorking(t, e, "lane-a")
		e.lane("lane-b", "idle") // started, never sent to: it owes nothing
		e.lane("lane-c", "idle")
		logA, logB, logC := e.statePath("lane-a", ".log"), e.statePath("lane-b", ".log"), e.statePath("lane-c", ".log")
		startC, dirB := e.statePath("lane-c", ".lane"), LaneDir("lane-b")
		ready := readBytes(t, startC)
		e.updateStart("lane-c", func(data *jsonvalue.Object) { data.Set("starting", true) })
		aside := e.base + "/aside-b"
		if err := os.Rename(dirB, aside); err != nil {
			t.Fatal(err)
		}
		opened := w.streamCount()
		r := e.background("watch", "--mine", "--foreground", "--timeout-min", "0.4")
		if !waitUntil(5*time.Second, func() bool { return armedWith(logA, "lane-a") }) {
			r.wait(t, 40*time.Second)
			t.Fatalf("the watch never armed: %d %s %s", r.code, r.out, r.errs)
		}
		w.stream(t, opened).quiet(t, 0) // it looked once and waits on its stream and file wake
		// lane-b's directory made in the state directory: joined on that event, long before the backstop
		if err := os.Rename(aside, dirB); err != nil {
			t.Fatal(err)
		}
		made := time.Now()
		if !waitUntil(3*time.Second, func() bool { return armedWith(logB, "lane-a", "lane-b") }) {
			t.Fatalf("lane-b not joined %v after its directory was made: %s", time.Since(made), fileText(logB))
		}
		// lane-c's start done (its record no longer `starting`): its directory is old, its record's event joins it
		swapFile(t, startC, ready)
		done := time.Now()
		if !waitUntil(3*time.Second, func() bool { return armedWith(logC, "lane-a", "lane-b", "lane-c") }) {
			t.Fatalf("lane-c not joined %v after its start was done: %s", time.Since(done), fileText(logC))
		}
		r.wait(t, 40*time.Second)
		if r.code != 0 || !strings.Contains(r.out, "no event from lane-a, lane-b, lane-c") {
			t.Errorf("%d %s %s", r.code, r.out, r.errs)
		}
	})
}

func TestAMineWatchLooksForLanesOnlyOnAFileEventOrAtItsBackstop(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		w := fileWakes(t, e, 60, 60, silent)
		setConstants(t, map[string]any{"mux_lane.config.MINE_BACKSTOP_S": mineBackstop})
		sentWorking(t, e, "lane-a")
		e.lane("lane-b", "idle")
		logA, logB, dirB := e.statePath("lane-a", ".log"), e.statePath("lane-b", ".log"), LaneDir("lane-b")
		aside := e.base + "/aside-b"
		if err := os.Rename(dirB, aside); err != nil {
			t.Fatal(err)
		}
		opened := w.streamCount()
		r := e.background("watch", "--mine", "--foreground", "--timeout-min", "0.75")
		if !waitUntil(5*time.Second, func() bool { return armedWith(logA, "lane-a") }) {
			r.wait(t, 60*time.Second)
			t.Fatalf("the watch never armed: %d %s %s", r.code, r.out, r.errs)
		}
		w.stream(t, opened).quiet(t, 0) // its first look is done: what it sees next, it sees on an event or its backstop
		armed := time.Now()
		if err := os.Rename(aside, dirB); err != nil { // a lane started that no file event reports
			t.Fatal(err)
		}
		// no look while the watcher reports nothing: no stat of the lanes' records every second
		if waitUntil(5*time.Second, func() bool { return armedWith(logB, "lane-a", "lane-b") }) {
			t.Fatalf("lane-b joined %v after the watch armed, with no file event: the watch polls", time.Since(armed))
		}
		if !waitUntil(30*time.Second, func() bool { return armedWith(logB, "lane-a", "lane-b") }) {
			t.Fatalf("lane-b never joined at the backstop: %s", fileText(logB))
		}
		joined := time.Since(armed)
		if joined < seconds(mineBackstop-1) || joined > seconds(mineBackstop+3) {
			t.Errorf("lane-b joined %v after the watch armed, its backstop %v s", joined, mineBackstop)
		}
		r.wait(t, 60*time.Second)
		if r.code != 0 || !strings.Contains(r.out, "no event from lane-a, lane-b") {
			t.Errorf("%d %s %s", r.code, r.out, r.errs)
		}
	})
}

// machineCall is one machine's watch a --mine watch over machines started: when, and on which lanes.
type machineCall struct {
	at    time.Time
	lanes []string
}

// overMachinesJoins runs a --mine watch over machines (a lane here, far-b on box2) whose watcher open makes, adds far-c
// on box2 (its pointer here) once the watch runs, and returns how long until box2's watch was started again on both
// (0: never, within the watch's 30 s).
func overMachinesJoins(t *testing.T, e *engine, open func([]string) fileWatcher, tick float64) time.Duration {
	t.Helper()
	fileWakes(t, e, 60, tick, open)
	setConstants(t, map[string]any{"mux_lane.config.MINE_BACKSTOP_S": mineBackstop})
	e.lane("here-a", "idle")
	e.assign("here-a", "")
	farLane(t, e, "far-b")
	pointerC := e.statePath("far-c", pointerKind)
	mine, _ := MineMarker(e.fake.Own)
	release := make(chan struct{})
	var once sync.Once
	free := func() { once.Do(func() { close(release) }) }
	e.unblock(free)
	var mu sync.Mutex
	var calls []machineCall
	var added time.Time
	mineFanOut(t, e, func(local bool, _ int, lanes []string) (*Answer, error) {
		if !local {
			mu.Lock()
			calls = append(calls, machineCall{time.Now(), slices.Clone(lanes)})
			mu.Unlock()
		}
		<-release // each machine's watch runs until the test ends
		return &Answer{Code: -15}, nil
	}, func() {
		defer free()
		if !waitUntil(10*time.Second, func() bool {
			mu.Lock()
			defer mu.Unlock()
			return exists(mine) && len(calls) == 1
		}) {
			t.Error("the watch never started box2's watch")
			return
		}
		os.MkdirAll(LaneDir("far-c"), 0o755)
		os.MkdirAll(LaneDir("far-c")+"/"+shared.LaneMeta, 0o755)
		writeJSONFile(t, pointerC, jsonvalue.NewObject("machine", "box2", "backend", "herdr", "target", "box2",
			"pane_id", "w2:p3", "coordinator", e.fake.Own))
		added = time.Now()
		waitUntil(28*time.Second, func() bool {
			mu.Lock()
			defer mu.Unlock()
			return len(calls) > 1
		})
	})
	mu.Lock()
	defer mu.Unlock()
	for _, call := range calls[min(1, len(calls)):] {
		if strings.Join(call.lanes, ",") == "far-b,far-c" {
			return call.at.Sub(added)
		}
		t.Errorf("box2's watch started again on %v", call.lanes)
	}
	return 0
}

func TestAMineWatchOverMachinesStartsAMachinesWatchAgainOnTheFileEventOfANewPointer(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		if after := overMachinesJoins(t, e, nil, 60); after <= 0 || after > 3*time.Second {
			t.Errorf("box2's watch started again on far-c %v after its pointer was written (0: never)", after)
		}
	})
}

func TestAMineWatchOverMachinesLooksForLanesOnlyOnAFileEventOrAtItsBackstop(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		// the backstop's first look comes mineBackstop after the watch's start, far-c a moment after it
		if after := overMachinesJoins(t, e, silent, 60); after < 5*time.Second || after > seconds(mineBackstop+1) {
			t.Errorf("box2's watch started again on far-c %v after its pointer was written, with no file event "+
				"(0: never; before 5 s: the watch polls; its backstop %v s)", after, mineBackstop)
		}
	})
}

// mineTick is the watch tick of the tests with no native file watch: below mineBackstop, above WatchPollS (5 s).
const mineTick = 8.0

func TestAMineWatchWithNoNativeFileWatchLooksForLanesAtTheWatchTickHereAndOverMachines(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		w := fileWakes(t, e, 60, mineTick, polled)
		setConstants(t, map[string]any{"mux_lane.config.MINE_BACKSTOP_S": mineBackstop})
		sentWorking(t, e, "lane-a")
		e.lane("lane-b", "idle")
		logA, logB, dirB := e.statePath("lane-a", ".log"), e.statePath("lane-b", ".log"), LaneDir("lane-b")
		aside := e.base + "/aside-b"
		if err := os.Rename(dirB, aside); err != nil {
			t.Fatal(err)
		}
		opened := w.streamCount()
		r := e.background("watch", "--mine", "--foreground", "--timeout-min", "0.3")
		if !waitUntil(5*time.Second, func() bool { return armedWith(logA, "lane-a") }) {
			r.wait(t, 40*time.Second)
			t.Fatalf("the watch never armed: %d %s %s", r.code, r.out, r.errs)
		}
		w.stream(t, opened).quiet(t, 0)
		armed := time.Now()
		if err := os.Rename(aside, dirB); err != nil {
			t.Fatal(err)
		}
		if !waitUntil(15*time.Second, func() bool { return armedWith(logB, "lane-a", "lane-b") }) {
			t.Fatalf("lane-b never joined: %s", fileText(logB))
		}
		if joined := time.Since(armed); joined < seconds(mineTick-1) || joined > seconds(mineTick+1) {
			t.Errorf("here: lane-b joined %v after the watch armed with no file watch, its tick %v s", joined, mineTick)
		}
		r.wait(t, 40*time.Second)
	})
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		if after := overMachinesJoins(t, e, polled, mineTick); after < seconds(mineTick-1.5) ||
			after > seconds(mineTick+1) {
			t.Errorf("over machines: box2's watch started again on far-c %v after its pointer was written with no "+
				"file watch (0: never), its tick %v s", after, mineTick)
		}
	})
}

func TestAMineWatchOverMachinesWithEveryLaneGoneEndsAtItsFirstLook(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		setConstants(t, map[string]any{"mux_lane.config.MINE_BACKSTOP_S": mineBackstop})
		e.lane("here-a", "idle") // the state as this process reads it (its settings), then no lane directory left
		os.RemoveAll(LaneDir("here-a"))
		release := make(chan struct{})
		var once sync.Once
		e.unblock(func() { once.Do(func() { close(release) }) })
		savedCall, savedLeft := fanOutCall, LeftWorking
		t.Cleanup(func() { fanOutCall, LeftWorking = savedCall, savedLeft })
		fanOutCall = func(Target, *Command, CallOptions) (*Answer, error) {
			<-release // a machine's watch started on a lane already gone: it runs until the test ends
			return &Answer{Code: -15}, nil
		}
		// far-b, the caller's lane on box2 as the watch was armed: its pointer and directory gone since (closed)
		began := time.Now()
		message, code, _ := fanOutMine([]string{"far-b"}, began.Add(12*time.Second), 0.2, []string{e.fake.Own},
			func([]string) {})
		if took := time.Since(began); code != 0 || !strings.Contains(message, "none of your lanes is open any more "+
			"(far-b: closed: dropped)") || took > time.Second {
			t.Errorf("after %v: %d %s", took, code, message)
		}
	})
}
