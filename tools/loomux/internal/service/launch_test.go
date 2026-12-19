package service

// test_mux_service_generic.py, start (the end of the wait, refusals, failed opens, the lane) and restart.

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// test_an_exit_before_ready_and_a_pane_closed_before_ready_end_the_wait_at_once
func TestAnExitBeforeReadyAndAPaneClosedBeforeReadyEndTheWaitAtOnce(t *testing.T) {
	root := home(t)
	svc, fake, _ := service(t)
	fake.ready = false
	fake.onOpen = func(string) {
		go func() {
			deadline := time.Now().Add(3 * time.Second)
			var data Record
			for time.Now().Before(deadline) {
				if data = svc.Store.Read("boom"); data != nil && data.Truthy("runner_pid") {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			data.Set("exits", int64(1))
			data.Set("exit", object("code", int64(4), "at", Now()))
			svc.Store.Write("boom", data)
		}()
	}
	began := time.Now()
	_, err := start(svc, root, "boom", nil, startOptions{ready: ptr("ready"), timeoutS: int64(30)})
	refused(t, err, `^boom exited before it was ready \(exit code 4\)\. boom: `)
	if time.Since(began) >= 10*time.Second {
		t.Fatal("waited")
	}
	fake.onOpen = func(label string) {
		time.AfterFunc(100*time.Millisecond, func() {
			for _, pane := range fake.panes(label) {
				fake.vanish(pane)
			}
		})
	}
	_, err = start(svc, root, "gone", nil, startOptions{ready: ptr("ready"), timeoutS: int64(30)})
	refused(t, err, `^gone: its pane closed before it was ready\. gone: `)
}

// test_a_stray_labeled_pane_anywhere_is_refused_with_the_providers_read_hint
func TestAStrayLabeledPaneAnywhereIsRefusedWithTheProvidersReadHint(t *testing.T) {
	root := home(t)
	svc, fake, _ := service(t)
	stray := fake.addPane("svc-web", "ws2")
	_, err := start(svc, root, "web", nil, startOptions{})
	want(t, fmt.Sprint(err), fmt.Sprintf("pane %s is labeled svc-web but loomux-service has no record of it (left over or "+
		"started by hand); read it (fake read %s) and close it yourself, then start again", stray, stray))
	if svc.Store.Read("web") != nil || !fake.called("list_panes", nil) {
		t.Fatal("a record, or not every workspace listed")
	}
}

// test_a_failed_open_puts_the_previous_record_back_and_never_over_a_newer_one
func TestAFailedOpenPutsThePreviousRecordBackAndNeverOverANewerOne(t *testing.T) {
	root := home(t)
	svc, fake, _ := service(t)
	stopped := object("cwd", "/srv", "command", []any{"old"}, "token", "old1", "stopped_at", Now()-9,
		"workspace_id", "ws1")
	svc.Store.Write("web", stopped)
	fake.failOpen = "injected_failure"
	_, err := start(svc, root, "web", nil, startOptions{})
	refused(t, err, "refused")
	if !same(svc.Store.Read("web"), stopped) {
		t.Fatal("the stopped record was not put back")
	}
	os.Remove(svc.Store.Path("web"))
	fake.failOpen = "injected_failure"
	if _, err := start(svc, root, "web", nil, startOptions{}); err == nil {
		t.Fatal("opened")
	}
	if svc.Store.Read("web") != nil {
		t.Fatal("a record left")
	}
	newer := object("cwd", "/srv", "command", []any{"new"}, "token", "new1", "workspace_id", "ws1",
		"pane_id", "ws1:p77")
	fake.onOpen = func(string) { svc.Store.Write("web", newer) }
	fake.failOpen = "injected_failure"
	if _, err := start(svc, root, "web", nil, startOptions{}); err == nil {
		t.Fatal("opened")
	}
	if !same(svc.Store.Read("web"), newer) {
		t.Fatal("the newer record was replaced")
	}
}

// test_a_closed_hook_for_the_old_pane_during_a_launch_leaves_the_new_record
func TestAClosedHookForTheOldPaneDuringALaunchLeavesTheNewRecord(t *testing.T) {
	root := home(t)
	svc, fake, _ := service(t, shared.PaneStateHook)
	svc.Store.Write("web", object("cwd", "/srv", "command", []any{"old"}, "token", "old1", "workspace_id", "ws1",
		"pane_id", "ws1:p50"))
	fake.onOpen = func(string) { svc.Closed("ws1:p50", "", "", false) }
	mustStart(t, svc, root, "web", nil, startOptions{})
	record := svc.Store.Read("web")
	if record.Value("token") == "old1" || record.Has("gone_at") || !fake.has(record.Str("pane_id")) {
		t.Fatal(jsonvalue.Dump(record))
	}
	want(t, []int{len(fake.notices()), len(fake.sidebar())}, []int{0, 0})
}

// test_the_lane_a_service_runs_for
func TestTheLaneAServiceRunsFor(t *testing.T) {
	root := home(t)
	svc, _, _ := service(t)
	begin := func(name string, guard Record) Record {
		t.Helper()
		mustStart(t, svc, root, name, []string{"true"}, startOptions{lane: guard})
		return svc.Store.Read(name)
	}
	want(t, jsonvalue.Dump(begin("api", object("name", "lane-x")).Value("lane")), `{"name": "lane-x"}`)
	os.Setenv("LOOMATIC_LANE", "lane-y")
	want(t, jsonvalue.Dump(begin("db", object("name", "other")).Value("lane")), `{"name": "lane-y"}`)
	os.Unsetenv("LOOMATIC_LANE")
	if begin("web", nil).Has("lane") {
		t.Fatal("a coordinator's service has a lane")
	}
	for index, marks := range []map[string]string{{"LOOMATIC_LANE_SHIMS": "/old/shims"},
		{"LOOMATIC_LANE_GENERATION": "3"}, {"DOTFILES_LANE": "lane-y"}} {
		for key, value := range marks {
			os.Setenv(key, value)
		}
		want(t, jsonvalue.Dump(begin(fmt.Sprintf("un%d", index), nil).Value("lane")), `{"name": "(unnamed)"}`)
		for key := range marks {
			os.Unsetenv(key)
		}
	}
}

// test_restart_stops_it_and_starts_again_with_the_recorded_spec_lane_and_pin
func TestRestartStopsItAndStartsAgainWithTheRecordedSpecLaneAndPin(t *testing.T) {
	root := home(t)
	svc, fake, _ := service(t)
	os.Setenv("LOOMATIC_LANE", "lane-x")
	mustStart(t, svc, root, "tunnel", []string{"ssh", "-N", "box"}, startOptions{ready: ptr("forward"),
		respawn: float64(30), workspace: ptr("other")})
	first := svc.Store.Read("tunnel")
	want(t, jsonvalue.Dump(first.Value("lane")), `{"name": "lane-x"}`)
	os.Unsetenv("LOOMATIC_LANE")
	code, err := svc.Restart("tunnel", nil, nil)
	want(t, []any{code, err}, []any{0, nil})
	second := svc.Store.Read("tunnel")
	if fake.has(first.Str("pane_id")) || !fake.has(second.Str("pane_id")) || second.Value("token") == first.Value("token") {
		t.Fatal("not restarted")
	}
	for _, key := range []string{"cwd", "command", "ready", "timeout_s", "respawn", "workspace_id",
		"workspace_override", "lane"} {
		want(t, jsonvalue.Dump(second.Value(key)), jsonvalue.Dump(first.Value(key)))
	}
	os.Setenv("LOOMATIC_LANE", "lane-y")
	code, err = svc.Restart("tunnel", ptr("services"), nil)
	want(t, []any{code, err}, []any{0, nil})
	third := svc.Store.Read("tunnel")
	want(t, jsonvalue.Dump(third.Value("lane")), `{"name": "lane-y"}`)
	if third.Has("workspace_override") || fake.workspacesByID()[third.Str("workspace_id")] != "services" {
		t.Fatal(jsonvalue.Dump(third))
	}
	_, err = svc.Restart("ghost", nil, nil)
	refused(t, err, "ghost was not started by loomux-service; start it with loomux-service start")
}

// test_restart_refuses_a_pinned_workspace_that_is_gone_before_stopping_and_takes_an_override
func TestRestartRefusesAPinnedWorkspaceThatIsGoneBeforeStoppingAndTakesAnOverride(t *testing.T) {
	root := home(t)
	svc, fake, _ := service(t)
	mustStart(t, svc, root, "web", nil, startOptions{workspace: ptr("other")})
	record := svc.Store.Read("web")
	fake.dropWorkspace("ws2")
	_, err := svc.Restart("web", nil, nil)
	refused(t, err, `web: workspace 'ws2' no longer exists; pass --workspace with a current workspace ID or label$`)
	if !same(svc.Store.Read("web"), record) || !fake.has(record.Str("pane_id")) {
		t.Fatal("something stopped")
	}
	code, err := svc.Restart("web", ptr("work"), nil)
	want(t, []any{code, err}, []any{0, nil})
	record = svc.Store.Read("web")
	want(t, []any{record.Value("workspace_id"), record.Value("session_label"), record.Value("workspace_override")},
		[]any{"ws1", "work", true})
}

// test_a_service_from_a_callers_workspace_restarts_into_services
func TestAServiceFromACallersWorkspaceRestartsIntoServices(t *testing.T) {
	root := home(t)
	svc, fake, _ := service(t)
	svc.Store.Write("web", object("cwd", filepath.Join(root, "project"), "command", []any{"sleep", "60"},
		"token", "old1", "workspace_id", "ws1", "session_label", "work", "stopped_at", Now()))
	code, err := svc.Restart("web", nil, nil)
	want(t, []any{code, err}, []any{0, nil})
	record := svc.Store.Read("web")
	if fake.workspacesByID()[record.Str("workspace_id")] != "services" || record.Has("workspace_override") {
		t.Fatal(jsonvalue.Dump(record))
	}
}
