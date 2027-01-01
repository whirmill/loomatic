package lane

// tools/mux/tests/lane/test_lane_rex.py: start on Rex (the record, the runner, the lane marker, readiness, refusals).

import (
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestStartRecordsARexLaneAndHoldsTheHarnessUntilItsRecord(t *testing.T) {
	f := newRexFixture(t)
	done := f.lane([]string{"start", "lane-a", "--kind", "claude", "--cwd", f.cwd}, "FAKE_AGENT_MODE=idle")
	if done.code != 0 {
		t.Fatalf("%s%s", done, f.startEvidence("lane-a"))
	}
	if !strings.Contains(done.stdout, "started lane-a") || strings.Contains(done.stdout, "the lane guard is not running") ||
		!strings.Contains(done.stdout, "lane brief lane-a") {
		t.Errorf("output: %s", done)
	}
	record := f.record("lane-a")
	if record["backend"] != "rex" || record["workspace_id"] != rexSession || record["coordinator"] != rexCaller {
		t.Errorf("record %v", record)
	}
	block, _ := record["pane_id"].(string)
	if !strings.HasPrefix(block, "block:") {
		t.Fatalf("pane %q", block)
	}
	state := f.rexState()
	if label := state["blocks"].(map[string]any)[block].(map[string]any)["label"]; label != "lane-a" {
		t.Errorf("block label %v", label)
	}
	var windows []any
	for _, window := range anyList(state["windows"]) {
		windows = append(windows, window.(map[string]any)["label"])
	}
	if !reflect.DeepEqual(windows, []any{"lane-a"}) {
		t.Errorf("windows %v", windows)
	}
	seen := f.agentEnv(block)
	if seen["LOOMATIC_LANE"] != "lane-a" || seen["LOOMATIC_LANE_GENERATION"] != record["generation"] ||
		len(anyList(seen["former_lane_keys"])) != 0 || seen["ENABLE_CLAUDEAI_MCP_SERVERS"] != "false" ||
		seen["record_before_start"] != true {
		t.Errorf("agent env %v", seen)
	}
	if argv := seen["argv"]; !reflect.DeepEqual(argv, []any{"--permission-mode", "bypassPermissions", "--no-chrome"}) {
		t.Errorf("argv %v", argv)
	}
	var created []string
	for _, call := range f.calls() {
		if len(call) >= 2 && call[0] == "window" && call[1] == "new" {
			created = call
			break
		}
	}
	if !contains(created, "--focus=false") || !contains(created, "--interactive") {
		t.Errorf("window new %v", created)
	}
	generations := 0 // the lane's marks once each, as open_lane's env dict holds them (review B of PR #323)
	for _, word := range created {
		if strings.HasPrefix(word, "LOOMATIC_LANE_GENERATION=") {
			generations++
		}
	}
	if generations != 1 {
		t.Errorf("window new passes the generation %d times: %v", generations, created)
	}
	for index, word := range created {
		if word == "-s" && created[index+1] != rexSession {
			t.Errorf("session %v", created)
		}
	}
}

func TestEveryHarnessKindRunsWithItsLaneMarker(t *testing.T) {
	f := newRexFixture(t)
	for _, kind := range []string{"claude", "codex", "pi", "agy"} {
		args := []string{"start", "lane-" + kind, "--kind", kind}
		if kind == "pi" {
			args = append(args, "--model", "openai-codex/gpt-6.2-sol")
		}
		done := f.lane(append(args, "--cwd", f.cwd, "--share-cwd"), "FAKE_AGENT_MODE=idle")
		if done.code != 0 {
			t.Fatalf("%s: %s", kind, done)
		}
		record := f.record("lane-" + kind)
		seen := f.agentEnv(record["pane_id"].(string))
		if seen["LOOMATIC_LANE"] != "lane-"+kind || seen["LOOMATIC_LANE_GENERATION"] != record["generation"] ||
			len(anyList(seen["former_lane_keys"])) != 0 || seen["LOOMATIC_LANE_SHIMS"] != nil {
			t.Errorf("%s: %v", kind, seen)
		}
		for _, value := range seen["git_config"].(map[string]any) {
			if strings.HasPrefix(value.(string), "hook.") {
				t.Errorf("%s: a hook in git's configuration: %v", kind, seen)
			}
		}
	}
}

func TestOpusNonCoordinatorStartPassesAutocompactAndRecordsItOnRex(t *testing.T) {
	f := newRexFixture(t)
	done := f.lane([]string{"start", "opus-rex", "--kind", "claude", "--model", "claude-opus-5-5", "--cwd", f.cwd})
	if done.code != 0 {
		t.Fatal(done)
	}
	record := f.record("opus-rex")
	var argv []string
	for _, item := range anyList(f.agentEnv(record["pane_id"].(string))["argv"]) {
		argv = append(argv, item.(string))
	}
	count, at := 0, -1
	for index, word := range argv {
		if word == "--autocompact" {
			count, at = count+1, index
		}
	}
	if count != 1 || argv[at+1] != "600k" || record["autocompact"] != "600k" {
		t.Errorf("argv %v record %v", argv, record["autocompact"])
	}
}

func newWindowCalls(f *rexFixture) [][]string {
	var opened [][]string
	for _, call := range f.calls() {
		if (len(call) >= 2 && call[0] == "window" && call[1] == "new") || (len(call) >= 1 && call[0] == "new") {
			opened = append(opened, call)
		}
	}
	return opened
}

func TestStartWorkspaceLabelResolvesToItsSessionIDOnRex(t *testing.T) {
	f := newRexFixture(t)
	other := "session:02-other"
	state := f.rexState()
	state["sessions"] = []any{map[string]any{"session_id": rexSession, "label": "test"},
		map[string]any{"session_id": other, "label": "other"}}
	f.writeJSON(f.state, state)
	done := f.lane([]string{"start", "lane-label", "--kind", "claude", "--cwd", f.cwd, "--workspace", "other"},
		"FAKE_AGENT_MODE=idle")
	if done.code != 0 {
		t.Fatal(done)
	}
	if f.record("lane-label")["workspace_id"] != other {
		t.Errorf("record %v", f.record("lane-label"))
	}
	opened := newWindowCalls(f)
	last := opened[len(opened)-1]
	for index, word := range last {
		if word == "-s" && last[index+1] != other {
			t.Errorf("opened in %v", last)
		}
	}
}

func TestStartWorkspaceUnknownLabelIsRefusedBeforeAnythingIsCreatedOnRex(t *testing.T) {
	f := newRexFixture(t)
	refused := f.lane([]string{"start", "lane-nowhere", "--kind", "claude", "--cwd", f.cwd, "--workspace", "nowhere"},
		"FAKE_AGENT_MODE=idle")
	if refused.code == 0 || !strings.Contains(refused.stderr, "--workspace nowhere: no Rex session has that ID or label") {
		t.Error(refused)
	}
	if len(newWindowCalls(f)) != 0 || exists(f.lanes+"/lane-nowhere") {
		t.Error("something was created")
	}
}

func TestTheRunnerStartsNothingWithoutItsRecord(t *testing.T) {
	f := newRexFixture(t)
	f.constants["mux_rex.lane_runner.START_READY_S"] = 0.3
	marker := f.tmp + "/ran"
	run := func(block string) laneRun {
		command := []string{"--as=" + RunnerEntry, "lane-z", "--generation", "abc", "--", "touch", marker}
		return runProgram(t, f.laneBin, command, f.env("REX_BLOCK="+block))
	}
	done := run("block:99")
	if done.code != 1 || !strings.Contains(done.stderr, "no start record of this lane") || exists(marker) {
		t.Errorf("no record: %s", done)
	}
	seed(t, f.lanes, map[string]string{"lane-z/.meta/lane.json": `{"generation": "other", "pane_id": "block:99"}`})
	if done := run("block:99"); done.code != 1 || exists(marker) {
		t.Errorf("another generation: %s", done)
	}
	seed(t, f.lanes, map[string]string{"lane-z/.meta/lane.json": `{"generation": "abc", "pane_id": "block:99"}`})
	if done := run("block:98"); done.code != 1 || exists(marker) {
		t.Errorf("another block: %s", done)
	}
}

func TestStatusShowsTheRecordedBranchWithNoExtraRexCall(t *testing.T) {
	f := newRexFixture(t)
	f.start("lane-b", "claude", "idle")
	before := len(f.calls())
	rows := jsonRows(t, f.lane([]string{"status", "--json"}).stdout)
	plainCalls := f.calls()[before:]
	if len(rows) != 1 || rows[0]["branch"] != nil || strings.Contains(f.lane([]string{"status"}).stdout, "  branch:") {
		t.Errorf("rows %v", rows)
	}
	record := f.record("lane-b")
	record["branch"] = "feat/b"
	f.writeJSON(f.lanes+"/lane-b/.meta/lane.json", record)
	before = len(f.calls())
	rows = jsonRows(t, f.lane([]string{"status", "--json"}).stdout)
	if rows[0]["branch"] != "feat/b" || !reflect.DeepEqual(f.calls()[before:], plainCalls) {
		t.Errorf("branch: rows %v calls %v, plain %v", rows, f.calls()[before:], plainCalls)
	}
	if !strings.Contains(f.lane([]string{"status"}).stdout, "  branch: feat/b") {
		t.Error("status text")
	}
}

func TestAHarnessThatReportsNothingIsReadyOnceItsScreenIsStill(t *testing.T) {
	f := newRexFixture(t)
	record := f.start("lane-s", "codex", "silent")
	if !strings.Contains(f.screen(record["pane_id"].(string)), "Ask Codex") {
		t.Error(f.screen(record["pane_id"].(string)))
	}
}

func TestAHarnessThatExitsAtStartupFailsTheStartAtOnce(t *testing.T) {
	f := newRexFixture(t)
	began := time.Now()
	done := f.lane([]string{"start", "lane-x", "--kind", "claude", "--cwd", f.cwd}, "FAKE_AGENT_MODE=crash")
	if time.Since(began) > 30*time.Second || done.code == 0 || !strings.Contains(done.stderr, "its claude exited at startup") {
		t.Errorf("%v %s", time.Since(began), done)
	}
}

func TestASlowLoginShellBeforeTheRunnerIsNoStartupExit(t *testing.T) {
	f := newRexFixture(t)
	done := f.lane([]string{"start", "lane-z", "--kind", "claude", "--cwd", f.cwd}, "FAKE_REX_SHELL_STARTUP_S=2.5")
	if done.code != 0 || f.record("lane-z")["kind"] != "claude" {
		t.Fatal(done)
	}
	began := time.Now()
	done = f.lane([]string{"start", "lane-c", "--kind", "claude", "--cwd", f.cwd}, "FAKE_AGENT_MODE=crash",
		"FAKE_REX_SHELL_STARTUP_S=2.5")
	if time.Since(began) > 40*time.Second || !strings.Contains(done.stderr, "its claude exited at startup") {
		t.Errorf("%v %s", time.Since(began), done)
	}
}

func TestAnOldDialogScrolledOffTheScreenDoesNotBlock(t *testing.T) {
	f := newRexFixture(t)
	f.start("lane-o", "codex", "scrolled")
	if rows := jsonRows(t, f.lane([]string{"status", "--json"}).stdout); rows[0]["state"] == "blocked" {
		t.Errorf("rows %v", rows)
	}
}

func TestAFailedBlockRenameClosesTheBlockItCreated(t *testing.T) {
	f := newRexFixture(t)
	wrapper := f.bin + "/rex-renames-fail"
	writeScript(t, wrapper, "#!/bin/sh\ncase \"$*\" in *\"block rename\"*) echo \"rename refused\" >&2; exit 1 ;; esac\n"+
		"exec \""+f.bin+"/rex\" \"$@\"\n")
	done := f.lane([]string{"start", "lane-n", "--kind", "claude", "--cwd", f.cwd}, "LANE_REX="+wrapper)
	if done.code == 0 {
		t.Fatal(done)
	}
	closes := 0
	for _, call := range f.calls() {
		if len(call) >= 2 && call[0] == "block" && call[1] == "close" {
			closes++
		}
	}
	blocks := f.rexState()["blocks"].(map[string]any)
	if len(newWindowCalls(f)) != 1 || closes != 1 || len(blocks) != 1 || blocks[rexCaller] == nil ||
		exists(f.lanes+"/lane-n/.meta/lane.json") {
		t.Errorf("calls %v blocks %v", f.calls(), blocks)
	}
}

func TestAFailedScreenReadIsUnreadable(t *testing.T) {
	f := newRexFixture(t)
	wrapper := f.bin + "/rex-capture-fails"
	writeScript(t, wrapper, "#!/bin/sh\ncase \"$*\" in *capture*) echo '{\"error\":\"no block high on Opus\"}'; exit 1 ;; "+
		"esac\nexec \""+f.bin+"/rex\" \"$@\"\n")
	done := f.lane([]string{"start", "lane-u", "--kind", "claude", "--cwd", f.cwd}, "LANE_REX="+wrapper)
	if done.code != 0 || !strings.Contains(done.stdout, "model: screen not readable") {
		t.Error(done)
	}
}

func TestARoleAndAWtBranchStartOnRex(t *testing.T) {
	f := newRexFixture(t)
	config := f.tmp + "/config"
	seed(t, config, map[string]string{"loomux/routing.toml": "[roles.writer]\nclass = \"write\"\nkind = \"claude\"\nmodel = \"claude-opus-5-5\"\n" +
		"effort = \"high\"\n"})
	done := f.lane([]string{"start", "lane-w", "--role", "writer", "--cwd", f.cwd}, "FAKE_AGENT_MODE=idle",
		"XDG_CONFIG_HOME="+config)
	if done.code != 0 || !strings.Contains(done.stdout, "role writer: claude / claude-opus-5-5 / high") {
		t.Fatalf("%s%s", done, f.startEvidence("lane-w"))
	}
	record := f.record("lane-w")
	if record["kind"] != "claude" || record["model"] != "claude-opus-5-5" || record["effort"] != "high" ||
		record["role"] != "writer" {
		t.Errorf("record %v", record)
	}
	argv := anyList(f.agentEnv(record["pane_id"].(string))["argv"])
	if !reflect.DeepEqual(argv[len(argv)-4:], []any{"--model", "claude-opus-5-5", "--effort", "high"}) {
		t.Errorf("argv %v", argv)
	}
	writeScript(t, f.bin+"/wt", fakeWT)
	repo := f.tmp + "/repo"
	gitIn(t, "init", "-q", repo)
	wt := []string{"FAKE_WT_DIR=" + f.tmp, "FAKE_LOG=" + f.tmp + "/wt.log", "FAKE_AGENT_MODE=idle"}
	first := f.lane([]string{"start", "lane-t", "--kind", "claude", "--cwd", repo, "--wt-branch", "feat/x"}, wt...)
	tree := f.tmp + "/wt-feat-x"
	if first.code != 0 || !strings.Contains(first.stdout, "worktree: created feat/x at "+tree) {
		t.Fatalf("%s%s", first, f.startEvidence("lane-t"))
	}
	if f.record("lane-t")["cwd"] != tree || f.record("lane-t")["branch"] != "feat/x" {
		t.Errorf("record %v", f.record("lane-t"))
	}
	second := f.lane([]string{"start", "lane-t2", "--kind", "claude", "--cwd", repo, "--wt-branch", "feat/x"}, wt...)
	if second.code == 0 || !strings.Contains(second.stderr, "lane lane-t already works in "+tree+": one writer per worktree") ||
		exists(f.lanes+"/lane-t2/.meta/lane.json") {
		t.Error(second)
	}
}

func TestOptionHelpNamesEachLaunchersOwnMultiplexer(t *testing.T) {
	f := newRexFixture(t)
	flat := func(text string) string { return strings.Join(strings.Fields(text), " ") }
	rex := flat(f.lane([]string{"start", "--help"}).stdout)
	if !strings.Contains(rex, "--machine MACHINE a Rex host (rex hosts)") || strings.Contains(rex, "Herdr machine") {
		t.Error(rex)
	}
	herdr := flat(f.lane([]string{"start", "--help"}, "LOOMUX_BACKEND=herdr").stdout)
	if !strings.Contains(herdr, "--machine MACHINE a saved Herdr machine (herdr machine list)") {
		t.Error(herdr)
	}
	for _, command := range []string{"send", "wait"} {
		shown := flat(f.lane([]string{command, "--help"}).stdout)
		if !strings.Contains(shown, "lane lane name (or pane ID)") || strings.Contains(shown, "Herdr agent") {
			t.Error(shown)
		}
	}
	if strings.Contains(flat(f.lane([]string{"read", "--help"}).stdout), "default: Herdr's") {
		t.Error("read help")
	}
}

func TestLaneGuardIsRetiredAndNamesHowToStopALeftover(t *testing.T) {
	f := newRexFixture(t)
	for _, extra := range [][]string{nil, {"--status"}} {
		done := f.lane(append([]string{"guard"}, extra...))
		if done.code != 2 || !strings.Contains(done.stderr, "`lane guard` is retired") ||
			!strings.Contains(done.stderr, "loomux-service stop lane-guard") || strings.Contains(done.stderr, "panic") {
			t.Error(done)
		}
	}
	if len(f.calls()) != 0 || exists(f.stateHome+"/lane-guard") {
		t.Errorf("calls %v", f.calls())
	}
}

func TestStartRefusalsOnRex(t *testing.T) {
	f := newRexFixture(t)
	done := f.lane([]string{"start", "lane-m", "--kind", "claude", "--cwd", f.cwd, "--machine", "far"})
	if done.code == 0 || !strings.Contains(done.stderr, "no Rex host 'far' (rex hosts)") {
		t.Error(done)
	}
	missing := f.tmp + "/missing"
	if done := f.lane([]string{"start", "lane-d", "--kind", "claude", "--cwd", missing}); done.code == 0 ||
		!strings.Contains(done.stderr, missing) {
		t.Error(done)
	}
	file := f.tmp + "/a-file"
	writeScript(t, file, "")
	if done := f.lane([]string{"start", "lane-f", "--kind", "claude", "--cwd", file}); done.code == 0 ||
		!strings.Contains(done.stderr, "not a directory") {
		t.Error(done)
	}
	if len(newWindowCalls(f)) != 0 {
		t.Error("a window for a refused start")
	}
}

func TestRexLaneBriefNamesLaneHeavy(t *testing.T) {
	f := newRexFixture(t)
	f.start("brief-rex", "claude", "idle")
	task := f.tmp + "/task.md"
	writeScript(t, task, "## Objective\nCheck brief.\n\n## Acceptance\nDone.\n")
	if done := f.lane([]string{"brief", "brief-rex", "--task", task, "--read-only"}); done.code != 0 {
		t.Fatal(done)
	}
	text, _ := os.ReadFile(f.record("brief-rex")["brief"].(string))
	if !strings.Contains(strings.Join(strings.Fields(string(text)), " "), "as `lane-heavy <command>`") {
		t.Error(string(text))
	}
}
