package service

// test_mux_service_generic.py, start.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
)

// test_start_opens_the_services_workspace_once_records_the_pane_and_refuses_a_duplicate
func TestStartOpensTheServicesWorkspaceOnceRecordsThePaneAndRefusesADuplicate(t *testing.T) {
	root := home(t)
	svc, fake, out := service(t)
	mustStart(t, svc, root, "web", []string{"npm", "run", "dev"}, startOptions{ready: ptr("Listening")})
	panes := fake.panes("svc-web")
	want(t, len(panes), 1)
	pane := panes[0]
	record := svc.Store.Read("web")
	workspace := record.Str("workspace_id")
	want(t, fake.workspacesByID()[workspace], "services")
	if !fake.called("open_workspace", "services", "svc-web") {
		t.Fatal("no open_workspace")
	}
	var opened *fakes.Pane
	fake.do(func() { opened = fake.Panes[pane] })
	want(t, opened.Argv, []string{"/lib/loomux-service-runner", "run", "web", "--token", record.Str("token"), "--", "npm",
		"run", "dev"})
	want(t, opened.Env, map[string]string{"FAKE_CLI": "/fake/cli", "XDG_STATE_HOME": filepath.Join(root, "state"),
		"LOOMUX_SERVICE_STOP_S": "2", "LOOMUX_SERVICE_POLL_S": "0.02"})
	want(t, []any{record.Value("pane_id"), record.Value("health"), record.Value("backend"),
		record.Value("session_label")}, []any{pane, "up", "fake", "services"})
	project, _ := filepath.EvalSymlinks(filepath.Join(root, "project"))
	want(t, []any{record.Value("cwd"), jsonvalue.Dump(record.Value("command")), record.Value("ready"),
		jsonvalue.Dump(record.Value("timeout_s")), record.Value("respawn")},
		[]any{project, `["npm", "run", "dev"]`, "Listening", "5", nil})
	if record.Has("workspace_override") {
		t.Fatal("pinned")
	}
	stdout, _ := out.take()
	want(t, stdout, fmt.Sprintf("started web: workspace %s, pane %s; stop with: loomux-service stop web\n", workspace,
		pane))
	mustStart(t, svc, root, "api", []string{"true"}, startOptions{})
	want(t, svc.Store.Read("api").Value("workspace_id"), workspace)
	want(t, len(fake.named("open_workspace")), 1)
	_, err := start(svc, root, "web", []string{"true"}, startOptions{})
	refused(t, err, regexp.QuoteMeta(fmt.Sprintf("web already has pane %s (running); restart it: loomux-service restart "+
		"web, or stop it: loomux-service stop web", pane)))
	want(t, len(fake.panes("svc-web")), 1)
}

// test_start_says_its_respawn_and_a_machine_names_itself_in_the_hints
func TestStartSaysItsRespawnAndAMachineNamesItselfInTheHints(t *testing.T) {
	root := home(t)
	os.Setenv("LOOMUX_SERVICE_MACHINE", "box2")
	svc, _, out := service(t)
	mustStart(t, svc, root, "tunnel", []string{"ssh", "-N", "box"}, startOptions{respawn: 0.5})
	stdout, _ := out.take()
	if !strings.HasSuffix(stdout, "; stop with: loomux-service stop tunnel --machine box2; respawns 0.5 s after each "+
		"exit\n") {
		t.Fatal(stdout)
	}
	want(t, svc.Store.Read("tunnel").Value("machine"), "box2")
}

// test_a_named_workspace_is_pinned_and_services_is_the_unpinned_default
func TestANamedWorkspaceIsPinnedAndServicesIsTheUnpinnedDefault(t *testing.T) {
	root := home(t)
	svc, fake, _ := service(t)
	mustStart(t, svc, root, "web", nil, startOptions{workspace: ptr("other")})
	record := svc.Store.Read("web")
	want(t, []any{record.Value("workspace_id"), record.Value("session_label"), record.Value("workspace_override")},
		[]any{"ws2", "other", true})
	mustStart(t, svc, root, "api", nil, startOptions{workspace: ptr("services")})
	record = svc.Store.Read("api")
	want(t, fake.workspacesByID()[record.Str("workspace_id")], "services")
	if record.Has("workspace_override") {
		t.Fatal("pinned")
	}
}

// test_a_services_workspace_gone_meanwhile_is_opened_again
func TestAServicesWorkspaceGoneMeanwhileIsOpenedAgain(t *testing.T) {
	root := home(t)
	svc, fake, _ := service(t)
	fake.do(func() {
		fake.WorkspaceList = append(fake.WorkspaceList, [2]string{"ws9", "services"})
		fake.failOpen = provider.WorkspaceGone
	})
	mustStart(t, svc, root, "web", nil, startOptions{})
	record := svc.Store.Read("web")
	if record.Str("workspace_id") == "ws9" || fake.workspacesByID()[record.Str("workspace_id")] != "services" {
		t.Fatal(jsonvalue.Dump(record))
	}
	fake.do(func() { fake.failOpen = provider.WorkspaceGone })
	_, err := start(svc, root, "api", nil, startOptions{workspace: ptr("ws2")})
	refused(t, err, "no fake workspace ws2")
	if svc.Store.Read("api") != nil {
		t.Fatal("a record left")
	}
}

// test_ready_and_cwd_are_checked_before_anything_opens
func TestReadyAndCwdAreCheckedBeforeAnythingOpens(t *testing.T) {
	root := home(t)
	svc, fake, _ := service(t)
	_, err := start(svc, root, "web", nil, startOptions{ready: ptr("[")})
	refused(t, err, `--ready '\[' is not a valid regex`)
	_, err = start(svc, root, "web", nil, startOptions{cwd: filepath.Join(root, "missing")})
	refused(t, err, `--cwd .*missing is not a directory`)
	if svc.Store.Read("web") != nil || len(fake.panes("svc-web")) > 0 || len(fake.named("open_pane"))+
		len(fake.named("open_workspace")) > 0 {
		t.Fatal("something opened")
	}
}

// test_without_ready_start_waits_for_the_runner_and_fails_when_it_never_begins
func TestWithoutReadyStartWaitsForTheRunnerAndFailsWhenItNeverBegins(t *testing.T) {
	root := home(t)
	saved := StartS
	StartS = 0.3
	t.Cleanup(func() { StartS = saved })
	svc, fake, _ := service(t)
	fake.begin = false
	_, err := start(svc, root, "web", []string{"sleep", "60"}, startOptions{})
	panes := fake.panes("svc-web")
	want(t, len(panes), 1)
	if err == nil || !strings.HasPrefix(err.Error(), "web: its runner did not begin within 0.3 s. web: workspace ") {
		t.Fatal(err)
	}
	contains(t, err.Error(), fmt.Sprintf("pane %s; stop with: loomux-service stop web", panes[0]))
}

// test_not_ready_says_its_last_output_and_leaves_the_service_up
func TestNotReadySaysItsLastOutputAndLeavesTheServiceUp(t *testing.T) {
	root := home(t)
	svc, fake, _ := service(t)
	fake.ready = false
	fake.onOpen = func(label string) {
		time.AfterFunc(50*time.Millisecond, func() {
			fake.do(func() {
				for _, pane := range fake.Panes {
					if pane.Label == label {
						pane.Screen = "booting\nTraceback: port 8000 already in use\n"
					}
				}
			})
		})
	}
	_, err := start(svc, root, "api", []string{"./serve"}, startOptions{ready: ptr("ready"), timeoutS: 0.5})
	if err == nil || !strings.HasPrefix(err.Error(), "api not ready after 0.5 s; it is still running. api: workspace ") ||
		!strings.HasSuffix(err.Error(), "\nbooting\nTraceback: port 8000 already in use") {
		t.Fatal(err)
	}
	record := svc.Store.Read("api")
	if record.Value("health") != "starting" || !fake.has(record.Str("pane_id")) {
		t.Fatal(jsonvalue.Dump(record))
	}
	state, _, _ := svc.StateOf("api", record)
	want(t, state, "running, not ready yet")
}

// test_a_start_that_is_not_ready_keeps_the_previous_spec_for_restart_and_stop
func TestAStartThatIsNotReadyKeepsThePreviousSpecForRestartAndStop(t *testing.T) {
	root := home(t)
	svc, fake, _ := service(t)
	mustStart(t, svc, root, "web", []string{"old"}, startOptions{workspace: ptr("other")})
	want(t, svc.Stop([]string{"web"}), 0)
	mustStart(t, svc, root, "web", []string{"fine"}, startOptions{})
	if svc.Store.Read("web").Has("retry_spec") {
		t.Fatal("retry_spec kept")
	}
	for _, then := range []string{"restart", "stop"} {
		want(t, svc.Stop([]string{"web"}), 0)
		want(t, jsonvalue.Dump(svc.Store.Read("web").Value("command")), `["fine"]`)
		before := svc.Store.Read("web")
		fake.do(func() { fake.ready = false })
		_, err := start(svc, root, "web", []string{"new"}, startOptions{ready: ptr("ready"), timeoutS: 0.3})
		refused(t, err, `^web not ready after 0\.3 s; it is still running\.`)
		fake.do(func() { fake.ready = true })
		record := svc.Store.Read("web")
		state, _, _ := svc.StateOf("web", record)
		want(t, []any{jsonvalue.Dump(record.Value("command")), state}, []any{`["new"]`, "running, not ready yet"})
		expected := object()
		for _, key := range launchSpec {
			if before.Has(key) && key != "token" {
				expected.Set(key, before.Value(key))
			}
		}
		want(t, jsonvalue.Dump(record.Value("retry_spec")), jsonvalue.Dump(expected))
		if then == "restart" {
			code, err := svc.Restart("web", nil, nil)
			want(t, []any{code, err}, []any{0, nil})
			record = svc.Store.Read("web")
			want(t, []any{jsonvalue.Dump(record.Value("command")), record.Value("ready"), record.Value("workspace_id")},
				[]any{`["fine"]`, nil, before.Value("workspace_id")})
		} else {
			want(t, svc.Stop([]string{"web"}), 0)
			record = svc.Store.Read("web")
			want(t, []any{jsonvalue.Dump(record.Value("command")), record.Value("workspace_id")},
				[]any{`["fine"]`, before.Value("workspace_id")})
			if !record.Truthy("stopped_at") {
				t.Fatal("not stopped")
			}
		}
		if record.Has("retry_spec") {
			t.Fatal("retry_spec kept")
		}
	}
}
