package lane

// tools/mux/tests/lane/test_lane_rex_wait.py: watch on Rex (WatchDeliveryCorrectnessRexTest and the watch cases of
// LaneRexWaitTest).

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// watchMarkerPath is where a running watch marks lane: its caller's .meta/watch-<caller>.pid (the first by name).
func watchMarkerPath(lanes, lane string) string {
	found, _ := filepath.Glob(filepath.Join(lanes, lane, ".meta", "watch-*.pid"))
	sort.Strings(found)
	if len(found) > 0 {
		return found[0]
	}
	return filepath.Join(lanes, lane, ".meta", "watch-none.pid")
}

func (f *rexFixture) cursor(lane string) *jsonvalue.Object {
	return jsonvalue.ReadObject(filepath.Join(f.lanes, lane, ".meta", "cursor-"+rexCaller))
}

func fileDigest(t *testing.T, path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func usageRowsOf(lanes, target string) []*jsonvalue.Object {
	var rows []*jsonvalue.Object
	for _, line := range strings.Split(strings.TrimSpace(fileText(lanes+"/events.jsonl")), "\n") {
		if row := jsonvalue.DecodeObject(line); row != nil && (target == "" || row.Value("target") == target) {
			rows = append(rows, row)
		}
	}
	return rows
}

// resultSettled is whether lane wrote result and its multiplexer then reports it settled (idle or done): the fake agent
// writes its result before it reports done, so a watch that reads the result in between tells it with the lane still
// working, and the next watch then owes the lane's settle once.
func (f *rexFixture) resultSettled(lane, result string) bool {
	if !exists(result) {
		return false
	}
	for _, row := range jsonRows(f.t, f.lane([]string{"status", "--json"}).stdout) {
		if row["lane"] == lane && (row["state"] == "idle" || row["state"] == "done") {
			return true
		}
	}
	return false
}

func TestWatchReportsEveryLaneThatFinishesInTheSameSecond(t *testing.T) {
	f := newRexFixture(t)
	results := map[string]string{}
	for _, name := range []string{"lane-x", "lane-y"} {
		f.start(name, "claude", "idle")
		results[name] = f.tmp + "/" + name + ".md"
	}
	finish := float64(time.Now().Add(3*time.Second).UnixNano()) / 1e9
	for _, pair := range [][2]string{{"lane-x", "lane-y"}, {"lane-y", "lane-x"}} {
		f.nameResult(pair[0], results[pair[0]])
		prompt := fmt.Sprintf("both:%f:%s:%s:RESULT: done", finish, results[pair[1]], results[pair[0]])
		if sent := f.lane([]string{"send", pair[0], prompt, "--no-wait"}); sent.code != 0 {
			t.Fatal(sent)
		}
	}
	done := f.lane([]string{"watch", "lane-x", "lane-y", "--timeout-min", "1", "--foreground"})
	if strings.Count(done.stdout, "ends with 'RESULT: done'") != 2 || !strings.Contains(done.stdout, "Summary (2 events):\n") {
		t.Fatal(done)
	}
	rows := strings.Split(strings.SplitN(done.stdout, "Summary (2 events):\n", 2)[1], "\n")[:2]
	for _, name := range []string{"lane-x", "lane-y"} {
		count := 0
		for _, row := range rows {
			if strings.HasPrefix(row, "  "+name+": result 'RESULT: done' (lane ") {
				count++
			}
		}
		if count != 1 {
			t.Errorf("%s in %v", name, rows)
		}
	}
	if !strings.Contains(fileText(f.lanes+"/lane-x/.meta/log"), "watch: Rex lane lane-x:") ||
		strings.Contains(fileText(f.lanes+"/lane-y/.meta/log"), "watch: Rex lane lane-x:") {
		t.Error("logs")
	}
	if done := f.lane([]string{"result", "lane-x"}); done.code != 0 {
		t.Error(done)
	}
}

func TestAResultAfterTheWatchEndedIsReportedByTheNextOne(t *testing.T) {
	f := newRexFixture(t)
	results := map[string]string{}
	for _, name := range []string{"lane-x", "lane-y"} {
		f.start(name, "claude", "idle")
		results[name] = f.tmp + "/" + name + ".md"
	}
	working, gate := f.tmp+"/lane-y.working", f.tmp+"/lane-y.gate"
	for _, pair := range [][2]string{{"lane-x", "work:0.3:" + results["lane-x"] + ":RESULT: done"},
		{"lane-y", fmt.Sprintf("hold:%s:%s:%s:RESULT: done", working, gate, results["lane-y"])}} {
		f.nameResult(pair[0], results[pair[0]])
		if sent := f.lane([]string{"send", pair[0], pair[1], "--no-wait"}); sent.code != 0 {
			t.Fatal(sent)
		}
	}
	// lane-x's result is told settled, so the next watch owes lane-x nothing (a result told with the lane still working
	// would owe its settle: TestRexLiveGapReplayAndRearmMatrix).
	if !waitUntil(10*time.Second, func() bool { return f.resultSettled("lane-x", results["lane-x"]) }) {
		t.Fatal("lane-x did not write its result and settle")
	}
	first := f.lane([]string{"watch", "lane-x", "lane-y", "--timeout-min", "1", "--foreground"})
	if !strings.Contains(first.stdout, "Rex lane lane-x") || strings.Contains(first.stdout, "Rex lane lane-y") {
		t.Fatal(first)
	}
	writeScript(t, gate, "")
	second := f.lane([]string{"watch", "lane-x", "lane-y", "--timeout-min", "1", "--foreground"})
	if !strings.Contains(second.stdout, "Rex lane lane-y") || strings.Contains(second.stdout, "Rex lane lane-x") {
		t.Error(second)
	}
}

func TestALaterResultWithTheSameTextIsStillNews(t *testing.T) {
	f := newRexFixture(t)
	f.start("lane-e", "claude", "idle")
	first, second := f.nameResult("lane-e", f.tmp+"/first.md"), f.tmp+"/second.md"
	if done := f.lane([]string{"send", "lane-e", "work:0.5:" + first + ":RESULT: done", "--timeout-min", "1"}); !strings.Contains(done.stdout, "RESULT: done") {
		t.Fatal(done)
	}
	f.nameResult("lane-e", second)
	if sent := f.lane([]string{"send", "lane-e", "work:0.5:" + second + ":RESULT: done", "--no-wait"}); sent.code != 0 {
		t.Fatal(sent)
	}
	if !waitUntil(10*time.Second, func() bool { return f.resultSettled("lane-e", second) }) {
		t.Fatal("lane-e did not write the second result and settle")
	}
	watched := f.lane([]string{"watch", "lane-e", "--timeout-min", "1", "--foreground"})
	if !strings.Contains(watched.stdout, second+" ends with 'RESULT: done'") ||
		!strings.Contains(watched.stdout, "Summary (1 event):\n  lane-e: result 'RESULT: done' (lane ") ||
		!strings.Contains(watched.stdout, "Re-arm: nothing left to watch") {
		t.Error(watched)
	}
}

func TestRexLiveGapReplayAndRearmMatrix(t *testing.T) {
	f := newRexFixture(t)
	f.start("lane-gap", "claude", "idle")
	gate1, r1 := f.tmp+"/gate-1", f.nameResult("lane-gap", f.tmp+"/gap-1.md")
	if sent := f.lane([]string{"send", "lane-gap", "early:" + gate1 + ":" + r1 + ":RESULT: done", "--no-wait"}); sent.code != 0 {
		t.Fatal(sent)
	}
	first := f.lane([]string{"watch", "lane-gap", "--foreground", "--timeout-min", "0.5"})
	if first.code != 0 || !strings.Contains(first.stdout, "ends with 'RESULT: done' (lane working)") ||
		f.cursor("lane-gap").Value("state") != "working" || f.assignment("lane-gap")["delivered"] != fileDigest(t, r1) {
		t.Fatalf("%s %v", first, f.cursor("lane-gap"))
	}
	if done := f.lane([]string{"result", "lane-gap"}); done.code != 0 {
		t.Fatal(done)
	}
	second := f.spawn([]string{"watch", "lane-gap", "--foreground", "--timeout-min", "0.5"})
	if !waitUntil(15*time.Second, func() bool { return exists(watchMarkerPath(f.lanes, "lane-gap")) }) {
		t.Fatal("no watch marker")
	}
	time.Sleep(200 * time.Millisecond) // sleep absence: the second watch armed: a replay would have ended it by now
	if !second.running() {
		t.Fatal("watch should wait while lane-gap is still working")
	}
	writeScript(t, gate1, "settle")
	done := second.wait(t, 30*time.Second)
	if done.code != 0 || !strings.Contains(done.stdout, "Rex lane lane-gap settled:") ||
		!contains(jsonvalue.Strings(f.cursor("lane-gap").Value("reported")), "settled") {
		t.Fatalf("%s %v", done, f.cursor("lane-gap"))
	}
	if third := f.lane([]string{"watch", "lane-gap", "--foreground", "--timeout-min", "0.02"}); third.code != 0 ||
		!strings.Contains(third.stdout, "no event from lane-gap") {
		t.Fatal(third)
	}
	os.WriteFile(r1, []byte("updated\nRESULT: done v2\n"), 0o644)
	fourth := f.lane([]string{"watch", "lane-gap", "--foreground", "--timeout-min", "0.2"})
	if fourth.code != 0 || !strings.Contains(fourth.stdout, "ends with 'RESULT: done v2' (lane idle)") ||
		f.cursor("lane-gap").Value("state") != "idle" {
		t.Fatal(fourth)
	}
	for range 2 {
		if again := f.lane([]string{"watch", "lane-gap", "--foreground", "--timeout-min", "0.02"}); again.code != 0 ||
			!strings.Contains(again.stdout, "no event from lane-gap") {
			t.Fatal(again)
		}
		f.lane([]string{"result", "lane-gap"})
	}
	f.start("lane-now", "claude", "idle")
	gate2, r2 := f.tmp+"/gate-2", f.nameResult("lane-now", f.tmp+"/gap-2.md")
	if sent := f.lane([]string{"send", "lane-now", "early:" + gate2 + ":" + r2 + ":RESULT: done", "--no-wait"}); sent.code != 0 {
		t.Fatal(sent)
	}
	if told := f.lane([]string{"watch", "lane-now", "--foreground", "--timeout-min", "0.5"}); !strings.Contains(told.stdout,
		"ends with 'RESULT: done' (lane working)") {
		t.Fatal(told)
	}
	f.lane([]string{"result", "lane-now"})
	writeScript(t, gate2, "settle")
	if !waitUntil(10*time.Second, func() bool {
		for _, row := range jsonRows(t, f.lane([]string{"status", "--json"}).stdout) {
			if row["lane"] == "lane-now" && (row["state"] == "idle" || row["state"] == "done") {
				return true
			}
		}
		return false
	}) {
		t.Fatal("lane-now never settled")
	}
	began := time.Now()
	atOnce := f.lane([]string{"watch", "lane-now", "--foreground", "--timeout-min", "0.5"})
	if atOnce.code != 0 || time.Since(began) > 5*time.Second || !strings.Contains(atOnce.stdout, "Rex lane lane-now settled:") {
		t.Error(atOnce)
	}
}

// eventStreams are the rex events streams this fixture's watch processes (parents) run.
func (f *rexFixture) eventStreams(parents ...*spawned) []string {
	out, _ := exec.Command("ps", "-A", "-ww", "-o", "ppid=,command=").Output()
	pids := map[string]bool{}
	for _, parent := range parents {
		pids[fmt.Sprint(parent.command.Process.Pid)] = true
	}
	var found []string
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) > 1 && pids[fields[0]] && strings.Contains(line, "events --all --json") {
			found = append(found, line)
		}
	}
	return found
}

func TestRexWatchReplacementSupersetOneStreamPartialOverlapForeignAndStagedResult(t *testing.T) {
	f := newRexFixture(t)
	for _, name := range []string{"lane-a", "lane-b", "lane-c"} {
		f.start(name, "claude", "idle")
	}
	ra, rb := f.nameResult("lane-a", f.tmp+"/ra.md"), f.tmp+"/rb.md"
	f.lane([]string{"send", "lane-a", "work:60:" + ra + ":RESULT: done", "--no-wait"})
	f.nameResult("lane-b", rb)
	f.lane([]string{"send", "lane-b", "work:60:" + rb + ":RESULT: done", "--no-wait"})
	w1 := f.spawn([]string{"watch", "lane-a", "--foreground", "--timeout-min", "1"})
	if !waitUntil(15*time.Second, func() bool { return exists(watchMarkerPath(f.lanes, "lane-a")) }) {
		t.Fatal("no marker")
	}
	record := jsonvalue.ReadObject(watchMarkerPath(f.lanes, "lane-a"))
	if pid, _ := jsonvalue.Int(record.Value("pid")); pid != int64(w1.command.Process.Pid) ||
		jsonvalue.Dump(record.Value("lanes")) != `["lane-a"]` || record.Value("by") != rexCaller {
		t.Fatalf("marker %v", record)
	}
	w2 := f.spawn([]string{"watch", "lane-a", "lane-b", "--foreground", "--timeout-min", "1"})
	done := w1.wait(t, 15*time.Second)
	if done.code != 5 || !strings.Contains(strings.ToLower(done.stdout), "not a lane result") {
		t.Fatal(done)
	}
	if !waitUntil(15*time.Second, func() bool {
		pid, _ := jsonvalue.Int(jsonvalue.ReadObject(watchMarkerPath(f.lanes, "lane-a")).Value("pid"))
		return pid == int64(w2.command.Process.Pid)
	}) {
		t.Fatal("w2 never marked lane-a")
	}
	if !waitUntil(5*time.Second, func() bool { return len(f.eventStreams(w1, w2)) == 1 }) {
		t.Errorf("expected 1 rex events stream: %v", f.eventStreams(w1, w2))
	}
	partial := f.lane([]string{"watch", "lane-b", "lane-c", "--foreground", "--timeout-min", "0.1"})
	if partial.code != 1 || !strings.Contains(strings.ToLower(partial.stderr), "not a lane result") ||
		!strings.Contains(partial.stderr, "lane watch lane-a lane-b lane-c") || !w2.running() {
		t.Fatal(partial)
	}
	if other := f.lane([]string{"watch", "lane-a", "lane-b", "--foreground", "--timeout-min", "0.02"},
		"REX_BLOCK=block:99-other"); other.code != 0 || !w2.running() {
		t.Fatal(other)
	}
	w2.command.Process.Kill()
	f.start("lane-s", "claude", "idle")
	rs := f.nameResult("lane-s", f.tmp+"/rs.md")
	f.lane([]string{"send", "lane-s", "work:0.1:" + rs + ":RESULT: done", "--no-wait"})
	if !waitUntil(10*time.Second, func() bool { return exists(rs) }) {
		t.Fatal("no result")
	}
	flag := f.tmp + "/rex-staged.flag"
	old := f.spawn([]string{"watch", "lane-s", "--foreground", "--timeout-min", "0.5"}, pausedWatchEnv+"="+flag)
	if !waitUntil(10*time.Second, func() bool { return exists(flag) }) {
		t.Fatal("the old Rex watch never staged its result")
	}
	fresh := f.lane([]string{"watch", "lane-s", "lane-c", "--foreground", "--timeout-min", "0.3"})
	stale := old.wait(t, 15*time.Second)
	if stale.code != 5 || !strings.Contains(strings.ToLower(stale.stdout), "not a lane result") ||
		strings.Contains(stale.stdout, "ends with 'RESULT: done'") {
		t.Errorf("old: %s", stale)
	}
	if fresh.code != 0 || strings.Count(fresh.stdout, "ends with 'RESULT: done'") != 1 {
		t.Errorf("new: %s", fresh)
	}
	var delivered []string
	for _, row := range usageRowsOf(f.lanes, "lane-s") {
		if row.Value("ev") == "deliver" {
			delivered = append(delivered, jsonvalue.Str(row.Value("outcome"))+"/"+jsonvalue.Str(row.Value("caller")))
		}
	}
	if len(delivered) != 1 || delivered[0] != "result/"+rexCaller {
		t.Errorf("deliveries %v", delivered)
	}
}
