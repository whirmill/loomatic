package lane

// tools/mux/tests/lane/test_lane_rex.py: start on Rex (the record, the runner, the lane marker, readiness, refusals).

import (
	"reflect"
	"strings"
	"testing"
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
	for index, word := range created {
		if word == "-s" && created[index+1] != rexSession {
			t.Errorf("session %v", created)
		}
	}
}
