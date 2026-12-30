package lane

// tools/mux/tests/lane/test_lane_rex_wait.py: send, wait and watch on Rex, the event stream and its polling fallback,
// and watch delivery.

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

func TestResumeArgvForEachHarnessAndInvalidSessions(t *testing.T) {
	for kind, want := range map[string][]string{"claude": {"--resume", "s-1"}, "pi": {"--session", "s-1"},
		"codex": {"resume", "s-1"}, "agy": {"--conversation", "s-1"}} {
		if got, err := ResumeArgv(kind, "s-1"); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v %v", kind, got, err)
		}
	}
	if got, _ := ResumeArgv("pi", "/home/me/.pi/agent/sessions/x.jsonl"); got[1] != "/home/me/.pi/agent/sessions/x.jsonl" {
		t.Errorf("pi path %v", got)
	}
	for _, bad := range []string{"-x", "--last", "a b", "a\nb", "", strings.Repeat("x", 600)} {
		if ValidSession(bad) {
			t.Errorf("%q is valid", bad)
		}
		if _, err := ResumeArgv("claude", bad); err == nil {
			t.Errorf("%q resumes", bad)
		}
	}
	if _, err := ResumeArgv("bash", "s-1"); err == nil {
		t.Error("bash resumes")
	}
}

func TestStartResumeUsesOnlyTheRecordedHarnessArguments(t *testing.T) {
	f := newRexFixture(t)
	expected := map[string][]any{
		"claude": {"--resume", "s-claude", "--permission-mode", "bypassPermissions", "--no-chrome", "--model", "fable",
			"--effort", "high"},
		"codex": {"resume", "s-codex", "--dangerously-bypass-approvals-and-sandbox", "--dangerously-bypass-hook-trust",
			"-m", "fable", "-c", "model_reasoning_effort=high"},
		"pi": {"--session", "s-pi", "--no-mcp", "--exclude-tools", "ask_user_question,lane_wait,worktrunk", "--model",
			"openai-codex/fable", "--thinking", "high"},
		"agy": {"--conversation", "s-agy", "--dangerously-skip-permissions", "--settings", `{"agentMode":""}`, "--model",
			"fable", "--effort", "high"},
	}
	var outputs []string
	for _, kind := range []string{"claude", "codex", "pi", "agy"} {
		name, model, mode := "lane-"+kind, "fable", "idle"
		if kind == "pi" {
			model = "openai-codex/fable"
		}
		if kind == "codex" {
			mode = "silent"
		}
		done := f.lane([]string{"start", name, "--kind", kind, "--cwd", f.cwd, "--model", model, "--effort", "high",
			"--resume", "s-" + kind}, "FAKE_AGENT_MODE="+mode)
		if done.code != 0 || !strings.Contains(done.stdout, "resuming its session") {
			t.Fatalf("%s%s", done, f.startEvidence(name))
		}
		record := f.record(name)
		seen := f.agentEnv(record["pane_id"].(string))
		if !reflect.DeepEqual(seen["argv"], expected[kind]) || seen["LOOMATIC_LANE"] != name {
			t.Errorf("%s: %v", kind, seen["argv"])
		}
		if record["resume"] != "s-"+kind || record["model"] != model || record["effort"] != "high" {
			t.Errorf("%s: record %v", kind, record)
		}
		outputs = append(outputs, done.stdout+done.stderr)
	}
	filepath.Walk(f.lanes, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && info.Name() != "lane.json" {
			for kind := range expected {
				if strings.Contains(fileText(path), "s-"+kind) {
					t.Errorf("%s names the session s-%s", path, kind)
				}
			}
		}
		return nil
	})
	for _, text := range outputs {
		for kind := range expected {
			if strings.Contains(text, "s-"+kind) {
				t.Errorf("the output names s-%s", kind)
			}
		}
	}
	starts := 0
	for _, line := range strings.Split(strings.TrimSpace(fileText(f.lanes+"/events.jsonl")), "\n") {
		row := jsonvalue.DecodeObject(line)
		if row.Value("target") == "lane-claude" && row.Value("ev") == "start" {
			starts++
		}
	}
	if starts != 1 || !strings.Contains(fileText(f.lanes+"/lane-claude/.meta/log"), "resumed its session") {
		t.Errorf("%d starts", starts)
	}
}

func TestStartResumeRejectsBadSessionsBeforeCreatingALane(t *testing.T) {
	f := newRexFixture(t)
	for _, bad := range []string{"--last", "a b"} {
		if done := f.lane([]string{"start", "lane-x", "--kind", "claude", "--cwd", f.cwd, "--resume", bad}); done.code != 2 {
			t.Error(done)
		}
	}
	if exists(f.lanes+"/lane-x/.meta/lane.json") || len(f.calls()) != 0 {
		t.Errorf("calls %v", f.calls())
	}
}

func TestRemovedCheckpointFlagsAreRejectedBySendAndWait(t *testing.T) {
	for _, command := range []string{"send", "wait"} {
		base := []string{command, "X"}
		if command == "send" {
			base = append(base, "hi")
		}
		for _, flag := range [][]string{{"--checkpoint-file", "/tmp/f"}, {"--checkpoint-pattern", "x"},
			{"--no-checkpoints"}} {
			p := buildParser()
			var errOut strings.Builder
			p.top.Stderr = &errOut
			if code, ok := p.top.Run(append(append([]string{}, base...), flag...)); ok || code != 2 ||
				!strings.Contains(errOut.String(), "unrecognized arguments") {
				t.Errorf("%s %s: %v %d %s", command, flag[0], ok, code, errOut.String())
			}
		}
	}
}

func TestSendPastesThenPressesEnterAndTheWaitReportsTheResult(t *testing.T) {
	f := newRexFixture(t)
	block := f.start("lane-w", "claude", "idle")["pane_id"].(string)
	result := f.nameResult("lane-w", f.tmp+"/result.md")
	prompt := "work:0.5:" + result + ":RESULT: done"
	done := f.lane([]string{"send", "lane-w", prompt, "--timeout-min", "1"})
	if done.code != 0 || !strings.Contains(done.stdout, "Rex lane lane-w") || !strings.Contains(done.stdout, "RESULT: done") {
		t.Fatal(done)
	}
	calls := f.calls()
	paste := -1
	for index, call := range calls {
		if prefixed(call, "api", "call", "block.event") {
			paste = index
			break
		}
	}
	event := jsonvalue.DecodeObject(calls[paste][3]).Value("event")
	if jsonvalue.Dump(event) != jsonvalue.Dump(jsonvalue.NewObject("type", "paste", "payload", jsonvalue.NewObject("text", prompt))) ||
		!reflect.DeepEqual(calls[paste+1], []string{"send-key", "-b", block, "enter"}) ||
		len(callsWhere(calls, func(c []string) bool { return prefixed(c, "events") })) == 0 {
		t.Errorf("calls %v", calls)
	}
}

func TestAPermissionDialogWakesTheWaitAtOnceWithItsText(t *testing.T) {
	f := newRexFixture(t)
	f.start("lane-b", "claude", "idle")
	began := time.Now()
	f.nameResult("lane-b", f.tmp+"/result.md")
	done := f.lane([]string{"send", "lane-b", "block:Allow rm -rf build?", "--timeout-min", "5"})
	if time.Since(began) > 10*time.Second || !strings.Contains(done.stdout, "settled: blocked") ||
		!strings.Contains(done.stdout, "permission: Allow rm -rf build?") {
		t.Fatal(done)
	}
	refused := f.lane([]string{"send", "lane-b", "more", "--no-wait"})
	both := refused.stdout + refused.stderr
	if !strings.Contains(both, "is waiting on a dialog, nothing was sent") || !strings.Contains(both, "Allow rm -rf build?") {
		t.Error(refused)
	}
}

func TestAHarnessErrorEndsTheWaitAsFailed(t *testing.T) {
	f := newRexFixture(t)
	if done := f.lane([]string{"start", "lane-p", "--kind", "pi", "--model", "openai-codex/gpt-6.2-sol", "--cwd", f.cwd},
		"FAKE_AGENT_MODE=idle"); done.code != 0 {
		t.Fatal(done)
	}
	f.nameResult("lane-p", f.tmp+"/result.md")
	done := f.lane([]string{"send", "lane-p", "error:insufficient balance", "--timeout-min", "1"})
	if !strings.Contains(done.stdout, "settled on a harness error") || !strings.Contains(done.stdout, "insufficient balance") {
		t.Error(done)
	}
}

func TestAMultiLinePromptIsOnePasteThenOneEnter(t *testing.T) {
	f := newRexFixture(t)
	block := f.start("lane-l", "claude", "idle")["pane_id"].(string)
	text := "first line\nsecond line"
	if sent := f.lane([]string{"send", "lane-l", text, "--no-wait"}); sent.code != 0 {
		t.Fatal(sent)
	}
	calls := f.calls()
	var pastes []int
	for index, call := range calls {
		if prefixed(call, "api", "call", "block.event") {
			pastes = append(pastes, index)
		}
	}
	if len(pastes) != 1 || jsonvalue.Str(jsonvalue.Get(jsonvalue.Get(jsonvalue.DecodeObject(calls[pastes[0]][3]).Value("event"), "payload"),
		"text")) != text {
		t.Fatalf("pastes %v", calls)
	}
	if keys := callsWhere(calls[pastes[0]:], func(c []string) bool { return c[0] == "send-key" }); !reflect.DeepEqual(keys,
		[][]string{{"send-key", "-b", block, "enter"}}) {
		t.Errorf("keys %v", keys)
	}
}

func TestAPromptThatShowsNothingIsReportedAsATimeout(t *testing.T) {
	f := newRexFixture(t)
	f.start("lane-d", "claude", "deaf")
	f.constants["mux_lane.backend_rex.SUBMIT_S"] = 0.4
	if sent := f.lane([]string{"send", "lane-d", "hello", "--no-wait"}); sent.code != 0 ||
		!strings.Contains(sent.stdout, "showed no activity (timeout)") {
		t.Error(sent)
	}
}

func TestASilentHarnessThatExitsOnItsPromptIsSeenAtOnce(t *testing.T) {
	f := newRexFixture(t)
	f.start("lane-s", "codex", "silent")
	began := time.Now()
	sent := f.lane([]string{"send", "lane-s", "exit", "--no-wait"})
	if time.Since(began) > 30*time.Second || strings.Contains(sent.stdout+sent.stderr, "showed no activity") {
		t.Error(sent)
	}
}

// assertPollingFallback holds the fake work behind a gate until the wait logs its no-events fallback.
func assertPollingFallback(t *testing.T, f *rexFixture, name, reason string, maxElapsed time.Duration, extra ...string) {
	t.Helper()
	f.start(name, "claude", "idle")
	result, working, gate := f.tmp+"/"+name+".md", f.tmp+"/"+name+".working", f.tmp+"/"+name+".gate"
	log := f.lanes + "/" + name + "/.meta/log"
	began := time.Now()
	f.nameResult(name, result)
	waiting := f.spawn([]string{"send", name, fmt.Sprintf("hold:%s:%s:%s:RESULT: done", working, gate, result),
		"--timeout-min", "1"}, extra...)
	waitUntil(20*time.Second, func() bool { return !waiting.running() || strings.Contains(fileText(log), "no Rex events") })
	if !strings.Contains(fileText(log), "no Rex events") {
		t.Fatalf("no fallback logged: %s\n%s", fileText(log), waiting.out.String()+waiting.errOut.String())
	}
	writeScript(t, gate, "")
	done := waiting.wait(t, 40*time.Second)
	if done.code != 0 || !strings.Contains(done.stdout, "RESULT: done") {
		t.Fatal(done)
	}
	if maxElapsed > 0 && time.Since(began) > maxElapsed {
		t.Errorf("took %v", time.Since(began))
	}
	if logged := fileText(log); !strings.Contains(logged, "no Rex events") || !strings.Contains(logged, reason) {
		t.Error(logged)
	}
}

func TestAnEventStreamThatCarriesNothingFallsBackToPolling(t *testing.T) {
	f := newRexFixture(t)
	f.constants["mux_rex.provider.STREAM_READY_S"] = 0.6
	assertPollingFallback(t, f, "lane-v", "rex events carried nothing", 40*time.Second, "FAKE_REX_EVENTS_HANG=1")
}

func TestAnEventStreamThatEndsMidWaitFallsBackToPolling(t *testing.T) {
	f := newRexFixture(t)
	assertPollingFallback(t, f, "lane-u", "rex events ended (the server went away?)", 0, "FAKE_REX_EVENTS_DIE_AFTER=0.3")
}

func TestWithoutRexEventsTheWaitPolls(t *testing.T) {
	f := newRexFixture(t)
	assertPollingFallback(t, f, "lane-n", "rex events ended at once", 0, "FAKE_REX_NO_EVENTS=1")
}

func TestCloseOnDoneClosesTheCoordinatorsOwnLane(t *testing.T) {
	f := newRexFixture(t)
	block := f.start("lane-c", "claude", "idle")["pane_id"].(string)
	result := f.nameResult("lane-c", f.tmp+"/result.md")
	done := f.lane([]string{"send", "lane-c", "work:0.5:" + result + ":RESULT: done", "--timeout-min", "1", "--close-on-done"})
	if !strings.Contains(done.stdout, "--close-on-done: lane-c: pane") {
		t.Fatal(done)
	}
	if _, ok := f.rexState()["blocks"].(map[string]any)[block]; ok {
		t.Error("the block is still there")
	}
}

func TestAReplacementByTheSameCallerExits5AndAnotherCallersDoesNot(t *testing.T) {
	f := newRexFixture(t)
	f.start("lane-p", "claude", "idle")
	result := f.nameResult("lane-p", f.tmp+"/lane-p.md")
	if sent := f.lane([]string{"send", "lane-p", "work:60:" + result + ":RESULT: done", "--no-wait"}); sent.code != 0 {
		t.Fatal(sent)
	}
	meta, log := f.lanes+"/lane-p/.meta", f.lanes+"/lane-p/.meta/log"
	wait := func(caller string) *spawned {
		proc := f.spawn([]string{"wait", "lane-p", "--timeout-min", "1"}, "REX_BLOCK="+caller)
		armed := fmt.Sprintf("armed lane=lane-p timeout=1min pid=%d", proc.command.Process.Pid)
		if !waitUntil(30*time.Second, func() bool { return strings.Contains(fileText(log), armed) }) {
			t.Fatalf("the wait of %s never armed:\n%s", caller, fileText(log))
		}
		return proc
	}
	first := wait(rexCaller)
	other := wait("block:99-other")
	// sleep absence: the other caller's wait armed: a replacement would have ended the first by now (a wait
	// replaces, SIGTERM, before it arms, #523)
	time.Sleep(200 * time.Millisecond)
	if !first.running() {
		t.Fatal("another caller's wait replaced this one")
	}
	for caller, proc := range map[string]*spawned{rexCaller: first, "block:99-other": other} {
		marker := jsonvalue.ReadObject(meta + "/wait-" + caller + ".pid")
		if pid, _ := jsonvalue.Int(marker.Value("pid")); pid != int64(proc.command.Process.Pid) {
			t.Errorf("%s: marker %v", caller, marker)
		}
	}
	third := wait(rexCaller)
	done := first.wait(t, 30*time.Second)
	if done.code != 5 || !strings.Contains(done.stdout, "replaced by a newer") {
		t.Error(done)
	}
	if !other.running() || !third.running() {
		t.Error("the same caller's replacement stopped another caller's wait")
	}
}

func TestHarnessExitAndClosedBlockEndTheWaitAsGone(t *testing.T) {
	f := newRexFixture(t)
	block := f.start("lane-g", "claude", "idle")["pane_id"].(string)
	result := f.nameResult("lane-g", f.tmp+"/result.md")
	done := f.lane([]string{"send", "lane-g", "exit", "--timeout-min", "1"})
	if !strings.Contains(done.stdout, "its pane exited or was closed") {
		t.Fatal(done)
	}
	// The wait ends on the runner's own line, written before it execs the login shell: the shell's first output can
	// come later on a loaded machine.
	waitUntil(30*time.Second, func() bool { return strings.Contains(f.screen(block), "fake shell") })
	screen := f.screen(block)
	if !strings.Contains(screen, "fake shell") || !strings.Contains(screen, "\x1b]7501;state=clear") ||
		!strings.Contains(fileText(f.lanes+"/lane-g/.meta/log"), "exited (0)") {
		t.Errorf("screen %q", screen)
	}
	block = f.start("lane-q", "claude", "idle")["pane_id"].(string)
	if sent := f.lane([]string{"send", "lane-q", "work:60:" + result + ":RESULT: done", "--no-wait"}); sent.code != 0 {
		t.Fatal(sent)
	}
	f.nameResult("lane-q", result)
	before := len(f.calls())
	waiting := f.spawn([]string{"wait", "lane-q", "--timeout-min", "1"})
	if !waitUntil(30*time.Second, func() bool {
		markers, _ := filepath.Glob(f.lanes + "/lane-q/.meta/wait-*.pid")
		return len(markers) > 0 && len(callsWhere(f.calls()[before:], func(c []string) bool { return prefixed(c, "events") })) > 0
	}) {
		t.Fatal("the wait never started")
	}
	// sleep unmarked: the fake rex `events` reads its initial blocks after its first line, with no record of it (a
	// fakecli change: a closed block it never saw sends no block_closed)
	time.Sleep(300 * time.Millisecond)
	if closed := runProgram(t, f.bin+"/rex", []string{"block", "close", block}, f.env()); closed.code != 0 {
		t.Fatal(closed)
	}
	if done := waiting.wait(t, 60*time.Second); !strings.Contains(done.stdout, "its pane exited or was closed") {
		t.Error(done)
	}
}
