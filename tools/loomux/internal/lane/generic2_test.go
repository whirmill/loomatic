package lane

// tools/mux/tests/lane/test_lane_generic.py, part 2: send's assignment record (stage 13 B3, #234).

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
)

func (e *engine) editor(label string) string {
	return e.fake.AddPane(label, "", func(pane *fakes.Pane) { pane.Agent = strPtr("idle") })
}

func (e *engine) idle(pane string) { e.setAgent(pane, "idle") }

func firstParts(prompts []string) string {
	var out []string
	for _, prompt := range prompts {
		out = append(out, strings.SplitN(prompt, "\n\n", 2)[0])
	}
	return strings.Join(out, "|")
}

func cursorsIn(directory string) []string {
	found, _ := filepath.Glob(directory + "/cursor-*")
	return found
}

func TestGenericPlainSendToABarePaneRecordsItsAssignment(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		pane := e.editor("editor")
		before := float64(time.Now().UnixNano()) / 1e9
		if code, out, errs := e.run("send", pane, "hello", "--no-wait"); code != 0 || strings.Join(e.paneView(pane).Prompts, "|") != "hello" {
			t.Fatal(out, errs)
		}
		record, directory := e.assignment(pane, "")
		after := float64(time.Now().UnixNano()) / 1e9
		if record == nil || filepath.Dir(directory) != e.base+"/state/lane/.pane" || record.Value("target") != pane ||
			record.Value("provider") != e.name || record.Value("server") != "fake:server-1" || record.Value("pane") != pane ||
			record.Value("instance") != fmt.Sprintf("fake-%d", e.paneView(pane).Instance) || record.Value("send_id") == "" ||
			record.Value("result_path") != nil || floatOf(record.Value("sent")) < before || floatOf(record.Value("sent")) > after ||
			record.Value("submitted") != "working" || e.startRecord(pane) != nil {
			t.Fatalf("%v", record)
		}
		e.idle(pane)
		if code, _, _ := e.run("send", pane, "hello again", "--no-wait"); code != 0 {
			t.Fatal(code)
		}
		again, _ := e.assignment(pane, "")
		if again == nil || again.Value("send_id") != record.Value("send_id") || floatOf(again.Value("sent")) < floatOf(record.Value("sent")) {
			t.Errorf("%v", again)
		}
	})
}

func TestGenericASendWithAFreshResultFileRotates(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		pane := e.bare("bare-a", "idle")
		if code, _, errs := e.run("send", "bare-a", "task 1", "--no-wait", "--new-result"); code != 0 {
			t.Fatal(errs)
		}
		first, directory := e.assignment(pane, "")
		if first == nil || filepath.Dir(first.Value("result_path").(string)) != e.base+"/state/lane/bare-a" {
			t.Fatalf("%v", first)
		}
		where := e.where(pane)
		UpdateAssignment(directory, where, func(record *jsonvalue.Object) {
			record.Set("announced", "a1")
			record.Set("delivered", "d1")
			record.Set("failure", jsonvalue.NewObject("q", 1))
		}, "")
		WriteCursor(directory, "block:01", first.Value("send_id"), jsonvalue.NewObject("checkpoint", 2))
		if code, out, errs := e.run("send", "bare-a", "task 2", "--no-wait", "--new-result"); code != 0 {
			t.Fatal(out, errs)
		}
		second, _ := e.assignment(pane, "")
		if second == nil || second.Value("send_id") == first.Value("send_id") || second.Value("result_path") == first.Value("result_path") ||
			second.Value("announced") != nil || second.Value("delivered") != nil || second.Value("failure") != nil ||
			len(cursorsIn(directory)) != 0 {
			t.Fatalf("%v", second)
		}
		lanePane := e.lane("lane-a", "idle")
		if code, _, errs := e.run("send", "lane-a", "task 1", "--no-wait"); code != 0 {
			t.Fatal(errs)
		}
		laneFirst, laneDir := e.assignment(lanePane, "lane-a")
		if laneFirst == nil || laneDir != e.base+"/state/lane/lane-a/.meta" {
			t.Fatalf("%v %s", laneFirst, laneDir)
		}
		e.idle(lanePane)
		if code, out, errs := e.run("send", "lane-a", "task 2", "--no-wait", "--new-result"); code != 0 {
			t.Fatal(out, errs)
		}
		laneSecond, _ := e.assignment(lanePane, "lane-a")
		path, _ := laneSecond.Value("result_path").(string)
		if laneSecond.Value("send_id") == laneFirst.Value("send_id") || filepath.Dir(path) != e.base+"/state/lane/lane-a" ||
			!strings.HasPrefix(filepath.Base(path), "result-") {
			t.Errorf("%v", laneSecond)
		}
	})
}

func (e *engine) briefed(lane, result string) string {
	brief := e.base + "/brief.md"
	os.WriteFile(brief, []byte("# Assignment\n"), 0o644)
	e.updateStart(lane, func(data *jsonvalue.Object) { data.Set("brief", brief); data.Set("brief_result", result) })
	return brief
}

func TestGenericBriefIsConsumedOnce(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		pane := e.lane("lane-a", "idle")
		result := e.base + "/state/lane/lane-a/result-brief.md"
		e.briefed("lane-a", result)
		if code, out, errs := e.run("send", "lane-a", "--brief", "--no-wait"); code != 0 {
			t.Fatal(out, errs)
		}
		first, _ := e.assignment(pane, "lane-a")
		if first == nil || first.Value("result_path") != result || len(e.paneView(pane).Prompts) != 1 {
			t.Fatalf("%v", first)
		}
		e.idle(pane)
		code, out, errs := e.run("send", "lane-a", "--brief", "--no-wait")
		again, _ := e.assignment(pane, "lane-a")
		if code != 2 || !strings.Contains(errs, fmt.Sprintf("--brief: the brief was sent already (send %s, result %s)",
			first.Value("send_id"), result)) || len(e.paneView(pane).Prompts) != 1 || jsonvalue.Dump(again) != jsonvalue.Dump(first) {
			t.Errorf("%d %s %s", code, out, errs)
		}
	})
}

func TestGenericABriefWhoseResultFileIsThereIsRefusedBeforeAnyRecord(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		pane := e.lane("lane-a", "idle")
		result := e.base + "/state/lane/lane-a/result-brief.md"
		os.WriteFile(result, []byte("old\nRESULT: done\n"), 0o644)
		e.briefed("lane-a", result)
		if record, _ := e.assignment(pane, "lane-a"); record != nil {
			t.Fatal(record)
		}
		code, out, errs := e.run("send", "lane-a", "--brief", "--no-wait")
		record, _ := e.assignment(pane, "lane-a")
		if code != 2 || !strings.Contains(errs, result+" is already used") || len(e.paneView(pane).Prompts) != 0 || record != nil {
			t.Errorf("%d %s %s", code, out, errs)
		}
	})
}

func TestGenericAnAlreadyUsedResultPathIsRefused(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		pane := e.lane("lane-a", "idle")
		e.run("send", "lane-a", "task 1", "--no-wait", "--new-result")
		first, _ := e.assignment(pane, "lane-a")
		used := first.Value("result_path").(string)
		os.WriteFile(used, []byte("old\nRESULT: done\n"), 0o644)
		e.idle(pane)
		e.run("send", "lane-a", "task 2", "--no-wait", "--new-result")
		current, _ := e.assignment(pane, "lane-a")
		if current == nil || current.Value("result_path") == used {
			t.Fatal(current)
		}
		e.briefed("lane-a", used)
		e.idle(pane)
		code, out, errs := e.run("send", "lane-a", "--brief", "--no-wait")
		kept, _ := e.assignment(pane, "lane-a")
		if code != 2 || !strings.Contains(errs, used+" is already used") || !strings.Contains(errs, "send --new-result") ||
			firstParts(e.paneView(pane).Prompts) != "task 1|task 2" || jsonvalue.Dump(kept) != jsonvalue.Dump(current) {
			t.Errorf("%d %s %s", code, out, errs)
		}
	})
}

func TestGenericAnAddendumKeepsTheAssignment(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		pane := e.bare("bare-a", "idle")
		e.run("send", "bare-a", "task", "--no-wait", "--new-result")
		first, directory := e.assignment(pane, "")
		path := first.Value("result_path").(string)
		UpdateAssignment(directory, e.where(pane), func(record *jsonvalue.Object) {
			record.Set("announced", "a1")
			record.Set("delivered", "d1")
		}, "")
		WriteCursor(directory, "block:01", first.Value("send_id"), jsonvalue.NewObject("checkpoint", 3))
		os.WriteFile(path, []byte("partial\n"), 0o644)
		for range 2 {
			e.idle(pane)
			if code, out, errs := e.run("send", "bare-a", "also this", "--no-wait"); code != 0 {
				t.Fatal(out, errs)
			}
			kept, _ := e.assignment(pane, "")
			cursor, _ := ReadCursor(directory, "block:01", first.Value("send_id"))
			if kept.Value("send_id") != first.Value("send_id") || kept.Value("result_path") != path || kept.Value("announced") != "a1" ||
				kept.Value("delivered") != "d1" || floatOf(kept.Value("sent")) < floatOf(first.Value("sent")) ||
				floatOf(cursor.Value("checkpoint")) != 3 {
				t.Fatalf("%v %v", kept, cursor)
			}
		}
		if prompts := e.paneView(pane).Prompts; strings.Join(prompts[1:], "|") != "also this|also this" {
			t.Errorf("%q", prompts)
		}
	})
}

func TestGenericAnUnsentPromptKeepsThePriorAssignment(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		pane := e.bare("bare-a", "idle")
		e.run("send", "bare-a", "task 1", "--no-wait", "--new-result")
		first, directory := e.assignment(pane, "")
		WriteCursor(directory, "block:01", first.Value("send_id"), jsonvalue.NewObject("checkpoint", 1))
		e.setPane(pane, func(p *fakes.Pane) { p.Agent, p.Note = strPtr("blocked"), strPtr("trust this folder?") })
		var seen []*jsonvalue.Object
		e.fake.onSubmit = func(lane, text string) (*string, string, string) {
			if record, _ := e.assignment(pane, ""); record != nil {
				seen = append(seen, record)
			}
			return e.fake.submit(lane, text)
		}
		code, out, errs := e.run("send", "bare-a", "task 2", "--no-wait", "--new-result")
		if code != 1 || !strings.Contains(errs, "nothing was sent") || len(seen) != 1 ||
			seen[0].Value("send_id") == first.Value("send_id") || seen[0].Value("result_path") == nil ||
			seen[0].Value("result_path") == first.Value("result_path") {
			t.Fatalf("%d %s %s %v", code, out, errs, seen)
		}
		kept, _ := e.assignment(pane, "")
		for _, key := range []string{"send_id", "result_path", "sent", "submitted"} {
			if !jsonvalue.Eq(kept.Value(key), first.Value(key)) {
				t.Errorf("%s: %v != %v", key, kept.Value(key), first.Value(key))
			}
		}
		if cursor, _ := ReadCursor(directory, "block:01", first.Value("send_id")); floatOf(cursor.Value("checkpoint")) != 1 {
			t.Error(cursor)
		}
	})
}

func TestGenericAnUnconfirmedSubmissionIsReportedAndNeverRetried(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		pane := e.editor("editor")
		e.fake.onSubmit = func(lane, text string) (*string, string, string) {
			e.fake.submit(lane, text)
			return nil, " The submission showed no activity (timeout); it may still have been delivered.", "unconfirmed"
		}
		code, out, errs := e.run("send", pane, "task", "--no-wait")
		record, _ := e.assignment(pane, "")
		if code != 0 || !strings.Contains(out, "it may still have been delivered") || strings.Join(e.calls("submit"), "|") !=
			"submit "+pane || record == nil || record.Value("send_id") == "" || record.Value("submitted") != "unconfirmed" {
			t.Errorf("%d %s %s", code, out, errs)
		}
	})
}

func TestGenericASubmissionFailingOnceInputMayHaveEnteredKeepsTheNewAssignment(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		pane := e.bare("bare-a", "idle")
		e.run("send", "bare-a", "task 1", "--no-wait", "--new-result")
		first, directory := e.assignment(pane, "")
		WriteCursor(directory, "block:01", first.Value("send_id"), jsonvalue.NewObject("checkpoint", 1))
		e.idle(pane)
		e.fake.onSubmit = func(lane, text string) (*string, string, string) {
			e.fake.submit(lane, text)
			return strPtr("lane: the prompt failed (unresponsive) once its text was going in; it may still have been delivered"),
				"", "unconfirmed"
		}
		code, out, errs := e.run("send", "bare-a", "task 2", "--no-wait", "--new-result")
		record, _ := e.assignment(pane, "")
		cursor, _ := ReadCursor(directory, "block:01", first.Value("send_id"))
		if code != 1 || !strings.Contains(errs, "it may still have been delivered") || record.Value("submitted") != "unconfirmed" ||
			record.Value("result_path") == nil || record.Value("result_path") == first.Value("result_path") ||
			record.Value("send_id") == first.Value("send_id") || cursor.Len() != 0 ||
			firstParts(e.paneView(pane).Prompts) != "task 1|task 2" {
			t.Errorf("%d %s %s %v", code, out, errs, record)
		}
	})
}

var _ = errors.New
