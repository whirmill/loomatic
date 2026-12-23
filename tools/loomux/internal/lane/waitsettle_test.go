package lane

// #444 PR 1, after its review: a wait or watch settling (delivering an outcome of the send before) is never replaced,
// the newer one takes its marker over and it ends as replaced only if it stops settling; a wait or watch released
// while a send --no-wait checks it is no wait of its; a fan-out watch is settling from its first group's outcome, its
// local child marks its markers too; a send's resume guard between Begin and Submit holds through the send before's
// turn, a reloaded wait follows its record through it, and a guard that lifts or ends lets the real outcome through;
// a watch's tracker keeps the send it judged; a stale marker's settling mark goes with it.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
)

// groupSleeper is a live process in a group of its own whose command line ends with argv (a wait or watch as ps shows
// it): a replacement's SIGTERM to its group never reaches the test. Killed with the test.
func groupSleeper(t *testing.T, argv ...string) *exec.Cmd {
	t.Helper()
	sleeper := exec.Command("sh", append([]string{"-c", "sleep 60; :"}, argv...)...)
	sleeper.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { sleeper.Wait(); close(exited) }()
	t.Cleanup(func() { syscall.Kill(-sleeper.Process.Pid, syscall.SIGKILL); <-exited })
	return sleeper
}

// exitedWithin is whether the sleeper exited within d.
func exitedWithin(sleeper *exec.Cmd, d time.Duration) bool {
	return waitUntil(d, func() bool { return pidExited(sleeper.Process.Pid) })
}

func TestANewWaitOrWatchLeavesASettlingOneToDeliverAndTakesItsMarkerOver(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		e.lane("lane-a", "idle")
		result := e.assign("lane-a", "")
		meta, _ := LaneMeta("lane-a")
		own := e.fake.Own
		wait, _ := WaitMarker(meta, own)
		watch, _ := WatchMarker(meta, own)
		for _, c := range []struct {
			name, marker string
			argv         []string
			fields       []any
		}{
			{"wait", wait, []string{"lane", "wait", "lane-a", "--foreground"}, nil},
			{"watch", watch, []string{"lane", "watch", "lane-a", "--foreground"}, []any{"lanes", []any{"lane-a"}, "by", own}},
		} {
			current := sendKeyAt(c.marker, "lane-a")
			for _, settling := range []string{"on a send the lane was sent to since", "on the record's send", ""} {
				sleeper := groupSleeper(t, c.argv...)
				pid := sleeper.Process.Pid
				writeJSONFile(t, c.marker, jsonvalue.NewObject(append([]any{"pid", pid, "lane", "lane-a"}, c.fields...)...))
				owed := settling == "on a send the lane was sent to since"
				if settling != "" {
					key := current
					if owed {
						key = SendKey(jsonvalue.NewObject("send_id", "the send before", "sent", 1.0))
					}
					writeJSONFile(t, SettlingMarker(c.marker), jsonvalue.NewObject("pid", pid, "keys",
						jsonvalue.NewObject("lane-a", key)))
				}
				os.WriteFile(result, []byte(fmt.Sprintf("%s %s\nRESULT: done\n", c.name, settling)), 0o644)
				code, out, errs := e.run(c.name, "lane-a", "--foreground", "--timeout-min", "0.02")
				if code != 0 || !strings.Contains(out, "RESULT: done") {
					t.Fatalf("%s (settling %q): %d %s %s", c.name, settling, code, out, errs)
				}
				replaced := jsonvalue.ReadObject(ReplacedMarker(c.marker))
				told, _ := jsonvalue.Int(replaced.Value("pid"))
				if owed && (exitedWithin(sleeper, 500*time.Millisecond) || told != int64(pid)) {
					t.Errorf("the %s settling %s: stopped %v, told %v", c.name, settling, !processAlive(pid), replaced)
				}
				if !owed && !exitedWithin(sleeper, 5*time.Second) {
					t.Errorf("the %s settling %q still runs: the newer one delivers the same outcome", c.name, settling)
				}
				os.Remove(ReplacedMarker(c.marker))
				os.Remove(SettlingMarker(c.marker))
			}
		}
	})
}

func TestHerdrAWaitArmedWhileTheFirstSettlesLeavesItToDeliverTheSendBefore(t *testing.T) {
	f := newHerdrCLIFixture(t)
	result := f.newTask("lane-v", "x")
	os.WriteFile(result, []byte("first pass\nRESULT: done\n"), 0o644)
	hold := f.base + "/settle-hold"
	first := f.spawn([]string{"wait", "lane-v", "--foreground", "--timeout-min", "1"}, "FAKE_HOLD="+hold)
	if !waitUntil(15*time.Second, func() bool {
		return strings.Contains(strings.Join(f.lines(), "\n"), "herdr agent wait lane-v --until idle")
	}) {
		t.Fatalf("the wait never settled: %q", f.lines())
	}
	if sent := f.lane([]string{"send", "lane-v", "and the docs", "--no-wait"}); sent.code != 0 ||
		!strings.Contains(sent.stdout, "No wait covers it") {
		t.Fatal(sent)
	}
	second := f.spawn([]string{"wait", "lane-v", "--foreground", "--timeout-min", "1"}) // as the send says: arm one
	markers := f.waitPids()
	if len(markers) != 1 {
		t.Fatalf("wait markers %v", markers)
	}
	marker := markers[0]
	if !waitUntil(15*time.Second, func() bool {
		pid, _ := jsonvalue.Int(jsonvalue.ReadObject(marker).Value("pid"))
		return pid == int64(second.command.Process.Pid)
	}) {
		t.Fatalf("the second wait never armed: %v\n%s", jsonvalue.ReadObject(marker), fileText(f.state+"/lane/lane-v/.meta/log"))
	}
	time.Sleep(500 * time.Millisecond)
	if !first.running() {
		t.Fatalf("the settling wait was stopped: %s", first.wait(t, time.Second))
	}
	os.WriteFile(hold, nil, 0o644)
	done := first.wait(t, 15*time.Second)
	if done.code != 0 || !strings.Contains(done.stdout, result+" ends with 'RESULT: done'") {
		t.Errorf("the first wait: %s", done)
	}
	time.Sleep(500 * time.Millisecond)
	if !second.running() {
		t.Errorf("the second wait ended: %s", second.wait(t, time.Second))
	}
	if pid, _ := jsonvalue.Int(jsonvalue.ReadObject(marker).Value("pid")); pid != int64(second.command.Process.Pid) {
		t.Errorf("marker %v", jsonvalue.ReadObject(marker))
	}
	if exists(strings.TrimSuffix(marker, ".pid") + ".replaced") {
		t.Error("the delivered wait left its replaced marker")
	}
}

func TestAWaitOrWatchThatStopsSettlingEndsAsTheReplacementItDeferred(t *testing.T) {
	dir := t.TempDir()
	saved := ReplacedMarkers
	t.Cleanup(func() { ReplacedMarkers = saved; stopMu.Lock(); Stopping, Delivering = false, false; stopMu.Unlock() })
	var got []os.Signal
	var mu sync.Mutex
	restore := installStop(func(sig os.Signal) { mu.Lock(); got = append(got, sig); mu.Unlock() })
	defer restore()
	marker := dir + "/wait-x.replaced"
	ReplacedMarkers = []string{dir + "/other.replaced", marker}
	for _, c := range []struct {
		name       string
		pid        int
		delivering bool
		want       int
	}{{"another process named", os.Getpid() + 1, false, 0}, {"delivering", os.Getpid(), true, 0},
		{"named, settled no more", os.Getpid(), false, 1}} {
		writeJSONFile(t, marker, jsonvalue.NewObject("pid", c.pid, "by", "lane wait"))
		stopMu.Lock()
		Stopping, Delivering = false, c.delivering
		stopMu.Unlock()
		mu.Lock()
		got = nil
		mu.Unlock()
		stopIfReplaced()
		if len(got) != c.want || (c.want == 1 && got[0] != syscall.SIGTERM) {
			t.Errorf("%s: handler ran %v", c.name, got)
		}
	}
	dropReplaced()
	if exists(marker) {
		t.Error("a delivered wait's replaced marker stays")
	}
}

func TestARunningWaitOrWatchReleasedWhilePsRunsIsNoneAndAReplacedOneIsTheNewer(t *testing.T) {
	dir := t.TempDir()
	saved := psCommand
	t.Cleanup(func() { psCommand = saved })
	for _, kind := range []string{"wait", "watch"} {
		path := dir + "/" + kind + "-x.pid"
		record := func(pid int) *jsonvalue.Object {
			return jsonvalue.NewObject("pid", pid, "lane", "lane-a", "lanes", []any{"lane-a"}, "by", "x")
		}
		running := func() (int64, bool, bool) {
			if kind == "wait" {
				if found := RunningWait(path, "lane-a"); found != nil {
					return found.PID, found.Settling, true
				}
				return 0, false, false
			}
			if found := RunningWatch(path, "lane-a"); found != nil {
				return found.PID, found.Settling, true
			}
			return 0, false, false
		}
		command := "lane " + kind + " lane-a --foreground"
		writeJSONFile(t, path, record(4242))
		writeJSONFile(t, SettlingMarker(path), jsonvalue.NewObject("pid", 4242))
		psCommand = func(int64) (string, bool) { // the wait delivers its outcome and releases its markers meanwhile
			os.Remove(path)
			os.Remove(SettlingMarker(path))
			return command, true
		}
		if pid, settling, ok := running(); ok {
			t.Errorf("%s released under the check: pid %d settling %v", kind, pid, settling)
		}
		writeJSONFile(t, path, record(4242))
		psCommand = func(pid int64) (string, bool) { // a newer one replaces it meanwhile
			if pid == 4242 {
				writeJSONFile(t, path, record(4343))
			}
			return command, true
		}
		if pid, settling, ok := running(); !ok || pid != 4343 || settling {
			t.Errorf("%s replaced under the check: pid %d settling %v found %v", kind, pid, settling, ok)
		}
		writeJSONFile(t, SettlingMarker(path), jsonvalue.NewObject("pid", 4343))
		psCommand = func(int64) (string, bool) { return command, true }
		if pid, settling, ok := running(); !ok || pid != 4343 || !settling {
			t.Errorf("%s settling: pid %d settling %v found %v", kind, pid, settling, ok)
		}
		os.Remove(SettlingMarker(path))
	}
}

func TestAWaitOrWatchReleasesItsPidMarkerBeforeItsSettlingMark(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		e.lane("lane-a", "idle")
		result := e.assign("lane-a", "")
		saved := removeMarker
		t.Cleanup(func() { removeMarker = saved })
		var mu sync.Mutex
		var order []string
		removeMarker = func(path string) error {
			if base := filepath.Base(path); strings.HasSuffix(base, ".pid") || strings.HasSuffix(base, ".settling") {
				mu.Lock()
				order = append(order, strings.SplitN(base, "-", 2)[0]+filepath.Ext(base))
				mu.Unlock()
			}
			return os.Remove(path)
		}
		for _, kind := range []string{"wait", "watch"} {
			os.WriteFile(result, []byte(kind+"\nRESULT: done\n"), 0o644)
			order = nil
			if code, out, errs := e.run(kind, "lane-a", "--foreground", "--timeout-min", "0.02"); code != 0 ||
				!strings.Contains(out, "RESULT: done") {
				t.Fatalf("%s: %d %s %s", kind, code, out, errs)
			}
			if want := kind + ".pid|" + kind + ".settling"; strings.Join(order, "|") != want {
				t.Errorf("%s released %v, not %s", kind, order, want)
			}
		}
	})
}

func TestAStaleWaitOrWatchMarkerGoesWithItsSettlingMark(t *testing.T) {
	dir := t.TempDir()
	dead := exec.Command("true")
	if err := dead.Run(); err != nil {
		t.Fatal(err)
	}
	pid := dead.Process.Pid
	for _, kind := range []string{"wait", "watch"} {
		path := dir + "/" + kind + "-x.pid"
		writeJSONFile(t, path, jsonvalue.NewObject("pid", pid, "lane", "lane-a"))
		writeJSONFile(t, SettlingMarker(path), jsonvalue.NewObject("pid", pid))
		other := dir + "/" + kind + "-y.pid" // a settling mark of another process stays
		writeJSONFile(t, other, jsonvalue.NewObject("pid", pid, "lane", "lane-a"))
		writeJSONFile(t, SettlingMarker(other), jsonvalue.NewObject("pid", pid+1))
		if kind == "wait" {
			RunningWait(path, "lane-a")
			RunningWait(other, "lane-a")
		} else {
			RunningWatch(path, "lane-a")
			RunningWatch(other, "lane-a")
		}
		if exists(path) || exists(SettlingMarker(path)) || exists(other) || !exists(SettlingMarker(other)) {
			t.Errorf("%s: marker %v settling %v; other's %v %v", kind, exists(path), exists(SettlingMarker(path)),
				exists(other), exists(SettlingMarker(other)))
		}
	}
}

func TestAFanOutWatchIsSettlingFromItsFirstGroupsOutcome(t *testing.T) {
	remote := jsonvalue.NewObject("machine", "box2", "backend", "herdr", "target", "box2")
	savedPointer, savedCall, savedSettling := fanOutPointer, fanOutCall, watchSettling
	t.Cleanup(func() { fanOutPointer, fanOutCall, watchSettling = savedPointer, savedCall, savedSettling })
	fanOutPointer = func(lane string) *jsonvalue.Object {
		if strings.HasPrefix(lane, "far") {
			return remote
		}
		return nil
	}
	marked := make(chan bool, 4)
	watchSettling = func(on bool) { marked <- on }
	settledFirst := false
	fanOutCall = func(target Target, command *Command, _ CallOptions) (*Answer, error) {
		if target.Local {
			return &Answer{Code: 0, Stdout: "lane watch: here-a: RESULT: done\n", Trailer: jsonvalue.NewObject()}, nil
		}
		select { // box2's group stops slowly: the watch delivers here-a's outcome all along
		case on := <-marked:
			settledFirst = on
		case <-time.After(3 * time.Second):
		}
		return &Answer{Code: 0, Trailer: jsonvalue.NewObject()}, nil
	}
	message, _, _ := FanOutWatch([]string{"here-a", "far-b"}, 1.0)
	if !settledFirst || !strings.Contains(message, "here-a: RESULT: done") {
		t.Errorf("settling before the other group stopped: %v; %s", settledFirst, message)
	}
}

func TestAFanOutsLocalChildMarksItsParentsWatchMarkersSettling(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		e.lane("lane-a", "idle")
		result := e.assign("lane-a", "")
		os.WriteFile(result, []byte("done\nRESULT: done\n"), 0o644)
		meta, _ := LaneMeta("lane-a")
		own := e.fake.Own
		parentMarker, _ := WatchMarker(meta, own)
		parent := groupSleeper(t, "lane", "watch", "lane-a", "here-x", "--foreground")
		savedAny, savedAfter, savedParent := anyForwarded, afterWatch, parentPid
		t.Cleanup(func() {
			anyForwarded, afterWatch, parentPid = savedAny, savedAfter, savedParent
			Forwarded, Overlay, ForwardResult = nil, "", nil
		})
		parentPid = func() int { return parent.Process.Pid }
		var seen *jsonvalue.Object
		anyForwarded = func([]string) bool { // the watch runs as its parent's local child from here on
			writeJSONFile(t, parentMarker, jsonvalue.NewObject("pid", parent.Process.Pid, "lane", "lane-a", "lanes",
				[]any{"lane-a", "here-x"}, "by", own))
			Forwarded, Overlay, ForwardResult = &Envelope{Local: true}, t.TempDir(), jsonvalue.NewObject()
			return false
		}
		afterWatch = func() { seen = jsonvalue.ReadObject(SettlingMarker(parentMarker)) } // before it releases
		code, out, errs := e.run("watch", "lane-a", "--foreground", "--timeout-min", "0.02")
		if code != 0 || !strings.Contains(out, "RESULT: done") {
			t.Fatal(code, out, errs)
		}
		if pid, _ := jsonvalue.Int(seen.Value("pid")); pid != int64(parent.Process.Pid) {
			t.Errorf("the parent's marker while the child settled: %v", seen)
		}
		if info := RunningWatch(parentMarker, "lane-a"); info == nil || !info.Settling {
			t.Errorf("a send --no-wait reads the parent watch %+v", info)
		}
	})
}

func TestALocalChildClearsOnlyTheParentsSettlingMarkItMade(t *testing.T) {
	path := t.TempDir() + "/watch-x.pid"
	parent := int64(os.Getpid() + 1)
	markSettlingFor(path, parent, true)
	if record := jsonvalue.ReadObject(SettlingMarker(path)); !settlingPid(path, parent) || record.Value("by") == nil {
		t.Fatal(record)
	}
	markSettlingFor(path, parent, false)
	if exists(SettlingMarker(path)) {
		t.Error("its own mark stays")
	}
	writeJSONFile(t, SettlingMarker(path), jsonvalue.NewObject("pid", parent)) // the parent's own
	markSettlingFor(path, parent, true)
	markSettlingFor(path, parent, false)
	if !settlingPid(path, parent) {
		t.Error("the parent's own mark went")
	}
}

func TestAWatchTrackerKeepsTheSendItJudges(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		_, record, _, next := settledAndAside(t, e)
		saved := watchView
		t.Cleanup(func() { watchView = saved })
		watchView = func(lane, who string, start *jsonvalue.Object, look bool) *View {
			swapFile(t, record, withSubmitted(t, next, nil)) // a send --no-wait between the watch's two reads
			return saved(lane, who, start, look)
		}
		w := NewWatch([]string{"lane-a"}, 0.1, e.fake.Own)
		if _, err := w.tracker("lane-a"); err != nil {
			t.Fatal(err)
		}
		if w.keys["lane-a"] != SendKey(w.views["lane-a"].Record) || w.keys["lane-a"] != w.key("lane-a") {
			t.Errorf("key %s, judged %s", w.keys["lane-a"], SendKey(w.views["lane-a"].Record))
		}
	})
}

func TestAResumeGuardLiftsOnWorkingUnlessFirmAndEndsAtItsTime(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		name      string
		submitted any
		firm      bool
	}{{"between Begin and Submit", nil, true}, {"unconfirmed", "unconfirmed", false}} {
		marker := jsonvalue.NewObject("assigned", true, "time", float64(now.UnixNano())/1e9, "submitted", c.submitted)
		tracker := &Tracker{Lane: "lane-a", Marker: marker, Owed: true, Fresh: true, Reported: map[string]bool{}}
		tracker.HoldSend(marker, now)
		if tracker.Hold == nil || tracker.HoldFirm != c.firm {
			t.Fatalf("%s: hold %v firm %v", c.name, tracker.Hold, tracker.HoldFirm)
		}
		until := *tracker.Hold
		tracker.See("working", "", "", &now, "", nil) // the send before's turn, or this one's prompt
		if (tracker.Hold != nil) != c.firm {
			t.Errorf("%s: working lifted the guard %v", c.name, tracker.Hold == nil)
		}
		tracker.See("idle", "", "", &now, "", nil)
		if tracker.Hold != nil {
			if verdict := tracker.Judge(&now); verdict.Ends {
				t.Errorf("%s: held, yet %v", c.name, verdict)
			}
			if due := tracker.Due(); due == nil || due.After(until) {
				t.Errorf("%s: due %v, the guard ends %v", c.name, due, until)
			}
			later := until.Add(time.Millisecond)
			if verdict := tracker.Judge(&later); !verdict.Ends || verdict.Kind != OutcomeSettled {
				t.Errorf("%s: the guard ended, yet %v", c.name, verdict)
			}
		} else if verdict := tracker.Judge(&now); !verdict.Ends || verdict.Kind != OutcomeSettled {
			t.Errorf("%s: the guard lifted, yet %v", c.name, verdict)
		}
	}
}

// pushStream is a silent stream (quietStream) that also yields the events a test pushes: each one's change is made
// on the follower's goroutine, as it reads it (the fake's panes are not shared across goroutines).
type pushStream struct {
	*quietStream
	events chan func() *provider.Event
}

func (s *pushStream) Next(timeout float64) (*provider.Event, error) {
	select {
	case event := <-s.events:
		return event(), nil
	default:
	}
	s.mu.Lock()
	waker := s.waker
	s.mu.Unlock()
	var woken <-chan struct{}
	if waker != nil {
		woken = waker.C()
	}
	select {
	case <-woken:
		return nil, nil
	default:
	}
	s.mu.Lock()
	s.blocks++
	s.mu.Unlock()
	timer := time.NewTimer(seconds(max(0, timeout)))
	defer timer.Stop()
	select {
	case event := <-s.events:
		return event(), nil
	case <-woken:
	case <-timer.C:
	}
	return nil, nil
}

// pushing makes e's streams pushStreams (after fileWakes): change sets a pane's agent state, as the newest stream's
// next event.
func pushing(t *testing.T, e *engine, w *wakes) (change func(pane, state string)) {
	t.Helper()
	var mu sync.Mutex
	var streams []*pushStream
	quiet := e.fake.onEvents
	e.fake.onEvents = func(panes []string) (provider.EventStream, error) {
		opened, err := quiet(panes)
		if err != nil {
			return nil, err
		}
		stream := &pushStream{opened.(*quietStream), make(chan func() *provider.Event, 8)}
		mu.Lock()
		streams = append(streams, stream)
		mu.Unlock()
		return stream, nil
	}
	return func(pane, state string) {
		mu.Lock()
		defer mu.Unlock()
		if len(streams) == 0 {
			t.Fatal("no stream")
		}
		streams[len(streams)-1].events <- func() *provider.Event {
			e.setAgent(pane, state)
			return &provider.Event{Kind: "changed", Panes: []string{pane}}
		}
	}
}

// heldThroughTheSendBefore runs kind (wait or watch) on lane-a, still working on the send before, while the next send's
// Begin is swapped in and that turn ends (no settle: the guard is firm), then its unconfirmed submission, the lane
// working and settling: the real outcome, delivered.
func heldThroughTheSendBefore(t *testing.T, kind string) {
	eachBackend(t, func(t *testing.T, e *engine) {
		w := fileWakes(t, e, 60, 60, nil)
		change := pushing(t, e, w)
		pane, record, _, next := settledAndAside(t, e)
		e.setAgent(pane, "working") // still on the send before
		opened := w.count()
		r := e.background(kind, "lane-a", "--foreground", "--timeout-min", "0.3")
		w.stream(t, opened).quiet(t, 0)
		step := func(name string, quiet bool) {
			t.Helper()
			if quiet && !r.stillRunning(1500*time.Millisecond) {
				t.Fatalf("%s: the %s ended: %s %s", name, kind, r.out, r.errs)
			}
		}
		swapFile(t, record, withSubmitted(t, next, nil)) // Begin
		step("Begin, the lane still working on the send before", true)
		change(pane, "working")
		step("Begin, the lane seen working", true)
		change(pane, "idle") // the send before's turn ends before Submit answers
		step("Begin, the send before's turn over", true)
		swapFile(t, record, withSubmitted(t, next, "unconfirmed"))
		step("unconfirmed, the lane idle", true)
		change(pane, "working") // the prompt is in
		step("unconfirmed, the lane working", true)
		change(pane, "idle")
		r.wait(t, 20*time.Second)
		if r.code != 0 || !strings.Contains(r.out, "settled") || strings.Contains(r.out, "timed out") ||
			strings.Contains(r.out, "no event") {
			t.Errorf("the send's own outcome: %d %s %s", r.code, r.out, r.errs)
		}
	})
}

func TestAWatchHoldsThroughTheSendBeforesTurnThenDeliversTheSendsOutcome(t *testing.T) {
	heldThroughTheSendBefore(t, "watch")
}

func TestAWaitHoldsThroughTheSendBeforesTurnThenDeliversTheSendsOutcome(t *testing.T) {
	heldThroughTheSendBefore(t, "wait")
}

func TestAWaitWithoutEventsHoldsTheSendItFollowsBetweenBeginAndSubmit(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		_, record, _, next := settledAndAside(t, e)
		e.fake.Streams = false // no event stream: the wait polls
		var begun atomic.Bool
		e.fake.onWaitState = func(target string, until []string, timeoutMS int) (string, string) {
			if until == nil { // the lane settles once the next send began: its screen before the prompt
				deadline := time.Now().Add(time.Duration(timeoutMS) * time.Millisecond)
				for !begun.Load() && time.Now().Before(deadline) {
					time.Sleep(20 * time.Millisecond)
				}
				if begun.Load() {
					return "idle", ""
				}
				return "", "timeout"
			}
			if contains(until, "blocked") {
				time.Sleep(time.Duration(min(timeoutMS, 200)) * time.Millisecond)
			}
			return "", "timeout"
		}
		r := e.background("wait", "lane-a", "--foreground", "--timeout-min", "0.1")
		time.Sleep(500 * time.Millisecond)
		swapFile(t, record, withSubmitted(t, next, nil)) // Begin, while the wait runs
		begun.Store(true)
		r.wait(t, 20*time.Second)
		if !strings.Contains(r.out, "timed out") || strings.Contains(r.out, "settled") {
			t.Errorf("between Begin and Submit: %d %s %s", r.code, r.out, r.errs)
		}
	})
}
