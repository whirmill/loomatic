package lane

// tools/mux/tests/lane/test_lane_watch_wakes.py, part 2: the same on Rex, and the docs, brief and help naming the
// checkpoint kinds.

import (
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

func rexWatchConstants(t *testing.T) string {
	environ, _ := gokit.Constants(nil, map[string]any{"mux_lane.config.CHECKPOINT_BACKSTOP_S": 0.1, "mux_lane.config.WATCH_POLL_S": 0.1})
	value, _ := gokit.Lookup(environ, gokit.TestConstants)
	return gokit.TestConstants + "=" + value
}

func (f *rexFixture) checkpointIn(lane, block string, args ...string) laneRun {
	return f.lane(append([]string{"checkpoint"}, args...), "REX_BLOCK="+block, "LOOMATIC_LANE="+lane, "CLAUDE_CODE_SESSION_ID=lane-session")
}

func TestRexCheckpointKindRecordsAndValidates(t *testing.T) {
	f := newRexFixture(t)
	block := f.start("lane-r", "claude", "idle")["pane_id"].(string)
	log := f.lanes + "/lane-r/.meta/checkpoints"
	for _, test := range [][2]string{{"summary", "rex step 1"}, {"question", "rex choice?"}, {"alert", "rex failure"}} {
		done := f.checkpointIn("lane-r", block, "--kind", test[0], test[1])
		if entry := lastCheckpoint(t, log); done.code != 0 || entry["kind"] != test[0] || entry["text"] != test[1] {
			t.Fatal(done, entry)
		}
	}
	done := f.checkpointIn("lane-r", block, "rex default")
	if entry := lastCheckpoint(t, log); done.code != 0 || entry["text"] != "rex default" || (entry["kind"] != nil && entry["kind"] != "summary") {
		t.Fatal(done, entry)
	}
	if bad := f.checkpointIn("lane-r", block, "--kind", "bogus", "nope"); bad.code != 2 {
		t.Error(bad)
	}
}

func TestRexEveryOutcomeWakesAWatchAtOnce(t *testing.T) {
	f := newRexFixture(t)
	const atOnce = 60 * time.Second // a bound that is the behavior under test (#506): each outcome wakes the watch
	quick := rexWatchConstants(t)
	within := func(began time.Time) {
		if time.Since(began) >= atOnce {
			t.Errorf("not at once: %v", time.Since(began))
		}
	}
	blockA := f.start("lane-a", "claude", "idle")["pane_id"].(string)
	blockB := f.start("lane-b", "claude", "idle")["pane_id"].(string)
	for _, name := range []string{"lane-a", "lane-b"} {
		path := f.tmp + "/" + name + ".md"
		held := "hold:" + f.tmp + "/" + name + ".working:" + f.tmp + "/" + name + ".gate:" + path + ":RESULT: done"
		f.nameResult(name, path)
		if sent := f.lane([]string{"send", name, held, "--no-wait"}); sent.code != 0 {
			t.Fatal(sent)
		}
	}
	watchFor := func(lane, block string, args ...string) laneRun {
		watch := f.spawn([]string{"watch", "lane-a", "lane-b", "--foreground", "--timeout-min", "5"}, quick)
		armed(t, watch, f.lanes, "lane-a")
		began := time.Now()
		if done := f.checkpointIn(lane, block, args...); done.code != 0 {
			t.Fatal(done)
		}
		done := watch.wait(t, 120*time.Second)
		within(began)
		return done
	}
	if done := watchFor("lane-a", blockA, "--kind", "summary", "rex summary"); done.code != 4 || !strings.Contains(done.stdout, "rex summary") ||
		!strings.Contains(done.stdout, "Summary (1 event):") {
		t.Fatal(done)
	}
	if done := watchFor("lane-b", blockB, "--kind", "question", "rex urgent question"); done.code != 4 || !strings.Contains(done.stdout, "rex urgent question") {
		t.Fatal(done)
	}
	if done := watchFor("lane-a", blockA, "--kind", "alert", "rex urgent alert"); done.code != 4 || !strings.Contains(done.stdout, "rex urgent alert") {
		t.Fatal(done)
	}
	settle := func(name, prompt, want, kind string) {
		t.Helper()
		f.start(name, kind, "idle")
		f.nameResult(name, f.tmp+"/"+name+".md")
		if sent := f.lane([]string{"send", name, prompt, "--no-wait"}); sent.code != 0 {
			t.Fatal(sent)
		}
		began := time.Now()
		done := f.lane([]string{"watch", name, "lane-b", "--foreground", "--timeout-min", "5"})
		if done.code != 0 || !strings.Contains(done.stdout, want) {
			t.Fatalf("%s: %s", name, done)
		}
		within(began)
	}
	settle("lane-blk", "block:Allow rm -rf build?", "Allow rm -rf build?", "claude")
	settle("lane-res", "work:0.2:"+f.tmp+"/lane-res.md:RESULT: done", "ends with 'RESULT: done'", "claude")
	if started := f.lane([]string{"start", "lane-fail", "--kind", "pi", "--model", "openai-codex/gpt-6.1-sol", "--cwd", f.cwd},
		"FAKE_AGENT_MODE=idle"); started.code != 0 {
		t.Fatal(started, f.startEvidence("lane-fail"))
	}
	f.nameResult("lane-fail", f.tmp+"/fail.md")
	f.lane([]string{"send", "lane-fail", "error:insufficient balance", "--no-wait"})
	began := time.Now()
	if failed := f.lane([]string{"watch", "lane-fail", "lane-b", "--foreground", "--timeout-min", "5"}); failed.code != 0 ||
		!strings.Contains(failed.stdout, "settled on a harness error") || !strings.Contains(failed.stdout, "insufficient balance") {
		t.Fatal(failed)
	}
	within(began)
	settle("lane-gone", "exit", "no agent in its pane", "claude")
}

func TestStandingRulesTellLanesWhenToUseQuestionAndAlert(t *testing.T) {
	for _, word := range []string{"lane checkpoint", "--kind", "question", "alert"} {
		if !strings.Contains(StandingRules, word) {
			t.Error(word)
		}
	}
}

func TestWatchAndCheckpointHelpDocumentKindsAndNoBatching(t *testing.T) {
	osTest(t, "it starts a real child process (runProgram)")
	bin := t.TempDir()
	laneBin := installLane(t, bin)
	environ := gokit.Env(t, "HERDR_ENV=1", testChildEnv+"=1", backendEnv+"=")
	help := runProgram(t, laneBin, []string{"watch", "--help"}, environ)
	if help.code != 0 || strings.Contains(help.stdout, "--coalesce-s") || strings.Contains(help.stdout, "LANE_WATCH_COALESCE_S") ||
		!regexp.MustCompile(`at\s+once`).MatchString(help.stdout) {
		t.Fatal(help)
	}
	help = runProgram(t, laneBin, []string{"checkpoint", "--help"}, environ)
	if help.code != 0 || !strings.Contains(help.stdout, "--kind") {
		t.Fatal(help)
	}
	for _, kind := range []string{"summary", "question", "alert"} {
		if !strings.Contains(help.stdout, kind) {
			t.Error(kind)
		}
	}
}

func TestDocsOrchestrationDocumentsCheckpointKindsAndNoBatching(t *testing.T) {
	data, err := os.ReadFile(gokit.RepoPath(t, "docs/orchestration.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, kind := range []string{"summary", "question", "alert"} {
		if !strings.Contains(text, "`"+kind+"`") {
			t.Error(kind)
		}
	}
	if !regexp.MustCompile(`every kind wakes the (wait|coordinator) at once`).MatchString(text) || strings.Contains(text, "LANE_WATCH_COALESCE_S") ||
		strings.Contains(text, "--coalesce-s N") {
		t.Error("batching named")
	}
}
