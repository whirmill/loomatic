package lane

// The in-process watch of test_lane_rex_stream.py (FewerCallsWatchRexTest): a watch's streams, rex calls and file reads
// on a fake clock against a spy rex.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

var watchedLanes = []string{"lane-a", "lane-b", "lane-c"}

var watchedBlocks = map[string]string{"lane-a": "block:01-a", "lane-b": "block:02-b", "lane-c": "block:03-c"}

type scriptAction struct {
	at     time.Time
	action func() (*provider.Event, error)
}

// scriptStream is a held event stream on the fake clock: at(second, action) runs the action when the clock reaches
// that second and returns its event (nil: no event); Next(timeout) moves the clock.
type scriptStream struct {
	clock   *fakeClock
	actions []scriptAction
	closed  bool
	waker   *provider.Waker
	blocks  []string
}

func (s *scriptStream) at(when time.Time, action func() (*provider.Event, error)) {
	s.actions = append(s.actions, scriptAction{when, action})
	sort.SliceStable(s.actions, func(i, j int) bool { return s.actions[i].at.Before(s.actions[j].at) })
}

func (s *scriptStream) Next(timeout float64) (*provider.Event, error) {
	end := s.clock.now.Add(seconds(max(0, timeout)))
	if len(s.actions) > 0 && !s.actions[0].at.After(end) {
		first := s.actions[0]
		s.actions = s.actions[1:]
		if first.at.After(s.clock.now) {
			s.clock.now = first.at
		}
		return first.action()
	}
	s.clock.now = end
	return nil, nil
}

func (s *scriptStream) Follow(blocks []string) bool  { s.blocks = blocks; return true }
func (s *scriptStream) WakeOn(waker *provider.Waker) { s.waker = waker }
func (s *scriptStream) Close()                       { s.closed = true }

func nothing(body func()) func() (*provider.Event, error) {
	return func() (*provider.Event, error) { body(); return nil, nil }
}

type rexWatch struct {
	t        *testing.T
	tmp      string
	stateDir string
	clock    *fakeClock
	startAt  time.Time
	mu       sync.Mutex // states and calls, written by a live test's lane goroutine
	states   map[string]string
	calls    [][]string
	reads    map[string]int
	opened   []*scriptStream
	script   *scriptStream
}

func newRexWatch(t *testing.T) *rexWatch {
	w := &rexWatch{t: t, tmp: t.TempDir(), clock: newFakeClock(), states: map[string]string{}, reads: map[string]int{}}
	w.tmp, _ = filepath.EvalSymlinks(w.tmp)
	w.startAt = w.clock.now
	w.stateDir = w.tmp + "/state/lane"
	os.MkdirAll(w.stateDir, 0o755)
	for _, block := range watchedBlocks {
		w.states[block] = "working"
	}
	t.Setenv("XDG_STATE_HOME", w.tmp+"/state")
	t.Setenv("LANE_REX", "/usr/bin/true")
	unsetenv(t, "LANE_FILE_BACKSTOP_S")
	resetCtx()
	loadConfig()
	LauncherBackend, Tool = "rex", "lane"
	provider.ForgetLooked()
	// These tests drive the Rex stream on a fake clock: a file wake (#148, its own tests in filewake_test.go) would race
	// the scripted lines on a real kernel's timing, so they run on the ticks and the stream alone (a stat-poll watcher
	// opens no wake). A test that wants the file wake sets laneFileWatcher itself.
	fileWatcherBefore := laneFileWatcher
	laneFileWatcher = func(paths []string) fileWatcher { return shared.NewFileWatcher(paths, true) }
	t.Cleanup(func() { laneFileWatcher = fileWatcherBefore })
	saved := []any{rexRunCall, rexJSONCall, rexStreamOf, laneNow, laneSleep, wakerWait}
	rexJSONCall = func(_ float64, _ bool, args ...string) (*jsonvalue.Object, error) { return w.answer(args) }
	rexRunCall = func(args []string, _ float64, _ bool, _ string, _ []string) (string, error) {
		w.calls = append(w.calls, args)
		return "", nil
	}
	rexStreamOf = func(panes []string, _ string) (provider.EventStream, error) {
		if w.script == nil {
			return nil, &eventsError{"no stream scripted"}
		}
		w.script.blocks = panes
		w.opened = append(w.opened, w.script)
		return w.script, nil
	}
	laneNow, laneSleep = w.clock.Now, w.clock.Sleep
	t.Cleanup(func() {
		rexRunCall, rexJSONCall = saved[0].(func([]string, float64, bool, string, []string) (string, error)),
			saved[1].(func(float64, bool, ...string) (*jsonvalue.Object, error))
		rexStreamOf = saved[2].(func([]string, string) (provider.EventStream, error))
		laneNow, laneSleep = saved[3].(func() time.Time), saved[4].(func(time.Duration))
		wakerWait = saved[5].(func(*provider.Waker, time.Duration) bool)
		readSeen = nil
		provider.ForgetLooked()
		resetCtx()
	})
	for _, lane := range watchedLanes {
		w.laneRecord(lane, watchedBlocks[lane])
		w.send(lane, 1.0)
	}
	return w
}

func (w *rexWatch) answer(args []string) (*jsonvalue.Object, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls = append(w.calls, args)
	var data any = map[string]any{}
	if len(args) > 1 && args[0] == "block" && args[1] == "call" && lastOf(args) == "program_status" {
		block := args[slices.Index(args, "-b")+1]
		data = map[string]any{"records": []any{map[string]any{"state": w.states[block], "app": "pi", "updated_at": rexStamp(1, 0)}}}
	} else if len(args) > 1 && args[0] == "block" && args[1] == "call" && lastOf(args) == "process" {
		data = map[string]any{"child": map[string]any{"pid": 10, "name": "python3"}, "foreground": map[string]any{"pid": 11, "name": "pi"}, "last_exit": nil}
	}
	raw, _ := json.Marshal(data)
	return jsonvalue.DecodeObject(string(raw)), nil
}

// countReads counts every read of a file the watch judges by, by its kind (.json, .lane, result, ...).
func (w *rexWatch) countReads() {
	readSeen = func(path string) {
		if !strings.HasPrefix(path, w.tmp+"/") {
			return
		}
		kind := filepath.Ext(path)
		if filepath.Base(filepath.Dir(path)) == ".meta" {
			kind = map[string]string{"lane.json": ".lane", "checkpoints": ".checkpoints", "log": ".log"}[filepath.Base(path)]
			if kind == "" {
				kind = filepath.Base(path)
			}
		} else if strings.HasPrefix(filepath.Base(path), "result-") {
			kind = "result"
		}
		w.reads[kind]++
	}
}

func (w *rexWatch) snapshot() map[string]int {
	copied := map[string]int{}
	for kind, count := range w.reads {
		copied[kind] = count
	}
	return copied
}

func (w *rexWatch) setState(block, state string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.states[block] = state
}

func (w *rexWatch) statusCalls() int {
	count := 0
	for _, call := range w.calls {
		if lastOf(call) == "program_status" {
			count++
		}
	}
	return count
}

func (w *rexWatch) resultOf(lane string) string { return w.tmp + "/result-" + lane + ".md" }

func (w *rexWatch) laneRecord(lane, block string) {
	os.MkdirAll(w.stateDir+"/"+lane+"/.meta", 0o755)
	writeJSONFile(w.t, w.stateDir+"/"+lane+"/.meta/lane.json", map[string]any{"backend": "rex", "pane_id": block, "tab_id": "window:01",
		"workspace_id": rexSession, "kind": "pi", "cwd": w.tmp, "coordinator": rexCaller, "started": 1.0, "generation": "gen-" + lane,
		"result_file": w.resultOf(lane)})
	os.WriteFile(w.resultOf(lane), []byte("Working on it.\n"), 0o644)
}

// send writes an assignment record as `send` does (a new send: a new tracker).
func (w *rexWatch) send(lane string, when float64) {
	assign(w.t, w.stateDir, lane, when, w.resultOf(lane), "send-"+jsonvalue.FormatG(when), nil)
}

// report is an action: the lane's harness reports state (a root report).
func (w *rexWatch) report(lane, state string) func() (*provider.Event, error) {
	return func() (*provider.Event, error) {
		w.setState(watchedBlocks[lane], state)
		return &provider.Event{Kind: "state", Panes: []string{watchedBlocks[lane]}, State: state, HasState: true}, nil
	}
}

// finishes is an action: the lane writes its RESULT: line and reports idle.
func (w *rexWatch) finishes(lane string) func() (*provider.Event, error) {
	return func() (*provider.Event, error) {
		os.WriteFile(w.resultOf(lane), []byte("Done.\nRESULT: done\n"), 0o644)
		return w.report(lane, "idle")()
	}
}

func (w *rexWatch) second(offset float64) time.Time { return w.startAt.Add(seconds(offset)) }

func (w *rexWatch) elapsed() float64 { return w.clock.now.Sub(w.startAt).Seconds() }

func (w *rexWatch) watch(lanes []string, minutes float64) (*Watch, string, int) {
	w.t.Helper()
	watch := NewWatch(lanes, minutes, DefaultCaller)
	message, code, err := watch.Run()
	if err != nil {
		w.t.Fatal(err)
	}
	return watch, message, code
}

func (w *rexWatch) String() string { return fmt.Sprint(w.calls) }
