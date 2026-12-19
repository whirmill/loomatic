package lane

// tools/mux/tests/lane/test_lane_coordination.py: result, put, brief, send --no-wait/--new-result/--brief, the help.

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/loomux/internal/pyjson"
)

func (l *lifecycle) started(name string, extra ...string) string {
	l.t.Helper()
	if done := l.start(name, l.cwdArgs("claude", extra...)); done.code != 0 {
		l.t.Fatal(done)
	}
	return l.pane(name)["pane_id"].(string)
}

func (l *lifecycle) assigned(lane string) *pyjson.Object {
	return pyjson.ReadObject(l.lanes() + "/" + lane + "/.meta/assignment.json")
}

// newTask is `send <lane> <text> --no-wait --new-result`: the result file the assignment names now.
func (l *lifecycle) newTask(lane, text string) string {
	l.t.Helper()
	if done := l.lane([]string{"send", lane, text, "--no-wait", "--new-result"}); done.code != 0 {
		l.t.Fatal(done)
	}
	return l.assigned(lane).Value("result_path").(string)
}

func (l *lifecycle) brief(lane, task string, extra []string, env ...string) laneRun {
	if task == "" {
		task = "## Objective\n\nFix {x}.\n\n### Acceptance\n\nTests pass.\n"
	}
	file := l.base + "/task.md"
	os.WriteFile(file, []byte(task), 0o644)
	return l.lane(append([]string{"brief", lane, "--task", file}, extra...), env...)
}

func TestSendNoWaitSubmitsAndArmsNothing(t *testing.T) {
	l := newLifecycle(t)
	l.started("lane-n")
	done := l.lane([]string{"send", "lane-n", "go", "--no-wait"})
	if done.code != 0 || !strings.Contains(done.stdout, "Herdr lane lane-n: sent (--no-wait). No wait is armed: lane wait lane-n, or lane watch.") ||
		len(l.callsOf("agent prompt lane-n go")) != 1 || len(l.callsOf("agent wait")) != 0 || exists(l.lanes()+"/lane-n/.meta/pid") {
		t.Fatal(done)
	}
	if both := l.lane([]string{"send", "lane-n", "go", "--no-wait", "--foreground"}); both.code != 2 {
		t.Error(both)
	}
}

func TestSendNewResultAllocatesNamesAndRecordsTheFile(t *testing.T) {
	l := newLifecycle(t)
	l.started("lane-r")
	if done := l.lane([]string{"send", "lane-r", "do task 2", "--no-wait", "--new-result"}); done.code != 0 {
		t.Fatal(done)
	}
	path := l.assigned("lane-r").Value("result_path").(string)
	if filepath.Dir(path) != l.lanes()+"/lane-r" || !isDir(filepath.Dir(path)) || !regexp.MustCompile(`^result-\d{8}-\d{6}-\d+\.md$`).MatchString(filepath.Base(path)) ||
		!strings.Contains(l.lane([]string{"result", "lane-r"}).stdout, "missing (not written yet)") ||
		!strings.Contains(fileText(l.calls), "Write your whole result to "+path+", in English; its last line is `RESULT: done`") {
		t.Error(path)
	}
}

func TestResultShowsTheFileFromTheLanesMachineWithItsState(t *testing.T) {
	l := newLifecycle(t)
	l.started("lane-f")
	if missing := l.lane([]string{"result", "lane-f"}); missing.code != 1 || !strings.Contains(missing.stderr, "no recorded result file") {
		t.Fatal(missing)
	}
	file := l.newTask("lane-f", "go")
	if !strings.Contains(l.lane([]string{"result", "lane-f"}).stdout, "missing (not written yet)") {
		t.Fatal("missing")
	}
	os.WriteFile(file, []byte("working on it\n"), 0o644)
	if !strings.Contains(l.lane([]string{"result", "lane-f"}).stdout, "in progress: no final RESULT: line yet") {
		t.Fatal("in progress")
	}
	os.WriteFile(file, []byte("line 1\nline 2\nchanged a.py\nRESULT: done\n"), 0o644)
	done := l.lane([]string{"result", "lane-f", "--lines", "2"})
	if !strings.Contains(done.stdout, "complete: ends with 'RESULT: done'") || !strings.Contains(done.stdout,
		"[... 2 earlier lines; --lines N shows more]\nchanged a.py\nRESULT: done") || l.assigned("lane-f").Value("delivered") != digestOf(t, file) {
		t.Fatal(done)
	}
	if next := l.newTask("lane-f", "task 2"); next == file || !strings.Contains(l.lane([]string{"result", "lane-f"}).stdout, "missing (not written yet)") {
		t.Error(next)
	}
}

func TestBriefWrapsTheTaskInTheLanesFieldsAndStandingRules(t *testing.T) {
	l := newLifecycle(t)
	l.started("lane-b")
	done := l.brief("lane-b", "", []string{"--writes", "src/", "--writes", "the demo database", "--branch", "fix/x", "--skill", "implementation",
		"--check", "make test", "--service", "solver: one at a time"})
	record := l.record("lane-b")
	path := record["brief"].(string)
	if _, has := record["result_file"]; done.code != 0 || filepath.Dir(path) != l.lanes()+"/lane-b" || has ||
		!strings.Contains(done.stdout, "brief: "+path+"\nresult: "+record["brief_result"].(string)+"\nprompt: You are a delegated root") {
		t.Fatal(done)
	}
	text := fileText(path)
	for _, expected := range []string{"- Coordinator: pane w1:p1", "- Working directory: " + l.realCwd(), "- Branch: fix/x", "- Ownership: writer",
		"- You may write: src/; the demo database", "- Forge and Git authority: commit locally only; no push, issue, PR or merge",
		"- Load these skills: implementation", "- Checks to run: make test", "solver: one at a time", "Fix {x}."} {
		if !strings.Contains(text, expected) {
			t.Error(expected)
		}
	}
	rules := strings.Join(strings.Fields(text), " ")
	for _, marker := range []string{"Write only what is listed above, your result file and checkpoints", "Paid runs, model or provider changes",
		"as `lane-heavy <command>`", "never through your own user-question tool", "`lane checkpoint", "if you cannot go on without an answer",
		"whole result to " + record["brief_result"].(string), "what you rejected and why", "`RESULT: done` or `RESULT: BLOCKED <reason>`",
		"only in your last message is not delivered"} {
		if !strings.Contains(rules, marker) {
			t.Error(marker)
		}
	}
	for _, rule := range []string{"is in English", "Never revert", "No `SELECT *`", "do not delegate"} {
		if strings.Contains(rules, rule) {
			t.Error(rule)
		}
	}
}

func TestBriefRefusesAnIncompleteAssignment(t *testing.T) {
	l := newLifecycle(t)
	l.started("lane-i")
	if !strings.Contains(l.brief("lane-i", "# Objective\nx\n", []string{"--read-only"}).stderr, "no section headed Acceptance") ||
		!strings.Contains(l.brief("lane-i", "", []string{"--writes", "src/"}).stderr, "pass --branch") || l.brief("lane-i", "", nil).code != 2 ||
		l.brief("lane-i", "", []string{"--read-only", "--result", "rel.md"}).code != 2 ||
		!strings.Contains(l.brief("nolane", "", []string{"--read-only"}).stderr, "no start record") {
		t.Fatal("refusals")
	}
	if inside := l.brief("lane-i", "", []string{"--read-only"}, "LOOMATIC_LANE=lane-r"); inside.code != 0 {
		t.Fatal(inside)
	}
	if reader := l.brief("lane-i", "", []string{"--read-only"}); reader.code != 0 {
		t.Fatal(reader)
	}
	text := fileText(l.record("lane-i")["brief"].(string))
	if !strings.Contains(text, "- Ownership: read-only: change nothing but your result file and checkpoints") ||
		!strings.Contains(text, "- Forge and Git authority: none: no commit") {
		t.Error(text)
	}
}

func TestSendBriefSubmitsTheKickoffAndWaitsOnItsResultFile(t *testing.T) {
	l := newLifecycle(t)
	l.started("lane-k")
	if !strings.Contains(l.lane([]string{"send", "lane-k", "--brief", "--no-wait"}).stderr, "no brief for lane-k") {
		t.Fatal("no brief")
	}
	l.brief("lane-k", "", []string{"--read-only", "--result", l.base + "/r.md"})
	if sent := l.lane([]string{"send", "lane-k", "--brief", "--no-wait"}); sent.code != 0 {
		t.Fatal(sent)
	}
	prompts := l.callsOf("agent prompt lane-k")
	if l.assigned("lane-k").Value("result_path") != l.base+"/r.md" || len(prompts) != 1 ||
		!strings.Contains(prompts[0], "coordinator pane w1:p1. Read and follow "+l.record("lane-k")["brief"].(string)+". Write your whole result to "+l.base+"/r.md;") {
		t.Fatal(prompts)
	}
	if l.lane([]string{"send", "lane-k", "x", "--brief"}).code != 2 || l.lane([]string{"send", "lane-k", "--brief", "--new-result"}).code != 2 {
		t.Error("usage")
	}
}

func TestHelpIsAShortIndexWithEachCommandsRulesInItsOwnHelp(t *testing.T) {
	l := newLifecycle(t)
	index := l.lane([]string{"--help"}).stdout
	if len(index) >= 4096 {
		t.Fatal("keep rules in CommandHelp and Topics")
	}
	for _, test := range [][2]string{{"start", "Lane names are unique"}, {"send", "--new-result` allocates"}, {"wait", "The wait has two phases"},
		{"close", "refuses a lane that"}, {"status", "[IDLE, NO RESULT]"}, {"checkpoint", "exit 4"}, {"brief", "standing rules"}} {
		if !strings.Contains(l.lane([]string{test[0], "--help"}).stdout, test[1]) || strings.Contains(index, test[1]) {
			t.Error(test[0])
		}
	}
	everything := l.lane([]string{"help", "all"}).stdout
	for _, test := range [][2]string{{"machines", "refuses before anything and names the machine to sync"}, {"async", "Never `&`"},
		{"result-file", "The assignment's result file, not the lane state"}, {"checkpoints", "Checkpoints hand"}, {"wakers", "codex queue"},
		{"state", "Every herdr call is bounded"}, {"usage-log", "evidence for counting, never authority"}} {
		shown := strings.Join(strings.Fields(l.lane([]string{"help", test[0]}).stdout), " ")
		if !strings.Contains(index, test[0]) || !strings.Contains(shown, test[1]) || !strings.Contains(everything, strings.Fields(test[1])[0]) {
			t.Error(test[0])
		}
	}
	if inside := l.lane([]string{"help", "wakers"}, "LOOMATIC_LANE=lane-x"); inside.code != 0 {
		t.Error(inside)
	}
}

func TestLaneHelpFitsInNLines(t *testing.T) {
	l := newLifecycle(t)
	index := l.lane([]string{"--help"}, "COLUMNS=80")
	if index.code != 0 || len(strings.Split(strings.TrimRight(index.stdout, "\n"), "\n")) > 32 || strings.Contains(index.stdout, "lane start  <name>") ||
		!strings.Contains(l.lane([]string{"help", "all"}).stdout, "lane start  <name>") {
		t.Error(index)
	}
}

func TestEachLaneHelpEntryIsSmallEnoughToBeReadInTheCLI(t *testing.T) {
	for _, entries := range []map[string]string{CommandHelp, Topics} {
		for name, text := range entries {
			if len(text) > 1600 {
				t.Errorf("%s: %d bytes", name, len(text))
			}
		}
	}
}

func TestEachLaneHelpTopicLinksToAnOrchestrationHeading(t *testing.T) {
	document := fileText(gokit.RepoPath(t, "docs/orchestration.md"))
	prose := stripFences(document)
	anchors := map[string]bool{}
	for _, match := range regexp.MustCompile(`(?m)^#{1,6} +(.+?) *$`).FindAllStringSubmatch(prose, -1) {
		anchor := regexp.MustCompile(`[^a-z0-9 -]`).ReplaceAllString(strings.ToLower(match[1]), "")
		anchors[strings.ReplaceAll(anchor, " ", "-")] = true
	}
	link := regexp.MustCompile(`docs/orchestration\.md#([a-z0-9-]+)`)
	for name, text := range Topics {
		links := link.FindAllStringSubmatch(text, -1)
		if len(links) == 0 {
			t.Errorf("topic %s links to no heading", name)
		}
		for _, found := range links {
			if !anchors[found[1]] {
				t.Errorf("topic %s: %s", name, found[1])
			}
		}
	}
	for name, text := range CommandHelp {
		for _, found := range link.FindAllStringSubmatch(text, -1) {
			if !anchors[found[1]] {
				t.Errorf("command %s: %s", name, found[1])
			}
		}
	}
}

// stripFences drops fenced code blocks (``` or ~~~ to the same fence), as the Python test's re.sub does.
func stripFences(document string) string {
	var out []string
	fence := ""
	for _, line := range strings.Split(document, "\n") {
		switch {
		case fence == "" && (strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~")):
			fence = line[:3]
		case fence != "" && strings.HasPrefix(line, fence):
			fence = ""
		case fence == "":
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

func TestARemovedCommandIsArgparsesInvalidChoice(t *testing.T) {
	l := newLifecycle(t)
	for _, command := range []string{"inventory", "suspend", "resume", "ack", "whoami", "history"} {
		done := l.lane([]string{command})
		if done.code != 2 || done.stdout != "" || !strings.Contains(done.stderr, "invalid choice: '"+command+"'") || strings.Contains(done.stderr, "removed in #138") {
			t.Error(command, done)
		}
	}
}

func TestLaneHelpIsTheTextsUnchangedUnderItsOwnName(t *testing.T) {
	l := newLifecycle(t)
	index := l.lane([]string{"--help"}).stdout
	everything := l.lane([]string{"help", "all"}).stdout
	if !strings.HasPrefix(index, "usage: lane ") || !strings.Contains(index, strings.SplitN(Usage, "\n\n", 2)[0]) ||
		!strings.HasPrefix(l.lane([]string{"wait", "--help"}).stdout, "usage: lane wait ") || !strings.Contains(everything, strings.TrimSpace(Usage)) {
		t.Fatal(index)
	}
	for name, text := range CommandHelp {
		if !strings.Contains(everything, "== lane "+name+"\n\n"+text) {
			t.Error(name)
		}
	}
	for name, text := range Topics {
		if !strings.Contains(everything, text) {
			t.Error(name)
		}
	}
	if !strings.Contains(everything, "Herdr lane <lane>: CHECKPOINT <text> (still <state>); re-arm: lane wait <lane>") {
		t.Error("the checkpoint outcome")
	}
}

func TestOutcomesSayWhatTheCoordinatorDoesNext(t *testing.T) {
	if done := ResultStep("lane-a", "RESULT: done", false); done != "Read it: lane result lane-a. Once accepted: lane close lane-a. Open lanes: lane status." {
		t.Fatal(done)
	}
	blocked := ResultStep("lane-a", "RESULT: BLOCKED which port?", false)
	if strings.Contains(ResultStep("lane-a", "RESULT: done", true), "close lane-a") || !strings.Contains(blocked, "Relay the answer: lane send lane-a") ||
		strings.Contains(blocked, "close") {
		t.Fatal(blocked)
	}
	for _, marker := range []string{"never a blind Enter", "only within the assignment", "goes to the user with your question tool"} {
		if !strings.Contains(DialogRule, marker) {
			t.Error(marker)
		}
	}
	if hint := strings.ReplaceAll(ReadResultHint, "{lane}", "lane-a"); hint != "Read its result (lane result lane-a), else its pane (lane read lane-a)." {
		t.Error(hint)
	}
}
