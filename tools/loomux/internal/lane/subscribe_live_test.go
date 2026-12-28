package lane

// #551: a listener counts as an armed wait on its caller's lanes of this machine only while it is really alive (itself,
// its consumer, its caller's pane and the harness there: the same processes, by pid and start time), by one rule for
// `lane checkpoint`, `lane status`, the sends' coverage line, NoNetLine, the lane guard and the Stop guard, and never on
// a lane of another machine; it ends with any of those processes. On the Rex and Herdr fakes in process; replacing a
// listener and the scenes with real processes are in subscribe_process_test.go.

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// The processes of a marked listener: itself, its consumer, the pane's program and the harness in the pane.
var testMark = listenerMark{listener: liveProcess{9005001, 1000}, consumer: liveProcess{9005002, 900},
	pane: liveProcess{9004242, 800}, harness: liveProcess{9005003, 850}}

// marked leaves the marker of a listener of the caller's whose processes all run: its path.
func marked(t *testing.T, e *engine) string {
	t.Helper()
	e.statePath("lane-a", ".lane") // the engine's settings
	path, err := ListenerMarker(e.fake.Own)
	if err != nil {
		t.Fatal(err)
	}
	mark := testMark
	mark.who = e.fake.Own
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := mark.write(path); err != nil {
		t.Fatal(err)
	}
	e.ps.setRow(9005001, &processRow{9005002, 0, 0, 1000, "/home/u/.local/bin/lane subscribe --mine --json"})
	e.ps.setRow(9005002, &processRow{9004242, 0, 0, 900, "pi"})
	e.ps.setRow(9005003, &processRow{9004242, 0, 0, 850, "codex"})
	return path
}

func TestAListenerIsAnArmedWaitOnlyWhileItAndWhatItLivesByRun(t *testing.T) {
	eachStopScene(t, func(t *testing.T, s *stopScene) {
		pane := s.lane("lane-a", "working")
		s.assign("lane-a", "")
		farLane(t, s.engine, "far-b") // never covered by it: it only names that one
		s.lane("lane-o", "working")
		s.updateStart("lane-o", func(data *jsonvalue.Object) { data.Set("coordinator", "w7:p7") })
		own, log := s.fake.Own, s.statePath("lane-a", ".checkpoints")
		check := func(name string, armed bool) {
			t.Helper()
			for lane, want := range map[string]bool{"lane-a": armed, "far-b": false, "lane-o": false} {
				s.statePath(lane, ".lane")
				if got := []bool{WaitArmed(lane), AnyWait(lane) != nil, CallerWait(lane, own) != nil,
					MineCoverage(lane, own) != nil}; !reflect.DeepEqual(got, []bool{want, want, want, want}) {
					t.Errorf("%s, %s: WaitArmed, AnyWait, CallerWait, MineCoverage %v, want %v", name, lane, got, want)
				}
			}
			var guarded []string
			for _, item := range (&Guard{s.fake}).unwaitedLanes(own) {
				guarded = append(guarded, item.lane)
			}
			want, uncovered := "lane-a far-b", "far-b (on box2), lane-a:"
			if armed {
				want, uncovered = "far-b", "far-b (on box2):"
			}
			if strings.Join(guarded, " ") != want {
				t.Errorf("%s: the lane guard names %v, want %s", name, guarded, want)
			}
			s.fresh()
			if reason := s.stop(stopNow); !strings.Contains(reason, "lane(s) "+uncovered) {
				t.Errorf("%s: the Stop guard, want %q: %q", name, uncovered, reason)
			}
			os.Remove(log)
			back := inLanePane(t, s.engine, "lane-a", pane)
			code, out, errs := s.run("checkpoint", "news")
			back()
			if code != 0 || strings.Contains(out, "; a wait is armed on the lane: it wakes") != armed ||
				strings.Contains(out, "; no wait is armed on the lane") == armed {
				t.Errorf("%s: lane checkpoint: %d %s %s", name, code, out, errs)
			}
			os.Rename(LaneDir("far-b"), s.base+"/aside") // no machine is asked
			code, out, errs = s.run("status")
			os.Rename(s.base+"/aside", LaneDir("far-b"))
			if code != 0 || strings.Contains(out, "  working  wait armed") != armed ||
				strings.Contains(out, "listener of "+own+": alive (pid 9005001, read by pid 9005002)") != armed ||
				strings.Contains(out, "listener of ") != armed || strings.Contains(out, "listener of w7:p7") {
				t.Errorf("%s: lane status: %d %s %s", name, code, out, errs)
			}
		}
		check("none", false)
		path := marked(t, s.engine)
		content := string(readBytes(t, path))
		check("alive", true)
		row := func(pid int64) processRow { rows, _ := s.ps.rowsOf(pid); return rows[pid] }
		for name, pid := range map[string]int64{"the listener": 9005001, "its consumer": 9005002, "the pane's program": 9004242,
			"the harness": 9005003} {
			before := row(pid)
			s.ps.setRow(pid, nil)
			check(name+" ended", false)
			reused := before // the same command line, another process
			reused.since += startToleranceS + 1
			s.ps.setRow(pid, &reused)
			check(name+"'s pid reused", false)
			moved := before
			moved.since += startToleranceS
			s.ps.setRow(pid, &moved)
			check(name+"'s start time read a little off", true)
			s.ps.setRow(pid, &before)
		}
		listener := row(9005001)
		s.ps.setRow(9005001, &processRow{9005002, 0, 0, 1000, "lane watch lane-z --foreground"})
		check("its pid another command's", false)
		s.ps.setRow(9005001, &listener)
		for _, field := range []string{"started", "consumer", "pane", "harness"} {
			record := jsonvalue.DecodeObject(content)
			record.Delete(field)
			writeJSONFile(t, path, record)
			check("a marker without "+field, false)
		}
		os.WriteFile(path, []byte(content), 0o644)
		check("alive again", true)
		// a listener that ps cannot tell of covers nothing, and the Stop guard lets the stop through
		s.ps.deaf = true
		if s.statePath("lane-a", ".lane"); WaitArmed("lane-a") {
			t.Error("ps deaf: armed")
		}
		s.fresh()
		if reason := s.stop(stopNow); reason != "" {
			t.Error("ps deaf: the Stop guard blocked:", reason)
		}
		if _, ok := processRows(9005001); ok { // the guard's own process check, which panics here, is gone with it
			t.Error("ps deaf: it answered")
		}
	})
}

func TestAListenerCoversASendAStartAndAnEndedWatch(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		sentWorking(t, e, "lane-a")
		gap := "runs no hook on a lane's state"
		look := func(armed bool) {
			t.Helper()
			gapped := !armed && e.name == "rex"
			code, out, errs := e.run("send", "lane-a", "more", "--no-wait")
			if code != 0 || strings.Contains(out, " Your listener (pid 9005001) carries on.") != armed ||
				strings.Contains(out, " No wait is armed: ") == armed || strings.Contains(out, gap) != gapped {
				t.Errorf("armed %v: send: %d %s %s", armed, code, out, errs)
			}
			for _, ended := range [][]string{{"watch", "--mine"}, {"watch", "lane-a"}, {"wait", "lane-a"}} {
				code, out, errs := e.run(append(ended, "--foreground", "--timeout-min", "0.05")...)
				if code != 0 || !strings.Contains(out, "lane-a") || strings.Contains(out, gap) != gapped {
					t.Errorf("armed %v: %v: %d %s %s", armed, ended, code, out, errs)
				}
			}
			e.statePath("lane-a", ".lane")
			LauncherBackend = e.name
			if line := startGap("lane-a", false, false); (line != "") != gapped {
				t.Errorf("armed %v: start: %q", armed, line)
			}
		}
		look(false)
		marked(t, e)
		look(true)
		// a watch on a lane the listener only names, too: its gap stays
		farLane(t, e, "far-b")
		e.statePath("lane-a", ".lane")
		LauncherBackend, Caller, LeftWorking = e.name, e.fake.Own, true
		for names, want := range map[string]bool{"lane-a": false, "lane-a far-b": true, "far-b": true, "": true} {
			if line := watchGap("", strings.Fields(names)); (line != "") != (want && e.name == "rex") {
				t.Errorf("a watch on %q: %q", names, line)
			}
		}
	})
}

// A status row's `listener` says that its coordinator's pane has one, its `listened` that this one follows the lane: not
// an owner-facing lane, nor one on a machine it has no stream to, however another wait is armed on it (#553 review).
func TestAStatusRowSaysWhetherTheListenerFollowsItsLane(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		e.lane("lane-a", "working")
		e.lane("lane-u", "working")
		e.updateStart("lane-u", func(data *jsonvalue.Object) { data.Set("reports_to", ReportsToUser) })
		farLane(t, e, "far-b")
		saved := psCommand
		t.Cleanup(func() { psCommand = saved })
		psCommand = func(pid int64) (string, bool) { return "lane wait far-b --foreground", pid == 9004711 }
		writeJSONFile(t, e.statePath("far-b", ".pid"), jsonvalue.NewObject("pid", 9004711, "lane", "far-b"))
		look := func(alive bool) {
			t.Helper()
			code, out, errs := e.run("status", "--json")
			rows := rowsByLane(t, out)
			for lane, want := range map[string][]bool{"lane-a": {alive, alive}, "lane-u": {alive, false}, "far-b": {alive, false}} {
				row := rows[lane]
				if code != 0 || row == nil || (row["listener"] != nil) != want[0] || row["listened"] != want[1] {
					t.Errorf("alive %v: %s: %d %s: listener %v, listened %v, want %v", alive, lane, code, errs, row["listener"], row["listened"], want)
				}
			}
			if rows["far-b"]["wait_armed"] != true {
				t.Error("far-b's own wait is not seen")
			}
		}
		look(false)
		marked(t, e)
		look(true)
	})
}

// Beside a --mine watch that is delivering an outcome, the listener is what carries on.
func TestAListenerCarriesOnBesideASettlingWatch(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		sentWorking(t, e, "lane-a")
		marked(t, e)
		saved := psCommand
		t.Cleanup(func() { psCommand = saved })
		psCommand = func(pid int64) (string, bool) { return "lane watch --mine --foreground", pid == 9004711 }
		mine, _ := MineMarker(e.fake.Own)
		writeJSONFile(t, mine, jsonvalue.NewObject("pid", 9004711, "lane", "", "mine", true, "panes", []any{e.fake.Own}))
		for _, settling := range []bool{false, true} {
			if settling {
				markSettlingFor(mine, 9004711, true)
			}
			running := MineCoverage("lane-a", e.fake.Own)
			if running == nil || running.Listener != settling || running.Settling {
				t.Errorf("settling %v: %+v", settling, running)
			}
		}
	})
}

func TestARunningListenersMarkerNamesWhatItLivesByAndGoesWithIt(t *testing.T) {
	own, parent := int64(os.Getpid()), int64(os.Getppid())
	for _, end := range []string{"reader", "consumer", "no lane"} {
		t.Run(end, func(t *testing.T) {
			eachBackendVirtual(t, func(t *testing.T, e *engine) {
				fileWakes(t, e, 60, 60, nil)
				sentWorking(t, e, "lane-a")
				marker, _ := ListenerMarker(e.fake.Own)
				who, dir := e.fake.Own, LaneDir("lane-a")
				gone := make(chan struct{})
				var lived []liveProcess
				anyExited = func(processes ...liveProcess) <-chan struct{} { lived = processes; return gone }
				r := subscribed(t, e, nil)
				r.await(t, 1, "resync")
				want := &listenerMark{who, liveProcess{own, 1000}, liveProcess{parent, 900}, liveProcess{9004242, 800},
					liveProcess{parent, 900}}
				if got := readListener(marker, who); !reflect.DeepEqual(got, want) || !reflect.DeepEqual(lived,
					[]liveProcess{want.consumer, want.pane, want.harness}) {
					t.Errorf("marker %+v, want %+v; lives by %v", got, want, lived)
				}
				within := time.Second // at once, not at the next tick
				switch end {
				case "reader":
					r.leave()
				case "consumer":
					close(gone)
				default:
					os.Rename(dir, e.base+"/closed-a")
					within = time.Minute
				}
				r.wait(t, within)
				if ended := len(r.events("end")); r.code != 0 || r.errs != "" || exists(marker) || (ended == 1) != (end == "no lane") {
					t.Errorf("%d %q, marker left %v, %d end line(s)", r.code, r.errs, exists(marker), ended)
				}
			})
		})
	}
}

func TestAListenerNamesTheConsumerItIsGivenAndTheHarnessOfItsPane(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		who := e.fake.Own
		e.statePath("lane-a", ".lane")
		marker, _ := ListenerMarker(who)
		lock, _ := SubscribeLock(who)
		read := func(argv ...string) (int, string, *listenerMark) { // its marker as it writes its end line (no lane is open)
			t.Helper()
			var found *listenerMark
			reader := &reading{onWrite: func(toldEvent) error { found = readListener(marker, who); return nil }}
			saved := subscribeOut
			defer func() { subscribeOut = saved }()
			subscribeOut = func() io.Writer { return reader }
			code, _, errs := e.run(append([]string{"subscribe", "--mine", "--json"}, argv...)...)
			return code, errs, found
		}
		// a shell of the harness's own reads it: the harness is the one the pane's shell started
		e.ps.setRow(9006010, &processRow{9004242, 0, 0, 850, "agy"})
		e.ps.setRow(9006011, &processRow{9006010, 0, 0, 950, "sh -c lane subscribe --mine | cat"})
		if code, errs, mark := read("--consumer-pid", "9006011"); code != 0 || mark == nil ||
			mark.consumer != (liveProcess{9006011, 950}) || mark.harness != (liveProcess{9006010, 850}) {
			t.Errorf("a shell between: %d %s %+v", code, errs, mark)
		}
		// the pane's program is the harness itself
		if code, errs, mark := read("--consumer-pid", "9004242"); code != 0 || mark == nil || mark.harness != mark.pane {
			t.Errorf("the pane's program: %d %s %+v", code, errs, mark)
		}
		e.ps.setRow(9004242, &processRow{1, 0, 0, 800, "pi"}) // a harness the multiplexer started itself
		e.ps.setRow(9006012, &processRow{9006013, 0, 0, 950, "a loop of parents"})
		e.ps.setRow(9006013, &processRow{9006012, 0, 0, 950, "a loop of parents"})
		if code, errs, mark := read("--consumer-pid", "9006012"); code != 0 || mark == nil || mark.harness != mark.pane {
			t.Errorf("a loop: %d %s %+v", code, errs, mark)
		}
		// a shared app-server outside the pane: the pane's foreground program is the harness
		e.ps.setRow(9006001, &processRow{1, 0, 0, 700, "codex app-server"})
		e.ps.setRow(9006002, &processRow{9004242, 0, 0, 860, "codex"})
		e.ps.setRow(9004242, &processRow{1, 0, 9006002, 800, "zsh"})
		if code, errs, mark := read("--consumer-pid", "9006001"); code != 0 || mark == nil ||
			mark.consumer != (liveProcess{9006001, 700}) || mark.harness != (liveProcess{9006002, 860}) {
			t.Errorf("a consumer outside the pane: %d %s %+v", code, errs, mark)
		}
		// that group's leader ended: its oldest live process, never the pane's shell nor a shell
		e.ps.setRow(9006002, nil)
		e.ps.setRow(9006020, &processRow{9004242, 9006002, 9006002, 880, "node codex.js"})
		e.ps.setRow(9006021, &processRow{9004242, 9006002, 9006002, 870, "/usr/bin/codex"})
		e.ps.setRow(9006022, &processRow{9004242, 9006002, 9006002, 860, "-zsh"})
		if code, errs, mark := read("--consumer-pid", "9006001"); code != 0 || mark == nil || mark.harness != (liveProcess{9006021, 870}) {
			t.Errorf("a dead group leader: %d %s %+v", code, errs, mark)
		}
		e.ps.setRow(9006020, nil)
		e.ps.setRow(9006021, nil)
		// the pane's program is the harness itself, whatever its foreground group says
		for _, front := range []int64{9004242, -1, 0, 9006999} {
			e.ps.setRow(9004242, &processRow{1, 9004242, front, 800, "codex"})
			if code, errs, mark := read("--consumer-pid", "9006001"); code != 0 || mark == nil || mark.harness != mark.pane {
				t.Errorf("the harness is the pane's program, front %d: %d %s %+v", front, code, errs, mark)
			}
		}
		// only a program that outlives its harness is there: the next harness of that pane would look served
		os.Remove(lock)
		e.ps.setRow(9006030, &processRow{9004242, 9006030, 9006030, 860, "bash"})
		for _, item := range []struct {
			front   int64
			command string
		}{{9004242, "zsh"}, {-1, "zsh"}, {0, "-bash"}, {9006002, "/bin/zsh -l"}, {9006030, "zsh"}, {9006030, "codex"},
			{int64(os.Getpid()), "zsh"}, {9004242, "/usr/bin/login -fp u"}, {9004242, "/x/loomux --as=lane-runner lane-a -- codex"},
			{-1, ""}} {
			e.ps.setRow(9004242, &processRow{1, 9004242, item.front, 800, item.command})
			if code, errs, mark := read("--consumer-pid", "9006001"); code != 1 || mark != nil || exists(lock) ||
				!strings.Contains(errs, "refused: its consumer (pid 9006001) runs outside your pane ("+who+") and no harness is in that pane's foreground") {
				t.Errorf("no harness, front %d of %q: %d %s %+v", item.front, item.command, code, errs, mark)
			}
		}
		e.ps.setRow(9004242, &processRow{1, 0, 0, 800, "codex"})
		for _, item := range []struct {
			words  string
			code   int
			breaks func()
			argv   []string
		}{
			{"no process 9006666 (its consumer) runs", 1, nil, []string{"--consumer-pid", "9006666"}},
			{"--consumer-pid must be the pid", 2, nil, []string{"--consumer-pid", "1"}},
			{"--consumer-pid must be the pid", 2, nil, []string{"--consumer-pid=-4"}},
			{"no process 9004242 (the program of your pane " + who + ") runs", 1, func() { e.ps.setRow(9004242, nil) }, nil},
			{"ps does not answer", 1, func() { e.ps.deaf = true }, nil},
		} {
			if item.breaks != nil {
				item.breaks()
			}
			if code, errs, mark := read(item.argv...); code != item.code || !strings.Contains(errs, item.words) || mark != nil ||
				exists(lock) {
				t.Errorf("%v: %d %s (marker %+v, lock %v), want %d %q", item.argv, code, errs, mark, exists(lock), item.code,
					item.words)
			}
		}
	})
}

// The listener before it is told to stop, itself alone and once, and nothing starts before that one let its lock go; a
// marker whose pid is another process's by now names nobody to stop.
func TestAListenerWaitsForTheOneItReplacesAndStopsNoOtherProcess(t *testing.T) {
	osTest(t, "it takes a flock(2) lock")
	kill, bound := sysKill, subscribeReplaceS
	t.Cleanup(func() { sysKill, subscribeReplaceS = kill, bound })
	eachBackend(t, func(t *testing.T, e *engine) {
		marker := marked(t, e)
		lock, _ := SubscribeLock(e.fake.Own)
		_, release, err := claim(lock)
		if err != nil {
			t.Fatal(err)
		}
		var mu sync.Mutex
		var told []string
		held := true
		sysKill = func(pid int, sig syscall.Signal) error {
			mu.Lock()
			defer mu.Unlock()
			told = append(told, fmt.Sprint(pid, " ", sig))
			time.AfterFunc(200*time.Millisecond, func() {
				mu.Lock()
				defer mu.Unlock()
				held = false
				release()
			})
			return nil
		}
		looks := 0 // how often ps was asked of the marker's listener
		processRows = func(pids ...int64) (map[int64]processRow, bool) {
			if slices.Equal(pids, []int64{9005001}) {
				looks++
			}
			return e.ps.rowsOf(pids...)
		}
		live, _ := e.ps.rowsOf(9005001)
		reused := live[9005001]
		reused.since += startToleranceS + 1
		e.ps.setRow(9005001, &reused)
		subscribeReplaceS = 0.3
		if code, _, errs := e.run("subscribe", "--mine"); code != 1 || len(told) != 0 || !strings.Contains(errs, "did not end within") ||
			looks != 1 {
			t.Errorf("its pid another process's: %d %s, told %v, looked at %d times", code, errs, told, looks)
		}
		looks = 0
		e.ps.failing(9005001)
		if code, _, errs := e.run("subscribe", "--mine"); code != 1 || len(told) != 0 || looks != 1 {
			t.Errorf("ps silent: %d %s, told %v, looked at %d times", code, errs, told, looks)
		}
		e.ps.failing(0)
		// its holder writes its marker only later: looked at again once that changed
		looks, subscribeReplaceS = 0, 10
		time.AfterFunc(100*time.Millisecond, func() {
			mark := testMark
			mark.who, mark.listener = e.fake.Own, liveProcess{9005001, reused.since}
			mark.write(marker)
		})
		early := false
		reader := &reading{onWrite: func(toldEvent) error { mu.Lock(); defer mu.Unlock(); early = early || held; return nil }}
		saved := subscribeOut
		defer func() { subscribeOut = saved }()
		subscribeOut = func() io.Writer { return reader }
		code, _, errs := e.run("subscribe", "--mine", "--json")
		mu.Lock()
		defer mu.Unlock()
		if code != 0 || early || looks != 2 || len(reader.events("end")) != 1 || !reflect.DeepEqual(told, []string{fmt.Sprint(9005001, " ", syscall.SIGTERM)}) {
			t.Errorf("%d %s: before the lock was let go %v, told %v, looked at %d times", code, errs, early, told, looks)
		}
	})
}

// One that ended between the look and the watch on it, its pid another process's by now: nobody would report its end. A
// ps that does not answer then cannot say it did not.
func TestAListenerIsRefusedWhenItsConsumerEndedAsItStarted(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		sentWorking(t, e, "lane-a")
		marker, _ := ListenerMarker(e.fake.Own)
		saved := subscribeClosed // one that ran after all would find its reader gone, not wait for ever
		t.Cleanup(func() { subscribeClosed = saved })
		closed := make(chan struct{})
		close(closed)
		subscribeClosed = func(io.Writer) <-chan struct{} { return closed }
		for name, breaks := range map[string]func(consumer int64){
			"ps silent": func(int64) { e.ps.deaf = true },
			"ended":     func(consumer int64) { e.ps.setRow(consumer, &processRow{1, 0, 0, 2000, "another"}) }} {
			e.ps.deaf = false
			e.ps.setRow(int64(os.Getppid()), &processRow{9004242, 0, 0, 900, "harness"})
			anyExited = func(processes ...liveProcess) <-chan struct{} {
				breaks(processes[0].pid)
				return make(chan struct{})
			}
			if code, out, errs := e.run("subscribe", "--mine"); code != 1 || out != "" || exists(marker) ||
				!strings.Contains(errs, "ended meanwhile, or ps does not answer; nothing was started") {
				t.Errorf("%s: %d %q %q", name, code, out, errs)
			}
		}
	})
}

func TestAProcessesEndIsReportedByTheOS(t *testing.T) {
	osTest(t, "a real child process and the OS's event of its end")
	child := func() (*exec.Cmd, func()) {
		command := exec.Command("cat")
		input, _ := command.StdinPipe()
		if err := command.Start(); err != nil {
			t.Fatal(err)
		}
		return command, func() { input.Close() }
	}
	polled := pidIdentity
	t.Cleanup(func() { pidIdentity = polled })
	pidIdentity = func(any) (bool, string) { t.Error("polled"); return false, "" }
	stays, endStays := child()
	ends, end := child()
	gone := watchExits(liveProcess{pid: int64(stays.Process.Pid)}, liveProcess{pid: int64(ends.Process.Pid)})
	select {
	case <-gone:
		t.Fatal("reported while both run")
	case <-time.After(200 * time.Millisecond):
	}
	end() // not waited for: a zombie has ended
	select {
	case <-gone:
	case <-time.After(10 * time.Second):
		t.Fatal("its end not reported")
	}
	ends.Wait()
	select {
	case <-watchExits(liveProcess{pid: int64(ends.Process.Pid)}):
	case <-time.After(10 * time.Second):
		t.Error("a process already gone not reported")
	}
	endStays()
	stays.Wait()
}

func TestAProcessesEndIsPolledForWhereTheOSReportsNone(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		saved, native := pidIdentity, exitWait
		t.Cleanup(func() { pidIdentity, exitWait = saved, native })
		at := func(epoch int64) string { return time.Unix(epoch, 0).UTC().Format(shared.LstartFormat) }
		for name, wait := range map[string]func() bool{"no event": nil, "an event that failed": func() bool { return false }} {
			exitWait = func(int) func() bool { return wait }
			for end, last := range map[string]func() (bool, string){
				"ended":      func() (bool, string) { return false, "" },
				"pid reused": func() (bool, string) { return true, at(5000) }} {
				start := time.Now()
				pidIdentity = func(any) (bool, string) {
					switch age := time.Since(start); {
					case age < time.Minute:
						return true, at(1000 + int64(age/time.Second)%2) // read a little off now and then
					case age < 2*time.Minute:
						return true, "" // ps cannot tell: no end
					}
					return last()
				}
				select {
				case <-watchExits(liveProcess{77, 1000}):
				case <-time.After(10 * time.Minute):
					t.Fatalf("%s, %s: never reported", name, end)
				}
				if took := time.Since(start); took < 2*time.Minute || took > 2*time.Minute+seconds(2*ConsumerPollS) {
					t.Errorf("%s, %s: reported after %v", name, end, took)
				}
			}
		}
	})
}

// The process that was verified is the one waited for: one that got its pid before the first poll is another. Each is
// watched once, however many roles it has.
func TestTheVerifiedProcessIsWatchedOnce(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		saved, native := pidIdentity, exitWait
		t.Cleanup(func() { pidIdentity, exitWait = saved, native })
		pidIdentity = func(any) (bool, string) { return true, time.Unix(5000, 0).UTC().Format(shared.LstartFormat) }
		exitWait = func(int) func() bool { return nil }
		select {
		case <-watchExits(liveProcess{77, 1000}):
		case <-time.After(time.Minute):
			t.Error("its pid another process's before the first poll: never reported")
		}
		var opened []int
		end := make(chan struct{})
		exitWait = func(pid int) func() bool {
			opened = append(opened, pid)
			return func() bool { <-end; return true }
		}
		gone := watchExits(liveProcess{77, 1000}, liveProcess{78, 1000}, liveProcess{77, 1000})
		if !slices.Equal(opened, []int{77, 78}) {
			t.Errorf("watched %v", opened)
		}
		close(end)
		<-gone
	})
}

func TestProcessRowsReadPs(t *testing.T) {
	osTest(t, "ps on this machine's processes")
	own, parent := int64(os.Getpid()), int64(os.Getppid())
	_, text := shared.PidIdentity(own)
	epoch, _ := shared.ParseLstart(text)
	for _, pids := range [][]int64{nil, {own, parent}, {parent}} {
		rows, ok := psRows(pids...)
		if !ok || rows[own].parent != parent || !(liveProcess{own, epoch}).in(rows) || rows[own].command == "" ||
			rows[parent].since == 0 || pids != nil && len(rows) != 2 {
			t.Errorf("%v: %v %+v (started %d)", pids, ok, rows[own], epoch)
		}
	}
	listing := "  12   1  12  14 Ss   Sat Dec 26 21:52:31 2026 lane subscribe  --mine\n" +
		"  13  12  12  -1 Z    Sat Dec 26 21:52:31 2026 [lane] <defunct>\nnot a row\n" +
		"  14  12  14   - S+   Mon Jan  5 01:02:03 2026 pi\n"
	at := func(day time.Month, date, hour, minute, second int) int64 {
		return time.Date(2026, day, date, hour, minute, second, 0, time.UTC).Unix()
	}
	want := map[int64]processRow{12: {1, 12, 14, at(12, 26, 21, 52, 31), "lane subscribe --mine"}, 14: {12, 14, 0,
		at(1, 5, 1, 2, 3), "pi"}}
	if got := parseRows(listing); !reflect.DeepEqual(got, want) {
		t.Errorf("%+v, want %+v", got, want)
	}
}
