package lane

// #444 PR 2: `lane watch --mine` follows every open lane whose coordinator is the caller's pane, joins the lanes
// started (and first sent to) while it runs, never fires on a fresh lane before its first send, drops the lanes
// closed meanwhile and ends once none is left; a send --no-wait to one of them says the watch carries on. On the Rex
// and Herdr fakes in process (a lane's start and send made before the run, its directory put in place while it runs,
// as a concurrent start and send write it), the Rex and Herdr CLI fakes, and the forwarding fixtures of both.

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// putTree copies every file under from into to (directories made, files replaced atomically), the record last.
func putTree(t *testing.T, from, to, record string) {
	t.Helper()
	var last string
	err := filepath.WalkDir(from, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, _ := filepath.Rel(from, path)
		target := filepath.Join(to, relative)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if target == record {
			last = path
			return nil
		}
		swapFile(t, target, readBytes(t, path))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if last != "" {
		swapFile(t, record, readBytes(t, last))
	}
}

// sentWorking is lane started and sent a new task, its agent working on it: its pane and result file.
func sentWorking(t *testing.T, e *engine, lane string) (string, string) {
	t.Helper()
	pane := e.lane(lane, "idle")
	where := e.where(pane) // the pane's instance in its start record, as start writes it: a watch reads the record by it
	e.updateStart(lane, func(data *jsonvalue.Object) { data.Set("server", where.Server); data.Set("instance", where.Instance) })
	if code, out, errs := e.run("send", lane, "task", "--no-wait", "--new-result"); code != 0 {
		t.Fatal(out, errs)
	}
	record, _ := e.assignment(pane, lane)
	e.setAgent(pane, "working")
	return pane, jsonvalue.Str(record.Value("result_path"))
}

func TestAMineWatchJoinsALaneStartedAndSentToWhileItRuns(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		sentWorking(t, e, "lane-a")
		// another coordinator's lane, its result written: a watch of it would end at once
		e.lane("lane-o", "idle")
		e.updateStart("lane-o", func(data *jsonvalue.Object) { data.Set("coordinator", "w7:p7") })
		other := e.assign("lane-o", "")
		os.WriteFile(other, []byte("theirs\nRESULT: done\n"), 0o644)
		// lane-b's start and first send, kept aside: they happen while the watch runs
		paneB, resultB := sentWorking(t, e, "lane-b")
		logA, logB, startB := e.statePath("lane-a", ".log"), e.statePath("lane-b", ".log"), e.statePath("lane-b", ".lane")
		dirB, recordB := LaneDir("lane-b"), RecordFile("lane-b")
		aside := e.base + "/aside-b"
		if err := os.Rename(dirB, aside); err != nil {
			t.Fatal(err)
		}

		r := e.background("watch", "--mine", "--foreground", "--timeout-min", "0.3")
		if !waitUntil(5*time.Second, func() bool { return strings.Contains(fileText(logA), "watch armed lanes=lane-a ") }) {
			r.wait(t, 20*time.Second)
			t.Fatalf("the watch never armed: %d %s %s", r.code, r.out, r.errs)
		}
		relative, _ := filepath.Rel(dirB, startB)
		os.MkdirAll(filepath.Dir(startB), 0o755) // lane-b started: its start record, no send yet
		swapFile(t, startB, readBytes(t, filepath.Join(aside, relative)))
		if !r.stillRunning(3 * time.Second) {
			t.Fatalf("it ended on a fresh lane: %d %s %s", r.code, r.out, r.errs)
		}
		joined := strings.Contains(fileText(logB), "watch armed lanes=lane-a,lane-b ")
		putTree(t, aside, dirB, recordB) // its first send
		os.WriteFile(resultB, []byte("done\nRESULT: done\n"), 0o644)
		r.wait(t, 20*time.Second)
		if !joined || r.code != 0 || !strings.Contains(r.out, resultB+" ends with 'RESULT: done'") ||
			strings.Count(r.out, "ends with") != 1 || strings.Contains(r.out, "lane-o") ||
			!strings.Contains(r.out, "Re-arm: lane watch --mine --timeout-min 0.3") {
			t.Fatalf("joined %v: %d %s %s\n%s", joined, r.code, r.out, r.errs, fileText(logB))
		}
		if delivered, _ := e.assignment(paneB, "lane-b"); delivered.Value("delivered") != digestOf(t, resultB) {
			t.Errorf("not delivered: %v", delivered)
		}
		// delivered once: the next --mine watch owes lane-b's result nothing
		code, out, errs := e.run("watch", "--mine", "--foreground", "--timeout-min", "0.03")
		if code != 0 || strings.Contains(out, "ends with") || !strings.Contains(out, "no event from lane-a, lane-b") {
			t.Errorf("again: %d %s %s", code, out, errs)
		}
	})
}

func TestAMineWatchDropsClosedLanesAndEndsWhenNoneIsLeft(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		code, out, errs := e.run("watch", "--mine", "--foreground", "--timeout-min", "0.05")
		if code != 0 || !strings.Contains(out, "none of your lanes is open (coordinator "+e.fake.Own+"): nothing to watch") {
			t.Fatalf("none: %d %s %s", code, out, errs)
		}
		sentWorking(t, e, "lane-a")
		sentWorking(t, e, "lane-b")
		logB, dirA, dirB := e.statePath("lane-b", ".log"), LaneDir("lane-a"), LaneDir("lane-b")
		r := e.background("watch", "--mine", "--foreground", "--timeout-min", "0.3")
		if !waitUntil(5*time.Second, func() bool { return strings.Contains(fileText(logB), "watch armed lanes=lane-a,lane-b ") }) {
			r.wait(t, 20*time.Second)
			t.Fatalf("the watch never armed: %d %s %s", r.code, r.out, r.errs)
		}
		os.Rename(dirB, e.base+"/closed-b") // lane close moves it to the archive
		if !r.stillRunning(2500 * time.Millisecond) {
			t.Fatalf("it ended with lane-a open: %d %s %s", r.code, r.out, r.errs)
		}
		os.Rename(dirA, e.base+"/closed-a")
		r.wait(t, 10*time.Second)
		if r.code != 0 || !strings.Contains(r.out, "none of your lanes is open any more (lane-b: closed: dropped; "+
			"lane-a: closed: dropped): nothing left to watch") || strings.Contains(r.out, "no event from") {
			t.Errorf("%d %s %s", r.code, r.out, r.errs)
		}
	})
}

func TestSendNoWaitSaysTheCallersMineWatchCarriesOn(t *testing.T) {
	osTest(t, "a real process stands for a wait or watch: lane reads its command line with ps")
	eachBackend(t, func(t *testing.T, e *engine) {
		e.lane("lane-a", "idle")
		e.assign("lane-a", "")
		e.lane("lane-o", "idle")
		e.updateStart("lane-o", func(data *jsonvalue.Object) { data.Set("coordinator", "w7:p7") })
		e.assign("lane-o", "")
		send := func(lane string) string {
			t.Helper()
			code, out, errs := e.run("send", lane, "more", "--no-wait")
			if code != 0 {
				t.Fatal(out, errs)
			}
			return out
		}
		// the caller's --mine watch, before it saw lane-a (no marker of lane-a's own)
		marker := filepath.Join(StateDir(), ".watch-mine", WatchPrefix+e.fake.Own+".pid")
		os.MkdirAll(filepath.Dir(marker), 0o755)
		watcher := sleeperOn(t, "lane", "watch", "--mine", "--foreground")
		writeJSONFile(t, marker, jsonvalue.NewObject("pid", watcher, "lane", "", "lanes", []any{}, "by", e.fake.Own,
			"mine", true, "panes", []any{e.fake.Own}))
		if out := send("lane-a"); !strings.Contains(out, fmt.Sprintf("Your watch (pid %d) carries on.", watcher)) {
			t.Error("the caller's lane:", out)
		}
		if out := send("lane-o"); !strings.Contains(out, "No wait is armed: lane wait lane-o, or lane watch.") {
			t.Error("another coordinator's lane:", out)
		}
		writeJSONFile(t, SettlingMarker(marker), jsonvalue.NewObject("pid", watcher))
		if out := send("lane-a"); !strings.Contains(out, fmt.Sprintf(" Your watch (pid %d) is delivering the outcome of "+
			"the send before and will wake you: when it does, re-arm with its Re-arm line (lane watch --mine follows "+
			"lane-a).", watcher)) {
			t.Error("the caller's settling watch:", out)
		}
	})
}

// mineScene is a multiplexer fixture as the --mine scenarios drive it: its lanes directory, `lane` (run and
// spawned), a fresh lane's start, and a send --no-wait of a task that keeps the lane working until finish is called
// (its result file and the send's stdout).
type mineScene struct {
	lanes string
	lane  func(args []string, extra ...string) laneRun
	spawn func(args []string, extra ...string) *spawned
	start func(name string)
	task  func(name string) (result, sent string, finish func())
}

// armedThere is how many times the lane's log, in lanes, says a watch armed on exactly the lanes want (in any order):
// on another machine, its watch there that a --mine watch here started.
func armedThere(lanes, lane string, want ...string) int {
	want = slices.Sorted(slices.Values(want))
	count := 0
	for _, line := range strings.Split(fileText(lanes+"/"+lane+"/.meta/log"), "\n") {
		_, armed, found := strings.Cut(line, "watch armed lanes=")
		if !found {
			continue
		}
		armed, _, _ = strings.Cut(armed, " ")
		if slices.Equal(slices.Sorted(slices.Values(strings.Split(armed, ","))), want) {
			count++
		}
	}
	return count
}

// armedBy is whether the lane's log says the spawned watch armed on it.
func armedBy(lanes, lane string, watch *spawned) bool {
	return strings.Contains(fileText(lanes+"/"+lane+"/.meta/log"), fmt.Sprintf("min pid=%d", watch.command.Process.Pid)) &&
		strings.Contains(fileText(lanes+"/"+lane+"/.meta/log"), "watch armed lanes=")
}

// mineReplacements: a --mine watch is replaced by the next --mine watch (exit 5), joins a lane started while it runs
// (a fresh one never fires), covers a send --no-wait to it, refuses a narrower explicit watch and is replaced by the
// union; a --mine watch armed again delivers the lane's result once.
func mineReplacements(t *testing.T, m mineScene) {
	watch := []string{"watch", "--mine", "--foreground", "--timeout-min", "1"}
	if none := m.lane([]string{"watch", "--mine", "--foreground", "--timeout-min", "0.05"}); none.code != 0 ||
		!strings.Contains(none.stdout, "none of your lanes is open (coordinator ") {
		t.Fatal("none:", none)
	}
	m.start("lane-x")
	m.task("lane-x")
	first := m.spawn(watch)
	if !waitUntil(20*time.Second, func() bool { return armedBy(m.lanes, "lane-x", first) }) {
		first.command.Process.Kill()
		t.Fatalf("the first watch never armed: %s", first.wait(t, 5*time.Second))
	}
	second := m.spawn(watch)
	if replaced := first.wait(t, 20*time.Second); replaced.code != ReplacedExit ||
		!strings.Contains(replaced.stdout, "replaced by a newer `lane watch --mine`") {
		t.Fatal("first:", replaced)
	}
	m.start("lane-y") // while it runs
	if !waitUntil(20*time.Second, func() bool { return armedBy(m.lanes, "lane-y", second) }) || !second.running() {
		second.command.Process.Kill()
		t.Fatalf("lane-y never joined: %s\n%s", second.wait(t, 5*time.Second), fileText(m.lanes+"/lane-y/.meta/log"))
	}
	// sleep absence: lane-y joined (armed): a fresh lane's outcome would have ended the watch by now
	time.Sleep(1500 * time.Millisecond)
	if !second.running() {
		t.Fatal("it ended on a fresh lane:", second.wait(t, time.Second))
	}
	result, sent, finish := m.task("lane-y")
	if !strings.Contains(sent, fmt.Sprintf("Your watch (pid %d) carries on.", second.command.Process.Pid)) {
		t.Error("send --no-wait:", sent)
	}
	if narrow := m.lane([]string{"watch", "lane-x", "--foreground", "--timeout-min", "0.02"}); narrow.code != 1 ||
		!strings.Contains(narrow.stderr, "already follows lane-x, lane-y, lane-x included") || !second.running() {
		t.Error("narrower:", narrow)
	}
	// a narrower watch that misses the --mine marker (read as it changed, ps failing) reads lane-x's own: it names
	// every lane the --mine watch follows, so it is refused too
	if markers, _ := filepath.Glob(m.lanes + "/.watch-mine/watch-*.pid"); len(markers) != 1 ||
		os.Rename(markers[0], markers[0]+".aside") != nil {
		t.Error("the --mine marker:", markers)
	} else {
		narrow := m.lane([]string{"watch", "lane-x", "--foreground", "--timeout-min", "0.02"})
		os.Rename(markers[0]+".aside", markers[0])
		if narrow.code != 1 || !strings.Contains(narrow.stderr, "already watches lane-x, lane-y, which partially "+
			"overlaps lane-x") || !second.running() {
			t.Error("narrower, the --mine marker missed:", narrow)
		}
	}
	// the union replaces the second watch as it arms; its timeout is the outcome, not its length: the shortest window
	if union := m.lane([]string{"watch", "lane-x", "lane-y", "--foreground", "--timeout-min", "0.02"}); union.code != 0 ||
		!strings.Contains(union.stdout, "no event from lane-x, lane-y") {
		t.Error("union:", union)
	}
	if replaced := second.wait(t, 20*time.Second); replaced.code != ReplacedExit ||
		!strings.Contains(replaced.stdout, "replaced by a newer `lane watch lane-x lane-y`") {
		t.Error("second:", replaced)
	}
	third := m.spawn(watch)
	if !waitUntil(20*time.Second, func() bool { return armedBy(m.lanes, "lane-y", third) }) {
		third.command.Process.Kill()
		t.Fatalf("the third watch never armed: %s", third.wait(t, 5*time.Second))
	}
	time.Sleep(1100 * time.Millisecond) // sleep mtime: a later mtime than the send's
	finish()                            // the send the second watch covered: the third reports it
	done := third.wait(t, 60*time.Second)
	if done.code != 0 || !strings.Contains(done.stdout, result+" ends with 'RESULT: done'") ||
		strings.Count(done.stdout, "ends with") != 1 || !strings.Contains(done.stdout, "Re-arm: lane watch --mine") {
		t.Error("third:", done)
	}
	if again := m.lane([]string{"watch", "--mine", "--foreground", "--timeout-min", "0.05"}); again.code != 0 ||
		strings.Contains(again.stdout, "ends with") {
		t.Error("again:", again)
	}
}

func TestARexMineWatchJoinsNewLanesAndIsReplacedOnlyByAWiderWatch(t *testing.T) {
	f := newRexFixture(t)
	mineReplacements(t, rexMineScene(t, f))
}

// rexMineScene is mineScene on the Rex CLI fake.
func rexMineScene(t *testing.T, f *rexFixture) mineScene {
	return mineScene{lanes: f.lanes, lane: f.lane, spawn: f.spawn,
		start: func(name string) { f.start(name, "claude", "idle") },
		task: func(name string) (string, string, func()) {
			result := f.nameResult(name, fmt.Sprintf("%s/%s-%d.md", f.tmp, name, time.Now().UnixNano()))
			working, gate := result+".working", result+".gate"
			sent := f.lane([]string{"send", name, fmt.Sprintf("hold:%s:%s:%s:RESULT: done", working, gate, result), "--no-wait"})
			if sent.code != 0 {
				t.Fatal(sent)
			}
			return result, sent.stdout, func() { writeScript(t, gate, "") }
		}}
}

func TestAHerdrMineWatchJoinsNewLanesAndIsReplacedOnlyByAWiderWatch(t *testing.T) {
	l := newLifecycle(t)
	l.constants["mux_lane.config.WATCH_POLL_S"] = 0.2
	mineReplacements(t, herdrMineScene(t, l))
}

// herdrMineScene is mineScene on the Herdr CLI fake.
func herdrMineScene(t *testing.T, l *lifecycle) mineScene {
	return mineScene{lanes: l.lanes(), lane: l.lane,
		spawn: func(args []string, extra ...string) *spawned {
			return l.spawn(args, append([]string{"LANE_IDLE_GRACE_S=600"}, extra...)...)
		},
		start: func(name string) { l.started(name) },
		task: func(name string) (string, string, func()) {
			sent := l.lane([]string{"send", name, "go", "--no-wait", "--new-result"})
			if sent.code != 0 {
				t.Fatal(sent)
			}
			l.setStatus(name, "working")
			result := l.assigned(name).Value("result_path").(string)
			return result, sent.stdout, func() {
				os.WriteFile(result, []byte("done\nRESULT: done\n"), 0o644)
				l.setStatus(name, "idle")
			}
		}}
}

// mineMachines is a forwarding fixture as the remote --mine scenario drives it: a lane here kept working, a lane
// started on the other machine, a result file named for a lane, and the environment that keeps lanes working.
type mineMachines struct {
	lanes      string
	peerLanes  string // the other machine's lanes
	lane       func(args []string, extra ...string) laneRun
	spawn      func(args []string, extra ...string) *spawned
	startHere  func(name string)
	startThere func(name string)
	nameResult func(name, path string) string
	settled    func(name string) // waits until lane name's agent ended its prompt (nil: it works until its result)
	tmp        string
	working    string
}

// mineAcrossMachines: a --mine watch armed on a lane here follows a lane started on another machine while it runs
// (its machine's watch added) and a second one there (that machine's watch started again with both), covers their
// sends, drops the first once it is closed, and delivers the second one's result once, with no replacement.
func mineAcrossMachines(t *testing.T, m mineMachines) {
	m.startHere("here-q")
	watch := m.spawn([]string{"watch", "--mine", "--foreground", "--timeout-min", "1"}, m.working)
	pid := watch.command.Process.Pid
	if !waitUntil(30*time.Second, func() bool { return armedBy(m.lanes, "here-q", watch) }) {
		watch.command.Process.Kill()
		t.Fatalf("the watch never armed: %s", watch.wait(t, 5*time.Second))
	}
	for i, name := range []string{"fwd-r", "fwd-s"} {
		m.startThere(name)
		m.nameResult(name, m.tmp+"/"+name+".md")
		sent := m.lane([]string{"send", name, "go", "--no-wait"})
		if sent.code != 0 || !strings.Contains(sent.stdout, fmt.Sprintf("Your watch (pid %d) carries on.", pid)) {
			t.Errorf("send to %s: %s", name, sent)
		}
		if m.settled != nil { // its prompt ended before its machine's watch starts again: no later event follows its result
			m.settled(name)
		}
		// the send this machine forwarded, as the watch re-arms a lane sent to while it delivered its outcome
		if noted, _ := jsonvalue.ReadObject(m.lanes + "/" + name + "/.meta/" + forwardedSendName).Value("send_id").(string); noted == "" {
			t.Errorf("no forwarded send noted for %s", name)
		}
		// its machine's watch (re)started, on every lane so far there
		there := []string{"fwd-r", "fwd-s"}[:i+1]
		if !waitUntil(30*time.Second, func() bool { return armedThere(m.peerLanes, name, there...) > 0 }) {
			t.Fatalf("its machine's watch never armed on %v: %s", there, fileText(m.peerLanes+"/"+name+"/.meta/log"))
		}
		if !watch.running() {
			t.Fatalf("it ended after %s: %s", name, watch.wait(t, time.Second))
		}
	}
	// fwd-r closed (its pointer here goes with its directory): dropped, its machine's watch started again without it
	before := armedThere(m.peerLanes, "fwd-s", "fwd-s")
	if err := os.Rename(m.lanes+"/fwd-r", m.tmp+"/closed-fwd-r"); err != nil {
		t.Fatal(err)
	}
	if !waitUntil(30*time.Second, func() bool { return armedThere(m.peerLanes, "fwd-s", "fwd-s") > before }) {
		t.Fatalf("its machine's watch never armed again without fwd-r: %s", fileText(m.peerLanes+"/fwd-s/.meta/log"))
	}
	os.WriteFile(m.tmp+"/fwd-s.md", []byte("findings\nRESULT: done\n"), 0o644)
	done := watch.wait(t, 60*time.Second)
	if done.code != 0 || !strings.Contains(done.stdout, "lane fwd-s: "+m.tmp+"/fwd-s.md ends with 'RESULT: done'") ||
		!strings.Contains(done.stdout, "(fwd-r: closed: dropped)") ||
		strings.Count(done.stdout, "ends with") != 1 || strings.Contains(done.stdout, "replaced") ||
		!strings.Contains(done.stdout, "Re-arm: lane watch --mine") {
		t.Fatal(done)
	}
	if again := m.lane([]string{"watch", "--mine", "--foreground", "--timeout-min", "0.05"}, m.working); again.code != 0 ||
		strings.Contains(again.stdout, "ends with") || !strings.Contains(again.stdout, "no event from") {
		t.Error("again:", again)
	}
}

func TestARexMineWatchFollowsLanesStartedOnAnotherMachineWhileItRuns(t *testing.T) {
	r := newForwardedRex(t)
	mineAcrossMachines(t, mineMachines{lanes: r.lanes, peerLanes: r.peerLanes, lane: r.lane, spawn: r.spawn, tmp: r.tmp,
		working: "FAKE_AGENT_MODE=working", startThere: r.startThere,
		nameResult: func(name, path string) string { return r.nameResult(name, path) },
		settled: func(name string) { // the fake agent goes idle 200 ms after its prompt: a watch woken before sees it work
			block := jsonvalue.Str(jsonvalue.ReadObject(r.peerLanes + "/" + name + "/.meta/lane.json").Value("pane_id"))
			if !waitUntil(10*time.Second, func() bool { return rexReported(t, r.peerState, block, "go") == "idle" }) {
				t.Fatalf("%s (%s) never went idle on its machine", name, block)
			}
		},
		startHere: func(name string) {
			if local := r.lane([]string{"start", name, "--kind", "claude", "--cwd", r.cwd}); local.code != 0 {
				t.Fatal(local)
			}
			result := r.nameResult(name, r.tmp+"/"+name+".md")
			hold := fmt.Sprintf("hold:%s.working:%s.gate:%s:RESULT: done", result, result, result)
			if sent := r.lane([]string{"send", name, hold, "--no-wait"}); sent.code != 0 {
				t.Fatal(sent)
			}
		}})
}

// rexReported is the state the last program status report of block, in the fake Rex whose state file is state, names
// since the fake agent there echoed prompt ("" for none, or before it echoed it).
func rexReported(t *testing.T, state, block, prompt string) string {
	t.Helper()
	blocks, _ := jsonvalue.ReadObject(state).Value("blocks").(*jsonvalue.Object)
	entry, _ := blocks.Value(block).(*jsonvalue.Object)
	out, _ := entry.Value("out").(string)
	text := fileText(out)
	at := strings.LastIndex(text, "> "+prompt+"\n")
	if at < 0 {
		return ""
	}
	reported := ""
	for _, report := range strings.Split(text[at:], "\x1b]7501;")[1:] {
		for _, pair := range strings.Split(strings.SplitN(report, "\x1b", 2)[0], ":") {
			if value, ok := strings.CutPrefix(pair, "state="); ok {
				reported = value
			}
		}
	}
	return reported
}

func TestAHerdrMineWatchFollowsLanesStartedOnAnotherMachineWhileItRuns(t *testing.T) {
	f := newForward(t)
	mineAcrossMachines(t, mineMachines{lanes: f.lanes, peerLanes: f.peer, lane: f.lane, spawn: f.spawn, tmp: f.base,
		working: "FAKE_STATE=working", startThere: func(name string) { f.start(name, nil) },
		nameResult: f.nameResult,
		startHere: func(name string) {
			if local := f.lane([]string{"start", name, "--kind", "claude", "--cwd", f.worktree}); local.code != 0 {
				t.Fatal(local)
			}
			f.nameResult(name, f.base+"/"+name+".md")
			if sent := f.lane([]string{"send", name, "go", "--no-wait"}); sent.code != 0 {
				t.Fatal(sent)
			}
		}})
}

func TestANewMineWatchReplacesAnEarlierMineWatchSettlingOrNot(t *testing.T) {
	osTest(t, "a real process stands for the earlier wait or watch: lane signals it when replaced")
	eachBackend(t, func(t *testing.T, e *engine) {
		e.lane("lane-a", "idle")
		result := e.assign("lane-a", "")
		own := e.fake.Own
		marker := filepath.Join(StateDir(), ".watch-mine", WatchPrefix+own+".pid")
		os.MkdirAll(filepath.Dir(marker), 0o755)
		for _, settling := range []bool{true, false} {
			// the caller's earlier --mine watch, its own marker only (it had not marked lane-a's yet)
			sleeper := groupSleeper(t, "lane", "watch", "--mine", "--foreground")
			pid := sleeper.Process.Pid
			writeJSONFile(t, marker, jsonvalue.NewObject("pid", pid, "lane", "", "lanes", []any{"lane-a"}, "by", own,
				"mine", true, "panes", []any{own}))
			if settling {
				writeJSONFile(t, SettlingMarker(marker), jsonvalue.NewObject("pid", pid))
			}
			os.WriteFile(result, []byte(fmt.Sprintf("settling %v\nRESULT: done\n", settling)), 0o644)
			code, out, errs := e.run("watch", "--mine", "--foreground", "--timeout-min", "0.02")
			told, _ := jsonvalue.Int(jsonvalue.ReadObject(ReplacedMarker(marker)).Value("pid"))
			by := jsonvalue.ReadObject(ReplacedMarker(marker)).Value("by")
			if code != 0 || !strings.Contains(out, "RESULT: done") || !exitedWithin(sleeper, 5*time.Second) ||
				told != int64(pid) || by != "lane watch --mine" {
				t.Errorf("settling %v: %d %s %s; running %v, told %v by %v", settling, code, out, errs,
					processAlive(pid), told, by)
			}
			os.Remove(ReplacedMarker(marker))
			os.Remove(SettlingMarker(marker))
			e.assign("lane-a", "") // the next round's result is news again
		}
	})
}

// sendWhileSettling makes afterWatch a send --no-wait to the lane whose record is at record while the watch settles
// (after its outcome, before its markers go); it reports whether the watch's marker read settling then.
func sendWhileSettling(t *testing.T, marker, record string) *bool {
	t.Helper()
	saved := afterWatch
	t.Cleanup(func() { afterWatch = saved })
	settling := new(bool)
	afterWatch = func() {
		*settling = settlingPid(marker, int64(os.Getpid()))
		swapFile(t, record, aNewerSend(t, readBytes(t, record)))
	}
	return settling
}

func TestAMineWatchReArmsALaneSentToWhileItSettled(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		e.lane("lane-a", "idle")
		result := e.assign("lane-a", "")
		os.WriteFile(result, []byte("first\nRESULT: done\n"), 0o644)
		mine := filepath.Join(StateDir(), ".watch-mine", WatchPrefix+e.fake.Own+".pid")
		code, out, errs := e.run("watch", "--mine", "--foreground", "--timeout-min", "0.02")
		if code != 0 || !strings.Contains(out, "RESULT: done") || !strings.Contains(out, "\nRe-arm: nothing left to watch") {
			t.Fatalf("not sent to: %d %s %s", code, out, errs)
		}
		result = e.assign("lane-a", "")
		os.WriteFile(result, []byte("second\nRESULT: done\n"), 0o644)
		settling := sendWhileSettling(t, mine, RecordFile("lane-a"))
		code, out, errs = e.run("watch", "--mine", "--foreground", "--timeout-min", "0.02")
		if code != 0 || !*settling || !strings.Contains(out, "RESULT: done") || strings.Contains(out, "nothing left to watch") ||
			!strings.Contains(out, "\nRe-arm: lane watch --mine --timeout-min 0.02 (it follows every open lane of yours, "+
				"the ones you start next included; still to report: lane-a)") {
			t.Errorf("sent to while it settled (settling %v): %d %s %s", *settling, code, out, errs)
		}
	})
}

func TestAMineWatchOverMachinesReArmsALocalLaneSentToWhileItSettled(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		e.lane("here-a", "idle")
		e.assign("here-a", "")
		e.lane("here-c", "idle")
		e.assign("here-c", "")
		pointer := e.statePath("far-b", pointerKind) // a lane of the caller's on box2
		os.MkdirAll(filepath.Dir(pointer), 0o755)
		writeJSONFile(t, pointer, jsonvalue.NewObject("machine", "box2", "backend", "herdr", "target", "box2",
			"pane_id", "w2:p2", "coordinator", e.fake.Own))
		record := RecordFile("here-a")
		before := readBytes(t, record)
		other := SendKey(jsonvalue.DecodeObject(string(readBytes(t, RecordFile("here-c")))))
		mine := filepath.Join(StateDir(), ".watch-mine", WatchPrefix+e.fake.Own+".pid")
		savedCall := fanOutCall
		t.Cleanup(func() { fanOutCall = savedCall })
		var judged string
		fanOutCall = func(target Target, command *Command, _ CallOptions) (*Answer, error) {
			if target.Local { // the local child delivers here-a's and here-c's settled outcomes
				return &Answer{Code: 0, Stdout: "lane watch: here-a: RESULT: done\nRe-arm: nothing left to watch",
					Trailer: jsonvalue.NewObject("rearm", []any{}, "settled",
						jsonvalue.NewObject("here-a", judged, "here-c", other))}, nil
			}
			return &Answer{Code: 0, Stdout: "lane watch: far-b: CHECKPOINT", Trailer: jsonvalue.NewObject("rearm",
				[]any{"far-b"})}, nil
		}
		for _, sent := range []bool{false, true} {
			swapFile(t, record, before)
			judged = SendKey(jsonvalue.DecodeObject(string(before)))
			settling := new(bool)
			if sent {
				settling = sendWhileSettling(t, mine, record)
			}
			code, out, errs := e.run("watch", "--mine", "--foreground", "--timeout-min", "1")
			want := "still to report: far-b)"
			if sent {
				want = "still to report: far-b, here-a)"
			}
			if code != 0 || (sent && !*settling) || !strings.HasSuffix(strings.TrimSpace(out), want) ||
				strings.Count(out, "Re-arm:") != 1 {
				t.Errorf("sent %v (settling %v): %d %s %s", sent, *settling, code, out, errs)
			}
			afterWatch = nil
		}
	})
}

func TestAMineWatchHoldsALaneItJoinsBetweenItsSendsBeginAndSubmit(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		sentWorking(t, e, "lane-b")
		_, record, _, next := settledAndAside(t, e) // lane-a idle on its send before, settled and told
		logB, dirA := e.statePath("lane-b", ".log"), LaneDir("lane-a")
		aside := e.base + "/aside-a"
		if err := os.Rename(dirA, aside); err != nil {
			t.Fatal(err)
		}
		relative, _ := filepath.Rel(dirA, record)
		swapFile(t, filepath.Join(aside, relative), withSubmitted(t, next, nil)) // its next send's Begin
		r := e.background("watch", "--mine", "--foreground", "--timeout-min", "0.15")
		if !waitUntil(5*time.Second, func() bool { return strings.Contains(fileText(logB), "watch armed lanes=lane-b ") }) {
			r.wait(t, 20*time.Second)
			t.Fatalf("the watch never armed: %d %s %s", r.code, r.out, r.errs)
		}
		putTree(t, aside, dirA, record) // lane-a, found between its send's Begin and Submit
		if !r.stillRunning(3 * time.Second) {
			t.Fatalf("it ended on the send before's screen: %d %s %s", r.code, r.out, r.errs)
		}
		r.wait(t, 20*time.Second)
		if !strings.Contains(r.out, "no event from lane-b, lane-a") || strings.Contains(r.out, "settled") {
			t.Errorf("%d %s %s", r.code, r.out, r.errs)
		}
	})
}
