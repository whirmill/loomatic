package lane

// tools/mux/tests/lane/test_lane_coordination.py, part 2: put, brief under the records lock, watch, status. Put, the
// watch's outcomes and status's situation are lane's own decisions and records: in process on the engine, on each
// backend and on virtual time (#469); the brief's lock, the process listing and a live watch counted armed (its
// command line read with ps) stay on the Herdr fixture.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
)

// lanesDir is the engine's lanes directory (state.state_dir with its settings): never beside a background run.
func (e *engine) lanesDir() string {
	e.t.Helper()
	if !e.resetsCtx("lanesDir") {
		return ""
	}
	resetCtx()
	loadConfig()
	return StateDir()
}

// startedLane is a lane as start leaves it: its pane on the fake (its agent idle) and its start record, keyed to the pane's
// instance (a watch reads the record by it): its pane.
func (e *engine) startedLane(lane string) string {
	pane := e.lane(lane, "idle")
	where := e.where(pane)
	e.updateStart(lane, func(data *jsonvalue.Object) { data.Set("server", where.Server); data.Set("instance", where.Instance) })
	return pane
}

// newTask is `send <lane> <text> --no-wait --new-result`, its agent idle again after it: the result file its
// assignment names now.
func (e *engine) newTask(lane, text string) string {
	e.t.Helper()
	if code, out, errs := e.run("send", lane, text, "--no-wait", "--new-result"); code != 0 {
		e.t.Fatal(code, out, errs)
	}
	pane := e.fake.NamedAgent(lane)
	e.setAgent(pane, "idle")
	record, _ := e.assignment(pane, lane)
	return jsonvalue.Str(record.Value("result_path"))
}

// cursorOf is the caller's cursor of the lane's current send (test_lane_core.cursor): empty without one or for an
// earlier send or send time.
func (e *engine) cursorOf(lane string) *jsonvalue.Object {
	record, meta := e.assignment(e.fake.NamedAgent(lane), lane)
	path, _ := CursorPath(meta, e.fake.Own)
	held := jsonvalue.ReadObject(path)
	if held == nil || record == nil || !held.Truthy("send_id") || !jsonvalue.Eq(held.Value("send_id"), record.Value("send_id")) ||
		!jsonvalue.Eq(held.Value("sent"), record.Value("sent")) {
		return jsonvalue.NewObject()
	}
	return held
}

// delivers are the lane's deliver rows: outcome/result digest each.
func (e *engine) delivers(lane string) []string {
	var out []string
	for _, row := range usageRowsOf(e.lanesDir(), lane) {
		if row.Value("ev") == "deliver" {
			out = append(out, jsonvalue.Str(row.Value("outcome"))+"/"+jsonvalue.Str(row.Value("result_sha256")))
		}
	}
	return out
}

// statusRows is `status --json`'s rows by lane.
func (e *engine) statusRows() map[string]map[string]any {
	e.t.Helper()
	code, out, errs := e.run("status", "--json")
	if code != 0 {
		e.t.Fatal(code, out, errs)
	}
	return rowsByLane(e.t, out)
}

// fromClaudeCode runs the next commands as the lifecycle's caller does: from a Claude Code session (its watches and waits in
// the foreground).
func fromClaudeCode(t *testing.T) { t.Setenv("CLAUDE_CODE_SESSION_ID", "own-session") }

// harnessError is the screen of a harness that stopped on an error (the Herdr fixture's FAKE_SCREEN=error).
const harnessError = "● Working on it\n■ stream error: unexpected status 401 Unauthorized\n› Ask Codex to do anything\n"

func TestPutCopiesAFileIntoTheLaneDirectory(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fromClaudeCode(t)
		e.startedLane("lane-p")
		lanes := e.lanesDir()
		brief := e.base + "/brief.md"
		os.WriteFile(brief, []byte("the brief\n"), 0o644)
		if code, out, errs := e.run("put", "lane-p", brief); code != 0 || strings.TrimSpace(out) != lanes+"/lane-p/brief.md" ||
			fileText(lanes+"/lane-p/brief.md") != "the brief\n" {
			t.Fatal(code, out, errs)
		}
		if code, out, errs := e.run("put", "lane-p", brief, "--name", "brief-2.md"); !exists(lanes + "/lane-p/brief-2.md") {
			t.Fatal(code, out, errs)
		}
		record := fileText(lanes + "/lane-p/.meta/lane.json")
		for _, name := range []string{"../x", ".meta", ".meta/lane.json"} {
			if code, out, errs := e.run("put", "lane-p", brief, "--name", name); code != 1 {
				t.Error(name, code, out, errs)
			}
		}
		if code, out, errs := e.run("put", "lane-p", brief, "--name", "lane.json"); code != 0 ||
			fileText(lanes+"/lane-p/lane.json") != "the brief\n" || fileText(lanes+"/lane-p/.meta/lane.json") != record {
			t.Fatal(code, out, errs)
		}
		if code, _, _ := e.run("put", "nolane", brief); code != 1 {
			t.Fatal("put into no lane")
		}
		t.Setenv("LOOMATIC_LANE", "lane-r")
		if code, out, errs := e.run("put", "lane-p", brief, "--name", "from-a-lane.md"); code != 0 ||
			!exists(lanes+"/lane-p/from-a-lane.md") {
			t.Error(code, out, errs)
		}
	})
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
		// sleep absence: brief wrote its file, then takes the lock this test holds: it would have ended by now (an
		// unlocked brief writes its record and exits within milliseconds of its file, #523)
		time.Sleep(300 * time.Millisecond)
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
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fromClaudeCode(t)
		e.startedLane("lane-w")
		e.startedLane("lane-c")
		e.startedLane("lane-s")
		file := e.newTask("lane-w", "go")
		if code, out, errs := e.run("send", "lane-c", "go", "--no-wait"); code != 0 {
			t.Fatal(code, out, errs)
		}
		e.setAgent(e.fake.NamedAgent("lane-c"), "idle")
		e.constants(map[string]any{"mux_lane.config.WATCH_POLL_S": 0.2})
		t.Setenv("LANE_IDLE_GRACE_S", "600")
		label := e.fake.label
		code, out, errs := e.run("watch", "lane-w", "lane-c", "lane-gone", "--timeout-min", "0.1")
		rows := usageRowsOf(e.lanesDir(), "lane-c")
		settled := rows[len(rows)-1]
		if code != 0 || !strings.Contains(out, label+" lane lane-c settled: idle, with no background job of its own (no result file to check") ||
			!strings.Contains(out, "lane-gone: no start record here") || !strings.Contains(out, "Re-arm: lane watch lane-w --timeout-min 0.1") ||
			settled.Value("ev") != "deliver" || settled.Value("outcome") != "settled" || settled.Value("caller") != e.fake.Own ||
			strings.Join(jsonvalue.Strings(e.cursorOf("lane-c").Value("reported")), ",") != "settled" {
			t.Fatal(code, out, errs)
		}
		lanes := e.lanesDir()
		watcher := e.background("watch", "lane-w", "lane-c", "lane-s", "--timeout-min", "0.3")
		if !waitUntil(10*time.Second, func() bool { return exists(watchMarkerPath(lanes, "lane-w")) }) {
			watcher.wait(t, 30*time.Second)
			t.Fatalf("the watch never armed: %d %s %s", watcher.code, watcher.out, watcher.errs)
		}
		time.Sleep(500 * time.Millisecond) // sleep virtual: the watch armed, on the bubble's clock
		os.WriteFile(file, []byte("done\nRESULT: done\n"), 0o644)
		watcher.wait(t, 30*time.Second)
		if watcher.code != 0 || !strings.Contains(watcher.out, label+" lane lane-w: "+file+" ends with 'RESULT: done' (lane idle). Read it: lane result lane-w.") ||
			strings.Contains(watcher.out, "lane-c settled") || exists(watchMarkerPath(lanes, "lane-w")) {
			t.Fatal(watcher.code, watcher.out, watcher.errs)
		}
		if code, out, errs := e.run("result", "lane-w"); code != 0 {
			t.Fatal(code, out, errs)
		}
		e.newTask("lane-s", "go")
		checkpoint := func(text string) (int, string, string) {
			path := e.statePath("lane-s", ".checkpoints")
			os.MkdirAll(filepath.Dir(path), 0o755)
			data, _ := json.Marshal(map[string]any{"time": "now", "pane": "x", "text": text})
			appendLine(path, string(data))
			return e.run("watch", "lane-w", "lane-s", "--timeout-min", "0.05")
		}
		if code, out, errs := checkpoint("pick A or B"); code != 4 || !strings.Contains(out, "CHECKPOINT pick A or B (still idle)") {
			t.Fatal(code, out, errs)
		}
		if code, out, errs := checkpoint("pick C"); code != 4 || !strings.Contains(out, label+" lane lane-s: CHECKPOINT pick C (still idle).") ||
			strings.Contains(out, "RESULT: done") {
			t.Fatal(code, out, errs)
		}
		sha := digestOf(t, file)
		var outcomes []string
		for _, row := range usageRowsOf(e.lanesDir(), "lane-s") {
			if row.Value("ev") == "deliver" {
				outcomes = append(outcomes, jsonvalue.Str(row.Value("outcome")))
			}
		}
		delivered, _ := e.assignment(e.fake.NamedAgent("lane-w"), "lane-w")
		if strings.Join(e.delivers("lane-w"), ",") != "result/"+sha+",read/"+sha || delivered.Value("delivered") != sha ||
			strings.Join(outcomes, ",") != "checkpoint,checkpoint" {
			t.Error(e.delivers("lane-w"), outcomes)
		}
	})
}

// A live watch counts as a wait armed in status: status reads the watch's pid marker and the process's command line
// (TestWatchReturnsAtTheFirstEventOfAnyLaneOnce's status check while its watch ran, kept on the process fixture).
func TestARunningWatchCountsAsAWaitArmedInStatus(t *testing.T) {
	l := newLifecycle(t)
	l.started("lane-w")
	l.newTask("lane-w", "go")
	l.constants["mux_lane.config.WATCH_POLL_S"] = 0.2
	watcher := l.spawn([]string{"watch", "lane-w", "--timeout-min", "0.3"}, "LANE_IDLE_GRACE_S=600")
	waitUntil(10*time.Second, func() bool { return exists(watchMarkerPath(l.lanes(), "lane-w")) })
	if l.statusRows()["lane-w"]["wait_armed"] != true {
		watcher.stop(t)
		t.Fatal("the watch does not count as armed")
	}
	watcher.stop(t)
}

func TestWatchNeverCallsALaneWithADeliveredResultQuiet(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fromClaudeCode(t)
		e.startedLane("lane-d")
		file := e.newTask("lane-d", "go")
		os.WriteFile(file, []byte("RESULT: done\n"), 0o644)
		if _, out, _ := e.run("result", "lane-d"); !strings.Contains(out, "complete") {
			t.Fatal("not complete")
		}
		e.constants(map[string]any{"mux_lane.config.WATCH_POLL_S": 0.2})
		t.Setenv("LANE_IDLE_GRACE_S", "0.3")
		_, quiet, errs := e.run("watch", "lane-d", "--timeout-min", "0.05")
		sha := digestOf(t, file)
		delivered, _ := e.assignment(e.fake.NamedAgent("lane-d"), "lane-d")
		if !strings.Contains(quiet, "no event from lane-d") || strings.Contains(quiet, "without a RESULT: line") ||
			strings.Join(e.delivers("lane-d"), ",") != "read/"+sha || delivered.Value("delivered") != sha ||
			e.cursorOf("lane-d").Value("result") != sha {
			t.Error(quiet, errs)
		}
	})
}

func TestWatchReportsAHarnessErrorOncePerSendLikeAWait(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fromClaudeCode(t)
		pane := e.startedLane("lane-f")
		file := e.newTask("lane-f", "go")
		e.constants(map[string]any{"mux_lane.config.WATCH_POLL_S": 0.2})
		t.Setenv("LANE_IDLE_GRACE_S", "600")
		e.setPane(pane, func(p *fakes.Pane) { p.Screen = harnessError })
		code, out, errs := e.run("watch", "lane-f", "--timeout-min", "0.05")
		if code != 0 || !strings.Contains(out, e.fake.label+" lane lane-f settled on a harness error before "+file+
			" ended with a RESULT: line: '■ stream error: unexpected status 401 Unauthorized'.") ||
			strings.Join(jsonvalue.Strings(e.cursorOf("lane-f").Value("reported")), ",") != "failed" {
			t.Fatal(code, out, errs)
		}
		if _, again, errs := e.run("watch", "lane-f", "--timeout-min", "0.02"); !strings.Contains(again, "no event from lane-f") {
			t.Fatal(again, errs)
		}
		_, retry, errs := e.run("send", "lane-f", "retry", "--no-wait")
		if e.cursorOf("lane-f").Has("reported") {
			t.Error("reported kept past a new send", retry, errs)
		}
	})
}

func TestStatusShowsTheEnginesSituation(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fromClaudeCode(t)
		pane := e.startedLane("lane-q")
		file := e.newTask("lane-q", "go")
		_, text, _ := e.run("status")
		if e.statusRows()["lane-q"]["situation"] != "quiet" || !strings.Contains(text, "lane-q  ") ||
			!strings.Contains(text, "idle (quiet)  wait none") {
			t.Fatal(text)
		}
		e.setPane(pane, func(p *fakes.Pane) { p.Screen = harnessError })
		if situation := e.statusRows()["lane-q"]["situation"]; situation != "failed" {
			t.Fatal(situation)
		}
		e.setPane(pane, func(p *fakes.Pane) { p.Screen = "" })
		os.WriteFile(file, []byte("RESULT: done\n"), 0o644)
		if situation := e.statusRows()["lane-q"]["situation"]; situation != "result" {
			t.Error(situation)
		}
	})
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
