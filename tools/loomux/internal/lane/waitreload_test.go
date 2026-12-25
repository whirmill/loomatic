package lane

// #444 PR 1: a running wait follows a send --no-wait to its lane (the record's send: its result file, its baseline),
// and a wait or watch holds a settled lane between a send's Begin and its submission's answer, after an unconfirmed
// one, and judges the original assignment again once a failed send restored it; send --no-wait says which of the
// caller's waits or watches carries on, or that it delivers an outcome of the send before and wakes the caller to
// re-arm; a wait on a lane of another machine keeps a marker of its caller's own. On the Rex and Herdr fakes in
// process (the sends made before the run, their records swapped in while it runs, as a concurrent send writes them),
// the Herdr CLI fake and the forwarding fixtures of both backends.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// swapFile replaces path with data atomically, as WriteAssignment does.
func swapFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path+".swap", data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".swap", path); err != nil {
		t.Fatal(err)
	}
}

func readBytes(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// withSubmitted is the record data with its submitted set to value (nil: Begin's, before the submission answers).
func withSubmitted(t *testing.T, data []byte, value any) []byte {
	t.Helper()
	record := jsonvalue.DecodeObject(string(data))
	if record.Len() == 0 {
		t.Fatalf("no record: %s", data)
	}
	record.Set("submitted", value)
	return []byte(jsonvalue.Dump(record))
}

// count is how many streams were opened so far.
func (w *wakes) count() int { w.mu.Lock(); defer w.mu.Unlock(); return len(w.streams) }

// stillRunning is whether r runs on for d.
func (r *ran) stillRunning(d time.Duration) bool {
	select {
	case <-r.done:
		return false
	case <-time.After(d):
		return true
	}
}

func TestARunningWaitFollowsASendNoWaitToItsLane(t *testing.T) {
	for _, kind := range []string{"addendum", "new-result", "brief"} {
		t.Run(kind, func(t *testing.T) {
			eachBackendVirtual(t, func(t *testing.T, e *engine) {
				w := fileWakes(t, e, 60, 60, nil)
				pane := e.lane("lane-a", "idle")
				if code, out, errs := e.run("send", "lane-a", "task", "--no-wait", "--new-result"); code != 0 {
					t.Fatal(out, errs)
				}
				first, _ := e.assignment(pane, "lane-a")
				firstPath := jsonvalue.Str(first.Value("result_path"))
				record, logPath := RecordFile("lane-a"), e.statePath("lane-a", ".log")
				before := readBytes(t, record)
				// the next send, made now and swapped in while the wait runs; stale is what the lane's files say of
				// the send before it (an outcome of that send, not of this one)
				stalePath, stale := firstPath, "RESULT: BLOCKED which port?\n"
				var sent []string
				switch kind {
				case "addendum": // the result file ends with the earlier answer when it is sent
					os.WriteFile(firstPath, []byte(stale), 0o644)
					sent = []string{"send", "lane-a", "use 8080", "--no-wait"}
				case "new-result":
					stale = "first pass\nRESULT: done\n"
					sent = []string{"send", "lane-a", "next", "--no-wait", "--new-result"}
				case "brief":
					stale = "first pass\nRESULT: done\n"
					e.briefed("lane-a", e.base+"/state/lane/lane-a/result-brief.md")
					sent = []string{"send", "lane-a", "--brief", "--no-wait"}
				}
				if code, out, errs := e.run(sent...); code != 0 {
					t.Fatal(out, errs)
				}
				next, _ := e.assignment(pane, "lane-a")
				newPath := jsonvalue.Str(next.Value("result_path"))
				if (kind == "addendum") != (newPath == firstPath) {
					t.Fatalf("%s: result file %s after %s", kind, newPath, firstPath)
				}
				after := readBytes(t, record)
				swapFile(t, record, before)
				os.Remove(firstPath)
				e.setAgent(pane, "working")

				r := e.background("wait", "lane-a", "--foreground", "--timeout-min", "0.25")
				w.stream(t, 0).quiet(t, 0)
				swapFile(t, record, after) // send --no-wait, while the wait runs
				reloaded := waitUntil(5*time.Second, func() bool {
					return strings.Contains(fileText(logPath), "wait: the record changed")
				})
				os.WriteFile(stalePath, []byte(stale), 0o644)
				early := !r.stillRunning(2500 * time.Millisecond)
				os.WriteFile(newPath, []byte("port 8080 in use\nRESULT: done\n"), 0o644)
				r.wait(t, 20*time.Second)
				if !reloaded || early || r.code != 0 || !strings.Contains(r.out, newPath+" ends with 'RESULT: done'") ||
					strings.Count(r.out, "ends with") != 1 || strings.Contains(r.out, strings.TrimSpace(strings.Split(stale, "\n")[0])) {
					t.Fatalf("reloaded %v, ended on the send before %v: %d %s %s\n%s", reloaded, early, r.code, r.out, r.errs,
						fileText(logPath))
				}
				if delivered, _ := e.assignment(pane, "lane-a"); delivered.Value("delivered") != digestOf(t, newPath) {
					t.Errorf("not delivered: %v", delivered)
				}
			})
		})
	}
}

// settledAndAside is lane-a idle on its send with no result file, its settled outcome given to this caller, and the
// next send (an addendum, or --new-result: args) made and kept aside: the record file, the record now and the next.
func settledAndAside(t *testing.T, e *engine, args ...string) (string, string, []byte, []byte) {
	t.Helper()
	pane := e.lane("lane-a", "idle")
	where := e.where(pane) // the pane's instance in its start record, as start writes it: a watch reads the record by it
	e.updateStart("lane-a", func(data *jsonvalue.Object) { data.Set("server", where.Server); data.Set("instance", where.Instance) })
	if code, out, errs := e.run("send", "lane-a", "task", "--no-wait"); code != 0 {
		t.Fatal(out, errs)
	}
	e.setAgent(pane, "idle")
	if code, out, errs := e.run("wait", "lane-a", "--foreground", "--timeout-min", "0.01"); code != 0 ||
		!strings.Contains(out, "settled: idle") {
		t.Fatal(code, out, errs)
	}
	record := RecordFile("lane-a")
	before := readBytes(t, record)
	cursors := map[string][]byte{} // a new task's submission drops them: the send kept aside never happened yet
	found, _ := filepath.Glob(filepath.Join(globEscape(filepath.Dir(record)), CursorPrefix+"*"))
	for _, path := range found {
		cursors[path] = readBytes(t, path)
	}
	if code, out, errs := e.run(append([]string{"send", "lane-a", "more", "--no-wait"}, args...)...); code != 0 {
		t.Fatal(out, errs)
	}
	next := readBytes(t, record)
	swapFile(t, record, before)
	for path, data := range cursors {
		swapFile(t, path, data)
	}
	e.setAgent(pane, "idle") // the fake's submission set it working: the screen before the prompt is in
	return pane, record, before, next
}

func TestAWatchHoldsASettledLaneUntilTheSendsSubmissionAnswersAndAfterARestore(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		w := fileWakes(t, e, 60, 60, nil)
		_, record, before, next := settledAndAside(t, e)
		opened := w.count()
		r := e.background("watch", "lane-a", "--foreground", "--timeout-min", "0.2")
		w.stream(t, opened).quiet(t, 0)
		phases := []struct {
			name string
			data []byte
		}{{"between Begin and Submit", withSubmitted(t, next, nil)}, {"restored after a failed submission", before},
			{"unconfirmed", withSubmitted(t, next, "unconfirmed")}}
		for _, phase := range phases {
			swapFile(t, record, phase.data)
			if !r.stillRunning(2 * time.Second) {
				t.Fatalf("%s: the watch ended: %s %s", phase.name, r.out, r.errs)
			}
		}
		r.wait(t, 20*time.Second)
		if !strings.Contains(r.out, "no event from lane-a") || strings.Contains(r.out, "settled") || strings.Contains(r.out, "failed") {
			t.Errorf("%d %s %s", r.code, r.out, r.errs)
		}
	})
}

func TestAWaitFollowsASendThroughItsSubmissionAndARestoreWithoutAFalseSettle(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		w := fileWakes(t, e, 60, 60, nil)
		_, record, before, next := settledAndAside(t, e, "--new-result")
		result := jsonvalue.Str(jsonvalue.DecodeObject(string(next)).Value("result_path"))
		opened := w.count()
		r := e.background("wait", "lane-a", "--foreground", "--timeout-min", "0.25")
		if !waitUntil(10*time.Second, func() bool { return w.count() > opened }) {
			r.wait(t, 20*time.Second)
			t.Fatalf("no stream: %d %s %s", r.code, r.out, r.errs)
		}
		w.stream(t, opened).quiet(t, 0)
		for _, phase := range []struct {
			name string
			data []byte
		}{{"between Begin and Submit", withSubmitted(t, next, nil)}, {"restored after a failed submission", before},
			{"unconfirmed", withSubmitted(t, next, "unconfirmed")}} {
			swapFile(t, record, phase.data)
			if !r.stillRunning(2 * time.Second) {
				t.Fatalf("%s: the wait ended: %s %s", phase.name, r.out, r.errs)
			}
		}
		os.WriteFile(result, []byte("done\nRESULT: done\n"), 0o644)
		r.wait(t, 20*time.Second)
		if r.code != 0 || !strings.Contains(r.out, result+" ends with 'RESULT: done'") || strings.Contains(r.out, "settled") {
			t.Errorf("%d %s %s", r.code, r.out, r.errs)
		}
	})
}

// sleeperOn is a live process whose command line ends with argv (a wait or watch as ps shows it), killed with the test.
func sleeperOn(t *testing.T, argv ...string) int {
	t.Helper()
	sleeper := exec.Command("sh", append([]string{"-c", "sleep 60; :"}, argv...)...)
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sleeper.Process.Kill(); sleeper.Wait() })
	return sleeper.Process.Pid
}

func TestSendNoWaitSaysWhichOfTheCallersWaitsCarriesOn(t *testing.T) {
	osTest(t, "a real process stands for a wait or watch: lane reads its command line with ps")
	eachBackend(t, func(t *testing.T, e *engine) {
		e.lane("lane-a", "idle")
		e.assign("lane-a", "")
		meta, _ := LaneMeta("lane-a")
		own, other := e.fake.Own, "other-caller"
		send := func() string {
			t.Helper()
			code, out, errs := e.run("send", "lane-a", "more", "--no-wait")
			if code != 0 {
				t.Fatal(out, errs)
			}
			return out
		}
		marker := func(path string, pid int, fields ...any) {
			writeJSONFile(t, path, jsonvalue.NewObject(append([]any{"pid", pid, "lane", "lane-a"}, fields...)...))
		}
		otherWatch, _ := WatchMarker(meta, other)
		marker(otherWatch, sleeperOn(t, "lane", "watch", "lane-a", "--foreground"), "lanes", []any{"lane-a"}, "by", other)
		if out := send(); !strings.Contains(out, "No wait is armed: lane wait lane-a, or lane watch.") {
			t.Error("another caller's watch:", out)
		}
		watch, _ := WatchMarker(meta, own)
		watcher := sleeperOn(t, "lane", "watch", "lane-a", "--foreground")
		marker(watch, watcher, "lanes", []any{"lane-a"}, "by", own)
		if out := send(); !strings.Contains(out, fmt.Sprintf("Your watch (pid %d) carries on.", watcher)) {
			t.Error("the caller's watch:", out)
		}
		writeJSONFile(t, SettlingMarker(watch), jsonvalue.NewObject("pid", watcher))
		if out := send(); !strings.Contains(out, fmt.Sprintf("Your watch (pid %d) is delivering the outcome of the "+
			"send before and will wake you: when it does, re-arm with its Re-arm line (it names lane-a).", watcher)) {
			t.Error("the caller's settling watch:", out)
		}
		wait, _ := WaitMarker(meta, own)
		waiter := sleeperOn(t, "lane", "wait", "lane-a", "--foreground")
		marker(wait, waiter)
		if out := send(); !strings.Contains(out, fmt.Sprintf("The armed wait (pid %d) carries on.", waiter)) {
			t.Error("the caller's wait:", out)
		}
		writeJSONFile(t, SettlingMarker(wait), jsonvalue.NewObject("pid", waiter))
		if out := send(); !strings.Contains(out, fmt.Sprintf("Your wait (pid %d) is delivering the outcome of the "+
			"send before and will wake you: when it does, re-arm: lane wait lane-a.", waiter)) {
			t.Error("the caller's settling wait:", out)
		}
	})
}

func TestHerdrSendNoWaitSaysAWaitSettlingAnEarlierResultWakesTheCallerToReArm(t *testing.T) {
	f := newHerdrCLIFixture(t)
	result := f.newTask("lane-v", "x")
	os.WriteFile(result, []byte("first pass\nRESULT: done\n"), 0o644)
	hold := f.base + "/settle-hold"
	waiting := f.spawn([]string{"wait", "lane-v", "--foreground", "--timeout-min", "1"}, "FAKE_HOLD="+hold)
	if !waitUntil(15*time.Second, func() bool {
		return strings.Contains(strings.Join(f.lines(), "\n"), "herdr agent wait lane-v --until idle")
	}) {
		t.Fatalf("the wait never settled: %q", f.lines())
	}
	sent := f.lane([]string{"send", "lane-v", "and the docs", "--no-wait"})
	os.WriteFile(hold, nil, 0o644)
	done := waiting.wait(t, 15*time.Second)
	pid := waiting.command.Process.Pid
	if sent.code != 0 || !strings.Contains(sent.stdout, fmt.Sprintf("Your wait (pid %d) is delivering the outcome of "+
		"the send before and will wake you: when it does, re-arm: lane wait lane-v.", pid)) ||
		strings.Contains(sent.stdout, "carries on") || done.code != 0 || !strings.Contains(done.stdout, "ends with 'RESULT: done'") ||
		!strings.Contains(done.stdout, "lane-v was sent to while this wait delivered the outcome above: re-arm with "+
			"lane wait lane-v.") {
		t.Errorf("send %s\nwait %s", sent, done)
	}
	found, _ := os.ReadDir(f.state + "/lane/lane-v/.meta")
	for _, entry := range found {
		if strings.HasSuffix(entry.Name(), ".settling") {
			t.Errorf("settling marker left behind: %s", entry.Name())
		}
	}
}

func TestHerdrSendNoWaitSaysTheCallersWatchCarriesOn(t *testing.T) {
	l := newLifecycle(t)
	l.started("lane-u")
	l.newTask("lane-u", "go")
	l.constants["mux_lane.config.WATCH_POLL_S"] = 0.2
	watching := l.spawn([]string{"watch", "lane-u", "--timeout-min", "0.3"}, "LANE_IDLE_GRACE_S=600")
	if !waitUntil(15*time.Second, func() bool { return exists(watchMarkerPath(l.lanes(), "lane-u")) }) {
		watching.command.Process.Kill()
		t.Fatalf("the watch never armed: %s", watching.wait(t, 5*time.Second))
	}
	sent := l.lane([]string{"send", "lane-u", "and the docs", "--no-wait"})
	if sent.code != 0 || !strings.Contains(sent.stdout, fmt.Sprintf("Your watch (pid %d) carries on.", watching.command.Process.Pid)) {
		t.Error(sent)
	}
	other := l.lane([]string{"send", "lane-u", "and the tests", "--no-wait"}, "HERDR_PANE_ID=w9:p8")
	if other.code != 0 || !strings.Contains(other.stdout, "No wait is armed: lane wait lane-u, or lane watch.") {
		t.Error("another caller:", other)
	}
	if !watching.running() {
		t.Error("the watch ended:", watching.wait(t, time.Second))
	}
}

// twoCallersWaitOnARemoteLane spawns a wait of each caller (its environment entry) on lane, which runs on another
// machine, and checks neither replaced the other: each one runs on, its pid in its caller's own marker here.
func twoCallersWaitOnARemoteLane(t *testing.T, lanes, lane string, callers map[string]string,
	spawn func(args []string, extra ...string) *spawned, extra ...string) {
	t.Helper()
	log := lanes + "/" + lane + "/.meta/log"
	waits := map[string]*spawned{}
	for _, caller := range []string{"first", "second"} {
		proc := spawn([]string{"wait", lane, "--foreground", "--timeout-min", "1"}, append([]string{callers[caller]}, extra...)...)
		armed := fmt.Sprintf("armed lane=%s timeout=1min pid=%d", lane, proc.command.Process.Pid)
		if !waitUntil(30*time.Second, func() bool { return strings.Contains(fileText(log), armed) }) {
			t.Fatalf("the %s caller's wait never armed:\n%s", caller, fileText(log))
		}
		waits[caller] = proc
	}
	time.Sleep(time.Second) // sleep absence: both waits armed: a replacement would have ended one by now
	for caller, proc := range waits {
		if !proc.running() {
			t.Errorf("the %s caller's wait ended: %s", caller, proc.wait(t, time.Second))
			continue
		}
		who := strings.SplitN(callers[caller], "=", 2)[1]
		marker := jsonvalue.ReadObject(lanes + "/" + lane + "/.meta/wait-" + who + ".pid")
		if pid, _ := jsonvalue.Int(marker.Value("pid")); pid != int64(proc.command.Process.Pid) {
			t.Errorf("%s: marker %v", caller, marker)
		}
	}
}

func TestTwoCallersWaitsOnAHerdrMachinesLaneNeverReplaceEachOther(t *testing.T) {
	f := newForward(t)
	f.start("fix-x", nil)
	f.nameResult("fix-x", f.base+"/result.md")
	if sent := f.lane([]string{"send", "fix-x", "go", "--no-wait"}); sent.code != 0 {
		t.Fatal(sent)
	}
	twoCallersWaitOnARemoteLane(t, f.lanes, "fix-x", map[string]string{"first": "HERDR_PANE_ID=w9:p1",
		"second": "HERDR_PANE_ID=w9:p2"}, f.spawn, "FAKE_STATE=working")
}

func TestTwoCallersWaitsOnARexHostsLaneNeverReplaceEachOther(t *testing.T) {
	r := newForwardedRex(t)
	r.startThere("fwd-r")
	r.nameResult("fwd-r", r.tmp+"/rex-result.md")
	if sent := r.lane([]string{"send", "fwd-r", "go", "--no-wait"}); sent.code != 0 {
		t.Fatal(sent)
	}
	twoCallersWaitOnARemoteLane(t, r.lanes, "fwd-r", map[string]string{"first": "REX_BLOCK=" + rexCaller,
		"second": "REX_BLOCK=block:99-other"}, r.spawn, "FAKE_AGENT_MODE=working")
}
