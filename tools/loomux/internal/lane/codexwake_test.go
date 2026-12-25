package lane

// tools/mux/tests/lane/test_lane_codex_wake.py: the Codex coordinator wake on the wait engine (stage 13 B8, D18,
// #234), in process against the in-memory fake provider, for each backend in turn.

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

const codexResult = "findings\nRESULT: done\n"

// fakeCodexOn is `codex` on the engine's PATH running body (sh) after logging its arguments: the log.
func (e *engine) fakeCodexOn(body string) string {
	calls := e.base + "/codex-calls.log"
	writeScript(e.t, e.base+"/bin/codex", "#!/bin/sh\nprintf \"%s\\n\" \"$*\" >> \""+calls+"\"\n"+body+"\n")
	return calls
}

func sha(path string) string {
	data, _ := os.ReadFile(path)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// finishedPane is a bare agent sent a task with a new result file, which it then wrote and went idle.
func (e *engine) finishedPane() (string, string) {
	pane := e.bare("bare-a", "idle")
	if code, out, errs := e.run("send", "bare-a", "task", "--no-wait", "--new-result"); code != 0 {
		e.t.Fatal(out, errs)
	}
	record, _ := e.recordAndCursor(pane)
	path := record.Value("result_path").(string)
	e.idle(pane)
	os.WriteFile(path, []byte(codexResult), 0o644)
	return pane, path
}

// recordAndCursor is the pane's assignment record and the coordinator's cursor for its send.
func (e *engine) recordAndCursor(pane string) (*jsonvalue.Object, *jsonvalue.Object) {
	record, directory := e.assignment(pane, "")
	if record == nil {
		e.t.Fatal("no record")
	}
	cursor, _ := ReadCursor(directory, e.fake.Own, record.Value("send_id"))
	return record, cursor
}

// usageOf is the usage rows of one event.
func (e *engine) usageOf(ev string) []*jsonvalue.Object {
	var out []*jsonvalue.Object
	for _, row := range usageRowsOf(e.base+"/state/lane", "") {
		if row.Value("ev") == ev {
			out = append(out, row)
		}
	}
	return out
}

func (e *engine) noticeTitles() string {
	var titles []string
	for _, notice := range e.fake.noticeList() {
		titles = append(titles, notice.Title)
	}
	return strings.Join(titles, "|")
}

func queueCalls(calls string) []string {
	var out []string
	for _, line := range strings.Split(fileText(calls), "\n") {
		if strings.HasPrefix(line, "queue --thread ") {
			out = append(out, line)
		}
	}
	return out
}

func TestACodexQueueTimeoutNotifiesAndLeavesTheResultUnread(t *testing.T) {
	osTest(t, "lane runs a codex script (fakeCodexOn): a real child process")
	eachBackend(t, func(t *testing.T, e *engine) {
		e.constants(map[string]any{"mux_lane.config.CODEX_QUEUE_TIMEOUT_S": 2.0}) // room for a new script's first exec (macOS checks it first: 0.2-0.3 s)
		calls := e.fakeCodexOn("exec sleep 10")
		pane, path := e.finishedPane()
		began := time.Now()
		code, out, errs := e.run("wait", pane, "--thread", "t-1", "--no-detach", "--timeout-min", "0.05")
		log := fileText(e.statePath(pane, ".log"))
		if code != 0 || time.Since(began) > 5*time.Second || !strings.HasPrefix(fileText(calls), "queue --thread t-1 --message ") ||
			!strings.Contains(fileText(calls), "RESULT: done") || e.noticeTitles() != "Lane "+pane+" needs its coordinator" ||
			!strings.Contains(log, "codex queue timed out after 2 s") || !strings.Contains(log, "fell back to a") {
			t.Fatalf("%d %s %s %v\n%s", code, out, errs, time.Since(began), log)
		}
		record, cursor := e.recordAndCursor(pane)
		announce := e.usageOf("announce")
		if record.Value("announced") != sha(path) || record.Value("delivered") != nil || cursor.Has("result") ||
			len(announce) != 1 || announce[0].Value("outcome") != "result" || announce[0].Value("result_sha256") != sha(path) ||
			len(e.usageOf("deliver")) != 0 {
			t.Fatalf("%v %v", record, cursor)
		}
		code, out, errs = e.run("wait", pane, "--foreground", "--timeout-min", "0.02")
		record, cursor = e.recordAndCursor(pane)
		if code != 0 || !strings.Contains(out, path+" ends with 'RESULT: done'") || record.Value("announced") != sha(path) ||
			record.Value("delivered") != sha(path) || cursor.Value("result") != sha(path) {
			t.Errorf("%d %s %s", code, out, errs)
		}
	})
}

// detachedWatch makes this process the detached watch.
func detachedWatch(t *testing.T) {
	saved := sharedDetach
	sharedDetach = func(bool) (bool, error) { return true, nil }
	t.Cleanup(func() { sharedDetach = saved })
}

// keyedLane is a lane whose start record keeps its pane's server and instance, sent a task with a new result
// file, which it wrote and went idle: (pane, where, result file).
func (e *engine) keyedLane(lane string) (string, Instance, string) {
	pane := e.lane(lane, "idle")
	where := e.where(pane)
	e.updateStart(lane, func(data *jsonvalue.Object) { data.Set("server", where.Server); data.Set("instance", where.Instance) })
	if code, out, errs := e.run("send", lane, "task", "--no-wait", "--new-result"); code != 0 {
		e.t.Fatal(out, errs)
	}
	record, _ := e.assignment(pane, lane)
	path := record.Value("result_path").(string)
	e.idle(pane)
	os.WriteFile(path, []byte(codexResult), 0o644)
	return pane, where, path
}

func TestAWatchWhoseCodexWakeFallsBackLeavesTheResultUnread(t *testing.T) {
	osTest(t, "lane runs a codex script (fakeCodexOn): a real child process")
	eachBackend(t, func(t *testing.T, e *engine) {
		calls := e.fakeCodexOn("echo 'no app-server' >&2\nexit 1")
		detachedWatch(t)
		pane, _, path := e.keyedLane("lane-w")
		code, out, errs := e.run("watch", "lane-w", "--thread", "t-2", "--timeout-min", "0.05")
		after, _ := e.assignment(pane, "lane-w")
		if code != 0 || !strings.HasPrefix(fileText(calls), "queue --thread t-2 --message ") ||
			e.noticeTitles() != "Lane lane-w: watch event" || after.Value("announced") != sha(path) || after.Value("delivered") != nil {
			t.Fatalf("%d %s %s %v", code, out, errs, after)
		}
		code, out, errs = e.run("wait", "lane-w", "--foreground", "--timeout-min", "0.02")
		after, _ = e.assignment(pane, "lane-w")
		if code != 0 || !strings.Contains(out, path+" ends with 'RESULT: done'") || after.Value("delivered") != sha(path) {
			t.Errorf("%d %s %s", code, out, errs)
		}
	})
}

func TestOnlyAQueueThatExits0DeliversAndAnUnshownNoticeRecordsNothing(t *testing.T) {
	osTest(t, "lane runs a codex script (fakeCodexOn): a real child process")
	eachBackend(t, func(t *testing.T, e *engine) {
		calls := e.fakeCodexOn("exit 1")
		var asked []string
		e.fake.onNotice = func(title, body string) string { asked = append(asked, title); return "no terminal took it" }
		pane, path := e.finishedPane()
		code, out, errs := e.run("wait", pane, "--thread", "t-3", "--no-detach", "--timeout-min", "0.05")
		record, cursor := e.recordAndCursor(pane)
		if code != 0 || len(queueCalls(calls)) != 1 || strings.Join(asked, "|") != "Lane "+pane+" needs its coordinator" ||
			record.Value("announced") != nil || record.Value("delivered") != nil || cursor.Has("result") ||
			!strings.Contains(fileText(e.statePath(pane, ".log")), "notification not shown: no terminal took it") {
			t.Fatalf("%d %s %s %v", code, out, errs, asked)
		}
		os.Remove(calls)
		asked = nil
		calls = e.fakeCodexOn("exit 0")
		code, out, errs = e.run("wait", pane, "--thread", "t-3", "--no-detach", "--timeout-min", "0.05")
		queued := queueCalls(calls)
		record, cursor = e.recordAndCursor(pane)
		if code != 0 || len(queued) != 1 || !strings.HasPrefix(queued[0], "queue --thread t-3 --message ") ||
			!strings.Contains(fileText(calls), "RESULT: done") || len(asked) != 0 || len(e.fake.noticeList()) != 0 ||
			record.Value("announced") != nil || record.Value("delivered") != sha(path) || cursor.Value("result") != sha(path) {
			t.Fatalf("%d %s %s", code, out, errs)
		}
		if code, out, errs := e.run("wait", pane, "--foreground", "--timeout-min", "0.005"); code != 0 ||
			!strings.Contains(out, "wait timed out") || strings.Contains(out, "RESULT: done") {
			t.Errorf("%d %s %s", code, out, errs)
		}
	})
}

func TestAWatchOverMachinesWhoseCodexWakeFallsBackAnnouncesItsLocalResults(t *testing.T) {
	osTest(t, "lane runs a codex script (fakeCodexOn): a real child process")
	eachBackend(t, func(t *testing.T, e *engine) {
		calls := e.fakeCodexOn("exit 1")
		detachedWatch(t)
		pane, _, path := e.keyedLane("lane-m")
		savedAny, savedFan := anyForwarded, fanOutWatch
		t.Cleanup(func() { anyForwarded, fanOutWatch = savedAny, savedFan })
		anyForwarded = func([]string) bool { return true }
		fanOutWatch = func(lanes []string, minutes float64) (string, int, []*Pending) {
			found := ViewOf("lane-m", e.fake.Own, nil, false)
			row := exported(&staged{View: found, Kind: "result", Fields: jsonvalue.NewObject("sha256", sha(path), "line",
				"RESULT: done", "state", "idle", "file", path)})
			answer := &Answer{Code: 0, Stdout: "Lane lane-m: " + path + " ends with 'RESULT: done'.\n",
				Trailer: jsonvalue.NewObject("deliveries", []any{row})}
			return answer.Stdout, 0, []*Pending{{Answer: answer, Lanes: []string{"lane-m"}, Local: true, Who: e.fake.Own}}
		}
		code, out, errs := e.run("watch", "lane-m", "far-b", "--thread", "t-4", "--timeout-min", "0.05")
		after, directory := e.assignment(pane, "lane-m")
		cursor, _ := ReadCursor(directory, e.fake.Own, after.Value("send_id"))
		if code != 0 || len(queueCalls(calls)) != 1 || e.noticeTitles() != "Lane lane-m,far-b: watch event" ||
			after.Value("announced") != sha(path) || after.Value("delivered") != nil || cursor.Has("result") {
			t.Fatalf("%d %s %s %v", code, out, errs, after)
		}
		if code, out, errs := e.run("wait", "lane-m", "--foreground", "--timeout-min", "0.02"); code != 0 ||
			!strings.Contains(out, path+" ends with 'RESULT: done'") {
			t.Errorf("%d %s %s", code, out, errs)
		}
	})
}
