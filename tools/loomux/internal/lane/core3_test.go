package lane

// tools/mux/tests/lane/test_lane_core.py's LaneTests, part 3 (checkpoints, `... &`, no event bus) and HerdrSubmitTests.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// checkpoint appends what `lane checkpoint` appends.
func (f *herdrCLIFixture) checkpoint(lane, text string) {
	path := f.state + "/lane/" + lane + "/.meta/checkpoints"
	os.MkdirAll(filepath.Dir(path), 0o755)
	appendLine(path, jsonvalue.Dump(jsonvalue.NewObject("time", "2026-11-26T18:36:00+0100", "pane", "w1:p1", "text", text)))
}

func (f *herdrCLIFixture) armed(lane string) bool { return strings.Contains(f.log(lane), "armed") }

func TestACheckpointEndsTheWaitWithoutSettlingAndCountsOnce(t *testing.T) {
	f := newHerdrCLIFixture(t)
	f.checkpoint("lane-k", "from an earlier assignment")
	wait := f.spawn([]string{"send", "lane-k", "go", "--foreground", "--timeout-min", "0.5", "--new-result"})
	waitFor15(func() bool { return f.armed("lane-k") })
	result := f.record("lane-k")["result_path"].(string)
	f.checkpoint("lane-k", "night lanes may be\nreleased")
	done := wait.wait(t, 30*time.Second)
	if done.code != 4 || !strings.Contains(done.stdout, "Herdr lane lane-k: CHECKPOINT night lanes may be released (still "+
		"working); re-arm: lane wait lane-k.") || strings.Contains(done.stdout, "earlier assignment") ||
		!strings.Contains(f.log("lane-k"), "CHECKPOINT night lanes") {
		t.Fatal(done)
	}
	if again := f.lane([]string{"wait", "lane-k", "--foreground", "--timeout-min", "0.02"}); again.code != 0 ||
		!strings.Contains(again.stdout, "the 0.02-minute wait timed out") {
		t.Fatal(again)
	}
	f.checkpoint("lane-k", "second decision")
	f.checkpoint("lane-k", "third decision")
	if both := f.lane([]string{"wait", "lane-k", "--foreground", "--timeout-min", "0.5"}); both.code != 4 ||
		!strings.Contains(both.stdout, "CHECKPOINT second decision | third decision (still working)") {
		t.Fatal(both)
	}
	f.checkpoint("lane-k", "fourth")
	os.WriteFile(result, []byte("RESULT: done\n"), 0o644)
	if done := f.lane([]string{"wait", "lane-k", "--foreground", "--timeout-min", "0.5"}); done.code != 0 ||
		!strings.Contains(done.stdout, "ends with 'RESULT: done'") || !strings.Contains(done.stdout,
		"Checkpoints since the send: fourth.") {
		t.Fatal(done)
	}
	path := f.recordPath("lane-k")
	record := f.record("lane-k")
	cursor := jsonvalue.ReadObject(filepath.Join(filepath.Dir(path), "cursor-w9:p9"))
	digest := fileDigest(t, result)
	if log, _ := jsonvalue.Int(jsonvalue.Get(cursor.Value("checkpoints"), "log")); log != 5 || cursor.Value("kind") != "result" ||
		cursor.Value("result") != digest || cursor.Value("line") != "RESULT: done" || record["delivered"] != digest {
		t.Errorf("cursor %v record %v", cursor, record)
	}
	var told []string
	arms := 0
	for _, row := range usageRowsOf(f.state+"/lane", "") {
		switch row.Value("ev") {
		case "deliver":
			told = append(told, jsonvalue.Str(row.Value("outcome"))+"/"+jsonvalue.Str(row.Value("caller"))+"/"+
				jsonvalue.Str(row.Value("send_id")))
		case "arm":
			arms++
		}
	}
	id := record["send_id"].(string)
	if strings.Join(told, " ") != "checkpoint/w9:p9/"+id+" checkpoint/w9:p9/"+id+" result/w9:p9/"+id || arms != 4 {
		t.Errorf("told %v arms %d", told, arms)
	}
}

func TestACheckpointWakesCodexWithTheOutcome(t *testing.T) {
	f := newHerdrCLIFixture(t)
	f.lane([]string{"send", "lane-x", "go", "--thread", "t", "--no-detach", "--timeout-min", "0.02", "--new-result"})
	f.checkpoint("lane-x", "pick a db")
	if done := f.lane([]string{"wait", "lane-x", "--thread", "t", "--no-detach", "--timeout-min", "0.5"}); done.code != 0 {
		t.Fatal(done)
	}
	last := func() string { lines := f.lines(); return lines[len(lines)-1] }
	if !strings.HasPrefix(last(), "codex queue --thread t --message Herdr lane lane-x: CHECKPOINT pick a db (still working)") {
		t.Fatalf("%q", last())
	}
	f.checkpoint("lane-x", "and a port")
	f.lane([]string{"wait", "lane-x", "--thread", "t", "--no-detach", "--timeout-min", "0.5"}, "FAKE_CODEX_EXIT=1")
	if !strings.HasPrefix(last(), "herdr notification show Lane lane-x: checkpoint --body Herdr lane lane-x: CHECKPOINT and a port") {
		t.Errorf("%q", last())
	}
}

// inAsyncList runs lane as `... &` inside a compound command of a non-interactive shell.
func (f *herdrCLIFixture) inAsyncList(shell string, args []string, extra ...string) laneRun {
	quoted := []string{"'" + f.laneBin + "'"}
	for _, arg := range args {
		quoted = append(quoted, "'"+arg+"'")
	}
	return runProgram(f.t, shell, []string{"-c", strings.Join(quoted, " ") + " & wait $!"}, f.env(extra...))
}

func TestAForegroundWaitBackgroundedWithAmpIsRefusedAndSendsNothing(t *testing.T) {
	f := newHerdrCLIFixture(t)
	nonNotice := func() []string {
		var kept []string
		for _, line := range f.lines() {
			if !strings.Contains(line, "notification show") {
				kept = append(kept, line)
			}
		}
		return kept
	}
	for _, shell := range []string{"sh", "bash", "zsh"} {
		if _, err := exec.LookPath(shell); err != nil {
			continue
		}
		for _, argv := range [][]string{{"send", "lane-b", "go", "--foreground"}, {"wait", "lane-b", "--foreground"}} {
			done := f.inAsyncList(shell, argv)
			noticed := false
			for _, line := range f.lines() {
				noticed = noticed || strings.Contains(line, "notification show lane")
			}
			if done.code != 1 || !strings.Contains(done.stderr, "refused: this runs as `... &` inside a compound shell command") ||
				!strings.Contains(done.stderr, "one run_in_background command each. Nothing was sent.") ||
				len(nonNotice()) != 0 || !noticed {
				t.Errorf("%s %v: %s %q", shell, argv, done, f.lines())
			}
			os.Remove(f.calls)
		}
		if implied := f.inAsyncList(shell, []string{"send", "lane-b", "go"}, "CLAUDE_CODE_SESSION_ID=s1"); implied.code != 1 ||
			len(nonNotice()) != 0 {
			t.Errorf("%s implied: %s", shell, implied)
		}
	}
	if allowed := f.inAsyncList("sh", []string{"wait", "lane-b", "--foreground", "--timeout-min", "0.05"}, "LANE_ASYNC_OK=1"); !strings.Contains(allowed.stdout,
		"settled: done") {
		t.Error(allowed)
	}
	codex := f.inAsyncList("sh", []string{"wait", "lane-b", "--no-detach", "--timeout-min", "0.05"}, "CODEX_THREAD_ID=thread-1")
	queued := false
	for _, line := range f.lines() {
		queued = queued || strings.HasPrefix(line, "codex queue --thread thread-1")
	}
	if codex.code != 0 || !queued {
		t.Error(codex)
	}
	if plain := f.lane([]string{"wait", "lane-b", "--foreground", "--timeout-min", "0.05"}); !strings.Contains(plain.stdout, "settled: done") {
		t.Error(plain)
	}
}

func TestWithoutAResultFileOrTheEventBusOnlyTheSettleEndsTheWait(t *testing.T) {
	f := newHerdrCLIFixture(t)
	done := f.lane([]string{"send", "lane-z", "go", "--foreground", "--timeout-min", "1"})
	if !strings.Contains(done.stdout, "settled: done") || !strings.Contains(f.log("lane-z"), "no Herdr events") ||
		!strings.Contains(f.log("lane-z"), "checkpoints are not watched") {
		t.Errorf("%s\n%s", done, f.log("lane-z"))
	}
}

func TestAPromptCallKilledPastItsBoundIsUnconfirmedAndARefusalSentNothing(t *testing.T) {
	saved := submitState
	t.Cleanup(func() { submitState = saved })
	backend := &HerdrBackend{}
	submitState = func(...string) (string, string) { return "", "herdr_unresponsive" }
	failure, note, shown := backend.Submit("lane-a", "do it")
	if note != "" || shown != "unconfirmed" || failure == nil || !strings.Contains(*failure, "(herdr_unresponsive)") ||
		!strings.Contains(*failure, "it may still have been delivered") {
		t.Errorf("%v %q %q", failure, note, shown)
	}
	for _, refused := range []string{"agent_not_found", "agent_blocked"} {
		submitState = func(...string) (string, string) { return "", refused }
		failure, _, shown := backend.Submit("lane-a", "do it")
		if shown != "" || failure == nil || *failure == "" {
			t.Errorf("%s: %v %q", refused, failure, shown)
		}
	}
}
