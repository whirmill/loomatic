package notify

// #490: an owner-facing coordinator lane (`lane start --role coordinator --owner-facing`, its start record's
// reports_to = "user") asks the owner in its own pane, so the notifier serves it as a root; every other lane, and one
// whose record cannot be read, stays silent and refused.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const ownerFacingRecord = `{"pane_id": "block:own-a", "backend": "rex", "role": "coordinator", ` +
	`"role_class": "coordinator", "reports_to": "user"}`

// laneRecord writes name's start record on this machine and returns its path.
func (f *fixture) laneRecord(name, text string) string {
	f.t.Helper()
	path := filepath.Join(f.state, "lane", name, ".meta/lane.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		f.t.Fatal(err)
	}
	return path
}

func (f *fixture) claudeQuestion(extra ...string) result {
	return f.hook("claude", obj{"hook_event_name": "PreToolUse", "tool_name": "AskUserQuestion",
		"tool_input": askArgs(), "cwd": f.tmp}, extra...)
}

func TestAnOwnerFacingLaneForwardsItsQuestionsAsARootDoes(t *testing.T) {
	f := newFixture(t)
	f.switchOn()
	f.laneRecord("own-a", ownerFacingRecord)
	runs := map[string]func(extra ...string) result{
		"claude question": f.claudeQuestion,
		"claude permission": func(extra ...string) result {
			return f.hook("claude", obj{"hook_event_name": "Notification", "notification_type": "permission_prompt",
				"message": "Claude needs your permission to use Bash", "cwd": f.tmp}, extra...)
		},
		"codex": func(extra ...string) result {
			return f.codexNotify(obj{"type": "agent-turn-complete", "cwd": f.tmp,
				"last-assistant-message": "Deploy to staging now?"}, extra...)
		},
		"agy": func(extra ...string) result {
			return f.hook("agy", obj{"toolCall": obj{"name": "ask_question", "args": obj{"Questions": []any{
				obj{"Question": "Deploy to staging now?"}}}}, "workspacePaths": []any{f.tmp}}, extra...)
		},
		"pi": func(extra ...string) result {
			return f.hook("pi", obj{"input": askArgs(), "cwd": f.tmp}, extra...)
		},
	}
	for label, run := range runs {
		before := f.ntfy.count()
		if done := run(); done.code != 0 || f.ntfy.count() != before+1 {
			t.Fatalf("%s: a root must deliver: %+v", label, done)
		}
		root := f.ntfy.last(t)
		if done := run("LOOMATIC_LANE=own-a", "LOOMATIC_LANE_REPORTS_TO=user"); done != (result{}) ||
			f.ntfy.count() != before+2 {
			t.Errorf("%s: an owner-facing lane must deliver: %+v", label, done)
			continue
		}
		if sent := f.ntfy.last(t); sent.body["topic"] != root.body["topic"] || sent.body["title"] != root.body["title"] ||
			sent.body["message"] != root.body["message"] {
			t.Errorf("%s: %v, not the root's %v", label, sent.body, root.body)
		}
	}
	// found by its pane too, as every lane is, without a lane variable
	before := f.ntfy.count()
	if done := f.claudeQuestion("REX_BLOCK=block:own-a"); done.code != 0 || f.ntfy.count() != before+1 {
		t.Errorf("by its pane: %+v", done)
	}
	if done := f.mux([]string{"test"}, "LOOMATIC_LANE=own-a"); done.code != 0 || f.ntfy.count() != before+2 {
		t.Errorf("notify test in an owner-facing lane: %+v", done)
	}
}

// The record decides, whatever the environment says (LOOMATIC_LANE_REPORTS_TO only opens the harness hooks' gates).
func TestEveryOtherLaneStaysSilentAndRefused(t *testing.T) {
	f := newFixture(t)
	f.switchOn()
	config := f.read(f.configFile())
	f.laneRecord("own-a", ownerFacingRecord)
	f.laneRecord("plain", `{"pane_id": "block:plain", "backend": "rex", "role": "coordinator", "role_class": "coordinator"}`)
	f.laneRecord("pane-a", strings.Replace(ownerFacingRecord, `"user"`, `"block:01"`, 1))
	f.laneRecord("listed", strings.Replace(ownerFacingRecord, `"user"`, `["user"]`, 1))
	f.laneRecord("remote", strings.Replace(ownerFacingRecord, `"backend"`, `"machine": "box2", "backend"`, 1))
	f.laneRecord("broken", ownerFacingRecord[:len(ownerFacingRecord)-1])
	f.laneRecord("array", `["user"]`)
	unreadable := f.laneRecord("unreadable", "")
	if err := os.Remove(unreadable); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(unreadable, 0o755); err != nil { // a read error for any user, root included
		t.Fatal(err)
	}
	// flat files of the previous layout, which no lane name reads
	for _, name := range []string{".lane", "Own-A.lane"} {
		if err := os.WriteFile(filepath.Join(f.state, "lane", name), []byte(ownerFacingRecord), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for label, extra := range map[string][]string{
		"no reports_to":          {"LOOMATIC_LANE=plain"},
		"by its pane":            {"REX_BLOCK=block:plain"},
		"another reports_to":     {"LOOMATIC_LANE=pane-a"},
		"reports_to not text":    {"LOOMATIC_LANE=listed"},
		"another machine's lane": {"LOOMATIC_LANE=remote"},
		"truncated record":       {"LOOMATIC_LANE=broken"},
		"record not an object":   {"LOOMATIC_LANE=array"},
		"unreadable record":      {"LOOMATIC_LANE=unreadable"},
		"no record":              {"LOOMATIC_LANE=gone"},
		"a path as a name":       {"LOOMATIC_LANE=../lane/own-a"},
		"not a lane name":        {"LOOMATIC_LANE=Own-A"},
		"an unnamed lane":        {"LOOMATIC_LANE_REPORTS_TO=user"},
	} {
		if label != "an unnamed lane" {
			extra = append(extra, "LOOMATIC_LANE_REPORTS_TO=user")
		}
		if done := f.claudeQuestion(extra...); done != (result{}) || f.ntfy.count() != 0 {
			t.Fatalf("%s: the hook must stay silent: %+v, %d requests", label, done, f.ntfy.count())
		}
		for _, action := range onArgs(f, "hijack") {
			if done := f.mux(action, extra...); done.code != 1 || !strings.Contains(done.stderr, "refused inside a lane") {
				t.Errorf("%s, %s: %+v", label, action[0], done)
			}
		}
	}
	if f.ntfy.count() != 0 || f.read(f.configFile()) != config {
		t.Fatal("a lane sent or changed the config")
	}
}
