package lane

// tools/mux/tests/lane/test_lane_start.py, part 2: agy, model lines, logins, retries, rollbacks, resume, budgets,
// fresh main and the harness error markers.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestAgyStartsWithFullAccessModelAndEffortAfterItsLoginCheck(t *testing.T) {
	l := newLifecycle(t)
	done := l.start("lane-g", l.cwdArgs("agy", "--model", "gemini-3.8-flash-high", "--effort", "high"))
	start := lastOf(l.callsOf("agent start"))
	if done.code != 0 || !strings.Contains(done.stdout, "login ok (agy)") || !strings.Contains(fileText(l.calls), "agy models") ||
		!strings.Contains(start, "--kind agy") || !strings.HasSuffix(start, `-- --dangerously-skip-permissions --settings `+
		`{"agentMode":""} --model gemini-3.8-flash-high --effort high`) {
		t.Fatalf("%s\n%s", done, start)
	}
	if refused := l.start("lane-h", l.cwdArgs("agy"), "FAKE_LOGIN=false"); refused.code != 1 ||
		!strings.Contains(refused.stderr, "Login belongs to the user") {
		t.Error(refused)
	}
}

func TestTheModelLineSurvivesTerminalPadding(t *testing.T) {
	l := newLifecycle(t)
	if done := l.start("lane-m", l.cwdArgs("pi", "--model", "openai-codex/glm-5.3-flash"), "FAKE_SCREEN=pi"); !strings.Contains(done.stdout,
		"(zai) glm-5.3-flash • high") {
		t.Error(done)
	}
}

func TestTheModelLineMatchesAClaudeIDToItsDisplayName(t *testing.T) {
	l := newLifecycle(t)
	if done := l.start("lane-n", l.cwdArgs("claude", "--model", "claude-opus-5-5")); !strings.Contains(done.stdout,
		"model: Opus 5.5 · Claude Max") {
		t.Error(done)
	}
}

func TestStartRefusesAMissingLoginBeforeCreatingAnything(t *testing.T) {
	l := newLifecycle(t)
	if done := l.start("lane-a", l.cwdArgs("claude"), "FAKE_LOGIN=false"); done.code != 1 ||
		!strings.Contains(done.stderr, "Login belongs to the user") || len(l.callsOf("tab create")) != 0 {
		t.Error(done)
	}
}

func TestPiLoginCheckNeverRefreshes(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-p", l.cwdArgs("pi", "--model", "openai-codex/gpt-6.2-sol"))
	if !strings.Contains(fileText(l.calls), "pi auth check --model openai-codex/gpt-6.2-sol --json --no-refresh") {
		t.Error(fileText(l.calls))
	}
	if refused := l.start("lane-q", l.cwdArgs("pi")); refused.code != 1 || !strings.Contains(refused.stderr,
		"--model must be <provider>/<model>") || len(l.callsOf("tab create")) != 1 {
		t.Error(refused)
	}
}

func TestABusyNewPaneIsRetried(t *testing.T) {
	l := newLifecycle(t)
	if done := l.start("lane-b", l.cwdArgs("claude"), "FAKE_BUSY=2"); done.code != 0 || len(l.callsOf("agent start")) != 3 {
		t.Error(done)
	}
}

func TestARefusedSendToANewPaneIsRetried(t *testing.T) {
	l := newLifecycle(t)
	done := l.start("lane-r", l.cwdArgs("claude"), "FAKE_SEND_FAIL=1")
	typed := stringsOf(l.pane("lane-r")["typed"])
	if done.code != 0 || len(l.callsOf("pane run")) != 2 || len(typed) != 1 || !strings.HasPrefix(typed[0],
		" export LOOMATIC_LANE=lane-r") || len(l.callsOf("agent start")) != 1 {
		t.Error(done)
	}
}

func TestAnyOtherSendFailureFailsTheStartAtOnce(t *testing.T) {
	l := newLifecycle(t)
	done := l.start("lane-s", l.cwdArgs("claude"), "FAKE_SEND_FAIL=1", "FAKE_SEND_CODE=pane_not_found")
	if done.code != 1 || !strings.Contains(done.stderr, "pane_not_found") || len(l.callsOf("pane run")) != 1 ||
		len(l.callsOf("agent start")) != 0 || strings.Join(l.labels(), ",") != "coordinator" {
		t.Error(done)
	}
}

func TestAFailedStartClosesThePaneItCreated(t *testing.T) {
	l := newLifecycle(t)
	done := l.start("lane-f", l.cwdArgs("claude"), "FAKE_START=broken")
	if done.code != 1 || strings.Join(l.labels(), ",") != "coordinator" || !strings.Contains(l.lane([]string{"close",
		"lane-f"}).stdout, "lane-f: not started by lane start") || exists(l.lanes()+"/.archive") {
		t.Error(done)
	}
}

// wrapHerdr puts a shell script before the fake herdr (body, then exec of the real one).
func (l *lifecycle) wrapHerdr(body string) {
	os.Rename(l.bin+"/herdr", l.bin+"/herdr-real")
	writeScript(l.t, l.bin+"/herdr", "#!/bin/sh\n"+body+"exec \""+l.bin+"/herdr-real\" \"$@\"\n")
}

func TestAFailedPaneRenameClosesTheTabItCreated(t *testing.T) {
	l := newLifecycle(t)
	l.wrapHerdr("if [ \"$1 $2\" = \"pane rename\" ]; then echo '{\"error\":{\"code\":\"refused\"}}' >&2; exit 1; fi\n")
	done := l.start("lane-n", l.cwdArgs("claude"))
	if done.code != 1 || !strings.Contains(done.stderr, "refused") || len(l.callsOf("tab create")) != 1 ||
		strings.Join(l.callsOf("pane close"), "|") != "herdr pane close w1:p2" || strings.Join(l.paneIDs(), ",") != "w1:p1" ||
		exists(l.lanes()+"/lane-n/.meta/lane.json") || exists(l.lanes()+"/lane-n") {
		t.Error(done)
	}
}

func TestAFailedScreenReadIsUnreadableAndFallsBackToTheRecordedPane(t *testing.T) {
	l := newLifecycle(t)
	l.wrapHerdr("if [ \"$1 $2\" = \"agent read\" ] && { [ -n \"$FAKE_READ_FAILS\" ] || [ \"$3\" = lane-m ]; }; then\n" +
		"  echo '{\"error\":{\"code\":\"agent_not_found\",\"message\":\"no agent high on Opus\"}}'; exit 1\nfi\n")
	failed := l.start("lane-u", l.cwdArgs("claude"), "FAKE_READ_FAILS=1")
	if failed.code != 0 || !strings.Contains(failed.stdout, "model: screen not readable") || strings.Contains(failed.stdout,
		"agent_not_found") {
		t.Fatal(failed)
	}
	byPane := l.start("lane-m", l.cwdArgs("claude", "--share-cwd"))
	pane := l.record("lane-m")["pane_id"].(string)
	if byPane.code != 0 || !strings.Contains(byPane.stdout, "model: Opus 5.5 · Claude Max") ||
		!contains(strings.Split(fileText(l.calls), "\n"), "herdr agent read "+pane+" --source recent-unwrapped") {
		t.Error(byPane)
	}
}

func TestAMissingCwdIsRefusedBeforeAnythingIsCreated(t *testing.T) {
	l := newLifecycle(t)
	missing := l.base + "/missing"
	if refused := l.start("lane-d", []string{"--kind", "codex", "--cwd", missing}); refused.code != 1 ||
		!strings.Contains(refused.stderr, missing+" is not a directory on this machine") {
		t.Error(refused)
	}
	file := l.base + "/a-file"
	writeScript(t, file, "")
	if refused := l.start("lane-d", []string{"--kind", "codex", "--cwd", file}); !strings.Contains(refused.stderr,
		"is not a directory on this machine") || len(l.callsOf("tab create")) != 0 || exists(l.lanes()+"/lane-d") {
		t.Error(refused)
	}
}

func TestTheExportLineQuotesValues(t *testing.T) {
	l := newLifecycle(t)
	state := map[string]any{"panes": []any{map[string]any{"pane_id": "w1:p2", "tab_id": "w1:t2", "workspace_id": "w1",
		"label": "lane-q"}}}
	writeJSONFile(t, l.state, state)
	for _, entry := range l.env() {
		key, value, _ := strings.Cut(entry, "=")
		t.Setenv(key, value)
	}
	(&HerdrBackend{}).StartAgent("lane-q", "claude", "w1:p2", [][2]string{{"LOOMATIC_LANE", "lane-q"}, {"EMPTY", ""},
		{"EXTRA", "a b;c"}}, []string{"claude"})
	if typed := stringsOf(l.pane("lane-q")["typed"]); len(typed) == 0 || typed[0] != " export LOOMATIC_LANE=lane-q EMPTY= EXTRA='a b;c'" {
		t.Errorf("%q", typed)
	}
}

func TestStartResumePerKindWithFlagsOnlyFromTheStart(t *testing.T) {
	l := newLifecycle(t)
	expected := map[string][]string{
		"claude": {"--resume", "s-claude", "--permission-mode", "bypassPermissions", "--no-chrome", "--model", "fable", "--effort", "high"},
		"codex": {"resume", "s-codex", "--dangerously-bypass-approvals-and-sandbox", "--dangerously-bypass-hook-trust", "-m", "fable",
			"-c", "model_reasoning_effort=high"},
		"pi": {"--session", "s-pi", "--no-mcp", "--exclude-tools", "ask_user_question,lane_wait,worktrunk", "--model",
			"openai-codex/fable", "--thinking", "high"},
		"agy": {"--conversation", "s-agy", "--dangerously-skip-permissions", "--settings", `{"agentMode":""}`, "--model", "fable",
			"--effort", "high"},
	}
	for _, kind := range []string{"claude", "codex", "pi", "agy"} {
		name, model := "lane-"+kind, "fable"
		if kind == "pi" {
			model = "openai-codex/fable"
		}
		done := l.start(name, l.cwdArgs(kind, "--model", model, "--effort", "high", "--resume", "s-"+kind, "--share-cwd"))
		lines := strings.Split(strings.TrimSpace(fileText(l.calls+".argv")), "\n")
		var started []string
		json.Unmarshal([]byte(lines[len(lines)-1]), &started)
		record := l.record(name)
		if done.code != 0 || !strings.Contains(done.stdout, "resuming its session") || strings.Contains(done.stdout+done.stderr, "s-"+kind) ||
			!reflect.DeepEqual(started[:3], []string{"agent", "start", name}) ||
			!reflect.DeepEqual(started[indexOf(started, "--")+1:], expected[kind]) || record["resume"] != "s-"+kind ||
			record["model"] != model || record["effort"] != "high" {
			t.Errorf("%s: %s %v", kind, done, started)
		}
	}
}

func TestStartRollbackCannotDeleteAReplacementGenerationOrItsPane(t *testing.T) {
	l := newLifecycle(t)
	done := l.start("lane-r", l.cwdArgs("claude"), "FAKE_START=broken", "FAKE_RECORD_HOOK=start:replace")
	if !strings.Contains(done.stderr, "agent_launch_failed") || l.record("lane-r")["generation"] != "foreign-generation" ||
		len(l.callsOf("pane close")) != 0 || exists(l.lanes()+"/.archive") {
		t.Error(done)
	}
}

func TestAStartupDialogExits3(t *testing.T) {
	l := newLifecycle(t)
	if done := l.start("lane-d", l.cwdArgs("codex"), "FAKE_START=dialog"); done.code != 3 ||
		!strings.Contains(done.stderr, "stopped on a dialog") || !strings.Contains(done.stderr, "never a blind Enter") {
		t.Error(done)
	}
}

func TestStartHonorsTheLaneBudgetOverrideOfLaneHeavy(t *testing.T) {
	// The real lane-heavy (in process: no HEAVY_BIN) on the test's own slot directory.
	l := newLifecycle(t)
	delete(l.constants, "mux_lane.api.HEAVY_BIN")
	l.constants["mux_heavy.CPU_SAMPLE_S"] = 0
	first := l.start("lane-1", l.cwdArgs("claude", "--force"), "LANE_HEAVY_LANE_BUDGET=1")
	if first.code != 0 || !strings.Contains(first.stdout, "lanes on this machine: 0 (starts in flight included) of its cap 1 "+
		"(lane-heavy's lane budget from LANE_HEAVY_LANE_BUDGET)") {
		t.Fatal(first)
	}
	if second := l.start("lane-2", l.cwdArgs("claude", "--force"), "LANE_HEAVY_LANE_BUDGET=1"); !strings.Contains(second.stdout,
		"lanes on this machine: 1 (starts in flight included) of its cap 1 (lane-heavy's lane budget from "+
			"LANE_HEAVY_LANE_BUDGET); at the cap, started with --force") {
		t.Fatal(second)
	}
	if third := l.start("lane-3", l.cwdArgs("claude", "--force"), "LANE_HEAVY_LANE_BUDGET="); !regexp.MustCompile(
		`of its cap \d+ \(lane-heavy's lane budget\)`).MatchString(third.stdout) {
		t.Error(third)
	}
}

func TestStartBackgroundedWithAmpWarnsThatItArmsNoWait(t *testing.T) {
	l := newLifecycle(t)
	done := runProgram(t, "sh", []string{"-c", "'" + l.laneBin + "' start lane-z --kind claude --cwd '" + l.cwd + "' & wait $!"},
		l.env())
	if done.code != 0 || !strings.Contains(done.stderr, "warning: this runs as `... &` inside a compound shell command. start arms no wait") {
		t.Error(done)
	}
}

func TestStartFastForwardsMainBeforeTheRootStarts(t *testing.T) {
	l := newLifecycle(t)
	if missing := l.start("lane-m", l.cwdArgs("claude")); !strings.Contains(missing.stdout,
		"fresh main skipped (git-ff-default not installed)") {
		t.Fatal(missing)
	}
	l.fakeFF(`echo "repo: main fast-forwarded 1111111..2222222"`)
	done := l.start("lane-f", l.cwdArgs("claude"))
	real, _ := filepath.EvalSymlinks(l.cwd)
	calls := strings.Split(fileText(l.calls), "\n")
	ff, agent := indexOf(calls, "git-ff-default "+real), -1
	for index, line := range calls {
		if strings.HasPrefix(line, "herdr agent start lane-f") && agent < 0 {
			agent = index
		}
	}
	if done.code != 0 || !strings.Contains(done.stdout, "fresh main: repo: main fast-forwarded 1111111..2222222") || ff < 0 ||
		ff >= agent {
		t.Errorf("%s %d %d", done, ff, agent)
	}
}

func TestFreshMainIsNeverFatal(t *testing.T) {
	l := newLifecycle(t)
	l.fakeFF(`echo "fetch failed" >&2; exit 1`)
	if failed := l.start("lane-f", l.cwdArgs("claude")); failed.code != 0 || !strings.Contains(failed.stdout,
		"fresh main: git-ff-default exit 1: fetch failed") {
		t.Fatal(failed)
	}
	l.fakeFF("sleep 30")
	l.constants["mux_lane.config.FRESH_MAIN_S"] = 1
	began := time.Now()
	if slow := l.start("lane-s", l.cwdArgs("claude")); slow.code != 0 || !strings.Contains(slow.stdout,
		"fresh main: git-ff-default timed out after 1 s") || time.Since(began) > 15*time.Second {
		t.Error(slow)
	}
}

func TestFreshMainTreatsTheLanesOwnPaneAsTheCaller(t *testing.T) {
	l := newLifecycle(t)
	l.fakeFF(`echo "pane=$HERDR_PANE_ID"`)
	t.Setenv("PATH", l.bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_LOG", l.calls)
	t.Setenv("HERDR_PANE_ID", "w1:p1")
	resetCtx()
	loadConfig()
	if got := FreshMain(l.cwd, nil, "w8:p1"); got != "fresh main: pane=w8:p1" {
		t.Error(got)
	}
	if got := FreshMain(l.cwd, nil, ""); got != "fresh main: pane=w1:p1" {
		t.Error(got)
	}
}

func TestErrorLinesAreHarnessMarkersOnly(t *testing.T) {
	for _, line := range []string{"■ The 'gpt-5.6-sol' model is not supported when using Codex with a ChatGPT account.",
		"■ stream error: unexpected status 401 Unauthorized", "⎿ API Error: 529 Overloaded", "API Error: 400 invalid_request_error",
		"⎿ Claude usage limit reached. Your limit will reset at 3pm", "5-hour limit reached ∙ resets 3pm",
		"You've hit your usage limit. Upgrade to Pro", "Invalid API key · Please run /login",
		"⎿ There's an issue with the selected model (claude-x). It may not exist"} {
		if !ErrorLine.MatchString(line) {
			t.Errorf("not matched: %q", line)
		}
	}
	for _, line := range []string{"The endpoint returns 403 Forbidden for anonymous users; checking the fix.",
		"⏺ Bash(pnpm test) running in background · quota checks", "Error: connect ECONNREFUSED 127.0.0.1:5432",
		"⎿ Error: connect ECONNREFUSED 127.0.0.1:5432", "Error from server (Forbidden): pods is forbidden",
		"● I'll wait for the build; the API is not available until it starts.", "● The usage limit docs say 5 requests per second",
		"> "} {
		if ErrorLine.MatchString(line) {
			t.Errorf("matched: %q", line)
		}
	}
}

func TestAgyQuotaRefusalIsAHarnessErrorAndItsRepliesAreNot(t *testing.T) {
	quota := "⚠ Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 58h18m25s."
	if !ErrorLine.MatchString(quota) || HarnessError([]string{"> review the patch", quota, "Error ID: 7f3c2a", "> "}) != quota {
		t.Fatal("the quota banner")
	}
	reply := []string{"> review the patch", "I checked the quota handling: the individual quota reached its limit in the",
		"test fixture, so the refusal path is covered.", "Individual quota reached is the banner agy shows.",
		"Error ID: is printed below it.", "RESULT: done", "> "}
	for _, line := range reply {
		if ErrorLine.MatchString(line) {
			t.Errorf("matched: %q", line)
		}
	}
	if HarnessError(reply) != "" {
		t.Error("a reply as an error")
	}
}

var _ = gokit.Env
