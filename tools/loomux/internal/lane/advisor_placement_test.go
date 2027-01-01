package lane

// #640: where an advisor lane's pane opens. A coordinator's first advisor is a split right of the coordinator's own pane,
// each further one a split below its newest advisor still alive, focus kept; every other lane, and an advisor with no
// coordinator pane to anchor on, opens in a tab (a window on Rex) of its own. Closing one closes its pane alone.

import (
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
)

var advisorFlags = []string{"--role", "advisor", "--kind", "claude", "--model", "claude-a", "--effort", "high"}

// placed starts lane name with flags and returns its pane and how that opened: "split_lane <lane> <side> <anchor>" or
// "open_lane <lane> <workspace>".
func (e *engine) placed(t *testing.T, name string, flags ...string) (string, string) {
	t.Helper()
	code, out, errs := e.start(e.logins(), name, flags...)
	if code != 0 {
		t.Fatalf("%s: %d %s %s", name, code, out, errs)
	}
	return e.fake.NamedAgent(name), strings.Join(e.calls("open_lane", "split_lane"), "|")
}

func TestAdvisorsOpenInOneColumnRightOfTheirCoordinator(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		own := e.fake.Own
		first, how := e.placed(t, "adv-a", advisorFlags...)
		if how != "split_lane adv-a right "+own {
			t.Fatalf("the first advisor: %s", how)
		}
		if tab := e.startRecord("adv-a").Value("tab_id"); tab != "tab-"+own {
			t.Errorf("its record's tab is %v, not the coordinator's", tab)
		}
		second, how := e.placed(t, "adv-b", advisorFlags...)
		if how != "split_lane adv-b below "+first {
			t.Errorf("the second advisor: %s", how)
		}
		third, how := e.placed(t, "adv-c", advisorFlags...)
		if how != "split_lane adv-c below "+second {
			t.Errorf("the third advisor: %s", how)
		}
		// the newest one gone (closed, or its pane closed by hand): below the newest still alive
		e.fake.Vanish(third)
		if _, how = e.placed(t, "adv-d", advisorFlags...); how != "split_lane adv-d below "+second {
			t.Errorf("after the newest one's pane went: %s", how)
		}
		// each close closes that lane's pane alone
		for index, name := range []string{"adv-d", "adv-b", "adv-a"} {
			pane := e.fake.NamedAgent(name)
			e.fake.resetCalls()
			if code, out, errs := e.run("close", name); code != 0 {
				t.Fatalf("close %s: %d %s %s", name, code, out, errs)
			}
			if closed := strings.Join(e.calls("close_lane", "close_pane"), "|"); closed != "close_lane "+pane ||
				e.fake.paneView(own) == nil || (e.fake.paneView(first) == nil) != (index == 2) {
				t.Errorf("close %s closed %q", name, closed)
			}
		}
		// none alive any more: the next is again the first
		if _, how = e.placed(t, "adv-e", advisorFlags...); how != "split_lane adv-e right "+own {
			t.Errorf("after every advisor went: %s", how)
		}
	})
}

func TestOnlyAnAdvisorOfThisCoordinatorAnchorsTheColumn(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		own := e.fake.Own
		// a lane of another class, another coordinator's advisor, one whose pane ID a new pane took over, and one
		// moved to another workspace: none is this coordinator's column here
		e.lane("lane-w", "idle")
		advisorLane(e, "adv-other", "idle")
		e.updateStart("adv-other", func(data *jsonvalue.Object) { data.Set("coordinator", "someone-else") })
		reused := advisorLane(e, "adv-reused", "idle")
		e.assign("adv-reused", "") // its record names its pane's instance
		e.fake.Reuse(reused, "the user's own", "")
		e.fake.AddWorkspace("ws2", "other")
		moved := advisorLane(e, "adv-moved", "idle")
		e.setPane(moved, func(pane *fakes.Pane) { pane.Workspace = "ws2" })
		if _, how := e.placed(t, "adv-a", advisorFlags...); how != "split_lane adv-a right "+own {
			t.Fatal(how)
		}
	})
}

func TestEveryOtherLaneKeepsATabOfItsOwn(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		e.routing("[roles.writer]\nclass = \"write\"\nkind = \"claude\"\n[roles.ops]\nclass = \"read\"\nkind = \"claude\"\n[roles.review]\nclass = \"review\"\nkind = \"codex\"\n" +
			"model = \"gpt-6.1-terra\"\n[roles.coordinator]\nclass = \"coordinate\"\nkind = \"claude\"\nmodel = \"claude-a\"\n")
		e.placed(t, "adv-a", advisorFlags...)
		for name, role := range map[string][]string{"lane-w": {"--role", "writer"}, "lane-o": {"--role", "ops"},
			"lane-r": {"--role", "review", "--author", "anthropic"}, "lane-c": {"--role", "coordinator"},
			"lane-n": {"--kind", "claude"}} {
			pane, how := e.placed(t, name, role...)
			if how != "open_lane "+name+" ws1" || e.startRecord(name).Value("tab_id") != "tab-"+pane {
				t.Errorf("%v: %s", role, how)
			}
		}
	})
}

func TestAnAdvisorWithNoCoordinatorPaneToAnchorOnOpensInATab(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		own := e.fake.Own
		e.fake.AddWorkspace("ws2", "other")
		if _, how := e.placed(t, "adv-far", append([]string{"--workspace", "other"}, advisorFlags...)...); how !=
			"open_lane adv-far ws2" {
			t.Errorf("in another workspace than the coordinator's: %s", how)
		}
		// the advisor there does not draw the coordinator's next one away from it
		if _, how := e.placed(t, "adv-a", advisorFlags...); how != "split_lane adv-a right "+own {
			t.Errorf("beside the coordinator: %s", how)
		}
		// outside any pane of the backend
		e.fake.Own = ""
		unsetenv(t, paneEnvOf[e.name])
		if _, how := e.placed(t, "adv-out", append([]string{"--workspace", "ws1"}, advisorFlags...)...); how !=
			"open_lane adv-out ws1" {
			t.Errorf("outside a pane: %s", how)
		}
	})
}

func TestAFailedSplitFailsTheStartWithNoTabInstead(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		e.fake.splitFails = true
		code, out, errs := e.start(e.logins(), "adv-a", advisorFlags...)
		if code == 0 || !strings.Contains(errs, "injected_failure") || len(e.calls("open_lane", "start_agent")) != 0 ||
			e.startRecord("adv-a") != nil || e.fake.NamedAgent("adv-a") != "" {
			t.Fatalf("%d %s %s; calls %v", code, out, errs, e.calls("open_lane", "split_lane", "start_agent"))
		}
	})
}

func TestTheRexCallsSplitAnAdvisorBesideItsCoordinator(t *testing.T) {
	f := newRexFixture(t)
	start := func(name string) map[string]any {
		t.Helper()
		if done := f.lane(append([]string{"start", name, "--cwd", f.cwd, "--share-cwd"}, advisorFlags...),
			"FAKE_AGENT_MODE=normal"); done.code != 0 {
			t.Fatalf("%s%s", done, f.startEvidence(name))
		}
		return f.record(name)
	}
	block := func(id any) map[string]any {
		found, _ := f.rexState()["blocks"].(map[string]any)[id.(string)].(map[string]any)
		return found
	}
	opened := func() []string { // each call that opens a block, up to its environment
		var found []string
		for _, call := range f.calls() {
			if call[0] == "split" || (call[0] == "window" && call[1] == "new") || call[0] == "new" {
				found = append(found, strings.Join(call[:slices.Index(call, "--env")], " "))
			}
		}
		return found
	}
	first := start("adv-a")
	second := start("adv-b")
	split := func(anchor any, side, name string) string {
		return "split -b " + anchor.(string) + " --split " + side + " -s " + rexSession + " --label " + name + " -c " +
			f.cwd + " --focus=false --interactive --json"
	}
	if got, want := strings.Join(opened(), "\n"), split(rexCaller, "right", "adv-a")+"\n"+
		split(first["pane_id"], "below", "adv-b"); got != want {
		t.Fatalf("opened\n%s\nwant\n%s", got, want)
	}
	for _, name := range []string{"adv-a", "adv-b"} {
		record := f.record(name)
		found := block(record["pane_id"])
		if found["label"] != name || found["focused"] != false || found["window_id"] != "window:00" ||
			record["tab_id"] != "window:00" || record["workspace_id"] != rexSession {
			t.Errorf("%s: block %v, record %v", name, found, record)
		}
	}
	// closing one leaves the coordinator's block and window, and the other advisor
	if done := f.lane([]string{"close", "adv-a", "--force"}); done.code != 0 {
		t.Fatal(done)
	}
	if block(first["pane_id"]) != nil || block(rexCaller) == nil || block(second["pane_id"]) == nil {
		t.Errorf("blocks after the close: %v", f.rexState()["blocks"])
	}
	for _, call := range f.calls() {
		if text := strings.Join(call, " "); strings.HasPrefix(text, "window close") || strings.HasPrefix(text, "window rename") ||
			strings.HasPrefix(text, "focus") || (strings.HasPrefix(text, "block close") && call[2] != first["pane_id"]) {
			t.Errorf("the coordinator's window was touched: %s", text)
		}
	}
	// a failed split fails the start, with no window instead
	before := len(opened())
	done := f.lane(append([]string{"start", "adv-c", "--cwd", f.cwd, "--share-cwd"}, advisorFlags...), "FAKE_REX_SPLIT_FAILS=1")
	if done.code == 0 || !strings.Contains(done.stderr, "injected split failure") || len(opened()) != before+1 ||
		exists(f.lanes+"/adv-c/.meta/lane.json") {
		t.Errorf("a failed split: %s", done)
	}
}

func TestTheHerdrCallsSplitAnAdvisorBesideItsCoordinator(t *testing.T) {
	l := newLifecycle(t)
	start := func(name string, extra ...string) laneRun {
		return l.start(name, append([]string{"--cwd", l.cwd, "--share-cwd"}, advisorFlags...), extra...)
	}
	for _, name := range []string{"adv-a", "adv-b"} {
		if done := start(name); done.code != 0 {
			t.Fatal(done)
		}
	}
	first, second := l.record("adv-a"), l.record("adv-b")
	split := func(anchor any, side, name string) string {
		return "herdr pane split " + anchor.(string) + " --direction " + side + " --cwd " + realpath(l.cwd) +
			" --env LOOMATIC_LANE=" + name + " --no-focus"
	}
	if got, want := strings.Join(l.callsOf("pane split"), "\n"), split("w1:p1", "right", "adv-a")+"\n"+
		split(first["pane_id"], "down", "adv-b"); got != want {
		t.Fatalf("split\n%s\nwant\n%s", got, want)
	}
	for _, pane := range l.panes()[1:] {
		record := l.record(pane["label"].(string))
		if pane["tab_id"] != "w1:t1" || record["tab_id"] != "w1:t1" || record["pane_id"] != pane["pane_id"] ||
			record["workspace_id"] != "w1" || pane["agent"] != pane["label"] || pane["focused"] != false {
			t.Errorf("pane %v, record %v", pane, record)
		}
	}
	if done := l.lane([]string{"close", "adv-a"}); done.code != 0 {
		t.Fatal(done)
	}
	if ids := strings.Join(l.paneIDs(), " "); ids != "w1:p1 "+second["pane_id"].(string) {
		t.Errorf("panes after the close: %s", ids)
	}
	if touched := l.callsOf("tab"); len(touched) != 0 {
		t.Errorf("the coordinator's tab was touched: %v", touched)
	}
	if done := start("adv-c", "FAKE_SPLIT_FAILS=1"); done.code == 0 || !strings.Contains(done.stderr, "injected_failure") ||
		len(l.callsOf("tab")) != 0 || exists(l.lanes()+"/adv-c/.meta/lane.json") {
		t.Errorf("a failed split: %s", done)
	}
}

func TestAdvisorsStartedAtOnceStillOpenInOneColumn(t *testing.T) {
	a := newAdmission(t)
	a.concurrency()
	names := []string{"adv-a", "adv-b", "adv-c"}
	results := parallel(names, func(name string) laneRun {
		return a.lane(append([]string{"start", name, "--cwd", a.cwd, "--share-cwd"}, advisorFlags...), "FAKE_BUDGET=9",
			"FAKE_TAB_DELAY_S=0.25", "FAKE_BARRIER_DIR="+a.base+"/barrier-advisors", "FAKE_BARRIER_N=3")
	})
	for name, done := range results {
		if done.code != 0 {
			t.Fatal(name, done)
		}
	}
	var sides, anchors []string
	for _, pane := range a.panes()[1:] {
		side, _ := pane["side"].(string)
		anchor, _ := pane["anchor"].(string)
		sides, anchors = append(sides, side), append(anchors, anchor)
	}
	if strings.Join(sides, " ") != "right down down" || strings.Join(anchors, " ") != "w1:p1 w1:p2 w1:p3" {
		t.Errorf("sides %v, anchors %v", sides, anchors)
	}
}

func TestAForwardedAdvisorOpensInATabThere(t *testing.T) {
	f := newForward(t)
	f.start("adv-x", []string{"--role", "advisor", "--model", "claude-a", "--effort", "high"})
	calls := strings.Join(f.lines(), "\n")
	if !strings.Contains(calls, "tab create") || strings.Contains(calls, "pane split") {
		t.Errorf("calls:\n%s", calls)
	}
}

func TestTheAdvisorHelpSaysWhereItOpens(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		code, out, errs := e.run("help", "advisor")
		text := strings.Join(strings.Fields(out), " ")
		if code != 0 || !strings.Contains(text, "opens right of the coordinator's pane, each further one below the last") {
			t.Errorf("help: %d %s %s", code, out, errs)
		}
	})
}
