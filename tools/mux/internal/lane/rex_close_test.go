package lane

// tools/mux/tests/lane/test_lane_rex_close.py: `lane close` on Rex, its wording and a Rex lane's mux-jobs.

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/mux/internal/pyjson"
)

func TestCloseClosesTheBlockAndReleasesTheGeneration(t *testing.T) {
	f := newRexFixture(t)
	record := f.start("lane-z", "claude", "idle")
	done := f.lane([]string{"close", "lane-z"})
	if done.code != 0 || !strings.Contains(done.stdout, "closed and released") || f.hasBlock(record["pane_id"].(string)) {
		t.Fatal(done)
	}
	archived := pyjson.ReadObject(filepath.Join(f.lanes, ".archive", "lane-z-"+record["generation"].(string), ".meta",
		"lane.json"))
	if archived.Value("generation") != record["generation"] || archived.Value("pane_id") != record["pane_id"] ||
		exists(f.lanes+"/lane-z/.meta/lane.json") {
		t.Errorf("archived %v", archived)
	}
	if again := f.lane([]string{"close", "lane-z"}); again.code == 0 || !strings.Contains(again.stdout, "not started by lane start") {
		t.Error(again)
	}
}

func TestCloseClosesAnotherLiveCoordinatorsLane(t *testing.T) {
	f := newRexFixture(t)
	record := f.start("lane-o", "claude", "idle")
	f.addBlock("block:77-other", "other")
	done := f.lane([]string{"close", "lane-o"}, "REX_BLOCK=block:77-other")
	if done.code != 0 || !strings.Contains(done.stdout, "closed and released") || f.hasBlock(record["pane_id"].(string)) {
		t.Error(done)
	}
}

func TestCloseAnExitedHarnessAndAnAlreadyClosedBlock(t *testing.T) {
	f := newRexFixture(t)
	record := f.start("lane-e", "claude", "idle")
	if sent := f.lane([]string{"send", "lane-e", "exit", "--no-wait"}); sent.code != 0 {
		t.Fatal(sent)
	}
	if done := f.lane([]string{"close", "lane-e"}); done.code != 0 || !strings.Contains(done.stdout, "closed and released") ||
		f.hasBlock(record["pane_id"].(string)) {
		t.Error(done)
	}
	record = f.start("lane-f", "claude", "idle")
	runProgram(t, f.bin+"/rex", []string{"block", "close", record["pane_id"].(string)}, f.env())
	if done := f.lane([]string{"close", "lane-f"}); done.code != 0 || exists(f.lanes+"/lane-f/.meta/lane.json") {
		t.Error(done)
	}
}

func TestAGoneBlockWithABlockCarryingItsLabelNamesRexsClose(t *testing.T) {
	f := newRexFixture(t)
	record := f.start("lane-l", "claude", "idle")
	runProgram(t, f.bin+"/rex", []string{"block", "close", record["pane_id"].(string)}, f.env())
	f.addBlock("block:78-label", "lane-l")
	done := f.lane([]string{"close", "lane-l"})
	both := done.stdout + done.stderr
	if done.code == 0 || !strings.Contains(both, "pane(s) block:78-label carry its label") ||
		!strings.Contains(both, "close it yourself (rex block close <id>)") || strings.Contains(both, "herdr pane close") ||
		!exists(f.lanes+"/lane-l/.meta/lane.json") {
		t.Error(done)
	}
}

func TestCloseRefusesAWorkingLane(t *testing.T) {
	f := newRexFixture(t)
	f.start("lane-k", "claude", "idle")
	if sent := f.lane([]string{"send", "lane-k", "work:30:" + f.tmp + "/result.md:RESULT: done", "--no-wait"}); sent.code != 0 {
		t.Fatal(sent)
	}
	if done := f.lane([]string{"close", "lane-k"}); done.code == 0 || !strings.Contains(done.stdout, "still working") {
		t.Error(done)
	}
}

func TestCloseForceClosesAWorkingLaneAndAnUnknownOneNeedsIt(t *testing.T) {
	f := newRexFixture(t)
	working := f.start("lane-k", "claude", "idle")
	block := working["pane_id"].(string)
	if sent := f.lane([]string{"send", "lane-k", "work:30:" + f.tmp + "/result.md:RESULT: done", "--no-wait"}); sent.code != 0 {
		t.Fatal(sent)
	}
	if refused := f.lane([]string{"close", "lane-k"}); refused.code == 0 || !strings.Contains(refused.stdout, "--force") ||
		!f.hasBlock(block) {
		t.Fatal(refused)
	}
	forced := f.lane([]string{"close", "lane-k", "--force"})
	if forced.code != 0 || !strings.Contains(forced.stdout, "closed and released (--force)") || f.hasBlock(block) ||
		!exists(f.lanes+"/.archive/lane-k-"+working["generation"].(string)) {
		t.Fatal(forced)
	}
	rows := usageRowsOf(f.lanes, "lane-k")
	if last := rows[len(rows)-1]; last.Value("ev") != "close" || last.Value("forced") != true {
		t.Errorf("last %v", last)
	}
	silent := f.start("lane-s", "codex", "silent")["pane_id"].(string)
	unknown := f.lane([]string{"close", "lane-s"})
	if unknown.code == 0 || !strings.Contains(unknown.stdout, "lane-s: its state is unknown") ||
		!strings.Contains(unknown.stdout, "--force") || !f.hasBlock(silent) {
		t.Fatal(unknown)
	}
	if closed := f.lane([]string{"close", "lane-s", "--force"}); closed.code != 0 || f.hasBlock(silent) {
		t.Error(closed)
	}
}

func TestRexPathsNameLaneAndRexNeverHerdr(t *testing.T) {
	f := newRexFixture(t)
	herdrWords := regexp.MustCompile(`Herdr lane|Herdr watch|Lane watch`)
	var outputs []string
	ran := func(args ...string) laneRun {
		done := f.lane(args)
		outputs = append(outputs, strings.Join(args, " ")+": "+done.stdout+done.stderr)
		return done
	}
	f.start("lane-n", "claude", "idle")
	sent := ran("send", "lane-n", "work:60:"+f.tmp+"/lane-n.md:RESULT: done", "--no-wait")
	if sent.code != 0 || !strings.Contains(sent.stdout,
		"Rex lane lane-n: sent (--no-wait). No wait is armed: lane wait lane-n, or lane watch.") {
		t.Fatal(sent)
	}
	if quiet := ran("watch", "lane-n", "--timeout-min", "0.02", "--foreground"); !strings.Contains(quiet.stdout,
		"Rex watch: no event from lane-n in 0.02 min. Inspect them (lane status)") {
		t.Error(quiet)
	}
	if refused := ran("close", "lane-n"); refused.code == 0 || !strings.Contains(refused.stdout+refused.stderr,
		"close it with lane close lane-n --wait") {
		t.Error(refused)
	}
	task := f.tmp + "/task.md"
	writeScript(t, task, "## Objective\nRead.\n\n## Acceptance\nA report.\n")
	briefed := ran("brief", "lane-n", "--task", task, "--read-only")
	if briefed.code != 0 || !strings.Contains(briefed.stdout, "next: lane send lane-n --brief") {
		t.Fatal(briefed)
	}
	text := fileText(strings.SplitN(strings.SplitN(briefed.stdout, "brief: ", 2)[1], "\n", 2)[0])
	if !strings.Contains(text, "run `lane checkpoint \"<text>\"`") {
		t.Error(text)
	}
	outputs = append(outputs, text)
	if index := ran("--help"); !strings.HasPrefix(index.stdout, "usage: lane ") ||
		!strings.Contains(index.stdout, "delegated Rex lanes") {
		t.Error(index)
	}
	if !strings.HasPrefix(ran("send", "--help").stdout, "usage: lane send ") {
		t.Error("send help")
	}
	everything := ran("help", "all").stdout
	for _, want := range []string{"  lane start  <name>", "== lane start",
		"Rex lane <lane>: CHECKPOINT <text> (still <state>); re-arm: lane wait <lane>", "lane/<lane>"} {
		if !strings.Contains(everything, want) {
			t.Errorf("help all lacks %q", want)
		}
	}
	ran("help")
	for _, output := range outputs {
		if herdrWords.MatchString(output) {
			t.Errorf("Herdr wording: %s", output)
		}
	}
	herdr := f.lane([]string{"--help"}, backendEnv+"=herdr", "MUX_BACKEND=herdr")
	if !strings.HasPrefix(herdr.stdout, "usage: lane ") || !strings.Contains(herdr.stdout, "delegated Herdr lanes") {
		t.Error(herdr)
	}
}

func TestCloseListsItsRunningJobWithTheRexStopCommandAndLeavesItRunning(t *testing.T) {
	f := newRexFixture(t)
	record := f.start("lane-j", "claude", "idle")
	pid := detachedSleep(t)
	writeJob(t, f.stateHome, "build", "lane-j", "running", "rex", pid, "", 60, map[string]any{"summary": "pnpm test"})
	writeJob(t, f.stateHome, "lint", "lane-j", "failed", "rex", 0, "", 60, nil)
	done := f.lane([]string{"close", "lane-j"})
	if done.code != 0 || !strings.Contains(done.stdout, "closed and released; its mux-job left running: build (running ") ||
		!strings.Contains(done.stdout, ", pnpm test; stop: MUX_BACKEND=rex mux-job stop build)") ||
		f.hasBlock(record["pane_id"].(string)) || !processAlive(pid) {
		t.Fatal(done)
	}
	for _, name := range []string{"build", "lint"} {
		if _, err := os.Stat(f.stateHome + "/mux-job/rex/" + name + ".json"); err != nil {
			t.Error(err)
		}
	}
	if exists(f.lanes + "/lane-j/jobs") {
		t.Error("a jobs directory")
	}
}
