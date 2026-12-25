package lane

// tools/mux/tests/lane/test_lane_start_admission.py, part 4: an unresponsive Rex bounds the count and the lock wait
// (HerdrAdmissionTests), and lane-heavy status's lane count (LaneHeavyStatusBreakdownTests).

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/loomux/internal/fakecli"
)

func TestUnresponsiveRexBoundsAdmissionProbesAndLockWait(t *testing.T) {
	a := newAdmission(t)
	a.concurrency()
	a.seedRexRecords(4, 2)
	hang := a.base + "/rex-hang"
	writeScript(t, hang, fakeWrapper("rex-hang"))
	calls := a.base + "/rex-hang-calls.jsonl"
	os.WriteFile(calls, nil, 0o644)
	// a bound that is the behavior under test (#506): a rex that hangs 10 s, past lane's 2-s call bound and the 6-s
	// lock wait, bounds each count; its seconds stay
	a.constants["mux_lane.admission.LOCK_WAIT_S"] = 6.0
	common := []string{"LANE_REX=" + hang, "FAKE_REX_CALLS=" + calls, "FAKE_REX_HANG_S=10.0", "LANE_CALL_S=2.0"}
	names := []string{"herdr-hang-1", "herdr-hang-2"}
	results := parallel(names, func(name string) laneRun {
		return a.lane(a.startArgs(name, "--share-cwd"), append(common, "FAKE_BUDGET=10", "FAKE_BARRIER_DIR="+a.base+"/barrier-hang", "FAKE_BARRIER_N=2")...)
	})
	for name, done := range results {
		if done.code != 0 || strings.Contains(done.stderr, "admission is busy") || !strings.Contains(done.stdout, "not asked: rex (timed out, 6 lane(s) not counted)") {
			t.Error(name, done)
		}
	}
	if n := lineCount(calls); n > len(names) {
		t.Fatalf("%d hanging rex calls", n)
	}
	refused := a.lane(a.startArgs("herdr-hang-3", "--share-cwd"), append(common, "FAKE_BUDGET=8")...)
	if refused.code != 1 || !strings.Contains(refused.stderr, "this machine may be at its lane cap: 2 lane(s) and 6 not asked on rex may reach the cap of 8") ||
		!strings.Contains(refused.stderr, "--force") || exists(a.lanes()+"/herdr-hang-3/.meta/lane.json") {
		t.Fatal(refused)
	}
	if forced := a.lane(a.startArgs("herdr-hang-3", "--share-cwd", "--force"), append(common, "FAKE_BUDGET=8")...); forced.code != 0 ||
		!strings.Contains(forced.stdout, "maybe at the cap, started with --force") {
		t.Fatal(forced)
	}
	if admitted := a.lane(a.startArgs("herdr-hang-4", "--share-cwd"), append(common, "FAKE_BUDGET=10")...); admitted.code != 0 ||
		!strings.Contains(admitted.stdout, "lanes on this machine: 3 ") {
		t.Fatal(admitted)
	}
	os.WriteFile(calls, nil, 0o644)
	if heavyRun := a.heavyStatus(append(common, "FAKE_BUDGET=10")...); heavyRun.code != 0 || lineCount(calls) > 1 {
		t.Error(heavyRun, fileText(calls))
	}
}

func TestAMultiSessionRexWhoseBlockLsHangsHoldsTheLockWithinOneCountBound(t *testing.T) {
	a := newAdmission(t)
	a.concurrency()
	a.seedRexRecords(2, 0)
	slow := a.base + "/rex-slow-sessions"
	writeScript(t, slow, fakeWrapper("rex-slow-sessions"))
	calls := a.base + "/rex-sessions-calls.jsonl"
	os.WriteFile(calls, nil, 0o644)
	a.constants["mux_lane.admission.LOCK_WAIT_S"] = 6.0
	a.constants["mux_lane.admission.PROBE_S"] = 2.5
	names := []string{"herdr-sess-1", "herdr-sess-2"}
	results := parallel(names, func(name string) laneRun {
		return a.lane(a.startArgs(name, "--share-cwd"), "LANE_REX="+slow, "FAKE_REX_CALLS="+calls, "FAKE_REX_SESSIONS=6", "FAKE_REX_BLOCK_S=1.5",
			"LANE_CALL_S=2.0", "FAKE_BUDGET=10", "FAKE_BARRIER_DIR="+a.base+"/barrier-sessions", "FAKE_BARRIER_N=2")
	})
	for name, done := range results {
		if strings.Contains(done.stderr, "admission is busy") || done.code != 0 || !strings.Contains(done.stdout, "not asked: rex (timed out, 2 lane(s) not counted)") {
			t.Error(name, done)
		}
	}
	blocks := 0
	for _, line := range strings.Split(fileText(calls), "\n") {
		if strings.Contains(line, `"block"`) {
			blocks++
		}
	}
	if blocks > 2*len(names) {
		t.Errorf("%d block ls calls", blocks)
	}
}

// heavyBreakdown is LaneHeavyStatusBreakdownTests' scene: a lane-heavy and fake multiplexers in one directory.
type heavyBreakdown struct {
	t                                                       *testing.T
	tmp, bin, lanes, herdrState, herdrLog, rexState, rexLog string
}

func newHeavyBreakdown(t *testing.T) *heavyBreakdown {
	tmp := gokit.Home(t)
	h := &heavyBreakdown{t: t, tmp: tmp, bin: tmp + "/bin", lanes: tmp + "/state/lane", herdrState: tmp + "/herdr-state.json",
		herdrLog: tmp + "/herdr-calls.jsonl", rexState: tmp + "/rex-state.json", rexLog: tmp + "/rex-calls.jsonl"}
	for _, directory := range []string{h.bin, tmp + "/heavy", h.lanes, tmp + "/home"} {
		os.MkdirAll(directory, 0o755)
	}
	os.WriteFile(h.rexLog, nil, 0o644)
	installLane(t, h.bin)
	return h
}

func (h *heavyBreakdown) record(name string, record map[string]any) {
	os.MkdirAll(h.lanes+"/"+name+"/.meta", 0o755)
	writeJSONFile(h.t, h.lanes+"/"+name+"/.meta/lane.json", record)
}

func (h *heavyBreakdown) heavy(args []string, extra ...string) laneRun {
	environ := gokit.Env(h.t, "PATH="+gokit.SystemPath(h.bin), "HOME="+h.tmp+"/home", "XDG_STATE_HOME="+h.tmp+"/state", "XDG_CONFIG_HOME="+h.tmp+"/config",
		"LANE_HEAVY_DIR="+h.tmp+"/heavy", "LANE_HEAVY_LANE_BUDGET=10", "LANG=C.UTF-8", "LC_ALL=C.UTF-8", fmt.Sprintf("FAKE_REX_OWNER=%d", os.Getpid()),
		testChildEnv+"=1")
	return runProgram(h.t, h.bin+"/lane-heavy", args, gokit.With(environ, extra...))
}

// counts is lane-heavy status in text and JSON: both show lanes.
func (h *heavyBreakdown) counts(lanes int, extra ...string) {
	h.t.Helper()
	text := h.heavy([]string{"status"}, extra...)
	if text.code != 0 {
		h.t.Fatal(text)
	}
	laneCountText(h.t, text.stdout, lanes)
	report := h.heavy([]string{"status", "--json"}, extra...)
	if report.code != 0 {
		h.t.Fatal(report)
	}
	laneCountJSON(h.t, report.stdout, lanes)
}

func (h *heavyBreakdown) herdr(panes []any) {
	writeScript(h.t, h.bin+"/herdr", fakeWrapper("herdr-json"))
	writeJSONFile(h.t, h.herdrState, map[string]any{"panes": panes, "agents": []any{}, "log": h.herdrLog})
}

func herdrPane(pane, tab, label string) map[string]any {
	return map[string]any{"pane_id": pane, "tab_id": tab, "workspace_id": "w1", "label": label}
}

func TestLaneHeavyStatusCountsLanesOnHerdr(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process ((heavyBreakdown).herdr)")
	h := newHeavyBreakdown(t)
	h.herdr([]any{herdrPane("w1:p1", "w1:t1", "coord-1"), herdrPane("w1:p2", "w1:t2", "lane-a"), herdrPane("w1:p3", "w1:t3", "lane-b"),
		herdrPane("w1:p9", "w1:t9", "coord-2"), herdrPane("w1:p10", "w1:t10", "lane-c"), herdrPane("w1:p11", "w1:t11", "lane-orphan"),
		herdrPane("w1:p20", "w1:t20", "mir-live")})
	now := nowSeconds()
	for _, row := range [][3]string{{"lane-a", "w1:p2", "w1:p1"}, {"lane-b", "w1:p3", "w1:p1"}, {"lane-c", "w1:p10", "w1:p9"}, {"lane-orphan", "w1:p11", "w1:p404"},
		{"lane-dead", "w1:p505", "w1:p1"}} {
		h.record(row[0], map[string]any{"pane_id": row[1], "tab_id": "w1:t1", "workspace_id": "w1", "kind": "claude", "cwd": h.tmp, "coordinator": row[2],
			"allow": []any{}, "started": now, "generation": "g-" + row[0]})
	}
	for _, row := range [][2]string{{"mir-live", "w1:p20"}, {"mir-dead", "w1:p21"}} {
		h.record(row[0], map[string]any{"pane_id": row[1], "tab_id": "w1:t20", "workspace_id": "w1", "kind": "claude", "cwd": h.tmp, "coordinator": "w1:p1",
			"coordinator_machine": "other", "allow": []any{}, "started": now, "generation": "g-" + row[0]})
	}
	h.counts(5, "FAKE_HERDR_STATE="+h.herdrState)
}

func TestLaneHeavyStatusCountsLanesOnRexAndCrossBackend(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process ((heavyBreakdown).herdr)")
	h := newHeavyBreakdown(t)
	if err := fakecli.Install(h.bin, "rex"); err != nil {
		t.Fatal(err)
	}
	writeJSONFile(t, h.rexState, map[string]any{"session": rexSession, "serial": 0, "windows": []any{}, "pids": []any{}, "dir": h.tmp, "log": h.rexLog,
		"blocks": map[string]any{rexCaller: map[string]any{"window_id": "window:00", "session": rexSession, "label": "coordinator"},
			"block:01-lane": map[string]any{"window_id": "window:01", "session": rexSession, "label": "rex-a"},
			"block:02-mir":  map[string]any{"window_id": "window:02", "session": rexSession, "label": "rex-mir"}}})
	now := nowSeconds()
	rexRecord := func(name, pane, tab, coordinator, machine string) {
		record := map[string]any{"pane_id": pane, "tab_id": tab, "workspace_id": rexSession, "kind": "claude", "cwd": h.tmp, "coordinator": coordinator,
			"backend": "rex", "allow": []any{}, "started": now, "generation": "g-" + name}
		if machine != "" {
			record["coordinator_machine"] = machine
		}
		h.record(name, record)
	}
	rexRecord("rex-a", "block:01-lane", "window:01", rexCaller, "")
	rexRecord("rex-dead", "block:99-dead", "window:99", rexCaller, "")
	rexRecord("rex-mir", "block:02-mir", "window:02", "block:99-remote", "other")
	rexRecord("rex-mir-dead", "block:98-dead", "window:98", "block:99-remote", "other")
	rexEnv := []string{"FAKE_REX_STATE=" + h.rexState, "LANE_REX=" + h.bin + "/rex"}
	h.counts(2, rexEnv...)
	h.herdr([]any{herdrPane("w1:p1", "w1:t1", "hcoord"), herdrPane("w1:p2", "w1:t2", "hlane")})
	h.record("hlane", map[string]any{"pane_id": "w1:p2", "tab_id": "w1:t2", "workspace_id": "w1", "kind": "claude", "cwd": h.tmp, "coordinator": "w1:p1",
		"allow": []any{}, "started": now, "generation": "g-hlane"})
	h.counts(3, append(rexEnv, "FAKE_HERDR_STATE="+h.herdrState)...)
}

func TestAStartWhosePaneLivesAndWhoseEntryIsHeldCountsOnce(t *testing.T) {
	osTest(t, "it takes a flock(2) lock")
	h := newHeavyBreakdown(t)
	h.herdr([]any{herdrPane("w1:p1", "w1:t1", "coord"), herdrPane("w1:p2", "w1:t2", "lane-a")})
	h.record("lane-a", map[string]any{"pane_id": "w1:p2", "tab_id": "w1:t2", "workspace_id": "w1", "kind": "claude", "cwd": h.tmp, "coordinator": "w1:p1",
		"allow": []any{}, "started": nowSeconds(), "generation": "g-lane-a"})
	flights := h.lanes + "/.admission"
	os.MkdirAll(flights, 0o755)
	for _, lane := range []string{"lane-a", "lane-b"} {
		entry := fmt.Sprintf("%s/%s.%d.0001.json", flights, lane, os.Getpid())
		fd, err := syscall.Open(entry, syscall.O_RDWR|syscall.O_CREAT|syscall.O_CLOEXEC, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { syscall.Close(fd) })
		syscall.Flock(fd, syscall.LOCK_EX) // held by this attempt, as reserve() holds it until release()
		data, _ := json.Marshal(map[string]any{"lane": lane, "pid": os.Getpid(), "coordinator": "w1:p1", "machine": nil, "t": nowSeconds()})
		syscall.Write(fd, data)
	}
	h.counts(2, "FAKE_HERDR_STATE="+h.herdrState)
}

func TestLaneHeavyStatusEmptyStateDegradesGracefully(t *testing.T) {
	osTest(t, "it starts a real child process ((heavyBreakdown).counts)")
	h := newHeavyBreakdown(t)
	h.counts(0)
}
