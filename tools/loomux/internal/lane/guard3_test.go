package lane

// tools/mux/tests/lane/test_lane_guard.py, part 3: a coordinator pane (idle or gone) and a gone service pane.

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

func TestAGoneCoordinatorPaneNamesItsOpenLanesOnce(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newGuardScene)")
	s := newGuardScene(t)
	s.record("fix-auth", ".lane", map[string]any{"pane_id": "w1:p4", "coordinator": "w1:p1"})
	s.record("far", ".lane", map[string]any{"pane_id": "w2:p2", "coordinator": "w1:p1", "machine": "box2"})
	s.record("theirs", ".lane", map[string]any{"pane_id": "w1:p5", "coordinator": "w1:p2"})
	told := s.fire("w1:p1", "", "pane.exited")
	if len(told) != 1 || told[0].title != "Coordinator pane w1:p1 is gone with 2 open lane(s)" ||
		!strings.Contains(told[0].body, "Lanes it started: far (on box2), fix-auth.") || strings.Contains(told[0].body, "theirs") {
		t.Fatal(told)
	}
	if again := s.fire("w1:p1", "", "pane.closed"); len(again) != 0 || fileText(s.lanes+"/.coordinator-gone-w1_p1") != "far (on box2) fix-auth" {
		t.Error(again)
	}
}

func TestAnIdleCoordinatorWithLanesNobodyWaitsOnNotifiesOncePerSpell(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newGuardScene)")
	s := newGuardScene(t)
	result := s.base + "/result.md"
	s.coordinate(map[string]string{"fix-db": "working", "fix-ui": "blocked", "fix-old": "idle", "fix-new": "done"}, map[string]map[string]any{
		"fix-db": {"pane_id": "w1:p5"}, "fix-ui": {"pane_id": "w1:p6"}, "fix-old": {"pane_id": "w1:p7"},
		"fix-new": {"pane_id": "w1:p8", "result_file": result}})
	s.assign("fix-new", result, now()-60, true, true)
	os.WriteFile(result, []byte("RESULT: done\n"), 0o644)
	s.record("theirs", ".lane", map[string]any{"pane_id": "w1:p9", "coordinator": "w1:p2"})
	s.pane("w1:p9", "theirs", "working", "theirs")
	told := s.fire("w1:p1", "idle", "")
	if len(told) != 1 || told[0].title != "Coordinator pane w1:p1 stopped with 3 lane(s) nobody waits on" ||
		!strings.HasPrefix(told[0].body, "Lanes: fix-db (working), fix-new (done, result unread), fix-ui (blocked).") ||
		!strings.Contains(told[0].body, "lane watch fix-db fix-new fix-ui ") || strings.Contains(told[0].body, "fix-old") ||
		strings.Contains(told[0].body, "theirs") {
		t.Fatal(told)
	}
	for _, status := range []string{"done", "idle", "working"} {
		if again := s.fire("w1:p1", status, ""); len(again) != 0 {
			t.Fatal(status, again)
		}
	}
	if again := s.fire("w1:p1", "done", ""); len(again) != 1 {
		t.Fatal(again)
	}
	for _, name := range []string{"send_text", "send_keys", "close_pane"} {
		if len(s.fake.CallsNamed(name)) != 0 {
			t.Error(name)
		}
	}
}

func TestAResultAnnouncedToTheUserIsStillUnreadForItsCoordinator(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newGuardScene)")
	s := newGuardScene(t)
	result := s.base + "/result.md"
	s.coordinate(map[string]string{"fix-new": "done"}, map[string]map[string]any{"fix-new": {"pane_id": "w1:p8", "result_file": result}})
	s.assign("fix-new", result, now()-60, true, true)
	os.WriteFile(result, []byte("RESULT: done\n"), 0o644)
	if told := s.fire("w1:p8", "done", ""); len(told) != 1 || told[0].title != "Lane fix-new has a result nobody is waiting for" ||
		s.told("fix-new") != [2]any{digestOf(t, result), nil} {
		t.Fatal(told)
	}
	if told := s.fire("w1:p1", "idle", ""); len(told) != 1 || !strings.HasPrefix(told[0].body, "Lanes: fix-new (done, result unread).") {
		t.Fatal(told)
	}
	s.fire("w1:p1", "working", "")
	s.deliver("fix-new", result)
	if told := s.fire("w1:p1", "idle", ""); len(told) != 0 {
		t.Error(told)
	}
}

func TestArmedLanesSettledLanesAndOtherPanesStaySilent(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newGuardScene)")
	s := newGuardScene(t)
	result := s.base + "/result-old.md"
	s.coordinate(map[string]string{"fix-db": "working", "fix-ui": "blocked", "fix-old": "idle"}, map[string]map[string]any{
		"fix-db": {"pane_id": "w1:p5"}, "fix-ui": {"pane_id": "w1:p6"}, "fix-old": {"pane_id": "w1:p7"}, "fix-gone": {"pane_id": "w1:p8"}})
	s.assign("fix-old", result, now()-60, true, true)
	os.WriteFile(result, []byte("RESULT: done\n"), 0o644)
	s.deliver("fix-old", result)
	s.arm("fix-db", ".pid")
	s.arm("fix-ui", ".watch", "lane", "watch", "fix-db", "fix-ui", "--foreground")
	if told := s.fire("w1:p1", "idle", ""); len(told) != 0 {
		t.Fatal(told)
	}
	if found, _ := filepath.Glob(s.lanes + "/.laneguard-idle-*"); len(found) != 0 {
		t.Fatal(found)
	}
	os.Remove(s.file("fix-db", ".pid"))
	s.setAgent("w1:p5", "idle")
	if told := append(s.fire("w1:p1", "done", ""), s.fire("w1:p3", "idle", "")...); len(told) != 0 {
		t.Error(told)
	}
}

func TestAWaitArmedOrWorkResumedDuringTheSettleStaysSilent(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newGuardScene)")
	s := newGuardScene(t)
	s.coordinate(map[string]string{"fix-db": "working"}, map[string]map[string]any{"fix-db": {"pane_id": "w1:p5"}})
	t.Setenv("LANE_GUARD_SETTLE_S", "1.5")
	pid := s.sleeper("lane", "wait", "fix-db")
	time.AfterFunc(300*time.Millisecond, func() { writeJSONFile(t, s.file("fix-db", ".pid"), map[string]any{"pid": pid}) })
	if told := s.fire("w1:p1", "idle", ""); len(told) != 0 {
		t.Fatal(told)
	}
	os.Remove(s.file("fix-db", ".pid"))
	time.AfterFunc(300*time.Millisecond, func() { s.setAgent("w1:p1", "working") })
	if told := s.fire("w1:p1", "idle", ""); len(told) != 0 {
		t.Fatal(told)
	}
	s.setAgent("w1:p1", "idle")
	t.Setenv("LANE_GUARD_SETTLE_S", "0")
	if told := s.fire("w1:p1", "idle", ""); len(told) != 1 {
		t.Error(told)
	}
}

func TestTheSettleIsLaneGuardSettleSBoundedAtFiveSeconds(t *testing.T) {
	unsetenv(t, "LANE_GUARD_SETTLE_S")
	t.Setenv("HERDR_LANEGUARD_SETTLE_S", "0.5")
	if SettleS(nil) != 3.0 {
		t.Fatal(SettleS(nil))
	}
	for value, settle := range map[string]float64{"1.5": 1.5, "60": 5.0, "-1": 0.0, "soon": 3.0, "": 3.0} {
		t.Setenv("LANE_GUARD_SETTLE_S", value)
		if SettleS(nil) != settle {
			t.Errorf("%q: %v", value, SettleS(nil))
		}
	}
}

func TestALaneOnAnotherMachineIsNamedAsFarAsLocalRecordsAllow(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newGuardScene)")
	s := newGuardScene(t)
	s.coordinate(nil, nil)
	s.record("far", ".forward", map[string]any{"pane_id": "w1:p5", "machine": "box2", "coordinator": "w1:p1"})
	s.record("fix-db", ".lane", map[string]any{"pane_id": "w3:p2", "coordinator": "w1:p1", "coordinator_machine": "mac"})
	s.pane("w3:p2", "fix-db", "working", "fix-db")
	told := s.fire("w1:p1", "idle", "")
	if len(told) != 1 || !strings.HasPrefix(told[0].body, "Lanes: far (on box2, state not known here).") ||
		!strings.Contains(told[0].body, "lane watch far ") || strings.Contains(told[0].body, "fix-db") || s.fake.Called("named_agent_state", "far") {
		t.Fatal(told)
	}
	s.fire("w1:p1", "working", "")
	cursor := s.lanes + "/far/.meta/cursor-w1:p1"
	writeJSONFile(t, cursor, map[string]any{"caller": "w1:p1", "send_id": "s1", "sent": now() - 60, "result": "abc"})
	if told = s.fire("w1:p1", "idle", ""); len(told) != 0 {
		t.Fatal(told)
	}
	s.fire("w1:p1", "working", "")
	os.Remove(cursor)
	if told = s.fire("w1:p1", "idle", ""); len(told) != 1 {
		t.Fatal(told)
	}
	s.fire("w1:p1", "working", "")
	s.arm("far", ".watch", "lane", "watch", "far")
	if told = s.fire("w1:p1", "idle", ""); len(told) != 0 {
		t.Error(told)
	}
}

func TestInternalErrorsInTheCoordinatorCheckAreSilent(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newGuardScene)")
	s := newGuardScene(t)
	s.coordinate(map[string]string{"fix-db": "working"}, map[string]map[string]any{"fix-db": {"pane_id": "w1:p5"}})
	s.fake.paneState = func(string) (string, error) { return "", errors.New("herdr: not found") }
	if told := s.fire("w1:p1", "idle", ""); len(told) != 0 {
		t.Fatal(told)
	}
	s.fake.paneState = nil
	os.Chmod(s.lanes, 0o555)
	told := s.fire("w1:p1", "idle", "")
	os.Chmod(s.lanes, 0o755)
	if len(told) != 0 {
		t.Fatal(told)
	}
	os.MkdirAll(s.lanes+"/broken/.meta", 0o755)
	os.WriteFile(s.lanes+"/broken/.meta/lane.json", []byte("not json"), 0o644)
	if told = s.fire("w1:p1", "idle", ""); len(told) != 1 {
		t.Error(told)
	}
}

func TestAGoneServicePaneGoesToMuxServiceClosedForTheProvider(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newGuardScene)")
	for _, name := range []string{"herdr", "rex"} {
		t.Run(name, func(t *testing.T) {
			s := newGuardScene(t)
			s.expectService()
			keys := map[string][]string{"herdr": {"pane_id", "tab_id", "workspace_id"}, "rex": {"block_id", "window_id", "session_id"}}[name]
			s.fake.name, s.fake.idKeys = name, keys
			s.fake.childEnv = func() ([]provider.KV, error) {
				return []provider.KV{{Key: "CLI", Value: s.base + "/cli-bin/mux-cli"}}, nil
			}
			records := s.services
			if name == "rex" {
				records = s.state + "/loomux-service/rex"
			}
			os.MkdirAll(records, 0o755)
			writeJSONFile(t, records+"/tunnel.json", map[string]any{keys[0]: "w1:p6", "token": "generation"})
			if name == "rex" {
				os.Remove(s.services + "/tunnel.json")
				writeJSONFile(t, records+"/other.json", map[string]any{"pane_id": "w1:p6", "token": "not-rex"})
			}
			called := "closed w1:p6 --name tunnel --token generation LOOMUX_BACKEND=" + name + " PATH=" + s.base + "/cli-bin"
			for _, kind := range []string{"pane.exited", "pane.closed", "pane_closed"} {
				os.Remove(s.log)
				if told := s.fire("w1:p6", "", kind); len(told) != 0 || strings.Join(s.servicesCalled(), "|") != called {
					t.Errorf("%s: %v %q", kind, told, s.servicesCalled())
				}
			}
		})
	}
}

func TestADeliberatelyStoppedOrGoneServiceAndOtherPanesAreNotPassedOn(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newGuardScene)")
	s := newGuardScene(t)
	s.expectService()
	s.fake.name = "herdr"
	record := s.services + "/tunnel.json"
	s.fire("w1:p6", "", "pane.closed")
	if called := strings.Join(s.servicesCalled(), "|"); called != "closed w1:p6 LOOMUX_BACKEND=herdr PATH=/fake" {
		t.Fatal(called)
	}
	for _, stopped := range []string{"stopped_at", "gone_at"} {
		os.Remove(s.log)
		writeJSONFile(t, record, map[string]any{"pane_id": "w1:p6", "token": "generation", stopped: 1})
		s.fire("w1:p6", "", "pane.exited")
		if len(s.servicesCalled()) != 0 {
			t.Fatal(stopped, s.servicesCalled())
		}
	}
	writeJSONFile(t, record, map[string]any{"pane_id": "w1:p6"})
	s.fire("w1:p4", "", "pane.closed")
	for _, status := range []string{"blocked", "idle", "done", "working"} {
		s.fire("w1:p6", status, "")
	}
	if len(s.servicesCalled()) != 0 {
		t.Fatal(s.servicesCalled())
	}
	s.noServiceTool()
	s.fire("w1:p6", "", "pane.closed")
	if len(s.servicesCalled()) != 0 {
		t.Error(s.servicesCalled())
	}
}

func TestAProviderWithoutServiceRecordsStillTellsAGoneCoordinator(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newGuardScene)")
	s := newGuardScene(t)
	s.record("fix-auth", ".lane", map[string]any{"pane_id": "w1:p4", "coordinator": "w1:p6"})
	if told := s.fire("w1:p6", "", "pane.closed"); len(told) != 1 || told[0].title != "Coordinator pane w1:p6 is gone with 1 open lane(s)" ||
		len(s.servicesCalled()) != 0 {
		t.Error(told)
	}
}

func TestAGuardSceneNamesItsOwnInertStandInAsTheServiceTool(t *testing.T) {
	s := newGuardScene(t)
	info, err := os.Stat(s.serviceBn)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 != 0 || filepath.Dir(s.serviceBn) != s.base {
		t.Fatalf("the stand-in %s: %v %v", s.serviceBn, info, err)
	}
	if named := shared.ConstantString("mux_lane.guard.SERVICE_BIN", ServiceBin); named != s.serviceBn || serviceTool() != s.serviceBn {
		t.Fatalf("SERVICE_BIN %q, the guard's tool %q: want the stand-in %q", named, serviceTool(), s.serviceBn)
	}
	if !strings.Contains(fileText(s.serviceBn), "exit 70") || s.fake.serviceRuns != 0 || len(s.servicesCalled()) != 0 {
		t.Error(fileText(s.serviceBn), s.fake.serviceRuns, s.servicesCalled())
	}
}
