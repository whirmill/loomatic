package lane

// tools/mux/tests/lane/test_lane_watch.py, part 2: watch replacement, two lanes ending together, a result told while
// working.

import (
	"encoding/json"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

func (w *herdrWatchWake) spawnWatchEnv(environ []string, args ...string) *spawned {
	s := &spawned{done: make(chan error, 1)}
	s.command = execCommand(w.laneB, append([]string{"watch"}, args...), environ, w.base)
	s.command.Stdout, s.command.Stderr = &s.out, &s.errOut
	s.command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := s.command.Start(); err != nil {
		w.t.Fatal(err)
	}
	go func() { s.done <- s.command.Wait() }()
	w.t.Cleanup(func() { syscall.Kill(-s.command.Process.Pid, syscall.SIGKILL) })
	return s
}

func TestAWatchAsANamedCallerIsReplacedByItsOwnAndKeptBesideAnothers(t *testing.T) {
	osTest(t, "it signals a real process ((herdrWatchWake).spawnWatchEnv)")
	w := newWatchDelivery(t)
	w.watchLane("lane-n", w.base+"/rn.md", "working")
	environ := withoutKeys(w.env(), "HERDR_PANE_ID")
	log := w.dir + "/lane-n/.meta/log"
	armedN := func(count int) bool { return strings.Count(fileText(log), "watch armed lanes=lane-n") >= count }
	watch := func(name, minutes string) *spawned {
		return w.spawnWatchEnv(environ, "lane-n", "--foreground", "--timeout-min", minutes, "--as", name)
	}
	first := watch("alice", "1")
	if !waitUntil(10*time.Second, func() bool { return armedN(1) }) {
		t.Fatal("never armed")
	}
	other := watch("bob", "1")
	if !waitUntil(10*time.Second, func() bool { return armedN(2) }) || !first.running() {
		t.Fatal("another caller's watch replaced it")
	}
	again := watch("alice", "0.05")
	if !waitUntil(15*time.Second, func() bool { return !first.running() }) {
		t.Fatal("its own covering watch never replaced it")
	}
	if done := first.wait(t, 5*time.Second); done.code != 5 {
		t.Fatal(done)
	}
	if done := again.wait(t, 30*time.Second); done.code != 0 {
		t.Fatal(done)
	}
	status := runProgram(t, w.laneB, []string{"status", "--json"}, environ)
	if !other.running() || rowsByLane(t, status.stdout)["lane-n"]["wait_armed"] != true {
		t.Error(status)
	}
}

func TestWatchReplacementSupersetPartialOverlapForeignAndStagedResult(t *testing.T) {
	osTest(t, "it signals a real process ((herdrWatchWake).spawnWatch)")
	w := newWatchDelivery(t)
	for _, lane := range []string{"lane-a", "lane-b", "lane-c"} {
		w.watchLane(lane, w.base+"/r"+lane[len(lane)-1:]+".md", "working")
	}
	marker := func(lane string) map[string]any {
		record := map[string]any{}
		json.Unmarshal([]byte(fileText(watchMarkerPath(w.dir, lane))), &record)
		return record
	}
	pidOf := func(lane string) int {
		pid, _ := marker(lane)["pid"].(float64)
		return int(pid)
	}
	w1 := w.spawnWatch("lane-a", "--foreground", "--timeout-min", "1")
	armed(t, w1, w.dir, "lane-a")
	if record := marker("lane-a"); pidOf("lane-a") != w1.command.Process.Pid || strings.Join(stringsOf(record["lanes"]), ",") != "lane-a" || record["by"] != "w1:p7" {
		t.Fatal(record)
	}
	w2 := w.spawnWatch("lane-a", "lane-b", "--foreground", "--timeout-min", "1")
	if done := w1.wait(t, 15*time.Second); done.code != 5 || !strings.Contains(strings.ToLower(done.stdout), "not a lane result") {
		t.Fatal(done)
	}
	w2pid := w2.command.Process.Pid
	if !waitUntil(10*time.Second, func() bool {
		return exists(watchMarkerPath(w.dir, "lane-a")) && exists(watchMarkerPath(w.dir, "lane-b")) && pidOf("lane-a") == w2pid && pidOf("lane-b") == w2pid
	}) {
		t.Fatal("w2 never marked both lanes")
	}
	if record := marker("lane-b"); strings.Join(stringsOf(record["lanes"]), ",") != "lane-a,lane-b" || record["by"] != "w1:p7" || !w2.running() {
		t.Fatal(record)
	}
	partial := w.lane([]string{"watch", "lane-b", "lane-c", "--foreground", "--timeout-min", "0.1"})
	if partial.code != 1 || !strings.Contains(strings.ToLower(partial.stderr), "not a lane result") ||
		!strings.Contains(partial.stderr, "lane watch lane-a lane-b lane-c") || !w2.running() {
		t.Fatal(partial)
	}
	if foreign := w.lane([]string{"watch", "lane-a", "lane-b", "--foreground", "--timeout-min", "0.02"}, "HERDR_PANE_ID=w2:p99"); foreign.code != 0 ||
		!w2.running() || pidOf("lane-a") != w2pid {
		t.Fatal(foreign)
	}
	w2.command.Process.Signal(syscall.SIGTERM)
	w2.wait(t, 10*time.Second)
	staged := w.base + "/rs.md"
	w.watchLane("lane-s", staged, "idle")
	os.WriteFile(staged, []byte("RESULT: done\n"), 0o644)
	flag := w.base + "/staged.flag"
	old := w.spawnWatchEnv(w.env(pausedWatchEnv+"="+flag), "lane-s", "--foreground", "--timeout-min", "0.5")
	if !waitUntil(10*time.Second, func() bool { return exists(flag) }) {
		t.Fatal("the old watch never staged the result")
	}
	fresh := w.lane([]string{"watch", "lane-s", "lane-c", "--foreground", "--timeout-min", "0.2"})
	done := old.wait(t, 15*time.Second)
	if done.code != 5 || !strings.Contains(strings.ToLower(done.stdout), "not a lane result") || strings.Contains(done.stdout, "ends with 'RESULT: done'") ||
		fresh.code != 0 || strings.Count(fresh.stdout, "ends with 'RESULT: done'") != 1 {
		t.Fatal(done, fresh)
	}
	var delivered []string
	for _, row := range usageRowsOf(w.dir, "lane-s") {
		if row.Value("ev") == "deliver" {
			delivered = append(delivered, row.Value("outcome").(string)+"/"+row.Value("caller").(string))
		}
	}
	if strings.Join(delivered, ",") != "result/w1:p7" || w.delivered("lane-s") != digestOf(t, staged) {
		t.Error(delivered)
	}
}

func TestTwoLanesEndingTogetherAreOneOutputWithAPrunedRearm(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newWatchDelivery)")
	w := newWatchDelivery(t)
	ra, rb := w.base+"/a.md", w.base+"/b.md"
	w.watchLane("lane-a", ra, "idle")
	w.watchLane("lane-b", rb, "idle")
	w.watchLane("lane-c", "", "working")
	os.WriteFile(ra, []byte("findings a\nRESULT: done\n"), 0o644)
	os.WriteFile(rb, []byte("findings b\nRESULT: done\n"), 0o644)
	both := w.lane([]string{"watch", "lane-a", "lane-b", "lane-c", "--foreground", "--timeout-min", "0.2"})
	if both.code != 0 || strings.Count(both.stdout, "ends with 'RESULT: done'") != 2 || !strings.Contains(both.stdout, "Summary (2 events):\n"+
		"  lane-a: result 'RESULT: done' (lane idle): lane result lane-a\n  lane-b: result 'RESULT: done' (lane idle): lane result lane-b\n"+
		"Re-arm: lane watch lane-c --timeout-min 0.2") {
		t.Fatal(both)
	}
	logA := fileText(w.dir + "/lane-a/.meta/log")
	if !strings.Contains(logA, "watch: Herdr lane lane-a:") || strings.Contains(logA, "watch: Herdr lane lane-b:") ||
		!strings.Contains(fileText(w.dir+"/lane-b/.meta/log"), "watch: Herdr lane lane-b:") ||
		!strings.Contains(fileText(w.dir+"/lane-c/.meta/log"), "watch: ended by lane-a, lane-b (no event of its own)") ||
		w.delivered("lane-a") != digestOf(t, ra) || w.delivered("lane-b") != digestOf(t, rb) {
		t.Error(logA)
	}
}

func TestAResultToldWhileWorkingKeepsItsLaneInTheRearm(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newWatchDelivery)")
	w := newWatchDelivery(t)
	rw := w.base + "/w.md"
	w.watchLane("lane-w", rw, "working")
	w.watchLane("lane-o", w.base+"/o.md", "working")
	os.WriteFile(rw, []byte("RESULT: done\n"), 0o644)
	told := w.lane([]string{"watch", "lane-w", "lane-o", "--foreground", "--timeout-min", "0.2"})
	if told.code != 0 || !strings.Contains(told.stdout, "Summary (1 event):\n  lane-w: result 'RESULT: done' (lane working): lane result lane-w") ||
		strings.Contains(told.stdout, "Pending unacked") || !strings.Contains(told.stdout, "Re-arm: lane watch lane-w lane-o --timeout-min 0.2") {
		t.Error(told)
	}
}
