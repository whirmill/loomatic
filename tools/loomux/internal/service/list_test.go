package service

// test_mux_service_generic.py, list, the pane-state hook and the lifecycle's routing.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
	"golang.org/x/sys/unix"
)

// test_list_says_each_state_with_the_command_to_act_on_it
func TestListSaysEachStateWithTheCommandToActOnIt(t *testing.T) {
	root := home(t)
	svc, fake, out := service(t)
	mustStart(t, svc, root, "run1", []string{"sleep", "60"}, startOptions{})
	pane := svc.Store.Read("run1").Str("pane_id")
	now := Now()
	svc.Store.Write("idle", object("command", []any{"true"}, "token", "t1", "pane_id", pane, "shell_pid", int64(1),
		"exit", object("code", int64(3), "at", now), "health", "down"))
	svc.Store.Write("gone", object("command", []any{"true"}, "token", "t2", "pane_id", "ws1:p99", "gone_at", now))
	svc.Store.Write("lost", object("command", []any{"true"}, "token", "t3", "pane_id", "ws1:p98"))
	svc.Store.Write("away", object("command", []any{"true"}, "token", "t4", "pane_id", "ws1:p97",
		"runner_pid", int64(os.Getpid()), "runner_started", shared.PidStarted(os.Getpid())))
	fake.setPane(pane, func(p *fakes.Pane) { p.Label = "svc-idle" })
	fake.addPane("svc-run1", "")
	out.take()
	svc.List()
	stdout, _ := out.take()
	rows := map[string][]string{}
	for _, line := range strings.Split(strings.TrimRight(stdout, "\n"), "\n") {
		fields := strings.Split(line, "\t")
		rows[fields[0]] = fields
	}
	if !strings.HasPrefix(rows["idle"][1], "exited (code 3 at ") || !strings.HasSuffix(rows["idle"][1], ", shell idle)") {
		t.Fatal(rows["idle"])
	}
	want(t, rows["idle"][4], "restart: loomux-service restart idle; stop: loomux-service stop idle")
	if !strings.HasPrefix(rows["gone"][1], "gone (closed by hand at ") {
		t.Fatal(rows["gone"])
	}
	want(t, rows["lost"][1:3], []string{"gone", "ws1:p98"})
	want(t, rows["away"][1], fmt.Sprintf("running, detached (Fake no longer finds pane ws1:p97; runner pid %d still "+
		"runs)", os.Getpid()))
	want(t, rows["away"][4], fmt.Sprintf("stop: kill %d (its runner), then loomux-service stop away", os.Getpid()))
}

// test_closed_records_a_gone_pane_once_and_needs_the_pane_state_hook
func TestClosedRecordsAGonePaneOnceAndNeedsThePaneStateHook(t *testing.T) {
	for _, hook := range []bool{true, false} {
		t.Run(map[bool]string{true: "pane-state-hook", false: "without"}[hook], func(t *testing.T) {
			root := home(t)
			var capabilities []shared.Capability
			if hook {
				capabilities = append(capabilities, shared.PaneStateHook)
			}
			svc, fake, out := service(t, capabilities...)
			if !hook {
				fake.name = "rex"
			}
			mustStart(t, svc, root, "web", nil, startOptions{})
			record := svc.Store.Read("web")
			pane := record.Str("pane_id")
			fake.vanish(pane)
			if !hook {
				want(t, svc.Main([]string{"closed", pane, "--name", "web"}), shared.ExUnavailable)
				_, stderr := out.take()
				contains(t, stderr, shared.PaneStateHook.Flag)
				if !same(svc.Store.Read("web"), record) {
					t.Fatal("the record changed")
				}
				return
			}
			want(t, svc.Main([]string{"closed", pane, "--name", "web", "--token", "other"}), 0)
			if svc.Store.Read("web").Has("gone_at") {
				t.Fatal("another run's event")
			}
			want(t, svc.Main([]string{"closed", pane}), 0)
			if !svc.Store.Read("web").Truthy("gone_at") {
				t.Fatal("not gone")
			}
			want(t, fake.notices(), []fakes.Notice{{Title: "Service web: its pane closed", Body: fmt.Sprintf("Pane %s "+
				"closed while the service ran (closed by hand, or its shell ended). Restart: loomux-service restart web",
				pane), Sound: "request", Whole: true}})
			want(t, svc.Main([]string{"closed", pane}), 0)
			want(t, len(fake.notices()), 1)
			svc.Store.Write("api", object("command", []any{"true"}, "token", "a1", "pane_id", fake.addPane("svc-api", "")))
			want(t, svc.Main([]string{"closed", svc.Store.Read("api").Str("pane_id")}), 0)
			svc.Store.Write("db", object("command", []any{"true"}, "token", "d1", "pane_id", "ws1:p90",
				"stopping_at", Now()))
			svc.Store.Write("job", object("command", []any{"true"}, "token", "j1", "pane_id", "ws1:p91",
				"exit", object("code", int64(0), "at", Now())))
			svc.Main([]string{"closed", "ws1:p90"})
			svc.Main([]string{"closed", "ws1:p91"})
			if svc.Store.Read("api").Has("gone_at") || svc.Store.Read("db").Has("gone_at") ||
				!svc.Store.Read("job").Truthy("gone_at") || len(fake.notices()) != 1 {
				t.Fatal("not quiet")
			}
		})
	}
}

// test_the_lifecycle_routes_each_action_and_says_errors_as_prog_action
func TestTheLifecycleRoutesEachActionAndSaysErrorsAsProgAction(t *testing.T) {
	root := home(t)
	svc, _, out := service(t)
	svc.Store.Write("svc", object("command", []any{"sleep", "5"}, "token", "t", "stopped_at", Now(),
		"cwd", filepath.Join(root, "project")))
	want(t, svc.Main([]string{"stop", "svc"}), 0)
	stdout, _ := out.take()
	contains(t, stdout, "svc: already stopped")
	want(t, svc.Main([]string{"restart", "nope"}), 1)
	_, stderr := out.take()
	want(t, stderr, "loomux-service restart: nope was not started by loomux-service; start it with loomux-service start\n")
	want(t, svc.Main([]string{"start", "Bad_Name", "--cwd", "/tmp", "--", "true"}), 2)
	_, stderr = out.take()
	contains(t, stderr, "the name must be lowercase kebab, at most 28 characters (the pane is svc-<name>)")
}

// test_a_running_service_is_listed_with_its_stop_and_a_start_outside_any_pane_opens_in_services
func TestARunningServiceIsListedWithItsStopAndAStartOutsideAnyPaneOpensInServices(t *testing.T) {
	root := home(t)
	svc, fake, out := service(t)
	fake.Own = ""
	mustStart(t, svc, root, "web", []string{"sh", "-c", "exec sleep 600"}, startOptions{ready: ptr("up")})
	record := svc.Store.Read("web")
	want(t, record.Value("session_label"), "services")
	if len(fake.named("own_workspace")) > 0 {
		t.Fatal("asked the caller's workspace")
	}
	out.take()
	svc.List()
	stdout, _ := out.take()
	want(t, stdout, fmt.Sprintf("web\trunning\t%s\tsh -c 'exec sleep 600'\tstop: loomux-service stop web\n",
		record.Str("pane_id")))
}

// test_every_action_checks_the_name_and_one_operation_per_name_runs_at_a_time
func TestEveryActionChecksTheNameAndOneOperationPerNameRunsAtATime(t *testing.T) {
	root := home(t)
	svc, fake, out := service(t)
	outside := filepath.Join(filepath.Dir(svc.Store.Dir()), "escape.json")
	os.MkdirAll(filepath.Dir(outside), 0o755)
	os.WriteFile(outside, []byte(`{"pane_id": "ws1:p99", "gone_at": 1.0, "token": "t", "cwd": "/tmp", `+
		`"command": ["true"]}`), 0o644)
	calls := len(fake.calls())
	project := filepath.Join(root, "project")
	for _, args := range [][]string{{"stop", "../escape"}, {"stop", "ok", "../escape"}, {"restart", "../escape"},
		{"start", "../escape", "--cwd", project, "--", "true"}, {"run", "../escape", "--token", "t", "--", "true"}} {
		want(t, svc.Main(args), 2)
		_, stderr := out.take()
		contains(t, stderr, "the name must be lowercase kebab")
	}
	want(t, svc.Main([]string{"start", "x", "--cwd", project, "--respawn", "0", "--", "true"}), 2)
	if _, err := os.Stat(outside); err != nil || len(fake.calls()) != calls {
		t.Fatal("reached a file or the provider")
	}
	mustStart(t, svc, root, "web", nil, startOptions{})
	held, _ := os.OpenFile(filepath.Join(svc.Store.Dir(), ".web.operation.lock"), os.O_CREATE|os.O_APPEND|os.O_WRONLY,
		0o644)
	unix.Flock(int(held.Fd()), unix.LOCK_EX)
	for _, args := range [][]string{{"stop", "web"}, {"restart", "web"},
		{"start", "web", "--cwd", project, "--", "true"}} {
		out.take()
		want(t, svc.Main(args), 1)
		stdout, stderr := out.take()
		contains(t, stdout+stderr, "web: another start, stop or restart is in progress")
	}
	mustStart(t, svc, root, "api", nil, startOptions{})
	want(t, svc.Stop([]string{"api"}), 0)
	held.Close()
	state, _, _ := svc.StateOf("web", svc.Store.Read("web"))
	if !strings.HasPrefix(state, "running") {
		t.Fatal(state)
	}
}

// test_concurrent_starts_open_exactly_one_services_workspace
func TestConcurrentStartsOpenExactlyOneServicesWorkspace(t *testing.T) {
	root := home(t)
	svc, fake, _ := service(t)
	fake.slow = 250 * time.Millisecond
	var wg sync.WaitGroup
	results := make([]error, 2)
	for index, name := range []string{"alpha", "beta"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, results[index] = start(svc, root, name, []string{"sh", "-c", "exec sleep 600"}, startOptions{})
		}()
	}
	wg.Wait()
	want(t, results, []error{nil, nil})
	var services []string
	for id, label := range fake.workspacesByID() {
		if label == "services" {
			services = append(services, id)
		}
	}
	want(t, len(services), 1)
	var opened []string
	for _, call := range fake.calls() {
		if call[0] == "open_workspace" || call[0] == "open_pane" {
			opened = append(opened, call[0].(string))
		}
	}
	want(t, opened, []string{"open_workspace", "open_pane"})
	for _, name := range []string{"alpha", "beta"} {
		record := svc.Store.Read(name)
		want(t, []any{record.Value("workspace_id"), record.Value("session_label")}, []any{services[0], "services"})
	}
}

// test_a_services_workspace_closed_by_hand_is_opened_again_and_an_empty_one_is_reused
func TestAServicesWorkspaceClosedByHandIsOpenedAgainAndAnEmptyOneIsReused(t *testing.T) {
	root := home(t)
	svc, fake, _ := service(t)
	mustStart(t, svc, root, "first", nil, startOptions{})
	old := svc.Store.Read("first").Str("workspace_id")
	want(t, svc.Stop([]string{"first"}), 0)
	fake.dropWorkspace(old)
	mustStart(t, svc, root, "second", nil, startOptions{})
	fresh := svc.Store.Read("second").Str("workspace_id")
	want(t, fake.workspacesByID()[fresh], "services")
	want(t, len(fake.named("open_workspace")), 2)
	count := 0
	for _, label := range fake.workspacesByID() {
		if label == "services" {
			count++
		}
	}
	want(t, count, 1)
	svc2, fake2, _ := service(t)
	fake2.do(func() { fake2.WorkspaceList = append(fake2.WorkspaceList, [2]string{"ws77", "services"}) })
	mustStart(t, svc2, root, "reused", nil, startOptions{})
	if len(fake2.named("open_workspace")) > 0 || !fake2.called("open_pane", "ws77", "svc-reused") {
		t.Fatal("not reused")
	}
	want(t, svc2.Store.Read("reused").Value("workspace_id"), "ws77")
}

// test_session_is_workspace_s_other_name_on_start_and_restart
func TestSessionIsWorkspacesOtherNameOnStartAndRestart(t *testing.T) {
	root := home(t)
	svc, fake, out := service(t)
	want(t, svc.Main([]string{"start", "pinned", "--cwd", filepath.Join(root, "project"), "--session", "other", "--",
		"sleep", "60"}), 0)
	record := svc.Store.Read("pinned")
	want(t, []any{record.Value("workspace_id"), record.Value("session_label"), record.Value("workspace_override")},
		[]any{"ws2", "other", true})
	if code := svc.Main([]string{"restart", "pinned", "--session", "services"}); code != 0 {
		_, stderr := out.take()
		t.Fatal(stderr)
	}
	record = svc.Store.Read("pinned")
	if fake.workspacesByID()[record.Str("workspace_id")] != "services" || record.Has("workspace_override") {
		t.Fatal("not unpinned")
	}
}
