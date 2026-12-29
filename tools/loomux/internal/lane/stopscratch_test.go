package lane

// A stopped wait or watch, forwarded or not, and its main flow (#570): a stop's cleanup runs on its own goroutine while
// the main flow still arms, so what the main flow writes after it stayed behind (a `cmd-*` scratch directory made again
// in the peer's .forwarded, its .remote-pid marker). A stop under way owns the process: nothing is written after it.

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

func TestAStoppedCommandsMainFlowMakesNothingItsCleanupRemoved(t *testing.T) {
	var look func()   // notes what is there now
	leave := func() { // where the main flow would go on, armed: the test needs no more of it
		look() // before the deferred release, which the process's exit would not run
		runtime.Goexit()
	}
	watch := func() {
		anyForwarded = func([]string) bool { leave(); return false }
		watchArmed(&WatchArgs{Lanes: []string{"lane-o"}, Foreground: true, TimeoutMin: 1}, []string{"lane-o"},
			map[string]bool{}, "", StatePath("lane-o", ".log"))
	}
	for _, c := range []struct {
		name  string
		local bool          // a command of this machine: no envelope, no scratch directory
		left  func() string // what the write would leave behind
		write func()
	}{
		{"a wait's pid marker", false, func() string { return Overlay }, func() {
			forwardWait = func(string, float64, bool, *string, *jsonvalue.Object) (string, int, *Pending) {
				leave()
				return "", 0, nil
			}
			waitArmed(&SendArgs{Command: "wait", Lane: "lane-o", Foreground: true, TimeoutMin: 1}, "default",
				jsonvalue.NewObject("machine", "box2"), &View{Target: "lane-o", Who: "default"}, jsonvalue.NewObject(), "", "",
				StatePath("lane-o", ".pid"), StatePath("lane-o", ".log"), true)
		}},
		{"a watch's pid marker", false, func() string { return StatePath("lane-o", ".watch") }, watch},
		{"a local watch's pid marker", true, func() string { marker, _ := WatchMarkerOf("lane-o"); return marker }, watch},
		{"a quota marker", false, func() string { return Overlay }, func() { WriteMarker("codex", "", nil) }},
		{"a held command's .remote-pid", false, func() string { return StatePath("lane-o", ".remote-pid") },
			func() { markRemote("lane-o", "wait") }},
		{"a settling marker", false, func() string { return SettlingMarker(StateDir() + "/w.pid") },
			func() { markSettling(StateDir()+"/w.pid", true) }},
		{"a parent's settling marker", false, func() string { return SettlingMarker(StateDir() + "/p.pid") },
			func() { markSettlingFor(StateDir()+"/p.pid", 9004243, true) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			lanes := stateDirFixture(t)
			dropStopHandlers(t)
			savedAwait, savedWait, savedAny, savedMarkers := awaitStop, forwardWait, anyForwarded, ReplacedMarkers
			t.Cleanup(func() {
				awaitStop, forwardWait, anyForwarded, ReplacedMarkers = savedAwait, savedWait, savedAny, savedMarkers
			})
			run := func() {
				done := make(chan struct{})
				go func() {
					defer close(done)
					c.write()
				}()
				<-done
			}
			scratch := lanes + "/.forwarded/cmd-1"
			if !c.local { // as ForwardedMain sets it up: without Forwarded a watch's marker is the local one
				Forwarded, Overlay = &Envelope{Caller: jsonvalue.NewObject("machine", "mac")}, scratch+"/state"
				os.MkdirAll(Overlay, 0o755)
			}
			left := c.left()
			if left == "" {
				t.Fatal("no path to look for")
			}
			awaited, leftMade, scratchMade := false, false, false
			look = func() { leftMade, scratchMade = leftMade || exists(left), scratchMade || exists(scratch) }
			awaitStop = func() { awaited = true; runtime.Goexit() }

			stopMu.Lock()
			Stopping = true // the stop handler owns the process from now on, and its cleanup has run
			stopMu.Unlock()
			forwardedCleanup(scratch, []string{"lane-o"})
			run()
			look()
			if leftMade || scratchMade {
				t.Errorf("the main flow wrote after the stop's cleanup: %s made again: %v, the scratch directory: %v",
					filepath.Base(left), leftMade, scratchMade)
			}
			if !awaited {
				t.Error("the main flow went on after the stop's cleanup, without awaiting the exit")
			}
		})
	}
}

func TestAStopWaitsForTheMainFlowsWriteUnderWay(t *testing.T) {
	ran := false
	unlessStopping(func() {
		ran = true
		if stopMu.TryLock() { // what a stop handler starts with
			stopMu.Unlock()
			t.Error("a stop could start, its cleanup with it, while the main flow writes")
		}
	})
	if !ran {
		t.Error("with no stop the write is made")
	}
	if !stopMu.TryLock() {
		t.Fatal("the write's end left the stops locked out")
	}
	stopMu.Unlock()
}
