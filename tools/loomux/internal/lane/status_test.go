package lane

// tools/mux/tests/lane/test_lane_status.py: lane status (with the caller's own pane), read and checkpoint.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func (l *lifecycle) statusRows(env ...string) map[string]map[string]any {
	return rowsByLane(l.t, l.lane([]string{"status", "--json"}, env...).stdout)
}

func TestStatusNamesYourOwnPaneBySessionNotTheInheritedPaneID(t *testing.T) {
	l := newLifecycle(t)
	own := "own pane: w1:p1  tab w1:t1  workspace w1  label coordinator"
	if done := l.lane([]string{"status"}); done.code != 0 || strings.Split(done.stdout, "\n")[0] != own {
		t.Fatal(done)
	}
	if agy := l.lane([]string{"status"}, "CLAUDE_CODE_SESSION_ID=", "ANTIGRAVITY_CONVERSATION_ID=own-session"); strings.Split(agy.stdout, "\n")[0] != own {
		t.Fatal(agy)
	}
	if asJSON := l.lane([]string{"status", "--json"}); strings.TrimSpace(asJSON.stdout) != "[]" ||
		!strings.Contains(asJSON.stderr, "own pane: w1:p1  tab w1:t1") {
		t.Fatal(asJSON)
	}
	lost := l.lane([]string{"status"}, "CLAUDE_CODE_SESSION_ID=other", "HERDR_PANE_ID=w9:p9")
	if lost.code != 0 || !strings.HasPrefix(lost.stdout, "own pane: unknown (cannot find your own Herdr pane") ||
		!strings.Contains(strings.Split(lost.stdout, "\n")[0], "Pass --workspace") {
		t.Error(lost)
	}
}

func TestAFlatRecordFromThePreviousLayoutIsNamedNotRead(t *testing.T) {
	l := newLifecycle(t)
	lanes := l.lanes()
	os.MkdirAll(lanes, 0o755)
	writeJSONFile(t, lanes+"/lane-old.lane", map[string]any{"pane_id": "w1:p5", "coordinator": "w1:p1", "kind": "claude", "cwd": l.cwd,
		"backend": "herdr", "generation": strings.Repeat("0", 16), "started": 1.0})
	writeJSONFile(t, lanes+"/lane-far.forward", map[string]any{"machine": "box2", "pane_id": "w1:p6", "target": "box2"})
	asJSON := l.lane([]string{"status", "--all", "--json"})
	if asJSON.code != 0 || strings.TrimSpace(asJSON.stdout) != "[]" || !strings.Contains(asJSON.stderr, "warning: lane-far.forward, lane-old.lane in ") ||
		!strings.Contains(asJSON.stderr, "never read by this version: close that lane with the previous version, or remove the file") {
		t.Fatal(asJSON)
	}
	if shown := l.lane([]string{"status", "--all"}); !strings.Contains(shown.stdout, "lane-old.lane") || strings.Contains(shown.stdout, "lane-old  w1:p5") {
		t.Fatal(shown)
	}
	if refused := l.start("lane-old", l.cwdArgs("claude")); refused.code != 1 || !strings.Contains(refused.stderr, "lane-old: lane-old.lane in ") ||
		len(l.callsOf("tab create")) != 0 {
		t.Fatal(refused)
	}
	for _, test := range [][2]string{{"lane-old", "lane-old.lane"}, {"lane-far", "lane-far.forward"}} {
		early := l.start(test[0], []string{"--kind", "claude", "--cwd", l.base + "/absent", "--workspace", "no-such-workspace"})
		lines := strings.Split(strings.TrimSpace(early.stderr), "\n")
		if early.code != 1 || lines[len(lines)-1] != "lane start: "+test[0]+": "+test[1]+" in "+lanes+": a lane record of the previous "+
			"layout (before one directory per lane), never read by this version: close that lane with the previous version, or remove the file" {
			t.Errorf("%s: %s", test[0], early)
		}
	}
	if len(l.callsOf("tab create")) != 0 {
		t.Fatal("a tab")
	}
	if started := l.start("lane-new", l.cwdArgs("claude")); started.code != 0 || !isFile(lanes+"/lane-new/.meta/lane.json") ||
		exists(lanes+"/lane-new.lane") || !strings.Contains(fileText(lanes+"/lane-old.lane"), `"pane_id": "w1:p5"`) {
		t.Error(started)
	}
}

func TestAnUnknownOwnPaneExplainsTheRecovery(t *testing.T) {
	l := newLifecycle(t)
	lost := []string{"CLAUDE_CODE_SESSION_ID=other", "HERDR_PANE_ID=w9:p9"}
	if done := l.start("lane-u", l.cwdArgs("claude"), lost...); done.code != 1 || !strings.Contains(done.stderr, "Pass --workspace") ||
		len(l.callsOf("tab create")) != 0 {
		t.Fatal(done)
	}
	if explicit := l.start("lane-u", l.cwdArgs("claude", "--workspace", "w1"), lost...); explicit.code != 0 {
		t.Error(explicit)
	}
}

func TestStatusOfALaneOnAnUnreachableLocalHerdrNamesHerdrStatus(t *testing.T) {
	l := newLifecycle(t)
	if started := l.start("lane-s", l.cwdArgs("claude")); started.code != 0 {
		t.Fatal(started)
	}
	l.wrapHerdr("if [ -n \"$FAKE_DOWN\" ]; then echo '{\"error\":{\"code\":\"server_unreachable\"}}' >&2; exit 1; fi\n")
	rows := jsonRows(t, l.lane([]string{"status", "--all", "--json"}, "FAKE_DOWN=1").stdout)
	if len(rows) != 1 || rows[0]["lane"] != "lane-s" || rows[0]["state"] != "unknown: Herdr not reachable (herdr status)" {
		t.Errorf("%v", rows)
	}
}

func TestStatusListsOwnWorkspaceLanesWithStateAndResult(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-s", l.cwdArgs("claude"))
	l.start("lane-o", l.cwdArgs("codex", "--workspace", "w2"), "CLAUDE_CODE_SESSION_ID=other", "HERDR_PANE_ID=w9:p9")
	l.start("lane-g", l.cwdArgs("pi", "--model", "openai-codex/gpt-6.1-sol"))
	l.nameResult("lane-s", l.resultFile("RESULT: done\n"))
	l.lane([]string{"wait", "lane-s"})
	state := map[string]any{}
	json.Unmarshal([]byte(fileText(l.state)), &state)
	var kept []any
	for _, item := range anyList(state["panes"]) {
		if item.(map[string]any)["agent"] != "lane-g" {
			kept = append(kept, item)
		}
	}
	state["panes"] = kept
	writeJSONFile(t, l.state, state)
	rows := l.statusRows()
	if keysOf(rows) != "lane-g,lane-s" || rows["lane-s"]["state"] != "idle" || rows["lane-s"]["result"] != "RESULT: done" ||
		rows["lane-s"]["wait_armed"] != false || !strings.Contains(fmt.Sprint(rows["lane-s"]["last_event"]), "result.md ends with 'RESULT: d") || // cut at 200: a longer temp path

		!strings.HasPrefix(fmt.Sprint(rows["lane-g"]["state"]), "gone") {
		t.Fatalf("%v", rows)
	}
	everything := l.lane([]string{"status", "--all"}).stdout
	if !strings.Contains(everything, "lane-o  w1:p3  codex  idle  wait none") || !strings.Contains(everything,
		"result: "+l.cwd+"/result.md: RESULT: done") {
		t.Fatal(everything)
	}
	l.lane([]string{"send", "lane-s", "task 2", "--new-result", "--timeout-min", "0.01"})
	rows = l.statusRows()
	if rows["lane-s"]["result"] != "missing" || rows["lane-s"]["result_file"] == l.cwd+"/result.md" {
		t.Errorf("%v", rows["lane-s"])
	}
}

func TestStatusShowsTheLaneHeavySlotALaneHolds(t *testing.T) {
	l := newLifecycle(t)
	l.start("lane-h", l.cwdArgs("claude"))
	pane := l.pane("lane-h")["pane_id"].(string)
	release := l.cwd + "/release"
	heavy := filepath.Join(filepath.Dir(l.laneBin), "lane-heavy")
	holder := exec.Command(heavy, "sh", "-c", "end=$(( $(date +%s) + 30 )); while [ ! -e '"+release+"' ] && [ $(date +%s) -lt $end ]; do sleep 0.05; done")
	holder.Env, holder.Dir = l.env("HERDR_PANE_ID="+pane, "LANE_HEAVY_MAX=2"), l.cwd
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { os.WriteFile(release, nil, 0o644); holder.Wait() }()
	waitUntil(10*time.Second, func() bool { found, _ := filepath.Glob(l.base + "/heavy/slot-*.json"); return len(found) > 0 })
	l.constants["mux_lane.api.HEAVY_BIN"] = heavy
	l.constants["mux_heavy.CPU_SAMPLE_S"] = 0
	rows := l.statusRows("LANE_HEAVY_MAX=2")
	slots := anyList(rows["lane-h"]["heavy"])
	if len(slots) != 1 || slots[0].(map[string]any)["slot"] != 1.0 || int(slots[0].(map[string]any)["pid"].(float64)) != holder.Process.Pid {
		t.Fatalf("%v", rows["lane-h"])
	}
	text := l.lane([]string{"status"}, "LANE_HEAVY_MAX=2").stdout
	if !strings.Contains(text, fmt.Sprintf("  heavy: slot 1  pid %d", holder.Process.Pid)) || !strings.Contains(text, "lane-heavy: 1/2 slots busy, load") {
		t.Error(text)
	}
}

func TestStatusFlagsLanesWaitingForInputOrWithoutAWait(t *testing.T) {
	l := newLifecycle(t)
	for _, lane := range []string{"lane-b", "lane-w", "lane-i", "lane-a", "lane-q"} {
		if done := l.start(lane, l.cwdArgs("claude", "--force")); done.code != 0 {
			t.Fatal(done)
		}
	}
	result := l.resultFile("findings\n")
	l.nameResult("lane-i", result)
	l.lane([]string{"send", "lane-i", "go", "--timeout-min", "0.01"})
	l.setStatus("lane-b", "blocked")
	l.setStatus("lane-w", "working")
	l.setStatus("lane-a", "working")
	armed := exec.Command("sh", "-c", "sleep 30; :", "lane", "wait", "lane-a")
	if err := armed.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { armed.Process.Kill(); armed.Wait() }()
	writeJSONFile(t, l.lanes()+"/lane-a/.meta/pid", map[string]any{"pid": armed.Process.Pid, "lane": "lane-a"})
	rows := l.statusRows()
	marks := func(lane string) string { return strings.Join(stringsOf(rows[lane]["marks"]), "|") }
	warning := func(lane string) string { return fmt.Sprint(anyList(rows[lane]["warnings"])[0]) }
	if marks("lane-b") != "WAITING FOR INPUT|NO WAIT ARMED" || !strings.Contains(warning("lane-b"), "lane read lane-b") ||
		marks("lane-w") != "NO WAIT ARMED" || !strings.Contains(warning("lane-w"), "never `... &`") || marks("lane-i") != "IDLE, NO RESULT" ||
		!strings.Contains(warning("lane-i"), "re-arm with lane wait lane-i") || strings.Contains(warning("lane-i"), "--until-file") ||
		marks("lane-a") != "" || len(anyList(rows["lane-a"]["warnings"])) != 0 || rows["lane-a"]["wait_armed"] != true || marks("lane-q") != "" {
		t.Fatalf("%v", rows)
	}
	text := l.lane([]string{"status"}).stdout
	if !strings.Contains(text, "lane-b  w1:p2  claude  blocked  wait none  [WAITING FOR INPUT]  [NO WAIT ARMED]") ||
		!strings.Contains(text, "  warning: lane-w is working and no wait is armed") || !strings.HasSuffix(strings.TrimRight(text, "\n "),
		"warning: 3 lane(s) need you: lane-b, lane-i, lane-w (see each warning above)") {
		t.Fatal(text)
	}
	os.WriteFile(result, []byte("RESULT: done\n"), 0o644)
	if rows = l.statusRows(); marks("lane-i") != "result unread (no wait armed)" {
		t.Error(rows["lane-i"])
	}
}
