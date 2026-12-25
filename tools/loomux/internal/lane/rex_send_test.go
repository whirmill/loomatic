package lane

// tools/mux/tests/lane/test_lane_rex_send.py: `lane send` on Rex: the paste retry, submission resume and the calls a
// send makes.

import (
	"encoding/json"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

func TestPasteSkipsDuplicateCallWhenInspectReturnsSameOrEmptySession(t *testing.T) {
	run, inspect := pasteRun, pasteJSON
	t.Cleanup(func() { pasteRun, pasteJSON = run, inspect })
	for _, inspected := range []any{rexSession, "", nil} {
		calls := 0
		pasteRun = func([]string, float64, bool, string, []string) (string, error) {
			calls++
			return "", rexError("not found", rexNotFound, "")
		}
		pasteJSON = func(float64, bool, ...string) (*jsonvalue.Object, error) {
			return jsonvalue.NewObject("session_id", inspected), nil
		}
		err := (&RexBackend{}).paste("block:01", "hello", rexSession)
		if rexStatus(err) != rexNotFound || calls != 1 {
			t.Errorf("%v: %v after %d calls", inspected, err, calls)
		}
	}
}

func TestPasteRetriesOnceWhenInspectReturnsDifferentSession(t *testing.T) {
	run, inspect := pasteRun, pasteJSON
	t.Cleanup(func() { pasteRun, pasteJSON = run, inspect })
	var payloads []string
	pasteRun = func(args []string, _ float64, _ bool, _ string, _ []string) (string, error) {
		payloads = append(payloads, args[3])
		if len(payloads) == 1 {
			return "", rexError("not found", rexNotFound, "")
		}
		return "", nil
	}
	pasteJSON = func(float64, bool, ...string) (*jsonvalue.Object, error) {
		return jsonvalue.NewObject("session_id", "session:02-moved"), nil
	}
	if err := (&RexBackend{}).paste("block:01", "hello", rexSession); err != nil || len(payloads) != 2 {
		t.Fatalf("%v %v", err, payloads)
	}
	if jsonvalue.DecodeObject(payloads[0]).Value("session_id") != rexSession ||
		jsonvalue.DecodeObject(payloads[1]).Value("session_id") != "session:02-moved" {
		t.Errorf("payloads %v", payloads)
	}
}

// spied are the rows the spy logged (the file removed).
func spied(t *testing.T, spy string) []map[string]any {
	data, _ := os.ReadFile(spy)
	os.Remove(spy)
	var rows []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line != "" {
			row := map[string]any{}
			json.Unmarshal([]byte(line), &row)
			rows = append(rows, row)
		}
	}
	return rows
}

func TestAConfirmedSubmissionLetsARearmedWaitSkipThePreWait(t *testing.T) {
	f := newRexFixture(t)
	f.start("lane-c", "claude", "idle")
	f.nameResult("lane-c", f.tmp+"/result-c.md")
	if sent := f.lane([]string{"send", "lane-c", "hello", "--no-wait"}); sent.code != 0 {
		t.Fatal(sent)
	}
	if f.assignment("lane-c")["submitted"] != "working" {
		t.Errorf("record %v", f.assignment("lane-c"))
	}
	spy := f.tmp + "/spy.jsonl"
	waited := f.lane([]string{"wait", "lane-c", "--foreground", "--timeout-min", "0.03"}, spyEnv+"="+spy)
	if !strings.Contains(waited.stdout, "timed out") {
		t.Fatal(waited)
	}
	rows := spied(t, spy)
	if len(rows) == 0 || rows[0]["call"] != "file_wait" {
		t.Fatalf("rows %v", rows)
	}
	for _, row := range rows {
		if row["call"] == "wait_state" {
			t.Errorf("a wait_state: %v", rows)
		}
	}
}

func TestAnUnconfirmedOrLegacySubmissionKeepsThePreWait(t *testing.T) {
	f := newRexFixture(t)
	f.start("lane-d", "claude", "deaf")
	f.constants["mux_lane.backend_rex.SUBMIT_S"] = 1
	f.constants["mux_lane.config.RESUME_S"] = 0.2 // each wait's pre-wait: the resume guard, within the wait's 0.3-s timeout (#523)
	sent := f.lane([]string{"send", "lane-d", "hello", "--no-wait"})
	if sent.code != 0 || !strings.Contains(sent.stdout, "showed no activity") ||
		f.assignment("lane-d")["submitted"] != "unconfirmed" {
		t.Fatalf("%s %v", sent, f.assignment("lane-d"))
	}
	spy := f.tmp + "/spy.jsonl"
	firstUntil := func() any {
		f.lane([]string{"wait", "lane-d", "--foreground", "--timeout-min", "0.005"}, spyEnv+"="+spy)
		rows := spied(t, spy)
		if len(rows) == 0 {
			t.Fatal("no call")
		}
		return rows[0]["until"]
	}
	if until := firstUntil(); !reflect.DeepEqual(until, []any{"working"}) {
		t.Errorf("until %v", until)
	}
	marker := f.assignment("lane-d")
	marker["submitted"] = nil
	f.writeJSON(f.lanes+"/lane-d/.meta/assignment.json", marker)
	if until := firstUntil(); !reflect.DeepEqual(until, []any{"working"}) {
		t.Errorf("legacy until %v", until)
	}
}

func TestSendNoWaitThenAnImmediateWaitGivesNoFalseSettle(t *testing.T) {
	f := newRexFixture(t)
	f.start("lane-n", "claude", "idle")
	work := f.tmp + "/work-n.txt"
	if sent := f.lane([]string{"send", "lane-n", "work:2:" + work + ":finished", "--no-wait"}); sent.code != 0 ||
		f.assignment("lane-n")["submitted"] != "working" {
		t.Fatal(sent)
	}
	began := time.Now()
	waited := f.lane([]string{"wait", "lane-n", "--foreground", "--timeout-min", "1"})
	if !regexp.MustCompile(`settled: (done|idle)`).MatchString(waited.stdout) {
		t.Fatal(waited)
	}
	data, _ := os.ReadFile(work)
	if !strings.Contains(string(data), "finished") || time.Since(began) < time.Second {
		t.Errorf("settled before the work was done: %q after %v", data, time.Since(began))
	}
}

func (f *rexFixture) sendCalls(lane string, args []string, extra ...string) (laneRun, [][]string) {
	before := len(f.calls())
	sent := f.lane(append([]string{"send", lane}, args...), extra...)
	return sent, f.calls()[before:]
}

func callsWhere(calls [][]string, match func([]string) bool) [][]string {
	var found [][]string
	for _, call := range calls {
		if match(call) {
			found = append(found, call)
		}
	}
	return found
}

func lastWord(call []string, word string) bool { return len(call) > 0 && call[len(call)-1] == word }

func prefixed(call []string, words ...string) bool {
	return len(call) >= len(words) && reflect.DeepEqual(call[:len(words)], words)
}

func TestSendAsksProgramStatusOnceWithNoLookBeforeItAndTheSessionFromTheRecord(t *testing.T) {
	f := newRexFixture(t)
	record := f.start("lane-s", "claude", "idle")
	block := record["pane_id"].(string)
	sent, calls := f.sendCalls("lane-s", []string{"hello", "--no-wait"})
	if sent.code != 0 || !strings.Contains(sent.stdout, "sent (--no-wait)") {
		t.Fatal(sent)
	}
	status := callsWhere(calls, func(c []string) bool { return lastWord(c, "program_status") })
	if !reflect.DeepEqual(status, [][]string{{"block", "call", "-b", block, "program_status"}}) {
		t.Errorf("status %v", calls)
	}
	if len(callsWhere(calls, func(c []string) bool { return lastWord(c, "process") || prefixed(c, "capture") })) > 0 {
		t.Errorf("a look: %v", calls)
	}
	if len(callsWhere(calls, func(c []string) bool { return prefixed(c, "block", "inspect", block) })) > 0 ||
		len(callsWhere(calls, func(c []string) bool { return prefixed(c, "block", "inspect") })) > 1 {
		t.Errorf("inspects %v", calls)
	}
	paste := callsWhere(calls, func(c []string) bool { return prefixed(c, "api", "call", "block.event") })
	if len(paste) != 1 || jsonvalue.DecodeObject(paste[0][3]).Value("session_id") != record["workspace_id"] {
		t.Errorf("paste %v", paste)
	}
	if keys := callsWhere(calls, func(c []string) bool { return c[0] == "send-key" }); !reflect.DeepEqual(keys,
		[][]string{{"send-key", "-b", block, "enter"}}) {
		t.Errorf("keys %v", keys)
	}
	if len(callsWhere(calls, func(c []string) bool { return prefixed(c, "events") })) != 1 {
		t.Errorf("events %v", calls)
	}
	whoami := len(callsWhere(calls, func(c []string) bool { return prefixed(c, "whoami") }))
	if whoami < 1 || whoami > 2 || len(calls) > 6 {
		t.Errorf("%d calls: %v", len(calls), calls)
	}
}

func TestASendToASilentHarnessLooksOnFromTheStatusItRead(t *testing.T) {
	f := newRexFixture(t)
	record := f.start("lane-q", "claude", "silent")
	block := record["pane_id"].(string)
	sent, calls := f.sendCalls("lane-q", []string{"hello", "--no-wait"})
	if sent.code != 0 {
		t.Fatal(sent)
	}
	var before [][]string
	for _, call := range calls {
		if prefixed(call, "api", "call", "block.event") {
			break
		}
		before = append(before, call)
	}
	if status := callsWhere(before, func(c []string) bool { return lastWord(c, "program_status") }); !reflect.DeepEqual(status,
		[][]string{{"block", "call", "-b", block, "program_status"}}) ||
		len(callsWhere(before, func(c []string) bool { return lastWord(c, "process") })) != 1 ||
		len(callsWhere(before, func(c []string) bool { return prefixed(c, "capture") })) > 1 {
		t.Errorf("calls %v", calls)
	}
}

func TestStartCallCountBound(t *testing.T) {
	f := newRexFixture(t)
	for _, mode := range []string{"idle", "silent"} {
		before := len(f.calls())
		name := "lane-" + mode[:1]
		f.start(name, "claude", mode)
		calls := f.calls()[before:]
		block := f.record(name)["pane_id"].(string)
		mine := callsWhere(calls, func(c []string) bool { return contains(c, block) })
		status := len(callsWhere(mine, func(c []string) bool { return lastWord(c, "program_status") }))
		process := len(callsWhere(mine, func(c []string) bool { return lastWord(c, "process") }))
		capture := len(callsWhere(mine, func(c []string) bool { return prefixed(c, "capture") }))
		if status < 1 || process > status || capture > status+1 ||
			len(callsWhere(calls, func(c []string) bool { return prefixed(c, "events") })) != 1 {
			t.Errorf("%s: %d status %d process %d capture: %v", mode, status, process, capture, calls)
		}
	}
}

func TestCloseCallCountBound(t *testing.T) {
	f := newRexFixture(t)
	block := f.start("lane-z", "claude", "idle")["pane_id"].(string)
	before := len(f.calls())
	if closed := f.lane([]string{"close", "lane-z"}); closed.code != 0 {
		t.Fatal(closed)
	}
	calls := f.calls()[before:]
	closes := callsWhere(calls, func(c []string) bool { return prefixed(c, "block", "close") })
	if !reflect.DeepEqual(closes, [][]string{{"block", "close", block}}) ||
		len(callsWhere(calls, func(c []string) bool { return prefixed(c, "events") })) > 0 ||
		len(callsWhere(calls, func(c []string) bool { return lastWord(c, "program_status") })) > 2 || len(calls) > 11 {
		t.Errorf("%d calls: %v", len(calls), calls)
	}
}
