package lane

// tools/mux/tests/lane/test_lane_watch.py, part 3: the engine in process: delivery order at both sites, and a lane
// closed (archived) by another process or by this one while a watch or wait runs.

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tests/gokit"
)

// inProcess is the suite's engine(): this test's state directory and caller in this process, the fake Herdr on
// PATH, own_group a no-op; the seams restored at cleanup.
func inProcess(t *testing.T) *herdrWatchWake {
	w := newWatchDelivery(t)
	for _, entry := range []string{"XDG_STATE_HOME=" + w.base + "/state", "HERDR_PANE_ID=w1:p7", "PATH=" + gokit.SystemPath(w.bin),
		"FAKE_STATE_DIR=" + w.fakeStates, "HERDR_SOCKET_PATH=" + w.base + "/no-herdr.sock", "LANE_IDLE_GRACE_S=600"} {
		key, value, _ := strings.Cut(entry, "=")
		t.Setenv(key, value)
	}
	for _, key := range []string{"CODEX_THREAD_ID", "CLAUDE_CODE_SESSION_ID", "LOOMATIC_LANE", "REX_BLOCK", "LOOMUX_BACKEND"} {
		unsetenv(t, key)
	}
	setConstants(t, map[string]any{"mux_lane.config.WATCH_POLL_S": 0.1})
	resetCtx()
	loadConfig()
	saved := []any{ownGroup, commitDelivery, watchLanes, waitMessage, stopExit}
	ownGroup = func() {}
	t.Cleanup(func() {
		ownGroup, commitDelivery = saved[0].(func()), saved[1].(func(bool, bool))
		watchLanes = saved[2].(func([]string, float64) (string, int, error))
		waitMessage = saved[3].(func(string, float64, string, bool, bool, *jsonvalue.Object, *View) string)
		stopExit = saved[4].(func(int))
		resetCtx()
	})
	return w
}

// spyWriter runs onWrite before each write (the Python test's spied print).
type spyWriter struct {
	onWrite func()
	buf     bytes.Buffer
}

func (s *spyWriter) Write(data []byte) (int, error) { s.onWrite(); return s.buf.Write(data) }

func (w *herdrWatchWake) runHere(spy *spyWriter, argv ...string) int {
	keptOut, keptErr := stdout, stderr
	var errs bytes.Buffer
	stdout, stderr = &bytes.Buffer{}, &errs
	if spy != nil {
		stdout = spy
	}
	defer func() { stdout, stderr = keptOut, keptErr }()
	code := Main(argv, "herdr")
	if code != 0 {
		w.t.Logf("stderr: %s", errs.String())
	}
	return code
}

func TestDeliveryOrderSpiesBothSites(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (inProcess)")
	w := inProcess(t)
	for _, site := range [][]string{{"lane-wl", "watch"}, {"lane-tl", "wait"}} {
		lane := site[0]
		path := w.base + "/" + lane + ".md"
		w.watchLane(lane, path, "idle")
		os.WriteFile(path, []byte("RESULT: done\n"), 0o644)
		var order []string
		spy := &spyWriter{onWrite: func() {
			order = append(order, "print")
			if w.delivered(lane) != nil {
				t.Errorf("%s: delivered before its print", site[1])
			}
		}}
		commitDelivery = func(delivered, announced bool) {
			order = append(order, fmt.Sprintf("commit:%v", delivered))
			Commit(delivered, announced)
		}
		if code := w.runHere(spy, site[1], lane, "--foreground", "--timeout-min", "0.1"); code != 0 || strings.Join(order, ",") != "print,commit:true" ||
			w.delivered(lane) != digestOf(t, path) {
			t.Errorf("%s: %d %v", site[1], code, order)
		}
	}
}

// closedElsewhere is another process's `lane close`: the lane's directory renamed into the archive; with reopen, a
// later start's fresh directory of the name. The archive's path.
func (w *herdrWatchWake) closedElsewhere(lane string, reopen bool) string {
	archived := w.dir + "/.archive/" + lane + "-elsewhere"
	os.MkdirAll(filepath.Dir(archived), 0o755)
	os.Rename(w.dir+"/"+lane, archived)
	if reopen {
		w.watchLane(lane, "", "working")
	}
	return archived
}

func TestAWatchNeverWritesIntoALaneAnotherProcessClosedMeanwhile(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (inProcess)")
	w := inProcess(t)
	w.watchLane("lane-a", "", "working")
	w.watchLane("lane-b", "", "working")
	archives := map[string]string{}
	watchLanes = func([]string, float64) (string, int, error) {
		archives["lane-a"] = w.closedElsewhere("lane-a", false)
		archives["lane-b"] = w.closedElsewhere("lane-b", true)
		return "late watch outcome", 0, nil
	}
	if code := w.runHere(nil, "watch", "lane-a", "lane-b", "--foreground", "--timeout-min", "0.1"); code != 0 {
		t.Fatal(code)
	}
	if lexists(w.dir+"/lane-a") || strings.Contains(fileText(w.dir+"/lane-b/.meta/log"), "late watch outcome") {
		t.Fatal("written into a closed lane")
	}
	for lane, archived := range archives {
		if !strings.Contains(fileText(archived+"/.meta/log"), "watch armed lanes=lane-a,lane-b") {
			t.Error(lane)
		}
	}
}

func TestAWaitNeverWritesIntoALaneAnotherProcessClosedMeanwhile(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (inProcess)")
	w := inProcess(t)
	for _, reopen := range []bool{false, true} {
		lane := map[bool]string{false: "lane-c", true: "lane-r"}[reopen]
		w.watchLane(lane, w.base+"/"+lane+".md", "working")
		waitMessage = func(string, float64, string, bool, bool, *jsonvalue.Object, *View) string {
			w.closedElsewhere(lane, reopen)
			return "late wait outcome"
		}
		if code := w.runHere(nil, "wait", lane, "--foreground", "--timeout-min", "0.1"); code != 0 {
			t.Fatal(code)
		}
		if reopen && strings.Contains(fileText(w.dir+"/"+lane+"/.meta/log"), "late wait outcome") || !reopen && lexists(w.dir+"/"+lane) {
			t.Errorf("reopen %v: written into a closed lane", reopen)
		}
	}
}

func TestAWaitAfterOneThisProcessArchivedWritesIntoTheLaneReopenedSince(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (inProcess)")
	w := inProcess(t)
	w.watchLane("lane-x", "", "working")
	archived, err := archive(t, "lane-x", "first")
	if err != nil || archived == "" {
		t.Fatal(err)
	}
	w.watchLane("lane-x", "", "working")
	waitMessage = func(string, float64, string, bool, bool, *jsonvalue.Object, *View) string {
		return "the reopened lane's outcome"
	}
	if code := w.runHere(nil, "wait", "lane-x", "--foreground", "--timeout-min", "0.1"); code != 0 {
		t.Fatal(code)
	}
	markers, _ := filepath.Glob(w.dir + "/lane-x/.meta/wait-*.pid")
	if !strings.Contains(fileText(w.dir+"/lane-x/.meta/log"), "the reopened lane's outcome") ||
		strings.Contains(fileText(archived+"/.meta/log"), "the reopened lane's outcome") || len(markers) != 0 {
		t.Error(markers)
	}
}

type stoppedExit struct{ code int }

func TestAWaitStoppedAfterItsCloseOnDoneArchivedTheLaneStopsInTheArchive(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (inProcess)")
	w := inProcess(t)
	w.watchLane("lane-s", w.base+"/lane-s.md", "idle")
	var archives []string
	waitMessage = func(string, float64, string, bool, bool, *jsonvalue.Object, *View) string {
		archived, _ := archive(t, "lane-s", "stopped")
		archives = append(archives, archived)
		stopMu.Lock()
		handler := stopHandlers[len(stopHandlers)-1]
		stopMu.Unlock()
		handler.run(syscall.SIGTERM) // the SIGTERM handler, as the signal would run it
		return "never reached"
	}
	stopExit = func(code int) { panic(stoppedExit{code}) }
	func() {
		defer func() {
			if _, ok := recover().(stoppedExit); !ok {
				t.Fatal("the stop handler did not exit")
			}
		}()
		w.runHere(nil, "wait", "lane-s", "--foreground", "--timeout-min", "0.1", "--close-on-done")
	}()
	markers, _ := filepath.Glob(archives[0] + "/.meta/wait-*.pid")
	if len(archives) != 1 || lexists(w.dir+"/lane-s") || !strings.Contains(fileText(archives[0]+"/.meta/log"), "stopped by SIGTERM") || len(markers) != 0 {
		t.Error(archives, markers)
	}
}
