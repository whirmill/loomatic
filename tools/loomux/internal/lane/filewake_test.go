package lane

// File events wake `wait` and `watch` (#148 P1), on the Rex and Herdr fakes in process: the event stream silent, the
// checkpoint backstop and the watch tick at 60 s, a lane's checkpoint, result, send or close is seen within ~2 s; a
// stat-poll or broken watcher leaves them on today's ticks; every watcher is closed once they end.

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
}

func (s *quietStream) Next(timeout float64) (*provider.Event, error) {
	s.mu.Lock()
	waker := s.waker
	s.mu.Unlock()
	var woken <-chan struct{}
	if waker != nil {
		woken = waker.C()
	}
	timer := time.NewTimer(seconds(max(0, timeout)))
	defer timer.Stop()
	select {
	case <-woken:
	case <-timer.C:
	}
	return nil, nil
}

func (s *quietStream) WakeOn(waker *provider.Waker) { s.mu.Lock(); s.waker = waker; s.mu.Unlock() }
func (s *quietStream) Follow([]string) bool {
	s.mu.Lock()
	s.follows = append(s.follows, time.Now())
	s.mu.Unlock()
	return true
}
func (s *quietStream) Close() { s.mu.Lock(); s.closed = true; s.mu.Unlock() }

func (s *quietStream) followed() []time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]time.Time{}, s.follows...)
}

// standIn is the stat poll standing in for a native watcher where this OS has none (Linux before the inotify
// backend): the wiring is the same.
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

// brokenWatcher is a native watcher whose watch broke.
type brokenWatcher struct{}

func (brokenWatcher) Mode() string                    { return "kqueue" }
func (brokenWatcher) Next(float64) shared.WatchResult { return shared.WatchBroken }
func (brokenWatcher) Close()                          {}

// wakes is a test's file-wake setup on engine e: its silent streams and the watchers opened and closed.
type wakes struct {
	mu             sync.Mutex
	streams        []*quietStream
	opened, closed atomic.Int32
}

// fileWakes makes e's streams silent, the checkpoint backstop and watch tick checkpoint and tick seconds, and the
// watchers open's (nil: this OS's, a stat poll standing in as native where it has no native one), counted.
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
	if open == nil {
		open = func(paths []string) fileWatcher {
			watcher := shared.NewFileWatcher(paths, false)
			if watcher.Mode() == "poll" {
				return standIn{watcher}
			}
			return watcher
		}
	}
	before := laneFileWatcher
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
	r := &ran{done: make(chan struct{})}
	go func() {
		r.code, r.out, r.errs = e.run(argv...)
		r.at = time.Now()
		close(r.done)
	}()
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
	eachBackend(t, func(t *testing.T, e *engine) {
		w := fileWakes(t, e, 60, 60, nil)
		pane := e.lane("lane-a", "working")
		e.assign("lane-a", "")
		log := e.statePath("lane-a", ".checkpoints")
		r := e.background("wait", "lane-a", "--foreground", "--timeout-min", "0.1")
		w.stream(t, 0)
		time.Sleep(200 * time.Millisecond)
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
	eachBackend(t, func(t *testing.T, e *engine) {
		w := fileWakes(t, e, 60, 60, nil)
		e.lane("lane-a", "working")
		result := e.assign("lane-a", "")
		r := e.background("wait", "lane-a", "--foreground", "--timeout-min", "0.1")
		w.stream(t, 0)
		time.Sleep(200 * time.Millisecond)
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
		w.stream(t, 0)
		time.Sleep(300 * time.Millisecond)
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
	eachBackend(t, func(t *testing.T, e *engine) {
		w := fileWakes(t, e, 60, 60, nil)
		e.lane("lane-a", "working")
		e.lane("lane-b", "working")
		e.assign("lane-a", "")
		e.assign("lane-b", "")
		archive, source := ArchiveDir(), LaneDir("lane-b")
		os.MkdirAll(archive, 0o700)
		r := e.background("watch", "lane-a", "lane-b", "--timeout-min", "0.08", "--foreground")
		stream := w.stream(t, 0)
		time.Sleep(300 * time.Millisecond)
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

// fallsBack is a wait on a checkpoint written at once whose watcher is open's: it is judged at the 2.5 s checkpoint
// backstop, not at the write.
func fallsBack(t *testing.T, open func([]string) fileWatcher) {
	eachBackend(t, func(t *testing.T, e *engine) {
		w := fileWakes(t, e, 2.5, 60, open)
		pane := e.lane("lane-a", "working")
		e.assign("lane-a", "")
		log := e.statePath("lane-a", ".checkpoints")
		r := e.background("wait", "lane-a", "--foreground", "--timeout-min", "0.2")
		w.stream(t, 0)
		wrote := time.Now()
		checkpoint(t, log, pane, "step one done")
		r.wait(t, 20*time.Second)
		elapsed := r.at.Sub(wrote)
		t.Logf("ended %v after the change", elapsed)
		if r.code != 4 || !strings.Contains(r.out, "step one done") ||
			elapsed < 1500*time.Millisecond || elapsed > 5*time.Second {
			t.Fatalf("%v: %d %s %s", elapsed, r.code, r.out, r.errs)
		}
		if w.opened.Load() == 0 || !w.allClosed() {
			t.Errorf("watchers opened %d, closed %d", w.opened.Load(), w.closed.Load())
		}
	})
}

func TestAStatPollWatcherLeavesTheWaitOnItsCheckpointBackstop(t *testing.T) {
	fallsBack(t, func(paths []string) fileWatcher { return shared.NewFileWatcher(paths, true) })
}

func TestABrokenWatcherLeavesTheWaitOnItsCheckpointBackstop(t *testing.T) {
	fallsBack(t, func([]string) fileWatcher { return brokenWatcher{} })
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
