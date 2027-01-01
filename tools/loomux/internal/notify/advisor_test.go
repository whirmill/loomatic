package notify

// #545: an advisor lane (`lane start --role advisor`, its start record's role_class = "advise") talks to the owner in
// its own pane, so its questions and permission prompts reach ntfy as a root's do; it still answers to its coordinator
// (no reports_to) and must not switch the notifier, so `loomux notify on`, `off` and `test` stay refused there.

import (
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/loomux/internal/bgguard"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

const advisorRecord = `{"pane_id": "block:adv-a", "backend": "rex", "role": "advisor", "role_class": "advise"}`

func TestAnAdvisorLaneForwardsItsQuestionsAndPermissionPrompts(t *testing.T) {
	f := newFixture(t)
	f.switchOn()
	config := f.read(f.configFile())
	f.laneRecord("adv-a", advisorRecord)
	// a record from before role classes: its role's built-in class
	f.laneRecord("adv-b", `{"pane_id": "block:adv-b", "backend": "rex", "role": "advisor"}`)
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
		for i, lane := range []string{"adv-a", "adv-b"} {
			if done := run("LOOMATIC_LANE="+lane, "LOOMATIC_LANE_NOTIFY=owner"); done != (result{}) ||
				f.ntfy.count() != before+2+i {
				t.Errorf("%s, %s: an advisor lane must deliver: %+v", label, lane, done)
				continue
			}
			if sent := f.ntfy.last(t); sent.body["topic"] != root.body["topic"] ||
				sent.body["title"] != root.body["title"] || sent.body["message"] != root.body["message"] {
				t.Errorf("%s, %s: %v, not the root's %v", label, lane, sent.body, root.body)
			}
		}
	}
	// found by its pane too, as every lane is, without a lane variable
	before := f.ntfy.count()
	if done := f.claudeQuestion("REX_BLOCK=block:adv-a"); done.code != 0 || f.ntfy.count() != before+1 {
		t.Errorf("by its pane: %+v", done)
	}
	// an advisor changes nothing: the notifier's switches stay the roots' (and an owner-facing lane's)
	for _, extra := range [][]string{{"LOOMATIC_LANE=adv-a", "LOOMATIC_LANE_NOTIFY=owner"}, {"REX_BLOCK=block:adv-a"}} {
		for _, action := range onArgs(f, "hijack") {
			if done := f.mux(action, extra...); done.code != 1 || !strings.Contains(done.stderr, "refused inside a lane") {
				t.Errorf("%v, %s: %+v", extra, action[0], done)
			}
		}
	}
	if f.ntfy.count() != before+1 || f.read(f.configFile()) != config {
		t.Fatal("an advisor lane sent a test or changed the config")
	}
}

// The record decides: LOOMATIC_LANE_NOTIFY only opens the harness hooks' gates.
func TestOnlyThisMachinesAdvisorRecordOpensTheHook(t *testing.T) {
	f := newFixture(t)
	f.switchOn()
	f.laneRecord("writer", `{"pane_id": "block:writer", "backend": "rex", "role": "engineer", "role_class": "write"}`)
	f.laneRecord("review", `{"pane_id": "block:review", "backend": "rex", "role": "review", "role_class": "review"}`)
	f.laneRecord("sub-a", `{"pane_id": "block:sub-a", "backend": "rex", "role": "coordinator", "role_class": "coordinate"}`)
	f.laneRecord("remote", strings.Replace(advisorRecord, `"backend"`, `"machine": "box2", "backend"`, 1))
	f.laneRecord("broken", advisorRecord[:len(advisorRecord)-1])
	// read strictly (#649): a class the advisor role may not take is none, never its role's
	f.laneRecord("misclassed", `{"pane_id": "block:mis", "backend": "rex", "role": "advisor", "role_class": "bogus"}`)
	for label, lane := range map[string]string{
		"an advisor of an invalid class": "misclassed",
		"a writer":                       "writer",
		"a reviewer":                     "review",
		"a coordinator not owner-facing": "sub-a",
		"another machine's advisor":      "remote",
		"truncated record":               "broken",
		"no record":                      "gone",
	} {
		if done := f.claudeQuestion("LOOMATIC_LANE="+lane, "LOOMATIC_LANE_NOTIFY=owner"); done != (result{}) ||
			f.ntfy.count() != 0 {
			t.Fatalf("%s: the hook must stay silent: %+v, %d requests", label, done, f.ntfy.count())
		}
	}
	// The marker alone, without a lane's name or a record naming the caller's pane, is still a lane (a lane marker):
	// silent and refused, never a root.
	config := f.read(f.configFile())
	if !bgguard.InLane(shared.Env{"LOOMATIC_LANE_NOTIFY": "owner"}) {
		t.Error("the marker alone is no lane to the lane guard")
	}
	if done := f.claudeQuestion("LOOMATIC_LANE_NOTIFY=owner"); done != (result{}) || f.ntfy.count() != 0 {
		t.Fatalf("an unnamed lane: the hook must stay silent: %+v, %d requests", done, f.ntfy.count())
	}
	for _, action := range onArgs(f, "hijack") {
		if done := f.mux(action, "LOOMATIC_LANE_NOTIFY=owner"); done.code != 1 ||
			!strings.Contains(done.stderr, "refused inside a lane") {
			t.Errorf("an unnamed lane, %s: %+v", action[0], done)
		}
	}
	if f.ntfy.count() != 0 || f.read(f.configFile()) != config {
		t.Fatal("an unnamed lane sent or changed the config")
	}
}
