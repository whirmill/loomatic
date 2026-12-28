package lane

// #444 PR 1, after its reviews: a new wait or watch replaces a running one, settling or not; a wait or watch settling
// (delivering an outcome of the send before) when its lane is sent to re-arms that lane in its outcome, once its
// markers are gone; a wait or watch released while a send --no-wait checks it is no wait of its; a fan-out watch is
// settling from its first group's outcome, its local child marks its markers too; a send's resume guard between Begin
// and Submit holds through the send before's turn, a reloaded wait follows its record through it, and a guard that
// lifts or ends lets the real outcome through; a watch's tracker keeps the send it judged; a stale marker's settling
// mark goes with it.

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

func TestANewWaitOrWatchReplacesARunningOneSettlingOrNot(t *testing.T) {
	osTest(t, "a real process stands for the earlier wait or watch: lane signals it when replaced")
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
			for _, settling := range []bool{true, false} {
				sleeper := groupSleeper(t, c.argv...)
				pid := sleeper.Process.Pid
				writeJSONFile(t, c.marker, jsonvalue.NewObject(append([]any{"pid", pid, "lane", "lane-a"}, c.fields...)...))
				if settling {
					writeJSONFile(t, SettlingMarker(c.marker), jsonvalue.NewObject("pid", pid))
				}
				os.WriteFile(result, []byte(fmt.Sprintf("%s %v\nRESULT: done\n", c.name, settling)), 0o644)
				code, out, errs := e.run(c.name, "lane-a", "--foreground", "--timeout-min", "0.02")
				if code != 0 || !strings.Contains(out, "RESULT: done") {
					t.Fatalf("%s (settling %v): %d %s %s", c.name, settling, code, out, errs)
				}
				replaced := jsonvalue.ReadObject(ReplacedMarker(c.marker))
				if told, _ := jsonvalue.Int(replaced.Value("pid")); told != int64(pid) || !exitedWithin(sleeper, 5*time.Second) {
					t.Errorf("the %s (settling %v) still runs or was not told: %v", c.name, settling, replaced)
				}
				os.Remove(ReplacedMarker(c.marker))
				os.Remove(SettlingMarker(c.marker))
			}
		}
	})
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
		writeJSONFile(t, path, record(9004242))
		writeJSONFile(t, SettlingMarker(path), jsonvalue.NewObject("pid", 9004242))
		psCommand = func(int64) (string, bool) { // the wait delivers its outcome and releases its markers meanwhile
			os.Remove(path)
			os.Remove(SettlingMarker(path))
			return command, true
		}
		if pid, settling, ok := running(); ok {
			t.Errorf("%s released under the check: pid %d settling %v", kind, pid, settling)
		}
		writeJSONFile(t, path, record(9004242))
		psCommand = func(pid int64) (string, bool) { // a newer one replaces it meanwhile
			if pid == 9004242 {
				writeJSONFile(t, path, record(9004343))
			}
			return command, true
		}
		if pid, settling, ok := running(); !ok || pid != 9004343 || settling {
			t.Errorf("%s replaced under the check: pid %d settling %v found %v", kind, pid, settling, ok)
		}
		writeJSONFile(t, SettlingMarker(path), jsonvalue.NewObject("pid", 9004343))
		psCommand = func(int64) (string, bool) { return command, true }
		if pid, settling, ok := running(); !ok || pid != 9004343 || !settling {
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
	osTest(t, "it starts a real child process")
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
	osTest(t, "a real process stands for the parent's watch: lane reads its pid and command line (ps)")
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
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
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
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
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
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		_, record, _, next := settledAndAside(t, e)
		e.fake.Streams = false // no event stream: the wait polls
		var begun atomic.Bool
		e.fake.onWaitState = func(target string, until []string, timeoutMS int) (string, string) {
			if until == nil { // the lane settles once the next send began: its screen before the prompt
				deadline := time.Now().Add(time.Duration(timeoutMS) * time.Millisecond)
				for !begun.Load() && time.Now().Before(deadline) {
					time.Sleep(20 * time.Millisecond) // sleep virtual: until the next send began, on the bubble's clock
				}
				if begun.Load() {
					return "idle", ""
				}
				return "", "timeout"
			}
			if contains(until, "blocked") {
				// sleep virtual: the bounded wait for blocked, on the bubble's clock
				time.Sleep(time.Duration(min(timeoutMS, 200)) * time.Millisecond)
			}
			return "", "timeout"
		}
		r := e.background("wait", "lane-a", "--foreground", "--timeout-min", "0.1")
		time.Sleep(500 * time.Millisecond)               // sleep virtual: the wait runs, on the bubble's clock
		swapFile(t, record, withSubmitted(t, next, nil)) // Begin, while the wait runs
		begun.Store(true)
		r.wait(t, 20*time.Second)
		if !strings.Contains(r.out, "timed out") || strings.Contains(r.out, "settled") {
			t.Errorf("between Begin and Submit: %d %s %s", r.code, r.out, r.errs)
		}
	})
}

// aNewerSend is the record data with a send after the one it holds (as a send --no-wait's Begin writes it).
func aNewerSend(t *testing.T, data []byte) []byte {
	t.Helper()
	record := jsonvalue.DecodeObject(string(data))
	if record.Len() == 0 {
		t.Fatalf("no record: %s", data)
	}
	sent, _ := jsonvalue.Float(record.Value("sent"))
	record.Set("send_id", "a-newer-send")
	record.Set("sent", sent+1)
	record.Set("submitted", nil)
	return []byte(jsonvalue.Dump(record))
}

func TestAWaitOrWatchSentToWhileSettlingReArmsThatLane(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		e.lane("lane-a", "idle")
		result := e.assign("lane-a", "")
		os.WriteFile(result, []byte("done\nRESULT: done\n"), 0o644)
		record := RecordFile("lane-a")
		before := readBytes(t, record)
		meta, _ := LaneMeta("lane-a")
		savedWait, savedAfter, savedAny := waitMessage, afterWatch, anyForwarded
		t.Cleanup(func() {
			waitMessage, afterWatch, anyForwarded = savedWait, savedAfter, savedAny
			Forwarded, Overlay, ForwardResult = nil, "", nil
		})
		var settling bool
		send := func(marker string) { // a send --no-wait while it settles: it reads the mark set
			settling = settlingPid(marker, int64(os.Getpid()))
			swapFile(t, record, aNewerSend(t, before))
		}
		wait, _ := WaitMarker(meta, e.fake.Own)
		waitMessage = func(lane string, minutes float64, note string, closeOnDone, checkpoints bool,
			snapshot *jsonvalue.Object, view *View) string {
			message := savedWait(lane, minutes, note, closeOnDone, checkpoints, snapshot, view)
			send(wait)
			return message
		}
		code, out, errs := e.run("wait", "lane-a", "--foreground", "--timeout-min", "0.02")
		if code != 0 || !settling || !strings.Contains(out, "RESULT: done") ||
			!strings.Contains(out, "lane-a was sent to while this wait delivered the outcome above: re-arm with "+
				"lane wait lane-a.") {
			t.Errorf("the wait (settling %v): %d %s %s", settling, code, out, errs)
		}
		swapFile(t, record, before)
		waitMessage = savedWait
		if code, out, _ := e.run("wait", "lane-a", "--foreground", "--timeout-min", "0.02"); code != 0 ||
			strings.Contains(out, "was sent to while") {
			t.Errorf("a wait not sent to while it settled: %s", out)
		}

		watch, _ := WatchMarker(meta, e.fake.Own)
		for _, child := range []bool{false, true} {
			swapFile(t, record, before)
			os.WriteFile(result, []byte(fmt.Sprintf("watch %v\nRESULT: done\n", child)), 0o644)
			anyForwarded = func([]string) bool {
				if child { // a fan-out's local child: its trailer re-arms the lane for its parent
					Forwarded, Overlay, ForwardResult = &Envelope{Local: true}, t.TempDir(), jsonvalue.NewObject()
				}
				return false
			}
			afterWatch = func() { send(watch) } // its markers were placed before it ran as a child
			code, out, errs := e.run("watch", "lane-a", "--foreground", "--timeout-min", "0.02")
			if code != 0 || !settling || !strings.Contains(out, "RESULT: done") ||
				!strings.Contains(out, "\nRe-arm: lane watch lane-a --timeout-min 0.02") ||
				strings.Contains(out, "nothing left to watch") {
				t.Errorf("the watch (child %v, settling %v): %d %s %s", child, settling, code, out, errs)
			}
			if child {
				rearm, _ := jsonvalue.List(ForwardResult.Value("rearm"))
				left, _ := ForwardResult.Value("settled").(*jsonvalue.Object)
				if len(rearm) != 1 || rearm[0] != "lane-a" || left == nil || left.Len() != 0 {
					t.Errorf("the child's trailer: %v", ForwardResult)
				}
			}
			Forwarded, Overlay, ForwardResult = nil, "", nil
		}
	})
}

func TestAFanOutWatchReArmsALocalLaneSentToWhileItSettled(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		e.lane("here-a", "idle")
		e.assign("here-a", "")
		e.lane("here-c", "idle")
		e.assign("here-c", "")
		record := RecordFile("here-a")
		before := readBytes(t, record)
		judged := SendKey(jsonvalue.DecodeObject(string(before)))
		other := SendKey(jsonvalue.DecodeObject(string(readBytes(t, RecordFile("here-c")))))
		meta, _ := LaneMeta("here-a")
		parent, _ := WatchMarker(meta, e.fake.Own)
		remote := jsonvalue.NewObject("machine", "box2", "backend", "herdr", "target", "box2")
		savedPointer, savedCall, savedAny, savedFan := fanOutPointer, fanOutCall, anyForwarded, fanOutWatch
		t.Cleanup(func() {
			fanOutPointer, fanOutCall, anyForwarded, fanOutWatch = savedPointer, savedCall, savedAny, savedFan
		})
		fanOutPointer = func(lane string) *jsonvalue.Object {
			if strings.HasPrefix(lane, "far") {
				return remote
			}
			return nil
		}
		fanOutCall = func(target Target, command *Command, _ CallOptions) (*Answer, error) {
			if target.Local { // the local child delivers here-a's and here-c's settled outcomes
				return &Answer{Code: 0, Stdout: "lane watch: here-a: RESULT: done\nRe-arm: nothing left to watch",
					Trailer: jsonvalue.NewObject("rearm", []any{}, "settled",
						jsonvalue.NewObject("here-a", judged, "here-c", other))}, nil
			}
			return &Answer{Code: 0, Trailer: jsonvalue.NewObject("rearm", []any{"far-b"})}, nil
		}
		anyForwarded = func([]string) bool { return true }
		for _, sent := range []bool{false, true} {
			swapFile(t, record, before)
			settling := false
			fanOutWatch = func(lanes []string, minutes float64) (string, int, []*Pending) {
				message, code, pending := FanOutWatch(lanes, minutes)
				settling = settlingPid(parent, int64(os.Getpid()))
				if sent { // a send --no-wait to here-a while the parent settled: it reads the parent's mark
					swapFile(t, record, aNewerSend(t, before))
				}
				return message, code, pending
			}
			code, out, errs := e.run("watch", "here-a", "far-b", "here-c", "--foreground", "--timeout-min", "1")
			want := "Re-arm: lane watch far-b --timeout-min 1"
			if sent {
				want = "Re-arm: lane watch here-a far-b --timeout-min 1"
			}
			if code != 0 || !settling || !strings.HasSuffix(strings.TrimSpace(out), want) ||
				strings.Count(out, "Re-arm:") != 1 {
				t.Errorf("sent %v (settling %v): %d %s %s", sent, settling, code, out, errs)
			}
		}
	})
}
