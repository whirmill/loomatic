package lane

// #555: `lane subscribe --mine --agy`, an agy session's own listener: it pushes each event that asks something of the
// caller into the conversation it runs in, moves the cursor only once agentapi took it, and its last line says whether
// the model starts it again (only after the next lane start once its lanes are over; never after a refusal; a bounded
// number of times after a failure). In process, on the Rex and Herdr fakes; the scene with real processes is in
// agy_listener_process_test.go.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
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
	e.ps.setRow(int64(os.Getppid()), &processRow{4242, 0, 0, 900, "/home/u/.local/bin/agy --dangerously-skip-permissions"})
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

// agyRan is a listener run that is to end by itself: one that does not fails the test.
func agyRan(t *testing.T, e *engine, argv ...string) (int, string, string) {
	t.Helper()
	r := e.background(append([]string{"subscribe", "--mine", "--agy"}, argv...)...)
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

const (
	agyAgain = "Start it again now (lane subscribe --mine --agy, an async run_command; restart %d of 3)"
	agyNever = "o not start it again now"
	agyOver  = "agy listener: over, none of your lanes is open. Start it again (lane subscribe --mine --agy, an async " +
		"run_command) after your next lane start, not before.\n"
)

func TestAnAgyListenerPushesEachEventAndMovesItsCursorOnlyThen(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		sent := inAgy(t, e)
		pane, result := sentWorking(t, e, "lane-a")
		log, cursor, dir := e.statePath("lane-a", ".checkpoints"), cursorFile(e, "lane-a"), LaneDir("lane-a")
		marker, _ := ListenerMarker(e.fake.Own)
		sent.failing(errors.New("agy agentapi exit 3: busy"))
		r := e.background("subscribe", "--mine", "--agy")
		if !waitUntil(time.Minute, func() bool { return exists(marker) }) {
			t.Fatal("it is not up")
		}
		if mark := readListener(marker, e.fake.Own); mark == nil || mark.consumer != (liveProcess{int64(os.Getppid()), 900}) {
			t.Errorf("its consumer is not its agy: %+v", mark)
		}
		time.Sleep(time.Minute) // sleep virtual: its resync, all told, is behind it
		if got := sent.all(); len(got) != 0 {
			t.Errorf("a seen line was pushed: %q", got)
		}
		checkpoint(t, log, pane, "one")
		r.wait(t, time.Minute)
		if r.code != 1 || !strings.Contains(r.errs, "agy agentapi exit 3: busy") || !strings.Contains(r.errs, fmt.Sprintf(agyAgain, 1)) ||
			toldLog(cursor) != 0 {
			t.Errorf("a push that failed: %d %q %q, cursor %d", r.code, r.out, r.errs, toldLog(cursor))
		}
		if !strings.HasPrefix(r.out, "agy listener: up (pid ") || strings.Count(r.out, "\n") != 1 {
			t.Errorf("its output: %q", r.out)
		}
		untold := sent.all()
		sent.failing(nil)
		r = e.background("subscribe", "--mine", "--agy")
		got := sent.await(t, 3) // its resync, one untold, then the event again
		if got[2] != untold[0] || !strings.HasPrefix(got[2], agyEventHead+"\n"+EventMark+" checkpoint id=") ||
			!strings.HasSuffix(got[2], ` text="one" next: lane checkpoints lane-a`) {
			t.Errorf("told again: %q, before %q", got, untold)
		}
		os.WriteFile(result, []byte("done\nRESULT: done\n"), 0o644)
		if got = sent.await(t, 4); !strings.Contains(got[3], " result id=") {
			t.Errorf("the result: %q", got[3])
		}
		if !r.stillRunning(time.Minute) || toldLog(cursor) != 1 {
			t.Errorf("after them: cursor %d, ended %d %q", toldLog(cursor), r.code, r.errs)
		}
		os.Rename(dir, e.base+"/closed-a")
		r.wait(t, time.Minute)
		if r.code != 0 || r.errs != "" || !strings.HasSuffix(r.out, ".\n"+agyOver) || len(sent.all()) != 4 {
			t.Errorf("its lanes over: %d %q %q, pushed %q", r.code, r.out, r.errs, sent.all())
		}
	})
}

func TestAnAgyListenerIsStartedAgainOnlySoManyTimesAndNotCountedOnceItsLanesAreOver(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		sent := inAgy(t, e)
		over := func(when string) {
			t.Helper()
			if code, out, errs := agyRan(t, e); code != 0 || !strings.HasSuffix(out, agyOver) || errs != "" {
				t.Errorf("%s, no lane open: %d %q %q", when, code, out, errs)
			}
		}
		for range agyRestarts + 3 {
			over("each time")
		}
		pane, _ := sentWorking(t, e, "lane-a")
		checkpoint(t, e.statePath("lane-a", ".checkpoints"), pane, "one")
		sent.failing(errors.New("agy agentapi exit 3"))
		fails := func(want string) {
			t.Helper()
			before := len(sent.all())
			code, _, errs := agyRan(t, e)
			if code != 1 || !strings.Contains(errs, want) || strings.Contains(errs, agyNever) != (want == agyNever) ||
				strings.Contains(errs, "Start it again") == (want == agyNever) || len(sent.all()) != before+1 {
				t.Errorf("want %q: %d %q, %d push(es)", want, code, errs, len(sent.all())-before)
			}
		}
		refused := func() {
			t.Helper()
			before := len(sent.all())
			if code, out, errs := agyRan(t, e); code != 1 || out != "" || len(sent.all()) != before ||
				!strings.Contains(errs, "refused: your listener ended 4 times within 10 min") || !strings.Contains(errs, agyNever) {
				t.Errorf("once too often: %d %q %q", code, out, errs)
			}
		}
		for restart := range agyRestarts {
			fails(fmt.Sprintf(agyAgain, restart+1))
		}
		fails(agyNever)
		refused()
		refused() // a refusal is no start
		other := processRow{4242, 0, 0, 5000, "agy"}
		mine, _ := e.ps.rowsOf(int64(os.Getppid()))
		kept := mine[int64(os.Getppid())]
		e.ps.setRow(int64(os.Getppid()), &other) // the next agy of this pane, with the same pid
		fails(fmt.Sprintf(agyAgain, 1))
		e.ps.setRow(int64(os.Getppid()), &kept)
		for restart := range agyRestarts {
			fails(fmt.Sprintf(agyAgain, restart+1))
		}
		fails(agyNever)
		refused()
		time.Sleep(seconds(agyWindowS)) // sleep virtual: the starts counted are out of the window
		fails(fmt.Sprintf(agyAgain, 1))
	})
}

func TestAnAgyListenerThatCannotServeIsRefusedAndNotStartedAgain(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		sent := inAgy(t, e)
		sentWorking(t, e, "lane-a")
		marker, _ := ListenerMarker(e.fake.Own)
		agy := int64(os.Getppid())
		check := func(why string) {
			t.Helper()
			code, out, errs := agyRan(t, e)
			if code != 1 || out != "" || !strings.HasPrefix(errs, "lane subscribe: refused: ") || !strings.Contains(errs, why) ||
				!strings.HasSuffix(errs, ". Do not start it again now: say so once and wait for your lanes with lane watch --mine "+
					"--foreground in an async run_command.\n") || strings.Contains(errs, "Start it again") {
				t.Errorf("want %q: %d %q %q", why, code, out, errs)
			}
			if exists(marker) || exists(agyStartsPath(e.fake.Own)) || len(sent.all()) != 0 {
				t.Errorf("%s: it started: %q", why, sent.all())
			}
			noAgyValue(t, StateDir(), errs)
		}
		for _, id := range []string{"", "--as-user", "a b"} {
			t.Setenv(agyConversation, id)
			check("ANTIGRAVITY_CONVERSATION_ID names no conversation here")
		}
		t.Setenv(agyConversation, agyValues[agyConversation])
		e.ps.setRow(agy, &processRow{4242, 0, 0, 900, "bash -c agy"})
		check("no agy runs above this command")
		e.ps.setRow(agy, &processRow{4242, 0, 0, 900, "agy"})
		e.ps.deaf = true
		check("ps does not answer")
		e.ps.deaf = false
		e.ps.setRow(4242, nil)
		check("no process 4242 (the program of your pane")
		for words, argv := range map[string][]string{"--json is of what a listener writes": {"--json"},
			"no --consumer-pid": {"--consumer-pid", "77"}, "--codex-thread, --generation and --supervise are": {"--codex-thread", "t-1"},
			"--generation and --supervise are a Codex": {"--generation", "g-1"}, "and --supervise are a Codex listener's": {"--supervise"}} {
			if code, _, errs := agyRan(t, e, argv...); code != 2 || !strings.Contains(errs, words) {
				t.Errorf("%v: %d %q", argv, code, errs)
			}
		}
		if code, _, errs := e.run("subscribe", "--agy"); code != 2 || !strings.Contains(errs, "subscribe takes --mine") {
			t.Errorf("no --mine: %d %q", code, errs)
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
			(&agyListener{}).push(event{ID: "a", Kind: "question", Lane: "lane-a"})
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
		marker, _ := ListenerMarker(e.fake.Own)
		lock, _ := SubscribeLock(e.fake.Own)
		agy := int64(os.Getppid())
		e.ps.setRow(agy, &processRow{1, agy, agy, 900, "agy"}) // on a terminal of its own
		sysKill = func(pid int, sig syscall.Signal) error { t.Errorf("%d got %v", pid, sig); return nil }
		subscribeReplaceS = 1
		check := func(when, kept string) {
			t.Helper()
			code, out, errs := agyRan(t, e)
			if code != 1 || out != "" || !strings.HasPrefix(errs, fmt.Sprintf("lane subscribe: refused: the process that gets its "+
				"events (pid %d) does not run in the pane named as yours (%s)", agy, e.fake.Own)) || !strings.Contains(errs, agyNever) ||
				strings.Contains(errs, "--consumer-pid") {
				t.Errorf("%s: %d %q %q", when, code, out, errs)
			}
			if fileText(marker) != kept || exists(agyStartsPath(e.fake.Own)) || len(sent.all()) != 0 {
				t.Errorf("%s: marker %q, want %q; pushed %q", when, fileText(marker), kept, sent.all())
			}
		}
		e.ps.setRow(6002, &processRow{4242, 6002, 6002, 860, "claude"})
		e.ps.setRow(4242, &processRow{1, 4242, 6002, 800, "zsh"})
		check("another harness there", "")
		e.ps.setRow(4242, &processRow{1, 4242, 4242, 800, "zsh"})
		check("only a shell there", "")
		if exists(lock) {
			t.Error("refused, yet it took the pane's lock")
		}
		e.ps.setRow(4242, &processRow{1, 4242, 6002, 800, "zsh"})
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
		if got := agyAbove(rows, pid); !reflect.DeepEqual(got, want) {
			t.Errorf("%d: %+v, want %+v", pid, got, want)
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
