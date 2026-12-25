package lane

// #476, the review of #494, and #495: a lane on another machine is judged there by `status --json --all` with the
// caller's cursors its envelope carries (ShippedCaller), as a forwarded wait is: a checkpoint its delivered result told
// is never owed again here (the cursor's checkpoint baseline moved with the result), one recorded after it is.

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func TestARemoteLanesStatusOwesNoCheckpointItsDeliveredResultTold(t *testing.T) {
	f := newForward(t)
	f.start("fix-x", nil)
	result := f.nameResult("fix-x", f.base+"/result.md")
	if sent := f.lane([]string{"send", "fix-x", "go", "--no-wait"}); sent.code != 0 {
		t.Fatal(sent)
	}
	time.Sleep(1100 * time.Millisecond) // sleep mtime: a later mtime than the send's
	line, _ := json.Marshal(map[string]any{"time": time.Now().Format("2006-01-02T15:04:05-0700"), "pane": "p",
		"kind": "summary", "text": "halfway there"})
	appendLine(f.peer+"/fix-x/.meta/checkpoints", string(line))
	os.WriteFile(result, []byte("findings\nRESULT: done\n"), 0o644)
	if told := f.lane([]string{"wait", "fix-x", "--foreground", "--timeout-min", "0.3"}); !strings.Contains(told.stdout,
		"ends with 'RESULT: done'") || !strings.Contains(told.stdout, "Checkpoints since the send: halfway there.") {
		t.Fatal(told)
	}
	shown := f.lane([]string{"status", "--json"})
	var rows []map[string]any
	json.Unmarshal([]byte(shown.stdout), &rows)
	var row map[string]any
	for _, item := range rows {
		if item["lane"] == "fix-x" {
			row = item
		}
	}
	if shown.code != 0 || row == nil || row["situation"] == "checkpoint" || joinedOf(row["owed"]) != "" {
		t.Fatalf("%v: %v", row, shown)
	}
	if text := f.lane([]string{"status"}).stdout; strings.Contains(text, "not told yet") {
		t.Error(text)
	}
}

func TestAForwardedResultReadTellsNoCheckpointsItCannotKeepTold(t *testing.T) {
	f := newForward(t)
	f.start("fix-x", nil)
	result := f.nameResult("fix-x", f.base+"/result.md")
	if sent := f.lane([]string{"send", "fix-x", "go", "--no-wait"}); sent.code != 0 {
		t.Fatal(sent)
	}
	time.Sleep(1100 * time.Millisecond) // sleep mtime: a later mtime than the send's
	line, _ := json.Marshal(map[string]any{"time": time.Now().Format("2006-01-02T15:04:05-0700"), "pane": "p",
		"kind": "summary", "text": "halfway there"})
	appendLine(f.peer+"/fix-x/.meta/checkpoints", string(line))
	os.WriteFile(result, []byte("findings\nRESULT: done\n"), 0o644)
	if told := f.lane([]string{"wait", "fix-x", "--foreground", "--timeout-min", "0.3"}); !strings.Contains(told.stdout,
		"Checkpoints since the send: halfway there.") {
		t.Fatal(told)
	}
	for range 2 {
		if read := f.lane([]string{"result", "fix-x"}); read.code != 0 || !strings.Contains(read.stdout, "RESULT: done") ||
			strings.Contains(read.stdout, "Checkpoints since the send") {
			t.Fatal(read)
		}
	}
}

// #495: the forwarded status carries the caller's cursors (as a forwarded wait does), so a checkpoint recorded there
// after the delivered result is owed here, and the one the result told stays told.
func TestARemoteLanesStatusOwesACheckpointRecordedAfterItsDeliveredResult(t *testing.T) {
	f := newForward(t)
	f.start("fix-x", nil)
	result := f.nameResult("fix-x", f.base+"/result.md")
	if sent := f.lane([]string{"send", "fix-x", "go", "--no-wait"}); sent.code != 0 {
		t.Fatal(sent)
	}
	time.Sleep(1100 * time.Millisecond) // sleep mtime: a later mtime than the send's
	checkpoint := func(text string) {
		line, _ := json.Marshal(map[string]any{"time": time.Now().Format("2006-01-02T15:04:05-0700"), "pane": "p",
			"kind": "summary", "text": text})
		appendLine(f.peer+"/fix-x/.meta/checkpoints", string(line))
	}
	checkpoint("halfway there")
	os.WriteFile(result, []byte("findings\nRESULT: done\n"), 0o644)
	if told := f.lane([]string{"wait", "fix-x", "--foreground", "--timeout-min", "0.3"}); !strings.Contains(told.stdout,
		"ends with 'RESULT: done'") || !strings.Contains(told.stdout, "Checkpoints since the send: halfway there.") {
		t.Fatal(told)
	}
	checkpoint("one more finding")
	shown := f.lane([]string{"status", "--json"})
	var rows []map[string]any
	json.Unmarshal([]byte(shown.stdout), &rows)
	var row map[string]any
	for _, item := range rows {
		if item["lane"] == "fix-x" {
			row = item
		}
	}
	if shown.code != 0 || row == nil || row["situation"] != "checkpoint" || joinedOf(row["owed"]) != "checkpoint" {
		t.Fatalf("%v: %v", row, shown)
	}
	if text := f.lane([]string{"status"}).stdout; !strings.Contains(text, "  not told yet: checkpoint") {
		t.Error(text)
	}
	if told := f.lane([]string{"wait", "fix-x", "--foreground", "--timeout-min", "0.3"}); told.code != 4 ||
		!strings.Contains(told.stdout, "one more finding") || strings.Contains(told.stdout, "halfway there") {
		t.Fatal(told)
	}
}

// The review of #502: an advisor's status ships its coordinator's cursors, so a lane on another machine is owed there
// as its coordinator was told it: nothing for the checkpoint its delivered result told, a checkpoint recorded after.
func TestAnAdvisorsForwardedStatusJudgesARemoteLaneByItsCoordinatorsCursor(t *testing.T) {
	f := newForward(t)
	f.start("fix-x", nil)
	result := f.nameResult("fix-x", f.base+"/result.md")
	if sent := f.lane([]string{"send", "fix-x", "go", "--no-wait"}); sent.code != 0 {
		t.Fatal(sent)
	}
	time.Sleep(1100 * time.Millisecond) // sleep mtime: a later mtime than the send's
	checkpoint := func(text string) {
		line, _ := json.Marshal(map[string]any{"time": time.Now().Format("2006-01-02T15:04:05-0700"), "pane": "p",
			"kind": "summary", "text": text})
		appendLine(f.peer+"/fix-x/.meta/checkpoints", string(line))
	}
	checkpoint("halfway there")
	os.WriteFile(result, []byte("findings\nRESULT: done\n"), 0o644)
	if told := f.lane([]string{"wait", "fix-x", "--foreground", "--timeout-min", "0.3"}); !strings.Contains(told.stdout,
		"Checkpoints since the send: halfway there.") {
		t.Fatal(told)
	}
	inPane := localAdvisor(f)
	owed := func() map[string]any {
		shown := f.lane([]string{"status", "--json"}, inPane...)
		var rows []map[string]any
		json.Unmarshal([]byte(shown.stdout), &rows)
		for _, item := range rows {
			if item["lane"] == "fix-x" {
				return item
			}
		}
		t.Fatal(shown)
		return nil
	}
	if row := owed(); row["situation"] == "checkpoint" || joinedOf(row["owed"]) != "" {
		t.Fatalf("the folded checkpoint: %v", row)
	}
	checkpoint("one more finding")
	if row := owed(); row["situation"] != "checkpoint" || joinedOf(row["owed"]) != "checkpoint" {
		t.Fatalf("the later checkpoint: %v", row)
	}
}
