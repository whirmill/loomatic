package lane

// #554: `lane start` from a Codex on the shared app-server ensures one listener for its pane that queues each event in
// its thread, kept by a supervisor that follows the listener's exits. In process, on the Rex and Herdr fakes; the
// scenes with real processes are in codex_listener_process_test.go.

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
)

// The processes of a Codex caller: the app-server and a shell of its own that runs `lane`, and Codex in the pane.
const (
	appServerPID = 9006100
	codexPID     = 9006200
	supervisor   = 9006300
	listenerPID  = 9006301
)

// codexCaller makes e's caller a Codex of thread on the shared app-server, its pane's shell running Codex.
func codexCaller(t *testing.T, e *engine, thread string) {
	t.Setenv("CODEX_THREAD_ID", thread)
	own := int64(os.Getpid())
	e.ps.setRow(own, &processRow{9006101, 9006101, -1, 1000, "lane start lane-a"})
	e.ps.setRow(9006101, &processRow{appServerPID, 9006101, -1, 990, "/bin/zsh -c lane start lane-a"})
	e.ps.setRow(appServerPID, &processRow{1, appServerPID, -1, 700, "/home/u/.codex/bin/codex app-server --listen unix://"})
	e.ps.setRow(9004242, &processRow{1, 9004242, codexPID, 800, "-zsh"})
	e.ps.setRow(codexPID, &processRow{9004242, codexPID, codexPID, 850, "/opt/codex/codex --dangerously-bypass-approvals-and-sandbox"})
}

// supervisors stands in for the detached supervisor of Codex's listener (supervisorsOf).
func supervisors(t *testing.T, e *engine, fails *string) (argvs *[]string, envs *[][]string) {
	return supervisorsOf(t, e, codexKept, liveProcess{codexPID, 850}, fails)
}

// supervisorsOf stands in for the detached supervisor of k's listener, for its process harness: each start's listener is up
// at once, unless fails says what the supervisor logs as it ends. It returns the command lines and environments started.
func supervisorsOf(t *testing.T, e *engine, k *keptHarness, harness liveProcess, fails *string) (argvs *[]string, envs *[][]string) {
	argvs, envs = &[]string{}, &[][]string{}
	saved := startSupervisor
	t.Cleanup(func() { startSupervisor = saved })
	startSupervisor = func(args, env []string, dir string) (int, <-chan struct{}, error) {
		at := slices.Index(args, "subscribe")
		line := strings.Join(args[at:], " ")
		*argvs, *envs = append(*argvs, regexp.MustCompile(` --generation [0-9a-f]{16}`).ReplaceAllString(line, "")), append(*envs, env)
		if generation := args[slices.Index(args, "--generation")+1]; k.record(e.fake.Own).generation != generation {
			t.Errorf("started before it was recorded: %+v, want %s", k.record(e.fake.Own), generation)
		}
		if !paneHeld(e, k) {
			t.Error("started with the pane's lock free: another start could look now")
		}
		if dir != StateDir() {
			t.Errorf("it runs in %q", dir)
		}
		ended := make(chan struct{})
		if *fails != "" {
			Log(k.logPath(e.fake.Own), *fails)
			close(ended)
			return supervisor, ended, nil
		}
		path, _ := ListenerMarker(e.fake.Own)
		mark := &listenerMark{e.fake.Own, liveProcess{listenerPID, 1100}, harness, liveProcess{9004242, 800}, harness}
		e.ps.setRow(supervisor, &processRow{1, supervisor, -1, 1090, "/x/bin/lane " + line})
		e.ps.setRow(listenerPID, &processRow{supervisor, supervisor, -1, 1100, "/x/bin/lane " + strings.TrimSuffix(line, " --supervise")})
		os.MkdirAll(filepath.Dir(path), 0o755)
		return supervisor, ended, mark.write(path)
	}
	return argvs, envs
}

// codexPaneHeld is whether somebody holds the caller's Codex lock.
func codexPaneHeld(e *engine) bool { return paneHeld(e, codexKept) }

// paneHeld is whether somebody holds the caller's lock of k.
func paneHeld(e *engine, k *keptHarness) bool {
	taken, release, err := claim(k.path(e.fake.Own, ".lock"))
	if taken {
		release()
	}
	return err == nil && !taken
}

// recorded makes generation the current one of the caller's pane, for thread t-1 in its Codex, kept by supervisor pid (0:
// it has none yet).
func recorded(t *testing.T, e *engine, generation string, pid int64) {
	t.Helper()
	recordedFor(t, e, "t-1", generation, pid)
}

func recordedFor(t *testing.T, e *engine, thread, generation string, pid int64) {
	t.Helper()
	path := codexKept.recordPath(e.fake.Own)
	os.MkdirAll(filepath.Dir(path), 0o755)
	record := keptRecord{keptFor(thread, liveProcess{codexPID, 850}), generation, liveProcess{pid, 1095}}
	if err := codexKept.write(e.fake.Own, record); err != nil {
		t.Fatal(err)
	}
	if pid != 0 {
		e.ps.setRow(pid, &processRow{1, pid, -1, 1095, "lane subscribe --mine --codex-thread " + thread + " --supervise"})
	}
}

// otherSupervisor is another start's supervisor, whose listener (pid 9006311, generation g-9) otherUp brings up.
const otherSupervisor = 9006310

func otherUp(e *engine) { codexUp(e, 9006311, otherSupervisor, "g-9") }

// codexUp brings up the listener pid of thread t-1 that supervisor keeper started under generation.
func codexUp(e *engine, pid, keeper int64, generation string) {
	path, _ := ListenerMarker(e.fake.Own)
	mark := &listenerMark{e.fake.Own, liveProcess{pid, 1100}, liveProcess{codexPID, 850}, liveProcess{9004242, 800},
		liveProcess{codexPID, 850}}
	os.MkdirAll(filepath.Dir(path), 0o755)
	e.ps.setRow(pid, &processRow{keeper, keeper, -1, 1100, "lane subscribe --mine --codex-thread=t-1 --generation=" + generation})
	mark.write(path)
}

// Of the starts of one pane that run together one starts the supervisor, and each says the listener that comes up.
func TestAStartWaitsForTheListenerThatAnotherStartsSupervisorBringsUp(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks, fails := e.logins(), ""
		codexCaller(t, e, "t-1")
		argvs, _ := supervisors(t, e, &fails)
		stood := startSupervisor
		theirs := fmt.Sprintf("codex listener: started (pid 9006311): it queues your lanes' events in this thread; it ends with this "+
			"Codex or your last lane, or by `kill %d`", otherSupervisor)
		start := func(name, want string, starts int) {
			t.Helper()
			*argvs = nil
			if code, out, errs := e.start(checks, name, "--kind", "claude"); code != 0 || !strings.Contains(out, want) ||
				len(*argvs) != starts {
				t.Errorf("%s: %d %s %s: started %d, want %d and %q", name, code, out, errs, len(*argvs), starts, want)
			}
		}
		down := func() {
			path, _ := ListenerMarker(e.fake.Own)
			os.Remove(path)
			for _, pid := range []int64{9006311, otherSupervisor, listenerPID, supervisor} {
				e.ps.setRow(pid, nil)
			}
		}
		recorded(t, e, "g-9", otherSupervisor)
		time.AfterFunc(3*time.Second, func() { otherUp(e) })
		start("lane-a", theirs, 0)
		down()
		// this start's own yields to one recorded meanwhile, and exits 0 at once
		startSupervisor = func(args, env []string, dir string) (int, <-chan struct{}, error) {
			time.AfterFunc(time.Second, func() { otherUp(e) })
			*argvs = append(*argvs, "yields")
			ended := make(chan struct{})
			time.AfterFunc(100*time.Millisecond, func() { recorded(t, e, "g-9", otherSupervisor); close(ended) })
			return supervisor, ended, nil
		}
		start("lane-b", theirs, 1)
		down()
		// ... or has not ended yet when the listener is up: the one that keeps it is named
		startSupervisor = func(args, env []string, dir string) (int, <-chan struct{}, error) {
			*argvs = append(*argvs, "yields later")
			time.AfterFunc(time.Second, func() { recorded(t, e, "g-9", otherSupervisor); otherUp(e) })
			return supervisor, make(chan struct{}), nil
		}
		start("lane-e", theirs, 1)
		down()
		startSupervisor = stood
		// the other one ends with no listener (its last lane closed as this one started): this start's own comes up
		recorded(t, e, "g-9", otherSupervisor)
		time.AfterFunc(3*time.Second, func() { e.ps.setRow(otherSupervisor, nil) })
		start("lane-c", fmt.Sprintf("codex listener: started (pid %d)", listenerPID), 1)
		down()
		recorded(t, e, "g-9", otherSupervisor) // it neither ends nor brings one up
		began := time.Now()
		start("lane-d", "codex listener: none (not up within 15 s, still tried", 0)
		if took := time.Since(began); took < 15*time.Second || took > 20*time.Second {
			t.Errorf("it waited %v", took)
		}
		down()
		// its one bound holds for the pane's lock too, the second time it takes it
		recorded(t, e, "g-9", otherSupervisor)
		time.AfterFunc(10*time.Second, func() {
			release, err := codexKept.hold(e.fake.Own, time.Now())
			if err != nil {
				t.Error(err)
				return
			}
			e.ps.setRow(otherSupervisor, nil)
			time.AfterFunc(30*time.Second, release)
		})
		began = time.Now()
		start("lane-f", "none started (another start or listener of your pane still holds its Codex lock)", 0)
		if took := time.Since(began); took < 15*time.Second || took > 20*time.Second {
			t.Errorf("held up at the lock it waited %v", took)
		}
	})
}

// Starts that see another's supervisor fail do not each start their own: one does, once, and the others stop there.
func TestStartsThatSeeASupervisorFailStartOneInItsPlaceAtMost(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks, fails := e.logins(), ""
		codexCaller(t, e, "t-1")
		argvs, _ := supervisors(t, e, &fails)
		stood, serial := startSupervisor, 0
		start := func(what, want string, starts int, begin func()) {
			t.Helper()
			*argvs = nil
			e.ps.setRow(otherSupervisor, nil)
			begin()
			serial++
			if code, out, errs := e.start(checks, fmt.Sprint("lane-", serial), "--kind", "claude"); code != 0 ||
				!strings.Contains(out, want) || len(*argvs) != starts {
				t.Errorf("%s: %d %s %s: started %d, want %d and %q", what, code, out, errs, len(*argvs), starts, want)
			}
		}
		ends := func(after time.Duration, then func()) {
			time.AfterFunc(after, func() { e.ps.setRow(otherSupervisor, nil); then() })
		}
		start("another start's in its place failed too, by its next look", "codex listener: none (it ended", 0, func() {
			recorded(t, e, "g-1", otherSupervisor)
			ends(3*time.Second, func() { recorded(t, e, "g-2", 0) })
		})
		start("another start's in its place failed while this one watched it", "codex listener: none (it ended", 0, func() {
			recorded(t, e, "g-1", otherSupervisor)
			ends(3*time.Second, func() { // seen at once: this start looks again as that one runs
				recorded(t, e, "g-2", 9006320)
				time.AfterFunc(3*time.Second, func() { e.ps.setRow(9006320, nil) })
			})
		})
		start("another thread's took the pane", "codex listener: none (another thread of this Codex has the pane now", 0, func() {
			recorded(t, e, "g-1", otherSupervisor)
			ends(3*time.Second, func() { recordedFor(t, e, "t-2", "g-2", 0) })
		})
		startSupervisor = func(args, env []string, dir string) (int, <-chan struct{}, error) {
			*argvs = append(*argvs, "yields")
			ended := make(chan struct{})
			time.AfterFunc(100*time.Millisecond, func() { recorded(t, e, "g-2", otherSupervisor); close(ended) })
			return supervisor, ended, nil
		}
		start("its own yielded to one that failed", "codex listener: none (it ended", 1, func() {
			recorded(t, e, "g-1", 0)
			ends(3*time.Second, func() {})
		})
		startSupervisor = stood
	})
}

// /new, then back to the first thread, while the second thread's listener is on its way up and the first's still runs:
// the pane is given back by a new record, so that the second thread's stands down.
func TestAThreadThatComesBackTakesThePaneFromAListenerOnItsWayUp(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks := e.logins()
		sentWorking(t, e, "lane-b")
		codexCaller(t, e, "t-1")
		started := 0
		saved, kill := startSupervisor, sysKill
		t.Cleanup(func() { startSupervisor, sysKill = saved, kill })
		startSupervisor = func(args, env []string, dir string) (int, <-chan struct{}, error) {
			started++
			generation := args[slices.Index(args, "--generation")+1]
			time.AfterFunc(time.Second, func() { // the first thread's earlier one runs until then
				e.ps.setRow(supervisor, &processRow{1, supervisor, -1, 1095, "lane subscribe --mine --codex-thread t-1 --supervise"})
				codexUp(e, listenerPID, supervisor, generation)
			})
			return supervisor, make(chan struct{}), nil
		}
		codexUp(e, 9006311, otherSupervisor, "g-1")
		recordedFor(t, e, "t-2", "g-2", 9006320)
		if code, out, errs := e.start(checks, "lane-a", "--kind", "claude"); code != 0 || started != 1 ||
			!strings.Contains(out, fmt.Sprintf("codex listener: started (pid %d)", listenerPID)) {
			t.Errorf("%d %s %s: started %d", code, out, errs, started)
		}
		if now := codexKept.record(e.fake.Own); now.serves != keptFor("t-1", liveProcess{codexPID, 850}) || now.generation == "g-1" {
			t.Errorf("the pane's record: %+v", now)
		}
		sysKill = func(pid int, _ syscall.Signal) error { t.Errorf("it stopped %d", pid); return nil }
		own := int64(os.Getpid())
		e.ps.setRow(own, &processRow{int64(os.Getppid()), 0, 0, 1000, "lane subscribe --mine"})
		ended := make(chan struct{}) // one that starts after all ends at once
		close(ended)
		anyExited = func(...liveProcess) <-chan struct{} { return ended }
		code, _, errs := e.run("subscribe", "--mine", "--codex-thread", "t-2", "--consumer-pid", fmt.Sprint(os.Getppid()),
			"--generation", "g-2")
		if code != ReplacedExit || !strings.Contains(errs, "start none (exit 5)") {
			t.Errorf("the second thread's: %d %q", code, errs)
		}
	})
}

// The pane's record says which listener is alive: one of another generation is not, a pane with no record trusts what runs.
func TestAPanesCodexListenerIsTheOneItsRecordNames(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		e.statePath("lane-a", ".lane") // the engine's settings
		codexCaller(t, e, "t-1")
		otherUp(e)
		for _, item := range []struct {
			record, thread string
			want           bool
		}{{"", "t-1", true}, {"g-9", "t-1", true}, {"g-1", "t-1", false}, {"g-9", "t-2", false}} {
			os.Remove(codexKept.recordPath(e.fake.Own))
			if item.record != "" {
				recorded(t, e, item.record, 0)
			}
			if got := codexKept.listenerFor(e.fake.Own, item.thread, "") != nil; got != item.want {
				t.Errorf("record %q, thread %s: %v", item.record, item.thread, got)
			}
		}
	})
}

// A start and a listener of one pane never act on what the other is changing: each waits for the pane's lock.
func TestAnEarlierCodexListenerNeverTakesThePaneOfALaterOne(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks, fails, own := e.logins(), "", e.fake.Own
		sentWorking(t, e, "lane-a")
		recorded(t, e, "g-1", 0)
		marker, _ := ListenerMarker(own)
		kill := sysKill
		t.Cleanup(func() { sysKill = kill })
		sysKill = func(pid int, _ syscall.Signal) error { t.Errorf("it stopped %d", pid); return nil }
		earlier := []string{"subscribe", "--mine", "--codex-thread", "t-1", "--consumer-pid", fmt.Sprint(os.Getppid()),
			"--generation", "g-1"}
		gone := make(chan struct{})
		anyExited = func(...liveProcess) <-chan struct{} { return gone } // restored with the engine's
		end := sync.OnceFunc(func() { close(gone) })
		e.unblock(end)
		release, err := codexKept.hold(own, time.Now()) // a start of the next thread holds it
		if err != nil {
			t.Fatal(err)
		}
		r := e.background(earlier...)
		time.Sleep(5 * time.Second) // sleep virtual: it would be up by then
		if exists(marker) {
			t.Error("it started beside a start")
		}
		recorded(t, e, "g-2", 0)
		otherUp(e)
		release()
		r.wait(t, time.Minute)
		if r.code != ReplacedExit || !strings.Contains(r.errs, "recorded another listener: start none (exit 5)") {
			t.Errorf("no longer the pane's: %d %q %q", r.code, r.out, r.errs)
		}
		os.Remove(marker)
		recorded(t, e, "g-1", 0) // the pane's: it holds the lock until it is up, and no longer
		var held atomic.Bool
		anyExited = func(...liveProcess) <-chan struct{} {
			held.Store(codexPaneHeld(e) && !exists(marker))
			return gone
		}
		e.ps.setRow(9006311, nil)
		r = e.background(earlier...)
		time.Sleep(time.Second) // sleep virtual: it is up by then
		if !held.Load() || !exists(marker) || codexPaneHeld(e) {
			t.Errorf("on its way up it held the lock: %v; up: %v; held still: %v", held.Load(), exists(marker), codexPaneHeld(e))
		}
		end()
		r.wait(t, time.Minute)
		os.Remove(marker)
		codexCaller(t, e, "t-1")
		argvs, _ := supervisors(t, e, &fails)
		if release, err = codexKept.hold(own, time.Now()); err != nil { // a listener on its way up holds it
			t.Fatal(err)
		}
		time.AfterFunc(5*time.Second, func() { codexUp(e, 9006311, otherSupervisor, "g-1"); release() })
		if code, out, errs := e.start(checks, "lane-b", "--kind", "claude"); code != 0 || len(*argvs) != 0 ||
			!strings.Contains(out, "codex listener: alive (pid 9006311)") {
			t.Errorf("a start beside a listener on its way up: %d %s %s: started %q", code, out, errs, *argvs)
		}
	})
}

func TestTheThreadOfAListenersCommandLine(t *testing.T) {
	for command, want := range map[string]string{"lane subscribe --mine --codex-thread t-1 --as x": "t-1",
		"lane subscribe --codex-thread=t-1 --mine": "t-1", "lane subscribe --mine --json": "", "lane subscribe --codex-thread": ""} {
		if got := listeningThread(command); got != want {
			t.Errorf("%q: %q, want %q", command, got, want)
		}
	}
}

func TestNoSeenLineIsPushedToCodex(t *testing.T) {
	asked := queued(t, func(string) error { return nil })
	push := codexKept.push("t-1", func(string) {})
	for _, e := range []event{{ID: "a", Kind: "ready", Seen: true}, {ID: "b", Kind: "resync", Lane: "lane-a", Seen: true},
		{ID: "c", Kind: "end"}, {ID: "d", Kind: "resync", Lane: "lane-a"}} {
		if err := push(e); err != nil {
			t.Error(err)
		}
	}
	if got := asked(); len(got) != 1 || !strings.Contains(got[0], " id=d ") {
		t.Errorf("pushed %q", got)
	}
}

const supervised = "subscribe --mine --codex-thread %s --consumer-pid %d --as %s --supervise"

func TestAStartFromASharedCodexEnsuresOneListener(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks, own, fails := e.logins(), e.fake.Own, ""
		codexCaller(t, e, "t-1")
		argvs, envs := supervisors(t, e, &fails)
		start := func(name string, up bool, words ...string) {
			t.Helper()
			code, out, errs := e.start(checks, name, "--kind", "claude")
			for _, word := range words {
				if code != 0 || !strings.Contains(out, word) {
					t.Errorf("%s: %d %s %s, want %q", name, code, out, errs, word)
				}
			}
			if strings.Contains(out, "lane send "+name+" --brief --no-wait (your listener tells you its events)") != up ||
				up && strings.Contains(out, "runs no hook on a lane's state") || strings.Contains(out, "t-1") {
				t.Errorf("%s, listener %v: %s", name, up, out)
			}
		}
		start("lane-a", true, fmt.Sprintf("codex listener: started (pid %d)", listenerPID), fmt.Sprintf("`kill %d`", supervisor))
		first := fmt.Sprintf(supervised, "t-1", codexPID, own)
		if !slices.Equal(*argvs, []string{first}) {
			t.Fatalf("started %q", *argvs)
		}
		variable := paneEnvOf[e.name] + "=" + own
		if env := (*envs)[0]; !slices.Contains(env, variable) || !slices.Contains(env, "CODEX_THREAD_ID=t-1") {
			t.Errorf("its environment lacks %s or the thread", variable)
		}
		start("lane-b", true, fmt.Sprintf("codex listener: alive (pid %d)", listenerPID))
		if len(*argvs) != 1 {
			t.Errorf("a live listener was replaced: %q", *argvs)
		}
		if _, out, _ := e.run("status"); !strings.Contains(out, fmt.Sprintf("listener of %s: alive (pid %d, read by pid %d)", own,
			listenerPID, codexPID)) || !strings.Contains(out, fmt.Sprintf("Codex thread (`kill %d`, its supervisor, stops it)",
			supervisor)) || strings.Contains(out, "t-1") {
			t.Errorf("status: %s", out)
		}
		if _, out, _ := e.run("status", "--json"); !strings.Contains(out, fmt.Sprintf(`"supervisor_pid": %d`, supervisor)) {
			t.Errorf("status --json: %s", out)
		}
		t.Setenv("CODEX_THREAD_ID", "t-2") // /new in the same Codex
		start("lane-c", true, "codex listener: started")
		if want := fmt.Sprintf(supervised, "t-2", codexPID, own); len(*argvs) != 2 || (*argvs)[1] != want {
			t.Errorf("another thread: %q", *argvs)
		}
		if earlier, later := codexKept.record(own), keptFor("t-2", liveProcess{codexPID, 850}); earlier.serves != later ||
			earlier.supervisor != (liveProcess{supervisor, 1090}) {
			t.Errorf("the pane's record: %+v", earlier)
		}
		e.ps.setRow(listenerPID, &processRow{1, listenerPID, -1, 1100, "/x/bin/lane subscribe --mine --json"}) // tells no thread
		e.ps.setRow(supervisor, nil)                                                                           // its own was replaced by that one
		start("lane-e", true, "codex listener: started")
		if len(*argvs) != 3 {
			t.Errorf("a listener that writes its lines was taken for a Codex one: %q", *argvs)
		}
		marker, _ := ListenerMarker(own)
		os.Remove(marker)
		e.ps.setRow(supervisor, nil)
		fails = "listener ended (exit 1): lane subscribe: refused: no such pane"
		start("lane-d", false, "codex listener: none (it ended: ", fails+"; log ", "lane send and lane wait wake this thread")
	})
}

// takeover is a pane whose earlier listener runs, and what a thread is told as one of t-2 replaces it.
type takeover struct {
	*engine
	t            *testing.T
	asked        func() []string
	slow         time.Duration // how long a message to t-1 takes
	fails        error         // what comes of it
	stop         func()        // what stopping the earlier listener does
	end          func()        // ends the listener that runs
	pane, result string        // of lane-a, sent to and working
}

func newTakeover(t *testing.T, e *engine) *takeover {
	k := &takeover{engine: e, t: t}
	k.pane, k.result = sentWorking(t, e, "lane-a")
	kill, exited := sysKill, anyExited
	t.Cleanup(func() { sysKill, anyExited = kill, exited })
	var mu sync.Mutex
	var asked []string
	saved, savedUntil := queueCodex, queueCodexUntil
	t.Cleanup(func() { queueCodex, queueCodexUntil = saved, savedUntil })
	queueCodexUntil = func(thread, message string, end <-chan struct{}) error {
		mu.Lock()
		asked = append(asked, thread+" "+message)
		mu.Unlock()
		if thread != "t-1" {
			return nil
		}
		select {
		case <-time.After(k.slow): // sleep virtual: a codex queue that takes its time, or hangs
			return k.fails
		case <-end:
			return errors.New("codex queue was stopped")
		}
	}
	queueCodex = func(thread, message string) error { return queueCodexUntil(thread, message, nil) }
	k.asked = func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(asked) }
	return k
}

// isFree is whether nobody holds the lock at path.
func isFree(t *testing.T, path string) bool {
	taken, release, err := claim(path)
	if err != nil {
		t.Fatal(err)
	}
	if taken {
		release()
	}
	return taken
}

// earlier makes the pane's running listener one of command, which ends (and stopped runs) once it is told to stop.
func (k *takeover) earlier(command string, stopped func()) {
	k.t.Helper()
	lock, _ := SubscribeLock(k.fake.Own)
	os.MkdirAll(filepath.Dir(lock), 0o755)
	taken, release, err := claim(lock)
	if err != nil || !taken {
		k.t.Fatal(taken, err)
	}
	codexUp(k.engine, 9006311, otherSupervisor, "g-1")
	k.ps.setRow(9006311, &processRow{otherSupervisor, otherSupervisor, -1, 1100, command})
	k.stop = sync.OnceFunc(func() {
		k.ps.setRow(9006311, nil)
		stopped()
		release()
	})
	sysKill = func(pid int, _ syscall.Signal) error {
		if pid != 9006311 {
			k.t.Errorf("it stopped %d", pid)
		}
		k.stop()
		return nil
	}
}

// listens starts the listener argv, up for thread t-2 under generation g-2 unless argv says otherwise.
func (k *takeover) listens(argv ...string) *ran {
	gone := make(chan struct{})
	anyExited = func(...liveProcess) <-chan struct{} { return gone }
	k.end = sync.OnceFunc(func() { close(gone) })
	k.unblock(k.end)
	if len(argv) == 0 {
		argv = []string{"--codex-thread", "t-2", "--generation", "g-2"}
	}
	return k.background(append([]string{"subscribe", "--mine", "--consumer-pid", fmt.Sprint(os.Getppid())}, argv...)...)
}

// told are the threads told that they lost their listener.
func (k *takeover) told() (threads []string) {
	k.t.Helper()
	for _, message := range k.asked() {
		thread, text, _ := strings.Cut(message, " ")
		if !strings.Contains(text, "another Codex thread ran lane start") {
			continue
		}
		if threads = append(threads, thread); !strings.HasPrefix(text, "[lane listener] From a program, not the user: ") ||
			!strings.Contains(text, "for pane "+k.fake.Own+", ") || strings.Contains(text, "t-1") || strings.Contains(text, "t-2") {
			k.t.Errorf("told %q", text)
		}
	}
	return threads
}

const listenerOfT1 = "lane subscribe --mine --codex-thread t-1 --generation g-1"

// A thread whose listener another thread's replaced is told once, by a message that says a program wrote it; nobody is
// when the listener replaced was the thread's own or pushed to none, or when the new one is no Codex's.
func TestAThreadWhoseListenerIsReplacedIsTold(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		k := newTakeover(t, e)
		want := []string{}
		for _, item := range []struct {
			name, earlier string // "": none runs, as at a restart by its supervisor
			argv          []string
			fails         error
			tells         bool
		}{
			{"another thread's", listenerOfT1, nil, nil, true}, {"its restart", "", nil, nil, false},
			{"its own", "lane subscribe --mine --codex-thread t-2 --generation g-1", nil, nil, false},
			{"one that writes its lines", "lane subscribe --mine --json", nil, nil, false},
			{"by one that writes its lines", listenerOfT1, []string{"--json"}, nil, false},
			{"a message not taken", listenerOfT1, nil, errors.New("codex queue exit 1: no thread <thread>"), true},
		} {
			recordedFor(t, e, "t-2", "g-2", 0)
			k.fails = item.fails
			if item.earlier != "" {
				k.earlier(item.earlier, func() {})
			}
			r := k.listens(item.argv...)
			time.Sleep(time.Second) // sleep virtual: it is up and has told by then
			if item.tells {
				want = append(want, "t-1")
			}
			if got := k.told(); !slices.Equal(got, want) {
				t.Errorf("%s: told %q, want %q", item.name, got, want)
			}
			k.end()
			if r.wait(t, time.Minute); r.code != 0 {
				t.Errorf("%s: %d %q", item.name, r.code, r.errs)
			}
		}
		if log := fileText(codexKept.logPath(e.fake.Own)); !strings.Contains(log, "was not told: codex queue exit 1") || strings.Contains(log, "t-1") {
			t.Errorf("its log: %s", log)
		}
	})
}

// A takeover that did not come about is told to nobody: the new listener never came up, or the pane's record named
// another start's by the time it did.
func TestATakeoverThatFailsIsNotTold(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks := e.logins()
		k := newTakeover(t, e)
		consumer := int64(os.Getppid())
		rows, _ := processRows(consumer)
		reclaimed := func() { recordedFor(t, e, "t-1", "g-3", 0) }
		for _, item := range []struct {
			name      string
			before    func() // the new one starts
			stopped   func() // the earlier one was told to stop
			code      int
			untouched bool // the earlier one still runs
		}{
			{"it is refused once it stopped the other", func() {}, func() { e.ps.setRow(consumer, nil) }, 1, false},
			{"the first thread reclaimed the pane before it", reclaimed, func() {}, ReplacedExit, true},
			{"the first thread reclaimed the pane as it came up", func() {}, reclaimed, 0, false},
		} {
			row := rows[consumer]
			e.ps.setRow(consumer, &row)
			recordedFor(t, e, "t-2", "g-2", 0)
			k.earlier(listenerOfT1, item.stopped)
			item.before()
			r := k.listens()
			time.Sleep(time.Second) // sleep virtual: it ended or is up by then
			_, runs := func() (processRow, bool) { rows, _ := processRows(9006311); row, ok := rows[9006311]; return row, ok }()
			if got := k.told(); len(got) != 0 || runs != item.untouched {
				t.Errorf("%s: told %q; the earlier one runs: %v", item.name, got, runs)
			}
			k.end()
			if r.wait(t, time.Minute); r.code != item.code {
				t.Errorf("%s: %d %q", item.name, r.code, r.errs)
			}
			if item.untouched {
				k.stop()
			}
		}
		row := rows[consumer]
		e.ps.setRow(consumer, &row)
		fails := "listener ended (exit 1): lane subscribe: refused: no such pane"
		codexCaller(t, e, "t-2")
		supervisors(t, e, &fails)
		k.earlier(listenerOfT1, func() {})
		if code, out, errs := e.start(checks, "lane-b", "--kind", "claude"); code != 0 ||
			!strings.Contains(out, "codex listener: none (it ended: ") || len(k.told()) != 0 {
			t.Errorf("a start whose listener fails: %d %s %s; told %q", code, out, errs, k.told())
		}
	})
}

// The message is sent, and logged, beside the listener's own loop, which arms the lanes it finds meanwhile: it touches none
// of that loop's state.
func TestTheMessageOfATakeoverSharesNothingWithTheListenersLoop(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		e.statePath("lane-a", ".lane") // the engine's settings
		recordedFor(t, e, "t-2", "g-2", 0)
		saved := queueCodexUntil
		t.Cleanup(func() { queueCodexUntil = saved })
		queueCodexUntil = func(string, string, <-chan struct{}) error { return nil }
		told := make(chan struct{})
		go func() {
			defer close(told)
			for range 300 {
				tellReplacedThread(e.fake.Own, "t-1", "g-2", nil)
			}
		}()
		for armed := 0; ; armed++ {
			ArmLive(fmt.Sprint("lane-", armed%50))
			select {
			case <-told:
				if lines := strings.Count(fileText(codexKept.logPath(e.fake.Own)), "told the thread"); lines != 300 || armed == 0 {
					t.Errorf("%d lines, %d lanes armed", lines, armed)
				}
				return
			default:
			}
		}
	})
}

// Nobody waits for that message: not the start that takes the pane, nor the events of the listener that sends it.
func TestATakeoverWaitsForNoMessage(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks, fails := e.logins(), ""
		k := newTakeover(t, e)
		k.slow = seconds(CodexQueueTimeoutS)
		codexCaller(t, e, "t-2")
		supervisors(t, e, &fails)
		k.earlier(listenerOfT1, func() {})
		began := time.Now()
		if code, out, errs := e.start(checks, "lane-b", "--kind", "claude"); code != 0 || !strings.Contains(out, "codex listener: started") {
			t.Errorf("%d %s %s", code, out, errs)
		}
		if took := time.Since(began); took > 5*time.Second {
			t.Errorf("the start took %v", took)
		}
		os.Unsetenv("CODEX_THREAD_ID")
		e.ps.setRow(int64(os.Getpid()), &processRow{int64(os.Getppid()), 0, 0, 1000, "lane subscribe --mine"})
		k.stop() // the start's stand-in listener took no lock
		recordedFor(t, e, "t-2", "g-2", 0)
		k.earlier(listenerOfT1, func() {})
		r := k.listens()
		time.Sleep(time.Second) // sleep virtual: it is up and is telling t-1
		if got := k.told(); !slices.Equal(got, []string{"t-1"}) {
			t.Errorf("told %q", got)
		}
		os.WriteFile(k.result, []byte("done\nRESULT: done\n"), 0o644)
		e.idle(k.pane)
		time.Sleep(10 * time.Second) // sleep virtual: past the grace of an idle lane, not of that message
		if !slices.ContainsFunc(k.asked(), func(message string) bool {
			return strings.HasPrefix(message, "t-2 ") && strings.Contains(message, "lane-event result ")
		}) {
			t.Errorf("its events waited: %q", k.asked())
		}
		log := func() string { return fileText(codexKept.logPath(e.fake.Own)) }
		marker, _ := ListenerMarker(e.fake.Own)
		lock, _ := SubscribeLock(e.fake.Own)
		ends := func(what, says string, within time.Duration) {
			t.Helper()
			k.end()
			began := time.Now()
			time.Sleep(500 * time.Millisecond) // sleep virtual: its other work ended by then
			if exists(marker) || !isFree(t, lock) {
				t.Errorf("%s: it holds the pane while it ends that message", what)
			}
			r.wait(t, time.Minute)
			if took := time.Since(began); r.code != 0 || took > within || !strings.Contains(log(), says) {
				t.Errorf("%s: it ended in %v: %d %q, log %s", what, took, r.code, r.errs, log())
			}
		}
		ends("a message that hangs", "was not told: codex queue was stopped", 3*time.Second)
		k.slow = 3 * time.Second
		k.earlier(listenerOfT1, func() {})
		r = k.listens()
		time.Sleep(2 * time.Second) // sleep virtual: a second is left of that message
		ends("a message that takes its time", "told the thread whose listener", 2*time.Second)
	})
}

// A start that ends on its harness's first dialog left a lane that runs: its events are told too.
func TestAStartThatStopsOnADialogEnsuresTheCodexListener(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks, fails := e.logins(), ""
		codexCaller(t, e, "t-1")
		argvs, _ := supervisors(t, e, &fails)
		e.fake.opened = func(pane *fakes.Pane) { pane.Agent, pane.Note = strPtr("blocked"), strPtr("trust?") }
		if code, out, errs := e.start(checks, "lane-a", "--kind", "claude"); code != 3 || len(*argvs) != 1 ||
			!strings.Contains(out, "codex listener: started") {
			t.Errorf("%d %s %s: started %q", code, out, errs, *argvs)
		}
	})
}

// Whose Codex it is: Codex's own process in the pane, however it was started there, and no listener where codex queue
// would not reach the caller or the pane may be another Codex's.
func TestACodexListenerIsOnlyForAThreadItsPaneIsKnownToRun(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		checks, own, fails := e.logins(), e.fake.Own, ""
		self := int64(os.Getpid())
		argvs, _ := supervisors(t, e, &fails)
		row := func(pid int64, parent, group, front, since int64, command string) func() {
			return func() { e.ps.setRow(pid, &processRow{parent, group, front, since, command}) }
		}
		all := func(steps ...func()) func() {
			return func() {
				for _, step := range steps {
					step()
				}
			}
		}
		other := row(9006400, 9006399, 9006400, 9006400, 840, "codex resume")
		for index, item := range []struct {
			name     string
			change   func()
			consumer int64  // of the listener started; 0 for none
			says     string // what the start says of it; "" for nothing. "cannot tell": it is refused, for what follows
		}{
			{"below a script in the foreground", all(row(codexPID, 9004242, codexPID, codexPID, 850, "/bin/bash ./run-codex"),
				row(9006202, codexPID, codexPID, codexPID, 851, "/opt/codex/codex")), 9006202, "started"},
			{"started by node", all(row(codexPID, 9004242, codexPID, codexPID, 850, "node /opt/bin/codex"),
				row(9006202, codexPID, codexPID, codexPID, 851, "/opt/vendor/codex/codex")), 9006202, "started"},
			{"the pane's program itself", all(row(9004242, 1, 9004242, 9004242, 800, "codex"), func() { e.ps.setRow(codexPID, nil) }),
				9004242, "started"},
			{"an embedded Codex elsewhere", row(9006400, 9006399, 9006400, 9006400, 840,
				"codex --dangerously-bypass-approvals-and-sandbox --dangerously-bypass-hook-trust"), codexPID, "started"},
			{"another Codex", other, 0, "cannot tell: another Codex runs on this machine and "},
			{"another Codex, the pane known by its thread", all(other, func() { e.fake.ownSession = "t-1" }), codexPID, "started"},
			{"embedded in its pane", all(row(self, 9006101, 9006101, codexPID, 1000, "lane start"),
				row(9006101, codexPID, 9006101, codexPID, 990, "zsh -c lane start"),
				row(codexPID, 9004242, codexPID, codexPID, 850, "codex --no-daemon")), 0,
				"codex listener: none (an embedded Codex, which codex queue never reaches)"}, // #597: its own line, no listener
			{"an embedded one in the pane named", row(codexPID, 9004242, codexPID, codexPID, 850, "codex --no-daemon"), 0,
				"cannot tell: no Codex on the shared app-server runs in any of its panes"},
			{"an embedded one in front of it", all(row(codexPID, 9004242, codexPID, 9006202, 850, "codex"),
				row(9006202, codexPID, 9006202, 9006202, 851, "codex --no-daemon")), 0, "none started (the Codex in the foreground of your pane "},
			{"no Codex in the pane", func() { e.ps.setRow(codexPID, nil) }, 0,
				"cannot tell: no Codex on the shared app-server runs in any of its panes"},
			{"in the background there", row(9004242, 1, 9004242, 9004242, 800, "zsh"), 0, ""}, // set below
			{"no thread", func() { os.Unsetenv("CODEX_THREAD_ID") }, 0, ""},
			{"not run by Codex", row(9006101, 1, 9006101, -1, 990, "cron"), 0, ""},
		} {
			*argvs = nil
			e.fake.ownSession = ""
			for _, pid := range []int64{9006202, 9006400, listenerPID, supervisor} {
				e.ps.setRow(pid, nil)
			}
			codexCaller(t, e, "t-1")
			t.Setenv(paneEnvOf[e.name], own) // a refused start's process has none by its end
			item.change()
			if item.name == "in the background there" {
				e.ps.setRow(codexPID, &processRow{9004242, codexPID, 9004242, 850, "codex"})
				item.says = "none started (no Codex runs in the foreground"
			}
			name, flags := fmt.Sprint("lane-", index), []string{"--kind", "claude"}
			if why, refused := strings.CutPrefix(item.says, "cannot tell: "); refused {
				if code, _, errs := e.start(checks, name, flags...); code != 1 || !strings.Contains(errs, " pane this Codex is in: "+why) {
					t.Errorf("%s: not refused: %d %s", item.name, code, errs)
				}
				t.Setenv(paneEnvOf[e.name], own)
				flags, item.says = append(flags, "--workspace", "ws1"), "none started ("+why // it asks for no pane of the caller's
			}
			code, out, errs := e.start(checks, name, flags...)
			var want []string
			if item.consumer != 0 {
				want = []string{fmt.Sprintf(supervised, "t-1", item.consumer, own)}
			}
			if code != 0 || !slices.Equal(*argvs, want) || strings.Contains(out, "codex listener: ") != (item.says != "") ||
				!strings.Contains(out, item.says) {
				t.Errorf("%s: %d %s %s\nstarted %q, want %q", item.name, code, out, errs, *argvs, want)
			}
			wake := "lane send and lane wait wake this thread"
			if strings.Contains(item.says, "an embedded Codex") {
				wake = "a lane wait per event; it detaches and notifies instead of waking you"
			}
			if item.consumer == 0 && item.says != "" && !strings.Contains(out, wake) {
				t.Errorf("%s: it names no other wake: %s", item.name, out)
			}
		}
	})
}

// queued stands in for `codex queue`: what it was asked, and answers with fail's error.
func queued(t *testing.T, fail func(message string) error) func() []string {
	var mu sync.Mutex
	var asked []string
	saved := queueCodex
	t.Cleanup(func() { queueCodex = saved })
	queueCodex = func(thread, message string) error {
		mu.Lock()
		defer mu.Unlock()
		if err := fail(message); err != nil {
			return err
		}
		asked = append(asked, thread+" "+message)
		return nil
	}
	return func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(asked) }
}

// codexListen runs e's Codex listener for thread t-1.
func codexListen(e *engine) *ran {
	return e.background("subscribe", "--mine", "--codex-thread", "t-1", "--consumer-pid", fmt.Sprint(os.Getppid()))
}

// pushedID is the id of a pushed event.
func pushedID(message string) string {
	_, line, _ := strings.Cut(message, "\n")
	return idOf(line)
}

func TestACodexListenersCursorMovesOnlyOnceItsPushExitedZero(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, result := sentWorking(t, e, "lane-a")
		cursor, down := cursorFile(e, "lane-a"), true
		var refused, early []string
		asked := queued(t, func(message string) error {
			if strings.Contains(message, "lane-event result ") {
				early = append(early, fmt.Sprint(readJSON(cursor).Truthy("result")))
				if down {
					refused = append(refused, message)
					return errors.New("codex queue exit 1: no app-server")
				}
			}
			return nil
		})
		closed := make(chan struct{})
		saved := subscribeClosed
		t.Cleanup(func() { subscribeClosed = saved })
		subscribeClosed = func(io.Writer) <-chan struct{} { t.Error("it watches an output it does not write"); return nil }
		anyExited = func(...liveProcess) <-chan struct{} { return closed } // restored with the engine's
		end := sync.OnceFunc(func() { close(closed) })
		e.unblock(end)
		first := codexListen(e)
		time.Sleep(time.Second) // sleep virtual: its resync is told by then
		if got := asked(); len(got) != 0 {
			t.Errorf("a lane the caller knows all of was pushed: %q", got)
		}
		os.WriteFile(result, []byte("done\nRESULT: done\n"), 0o644)
		e.idle(pane)
		first.wait(t, time.Minute)
		if first.code != 1 || first.out != "" || !strings.Contains(first.errs, "codex queue exit 1: no app-server") ||
			len(refused) != 1 || readJSON(cursor).Truthy("result") {
			t.Fatalf("its push failed: %d %q %q, asked %q", first.code, first.out, first.errs, refused)
		}
		down = false
		second := codexListen(e)
		time.Sleep(time.Second) // sleep virtual: its resync and the result are told by then
		got := asked()
		if len(got) != 2 || !strings.Contains(got[0], "\nlane-event resync ") || pushedID(got[1]) != pushedID(refused[0]) ||
			!strings.HasPrefix(got[1], "t-1 "+codexEventHead+"\nlane-event result ") ||
			!strings.HasPrefix(refused[0], codexEventHead+"\nlane-event result id=lane-a.") ||
			!strings.HasSuffix(refused[0], " next: lane result lane-a") {
			t.Errorf("told again: %q, first %q", got, refused)
		}
		if !readJSON(cursor).Truthy("result") || !slices.Equal(early, []string{"false", "false"}) {
			t.Errorf("the cursor after the push %v, as it was pushed %v", readJSON(cursor), early)
		}
		if log := fileText(codexKept.logPath(e.fake.Own)); !strings.Contains(log, "pushed lane-a.") || strings.Contains(log, "t-1") {
			t.Errorf("its log: %q", log)
		}
		os.Rename(LaneDir("lane-a"), e.base+"/closed-a")
		second.wait(t, time.Minute)
		if second.code != 0 || second.out != "" || len(asked()) != 2 {
			t.Errorf("its last lane closed: %d %q %q, pushed %q", second.code, second.out, second.errs, asked()[2:])
		}
	})
}

// Only exit 0 is a push; what is said of any other names no thread.
func TestACodexQueueIsAPushOnlyWhenItExitsZero(t *testing.T) {
	osTest(t, "lane runs a codex script (fakeCodexOn): a real child process")
	eachBackend(t, func(t *testing.T, e *engine) {
		e.constants(map[string]any{"mux_lane.config.CODEX_QUEUE_TIMEOUT_S": 2.0})
		e.statePath("lane-a", ".lane") // the engine's settings
		e.boundOnceRun()               // the hung one too: timed out once it ran (#600)
		for body, want := range map[string]string{"exit 0": "", "echo \"no thread $3\" >&2; exit 1": "codex queue exit 1: no thread <thread>",
			"exec sleep 10": "codex queue timed out after 2 s"} {
			calls, got := e.fakeCodexOn(body), ""
			if err := queueCodex("t-1", "an event"); err != nil {
				got = err.Error()
			}
			if got != want || !strings.HasSuffix(fileText(calls), "queue --thread t-1 --message an event\n") {
				t.Errorf("%s: %q, want %q; asked %q", body, got, want, fileText(calls))
			}
		}
	})
}

// A thread's id is taken out before what a listener said is cut to its length: no part of it stays.
func TestACodexListenersLogKeepsNoPartOfAThread(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		e.ps.setRow(codexPID, &processRow{9004242, codexPID, codexPID, 850, "codex"})
		recorded(t, e, "g-1", 0)
		saved := runKeptListener
		t.Cleanup(func() { runKeptListener = saved })
		runKeptListener = func(string) keptRun {
			return keptRun{1, "lane subscribe: refused: " + strings.Repeat("x", 365) + " thread-0123456789\n", 0}
		}
		e.run("subscribe", "--mine", "--codex-thread", "thread-0123456789", "--consumer-pid", fmt.Sprint(codexPID), "--as",
			e.fake.Own, "--generation", "g-1", "--supervise")
		if log := fileText(codexKept.logPath(e.fake.Own)); !strings.Contains(log, "xxx <th") || strings.Contains(log, "thread-") {
			t.Errorf("its log: %q", log)
		}
	})
}

func TestACodexListenersSupervisorFollowsItsExits(t *testing.T) {
	failed, killed := keptRun{1, "lane subscribe: its line could not be written (codex queue t-1)\n", 0}, keptRun{-1, "", 0}
	refusal := keptRun{1, "lane subscribe: refused: no harness of t-1\n", 0}
	steady := keptRun{-1, "", time.Hour}
	repeat := func(run keptRun, times int) (runs []keptRun) {
		for range times {
			runs = append(runs, run)
		}
		return runs
	}
	for _, item := range []struct {
		name    string
		runs    []keptRun
		waited  time.Duration
		reports string // its one report, "" for none
	}{
		{"its lanes or its Codex ended", []keptRun{{0, "", 0}}, 0, ""},
		{"replaced", []keptRun{{ReplacedExit, "lane subscribe: a newer listener", 0}}, 0, ""},
		{"refused at its first start", []keptRun{refusal}, 0, ""}, // the start that waits for it says it
		{"refused at a restart", []keptRun{killed, refusal}, time.Second, "refused at its restart: "},
		{"killed, then failed, then ended", []keptRun{killed, failed, {143, "", 0}, {}}, 7 * time.Second, ""},
		{"it keeps failing", repeat(failed, keeperRestarts+1), (1 + 2 + 4 + 8 + 16 + 32 + 60 + 60) * time.Second, "failed 9 times in a row"},
		{"a steady run between", append(append(repeat(killed, 5), steady), failed, keptRun{}), (1 + 2 + 4 + 8 + 16 + 1 + 2) * time.Second, ""},
	} {
		t.Run(item.name, func(t *testing.T) {
			eachBackendVirtual(t, func(t *testing.T, e *engine) {
				e.ps.setRow(codexPID, &processRow{9004242, codexPID, codexPID, 850, "codex"})
				recorded(t, e, "g-1", 0)
				asked := queued(t, func(string) error { return nil })
				ran := 0
				saved := runKeptListener
				t.Cleanup(func() { runKeptListener = saved })
				runKeptListener = func(string) keptRun { ran++; return item.runs[min(ran, len(item.runs))-1] }
				began := time.Now()
				code, out, errs := e.run("subscribe", "--mine", "--codex-thread", "t-1", "--consumer-pid", fmt.Sprint(codexPID),
					"--as", e.fake.Own, "--generation", "g-1", "--supervise")
				took := time.Since(began).Truncate(time.Second)
				ends := item.runs[len(item.runs)-1]
				if want := map[bool]int{true: 1}[ends.code == 1]; code != want || out != "" || errs != "" || ran != len(item.runs) ||
					took != item.waited {
					t.Errorf("%d %q %q: ran %d times in %v, want %d in %v", code, out, errs, ran, took, len(item.runs), item.waited)
				}
				if got := asked(); len(got) != map[bool]int{true: 1}[item.reports != ""] || len(got) == 1 &&
					(!strings.HasPrefix(got[0], "t-1 [lane listener] ") || !strings.Contains(got[0], item.reports)) {
					t.Errorf("reported %q, want %q", got, item.reports)
				}
				if log := fileText(codexKept.logPath(e.fake.Own)); strings.Contains(log, "t-1") || !strings.Contains(log, "listener ended (exit ") {
					t.Errorf("its log: %q", log)
				}
			})
		})
	}
}

// A supervisor superseded as its listener ended for good reports nothing, in the thread or as a notification: the lanes
// are listened to.
func TestASupersededCodexSupervisorReportsNothing(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		e.ps.setRow(codexPID, &processRow{9004242, codexPID, codexPID, 850, "codex"})
		saved := runKeptListener
		t.Cleanup(func() { runKeptListener = saved })
		refusal := keptRun{1, "lane subscribe: refused: no harness\n", 0}
		for _, item := range []struct {
			name string
			at   int     // the run that ends as it is superseded (0: as its message is queued)
			last keptRun // how its last run ends
			runs int
			asks int // the messages it tries to queue
		}{
			{"refused at its restart", 2, refusal, 2, 0},
			{"failed too often", keeperRestarts + 1, keptRun{-1, "", 0}, keeperRestarts + 1, 0},
			{"while its message was queued", 0, refusal, 2, 1},
		} {
			recorded(t, e, "g-1", 0)
			asks, ran := 0, 0
			savedQueue := queueCodex
			queueCodex = func(string, string) error { // it takes its time, and fails
				asks++
				recorded(t, e, "g-2", 0)
				return errors.New("codex queue timed out after 30 s")
			}
			runKeptListener = func(string) keptRun {
				if ran++; ran == item.at {
					recorded(t, e, "g-2", 0)
				}
				if ran == item.runs {
					return item.last
				}
				return keptRun{-1, "", 0}
			}
			e.run("subscribe", "--mine", "--codex-thread", "t-1", "--consumer-pid", fmt.Sprint(codexPID), "--as", e.fake.Own,
				"--generation", "g-1", "--supervise")
			queueCodex = savedQueue
			if ran != item.runs || asks != item.asks || len(e.fake.noticeList()) != 0 {
				t.Errorf("%s: ran %d times, asked %d times, notices %v", item.name, ran, asks, e.fake.noticeList())
			}
		}
	})
}

// What ends a supervisor between two runs: its Codex, or another listener of the pane; and one per caller and thread.
func TestACodexListenersSupervisorStartsNoneBesideAnotherNorForADeadCodex(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		e.ps.setRow(codexPID, &processRow{9004242, codexPID, codexPID, 850, "codex"})
		queued(t, func(string) error { return nil })
		recorded(t, e, "g-1", 0)
		savedRun, savedExited := runKeptListener, anyExited
		t.Cleanup(func() { runKeptListener, anyExited = savedRun, savedExited })
		gone, ran := make(chan struct{}), 0
		anyExited = func(processes ...liveProcess) <-chan struct{} {
			if !slices.Equal(processes, []liveProcess{{codexPID, 850}}) {
				t.Errorf("it lives by %v", processes)
			}
			return gone
		}
		during := func() {}
		runKeptListener = func(string) keptRun { ran++; during(); return keptRun{-1, "", 0} }
		supervise := func(what string, code, runs int) {
			t.Helper()
			ran = 0
			got, _, errs := e.run("subscribe", "--mine", "--codex-thread", "t-1", "--consumer-pid", fmt.Sprint(codexPID), "--as",
				e.fake.Own, "--generation", "g-1", "--supervise")
			if got != code || ran != runs || errs != "" {
				t.Errorf("%s: %d %q, ran %d times", what, got, errs, ran)
			}
		}
		during = func() { marked(t, e) }
		supervise("another listener took over", 0, 1)
		path, _ := ListenerMarker(e.fake.Own)
		os.Remove(path)
		during = func() { recorded(t, e, "g-2", 0) } // /new in the same Codex, its listener not up yet
		supervise("a later start's is the pane's", 0, 1)
		log := codexKept.logPath(e.fake.Own)
		os.WriteFile(log, []byte("the later one's\n"), 0o644)
		during = func() {}
		supervise("a later start's was before its first run", 0, 0)
		if got := fileText(log); got != "the later one's\n" {
			t.Errorf("the later one's log: %q", got)
		}
		recorded(t, e, "g-1", 0)
		during = func() { // superseded while its listener ran: what it logs then would read as the later one's
			if ran == 1 {
				recorded(t, e, "g-2", 0)
				os.WriteFile(log, []byte("the later one's\n"), 0o644)
			}
		}
		supervise("superseded during a run", 0, 1)
		if got := fileText(log); got != "the later one's\n" {
			t.Errorf("the later one's log, a run ended: %q", got)
		}
		os.Remove(path)
		recorded(t, e, "g-1", 0)
		during = func() { // an earlier start's listener is not another that took over
			codexUp(e, 9006311, otherSupervisor, "g-0")
			if ran == 2 {
				e.ps.setRow(9006311, nil)
				recorded(t, e, "g-2", 0)
			}
		}
		supervise("an earlier start's listener still up", 0, 2)
		recorded(t, e, "g-1", 0)
		during = func() { close(gone) }
		supervise("its Codex ended", 0, 1)
		e.ps.setRow(codexPID, nil)
		supervise("no such Codex", 1, 0)
	})
}

func TestACodexListenersArgumentsAreChecked(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		for _, item := range []struct{ argv, says string }{
			{"--supervise", "--supervise keeps a --codex-thread listener"},
			{"--codex-thread -x", ""},
			{"--codex-thread=--message --consumer-pid 9", "takes a thread's id"},
			{"--codex-thread t-1 --consumer-pid 9 --json", "writes nothing"},
			{"--codex-thread t-1", "needs --consumer-pid"},
			{"--codex-thread t-1 --consumer-pid 9 --supervise", "--supervise needs --as"},
			{"--codex-thread t-1 --consumer-pid 9 --supervise --as ../x", "--supervise needs --as"},
			{"--codex-thread t-1 --consumer-pid 9 --supervise --as w1:p1", "--supervise needs --generation"},
		} {
			if code, out, errs := e.run(append([]string{"subscribe", "--mine"}, strings.Fields(item.argv)...)...); code != 2 || out != "" ||
				!strings.Contains(errs, item.says) {
				t.Errorf("%s: %d %q %q", item.argv, code, out, errs)
			}
		}
		// a listener's own refusal is what its supervisor takes for one
		code, _, errs := e.run("subscribe", "--mine", "--codex-thread", "t-1", "--consumer-pid", "9006666")
		if !(keptRun{code: code, stderr: errs}).refused() {
			t.Errorf("not read as a refusal: %d %q", code, errs)
		}
	})
}
