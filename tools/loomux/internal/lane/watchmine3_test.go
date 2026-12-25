package lane

// #444 PR 2, the re-review's findings on `lane watch --mine`: a forwarded wait re-arms a lane sent to while its answer
// came back; a fan-out's local child stopped clears the settling marks it made on its --mine parent's markers; a --mine
// watch writes its own marker before a joined lane's, and every lane marker it keeps names every lane it follows; a
// --mine watch over machines ending with no outcome covers no send while its machines' watches end; a lane dropped as
// gone there is not named again in its Re-arm line.

import (
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

func TestAForwardedWaitReArmsALaneSentToWhileItsAnswerCameBack(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		farLane(t, e, "far-b")
		saved := forwardWait
		t.Cleanup(func() { forwardWait = saved })
		rearm := "lane far-b was sent to while this wait delivered the outcome above: re-arm with"
		outcome := "Herdr lane far-b: its result ends with 'RESULT: done'"
		for _, c := range []struct {
			name, armed, during, delivered, shown string
			rearmed                               int
		}{
			{"nothing sent since", "send-1", "", "send-1", outcome, 0},
			// a send --no-wait to far-b once box2's wait released, while its answer is on its way here
			{"sent while its answer came", "send-1", "send-2", "send-1", outcome, 1},
			{"its machine's line", "send-1", "send-2", "send-1", outcome + "\nHerdr " + rearm + " lane wait far-b.", 1},
			{"followed there", "send-0", "send-1", "send-1", outcome, 0}, // box2's wait followed the send: its outcome came
			// a send made on box2 itself (none forwarded from here since the wait armed): its outcome is the wait's
			{"sent there", "send-1", "", "send-9", outcome, 0},
		} {
			forwardWait = func(lane string, _ float64, _ bool, _ *string, remote *jsonvalue.Object) (string, int,
				*Pending) {
				if c.during != "" {
					NoteForwardedSend(lane, c.during)
				}
				row := jsonvalue.NewObject("target", lane, "who", Caller, "send_id", c.delivered, "sent", 1.0, "where", nil,
					"kind", "result", "fields", jsonvalue.NewObject())
				answer := &Answer{Code: 0, Stdout: c.shown + "\n", Trailer: jsonvalue.NewObject("deliveries", []any{row})}
				return c.shown, 0, &Pending{answer, []string{lane}, remote, false, Caller}
			}
			NoteForwardedSend("far-b", c.armed) // the last send forwarded as the wait arms
			code, out, errs := e.run("wait", "far-b", "--foreground", "--timeout-min", "0.1")
			if code != 0 || !strings.Contains(out, "RESULT: done") || strings.Count(out, rearm) != c.rearmed {
				t.Errorf("%s: %d %s %s", c.name, code, out, errs)
			}
		}
	})
}

// dropStopHandlers puts the stop handlers back as they are now once the test ends (a stop handler run in process
// never reaches its restore).
func dropStopHandlers(t *testing.T) {
	stopMu.Lock()
	count := len(stopHandlers)
	stopMu.Unlock()
	t.Cleanup(func() {
		stopMu.Lock()
		defer stopMu.Unlock()
		stopHandlers = stopHandlers[:count]
		stopInstalled = count > 0
		if !stopInstalled && stopChannel != nil {
			signal.Stop(stopChannel)
			signal.Reset(StopSignals...)
			close(stopChannel)
			stopChannel = nil
		}
	})
}

func TestAFanOutsLocalChildStoppedClearsTheSettlingMarksItMadeOnItsMineParent(t *testing.T) {
	osTest(t, "a real process stands for the parent's watch: lane reads its pid and command line (ps)")
	eachBackend(t, func(t *testing.T, e *engine) {
		e.lane("lane-a", "idle")
		result := e.assign("lane-a", "")
		os.WriteFile(result, []byte("done\nRESULT: done\n"), 0o644)
		own := e.fake.Own
		mine, _ := MineMarker(own)
		os.MkdirAll(filepath.Dir(mine), 0o755)
		parent := groupSleeper(t, "lane", "watch", "--mine", "--foreground")
		savedAny, savedAfter, savedParent, savedExit := anyForwarded, afterWatch, parentPid, watchStopExit
		t.Cleanup(func() {
			anyForwarded, afterWatch, parentPid, watchStopExit = savedAny, savedAfter, savedParent, savedExit
			Forwarded, Overlay, ForwardResult = nil, "", nil
		})
		dropStopHandlers(t)
		parentPid = func() int { return parent.Process.Pid }
		anyForwarded = func([]string) bool { // the watch runs as its --mine parent's local child from here on
			writeJSONFile(t, mine, jsonvalue.NewObject("pid", parent.Process.Pid, "lane", "", "lanes",
				[]any{"lane-a", "far-x"}, "by", own, "mine", true, "panes", []any{own}))
			Forwarded, Overlay, ForwardResult = &Envelope{Local: true}, t.TempDir(), jsonvalue.NewObject()
			return false
		}
		var seen *jsonvalue.Object
		afterWatch = func() { // it settled (its parent's marker marked), then its parent stops it: started again
			seen = jsonvalue.ReadObject(SettlingMarker(mine))
			stopMu.Lock()
			handler := stopHandlers[len(stopHandlers)-1]
			stopMu.Unlock()
			handler.run(syscall.SIGTERM) // the SIGTERM handler, as the signal would run it
		}
		watchStopExit = func(code int) { panic(stoppedExit{code}) }
		var out string
		func() {
			defer func() {
				if _, ok := recover().(stoppedExit); !ok {
					t.Fatal("the stop handler did not exit")
				}
			}()
			_, out, _ = e.run("watch", "lane-a", "--foreground", "--timeout-min", "0.02")
		}()
		if pid, _ := jsonvalue.Int(seen.Value("pid")); pid != int64(parent.Process.Pid) {
			t.Fatalf("the --mine parent's marker while the child settled: %v", seen)
		}
		if exists(SettlingMarker(mine)) || !exists(mine) {
			t.Errorf("the --mine parent's settling mark stays after its child was stopped: %s %s",
				fileText(SettlingMarker(mine)), out)
		}
	})
}

func TestAMineWatchWritesItsOwnMarkerFirstAndEveryLanesAsItJoinsOne(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		sentWorking(t, e, "lane-a")
		sentWorking(t, e, "lane-b")
		logB, dirB := e.statePath("lane-b", ".log"), LaneDir("lane-b")
		startB := StatePath("lane-b", ".lane")
		mine, _ := MineMarker(e.fake.Own)
		metaA, _ := LaneMeta("lane-a")
		markerA, _ := WatchMarker(metaA, e.fake.Own)
		metaB, _ := LaneMeta("lane-b")
		markerB, _ := WatchMarker(metaB, e.fake.Own)
		aside := e.base + "/aside-b"
		if err := os.Rename(dirB, aside); err != nil {
			t.Fatal(err)
		}
		lanesIn := func(path string) []string {
			data, err := os.ReadFile(path)
			if err != nil {
				return nil
			}
			return append([]string{}, jsonvalue.Strings(jsonvalue.DecodeObject(string(data)).Value("lanes"))...)
		}
		var mu sync.Mutex
		var behind []string // lane-b's marker read naming it while the --mine marker did not yet
		saved := readSeen
		t.Cleanup(func() { readSeen = saved })
		readSeen = func(path string) {
			if path != startB || !exists(markerB) {
				return
			}
			// (a marker gone: the watch released, its own first)
			if lanes := lanesIn(mine); lanes != nil && !contains(lanes, "lane-b") {
				mu.Lock()
				behind = append(behind, strings.Join(lanes, ","))
				mu.Unlock()
			}
		}
		r := e.background("watch", "--mine", "--foreground", "--timeout-min", "0.15")
		if !waitUntil(5*time.Second, func() bool { return exists(markerA) && exists(mine) }) {
			r.wait(t, 20*time.Second)
			t.Fatalf("the watch never armed: %d %s %s", r.code, r.out, r.errs)
		}
		if err := os.Rename(aside, dirB); err != nil { // lane-b's start appears while the watch runs
			t.Fatal(err)
		}
		joined := waitUntil(10*time.Second, func() bool {
			return strings.Contains(fileText(logB), "watch armed lanes=lane-a,lane-b ")
		})
		time.Sleep(200 * time.Millisecond) // sleep virtual: after the join, on the bubble's clock
		keptA := lanesIn(markerA)
		r.wait(t, 30*time.Second)
		readSeen = saved
		mu.Lock()
		defer mu.Unlock()
		if !joined || len(behind) > 0 || strings.Join(keptA, ",") != "lane-a,lane-b" {
			t.Errorf("joined %v; lane-b's marker ahead of the --mine marker %v; lane-a's marker lists %v: %d %s %s",
				joined, behind, keptA, r.code, r.out, r.errs)
		}
	})
}

func TestAMineWatchOverMachinesEndingWithNoOutcomeCoversNoSendWhileItsMachinesEnd(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		e.lane("here-a", "idle")
		e.assign("here-a", "")
		pointer := farLane(t, e, "far-b")
		dirA := LaneDir("here-a")
		mine, _ := MineMarker(e.fake.Own)
		release := make(chan struct{})
		var once sync.Once
		free := func() { once.Do(func() { close(release) }) }
		e.unblock(free)
		var gathered bool
		code, out, errs := mineFanOut(t, e, func(local bool, call int, lanes []string) (*Answer, error) {
			<-release // its machine's watch ends slowly once stopped
			return &Answer{Code: -15}, nil
		}, func() {
			if !waitUntil(10*time.Second, func() bool { return exists(mine) }) {
				free()
				return
			}
			time.Sleep(300 * time.Millisecond) // sleep virtual: before both lanes close, on the bubble's clock
			os.Rename(dirA, e.base+"/aside-a") // both lanes closed: none of the caller's is open
			os.Remove(pointer)
			gathered = waitUntil(10*time.Second, func() bool {
				return !exists(mine) || len(jsonvalue.Strings(readJSON(mine).Value("lanes"))) == 0
			})
			// sleep virtual: its machines' watches still end, on the bubble's clock
			time.Sleep(500 * time.Millisecond) // its machines' watches still end
			if exists(mine) {
				t.Errorf("its marker stays while its machines' watches end: %s", fileText(mine))
			}
			free()
		})
		if !gathered || code != 0 || !strings.Contains(out, "none of your lanes is open any more") {
			t.Errorf("gathered %v: %d %s %s", gathered, code, out, errs)
		}
	})
}

func TestAMineWatchOverMachinesNeverReArmsALaneDroppedAsGoneThere(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		e.lane("here-a", "idle")
		e.assign("here-a", "")
		farLane(t, e, "far-b") // closed on box2 by hand: its pointer here stays
		gone := make(chan struct{})
		var once sync.Once
		leave := func() { once.Do(func() { close(gone) }) }
		e.unblock(leave)
		code, out, errs := mineFanOut(t, e, func(local bool, call int, lanes []string) (*Answer, error) {
			if !local { // box2's watch: no lane of its left there
				defer leave()
				return &Answer{Code: 0, Stdout: "lane watch: far-b: no such lane here\n",
					Trailer: jsonvalue.NewObject("interface", 1, "code", 0)}, nil
			}
			<-gone
			time.Sleep(300 * time.Millisecond) // sleep virtual: the other machine answers later, on the bubble's clock
			return &Answer{Code: 0, Stdout: "lane watch: lane here-a: its result ends with 'RESULT: done'\nRe-arm: x",
				Trailer: jsonvalue.NewObject("rearm", []any{}, "settled", jsonvalue.NewObject())}, nil
		}, nil)
		if code != 0 || !strings.Contains(out, "far-b: no such lane here") || strings.Contains(out, "still to report") ||
			!strings.Contains(out, "Re-arm: nothing left to watch") {
			t.Errorf("%d %s %s", code, out, errs)
		}
	})
}
