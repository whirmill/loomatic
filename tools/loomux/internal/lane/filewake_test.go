package lane

// File events wake `wait` and `watch` (#148 P1), on the Rex and Herdr fakes in process: the event stream silent, the
// checkpoint backstop and the watch tick at 60 s, a lane's checkpoint, result, send or close is seen within ~2 s; the
// ticks stay as backstops (a file it cannot watch, a rewrite its stats do not show, a stat-poll or broken watcher); a
// lane writing continuously wakes it a bounded number of times; every watcher is closed once they end or poll. The
// tests synchronize on the stream's first blocking Next (the follower judged once and waits), not on sleeps.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// quietStream is an event stream that carries nothing: Next waits for its timeout or its waker, as the real ones do.
type quietStream struct {
	mu      sync.Mutex
	waker   *provider.Waker
	follows []time.Time // when it was asked to follow other panes (a watch's new round)
	closed  bool
	blocks  int // the Nexts that found no wake pending and waited: the follower had judged and was waiting
}

func (s *quietStream) Next(timeout float64) (*provider.Event, error) {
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
	timer := time.NewTimer(aWait(timeout))
	defer timer.Stop()
	select {
	case <-woken:
	case <-timer.C:
	}
	return nil, nil
}

// aWait is timeout as a stream waits it: at least a nanosecond, as on a real clock. A deadline's float remainder under
// one would else be no wait at all, and a follower on virtual time would ask again for ever with its clock standing.
func aWait(timeout float64) time.Duration { return max(time.Nanosecond, seconds(timeout)) }

func (s *quietStream) WakeOn(waker *provider.Waker) { s.mu.Lock(); s.waker = waker; s.mu.Unlock() }
func (s *quietStream) Follow([]string) bool {
	s.mu.Lock()
	s.follows = append(s.follows, time.Now())
	s.mu.Unlock()
	return true
}
func (s *quietStream) Close() { s.mu.Lock(); s.closed = true; s.mu.Unlock() }

func (s *quietStream) blocked() int { s.mu.Lock(); defer s.mu.Unlock(); return s.blocks }

// quiet returns once the stream's Next waited for the more than after time: the follower judged and waits.
func (s *quietStream) quiet(t *testing.T, after int) {
	t.Helper()
	if !waitUntil(10*time.Second, func() bool { return s.blocked() > after }) {
		t.Fatalf("the follower never waited on its stream (blocking Nexts %d)", s.blocked())
	}
}

func (s *quietStream) followed() []time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]time.Time{}, s.follows...)
}

// standIn is the stat poll standing in for a native watcher where this OS has none (kqueue on macOS and inotify on
// Linux are native; elsewhere the stat poll): the wiring is the same.
type standIn struct{ *shared.FileWatcher }

func (standIn) Mode() string { return "stand-in" }

// countedWatcher counts its Close.
type countedWatcher struct {
	fileWatcher
	closed *atomic.Int32
	once   sync.Once
}

func (c *countedWatcher) Close() {
	c.once.Do(func() { c.closed.Add(1) })
	c.fileWatcher.Close()
}

// brokenWatcher is a native watcher whose watch breaks once release is closed.
type brokenWatcher struct{ release chan struct{} }

func (brokenWatcher) Mode() string { return "kqueue" }
func (b brokenWatcher) Next(timeout float64) shared.WatchResult {
	select {
	case <-b.release:
		return shared.WatchBroken
	case <-time.After(seconds(timeout)):
		return shared.WatchTimeout
	}
}
func (brokenWatcher) Close() {}

// wakes is a test's file-wake setup on engine e: its silent streams and the watchers opened and closed.
type wakes struct {
	mu             sync.Mutex
	streams        []*quietStream
	opened, closed atomic.Int32
}

// fileWakes makes e's streams silent, the checkpoint backstop and watch tick checkpoint and tick seconds, and the
// watchers open's (nil: this OS's, a stat poll standing in as native where it has no native one or on a virtual engine,
// whose clock a native watcher's system call would stop), counted.
func fileWakes(t *testing.T, e *engine, checkpoint, tick float64, open func([]string) fileWatcher) *wakes {
	w := &wakes{}
	setConstants(t, map[string]any{"mux_lane.config.CHECKPOINT_BACKSTOP_S": checkpoint,
		"mux_lane.config.WATCH_TICK_S": tick})
	unsetenv(t, "LANE_FILE_BACKSTOP_S")
	e.fake.onEvents = func([]string) (provider.EventStream, error) {
		stream := &quietStream{}
		w.mu.Lock()
		w.streams = append(w.streams, stream)
		w.mu.Unlock()
		return stream, nil
	}
	before := laneFileWatcher
	switch {
	case open == nil && e.virtual: // the engine's own: the stat poll standing in, counted and joined (virtualize)
		open = before
	case e.virtual: // the test's own, counted and joined by the engine as well: its wake ends before the bubble does
		own := open
		open = func(paths []string) fileWatcher { return e.counted(own(paths)) }
	}
	if open == nil {
		open = func(paths []string) fileWatcher {
			watcher := shared.NewFileWatcher(paths, false)
			if watcher.Mode() == "poll" {
				return standIn{watcher}
			}
			return watcher
		}
	}
	laneFileWatcher = func(paths []string) fileWatcher {
		w.opened.Add(1)
		return &countedWatcher{fileWatcher: open(paths), closed: &w.closed}
	}
	t.Cleanup(func() { laneFileWatcher = before })
	return w
}

// stream is the n-th stream opened, once it is.
func (w *wakes) stream(t *testing.T, n int) *quietStream {
	t.Helper()
	var stream *quietStream
	if !waitUntil(5*time.Second, func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		if len(w.streams) > n {
			stream = w.streams[n]
		}
		return stream != nil
	}) {
		t.Fatal("no event stream opened")
	}
	return stream
}

// allClosed is whether every watcher opened was closed within two slices.
func (w *wakes) allClosed() bool {
	return waitUntil(seconds(2*FileWakeSliceS+0.5), func() bool { return w.closed.Load() == w.opened.Load() })
}

// ran is one in-process `lane` run in the background.
type ran struct {
	code      int
	out, errs string
	done      chan struct{}
	at        time.Time
}

func (e *engine) background(argv ...string) *ran {
	e.t.Helper()
	if beside := e.beside(argv); beside != "" {
		e.refuse(beside)
		r := &ran{code: -1, errs: beside, done: make(chan struct{})}
		close(r.done)
		return r
	}
	r := &ran{done: make(chan struct{})}
	e.running.Add(1)
	go func() {
		r.code, r.out, r.errs = e.main(argv...)
		r.at = time.Now()
		e.running.Add(-1)
		close(r.done)
	}()
	if e.virtual { // the bubble ends only once its goroutines did: a run the test left, freed, ends at its own timeout
		e.t.Cleanup(func() { e.released(); <-r.done })
	}
	return r
}

func (r *ran) wait(t *testing.T, timeout time.Duration) {
	t.Helper()
	select {
	case <-r.done:
	case <-time.After(timeout):
		t.Fatalf("still running after %v", timeout)
	}
}

// checkpoint appends a checkpoint row to the log at path, as `lane checkpoint` run in the lane's pane does (the path
// taken before a run starts: statePath resets the context a run reads).
func checkpoint(t *testing.T, path, pane, text string) {
	row, _ := json.Marshal(map[string]any{"time": time.Now().Format("2006-01-02T15:04:05-0700"), "pane": pane,
		"kind": "summary", "text": text})
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	file.Write(append(row, '\n'))
	file.Close()
}

func TestAFileWakeEndsAWaitOnACheckpointWithinTwoSeconds(t *testing.T) {
	realTime(t, "the native watcher (inotify or kqueue) and its latency: a change seen within ~2 s")
	eachBackend(t, func(t *testing.T, e *engine) {
		w := fileWakes(t, e, 60, 60, nil)
		pane := e.lane("lane-a", "working")
		e.assign("lane-a", "")
		log := e.statePath("lane-a", ".checkpoints")
		r := e.background("wait", "lane-a", "--foreground", "--timeout-min", "0.1")
		w.stream(t, 0).quiet(t, 0)
		wrote := time.Now()
		checkpoint(t, log, pane, "step one done")
		r.wait(t, 15*time.Second)
		elapsed := r.at.Sub(wrote)
		t.Logf("ended %v after the change", elapsed)
		if r.code != 4 || !strings.Contains(r.out, "CHECKPOINT") ||
			!strings.Contains(r.out, "step one done") || elapsed > 2*time.Second {
			t.Fatalf("%v: %d %s %s", elapsed, r.code, r.out, r.errs)
		}
		if w.opened.Load() == 0 || !w.allClosed() {
			t.Errorf("watchers opened %d, closed %d", w.opened.Load(), w.closed.Load())
		}
	})
}

func TestAFileWakeEndsAWaitOnAResultWrittenWhileTheLaneWorks(t *testing.T) {
	realTime(t, "the native watcher (inotify or kqueue) and its latency: a change seen within ~2 s")
	eachBackend(t, func(t *testing.T, e *engine) {
		w := fileWakes(t, e, 60, 60, nil)
		e.lane("lane-a", "working")
		result := e.assign("lane-a", "")
		r := e.background("wait", "lane-a", "--foreground", "--timeout-min", "0.1")
		w.stream(t, 0).quiet(t, 0)
		wrote := time.Now()
		os.WriteFile(result, []byte("Done.\nRESULT: done\n"), 0o644)
		r.wait(t, 15*time.Second)
		elapsed := r.at.Sub(wrote)
		t.Logf("ended %v after the change", elapsed)
		if r.code != 0 || !strings.Contains(r.out, result+" ends with 'RESULT: done'") ||
			elapsed > 2*time.Second {
			t.Fatalf("%v: %d %s %s", elapsed, r.code, r.out, r.errs)
		}
		if !w.allClosed() {
			t.Errorf("watchers opened %d, closed %d", w.opened.Load(), w.closed.Load())
		}
	})
}

func TestAFileWakeRestartsAWatchsRoundOnASendToOneOfItsLanes(t *testing.T) {
	realTime(t, "the native watcher (inotify or kqueue) and its latency: a change seen within ~2 s")
	eachBackend(t, func(t *testing.T, e *engine) {
		w := fileWakes(t, e, 60, 60, nil)
		e.lane("lane-a", "working")
		e.lane("lane-b", "working")
		e.assign("lane-b", "")
		e.assign("lane-a", "")
		record := RecordFile("lane-a")
		first, err := os.ReadFile(record)
		if err != nil {
			t.Fatal(err)
		}
		second := e.base + "/second-a.md"
		e.assign("lane-a", second) // the next send, kept aside until the watch runs
		next, _ := os.ReadFile(record)
		if err := os.WriteFile(record, first, 0o644); err != nil {
			t.Fatal(err)
		}
		r := e.background("watch", "lane-a", "lane-b", "--timeout-min", "0.1", "--foreground")
		w.stream(t, 0).quiet(t, 0)
		os.WriteFile(second, []byte("Done.\nRESULT: done\n"), 0o644)
		staged := record + ".next"
		os.WriteFile(staged, next, 0o644)
		sent := time.Now()
		if err := os.Rename(staged, record); err != nil {
			t.Fatal(err)
		}
		r.wait(t, 15*time.Second)
		elapsed := r.at.Sub(sent)
		t.Logf("ended %v after the change", elapsed)
		if r.code != 0 || !strings.Contains(r.out, "lane-a: result 'RESULT: done'") ||
			!strings.Contains(r.out, second) || elapsed > 2*time.Second {
			t.Fatalf("%v: %d %s %s", elapsed, r.code, r.out, r.errs)
		}
		if !w.allClosed() {
			t.Errorf("watchers opened %d, closed %d", w.opened.Load(), w.closed.Load())
		}
	})
}

func TestAFileWakeRestartsAWatchsRoundOnACloseOfOneOfItsLanes(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		w := fileWakes(t, e, 60, 60, nil)
		e.lane("lane-a", "working")
		e.lane("lane-b", "working")
		e.assign("lane-a", "")
		e.assign("lane-b", "")
		archive, source := ArchiveDir(), LaneDir("lane-b")
		os.MkdirAll(archive, 0o700)
		r := e.background("watch", "lane-a", "lane-b", "--timeout-min", "0.08", "--foreground")
		stream := w.stream(t, 0)
		stream.quiet(t, 0)
		closed := time.Now()
		if err := os.Rename(source, filepath.Join(archive, "lane-b-gen")); err != nil { // as close archives it
			t.Fatal(err)
		}
		r.wait(t, 15*time.Second)
		follows := stream.followed()
		if len(follows) == 0 || follows[0].Sub(closed) > 2*time.Second ||
			!strings.Contains(r.out, "lane-b: no start record here (closed, or never started here): dropped") {
			t.Fatalf("follows %v after %v: %d %s %s", follows, closed, r.code, r.out, r.errs)
		}
		if !w.allClosed() {
			t.Errorf("watchers opened %d, closed %d", w.opened.Load(), w.closed.Load())
		}
	})
}

// fallsBack is a wait on a checkpoint written once it waits (and, broken given, once its watcher broke and that wake
// was taken) whose watcher is open's (breaking once release is closed): it is judged at a 2.5 s checkpoint backstop (no earlier than 2.5 s after the
// wait started), not at the write.
func fallsBack(t *testing.T, open func(paths []string, release chan struct{}) fileWatcher, breaks bool) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		release := make(chan struct{})
		w := fileWakes(t, e, 2.5, 60, func(paths []string) fileWatcher { return open(paths, release) })
		pane := e.lane("lane-a", "working")
		e.assign("lane-a", "")
		log := e.statePath("lane-a", ".checkpoints")
		started := time.Now()
		r := e.background("wait", "lane-a", "--foreground", "--timeout-min", "0.3")
		stream := w.stream(t, 0)
		stream.quiet(t, 0)
		if breaks {
			close(release)
			if !waitUntil(5*time.Second, func() bool { return w.closed.Load() == 1 }) { // its wake was set
				t.Fatal("the broken watcher's wake never ended")
			}
			stream.quiet(t, 1) // and taken: the Next it woke has returned, the follower judged and waits again
		}
		wrote := time.Now()
		checkpoint(t, log, pane, "step one done")
		r.wait(t, 25*time.Second)
		elapsed := r.at.Sub(wrote)
		t.Logf("ended %v after the change, %v after the start", elapsed, r.at.Sub(started))
		if r.code != 4 || !strings.Contains(r.out, "step one done") ||
			r.at.Sub(started) < 2500*time.Millisecond || elapsed > 8*time.Second {
			t.Fatalf("%v: %d %s %s", elapsed, r.code, r.out, r.errs)
		}
		if w.opened.Load() == 0 || !w.allClosed() {
			t.Errorf("watchers opened %d, closed %d", w.opened.Load(), w.closed.Load())
		}
	})
}

func TestAStatPollWatcherLeavesTheWaitOnItsCheckpointBackstop(t *testing.T) {
	fallsBack(t, func(paths []string, _ chan struct{}) fileWatcher { return shared.NewFileWatcher(paths, true) }, false)
}

func TestABrokenWatcherLeavesTheWaitOnItsCheckpointBackstop(t *testing.T) {
	fallsBack(t, func(_ []string, release chan struct{}) fileWatcher { return brokenWatcher{release} }, true)
}

// firedWatcher is a native watcher that reports a change only when a test fires it: fire hands the change to its Next,
// handled is sent once the wake took it (stored its flag, set its waker) and waits again.
type firedWatcher struct {
	fire, handled chan struct{}
	served        bool
}

func (f *firedWatcher) Mode() string { return "fired" }
func (f *firedWatcher) Close()       {}
func (f *firedWatcher) Next(timeout float64) shared.WatchResult {
	if f.served {
		f.served = false
		f.handled <- struct{}{}
	}
	select {
	case <-f.fire:
		f.served = true
		return shared.WatchChanged
	case <-time.After(seconds(timeout)):
		return shared.WatchTimeout
	}
}

// wakeNow fires the watcher and returns once the follower's next judging will see the change.
func (f *firedWatcher) wakeNow() { f.fire <- struct{}{}; <-f.handled }

func TestAFileWakeJudgesOnlyTheLanesWhoseFilesChanged(t *testing.T) {
	w := newRexWatch(t)
	fired := &firedWatcher{fire: make(chan struct{}), handled: make(chan struct{}, 1)}
	before := laneFileWatcher
	laneFileWatcher = func([]string) fileWatcher { return fired }
	t.Cleanup(func() { laneFileWatcher = before })
	w.script = &scriptStream{clock: w.clock}
	reads := map[string]int{}
	var marks []map[string]int
	mark := func() {
		copied := map[string]int{}
		for lane := range watchedBlocks {
			copied[lane] = reads[lane]
		}
		marks = append(marks, copied)
	}
	// each wake is bracketed by marks with no sighting or backstop between them: what it read is what it judged
	w.script.at(w.second(2.5), nothing(func() { mark(); fired.wakeNow() })) // a wake with no file changed
	w.script.at(w.second(3.0), nothing(mark))
	w.script.at(w.second(3.5), nothing(func() { // lane-b's result file changes, no RESULT line yet
		os.WriteFile(w.resultOf("lane-b"), []byte("Working on it.\nHalf done.\n"), 0o644)
		mark()
		fired.wakeNow()
	}))
	w.script.at(w.second(4.0), nothing(mark))
	readSeen = func(path string) {
		for lane := range watchedBlocks {
			if path == w.resultOf(lane) {
				reads[lane]++
			}
		}
	}
	_, message, _ := w.watch(watchedLanes, 0.5)
	if !strings.Contains(message, "no event from") || len(marks) != 4 {
		t.Fatal(message, len(marks))
	}
	for lane := range watchedBlocks {
		idle := marks[1][lane] - marks[0][lane]
		written := marks[3][lane] - marks[2][lane]
		if want := map[bool]int{true: 1, false: 0}[lane == "lane-b"]; idle != 0 || written != want {
			t.Errorf("%s: result reads %d on the wake with nothing changed, %d on lane-b's write, want 0 and %d (marks %v)",
				lane, idle, written, want, marks)
		}
	}
}

// backstopped is a wait whose checkpoint backstop is 2.5 s, its watcher this OS's (native, or the stat poll standing
// in) or open's, and change, run once it waits, a change of its result file to RESULT: done that the wake does not
// judge: the wait ends at that backstop, as without the wake (the file backstop is not raised while it watches).
func backstopped(t *testing.T, result func(e *engine) string, open func([]string) fileWatcher, before func(path string),
	change func(path string)) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		w := fileWakes(t, e, 2.5, 60, open)
		e.lane("lane-a", "working")
		path := e.assign("lane-a", result(e))
		before(path)
		r := e.background("wait", "lane-a", "--foreground", "--timeout-min", "0.25")
		w.stream(t, 0).quiet(t, 0)
		wrote := time.Now()
		change(path)
		r.wait(t, 25*time.Second)
		elapsed := r.at.Sub(wrote)
		t.Logf("ended %v after the change", elapsed)
		if r.code != 0 || !strings.Contains(r.out, path+" ends with 'RESULT: done'") || elapsed > 6*time.Second {
			t.Fatalf("%v: %d %s %s", elapsed, r.code, r.out, r.errs)
		}
		if w.opened.Load() == 0 || !w.allClosed() {
			t.Errorf("watchers opened %d, closed %d", w.opened.Load(), w.closed.Load())
		}
	})
}

func TestAResultFileInADirectoryMadeMidWaitIsJudgedAtTheCheckpointBackstop(t *testing.T) {
	backstopped(t, func(e *engine) string { return e.base + "/later/result.md" }, nil, func(string) {},
		func(path string) {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			os.WriteFile(path, []byte("Done.\nRESULT: done\n"), 0o644)
		})
}

func TestAResultRewrittenToTheSameSizeAndTimeIsJudgedAtTheCheckpointBackstop(t *testing.T) {
	// the watcher reports the rewrite only once it is done, its time restored (as a coarse file clock leaves it): the
	// wake sees no stats moved
	var fired *firedWatcher
	var mtime time.Time
	backstopped(t, func(*engine) string { return "" }, func([]string) fileWatcher {
		fired = &firedWatcher{fire: make(chan struct{}), handled: make(chan struct{}, 1)}
		return fired
	}, func(path string) {
		os.WriteFile(path, []byte("working.....\n"), 0o644) // judged once as the wait starts
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		mtime = info.ModTime()
	}, func(path string) {
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0) // in place: the same inode
		if err != nil {
			t.Fatal(err)
		}
		file.Write([]byte("RESULT: done\n")) // the same 13 bytes
		file.Close()
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
		fired.wakeNow()
	})
}

func TestANewFileWakeStartsChanged(t *testing.T) {
	before := laneFileWatcher
	laneFileWatcher = func([]string) fileWatcher { return &firedWatcher{fire: make(chan struct{})} }
	t.Cleanup(func() { laneFileWatcher = before })
	wake := openFileWake([]string{filepath.Join(t.TempDir(), "result.md")}, provider.NewWaker())
	defer wake.Close()
	if wake == nil || !wake.take() || wake.take() {
		t.Fatal("a new file wake is not changed once: a change before its watcher's snapshot would wait for a backstop")
	}
}

func TestAWatchJudgesALaneWrittenWhileItsFileWakeReopens(t *testing.T) {
	realTime(t, "its own native watcher, reopened between a round and its snapshot")
	eachBackend(t, func(t *testing.T, e *engine) {
		e.lane("lane-a", "working")
		e.lane("lane-b", "working")
		resultB := e.assign("lane-b", "")
		e.assign("lane-a", "")
		record := RecordFile("lane-a")
		first, err := os.ReadFile(record)
		if err != nil {
			t.Fatal(err)
		}
		e.assign("lane-a", e.base+"/second-a.md") // the next send, kept aside until the watch runs
		next, _ := os.ReadFile(record)
		if err := os.WriteFile(record, first, 0o644); err != nil {
			t.Fatal(err)
		}
		var opens atomic.Int32
		w := fileWakes(t, e, 60, 60, func(paths []string) fileWatcher {
			if opens.Add(1) == 2 { // the new round reopens it: lane-b writes before its snapshot
				os.WriteFile(resultB, []byte("Done.\nRESULT: done\n"), 0o644)
			}
			watcher := shared.NewFileWatcher(paths, false)
			if watcher.Mode() == "poll" {
				return standIn{watcher}
			}
			return watcher
		})
		r := e.background("watch", "lane-a", "lane-b", "--timeout-min", "0.1", "--foreground")
		w.stream(t, 0).quiet(t, 0)
		staged := record + ".next"
		os.WriteFile(staged, next, 0o644)
		sent := time.Now()
		if err := os.Rename(staged, record); err != nil {
			t.Fatal(err)
		}
		r.wait(t, 15*time.Second)
		elapsed := r.at.Sub(sent)
		t.Logf("ended %v after the send", elapsed)
		if r.code != 0 || !strings.Contains(r.out, "lane-b: result 'RESULT: done'") || opens.Load() < 2 ||
			elapsed > 2*time.Second {
			t.Fatalf("%v (opens %d): %d %s %s", elapsed, opens.Load(), r.code, r.out, r.errs)
		}
		if !w.allClosed() {
			t.Errorf("watchers opened %d, closed %d", w.opened.Load(), w.closed.Load())
		}
	})
}

func TestAWatchFallingBackToPollingClosesItsFileWatcher(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		w := fileWakes(t, e, 60, 60, nil)
		e.fake.onEvents = func([]string) (provider.EventStream, error) { return nil, &eventsError{"no stream"} }
		e.lane("lane-a", "working")
		e.assign("lane-a", "")
		r := e.background("watch", "lane-a", "--timeout-min", "0.1", "--foreground")
		if !waitUntil(5*time.Second, func() bool { return w.opened.Load() > 0 }) {
			t.Fatal("no file watcher opened")
		}
		closed := w.allClosed()
		select {
		case <-r.done:
			t.Fatalf("the watch ended before polling long enough to tell: %d %s %s", r.code, r.out, r.errs)
		default:
		}
		if !closed {
			t.Errorf("polling with its file watcher open: opened %d, closed %d", w.opened.Load(), w.closed.Load())
		}
		r.wait(t, 15*time.Second)
		t.Logf("watch: %d %s", r.code, r.out)
	})
}

func TestALaneWritingContinuouslyWakesItsWaitABoundedNumberOfTimes(t *testing.T) {
	realTime(t, "the native watcher under a burst of writes: one wake per FileWakePauseS (the stat poll would bound it by its own poll)")
	eachBackend(t, func(t *testing.T, e *engine) {
		w := fileWakes(t, e, 60, 60, nil)
		e.lane("lane-a", "working")
		result := e.assign("lane-a", "")
		var reads atomic.Int32
		readSeen = func(path string) {
			if path == result {
				reads.Add(1)
			}
		}
		t.Cleanup(func() { readSeen = nil })
		r := e.background("wait", "lane-a", "--foreground", "--timeout-min", "0.1")
		w.stream(t, 0).quiet(t, 0)
		before := reads.Load()
		text := "Working.\n"
		const writes = 100
		start := time.Now()
		for range writes { // every 5 ms for 0.5 s, no RESULT line yet
			text += "one more line of progress\n"
			os.WriteFile(result, []byte(text), 0o644)
			// sleep fake: a lane writing its result file every 5 ms, the pace under test
			time.Sleep(5 * time.Millisecond)
		}
		streamed := time.Since(start)
		during := reads.Load() - before
		os.WriteFile(result, []byte(text+"RESULT: done\n"), 0o644)
		r.wait(t, 15*time.Second)
		// one wake per FileWakePauseS at most, plus the first and slack for a loaded machine
		bound := int32(streamed.Seconds()/FileWakePauseS) + 6
		t.Logf("%d writes in %v: %d result reads (bound %d)", writes, streamed, during, bound)
		if r.code != 0 || during == 0 || during > bound {
			t.Fatalf("%d result reads while it wrote %d times in %v, want 1..%d: %d %s %s", during, writes, streamed,
				bound, r.code, r.out, r.errs)
		}
	})
}
