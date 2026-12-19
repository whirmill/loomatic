package lane

// tools/mux/tests/lane/test_lane_coordination.py, part 2: put, brief under the records lock, watch, status.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// cursorOf is who's cursor of the lane's current send (test_lane_core.cursor): empty without one or for an earlier send
// or send time.
func (l *lifecycle) cursorOf(lane, who string) *jsonvalue.Object {
	held := jsonvalue.ReadObject(l.lanes() + "/" + lane + "/.meta/cursor-" + who)
	record := l.assigned(lane)
	if held == nil || record == nil || !held.Truthy("send_id") || !jsonvalue.Eq(held.Value("send_id"), record.Value("send_id")) ||
		!jsonvalue.Eq(held.Value("sent"), record.Value("sent")) {
		return jsonvalue.NewObject()
	}
	return held
}

func (l *lifecycle) delivers(lane string) []string {
	var out []string
	for _, row := range usageRowsOf(l.lanes(), lane) {
		if row.Value("ev") == "deliver" {
			out = append(out, jsonvalue.Str(row.Value("outcome"))+"/"+jsonvalue.Str(row.Value("result_sha256")))
		}
	}
	return out
}

func TestPutCopiesAFileIntoTheLaneDirectory(t *testing.T) {
	l := newLifecycle(t)
	l.started("lane-p")
	brief := l.base + "/brief.md"
	os.WriteFile(brief, []byte("the brief\n"), 0o644)
	if done := l.lane([]string{"put", "lane-p", brief}); done.code != 0 || strings.TrimSpace(done.stdout) != l.lanes()+"/lane-p/brief.md" ||
		fileText(l.lanes()+"/lane-p/brief.md") != "the brief\n" {
		t.Fatal(done)
	}
	if again := l.lane([]string{"put", "lane-p", brief, "--name", "brief-2.md"}); !exists(l.lanes() + "/lane-p/brief-2.md") {
		t.Fatal(again)
	}
	record := fileText(l.lanes() + "/lane-p/.meta/lane.json")
	for _, name := range []string{"../x", ".meta", ".meta/lane.json"} {
		if done := l.lane([]string{"put", "lane-p", brief, "--name", name}); done.code != 1 {
			t.Error(name, done)
		}
	}
	if same := l.lane([]string{"put", "lane-p", brief, "--name", "lane.json"}); same.code != 0 || fileText(l.lanes()+"/lane-p/lane.json") != "the brief\n" ||
		fileText(l.lanes()+"/lane-p/.meta/lane.json") != record {
		t.Fatal(same)
	}
	if l.lane([]string{"put", "nolane", brief}).code != 1 {
		t.Fatal("put into no lane")
	}
	if inside := l.lane([]string{"put", "lane-p", brief, "--name", "from-a-lane.md"}, "LOOMATIC_LANE=lane-r"); inside.code != 0 ||
		!exists(l.lanes()+"/lane-p/from-a-lane.md") {
		t.Error(inside)
	}
}

func TestBriefRereadsTheRecordUnderTheLockAndKeepsAConcurrentChange(t *testing.T) {
	l := newLifecycle(t)
	l.started("lane-y")
	t.Setenv("XDG_STATE_HOME", l.base+"/xdg")
	resetCtx()
	t.Cleanup(resetCtx)
	record := l.lanes() + "/lane-y/.meta/lane.json"
	task := l.base + "/task.md"
	os.WriteFile(task, []byte("## Objective\n\nx\n\n## Acceptance\n\ny\n"), 0o644)
	var briefing *spawned
	err := RecordsLocked(nil, true, func() error {
		briefing = l.spawn([]string{"brief", "lane-y", "--task", task, "--read-only"})
		if !waitUntil(15*time.Second, func() bool { found, _ := filepath.Glob(l.lanes() + "/lane-y/brief-*.md"); return len(found) > 0 }) {
			t.Fatal("brief never wrote its file")
		}
		time.Sleep(time.Second)
		if !briefing.running() {
			t.Fatal("brief did not wait for the lock")
		}
		data := map[string]any{}
		json.Unmarshal([]byte(fileText(record)), &data)
		data["concurrent"] = "kept"
		return writeJSON(record, jsonvalue.DecodeObject(jsonvalue.Dump(data)))
	})
	if err != nil {
		t.Fatal(err)
	}
	done := briefing.wait(t, 30*time.Second)
	final := l.record("lane-y")
	if done.code != 0 || final["concurrent"] != "kept" || !strings.HasSuffix(final["brief"].(string), ".md") {
		t.Error(done, final)
	}
}

func TestWatchReturnsAtTheFirstEventOfAnyLaneOnce(t *testing.T) {
	l := newLifecycle(t)
	l.started("lane-w")
	l.started("lane-c", "--share-cwd")
	l.started("lane-s", "--share-cwd")
	file := l.newTask("lane-w", "go")
	l.lane([]string{"send", "lane-c", "go", "--no-wait"})
	l.constants["mux_lane.config.WATCH_POLL_S"] = 0.2
	grace := "LANE_IDLE_GRACE_S=600"
	first := l.lane([]string{"watch", "lane-w", "lane-c", "lane-gone", "--timeout-min", "0.1"}, grace)
	rows := usageRowsOf(l.lanes(), "lane-c")
	settled := rows[len(rows)-1]
	if first.code != 0 || !strings.Contains(first.stdout, "Herdr lane lane-c settled: idle, with no background job of its own (no result file to check") ||
		!strings.Contains(first.stdout, "lane-gone: no start record here") || !strings.Contains(first.stdout, "Re-arm: lane watch lane-w --timeout-min 0.1") ||
		settled.Value("ev") != "deliver" || settled.Value("outcome") != "settled" || settled.Value("caller") != "w9:p9" ||
		strings.Join(jsonvalue.Strings(l.cursorOf("lane-c", "w9:p9").Value("reported")), ",") != "settled" {
		t.Fatal(first)
	}
	watcher := l.spawn([]string{"watch", "lane-w", "lane-c", "lane-s", "--timeout-min", "0.3"}, grace)
	waitUntil(10*time.Second, func() bool { return exists(watchMarkerPath(l.lanes(), "lane-w")) })
	if l.statusRows()["lane-w"]["wait_armed"] != true {
		t.Fatal("the watch does not count as armed")
	}
	time.Sleep(500 * time.Millisecond)
	os.WriteFile(file, []byte("done\nRESULT: done\n"), 0o644)
	out := watcher.wait(t, 30*time.Second)
	if out.code != 0 || !strings.Contains(out.stdout, "Herdr lane lane-w: "+file+" ends with 'RESULT: done' (lane idle). Read it: lane result lane-w.") ||
		strings.Contains(out.stdout, "lane-c settled") || exists(watchMarkerPath(l.lanes(), "lane-w")) || l.lane([]string{"result", "lane-w"}).code != 0 {
		t.Fatal(out)
	}
	l.newTask("lane-s", "go")
	checkpoint := func(text string) laneRun {
		os.MkdirAll(l.lanes()+"/lane-s/.meta", 0o755)
		data, _ := json.Marshal(map[string]any{"time": "now", "pane": "x", "text": text})
		appendLine(l.lanes()+"/lane-s/.meta/checkpoints", string(data))
		return l.lane([]string{"watch", "lane-w", "lane-s", "--timeout-min", "0.05"}, grace)
	}
	if done := checkpoint("pick A or B"); done.code != 4 || !strings.Contains(done.stdout, "CHECKPOINT pick A or B (still idle)") {
		t.Fatal(done)
	}
	if done := checkpoint("pick C"); done.code != 4 || !strings.Contains(done.stdout, "Herdr lane lane-s: CHECKPOINT pick C (still idle).") ||
		strings.Contains(done.stdout, "RESULT: done") {
		t.Fatal(done)
	}
	sha := digestOf(t, file)
	var outcomes []string
	for _, row := range usageRowsOf(l.lanes(), "lane-s") {
		if row.Value("ev") == "deliver" {
			outcomes = append(outcomes, jsonvalue.Str(row.Value("outcome")))
		}
	}
	if strings.Join(l.delivers("lane-w"), ",") != "result/"+sha+",read/"+sha || l.assigned("lane-w").Value("delivered") != sha ||
		strings.Join(outcomes, ",") != "checkpoint,checkpoint" {
		t.Error(l.delivers("lane-w"), outcomes)
	}
}

func TestWatchNeverCallsALaneWithADeliveredResultQuiet(t *testing.T) {
	l := newLifecycle(t)
	l.started("lane-d")
	file := l.newTask("lane-d", "go")
	os.WriteFile(file, []byte("RESULT: done\n"), 0o644)
	if !strings.Contains(l.lane([]string{"result", "lane-d"}).stdout, "complete") {
		t.Fatal("not complete")
	}
	l.constants["mux_lane.config.WATCH_POLL_S"] = 0.2
	quiet := l.lane([]string{"watch", "lane-d", "--timeout-min", "0.05"}, "LANE_IDLE_GRACE_S=0.3")
	sha := digestOf(t, file)
	if !strings.Contains(quiet.stdout, "no event from lane-d") || strings.Contains(quiet.stdout, "without a RESULT: line") ||
		strings.Join(l.delivers("lane-d"), ",") != "read/"+sha || l.assigned("lane-d").Value("delivered") != sha ||
		l.cursorOf("lane-d", "w9:p9").Value("result") != sha {
		t.Error(quiet)
	}
}

func TestWatchReportsAHarnessErrorOncePerSendLikeAWait(t *testing.T) {
	l := newLifecycle(t)
	l.started("lane-f")
	file := l.newTask("lane-f", "go")
	l.constants["mux_lane.config.WATCH_POLL_S"] = 0.2
	env := []string{"LANE_IDLE_GRACE_S=600", "FAKE_SCREEN=error"}
	first := l.lane([]string{"watch", "lane-f", "--timeout-min", "0.05"}, env...)
	if first.code != 0 || !strings.Contains(first.stdout, "Herdr lane lane-f settled on a harness error before "+file+
		" ended with a RESULT: line: '■ stream error: unexpected status 401 Unauthorized'.") ||
		strings.Join(jsonvalue.Strings(l.cursorOf("lane-f", "w9:p9").Value("reported")), ",") != "failed" {
		t.Fatal(first)
	}
	if again := l.lane([]string{"watch", "lane-f", "--timeout-min", "0.02"}, env...); !strings.Contains(again.stdout, "no event from lane-f") {
		t.Fatal(again)
	}
	retry := l.lane([]string{"send", "lane-f", "retry", "--no-wait"})
	if l.cursorOf("lane-f", "w9:p9").Has("reported") {
		t.Error("reported kept past a new send", retry, fileText(l.lanes()+"/lane-f/.meta/cursor-w9:p9"))
	}
}

func TestStatusShowsTheEnginesSituation(t *testing.T) {
	l := newLifecycle(t)
	l.started("lane-q")
	file := l.newTask("lane-q", "go")
	text := l.lane([]string{"status"}).stdout
	if l.statusRows()["lane-q"]["situation"] != "quiet" || !strings.Contains(text, "lane-q  ") || !strings.Contains(text, "idle (quiet)  wait none") ||
		l.statusRows("FAKE_SCREEN=error")["lane-q"]["situation"] != "failed" {
		t.Fatal(text)
	}
	os.WriteFile(file, []byte("RESULT: done\n"), 0o644)
	if situation := l.statusRows()["lane-q"]["situation"]; situation != "result" {
		t.Error(situation)
	}
}

func TestStatusReadsTheProcessListingOnceForAllItsLanes(t *testing.T) {
	l := newLifecycle(t)
	lanes := []string{"lane-p", "lane-q", "lane-s"}
	for _, lane := range lanes {
		l.started(lane)
		if sent := l.lane([]string{"send", lane, "go", "--no-wait"}); sent.code != 0 {
			t.Fatal(sent)
		}
	}
	writeScript(t, l.bin+"/ps", "#!/bin/sh\necho \"ps $*\" >> \"$FAKE_LOG\"\n"+
		"printf '%s\\n' '  100     1  1-02:00:00 -zsh' '  200   100  1-01:59:58 claude' '  400   200    03:00:00 /bin/zsh' '  402   400    03:00:00 node'\n")
	psCalls := func() []string {
		var found []string
		for _, line := range strings.Split(fileText(l.calls), "\n") {
			if strings.HasPrefix(line, "ps ") {
				found = append(found, line)
			}
		}
		return found
	}
	os.Remove(l.calls)
	done := l.lane([]string{"status", "--json"}, "FAKE_SHELL_PID=100")
	rows := rowsByLane(t, done.stdout)
	for _, lane := range lanes {
		if rows[lane]["own_job"] != "pid 400 (zsh, node)" {
			t.Error(lane, rows[lane]["own_job"])
		}
	}
	if strings.Join(psCalls(), "|") != "ps -A -o pid=,ppid=,etime=,comm=" || len(l.callsOf("pane process-info")) != len(lanes) {
		t.Fatal(psCalls())
	}
	os.Remove(l.calls)
	if text := l.lane([]string{"status"}, "FAKE_SHELL_PID=100"); !strings.Contains(text.stdout, "own job pid 400 (zsh, node)") ||
		strings.Join(psCalls(), "|") != "ps -A -o pid=,ppid=,etime=,comm=" {
		t.Error(text, psCalls())
	}
}
