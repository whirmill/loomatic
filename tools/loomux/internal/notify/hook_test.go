package notify

// test_mux_notify.py, the hooks: each harness's root delivers and its lane sends nothing; the detached sender; an
// error logged once; the text bounded; where a root runs. The Python suite runs the installers' hook commands (a
// shell gate, then the notifier); here the notifier's entry is run as those commands run it (`hook HARNESS`, the
// payload on stdin, Codex's as the argument). The gate itself and agy's AGY_PASS answer are the installer's (PR B).

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// test_each_harness_root_delivers_and_each_lane_sends_nothing
func TestEachHarnessRootDeliversAndEachLaneSendsNothing(t *testing.T) {
	f := newFixture(t)
	f.switchOn()
	cwd := f.tmp
	runs := map[string]func(extra ...string) result{
		"claude": func(extra ...string) result {
			return f.hook("claude", obj{"hook_event_name": "PreToolUse", "tool_name": "AskUserQuestion",
				"tool_input": askArgs(), "cwd": cwd}, extra...)
		},
		"codex": func(extra ...string) result {
			return f.codexNotify(obj{"type": "agent-turn-complete", "cwd": cwd,
				"last-assistant-message": "Done with the build.\n\nDeploy to staging now?"}, extra...)
		},
		"agy": func(extra ...string) result {
			return f.hook("agy", obj{"toolCall": obj{"id": "1", "name": "ask_question", "args": obj{
				"Questions": []any{obj{"Question": "Deploy to staging now?", "Options": []any{
					obj{"Id": "a", "Text": "Yes"}, obj{"Id": "b", "Text": "No"}}}}}},
				"workspacePaths": []any{cwd}}, extra...)
		},
		"pi": func(extra ...string) result { return f.hook("pi", obj{"input": askArgs(), "cwd": cwd}, extra...) },
	}
	labels := map[string]string{"claude": "Claude Code", "codex": "Codex", "agy": "Antigravity", "pi": "Pi"}
	for _, harness := range []string{"claude", "codex", "agy", "pi"} {
		run := runs[harness]
		before := f.ntfy.count()
		if done := run("LOOMATIC_LANE=lane-" + harness); done.code != 0 || f.ntfy.count() != before {
			t.Errorf("a %s lane must send nothing: %+v", harness, done)
		}
		before = f.ntfy.count()
		done := run()
		if done.code != 0 || f.ntfy.count() != before+1 {
			t.Fatalf("a %s root must deliver: %+v", harness, done)
		}
		body := f.ntfy.last(t).body
		title, _ := body["title"].(string)
		text, _ := body["message"].(string)
		if body["topic"] != "loomatic-test" ||
			!strings.HasPrefix(title, fmt.Sprintf("%s root in %s asks", labels[harness], filepath.Base(f.tmp))) {
			t.Errorf("%s: %v", harness, body)
		}
		if !strings.Contains(text, "Deploy to staging now?") || strings.Contains(text, "SECRET-") {
			t.Errorf("%s message %q", harness, text)
		}
		if harness != "codex" && !strings.Contains(text, "1. Yes") {
			t.Errorf("%s options missing: %q", harness, text)
		}
		if done.stdout != "" {
			t.Errorf("%s hook printed %q", harness, done.stdout)
		}
	}
}

// test_what_is_not_a_question_is_not_sent
func TestWhatIsNotAQuestionIsNotSent(t *testing.T) {
	f := newFixture(t)
	f.switchOn()
	f.hook("claude", obj{"hook_event_name": "Notification", "notification_type": "idle_prompt",
		"message": "Claude is waiting for your input"})
	f.hook("claude", obj{"hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_input": obj{"command": "ls"}})
	f.codexNotify(obj{"type": "agent-turn-complete", "last-assistant-message": "All tests pass."})
	f.hook("agy", obj{"toolCall": obj{"name": "run_command", "args": obj{"CommandLine": "ls"}}})
	if count := f.ntfy.count(); count != 0 {
		t.Fatalf("%d requests for no question", count)
	}
	f.hook("claude", obj{"hook_event_name": "Notification", "notification_type": "permission_prompt",
		"message": "Claude needs your permission to use Bash", "cwd": f.tmp})
	if count := f.ntfy.count(); count != 1 {
		t.Fatalf("%d requests for a permission prompt", count)
	}
	if title, _ := f.ntfy.last(t).body["title"].(string); !strings.Contains(title, "needs your permission") {
		t.Fatalf("title %q", title)
	}
}

// test_off_hooks_send_nothing_and_agy_still_answers (agy's answer is the installer's command: PR B)
func TestOffHooksSendNothing(t *testing.T) {
	f := newFixture(t)
	payload := obj{"hook_event_name": "PreToolUse", "tool_name": "AskUserQuestion", "tool_input": askArgs()}
	f.hook("claude", payload) // no config at all
	f.switchOn()
	if code := f.mux([]string{"off"}).code; code != 0 {
		t.Fatalf("off: %d", code)
	}
	f.hook("claude", payload)
	f.codexNotify(obj{"type": "agent-turn-complete", "last-assistant-message": "Go?"})
	if done := f.hook("agy", obj{"toolCall": obj{"name": "ask_question", "args": obj{}}}); done.code != 0 ||
		done.stdout != "" {
		t.Fatalf("agy hook: %+v", done)
	}
	if count := f.ntfy.count(); count != 0 {
		t.Fatalf("%d requests while off", count)
	}
}

// test_the_hook_returns_before_the_server_answers
func TestTheHookReturnsBeforeTheServerAnswers(t *testing.T) {
	f := newFixture(t)
	f.switchOn()
	f.ntfy.set(200, 2*time.Second)
	started := time.Now()
	done := f.hook("claude", obj{"hook_event_name": "PreToolUse", "tool_name": "AskUserQuestion", "tool_input": askArgs(),
		"cwd": f.tmp}, "LOOMUX_NOTIFY_SYNC=")
	elapsed := time.Since(started)
	if done.code != 0 {
		t.Fatalf("hook: %+v", done)
	}
	if elapsed >= 1500*time.Millisecond {
		t.Fatalf("the hook waited %v: a detached sender posts", elapsed)
	}
	f.ntfy.wait(1, 10*time.Second)
	if count := f.ntfy.count(); count != 1 {
		t.Fatalf("the detached sender delivered %d requests", count)
	}
}

// test_a_failure_is_logged_once_and_cleared_by_a_success
func TestAFailureIsLoggedOnceAndClearedByASuccess(t *testing.T) {
	f := newFixture(t)
	f.switchOn()
	f.ntfy.set(500, 0)
	payload := obj{"hook_event_name": "PreToolUse", "tool_name": "AskUserQuestion", "tool_input": askArgs()}
	for range 3 {
		if done := f.hook("claude", payload); done != (result{0, "", ""}) {
			t.Fatalf("hook: %+v", done)
		}
	}
	log := f.read(filepath.Join(f.state, "loomux-notify/errors.log"))
	if lines := strings.Split(strings.TrimRight(log, "\n"), "\n"); len(lines) != 1 {
		t.Fatalf("errors.log %q", log)
	}
	if !strings.Contains(log, "127.0.0.1 answered HTTP 500") || strings.Contains(log, "loomatic-test") {
		t.Fatalf("errors.log %q", log)
	}
	if out := f.mux([]string{"status"}).stdout; !strings.Contains(out, "last error: 127.0.0.1 answered HTTP 500") {
		t.Fatalf("status %q", out)
	}
	f.ntfy.set(200, 0)
	f.hook("claude", payload)
	if exists(filepath.Join(f.state, "loomux-notify/last-error")) {
		t.Fatal("a success left last-error")
	}
}

// test_text_is_bounded_and_names_rex_and_project
func TestTextIsBoundedAndNamesRexAndProject(t *testing.T) {
	long, _ := jsonvalue.DecodeString(`{"questions": [{"question": "` + strings.Repeat("Q", 2000) + `?", "options": ["a", "b"]}]}`)
	if text := questionsText(long); len([]rune(text)) > maxBody {
		t.Fatalf("%d characters", len([]rune(text)))
	}
	// Beyond the Python case (each line is cut at maxLine, so one question never reaches maxBody): four questions of
	// six long options exceed it, and the body is cut to maxBody with an ellipsis.
	option := `"` + strings.Repeat("o", 250) + `"`
	many, _ := jsonvalue.DecodeString(`{"questions": [` + strings.Repeat(`{"question": "Q?", "options": [`+
		strings.Repeat(option+`, `, 5)+option+`]},`, 3) + `{"question": "last?"}]}`)
	if text := []rune(questionsText(many)); len(text) != maxBody || text[len(text)-1] != '…' {
		t.Fatalf("an over-long body: %d characters, ends %q", len(text), string(text[len(text)-1]))
	}
	m := compose("Claude Code", "example-repo", "Why?", "block:1", "question", &[2]string{"example-repo", "root"}, "")
	if m.title != "Claude Code root in example-repo asks" || !strings.HasPrefix(m.body, "Rex example-repo / root on ") {
		t.Fatalf("%+v", m)
	}
	waiting := compose("Codex", "example-repo", "", "block:1", "waiting", &[2]string{"", ""}, "")
	if waiting.title != "Codex root in example-repo is waiting for you" {
		t.Fatalf("%q", waiting.title)
	}
	if got := endsOnQuestion("Plan:\n\n- one\n\nShall I go on? **"); got != "Shall I go on? **" {
		t.Fatalf("%q", got)
	}
	if got := endsOnQuestion("Is it fine? Yes. Done."); got != "" {
		t.Fatalf("%q", got)
	}
}

// fakeMuxCLIs is a herdr that knows pane w1:p3 (label coord, workspace w1 labeled loomatic) and a rex that knows
// block:01 (label outer in session work); each logs its calls to $FAKE_LOG.
func (f *fixture) fakeMuxCLIs() {
	f.script("herdr", `#!/bin/sh
echo "herdr $*" >> "$FAKE_LOG"
case "$*" in
  "pane get w1:p3") echo '{"result": {"pane": {"pane_id": "w1:p3", "label": "coord", "workspace_id": "w1"}}}' ;;
  "workspace list") echo '{"result": {"workspaces": [{"workspace_id": "w1", "label": "loomatic"}]}}' ;;
  *) exit 1 ;;
esac
`)
	f.script("rex", `#!/bin/sh
echo "rex $*" >> "$FAKE_LOG"
case "$*" in
  *"block inspect block:01 --json") echo '{"session_id": "s1", "block": {"label": "outer"}}' ;;
  *"ls --json") echo '{"sessions": [{"session_id": "s1", "label": "work"}]}' ;;
  *) exit 1 ;;
esac
`)
}

// test_a_herdr_root_names_its_workspace_and_pane_even_inside_a_rex_terminal (#141)
func TestAHerdrRootNamesItsWorkspaceAndPaneEvenInsideARexTerminal(t *testing.T) {
	f := newFixture(t)
	f.fakeMuxCLIs()
	f.switchOn()
	log := filepath.Join(f.tmp, "calls.log")
	payload := obj{"hook_event_name": "PreToolUse", "tool_name": "AskUserQuestion", "tool_input": askArgs()}
	cases := []struct {
		extra []string
		place string
	}{
		{[]string{"HERDR_ENV=1", "HERDR_PANE_ID=w1:p3"}, "Herdr loomatic / coord on "},
		{[]string{"HERDR_ENV=1", "HERDR_PANE_ID=w1:p3", "REX_BLOCK=block:01"}, "Herdr loomatic / coord on "},
		{[]string{"HERDR_ENV=1", "HERDR_PANE_ID=w9:p9", "REX_BLOCK=block:01"}, "Herdr w9:p9 on "},
		{[]string{"REX_BLOCK=block:01"}, "Rex work / outer on "},
	}
	for count, c := range cases {
		done := f.hook("claude", payload, append([]string{"FAKE_LOG=" + log}, c.extra...)...)
		if done.code != 0 {
			t.Fatalf("%v: %+v", c.extra, done)
		}
		f.ntfy.wait(count+1, 10*time.Second)
		if body, _ := f.ntfy.last(t).body["message"].(string); !strings.HasPrefix(body, c.place) {
			t.Errorf("%v: message %q", c.extra, body)
		}
		calls, _ := os.ReadFile(log)
		herdr := strings.Contains(strings.Join(c.extra, " "), "HERDR_ENV")
		if strings.Contains(string(calls), "rex ") == herdr {
			t.Errorf("%v: calls %q", c.extra, calls)
		}
		os.WriteFile(log, nil, 0o644)
	}
	if exists(filepath.Join(f.state, "loomux-notify/sent")) {
		t.Fatal("a stamp for the retired Rex lane guard")
	}
}
