package lane

// #444 PR 2, the review's findings on `lane watch --mine`: a lane still starting is not joined; a start forwarded
// from another machine's coordinator is never the caller's; a lane started (and sent to) after the watch's last look is
// named in its Re-arm line; a watch's first tracker holds a recent unanswered or unconfirmed send (a machine's watch
// started again); a remote lane's send --no-wait names the caller's wait or settling watch here, and a remote lane
// sent to while the watch delivered is re-armed; a fan-out's local child marks its --mine parent's marker settling;
// one outcome per machine; a machine's failed watch is reported; the stop handler's markers are read under stopMu;
// the help names --mine.

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// mineMarkerOf is the caller's --mine watch marker in this engine's state, with a live sleeper's pid (the watch).
func mineMarkerOf(t *testing.T, e *engine, settling bool) (string, int) {
	t.Helper()
	marker := filepath.Join(StateDir(), ".watch-mine", WatchPrefix+e.fake.Own+".pid")
	os.MkdirAll(filepath.Dir(marker), 0o755)
	pid := sleeperOn(t, "lane", "watch", "--mine", "--foreground")
	writeJSONFile(t, marker, jsonvalue.NewObject("pid", pid, "lane", "", "lanes", []any{}, "by", e.fake.Own,
		"mine", true, "panes", []any{e.fake.Own}))
	if settling {
		writeJSONFile(t, SettlingMarker(marker), jsonvalue.NewObject("pid", pid))
	}
	return marker, pid
}

// startedAt writes, at path (a start record's, taken before a run: statePath resets the context a run reads), the start
// record of a lane of the caller's, as a start that ended leaves it.
func startedAt(t *testing.T, e *engine, path string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	swapFile(t, path, []byte(jsonvalue.Dump(jsonvalue.NewObject("pane_id", "p-"+filepath.Base(filepath.Dir(path)),
		"kind", "claude", "cwd", e.base, "coordinator", e.fake.Own, "started", float64(time.Now().UnixNano())/1e9))))
}

// farLane is a pointer here to a lane of the caller's on box2.
func farLane(t *testing.T, e *engine, lane string) string {
	t.Helper()
	pointer := e.statePath(lane, pointerKind)
	os.MkdirAll(filepath.Dir(pointer), 0o755)
	writeJSONFile(t, pointer, jsonvalue.NewObject("machine", "box2", "backend", "herdr", "target", "box2",
		"pane_id", "w2:p2", "coordinator", e.fake.Own))
	return pointer
}

func TestAMineWatchJoinsALaneOnlyOnceItsStartIsDone(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		sentWorking(t, e, "lane-a")
		// lane-b's start, its harness not up: a startup dialog on its pane, its record still `starting`
		e.lane("lane-b", "blocked")
		logA, logB, startB, dirB := e.statePath("lane-a", ".log"), e.statePath("lane-b", ".log"),
			e.statePath("lane-b", ".lane"), LaneDir("lane-b")
		ready := readBytes(t, startB) // as the start leaves it once its harness is up
		e.updateStart("lane-b", func(data *jsonvalue.Object) { data.Set("starting", true) })
		aside := e.base + "/aside-b"
		if err := os.Rename(dirB, aside); err != nil {
			t.Fatal(err)
		}
		r := e.background("watch", "--mine", "--foreground", "--timeout-min", "0.15")
		if !waitUntil(5*time.Second, func() bool { return strings.Contains(fileText(logA), "watch armed lanes=lane-a ") }) {
			r.wait(t, 20*time.Second)
			t.Fatalf("the watch never armed: %d %s %s", r.code, r.out, r.errs)
		}
		if err := os.Rename(aside, dirB); err != nil { // its start record appears while the watch runs
			t.Fatal(err)
		}
		if !r.stillRunning(3 * time.Second) {
			t.Fatalf("it ended on a lane still starting: %d %s %s", r.code, r.out, r.errs)
		}
		early := strings.Contains(fileText(logB), "watch armed")
		swapFile(t, startB, ready) // its start is done, the dialog still there: now an outcome
		r.wait(t, 20*time.Second)
		if early || !strings.Contains(fileText(logB), "watch armed lanes=lane-a,lane-b ") ||
			!strings.Contains(r.out, "lane-b") || strings.Contains(r.out, "no event from") {
			t.Errorf("joined early %v: %d %s %s", early, r.code, r.out, r.errs)
		}
	})
}

func TestAMineWatchNeverTakesAStartForwardedFromAnotherMachinesCoordinator(t *testing.T) {
	osTest(t, "a real process stands for the caller's --mine watch (mineMarkerOf): lane reads its command line with ps")
	eachBackend(t, func(t *testing.T, e *engine) {
		// started here for a coordinator on other-box whose pane id is the same as the caller's here
		e.lane("lane-f", "idle")
		e.updateStart("lane-f", func(data *jsonvalue.Object) { data.Set("coordinator_machine", "other-box") })
		result := e.assign("lane-f", "")
		os.WriteFile(result, []byte("theirs\nRESULT: done\n"), 0o644)
		code, out, errs := e.run("watch", "--mine", "--foreground", "--timeout-min", "0.02")
		if code != 0 || !strings.Contains(out, "none of your lanes is open") || strings.Contains(out, "RESULT: done") {
			t.Errorf("watch: %d %s %s", code, out, errs)
		}
		mineMarkerOf(t, e, false)
		if running := MineCoverage("lane-f", e.fake.Own); running != nil {
			t.Errorf("a send --no-wait to it reads the caller's --mine watch: %+v", running)
		}
	})
}

func TestAMineWatchReArmsALaneStartedAfterItsLastLook(t *testing.T) {
	for _, far := range []bool{false, true} {
		t.Run(fmt.Sprintf("far=%v", far), func(t *testing.T) {
			eachBackendVirtual(t, func(t *testing.T, e *engine) {
				e.lane("lane-a", "idle")
				result := e.assign("lane-a", "")
				os.WriteFile(result, []byte("done\nRESULT: done\n"), 0o644)
				saved := afterWatch
				t.Cleanup(func() { afterWatch = saved })
				started, path := "lane-b", e.statePath("lane-b", ".lane")
				if far {
					started, path = "far-b", e.statePath("far-b", pointerKind)
				}
				afterWatch = func() { // started (and sent to) after the watch's last look, before it released
					if far {
						os.MkdirAll(filepath.Dir(path), 0o755)
						writeJSONFile(t, path, jsonvalue.NewObject("machine", "box2", "backend", "herdr", "target",
							"box2", "pane_id", "w2:p2", "coordinator", e.fake.Own))
						return
					}
					startedAt(t, e, path)
				}
				code, out, errs := e.run("watch", "--mine", "--foreground", "--timeout-min", "0.02")
				if code != 0 || !strings.Contains(out, "RESULT: done") || strings.Contains(out, "nothing left to watch") ||
					!strings.Contains(out, "\nRe-arm: lane watch --mine --timeout-min 0.02 (it follows every open lane of "+
						"yours, the ones you start next included; still to report: "+started+")") {
					t.Errorf("%d %s %s", code, out, errs)
				}
			})
		})
	}
}

// asMineGeneration makes the next watch run as a --mine watch's per-machine watch (hold: its envelope's hold_sends)
// on this machine, or as a plain watch's.
func asMineGeneration(t *testing.T, hold *bool) {
	t.Helper()
	saved := anyForwarded
	t.Cleanup(func() {
		anyForwarded = saved
		Forwarded, Overlay, ForwardResult = nil, "", nil
	})
	anyForwarded = func([]string) bool {
		Forwarded, Overlay, ForwardResult = &Envelope{Local: true, HoldSends: *hold}, t.TempDir(), jsonvalue.NewObject()
		return false
	}
}

func TestAMineWatchsMachineWatchStartedAgainHoldsAnUnansweredOrUnconfirmedSend(t *testing.T) {
	// a --mine watch's per-machine watch is a new `lane watch` each time a lane there starts or closes: its trackers
	// are first ones, armed on a send another watch saw begin
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		_, record, _, next := settledAndAside(t, e) // lane-a idle on its send before, settled and told
		hold := new(bool)
		asMineGeneration(t, hold)
		watch := func() (int, string, string) {
			return e.run("watch", "lane-a", "--foreground", "--timeout-min", "0.04")
		}
		*hold = true
		for _, submitted := range []any{nil, "unconfirmed"} {
			swapFile(t, record, withSubmitted(t, next, submitted))
			if code, out, errs := watch(); code != 0 || !strings.Contains(out, "no event from lane-a") ||
				strings.Contains(out, "settled") {
				t.Errorf("submitted %v: %d %s %s", submitted, code, out, errs)
			}
		}
		// a send made longer ago than its submission could still answer and resume: judged at once
		stale := jsonvalue.DecodeObject(string(withSubmitted(t, next, nil)))
		stale.Set("sent", float64(time.Now().Add(-time.Duration(SubmitMS+ResumeMS+5000)*time.Millisecond).UnixNano())/1e9)
		swapFile(t, record, []byte(jsonvalue.Dump(stale)))
		if code, out, errs := watch(); code != 0 || !strings.Contains(out, "settled") {
			t.Errorf("stale: %d %s %s", code, out, errs)
		}
		// any other watch judges the lane at its first look as it is
		*hold = false
		swapFile(t, record, withSubmitted(t, next, nil))
		if code, out, errs := watch(); code != 0 || !strings.Contains(out, "settled") {
			t.Errorf("a plain watch: %d %s %s", code, out, errs)
		}
	})
}

func TestAMineWatchsMachineWatchesAskForTheHoldInTheirEnvelope(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		e.lane("here-a", "idle")
		e.assign("here-a", "")
		farLane(t, e, "far-b")
		savedCall := fanOutCall
		t.Cleanup(func() { fanOutCall = savedCall })
		var mu sync.Mutex
		asked := map[bool]bool{}
		fanOutCall = func(target Target, command *Command, _ CallOptions) (*Answer, error) {
			mu.Lock()
			asked[target.Local] = command.HoldSends
			mu.Unlock()
			return &Answer{Code: 0, Stdout: "lane watch: CHECKPOINT", Trailer: jsonvalue.NewObject("rearm",
				stringsAny(command.Lanes))}, nil
		}
		if code, out, errs := e.run("watch", "--mine", "--foreground", "--timeout-min", "0.05"); code != 0 {
			t.Fatal(code, out, errs)
		}
		mu.Lock()
		defer mu.Unlock()
		if !asked[true] || !asked[false] {
			t.Errorf("hold_sends asked here %v, on box2 %v", asked[true], asked[false])
		}
	})
	// the envelope carries it, and only when asked: a target that does not know it reads the envelope as before
	for _, hold := range []bool{true, false} {
		data := envelopeOf(&Command{Argv: []string{"watch", "lane-a"}, HoldSends: hold}, Target{Label: "box2"},
			strings.Repeat("a", 32))
		envelope, err := ReadEnvelope([]byte(jsonvalue.Dump(data) + "\n"))
		if err != nil || envelope.HoldSends != hold || data.Truthy("hold_sends") != hold {
			t.Errorf("hold %v: %v %+v %s", hold, err, envelope, jsonvalue.Dump(data))
		}
	}
}

func TestARemoteSendNoWaitNamesTheCallersWaitOrSettlingWatchHere(t *testing.T) {
	osTest(t, "a real process stands for a wait or watch: lane reads its command line with ps")
	eachBackend(t, func(t *testing.T, e *engine) {
		farLane(t, e, "far-b")
		there := "Herdr lane far-b: sent (--no-wait). No wait is armed: lane wait far-b, or lane watch.\nmore"
		meta, _ := LaneMeta("far-b")
		pidPath, _ := WaitMarker(meta, e.fake.Own)
		if got := remoteCoverage("far-b", e.fake.Own, pidPath, there); got != there {
			t.Error("nothing armed here:", got)
		}
		marker, watcher := mineMarkerOf(t, e, true) // the caller's --mine watch here, settling
		want := fmt.Sprintf("Herdr lane far-b: sent (--no-wait). Your watch (pid %d) is delivering the outcome of the "+
			"send before and will wake you: when it does, re-arm with its Re-arm line (lane watch --mine follows "+
			"far-b).\nmore", watcher)
		if got := remoteCoverage("far-b", e.fake.Own, pidPath, there); got != want {
			t.Error("settling:", got)
		}
		os.Remove(SettlingMarker(marker))
		if got := remoteCoverage("far-b", e.fake.Own, pidPath, there); !strings.Contains(got,
			fmt.Sprintf(" Your watch (pid %d) carries on.\nmore", watcher)) {
			t.Error("carries on:", got)
		}
		os.Remove(marker)
		// the caller's own wait here on far-b (its forwarded wait follows the record's send there)
		waiter := sleeperOn(t, "lane", "wait", "far-b", "--foreground")
		writeJSONFile(t, pidPath, jsonvalue.NewObject("pid", waiter, "lane", "far-b"))
		if got := remoteCoverage("far-b", e.fake.Own, pidPath, there); !strings.Contains(got,
			fmt.Sprintf(" The armed wait (pid %d) carries on.\nmore", waiter)) || strings.Contains(got, "No wait is armed") {
			t.Error("the caller's wait:", got)
		}
	})
}

func TestAMineWatchOverMachinesReArmsARemoteLaneSentToWhileItsOutcomeCame(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		e.lane("here-a", "idle")
		e.assign("here-a", "")
		farLane(t, e, "far-b")
		NoteForwardedSend("far-b", "send-1") // the send box2's watch judges
		judged := SendKey(jsonvalue.NewObject("send_id", "send-1", "sent", 1.0, "submitted", "working"))
		savedCall := fanOutCall
		t.Cleanup(func() { fanOutCall = savedCall })
		sent := false
		fanOutCall = func(target Target, command *Command, _ CallOptions) (*Answer, error) {
			if target.Local {
				return &Answer{Code: 0, Stdout: "lane watch: here-a: CHECKPOINT", Trailer: jsonvalue.NewObject("rearm",
					[]any{"here-a"}, "settled", jsonvalue.NewObject())}, nil
			}
			if sent { // a send --no-wait to far-b while its outcome is on its way here
				NoteForwardedSend("far-b", "send-2")
			}
			return &Answer{Code: 0, Stdout: "lane watch: far-b: RESULT: done\nRe-arm: nothing left to watch",
				Trailer: jsonvalue.NewObject("rearm", []any{}, "settled", jsonvalue.NewObject("far-b", judged))}, nil
		}
		for _, sent = range []bool{false, true} {
			NoteForwardedSend("far-b", "send-1")
			code, out, errs := e.run("watch", "--mine", "--foreground", "--timeout-min", "1")
			want := "still to report: here-a)"
			if sent {
				want = "still to report: far-b, here-a)"
			}
			if code != 0 || !strings.HasSuffix(strings.TrimSpace(out), want) || strings.Count(out, "Re-arm:") != 1 {
				t.Errorf("sent %v: %d %s %s", sent, code, out, errs)
			}
		}
	})
}

func TestAFanOutsLocalChildMarksItsMineParentsMarkerSettling(t *testing.T) {
	osTest(t, "a real process stands for the parent's watch: lane reads its pid and command line (ps)")
	eachBackend(t, func(t *testing.T, e *engine) {
		e.lane("lane-a", "idle")
		result := e.assign("lane-a", "")
		os.WriteFile(result, []byte("done\nRESULT: done\n"), 0o644)
		own := e.fake.Own
		mine, _ := MineMarker(own)
		os.MkdirAll(filepath.Dir(mine), 0o755)
		parent := groupSleeper(t, "lane", "watch", "--mine", "--foreground")
		savedAny, savedAfter, savedParent := anyForwarded, afterWatch, parentPid
		t.Cleanup(func() {
			anyForwarded, afterWatch, parentPid = savedAny, savedAfter, savedParent
			Forwarded, Overlay, ForwardResult = nil, "", nil
		})
		parentPid = func() int { return parent.Process.Pid }
		var seen *jsonvalue.Object
		anyForwarded = func([]string) bool { // the watch runs as its --mine parent's local child from here on
			writeJSONFile(t, mine, jsonvalue.NewObject("pid", parent.Process.Pid, "lane", "", "lanes",
				[]any{"lane-a", "far-x"}, "by", own, "mine", true, "panes", []any{own}))
			Forwarded, Overlay, ForwardResult = &Envelope{Local: true}, t.TempDir(), jsonvalue.NewObject()
			return false
		}
		afterWatch = func() { seen = jsonvalue.ReadObject(SettlingMarker(mine)) } // before it releases
		code, out, errs := e.run("watch", "lane-a", "--foreground", "--timeout-min", "0.02")
		if code != 0 || !strings.Contains(out, "RESULT: done") {
			t.Fatal(code, out, errs)
		}
		if pid, _ := jsonvalue.Int(seen.Value("pid")); pid != int64(parent.Process.Pid) {
			t.Errorf("the --mine parent's marker while the child settled: %v", seen)
		}
	})
}

func TestSendNoWaitTrustsTheLanesSettlingMarkerOverTheSameMineWatchs(t *testing.T) {
	osTest(t, "a real process stands for the caller's --mine watch (mineMarkerOf): lane reads its command line with ps")
	eachBackend(t, func(t *testing.T, e *engine) {
		e.lane("lane-a", "idle")
		e.assign("lane-a", "")
		_, watcher := mineMarkerOf(t, e, false)
		meta, _ := LaneMeta("lane-a")
		marker, _ := WatchMarker(meta, e.fake.Own) // the same watch's marker of lane-a: settling
		writeJSONFile(t, marker, jsonvalue.NewObject("pid", watcher, "lane", "lane-a", "lanes", []any{"lane-a"},
			"by", e.fake.Own))
		writeJSONFile(t, SettlingMarker(marker), jsonvalue.NewObject("pid", watcher))
		code, out, errs := e.run("send", "lane-a", "more", "--no-wait")
		if code != 0 || strings.Contains(out, "carries on") || !strings.Contains(out, fmt.Sprintf("Your watch (pid %d) "+
			"is delivering the outcome of the send before", watcher)) {
			t.Errorf("%d %s %s", code, out, errs)
		}
	})
}

// mineFanOut runs a --mine watch over here-a (and the lanes named in start, started while it runs) and far-b on box2,
// each machine's watch answered by answer (its call's count on that machine, from 1, and its lanes).
func mineFanOut(t *testing.T, e *engine, answer func(local bool, call int, lanes []string) (*Answer, error),
	during func()) (int, string, string) {
	t.Helper()
	savedCall := fanOutCall
	t.Cleanup(func() { fanOutCall = savedCall })
	var here, there atomic.Int32
	// the test's own answers, each listed as it starts: a watch that ends (at its timeout, or a test that fails
	// early) leaves its machines' calls running. Not a WaitGroup: an Add from zero in a call the run spawned is not
	// ordered before the cleanup's Wait (the race detector says so).
	var answering sync.Mutex
	var answers []chan struct{}
	fanOutCall = func(target Target, command *Command, _ CallOptions) (*Answer, error) {
		answered := make(chan struct{})
		answering.Lock()
		answers = append(answers, answered)
		answering.Unlock()
		defer close(answered)
		count := &there
		if target.Local {
			count = &here
		}
		return answer(target.Local, int(count.Add(1)), command.Lanes)
	}
	if e.virtual { // before the run's own join (LIFO: after it): the answers it freed return before the bubble ends
		t.Cleanup(func() {
			e.released()
			answering.Lock() // the run joined: each call it made is listed (its collect gives up only once all block)
			started := slices.Clone(answers)
			answering.Unlock()
			for _, answered := range started {
				<-answered
			}
		})
	}
	r := e.background("watch", "--mine", "--foreground", "--timeout-min", "0.5")
	if during != nil {
		during()
	}
	r.wait(t, 40*time.Second)
	return r.code, r.out, r.errs
}

func TestAMineWatchOverMachinesReportsOneOutcomePerMachine(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		e.lane("here-a", "idle")
		e.assign("here-a", "")
		farLane(t, e, "far-b")
		startC := e.statePath("here-c", ".lane")
		second := make(chan struct{}) // the local watch started again with here-c
		answered := make(chan struct{})
		var once, again sync.Once
		restarted := func() { again.Do(func() { close(second) }) }
		answer := func() { once.Do(func() { close(answered) }) }
		e.unblock(restarted)
		e.unblock(answer)
		outcome := func() *Answer {
			return &Answer{Code: 0, Stdout: "lane watch: lane here-a: its result ends with 'RESULT: done'\nRe-arm: x",
				Trailer: jsonvalue.NewObject("rearm", []any{}, "settled", jsonvalue.NewObject())}
		}
		code, out, errs := mineFanOut(t, e, func(local bool, call int, lanes []string) (*Answer, error) {
			if !local {
				<-answered
				// sleep virtual: the other machine's watch ends later, on the bubble's clock
				time.Sleep(200 * time.Millisecond)
				return &Answer{Code: -15}, nil
			}
			if call == 1 { // stopped as it answers: it answers after its successor started
				<-second
				defer answer()
				return outcome(), nil
			}
			restarted()
			// sleep virtual: the restarted watch answers later, on the bubble's clock
			time.Sleep(100 * time.Millisecond)
			return outcome(), nil // the same undelivered outcome
		}, func() {
			time.Sleep(500 * time.Millisecond) // sleep virtual: a lane started while it runs, on the bubble's clock
			startedAt(t, e, startC)            // started while it runs: the local watch starts again
		})
		if code != 0 || strings.Count(out, "ends with 'RESULT: done'") != 1 || !strings.Contains(out, "here-c") {
			t.Errorf("%d %s %s", code, out, errs)
		}
	})
}

func TestAMineWatchOverMachinesReportsAMachinesFailedWatch(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		e.lane("here-a", "idle")
		e.assign("here-a", "")
		farLane(t, e, "far-b")
		failed := make(chan struct{})
		var once sync.Once
		fail := func() { once.Do(func() { close(failed) }) }
		e.unblock(fail)
		code, out, errs := mineFanOut(t, e, func(local bool, call int, lanes []string) (*Answer, error) {
			if !local { // a lane error there: exit 1, no re-arm in its trailer
				defer fail()
				return &Answer{Code: 1, Stderr: "lane watch: the multiplexer there failed\n",
					Trailer: jsonvalue.NewObject("interface", 1, "code", 1)}, nil
			}
			<-failed
			// sleep virtual: the other machine's watch ends later, on the bubble's clock
			time.Sleep(100 * time.Millisecond)
			return &Answer{Code: -15}, nil
		}, nil)
		if code != 1 || !strings.Contains(out, "lane watch on box2: the multiplexer there failed; its lanes (far-b) are "+
			"not watched") || !strings.Contains(out, "still to report: far-b, here-a)") {
			t.Errorf("%d %s %s", code, out, errs)
		}
	})
}

func TestAMineWatchsStopMarkersAreReadUnderItsLock(t *testing.T) {
	// run with -race: a --mine watch over machines changes its replacement markers (onSet) while its machines'
	// calls read them (stoppedWith, a stopped call's)
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		e.lane("here-a", "idle")
		e.assign("here-a", "")
		farLane(t, e, "far-b")
		startC := e.statePath("here-c", ".lane")
		stop := make(chan struct{})
		var stopped sync.Once
		halt := func() { stopped.Do(func() { close(stop) }) }
		e.unblock(halt)
		code, out, errs := mineFanOut(t, e, func(local bool, call int, lanes []string) (*Answer, error) {
			if local && call == 1 {
				for {
					select {
					case <-stop:
						return &Answer{Code: -15}, nil
					default:
						stoppedWith(-15)
						time.Sleep(5 * time.Millisecond) // sleep virtual: on the bubble's clock
					}
				}
			}
			<-stop
			if local { // stopped once box2's outcome came
				time.Sleep(300 * time.Millisecond) // sleep virtual: stopped later, on the bubble's clock
				return &Answer{Code: -15}, nil
			}
			return &Answer{Code: 0, Stdout: "lane watch: far-b: CHECKPOINT", Trailer: jsonvalue.NewObject("rearm",
				[]any{"far-b"})}, nil
		}, func() {
			time.Sleep(500 * time.Millisecond)  // sleep virtual: its markers change later, on the bubble's clock
			startedAt(t, e, startC)             // its markers change while the first local call reads them
			time.Sleep(2500 * time.Millisecond) // sleep virtual: halted later, on the bubble's clock
			halt()
		})
		if code != 0 || !strings.Contains(out, "far-b: CHECKPOINT") {
			t.Errorf("%d %s %s", code, out, errs)
		}
	})
}

func TestTheHelpNamesWatchMine(t *testing.T) {
	if !strings.Contains(Synopsis, "  lane watch  (<lane>... | --mine) ") {
		t.Error("lane help:", Synopsis)
	}
	if !strings.Contains(CommandHelp["watch"], "`watch --mine` follows every open lane whose coordinator is your pane") {
		t.Error("lane watch --help:", CommandHelp["watch"])
	}
}
