package lane

// tools/mux/tests/lane/test_lane_reroute.py, part 2: the restart's backend, quota's help, and the start-time walk and
// reroute on Rex.

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tests/gokit"
)

// allowance is test_lane_fallback.py's ALLOWANCE: Google AI Ultra's monthly allowance with its reset time.
const allowance = "429 You've reached your monthly Google AI Ultra allowance in third-party apps. Resets in 5h 18m. " +
	"Learn more: https://ai.dev/connect"

// TestTheRestartRunsOnTheLaunchersBackendNeverTheClosedRecords: the restart (closing the lane, then starting it again)
// starts on the launcher's backend, never the one the close's record set (the Python test drives reroute() with its
// collaborators stubbed; here its restart, the step the property is about).
func TestTheRestartRunsOnTheLaunchersBackendNeverTheClosedRecords(t *testing.T) {
	stateDirFixture(t)
	savedClose, savedStart := rerouteClose, rerouteStart
	t.Cleanup(func() { rerouteClose, rerouteStart = savedClose, savedStart })
	var seen []string
	rerouteClose = func(CloseArgs) (int, error) { Backend = "rex"; return 0, nil } // what close leaves behind (a Rex record)
	rerouteStart = func(*parsed, *StartArgs) (int, error) { seen = append(seen, Backend); return 5, nil }
	Backend = ""
	record := jsonObject(map[string]any{"pane_id": "w1:p2", "role": "review", "cwd": t.TempDir()})
	code, err := buildParser().restart("rev-b", record, nil, &StartArgs{}, []string{"start", "rev-b"}, "limit")
	if err != nil || code != 5 || len(seen) != 1 || seen[0] != "" {
		t.Errorf("%d %v %q", code, err, seen)
	}
}

func TestQuotaHelpNamesEveryMarkerSource(t *testing.T) {
	osTest(t, "it starts a real child process (runProgram)")
	tmp := t.TempDir()
	bin := t.TempDir()
	laneBin := installLane(t, bin)
	shown := runProgram(t, laneBin, []string{"quota", "--help"}, []string{"PATH=" + os.Getenv("PATH"), "HOME=" + tmp,
		"XDG_STATE_HOME=" + tmp, "XDG_CONFIG_HOME=" + tmp, testChildEnv + "=1", backendEnv + "=", gokit.TestHome + "=" + os.Getenv(gokit.TestHome)})
	flat := strings.Join(strings.Fields(shown.stdout), " ")
	if shown.code != 0 || !strings.Contains(flat, "`quota` lists each marker's source (wait, watch, start or mark; structured or screen)") {
		t.Error(shown)
	}
}

type startupQuotaRex struct{ *rexFixture }

func newStartupQuotaRex(t *testing.T) *startupQuotaRex {
	f := newRexFixture(t)
	os.MkdirAll(f.home+"/.config/loomux", 0o755)
	os.WriteFile(f.home+"/.config/loomux/routing.toml", []byte(reviewChain2), 0o644)
	return &startupQuotaRex{f}
}

func (s *startupQuotaRex) markers() []map[string]any {
	found, _ := filepath.Glob(s.lanes + "/.quota/*.json")
	var rows []map[string]any
	for _, path := range found {
		row := map[string]any{}
		json.Unmarshal([]byte(fileText(path)), &row)
		rows = append(rows, row)
	}
	return rows
}

func (s *startupQuotaRex) laneBlocks() []string {
	var blocks []string
	for block, data := range s.rexState()["blocks"].(map[string]any) {
		if data.(map[string]any)["label"] != "coordinator" {
			blocks = append(blocks, block)
		}
	}
	return blocks
}

func TestAStructuredQuotaErrorAtStartupRollsBackKeepsTheWorktreeAndWalksOn(t *testing.T) {
	s := newStartupQuotaRex(t)
	writeScript(t, s.bin+"/wt", fakeWT)
	repo := s.tmp + "/repo"
	gitIn(t, "init", "-q", repo)
	tree := s.tmp + "/wt-feat-x"
	done := s.lane([]string{"start", "rev-x", "--role", "review", "--author", "other", "--cwd", repo, "--wt-branch", "feat/x"}, "FAKE_AGENT_MODE=idle",
		"FAKE_AGENT_MODE_PI=start-error", "FAKE_START_TEXT="+allowance, "FAKE_WT_DIR="+s.tmp, "FAKE_LOG="+s.tmp+"/wt.log")
	if done.code != 0 || !strings.Contains(done.stdout, "rev-x: pi/google-ai-ultra/gemini-4-neon came up on a quota or credit error before any "+
		"prompt: rolled back (no pane, no record; its worktree "+tree+" is kept)") || !strings.Contains(done.stdout, "FALLBACK: role review: pi / "+
		"google-ai-ultra/gemini-4-neon / high -> route 2/2 agy / gemini-4-neon-high: skipped pi / google-ai-ultra/gemini-4-neon / high (startup "+
		"quota error: pi/google-ai-ultra/gemini-4-neon reports Google AI Ultra allowance") {
		t.Fatal(done, s.startEvidence("rev-x"))
	}
	record := s.record("rev-x")
	markers := s.markers()
	if record["kind"] != "agy" || record["cwd"] != tree || record["branch"] != "feat/x" || record["route"].(map[string]any)["index"] != 2.0 ||
		!isDir(tree) || strings.Join(s.laneBlocks(), ",") != record["pane_id"] || len(markers) != 1 ||
		markers[0]["key"] != "pi/google-ai-ultra/gemini-4-neon" || markers[0]["source"] != "start" || markers[0]["origin"] != "structured" ||
		markers[0]["until"] != nil { // its "Resets in 5h 18m" is no listed template: until cleared (#510 round 3)
		t.Errorf("%v %v", record, markers)
	}
}

func TestASilentHarnessOnItsQuotaBannerPinnedStopsRolledBack(t *testing.T) {
	s := newStartupQuotaRex(t)
	done := s.lane([]string{"start", "rev-y", "--role", "review", "--author", "other", "--route", "2", "--cwd", s.cwd}, "FAKE_AGENT_MODE=idle",
		"FAKE_AGENT_MODE_AGY=start-banner", "FAKE_START_TEXT="+agyBanner)
	markers := s.markers()
	if done.code != 1 || !strings.Contains(done.stderr, "rev-y: "+agyKey+" came up on a quota or credit error before any prompt: rolled back "+
		"(no pane, no record)") || exists(s.lanes+"/rev-y/.meta/lane.json") || strings.Contains(done.stdout, "FALLBACK") ||
		len(s.laneBlocks()) != 0 || len(markers) != 1 || markers[0]["key"] != agyKey || markers[0]["source"] != "start" ||
		markers[0]["origin"] != "screen" || math.Abs(markers[0]["until"].(float64)-(float64(time.Now().Unix())+34*3600+46*60+5)) > 120 {
		t.Error(done, markers)
	}
}

func TestAMeteredEntryRolledBackAtStartupPrintsNoBillingLine(t *testing.T) {
	s := newStartupQuotaRex(t)
	// Entry 2 is metered too: no subscription entry follows a metered one. Its own billing line is the only one.
	listed := billingListed + strings.ReplaceAll(billingListed, "model-a", "model-b")
	os.WriteFile(s.home+"/.config/loomux/routing.toml", []byte(billingChain("listed", listed, "pi openrouter-alt/openai/model-a",
		"pi openrouter-alt/openai/model-b")), 0o644)
	done := s.lane([]string{"start", "rev-m", "--role", "review", "--author", "other", "--cwd", s.cwd}, "FAKE_AGENT_MODE=idle", "FAKE_AGENT_MODE_PI=start-error",
		"FAKE_START_MODEL=openrouter-alt/openai/model-a", "FAKE_START_TEXT="+allowance)
	line := fallbackLine(done.stdout)
	if done.code != 0 || !strings.Contains(done.stdout, "rev-m: pi/openrouter-alt/openai/model-a came up on a quota or credit error before any "+
		"prompt: rolled back") || strings.Count(done.stdout, "billing:") != 1 ||
		!strings.Contains(done.stdout, "billing: metered route pi openrouter-alt/openai/model-b ") ||
		!strings.Contains(line, "-> route 2/2 pi / openrouter-alt/openai/model-b: "+
			"skipped pi / openrouter-alt/openai/model-a (startup quota error: ") || s.record("rev-m")["model"] != "openrouter-alt/openai/model-b" {
		t.Error(done, s.startEvidence("rev-m"))
	}
}

func TestRerouteOnRexRestartsAFailedLaneOnItsNextRouteWithItsBrief(t *testing.T) {
	s := newStartupQuotaRex(t)
	if started := s.lane([]string{"start", "rev-p", "--role", "review", "--author", "other", "--cwd", s.cwd}, "FAKE_AGENT_MODE=idle"); started.code != 0 {
		t.Fatal(started, s.startEvidence("rev-p"))
	}
	old := s.record("rev-p")
	task := s.tmp + "/task.md"
	os.WriteFile(task, []byte(rerouteTask), 0o644)
	if brief := s.lane([]string{"brief", "rev-p", "--task", task, "--read-only"}); brief.code != 0 {
		t.Fatal(brief)
	}
	s.nameResult("rev-p", s.record("rev-p")["brief_result"].(string))
	if failed := s.lane([]string{"send", "rev-p", "error:" + allowance, "--timeout-min", "1"}); !strings.Contains(failed.stdout,
		"Recovery, never automatic: lane reroute rev-p (") {
		t.Fatal(failed)
	}
	done := s.lane([]string{"reroute", "rev-p"}, "FAKE_AGENT_MODE=idle")
	if done.code != 0 {
		t.Fatal(done, s.startEvidence("rev-p"))
	}
	record := s.record("rev-p")
	block := record["pane_id"].(string)
	if _, still := s.rexState()["blocks"].(map[string]any)[old["pane_id"].(string)]; record["kind"] != "agy" ||
		record["route"].(map[string]any)["index"] != 2.0 || still {
		t.Fatal(record)
	}
	if !waitUntil(15*time.Second, func() bool {
		return strings.Contains(s.screen(block), "The previous lane rev-p stopped on its route's quota")
	}) ||
		!strings.Contains(s.screen(block), "> You are a delegated root") || strings.Contains(s.screen(block), "git status") {
		t.Error(s.screen(block))
	}
}

// A restart's kept brief reserves its result name under the records lock, atomic with the ownership check, so a close
// that archives the lane between them cannot leave a recreated reservation behind (re-review #2 of PR #323).
func TestARestartReservesItsKeptResultNameUnderTheRecordsLock(t *testing.T) {
	s := newStartupQuotaRex(t)
	if started := s.lane([]string{"start", "rev-l", "--role", "review", "--author", "other", "--cwd", s.cwd}, "FAKE_AGENT_MODE=idle"); started.code != 0 {
		t.Fatal(started, s.startEvidence("rev-l"))
	}
	task := s.tmp + "/task.md"
	os.WriteFile(task, []byte(rerouteTask), 0o644)
	if brief := s.lane([]string{"brief", "rev-l", "--task", task, "--read-only"}); brief.code != 0 {
		t.Fatal(brief)
	}
	result := s.record("rev-l")["brief_result"].(string)
	s.nameResult("rev-l", result)
	if failed := s.lane([]string{"send", "rev-l", "error:" + allowance, "--timeout-min", "1"}); !strings.Contains(failed.stdout,
		"Recovery, never automatic: lane reroute rev-l (") {
		t.Fatal(failed)
	}
	probe := s.tmp + "/reserve-probe"
	if done := s.lane([]string{"reroute", "rev-l"}, "FAKE_AGENT_MODE=idle", reserveProbeEnv+"="+probe); done.code != 0 {
		t.Fatal(done, s.startEvidence("rev-l"))
	}
	if got := fileText(probe); got != "locked\n" || !exists(s.lanes+"/rev-l/.meta/reserved/"+filepath.Base(result)) {
		t.Fatalf("reservations %q (want one, under the records lock)", got)
	}
}

// jsonObject is a JSON object of fields (its keys sorted).
func jsonObject(fields map[string]any) *jsonvalue.Object {
	return jsonvalue.DecodeObject(jsonvalue.Dump(fields))
}

// A reroute whose restart rolls back at startup leaves no result reservation behind: the kept brief's result name is
// reserved only once the new start owns its record and runs (review B of PR #323).
func TestARerouteRolledBackAtStartupLeavesNoResultReservation(t *testing.T) {
	s := newStartupQuotaRex(t)
	if started := s.lane([]string{"start", "rev-q", "--role", "review", "--author", "other", "--cwd", s.cwd}, "FAKE_AGENT_MODE=idle"); started.code != 0 {
		t.Fatal(started, s.startEvidence("rev-q"))
	}
	task := s.tmp + "/task.md"
	os.WriteFile(task, []byte(rerouteTask), 0o644)
	if brief := s.lane([]string{"brief", "rev-q", "--task", task, "--read-only"}); brief.code != 0 {
		t.Fatal(brief)
	}
	s.nameResult("rev-q", s.record("rev-q")["brief_result"].(string))
	if failed := s.lane([]string{"send", "rev-q", "error:" + allowance, "--timeout-min", "1"}); !strings.Contains(failed.stdout,
		"Recovery, never automatic: lane reroute rev-q (") {
		t.Fatal(failed)
	}
	done := s.lane([]string{"reroute", "rev-q"}, "FAKE_AGENT_MODE=idle", "FAKE_AGENT_MODE_AGY=start-banner",
		"FAKE_START_TEXT="+agyBanner)
	if done.code == 0 || !strings.Contains(done.stdout, "rolled back (no pane, no record)") ||
		exists(s.lanes+"/rev-q/.meta/lane.json") {
		t.Fatal(done)
	}
	if reserved, _ := filepath.Glob(s.lanes + "/rev-q/.meta/reserved/*"); len(reserved) != 0 {
		t.Fatalf("a rolled-back start left reservations: %v", reserved)
	}
}
