package lane

// tools/mux/tests/lane/test_lane_status.py, part 2: what the coordinator was told, the usage log's jq recipe, read,
// checkpoint, and status after an addendum.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

func (l *lifecycle) onlyRow() map[string]any {
	rows := jsonRows(l.t, l.lane([]string{"status", "--json"}).stdout)
	if len(rows) != 1 {
		l.t.Fatalf("%v", rows)
	}
	return rows[0]
}

func joinedOf(value any) string { return strings.Join(stringsOf(value), "|") }

func TestStatusFlagsOnlyWhatTheCoordinatorWasNotTold(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-t", l.cwdArgs("claude", "--force"))
	result := l.resultFile("")
	l.nameResult("lane-t", result)
	if sent := l.lane([]string{"send", "lane-t", "go", "--no-wait"}); sent.code != 0 {
		t.Fatal(sent)
	}
	time.Sleep(10 * time.Millisecond) // sleep mtime: a later mtime than the send's (a sub-second clock)
	os.WriteFile(result, []byte("RESULT: done\n"), 0o644)
	if told := l.lane([]string{"wait", "lane-t"}); !strings.Contains(told.stdout, "ends with 'RESULT: done'") {
		t.Fatal(told)
	}
	row := l.onlyRow()
	text := l.lane([]string{"status"}).stdout
	// told: nothing owed, only DONE, NOT CLOSED (an idle lane whose told RESULT: done still waits for its close)
	if _, has := row["told"]; joinedOf(row["marks"]) != DoneNotClosed || joinedOf(row["owed"]) != "" || has ||
		strings.Contains(text, "UNACKED") || strings.Contains(text, "not told yet") {
		t.Fatal(row)
	}
	if read := l.lane([]string{"result", "lane-t"}); read.code != 0 {
		t.Fatal(read)
	}
	if row = l.onlyRow(); joinedOf(row["marks"]) != DoneNotClosed || joinedOf(row["owed"]) != "" {
		t.Fatal(row)
	}
	os.WriteFile(result, []byte("more\nRESULT: done\n"), 0o644)
	if row = l.onlyRow(); joinedOf(row["marks"]) != "result unread (no wait armed)" || joinedOf(row["owed"]) != "result" ||
		!strings.Contains(l.lane([]string{"status"}).stdout, "  not told yet: result (no wait armed)") {
		t.Fatal(row)
	}
	l.lane([]string{"close", "lane-t"})
	l.start("lane-u", l.cwdArgs("claude", "--force"))
	record := l.record("lane-u")
	delete(record, "result_file")
	writeJSONFile(t, l.lanes()+"/lane-u/.meta/lane.json", record)
	l.lane([]string{"send", "lane-u", "go", "--no-wait"})
	if row = l.onlyRow(); row["situation"] != "settled" || joinedOf(row["owed"]) != "settled" {
		t.Fatal(row)
	}
	meta := l.lanes() + "/lane-u/.meta"
	held := map[string]any{}
	json.Unmarshal([]byte(fileText(meta+"/assignment.json")), &held)
	writeJSONFile(t, meta+"/cursor-w9:p9", map[string]any{"caller": "w9:p9", "send_id": held["send_id"], "sent": held["sent"],
		"reported": []any{"settled"}})
	if row = l.onlyRow(); row["situation"] != "settled" || joinedOf(row["owed"]) != "" {
		t.Error(row)
	}
}

// usageRecipe is docs/orchestration.md's one `sh` block defining lane_timeline and lane_starts.
func usageRecipe(t *testing.T) string {
	text := fileText(gokit.RepoPath(t, "docs/orchestration.md"))
	var found []string
	for _, match := range regexp.MustCompile("(?ms)^```sh\n(.*?)^```$").FindAllStringSubmatch(text, -1) {
		if strings.Contains(match[1], "lane_timeline() {") && strings.Contains(match[1], "lane_starts() {") {
			found = append(found, match[1])
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d sh blocks define lane_timeline and lane_starts", len(found))
	}
	return found[0]
}

// recipe runs script after the recipe (without its lines holding drop) in this test's environment, jq on PATH.
func (l *lifecycle) recipe(script, drop string) laneRun {
	jq, err := exec.LookPath("jq")
	if err != nil {
		l.t.Fatal("the usage-log recipe needs jq on PATH")
	}
	var lines []string
	for _, line := range strings.Split(usageRecipe(l.t), "\n") {
		if drop == "" || !strings.Contains(line, drop) {
			lines = append(lines, line)
		}
	}
	return runProgram(l.t, "sh", []string{"-c", strings.Join(lines, "\n") + "\n" + script},
		gokit.With(l.env(), "PATH="+gokit.SystemPath(filepath.Dir(jq)), "LC_ALL=C"))
}

func TestTheDocumentedJqRecipeShowsALanesTimelineAndADaysStarts(t *testing.T) {
	l := newLifecycle(t)
	lanes := l.lanes()
	l.start("lane-y", l.cwdArgs("claude", "--force"))
	if sent := l.lane([]string{"send", "lane-y", "the prompt body", "--no-wait", "--new-result"}); sent.code != 0 {
		t.Fatal(sent)
	}
	held := map[string]any{}
	json.Unmarshal([]byte(fileText(lanes+"/lane-y/.meta/assignment.json")), &held)
	result := held["result_path"].(string)
	time.Sleep(10 * time.Millisecond) // sleep mtime: a later mtime than the send's (a sub-second clock)
	os.WriteFile(result, []byte("secret body line\nRESULT: done\n"), 0o644)
	if waited := l.lane([]string{"wait", "lane-y", "--timeout-min", "0.5"}); !strings.Contains(waited.stdout, "RESULT: done") {
		t.Fatal(waited)
	}
	data, _ := os.ReadFile(result)
	sum := sha256.Sum256(data)
	sha := hex.EncodeToString(sum[:])
	rows := usageRowsOf(lanes, "lane-y")
	var events []string
	for _, row := range rows {
		events = append(events, row.Value("ev").(string))
	}
	log := fileText(lanes + "/events.jsonl")
	if strings.Join(events, ",") != "start,send,arm,deliver" || rows[0].Value("kind") != "claude" || rows[0].Value("backend") != "herdr" ||
		rows[0].Value("caller") != "w1:p1" || rows[1].Value("caller") != "w9:p9" || rows[1].Value("armed") != false ||
		rows[3].Value("outcome") != "result" || rows[3].Value("result_sha256") != sha || rows[3].Value("caller") != "w9:p9" ||
		strings.Contains(log, "secret body") || strings.Contains(log, "the prompt body") {
		t.Fatalf("%v", events)
	}
	timeline := l.recipe("lane_timeline lane-y", "")
	var shown [][]string
	for _, line := range strings.Split(strings.TrimSpace(timeline.stdout), "\n") {
		shown = append(shown, strings.Split(line, "\t"))
	}
	if timeline.code != 0 || len(shown) != len(rows) {
		t.Fatal(timeline)
	}
	for index, row := range rows {
		if shown[index][0] != row.Value("ts") || shown[index][1] != row.Value("ev") {
			t.Fatalf("%v %v", shown[index], row)
		}
	}
	has := func(fields string, words ...string) bool {
		set := map[string]bool{}
		for _, word := range strings.Split(fields, " ") {
			set[word] = true
		}
		for _, word := range words {
			if !set[word] {
				return false
			}
		}
		return true
	}
	if !has(shown[0][2], "kind=claude", "backend=herdr", "caller=w1:p1") || !has(shown[3][2], "outcome=result", "result_sha256="+sha,
		"caller=w9:p9") || strings.Contains(timeline.stdout, "machine=") || exists(lanes+"/events.jsonl.1") ||
		l.recipe("usage_log > /dev/null && echo read", "").stdout != "read\n" {
		t.Fatal(timeline.stdout)
	}
	l.lane([]string{"close", "lane-y"})
	os.Rename(lanes+"/events.jsonl", lanes+"/events.jsonl.1")
	file, _ := os.OpenFile(lanes+"/events.jsonl.1", os.O_WRONLY|os.O_APPEND, 0o644)
	file.WriteString("not json\n{\"ev\": \"start\"}\n{\"ev\": \"start\", \"ts\": 5, \"target\": {\"x\": 1}}\n")
	file.Close()
	l.start("lane-y", l.cwdArgs("claude", "--force"))
	if over := l.start("lane-z", l.cwdArgs("codex", "--share-cwd", "--force"), "FAKE_BUDGET=1"); !strings.Contains(over.stdout,
		"at the cap, started with --force") {
		t.Fatal(over)
	}
	rows = usageRowsOf(lanes, "lane-y")
	if len(rows) != 1 || rows[0].Value("ev") != "start" {
		t.Fatal(rows)
	}
	if timeline = l.recipe("lane_timeline lane-y", ""); strings.TrimSpace(timeline.stdout) != rows[0].Value("ts").(string)+"\tstart\t"+
		strings.SplitN(strings.TrimSpace(timeline.stdout), "\t", 3)[2] {
		t.Fatal(timeline.stdout)
	}
	whole := l.recipe("lane_timeline lane-y", "rindex")
	var whose []string
	for _, line := range strings.Split(strings.TrimSpace(whole.stdout), "\n") {
		whose = append(whose, strings.Split(line, "\t")[1])
	}
	if strings.Join(whose, ",") != "start,send,arm,deliver,close,start" {
		t.Fatal(whole)
	}
	rotatedLines := strings.Split(strings.TrimSpace(fileText(lanes+"/events.jsonl.1")), "\n")
	var starts []map[string]any
	for _, line := range append(rotatedLines[:len(rotatedLines)-3], strings.Split(strings.TrimSpace(fileText(lanes+"/events.jsonl")), "\n")...) {
		row := map[string]any{}
		if json.Unmarshal([]byte(line), &row) == nil && row["ev"] == "start" {
			starts = append(starts, row)
		}
	}
	var kinds []string
	for _, row := range starts {
		kinds = append(kinds, row["target"].(string)+":"+map[bool]string{true: "forced", false: ""}[row["forced"] == true])
	}
	if strings.Join(kinds, ",") != "lane-y:,lane-y:,lane-z:forced" {
		t.Fatal(kinds)
	}
	days := map[string]bool{}
	for _, row := range starts {
		days[row["ts"].(string)[:10]] = true
	}
	var dayList, listed, want []string
	for day := range days {
		dayList = append(dayList, day)
	}
	sort.Strings(dayList)
	for _, day := range dayList {
		done := l.recipe("lane_starts "+day, "")
		if done.code != 0 {
			t.Fatal(done)
		}
		listed = append(listed, strings.Split(strings.TrimRight(done.stdout, "\n"), "\n")...)
	}
	for _, row := range starts {
		forced := ""
		if row["forced"] == true {
			forced = "forced"
		}
		want = append(want, strings.Join([]string{row["ts"].(string), row["target"].(string), row["kind"].(string), row["backend"].(string),
			row["caller"].(string), forced}, "\t"))
	}
	if strings.Join(listed, "\n") != strings.Join(want, "\n") {
		t.Fatalf("%q\n%q", listed, want)
	}
	if none := l.recipe("lane_starts 1999-01-01", ""); none.code != 0 || none.stdout != "" {
		t.Fatal(none)
	}
	if same := l.recipe(`[ "$(lane_starts)" = "$(lane_starts "$(date -u +%F)")" ] && echo same`, ""); same.stdout != "same\n" {
		t.Error(same)
	}
}

func TestReadPrintsTheLanesRecentScreen(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-r", l.cwdArgs("claude", "--force"))
	if done := l.lane([]string{"read", "lane-r", "--lines", "40"}); done.code != 0 || done.stdout != "  Opus 5.5 · Claude Max\n" ||
		lastOf(l.callsOf("agent read")) != "herdr agent read lane-r --source recent-unwrapped --lines 40" {
		t.Fatal(done)
	}
	if done := l.lane([]string{"read", "lane-r"}, "LOOMATIC_LANE=lane-r"); done.code != 0 {
		t.Fatal(done)
	}
	if done := l.lane([]string{"read", "lane-r", "--lines", "0"}); done.code != 2 {
		t.Error(done)
	}
}

func TestCheckpointFromALanePaneRecordsAndNotifiesOnItsMachine(t *testing.T) {
	l := newLifecycle(t)
	if done := l.start("lane-c", l.cwdArgs("claude")); done.code != 0 {
		t.Fatal(done)
	}
	panes := l.panes()
	pane := panes[len(panes)-1]["pane_id"].(string)
	laneEnv := []string{"CLAUDE_CODE_SESSION_ID=lane-session", "HERDR_PANE_ID=" + pane}
	done := l.lane([]string{"checkpoint", "night lanes may be released"}, laneEnv...)
	log := l.lanes() + "/lane-c/.meta/checkpoints"
	lines := strings.Split(strings.TrimSpace(fileText(log)), "\n")
	entry := map[string]any{}
	json.Unmarshal([]byte(lines[len(lines)-1]), &entry)
	if done.code != 0 || !strings.Contains(done.stdout, "checkpoint recorded for lane lane-c in "+log) || !strings.Contains(done.stdout, "Keep working.") ||
		entry["pane"] != pane || entry["text"] != "night lanes may be released" ||
		!contains(l.callsOf("notification"), "herdr notification show Lane lane-c: checkpoint --body night lanes may be released") {
		t.Fatal(done, l.callsOf("notification"))
	}
	os.Remove(l.lanes() + "/lane-c/.meta/lane.json")
	text := l.base + "/decision.md"
	os.WriteFile(text, []byte("pick a db:\npostgres or sqlite\n"), 0o644)
	remote := l.lane([]string{"checkpoint", "--file", text}, laneEnv...)
	lines = strings.Split(strings.TrimSpace(fileText(log)), "\n")
	json.Unmarshal([]byte(lines[len(lines)-1]), &entry)
	if remote.code != 0 || entry["text"] != "pick a db:\npostgres or sqlite" {
		t.Error(remote, entry)
	}
}

func TestCheckpointFindsALocalLaneByItsRecordWhenItsAgentHasNoName(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-r", l.cwdArgs("claude"))
	state := map[string]any{}
	json.Unmarshal([]byte(fileText(l.state)), &state)
	panes := anyList(state["panes"])
	last := panes[len(panes)-1].(map[string]any)
	last["unnamed"] = true
	writeJSONFile(t, l.state, state)
	if done := l.lane([]string{"checkpoint", "x"}, "CLAUDE_CODE_SESSION_ID=lane-session", "HERDR_PANE_ID="+last["pane_id"].(string)); done.code != 0 ||
		!exists(l.lanes()+"/lane-r/.meta/checkpoints") {
		t.Error(done)
	}
}

func TestCheckpointOutsideALaneExplainsAndFails(t *testing.T) {
	l := newLifecycle(t)
	if done := l.lane([]string{"checkpoint", "x"}); done.code != 1 || !strings.Contains(done.stderr, "pane w1:p1 is not a lane") ||
		!strings.Contains(done.stderr, "lane start names a lane's agent after the lane") {
		t.Fatal(done)
	}
	if done := l.lane([]string{"checkpoint", "x"}, "CLAUDE_CODE_SESSION_ID=other", "HERDR_PANE_ID=w7:p7"); done.code != 1 ||
		!strings.Contains(done.stderr, "not run from a Herdr pane") || !strings.Contains(done.stderr, "HERDR_PANE_ID=w7:p7") {
		t.Fatal(done)
	}
	for _, args := range [][]string{{}, {"x", "--file", "y"}, {"  "}} {
		if done := l.lane(append([]string{"checkpoint"}, args...)); done.code != 2 {
			t.Errorf("%v: %s", args, done)
		}
	}
	var found []string
	filepath.Walk(l.lanes(), func(path string, info os.FileInfo, err error) error {
		if err == nil && strings.Contains(filepath.Base(path), "checkpoints") {
			found = append(found, path)
		}
		return nil
	})
	if len(found) != 0 || len(l.callsOf("notification")) != 0 {
		t.Error(found)
	}
}

func TestStatusAfterAnAddendumJudgesTheLaneNotTheResultBeforeIt(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-z", l.cwdArgs("claude", "--force"))
	result := l.nameResult("lane-z", l.resultFile("RESULT: BLOCKED which port?\n"))
	if told := l.lane([]string{"wait", "lane-z", "--timeout-min", "0.05"}); !strings.Contains(told.stdout, "ends with 'RESULT: BLOCKED which port?'") {
		t.Fatal(told)
	}
	if done := l.lane([]string{"send", "lane-z", "use 8080", "--no-wait"}); done.code != 0 {
		t.Fatal(done)
	}
	l.setStatus("lane-z", "idle")
	row := l.onlyRow()
	if row["situation"] == "result" || !contains(stringsOf(row["marks"]), "IDLE, NO RESULT") || contains(stringsOf(row["owed"]), "result") ||
		row["result"] != "RESULT: BLOCKED which port? (from before the last send)" {
		t.Fatal(row)
	}
	l.setStatus("lane-z", "blocked")
	if row = l.onlyRow(); row["situation"] != "blocked" || stringsOf(row["marks"])[0] != "WAITING FOR INPUT" {
		t.Fatal(row)
	}
	l.setStatus("lane-z", "idle")
	os.WriteFile(result, []byte("port 8080 set\nRESULT: done\n"), 0o644)
	if row = l.onlyRow(); row["situation"] != "result" || joinedOf(row["owed"]) != "result" || row["result"] != "RESULT: done" {
		t.Error(row)
	}
}

func TestSendWaitsOnTheCurrentAssignmentPath(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-s", l.cwdArgs("claude"))
	older := l.base + "/older-result.md"
	os.WriteFile(older, []byte("RESULT: done\n"), 0o644)
	record := l.record("lane-s")
	record["result_file"] = older
	writeJSONFile(t, l.lanes()+"/lane-s/.meta/lane.json", record)
	result := l.resultFile("RESULT: BLOCKED which port?\n")
	l.nameResult("lane-s", result)
	if told := l.lane([]string{"wait", "lane-s", "--timeout-min", "0.05"}); !strings.Contains(told.stdout, result+" ends with 'RESULT: BLOCKED which port?'") {
		t.Fatal(told)
	}
	sent := l.lane([]string{"send", "lane-s", "use 8080", "--timeout-min", "0.02"})
	held := map[string]any{}
	json.Unmarshal([]byte(fileText(l.lanes()+"/lane-s/.meta/assignment.json")), &held)
	if sent.code != 0 || !strings.Contains(sent.stdout, "timed out") || !strings.Contains(sent.stdout, "re-arm with lane wait lane-s or report") ||
		strings.Contains(sent.stdout+sent.stderr, older) || held["result_path"] != result {
		t.Error(sent)
	}
}
