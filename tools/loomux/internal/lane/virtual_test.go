package lane

// Engine tests on virtual time (#458): eachBackendVirtual runs an engine test's body per backend in a testing/synctest
// bubble, whose clock moves only once every goroutine of the bubble waits on another of its goroutines or on the clock
// (never while one is in a system call). On that clock a test's waits, the runs' timeouts and the engine's own timers
// cost no real time. A bubble also makes the interleavings deterministic: the races between a wait arming and a send
// arriving are left to the process-level tests. LANE_TEST_REALTIME=1 runs the same bodies as eachBackend does, on the
// real clock and this OS's native watchers (the differential run of each recorded mutation).
//
// An engine test that waits in real time on purpose says why with realTime (a native watcher or its latency, real
// file times compared with the clock, the state lock contended between goroutines) or osTest (an OS contract: a real
// child process, a script the engine runs); TestEveryEngineTestThatWaitsIsOnVirtualTimeOrSaysWhyNot enforces it.

import (
	"os"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// realTimeEnv set to 1 runs eachBackendVirtual's bodies on the real clock.
const realTimeEnv = "LANE_TEST_REALTIME"

// virtualRunStep is how far a virtual engine's clock moves before each command and each send's Begin, about what one
// takes in real time: on a clock that stands still while its goroutines work, two sends would otherwise share one
// instant, which their records' times never do.
const virtualRunStep = 10 * time.Millisecond

// eachBackendVirtual is eachBackend with each backend's engine and body in a synctest bubble (virtualize); with
// LANE_TEST_REALTIME=1, eachBackend.
func eachBackendVirtual(t *testing.T, body func(t *testing.T, e *engine)) {
	if os.Getenv(realTimeEnv) == "1" {
		eachBackend(t, body)
		return
	}
	eachBackendInBubble(t, body)
}

// eachBackendInBubble is eachBackendVirtual whatever LANE_TEST_REALTIME says: the tests of the bubble itself.
func eachBackendInBubble(t *testing.T, body func(t *testing.T, e *engine)) {
	inEngineLayer(t)
	beforeBubble()
	for _, name := range shared.BackendNames {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e := newEngine(t, name)
				e.virtualize(t)
				body(t, e)
			})
		})
	}
}

// beforeBubble sets up, once per process and outside any bubble, the process-wide state a run would otherwise first
// touch inside one: Main's SIGPIPE handler (the process's first signal.Notify starts the runtime's signal goroutine,
// which inside a bubble deadlocks it). The rest of lane's, shared's and provider's lazily made state is per run (a
// run's stop channel, a wake's or a bundle's sync.Once) or made at package init (the state lock's lockGate).
func beforeBubble() { handleBrokenPipes() }

// virtualize puts e on the bubble's clock: each command steps it (step), the fake's event streams wait on it
// (waitingStream), and the default file watcher is the stat poll standing in as native (a native watcher's poll(2) or
// kevent is a system call, during which the clock cannot move), counted, every one closed before the bubble ends.
func (e *engine) virtualize(t *testing.T) {
	e.virtual, e.fake.virtual = true, true
	e.watchers = &wakes{}
	before := laneFileWatcher
	laneFileWatcher = func(paths []string) fileWatcher { return e.counted(standIn{shared.NewFileWatcher(paths, true)}) }
	t.Cleanup(func() { // after the test's own cleanups (its runs ended): each wake's goroutine closes its watcher
		e.released()
		if !e.watchers.allClosed() {
			t.Errorf("file watchers opened %d, closed %d", e.watchers.opened.Load(), e.watchers.closed.Load())
		}
		laneFileWatcher = before
	})
}

// unblock registers release (run once) to free what e's runs may wait on, run before each background run of e is
// joined: a test that ends early (a FailNow) leaves no run blocked for ever, which in a bubble is a deadlock that hides
// its failure. On the real clock it is a cleanup of the test.
func (e *engine) unblock(release func()) {
	var once sync.Once
	release = func(release func()) func() { return func() { once.Do(release) } }(release)
	if !e.virtual {
		e.t.Cleanup(release)
		return
	}
	e.mu.Lock()
	e.unblocks = append(e.unblocks, release)
	e.mu.Unlock()
}

// released runs every unblock registered so far.
func (e *engine) released() {
	e.mu.Lock()
	unblocks := append([]func(){}, e.unblocks...)
	e.mu.Unlock()
	for _, release := range unblocks {
		release()
	}
}

// counted is watcher counted among e's own: virtualize joins every watcher opened on a virtual engine.
func (e *engine) counted(watcher fileWatcher) fileWatcher {
	e.watchers.opened.Add(1)
	return &countedWatcher{fileWatcher: watcher, closed: &e.watchers.closed}
}

// step moves a virtual engine's clock virtualRunStep on (no real time); nothing on the real clock.
func (e *engine) step() {
	if e.virtual {
		time.Sleep(virtualRunStep) // sleep virtual: a virtual engine's step, on the bubble's clock
	}
}

// waitingStream is the fake's event stream on a virtual engine: Next hands over a pending event, else waits for its
// waker or the timeout on the bubble's clock, where the fake's own answers at once (a follower would spin with the
// clock stopped). The fake's pending events are a test's, set before a run: none comes while Next waits. It takes them
// under the fake's lock (lockedStream), never while it waits.
type waitingStream struct{ *lockedStream }

func (s *waitingStream) Next(timeout float64) (*provider.Event, error) {
	if event, err := s.lockedStream.Next(0); event != nil || err != nil {
		return event, err
	}
	var woken <-chan struct{}
	if s.Waker != nil {
		woken = s.Waker.C()
	}
	timer := time.NewTimer(seconds(max(0, timeout)))
	defer timer.Stop()
	select {
	case <-woken:
	case <-timer.C:
	}
	return nil, nil
}

// realTime marks an engine test that waits on the real clock on purpose, for reason (a native watcher or its latency,
// real file times compared with the clock, the state lock contended between goroutines): the os layer's (inOSLayer).
func realTime(t *testing.T, reason string) {
	t.Helper()
	if reason == "" {
		t.Fatal("realTime needs its reason")
	}
	inOSLayer(t)
}

// osTest marks a test of an OS contract (a real child process, a script the engine runs, signals, sessions, locks
// between processes): it runs on the real clock, and in the os layer (inOSLayer).
func osTest(t *testing.T, reason string) {
	t.Helper()
	if reason == "" {
		t.Fatal("osTest needs its reason")
	}
	inOSLayer(t)
}

func TestAVirtualEngineRunsOnTheBubblesClockAndTheRealTimeSwitchTakesItOff(t *testing.T) {
	t.Setenv(realTimeEnv, "")
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		start := time.Now()
		e.run("status") // any command: it steps the clock
		if !e.virtual || start.Year() != 2000 || time.Since(start) < virtualRunStep {
			t.Errorf("virtual %v, from %v by %v", e.virtual, start, time.Since(start))
		}
	})
	t.Setenv(realTimeEnv, "1")
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		if e.virtual || e.fake.virtual || time.Now().Year() == 2000 {
			t.Errorf("%s=1: virtual %v at %v", realTimeEnv, e.virtual, time.Now())
		}
	})
}

func TestEachSendBeginOnAVirtualEngineIsAStepLaterThanTheOneBefore(t *testing.T) {
	eachBackendInBubble(t, func(t *testing.T, e *engine) {
		pane := e.lane("lane-a", "idle")
		var sent []float64
		for range 2 {
			e.assign("lane-a", "")
			record, _ := e.assignment(pane, "lane-a")
			at, _ := jsonvalue.Float(record.Value("sent"))
			sent = append(sent, at)
		}
		if !(sent[1]-sent[0] >= virtualRunStep.Seconds()*0.999) {
			t.Errorf("two sends' Begins at %v: one instant", sent)
		}
	})
}

func TestAVirtualEnginesEventStreamWaitsOnTheClockForAnEventOrItsWaker(t *testing.T) {
	eachBackendInBubble(t, func(t *testing.T, e *engine) {
		pane := e.lane("lane-a", "working")
		stream, err := e.fake.Events([]string{pane})
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		if event, err := stream.Next(5); event != nil || err != nil || time.Since(start) != 5*time.Second {
			t.Errorf("no event: %v %v after %v, want nil after 5s (the fake's own answers at once)", event, err,
				time.Since(start))
		}
		waker := provider.NewWaker()
		stream.WakeOn(waker)
		// sleep virtual: the waker set a second later, on the bubble's clock
		go func() { time.Sleep(time.Second); waker.Set() }()
		start = time.Now()
		if event, _ := stream.Next(60); event != nil || time.Since(start) != time.Second {
			t.Errorf("woken: %v after %v, want nil after 1s", event, time.Since(start))
		}
		e.fake.Pending = append(e.fake.Pending, &provider.Event{Kind: "changed", Panes: []string{pane}})
		start = time.Now()
		if event, _ := stream.Next(60); event == nil || time.Since(start) != 0 {
			t.Errorf("a pending event: %v after %v, want it at once", event, time.Since(start))
		}
	})
}

func TestAVirtualEngineFreesWhatItsRunsWaitOnBeforeJoiningThem(t *testing.T) {
	// the test ends while its run waits on a channel only an unblock closes, registered before the run started: the
	// join frees it first (a cleanup of the test would run after the join, LIFO: a deadlock of the bubble)
	eachBackendInBubble(t, func(t *testing.T, e *engine) {
		e.lane("lane-a", "working")
		e.assign("lane-a", "")
		e.fake.Streams = false // the wait polls the pane's state
		release := make(chan struct{})
		e.fake.onWaitState = func(_ string, _ []string, timeoutMS int) (string, string) {
			<-release
			// sleep virtual: the provider's wait, once freed, on the bubble's clock
			time.Sleep(time.Duration(timeoutMS) * time.Millisecond) // the provider's wait, once freed
			return "", "timeout"
		}
		e.unblock(func() { close(release) })
		r := e.background("wait", "lane-a", "--foreground", "--timeout-min", "0.05")
		synctest.Wait() // the run waits on release
		select {
		case <-r.done:
			t.Errorf("the run ended before it was freed: %d %s %s", r.code, r.out, r.errs)
		default:
		}
		var refused []string
		e.onRefuse = func(why string) { refused = append(refused, why) }
		code, _, _ := e.run("status")
		other := e.background("status")
		if len(refused) != 2 || code != -1 || other.code != -1 {
			t.Errorf("beside a background run: refused %q, run %d, background %d", refused, code, other.code)
		}
		// nor an engine helper that resets the context the run reads (#533's data race)
		refused = nil
		path := e.statePath("lane-a", ".checkpoints")
		record, _ := e.assignment(e.fake.NamedAgent("lane-a"), "lane-a")
		start := e.startRecord("lane-a")
		lanes := e.lanesDir()
		if len(refused) != 4 || path != "" || record != nil || start != nil || lanes != "" {
			t.Errorf("an engine helper beside a background run: refused %q, %q %v %v %q", refused, path, record, start,
				lanes)
		}
		e.onRefuse = nil
	})
}

func TestAVirtualEngineJoinsTheWatchersOfATestsOwnOpenBeforeTheBubbleEnds(t *testing.T) {
	// a test with its own watcher that ends without joining it (an early failure): the wake's goroutine, in that
	// watcher's Next, ends before the bubble does (else the bubble panics: its goroutines outlive its root)
	eachBackendInBubble(t, func(t *testing.T, e *engine) {
		w := fileWakes(t, e, 60, 60, func([]string) fileWatcher {
			return &firedWatcher{fire: make(chan struct{}), handled: make(chan struct{}, 1)}
		})
		e.lane("lane-a", "working")
		e.assign("lane-a", "")
		e.background("wait", "lane-a", "--foreground", "--timeout-min", "0.02")
		w.stream(t, 0).quiet(t, 0)
		if opened := e.watchers.opened.Load(); opened != w.opened.Load() || opened == 0 {
			t.Errorf("the engine counts %d watchers, the test %d", opened, w.opened.Load())
		}
	})
}
