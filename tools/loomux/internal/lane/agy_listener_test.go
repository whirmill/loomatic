package lane

// #555, #592: an agy session's own listener, which `lane start` ensures: it pushes each event that asks something of the
// caller into the conversation that started it, moves the cursor only once agentapi took it, and is kept by a supervisor,
// one per pane and conversation. In process, on the Rex and Herdr fakes; the scene with real processes is in
// agy_listener_process_test.go.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// agyValues are what agy gives its commands: none of it may be written anywhere.
var agyValues = map[string]string{"ANTIGRAVITY_CONVERSATION_ID": "conv-5d21c7aa", "ANTIGRAVITY_LS_ADDRESS": "127.0.0.1:45871",
	"ANTIGRAVITY_CSRF_TOKEN": "csrf-0f3e9b7712"}

// agySent are the messages pushed so far.
type agySent struct {
	mu       sync.Mutex
	messages []string
	fails    error // what every push answers
}

func (s *agySent) all() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.messages)
}

func (s *agySent) failing(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fails = err
}

// await waits for n messages.
func (s *agySent) await(t *testing.T, n int) []string {
	t.Helper()
	if !waitUntil(20*time.Minute, func() bool { return len(s.all()) >= n }) {
		t.Fatalf("%d message(s) never came: %q", n, s.all())
	}
	return s.all()
}

// inAgy makes e's caller a command that agy runs, and takes what is pushed.
func inAgy(t *testing.T, e *engine) *agySent {
	t.Helper()
	for name, value := range agyValues {
		t.Setenv(name, value)
	}
	e.ps.setRow(int64(os.Getppid()), &processRow{9004242, 0, 0, 900, "/home/u/.local/bin/agy --dangerously-skip-permissions"})
	gone := make(chan struct{})
	anyExited = func(...liveProcess) <-chan struct{} { return gone } // restored with the engine's
	e.unblock(func() { close(gone) })
	sent, saved := &agySent{}, sendAgy
	t.Cleanup(func() { sendAgy = saved })
	sendAgy = func(conversation, message string) error {
		if conversation != agyValues[agyConversation] {
			t.Errorf("pushed to %q", conversation)
		}
		sent.mu.Lock()
		defer sent.mu.Unlock()
		sent.messages = append(sent.messages, message)
		return sent.fails
	}
	return sent
}

// inAgyProcess is the stand-in agy's process: the parent of the test's own.
func inAgyProcess() liveProcess { return liveProcess{int64(os.Getppid()), 900} }

// agyRecorded makes generation the current one of the caller's pane, for conversation in the stand-in agy.
func agyRecorded(t *testing.T, e *engine, conversation, generation string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(agyKept.recordPath(e.fake.Own)), 0o755)
	if err := agyKept.write(e.fake.Own, keptRecord{serves: keptFor(conversation, inAgyProcess()), generation: generation}); err != nil {
		t.Fatal(err)
	}
}

// agyListens is the command line of the stand-in agy's listener, recorded as generation g-1.
func agyListens(more ...string) []string {
	return append([]string{"subscribe", "--mine", "--agy", "--consumer-pid", fmt.Sprint(os.Getppid()), "--generation", "g-1"}, more...)
}

// agyRan is a listener run that is to end by itself: one that does not fails the test.
func agyRan(t *testing.T, e *engine, argv ...string) (int, string, string) {
	t.Helper()
	r := e.background(argv...)
	r.wait(t, 20*time.Minute)
	return r.code, r.out, r.errs
}

// noAgyValue fails when one of agy's values is in text, or in a file below the state directory.
func noAgyValue(t *testing.T, state, text string) {
	t.Helper()
	look := func(where, text string) {
		for name, value := range agyValues {
			if strings.Contains(text, value) {
				t.Errorf("%s holds the value of %s: %q", where, name, text)
			}
		}
	}
	look("the output", text)
	files := 0
	filepath.WalkDir(state, func(path string, entry os.DirEntry, err error) error {
		look("a file's name", path)
		if err == nil && entry.Type().IsRegular() {
			files++
			look(path, fileText(path))
		}
		return nil
	})
	if files == 0 {
		t.Errorf("no file below %s was read", state)
	}
}

func TestAnAgyListenerPushesEachEventAndMovesItsCursorOnlyThen(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		sent := inAgy(t, e)
		pane, result := sentWorking(t, e, "lane-a")
		agyRecorded(t, e, agyValues[agyConversation], "g-1")
		log, cursor, dir := e.statePath("lane-a", ".checkpoints"), cursorFile(e, "lane-a"), LaneDir("lane-a")
		marker, _ := ListenerMarker(e.fake.Own)
		sent.failing(errors.New("agy agentapi exit 3: busy"))
		r := e.background(agyListens()...)
		if !waitUntil(time.Minute, func() bool { return exists(marker) }) {
			t.Fatal("it is not up")
		}
		if mark := readListener(marker, e.fake.Own); mark == nil || mark.consumer != inAgyProcess() {
			t.Errorf("its consumer is not its agy: %+v", mark)
		}
		time.Sleep(time.Minute) // sleep virtual: its resync, all told, is behind it
		if got := sent.all(); len(got) != 0 {
			t.Errorf("a seen line was pushed: %q", got)
		}
		checkpoint(t, log, pane, "one")
		r.wait(t, time.Minute)
		if r.code != 1 || r.out != "" || !strings.Contains(r.errs, "agy agentapi exit 3: busy") || toldLog(cursor) != 0 {
			t.Errorf("a push that failed: %d %q %q, cursor %d", r.code, r.out, r.errs, toldLog(cursor))
		}
		untold := sent.all()
		sent.failing(nil)
		r = e.background(agyListens()...)
		got := sent.await(t, 3) // its resync, one untold, then the event again
		if got[2] != untold[0] || !strings.HasPrefix(got[2], agyEventHead+"\n"+EventMark+" checkpoint id=") ||
			!strings.HasSuffix(got[2], ` text="one" next: lane checkpoints lane-a`) {
			t.Errorf("told again: %q, before %q", got, untold)
		}
		os.WriteFile(result, []byte("done\nRESULT: done\n"), 0o644)
		if got = sent.await(t, 4); !strings.Contains(got[3], " result id=") {
			t.Errorf("the result: %q", got[3])
		}
		// a run still going is read only once it ended (r.wait): its fields are written by its own goroutine (#618)
		if !r.stillRunning(time.Minute) {
			t.Errorf("after them: ended %d %q, cursor %d", r.code, r.errs, toldLog(cursor))
		} else if toldLog(cursor) != 1 {
			t.Errorf("after them: cursor %d", toldLog(cursor))
		}
		if log := fileText(agyKept.logPath(e.fake.Own)); !strings.Contains(log, "pushed lane-a.") || strings.Contains(log, `"one"`) {
			t.Errorf("its log: %q", log)
		}
		noAgyValue(t, StateDir(), "")      // the live state: the lane's files and the listener's marker
		os.Rename(dir, e.base+"/closed-a") // its last lane closes
		r.wait(t, time.Minute)
		noAgyValue(t, StateDir(), r.out+r.errs) // and what it printed, read once it ended
		if r.code != 0 || r.errs != "" || r.out != "" || len(sent.all()) != 4 {
			t.Errorf("its lanes over: %d %q %q, pushed %q", r.code, r.out, r.errs, sent.all())
		}
	})
}

func TestAStartFromAgyEnsuresOneListenerPerConversation(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks, own, fails := e.logins(), e.fake.Own, ""
		inAgy(t, e)
		argvs, envs := supervisorsOf(t, e, agyKept, inAgyProcess(), &fails)
		command := fmt.Sprintf("subscribe --mine --agy --consumer-pid %d --as %s --supervise", os.Getppid(), own)
		start := func(name string, up bool, says string, starts int) {
			t.Helper()
			code, out, errs := e.start(checks, name, "--kind", "claude")
			if code != 0 || strings.Count(out, "agy listener: ") != 1 || !strings.Contains(out, "agy listener: "+says) || len(*argvs) != starts {
				t.Errorf("%s: %d %s %s: started %q, want %d and %q", name, code, out, errs, *argvs, starts, says)
			}
			if strings.Contains(out, "lane send "+name+" --brief --no-wait (your listener tells you its events)") != up ||
				up && strings.Contains(out, "runs no hook on a lane's state") || strings.Contains(out, "codex") {
				t.Errorf("%s, listener %v: %s", name, up, out)
			}
			noAgyValue(t, StateDir(), out+errs+strings.Join(*argvs, " "))
		}
		start("lane-a", true, fmt.Sprintf("started (pid %d): it sends your lanes' events to this conversation; it ends with this agy "+
			"or your last lane, or by `kill %d`\n", listenerPID, supervisor), 1)
		if (*argvs)[0] != command {
			t.Errorf("started %q, want %q", (*argvs)[0], command)
		}
		for name, value := range agyValues { // inherited, and only so
			if !slices.Contains((*envs)[0], name+"="+value) {
				t.Errorf("its environment lacks %s", name)
			}
		}
		start("lane-b", true, fmt.Sprintf("alive (pid %d)\n", listenerPID), 1)
		if _, out, _ := e.run("status"); !strings.Contains(out, fmt.Sprintf("listener of %s: alive (pid %d, read by pid %d)", own,
			listenerPID, os.Getppid())) || !strings.Contains(out, fmt.Sprintf("it sends their events to that pane's agy conversation "+
			"(`kill %d`, its supervisor, stops it)", supervisor)) {
			t.Errorf("status: %s", out)
		}
		first := agyKept.record(own)
		t.Setenv(agyConversation, "conv-another-1") // /new in the same agy
		start("lane-c", true, "started", 2)
		if now := agyKept.record(own); now.serves == first.serves || now.generation == first.generation ||
			now.supervisor != (liveProcess{supervisor, 1090}) {
			t.Errorf("the pane's record: %+v, before %+v", now, first)
		}
		t.Setenv(agyConversation, agyValues[agyConversation]) // and back
		start("lane-d", true, "started", 3)
		e.ps.setRow(listenerPID, &processRow{1, listenerPID, -1, 1100, "/x/bin/lane subscribe --mine --agy"}) // an earlier version's
		e.ps.setRow(supervisor, nil)
		start("lane-e", true, "started", 4)
		marker, _ := ListenerMarker(own)
		os.Remove(marker)
		e.ps.setRow(supervisor, nil)
		fails = "listener ended (exit 1): lane subscribe: refused: no such pane"
		start("lane-f", false, "none (it ended: ", 5)
		if code, out, _ := e.start(checks, "lane-g", "--kind", "claude"); code != 0 || !strings.Contains(out, fails+"; log ") ||
			!strings.Contains(out, "): wait for your lanes with lane watch --mine --foreground in an async run_command, again after each event\n") {
			t.Errorf("it names no other wait: %d %s", code, out)
		}
	})
}

// A start from another harness's session, or from an agy that is not in its pane, starts none and touches no record of the
// pane; the same command as before `lane start` ensured it says what it finds and starts at most that one.
func TestAnAgyListenerIsOnlyForAnAgyInItsOwnPane(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks, fails := e.logins(), ""
		inAgy(t, e)
		argvs, _ := supervisorsOf(t, e, agyKept, inAgyProcess(), &fails)
		agy := int64(os.Getppid())
		row := func(command string, parent int64) func() {
			return func() { e.ps.setRow(agy, &processRow{parent, 0, 0, 900, command}) }
		}
		for index, item := range []struct {
			name   string
			change func()
			says   string // "" for nothing
		}{
			{"no variable of agy's", func() { os.Unsetenv(agyConversation) }, ""},
			{"no conversation's name", func() { t.Setenv(agyConversation, "--as-user") }, "ANTIGRAVITY_CONVERSATION_ID names no conversation"},
			{"a Claude that agy started", row("/home/u/.local/bin/claude", 9006400), ""},
			{"a Codex that agy started", row("node /opt/bin/codex --no-daemon", 9006400), ""},
			{"a managed Pi that agy started", row(managedPi, 9006400), ""},
			{"a managed Pi that inherited them", row(managedPi, 9004242), ""},
			{"a Pi under node with a flag", row("node --no-warnings /opt/bin/pi", 9006400), ""},
			{"a shell that inherited them", row("-zsh", 9004242), "no agy runs above this command"},
			{"an agy elsewhere", row("agy", 1), fmt.Sprintf("your agy (pid %d) does not run in the pane named as yours (%s)", agy, e.fake.Own)},
		} {
			t.Setenv(agyConversation, agyValues[agyConversation])
			row("agy", 9004242)()
			e.ps.setRow(9006400, &processRow{9004242, 0, 0, 850, "agy"})
			item.change()
			code, out, errs := e.start(checks, fmt.Sprint("lane-", index), "--kind", "claude")
			if code != 0 || strings.Contains(out, "agy listener: ") != (item.says != "") || !strings.Contains(out, item.says) ||
				item.says != "" && !strings.Contains(out, "agy listener: none started ("+item.says) ||
				len(*argvs) != 0 || exists(agyKept.recordPath(e.fake.Own)) {
				t.Errorf("%s: %d %s %s: started %q", item.name, code, out, errs, *argvs)
			}
			code, out, errs = e.run("subscribe", "--mine", "--agy")
			if code != 1 || len(*argvs) != 0 || (item.says == "") != strings.Contains(errs, "refused: no agy session runs this command") ||
				!strings.Contains(out, item.says) {
				t.Errorf("%s, asked for: %d %q %q: started %q", item.name, code, out, errs, *argvs)
			}
		}
		row("agy", 9004242)()
		if code, out, errs := e.run("subscribe", "--mine", "--agy", "--as", "w9:p9"); code != 1 || out != "" || len(*argvs) != 0 ||
			!strings.Contains(errs, "refused: a listener for another caller's pane (w9:p9; yours: "+e.fake.Own+")") ||
			exists(agyKept.recordPath(e.fake.Own)) {
			t.Errorf("asked for another pane's: %d %q %q: started %q", code, out, errs, *argvs)
		}
		for _, says := range []string{"agy listener: started (pid ", "agy listener: alive (pid "} {
			if code, out, errs := e.run("subscribe", "--mine", "--agy"); code != 0 || errs != "" || !strings.HasPrefix(out, says) ||
				len(*argvs) != 1 {
				t.Errorf("asked for: %d %q %q: started %q", code, out, errs, *argvs)
			}
			if code, out, errs := e.run("subscribe", "--mine", "--agy", "--as", e.fake.Own); code != 0 || errs != "" ||
				!strings.HasPrefix(out, "agy listener: alive (pid ") || len(*argvs) != 1 {
				t.Errorf("asked for by its own name: %d %q %q: started %q", code, out, errs, *argvs)
			}
		}
	})
}

func TestAnAgyListenerThatCannotServeIsRefused(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		sent := inAgy(t, e)
		sentWorking(t, e, "lane-a")
		agyRecorded(t, e, agyValues[agyConversation], "g-1")
		marker, _ := ListenerMarker(e.fake.Own)
		check := func(why string) {
			t.Helper()
			code, out, errs := agyRan(t, e, agyListens()...)
			if code != 1 || out != "" || !(keptRun{code: code, stderr: errs}).refused() || !strings.Contains(errs, why) {
				t.Errorf("want %q: %d %q %q", why, code, out, errs)
			}
			if exists(marker) || len(sent.all()) != 0 {
				t.Errorf("%s: it started: %q", why, sent.all())
			}
			noAgyValue(t, StateDir(), errs)
		}
		for _, id := range []string{"", "--as-user", "a b"} {
			t.Setenv(agyConversation, id)
			check("ANTIGRAVITY_CONVERSATION_ID names no conversation here")
		}
		t.Setenv(agyConversation, agyValues[agyConversation])
		e.ps.deaf = true
		check("ps does not answer")
		e.ps.deaf = false
		e.ps.setRow(9004242, nil)
		check("no process 9004242 (the program of your pane")
		for _, item := range []struct{ argv, says string }{
			{"--json", "--json is of what a listener writes"}, {"--codex-thread t-1", "--codex-thread is a Codex listener's"},
			{"--generation g-1", "need --consumer-pid"}, {"--supervise", "need --consumer-pid"}, {"--consumer-pid 1", "must be the pid"},
			{"--consumer-pid 77", "needs --generation"}, {"--consumer-pid 77 --generation g-1 --supervise", "--supervise needs --as"},
		} {
			if code, _, errs := agyRan(t, e, append([]string{"subscribe", "--mine", "--agy"}, strings.Fields(item.argv)...)...); code != 2 ||
				!strings.Contains(errs, item.says) {
				t.Errorf("%s: %d %q", item.argv, code, errs)
			}
		}
		if code, _, errs := e.run("subscribe", "--agy"); code != 2 || !strings.Contains(errs, "subscribe takes --mine") {
			t.Errorf("no --mine: %d %q", code, errs)
		}
	})
}

// Its supervisor restarts it as Codex's does, so many times, and says so once in the conversation, else as a notification;
// superseded by another conversation's it starts none.
func TestAnAgyListenersSupervisorRestartsItABoundedNumberOfTimes(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		sent := inAgy(t, e)
		saved := runKeptListener
		t.Cleanup(func() { runKeptListener = saved })
		ran, during := 0, func() {}
		runKeptListener = func(string) keptRun {
			ran++
			during()
			return keptRun{1, "lane subscribe: " + strings.Repeat("x", 370) + " " + agyValues["ANTIGRAVITY_CSRF_TOKEN"] + "\n", 0}
		}
		supervise := func(runs int) time.Duration {
			t.Helper()
			ran = 0
			agyRecorded(t, e, agyValues[agyConversation], "g-1")
			began := time.Now()
			_, out, errs := e.run(agyListens("--as", e.fake.Own, "--supervise")...)
			if ran != runs || out != "" || errs != "" {
				t.Errorf("ran %d times, want %d: %q %q", ran, runs, out, errs)
			}
			noAgyValue(t, StateDir(), strings.Join(sent.all(), " "))
			return time.Since(began).Truncate(time.Second)
		}
		if took := supervise(keeperRestarts + 1); took != (1+2+4+8+16+32+60+60)*time.Second {
			t.Errorf("it gave up after %v", took)
		}
		if got := sent.all(); len(got) != 1 || !strings.HasPrefix(got[0], "[lane listener] From a program, not the user: the listener of "+
			"your lanes stopped (failed 9 times in a row: ") || !strings.Contains(got[0], "until your next lane start; wait for your lanes with "+
			"lane watch --mine --foreground") {
			t.Errorf("reported %q", got)
		}
		if log := fileText(agyKept.logPath(e.fake.Own)); !strings.Contains(log, "for agy pid=") || !strings.Contains(log, "reported in the conversation") ||
			strings.Contains(log, "csrf") {
			t.Errorf("its log: %q", log)
		}
		sent.failing(errors.New("agy agentapi exit 1"))
		supervise(keeperRestarts + 1)
		if notices := e.fake.noticeList(); len(sent.all()) != 2 || len(notices) != 1 || !strings.Contains(fmt.Sprint(notices), "agy lane listener stopped") {
			t.Errorf("no conversation takes it: asked %d times, notices %v", len(sent.all()), notices)
		}
		during = func() { agyRecorded(t, e, "conv-another-1", "g-2") }
		supervise(1)
		gone := make(chan struct{})
		anyExited = func(processes ...liveProcess) <-chan struct{} {
			if !slices.Equal(processes, []liveProcess{inAgyProcess()}) {
				t.Errorf("it lives by %v", processes)
			}
			return gone
		}
		during = sync.OnceFunc(func() { close(gone) }) // its agy ended
		supervise(1)
		if len(sent.all()) != 2 {
			t.Errorf("reported again: %q", sent.all()[2:])
		}
	})
}

// A push that a stop ended is no failed push: the stop's handler says how the listener ends (exit 5 when replaced).
func TestAPushThatAStopEndedLeavesTheListenersEndToTheStop(t *testing.T) {
	saved, await := sendAgy, awaitStop
	stop := func(on bool) { stopMu.Lock(); Stopping = on; stopMu.Unlock() }
	t.Cleanup(func() { sendAgy, awaitStop = saved, await; stop(false) })
	awaitStop = runtime.Goexit
	for _, stopping := range []bool{false, true} {
		stop(stopping)
		sendAgy = func(string, string) error { return errors.New("terminated") }
		returned := false
		var done sync.WaitGroup
		done.Go(func() {
			agyKept.push("conv-1", func(string) {})(event{ID: "a", Kind: "question", Lane: "lane-a"})
			returned = true
		})
		done.Wait()
		if returned == stopping {
			t.Errorf("stopping %v: returned %v", stopping, returned)
		}
	}
}

// The pane's variable may be inherited from another pane: the listener there, or the harness, is not this agy's.
func TestAnAgyOutsideItsCallersPaneNeverTakesThatPanesListener(t *testing.T) {
	kill, bound := sysKill, subscribeReplaceS
	t.Cleanup(func() { sysKill, subscribeReplaceS = kill, bound })
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		sent := inAgy(t, e)
		sentWorking(t, e, "lane-a")
		agyRecorded(t, e, agyValues[agyConversation], "g-1")
		marker, _ := ListenerMarker(e.fake.Own)
		lock, _ := SubscribeLock(e.fake.Own)
		agy := int64(os.Getppid())
		e.ps.setRow(agy, &processRow{1, agy, agy, 900, "agy"}) // on a terminal of its own
		sysKill = func(pid int, sig syscall.Signal) error { t.Errorf("%d got %v", pid, sig); return nil }
		subscribeReplaceS = 1
		check := func(when, kept string) {
			t.Helper()
			code, out, errs := agyRan(t, e, agyListens()...)
			if code != 1 || out != "" || !strings.HasPrefix(errs, fmt.Sprintf("lane subscribe: refused: the process that gets its "+
				"events (pid %d) does not run in the pane named as yours (%s)", agy, e.fake.Own)) ||
				strings.Contains(errs, "--consumer-pid") {
				t.Errorf("%s: %d %q %q", when, code, out, errs)
			}
			if fileText(marker) != kept || len(sent.all()) != 0 {
				t.Errorf("%s: marker %q, want %q; pushed %q", when, fileText(marker), kept, sent.all())
			}
		}
		e.ps.setRow(9006002, &processRow{9004242, 9006002, 9006002, 860, "claude"})
		e.ps.setRow(9004242, &processRow{1, 9004242, 9006002, 800, "zsh"})
		check("another harness there", "")
		e.ps.setRow(9004242, &processRow{1, 9004242, 9004242, 800, "zsh"})
		check("only a shell there", "")
		if exists(lock) {
			t.Error("refused, yet it took the pane's lock")
		}
		e.ps.setRow(9004242, &processRow{1, 9004242, 9006002, 800, "zsh"})
		marked(t, e) // that harness's own listener, which holds the pane's lock
		_, release, err := claim(lock)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		check("another harness's listener there", fileText(marker))
	})
}

func TestTheNearestAgyAboveACommandIsItsConsumer(t *testing.T) {
	rows := map[int64]processRow{10: {1, 0, 0, 100, "-zsh"}, 20: {10, 0, 0, 200, "/x/bin/agy --model m"},
		30: {20, 0, 0, 300, "/bin/bash -c lane subscribe --mine --agy"}, 40: {30, 0, 0, 400, "lane subscribe"},
		50: {20, 0, 0, 500, "antigravity"}, 60: {50, 0, 0, 600, "lane"}, 70: {10, 0, 0, 700, "vim agy"}, 80: {70, 0, 0, 800, "lane"},
		90: {91, 0, 0, 900, "lane"}, 91: {90, 0, 0, 900, "a loop"}}
	for pid, want := range map[int64]liveProcess{40: {20, 200}, 60: {50, 500}, 80: {}, 20: {}, 90: {}, 99: {}} {
		if got, other := agyAbove(rows, pid); got != want || other {
			t.Errorf("%d: %+v %v, want %+v", pid, got, other, want)
		}
	}
	for _, command := range []string{"claude --x", "/opt/bin/codex", "node /opt/bin/pi", "bun /x/codex.js", managedPi,
		"node --no-warnings /opt/bin/pi"} {
		rows[50] = processRow{20, 0, 0, 500, command}
		if got, other := agyAbove(rows, 60); got != (liveProcess{}) || !other {
			t.Errorf("below %q: %+v %v", command, got, other)
		}
	}
}

// What agentapi says of a failure is told without the values agy gave it.
func TestAFailedAgyPushNamesNoneOfAgysValues(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process")
	bin := t.TempDir()
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	for name, value := range agyValues {
		t.Setenv(name, value)
	}
	t.Setenv("ANTIGRAVITY_PART", "csrf-0f3e") // part of another's value
	t.Setenv("ANTIGRAVITY_AGENT", "1")        // a flag: in any number
	t.Setenv("ANTIGRAVITY_SHELL", "true")
	writeScript(t, bin+"/agy", "#!/bin/sh\necho \"no $3 at $ANTIGRAVITY_LS_ADDRESS\"; echo \"token=$ANTIGRAVITY_CSRF_TOKEN, 11 of 131 is true\" >&2; exit 4\n")
	err := runAgySend(agyValues[agyConversation], "text")
	if want := "agy agentapi exit 4: no <ANTIGRAVITY_CONVERSATION_ID> at <ANTIGRAVITY_LS_ADDRESS> token=<ANTIGRAVITY_CSRF_TOKEN>, 11 of 131 is true"; err == nil ||
		err.Error() != want {
		t.Errorf("%v, want %q", err, want)
	}
	os.Remove(bin + "/agy")
	t.Setenv("PATH", bin)
	if err := runAgySend(agyValues[agyConversation], "text"); err == nil || !strings.HasPrefix(err.Error(), "agy agentapi: ") {
		t.Errorf("no agy: %v", err)
	}
}

// An agentapi that does not answer is a push that failed: it is killed, and none of it is left.
func TestAnAgentAPIThatHangsIsKilledAtItsBound(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process, killed at its bound")
	bin, bound := t.TempDir(), agySendTimeoutS
	t.Cleanup(func() { agySendTimeoutS = bound })
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("FAKE_AGY_PID", bin+"/pid")
	writeScript(t, bin+"/agy", "#!/bin/sh\necho $$ > \"$FAKE_AGY_PID\"\nexec sleep 60\n")
	for agySendTimeoutS = 0.2; ; agySendTimeoutS *= 2 { // longer where it was killed before it ran
		began := time.Now()
		err := runAgySend("conv-1", "text")
		took := time.Since(began)
		if want := fmt.Sprintf("agy agentapi timed out after %v s", agySendTimeoutS); err == nil || err.Error() != want ||
			took < seconds(agySendTimeoutS) || took > 30*time.Second {
			t.Fatalf("after %v: %v, want %q", took, err, want)
		}
		pid, _ := strconv.Atoi(strings.TrimSpace(fileText(bin + "/pid")))
		if pid == 0 && agySendTimeoutS < 10 {
			continue
		}
		if err := syscall.Kill(pid, 0); pid == 0 || err != syscall.ESRCH { // a zombie would still answer
			syscall.Kill(pid, syscall.SIGKILL)
			t.Errorf("pid %d is left: %v", pid, err)
		}
		return
	}
}
