package lane

// tools/mux/tests/lane/test_lane_start_admission.py, part 3: the cap on Rex (RexAdmissionTests) and a count's
// listing (AdmissionListingDownTests, AdmissionListingBoundTests).

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

func newRexAdmission(t *testing.T) *rexFixture {
	f := newRexFixture(t)
	os.MkdirAll(f.tmp+"/config", 0o755)
	f.fixed = append(f.fixed, "XDG_CONFIG_HOME="+f.tmp+"/config")
	return f
}

func (f *rexFixture) setBudget(budget int, load float64) {
	os.WriteFile(f.heavy, []byte(fmt.Sprintf("#!/bin/sh\necho '{\"load\": [%g, %g, %g], \"cores\": 8, \"lane_budget\": %d, \"slots\": [], \"max\": 2}'\n",
		load, load, load, budget)), 0o755)
}

func (f *rexFixture) writeRexForwarded(name, block string) {
	os.MkdirAll(f.lanes+"/"+name+"/.meta", 0o755)
	f.writeJSON(f.lanes+"/"+name+"/.meta/lane.json", map[string]any{"pane_id": block, "tab_id": "window:80", "workspace_id": rexSession, "kind": "claude",
		"cwd": f.cwd, "coordinator": "block:99-remote", "coordinator_machine": "other-box", "backend": "rex", "allow": []any{}, "started": nowSeconds(),
		"generation": "gen-" + name})
}

func (f *rexFixture) blockNames() []string {
	var names []string
	for name := range f.rexState()["blocks"].(map[string]any) {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func TestRexCapRefusesWithoutLeakingAndForceLiftsIt(t *testing.T) {
	f := newRexAdmission(t)
	f.setBudget(5, 0.1)
	f.start("lane-1", "claude", "idle")
	f.setBudget(1, 9.5)
	before := strings.Join(f.blockNames(), ",")
	refused := f.lane([]string{"start", "lane-2", "--kind", "claude", "--cwd", f.cwd, "--share-cwd"}, "FAKE_AGENT_MODE=idle")
	if refused.code != 1 || !strings.Contains(refused.stderr, "this machine is at its lane cap: 1 lane(s) reach the cap of 1") || !strings.Contains(refused.stderr, "--force") ||
		strings.Join(f.blockNames(), ",") != before || exists(f.lanes+"/lane-2/.meta/lane.json") {
		t.Fatal(refused)
	}
	forced := f.lane([]string{"start", "lane-2", "--kind", "claude", "--cwd", f.cwd, "--share-cwd", "--force"}, "FAKE_AGENT_MODE=idle")
	var rows []string
	for _, row := range usageRowsOf(f.lanes, "lane-2") {
		rows = append(rows, jsonvalue.Dump(row))
	}
	if forced.code != 0 || !strings.Contains(forced.stdout, "at the cap, started with --force") || !strings.Contains(strings.ToLower(strings.Join(rows, "\n")), "force") {
		t.Fatal(forced, rows)
	}
	f.setBudget(3, 9.5)
	admitted := f.lane([]string{"start", "lane-3", "--kind", "claude", "--cwd", f.cwd, "--share-cwd"}, "FAKE_AGENT_MODE=idle")
	if admitted.code != 0 {
		t.Fatal(admitted)
	}
	laneCountText(t, admitted.stdout, 2)
}

func TestRexCountsForwardedAndCrossBackendLanesNeverCoordinators(t *testing.T) {
	f := newRexAdmission(t)
	f.setBudget(10, 0.1)
	f.start("rex-1", "claude", "idle")
	herdr := f.withHerdr(true, "herdr-1", "herdr-mir")
	f.herdrLaneRecord("herdr-1", "w1:p2", herdrCoordinator)
	os.MkdirAll(f.lanes+"/herdr-mir/.meta", 0o755)
	f.writeJSON(f.lanes+"/herdr-mir/.meta/lane.json", map[string]any{"pane_id": "w1:p3", "tab_id": "w1:t3", "workspace_id": "w1", "kind": "claude", "cwd": f.cwd,
		"coordinator": "w9:p9", "coordinator_machine": "other-box", "allow": []any{}, "started": nowSeconds(), "generation": "gen-hmir"})
	f.addBlock("block:80-mir", "rex-mir")
	f.writeRexForwarded("rex-mir", "block:80-mir")
	f.writeRexForwarded("rex-stale-mir", "block:81-dead")
	f.setBudget(4, 0.1)
	refused := f.lane([]string{"start", "rex-2", "--kind", "claude", "--cwd", f.cwd, "--share-cwd"}, append(herdr, "FAKE_AGENT_MODE=idle")...)
	if refused.code != 1 || !strings.Contains(refused.stderr, "4 lane(s) reach the cap of 4") || exists(f.lanes+"/rex-2/.meta/lane.json") {
		t.Fatal(refused)
	}
	f.setBudget(5, 0.1)
	admitted := f.lane([]string{"start", "rex-2", "--kind", "claude", "--cwd", f.cwd, "--share-cwd"}, append(herdr, "FAKE_AGENT_MODE=idle")...)
	if admitted.code != 0 {
		t.Fatal(admitted)
	}
	laneCountText(t, admitted.stdout, 4)
}

func TestRexAtomicConcurrentStarts(t *testing.T) {
	f := newRexAdmission(t)
	os.Rename(f.bin+"/claude", f.bin+"/claude-real")
	writeScript(t, f.bin+"/claude", fakeWrapper("claude-barrier"))
	os.Rename(f.bin+"/rex", f.bin+"/rex-real")
	writeScript(t, f.bin+"/rex", "#!/bin/sh\nif [ \"$1 $2\" = \"window new\" ] && [ -n \"$FAKE_WINDOW_DELAY_S\" ]; then sleep \"$FAKE_WINDOW_DELAY_S\"; fi\n"+
		"exec \""+f.bin+"/rex-real\" \"$@\"\n")
	f.fixed = append(f.fixed, "FAKE_CLAUDE_REAL="+f.bin+"/claude-real")
	f.setBudget(2, 0.1)
	names := []string{"rconc-1", "rconc-2", "rconc-3", "rconc-4"}
	results := parallel(names, func(name string) laneRun {
		return f.lane([]string{"start", name, "--kind", "claude", "--cwd", f.cwd, "--share-cwd"}, "FAKE_AGENT_MODE=idle", "FAKE_WINDOW_DELAY_S=0.25",
			"FAKE_BARRIER_DIR="+f.tmp+"/rex-barrier-local", "FAKE_BARRIER_N=4")
	})
	var admitted []string
	for _, name := range names {
		if results[name].code == 0 {
			admitted = append(admitted, name)
		} else if results[name].code != 1 || exists(f.lanes+"/"+name+"/.meta/lane.json") {
			t.Error(name, results[name])
		}
	}
	var labels []string
	for _, block := range f.rexState()["blocks"].(map[string]any) {
		if label, _ := block.(map[string]any)["label"].(string); contains(names, label) {
			labels = append(labels, label)
		}
	}
	sort.Strings(labels)
	if len(admitted) != 2 || strings.Join(labels, ",") != strings.Join(admitted, ",") {
		t.Error(admitted, labels, results)
	}
}

// listingEnv is a count's settings with LANE_CALL_S, the herdr and rex binaries script (PATH and LANE_REX).
func listingEnv(t *testing.T, callS, script string) {
	bin := t.TempDir()
	os.Symlink(script, bin+"/herdr")
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	t.Setenv("LANE_REX", script)
	t.Setenv("LANE_CALL_S", callS)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	resetCtx()
	t.Cleanup(resetCtx)
	if err := loadConfig(); err != nil {
		t.Fatal(err)
	}
}

func TestAFailedServerIsDownAndATimedOutOneIsNot(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process")
	base := t.TempDir()
	hang, fail := base+"/hang", base+"/fail"
	writeScript(t, hang, "#!/bin/sh\nexec sleep 30\n")
	writeScript(t, fail, "#!/bin/sh\necho '{\"error\": {\"code\": \"server_unreachable\"}}'\necho 'Error: could not reach the server' >&2\nexit 4\n")
	for _, test := range []struct {
		name, script string
		down         bool
	}{{"herdr", hang, false}, {"herdr", fail, true}, {"rex", hang, false}, {"rex", fail, true}} {
		listingEnv(t, "1", test.script)
		listing := NewListing(nil)
		if live := listing.Live(test.name); live != nil || listing.Down[test.name] != test.down {
			t.Errorf("%s %s: live %v down %v", test.name, test.script, live, listing.Down)
		}
	}
}

// listingFakes are a herdr and a rex fake for a count's listing, in a temporary state.
func listingFakes(t *testing.T) (herdr, rex *fakeLane, lanes string) {
	herdr = newFakeProvider("herdr")
	rex = newFakeProvider("rex")
	rex.PaneFormat = "block:{serial:02d}"
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	resetCtx()
	loadConfig()
	before := newBackend
	newBackend = func(name string) LaneBackend {
		if name == "rex" {
			return rex
		}
		return herdr
	}
	t.Cleanup(func() { newBackend = before; resetCtx() })
	lanes = state + "/lane"
	os.MkdirAll(lanes, 0o755)
	return herdr, rex, lanes
}

func listingRecord(t *testing.T, lanes, lane string, pane any, fields map[string]any) {
	record := map[string]any{"kind": "claude", "cwd": "/tmp", "started": nowSeconds()}
	if pane != nil {
		record["pane_id"] = pane
	}
	for key, value := range fields {
		record[key] = value
	}
	os.MkdirAll(lanes+"/"+lane+"/.meta", 0o755)
	writeJSONFile(t, lanes+"/"+lane+"/.meta/lane.json", record)
}

func TestEachListingGetsWhatIsLeftOfOneBoundAndASlowOneIsUnknownNotDown(t *testing.T) {
	herdr, rex, _ := listingFakes(t)
	rex.ListingS = 30
	budget := 5.0
	listing := NewListing(&budget)
	if listing.Live("rex") != nil {
		t.Fatal("a slow rex answered")
	}
	var timeout any
	for _, call := range rex.callList() {
		if call[0] == "panes" {
			timeout = call[2]
		}
	}
	names, unknown := listing.Unknown()
	if seconds, ok := timeout.(float64); !ok || seconds <= 0 || seconds > 5 || listing.Unasked["rex"] != "timed out" || len(listing.Unasked) != 1 ||
		len(listing.Down) != 0 || strings.Join(names, ",") != "rex" || unknown["rex"] != "timed out" {
		t.Fatal(timeout, listing.Unasked, listing.Down, unknown)
	}
	listing.deadline = time.Now()
	if listing.Live("herdr") != nil || listing.Unasked["herdr"] != "out of time" || listing.Down["herdr"] {
		t.Fatal(listing.Unasked)
	}
	for _, call := range herdr.callList() {
		if call[0] == "panes" {
			t.Error("herdr asked past the bound")
		}
	}
}

func TestUnknownLanesAreThisMachinesRecordsOnAMultiplexerNotAsked(t *testing.T) {
	herdr, rex, lanes := listingFakes(t)
	live := herdr.AddPane("h-1", "")
	listingRecord(t, lanes, "h-1", live, nil)
	listingRecord(t, lanes, "r-1", "block:01", map[string]any{"backend": "rex"})
	listingRecord(t, lanes, "r-2", "block:02", map[string]any{"backend": "rex"})
	listingRecord(t, lanes, "r-out", "block:03", map[string]any{"backend": "rex", "machine": "other-box"})
	rex.ListingS = 30
	budget := 5.0
	listing := NewListing(&budget)
	count, _ := AdmissionCount("new", listing.LocalPanes)
	_, unknown := UnknownLanes("new", listing)
	_, unknownSkipping := UnknownLanes("r-1", listing)
	if count != 1 || jsonvalue.Dump(unknown) != `{"rex": ["r-1", "r-2"]}` || jsonvalue.Dump(unknownSkipping) != `{"rex": ["r-2"]}` {
		t.Error(count, unknown, unknownSkipping)
	}
}

func TestAMalformedPanesRowNeverMatchesARecord(t *testing.T) {
	_, rex, lanes := listingFakes(t)
	listingRecord(t, lanes, "ghost", nil, map[string]any{"backend": "rex"})
	listingRecord(t, lanes, "real", "block:07", map[string]any{"backend": "rex"})
	rows := []*jsonvalue.Object{jsonvalue.NewObject("pane_id", nil, "label", "x"), jsonvalue.NewObject("pane_id", "block:07", "label", "real")}
	rex.onPanes = func() []*jsonvalue.Object { return rows }
	if count, _ := AdmissionCount("new", NewListing(nil).LocalPanes); count != 1 {
		t.Fatal(count)
	}
	rows = append(rows, jsonvalue.NewObject("label", "no id"), jsonvalue.NewObject("pane_id", ""), jsonvalue.NewObject("pane_id", 7.0))
	if live := NewListing(nil).Live("rex"); len(live) != 1 || !live["block:07"] {
		t.Fatal(live)
	}
	if live := NewLocalPanes(nil).Live("rex"); len(live) != 1 || !live["block:07"] {
		t.Error(live)
	}
}

func TestLaneHeavyStatusCountsWithinTheSameBound(t *testing.T) {
	_, rex, lanes := listingFakes(t)
	listingRecord(t, lanes, "r-1", rex.AddPane("r-1", ""), map[string]any{"backend": "rex"})
	rex.ListingS = 1000
	if fields := ReportFields(); jsonvalue.Dump(fields) != `{"lanes": 0}` {
		t.Fatal(jsonvalue.Dump(fields))
	}
	rex.ListingS = 0
	if fields := ReportFields(); jsonvalue.Dump(fields) != `{"lanes": 1}` {
		t.Error(jsonvalue.Dump(fields))
	}
}

func TestHerdrAndRexListingsHonorTheBoundOverTheirOwnCallBound(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process")
	hang := t.TempDir() + "/hang"
	writeScript(t, hang, "#!/bin/sh\nexec sleep 30\n")
	for _, name := range []string{"herdr", "rex"} {
		listingEnv(t, "30", hang)
		budget := 0.5
		listing := NewListing(&budget)
		began := time.Now()
		if listing.Live(name) != nil || time.Since(began) > 10*time.Second || len(listing.Unasked) != 1 || listing.Unasked[name] != "timed out" {
			t.Errorf("%s: %v in %v", name, listing.Unasked, time.Since(began))
		}
	}
}
