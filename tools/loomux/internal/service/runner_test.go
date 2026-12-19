package service

// test_mux_service_generic.py, the runner (in this process: its signals are this test binary's).

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

type execCall struct {
	path string
	argv []string
	env  map[string]string
}

// noExec records the login shell the runner would exec (with its environment), never execs it.
func noExec(svc *Core) *[]execCall {
	seen := &[]execCall{}
	svc.Exec = func(path string, argv, env []string) error {
		values := map[string]string{}
		for _, entry := range env {
			key, value, _ := strings.Cut(entry, "=")
			values[key] = value
		}
		*seen = append(*seen, execCall{path, argv, values})
		return nil
	}
	return seen
}

// recordRun writes a started service's record, its pane this process's own (the runner runs here).
func recordRun(svc *Core, fake *runningFake, name string, fields ...any) (string, string) {
	pane := fake.addPane("svc-"+name, "")
	fake.Own = pane
	now := Now()
	record := object("backend", "fake", "pane_id", pane, "workspace_id", "ws1", "cwd", "/srv", "token", "tok1",
		"started_at", now, "run_started_at", now, "health", "starting", "ready", nil, "timeout_s", int64(60),
		"respawn", nil)
	apply2(record, fields...)
	svc.Store.Write(name, record)
	return pane, "tok1"
}

func runRunner(svc *Core, name, runToken string, command ...string) int {
	return svc.NewRunner(name, runToken, command).Run()
}

func runnerLines(t *testing.T, out *captured, name, runToken string) []string {
	stdout, _ := out.take()
	prefix := fmt.Sprintf("loomux-service %s (%s): ", name, runToken)
	var lines []string
	for _, line := range strings.Split(strings.TrimRight(stdout, "\n"), "\n") {
		if !strings.HasPrefix(line, prefix) {
			t.Fatalf("%q", line)
		}
		lines = append(lines, strings.TrimPrefix(line, prefix))
	}
	return lines
}

// test_the_runner_prints_a_header_and_an_exit_line_and_leaves_a_login_shell
func TestTheRunnerPrintsAHeaderAndAnExitLineAndLeavesALoginShell(t *testing.T) {
	home(t)
	svc, fake, out := service(t)
	seen := noExec(svc)
	_, runToken := recordRun(svc, fake, "once", "command", []any{"sh", "-c", "exit 3"})
	runRunner(svc, "once", runToken, "sh", "-c", "exit 3")
	lines := runnerLines(t, out, "once", runToken)
	if !strings.HasPrefix(lines[0], "started ") || !strings.HasSuffix(lines[0], " (run 1) in /srv") {
		t.Fatal(lines[0])
	}
	want(t, lines[1:], []string{"command: sh -c 'exit 3'",
		"restart policy: runs once, no respawn (start it again: loomux-service restart once)",
		"stop: loomux-service stop once",
		"exited with code 3; not run again (no --respawn; start it again: loomux-service restart once)"})
	record := svc.Store.Read("once")
	want(t, []string{jsonvalue.Str(record.Object("exit").Value("code")), record.Str("health"),
		jsonvalue.Str(record.Value("shell_pid"))}, []string{"3", "down", fmt.Sprint(os.Getpid())})
	if record.Has("runner_pid") || record.Has("runner_started") {
		t.Fatal("the runner is still recorded")
	}
	want(t, []any{(*seen)[0].path, (*seen)[0].argv}, []any{"/bin/sh", []string{"-sh"}})
}

// test_the_runner_finishes_in_one_lock_before_the_shell
func TestTheRunnerFinishesInOneLockBeforeTheShell(t *testing.T) {
	home(t)
	svc, fake, _ := service(t)
	_, runToken := recordRun(svc, fake, "race", "runner_pid", int64(os.Getpid()))
	entered := 0
	svc.Store.onLock = func() { entered++ }
	var seen Record
	svc.Exec = func(string, []string, []string) error {
		seen = svc.Store.Read("race")
		return nil
	}
	svc.NewRunner("race", runToken, []string{"true"}).finish(0)
	want(t, entered, 1)
	want(t, jsonvalue.Str(seen.Value("shell_pid")), fmt.Sprint(os.Getpid()))
	if seen.Has("runner_pid") || RunnerAlive(seen) {
		t.Fatal("the runner is still recorded")
	}
}

// test_a_stopped_runner_ends_quietly_without_a_shell
func TestAStoppedRunnerEndsQuietlyWithoutAShell(t *testing.T) {
	for _, status := range []bool{true, false} {
		t.Run(map[bool]string{true: "program-status", false: "without"}[status], func(t *testing.T) {
			home(t)
			var capabilities []shared.Capability
			if status {
				capabilities = append(capabilities, shared.ProgramStatus)
			}
			svc, fake, _ := service(t, capabilities...)
			seen := noExec(svc)
			_, runToken := recordRun(svc, fake, "web", "runner_pid", int64(os.Getpid()), "stopping_at", Now())
			var order []string
			reportHook = func(state string) {
				order = append(order, fmt.Sprintf("%s:%v", state, svc.Store.Read("web").Has("stopped_at")))
			}
			t.Cleanup(func() { reportHook = nil })
			want(t, svc.NewRunner("web", runToken, []string{"true"}).finish(0), 0)
			record := svc.Store.Read("web")
			if !record.Truthy("stopped_at") || record.Has("runner_pid") || record.Has("shell_pid") {
				t.Fatal(jsonvalue.Dump(record))
			}
			want(t, []int{len(*seen), len(fake.notices())}, []int{0, 0})
			want(t, order, []string{"clear:false"})
			var states []string
			for _, row := range fake.sidebar() {
				states = append(states, row.State)
			}
			if status {
				want(t, states, []string{"clear"})
			} else {
				want(t, len(states), 0)
			}
			_, runToken = recordRun(svc, fake, "api", "stopping_at", Now())
			want(t, runRunner(svc, "api", runToken, "true"), 0)
			if svc.Store.Read("api").Has("exit") || len(fake.notices()) != 0 {
				t.Fatal("not quiet")
			}
		})
	}
}

// test_a_lane_services_command_and_its_shell_keep_the_lanes_markers
func TestALaneServicesCommandAndItsShellKeepTheLanesMarkers(t *testing.T) {
	root := home(t)
	svc, fake, _ := service(t)
	seen := noExec(svc)
	_, runToken := recordRun(svc, fake, "web", "lane", object("name", "lane-x"))
	file := filepath.Join(root, "command.out")
	runRunner(svc, "web", runToken, "sh", "-c", `{ echo "lane=$LOOMATIC_LANE service=$LOOMATIC_LANE_SERVICE"; `+
		`env | grep -c "^DOTFILES_LANE" || true; } > "$0"`, file)
	text, _ := os.ReadFile(file)
	contains(t, string(text), "lane=lane-x service=1")
	contains(t, "\n"+string(text), "\n0\n")
	env := (*seen)[0].env
	want(t, []string{env["LOOMATIC_LANE"], env["LOOMATIC_LANE_SERVICE"]}, []string{"lane-x", "1"})
}

// test_finish_applies_the_lanes_markers_before_the_shell_even_without_a_run
func TestFinishAppliesTheLanesMarkersBeforeTheShellEvenWithoutARun(t *testing.T) {
	home(t)
	svc, fake, _ := service(t)
	seen := noExec(svc)
	_, runToken := recordRun(svc, fake, "web", "lane", object("name", "lane-x"), "runner_pid", int64(os.Getpid()))
	svc.NewRunner("web", runToken, []string{"true"}).finish(0)
	env := (*seen)[0].env
	want(t, []string{env["LOOMATIC_LANE"], env["LOOMATIC_LANE_SERVICE"]}, []string{"lane-x", "1"})
}

// test_exits_are_told_by_the_program_status_capability
func TestExitsAreToldByTheProgramStatusCapability(t *testing.T) {
	home(t)
	svc, fake, _ := service(t, shared.ProgramStatus)
	noExec(svc)
	pane, runToken := recordRun(svc, fake, "api", "health", "up")
	fake.setPane(pane, func(p *fakes.Pane) { p.Screen = "debug1: noise\nTraceback: port 8000 already in use\n" })
	runRunner(svc, "api", runToken, "sh", "-c", "exit 3")
	sidebar := fake.sidebar()
	last := sidebar[len(sidebar)-1]
	if last.State != "error" || !strings.HasPrefix(last.Text, "api exited with code 3 at ") || !strings.HasSuffix(
		last.Text, ". Last output: Traceback: port 8000 already in use. Restart: loomux-service restart api") {
		t.Fatalf("%+v", last)
	}
	notices := fake.notices()
	want(t, len(notices), 1)
	want(t, []any{notices[0].Title, notices[0].Here}, []any{"Service api", true})
	_, runToken = recordRun(svc, fake, "ok", "health", "up")
	runRunner(svc, "ok", runToken, "true")
	sidebar = fake.sidebar()
	want(t, []any{sidebar[len(sidebar)-1].State, len(fake.notices())}, []any{"done", 1})
}

// test_without_program_status_each_transition_is_a_notification
func TestWithoutProgramStatusEachTransitionIsANotification(t *testing.T) {
	home(t)
	svc, fake, _ := service(t)
	noExec(svc)
	pane, runToken := recordRun(svc, fake, "tunnel", "health", "up")
	fake.setPane(pane, func(p *fakes.Pane) { p.Screen = "Traceback: port 8000 already in use\n" })
	runRunner(svc, "tunnel", runToken, "sh", "-c", "exit 3")
	notices := fake.notices()
	want(t, len(notices), 1)
	notice := notices[0]
	want(t, []any{notice.Title, notice.Sound, notice.Here, notice.Whole, len(fake.sidebar())},
		[]any{"Service tunnel exited", "request", false, true, 0})
	if !strings.HasPrefix(notice.Body, "Exit code 3 at ") || !strings.HasSuffix(notice.Body, fmt.Sprintf("; pane %s "+
		"is idle. Last output: Traceback: port 8000 already in use Restart: loomux-service restart tunnel", pane)) {
		t.Fatal(notice.Body)
	}
}

// test_respawn_backs_off_tells_once_and_never_gives_up
func TestRespawnBacksOffTellsOnceAndNeverGivesUp(t *testing.T) {
	for _, status := range []bool{true, false} {
		t.Run(map[bool]string{true: "program-status", false: "without"}[status], func(t *testing.T) {
			root := home(t)
			os.Setenv("LOOMUX_SERVICE_BACKOFF_MAX_S", "0.4")
			var capabilities []shared.Capability
			if status {
				capabilities = append(capabilities, shared.ProgramStatus)
			}
			svc, fake, out := service(t, capabilities...)
			noExec(svc)
			runs := filepath.Join(root, "runs")
			_, runToken := recordRun(svc, fake, "tunnel", "respawn", 0.1, "health", "up")
			script := fmt.Sprintf(`echo run >> %s; n=$(wc -l < %s); [ "$n" -ge 6 ] && kill -INT $PPID; exit 255`,
				runs, runs)
			runRunner(svc, "tunnel", runToken, "sh", "-c", script)
			record := svc.Store.Read("tunnel")
			text, _ := os.ReadFile(runs)
			fastExits, _ := jsonvalue.Int(record.Value("fast_exits"))
			want(t, len(strings.Split(strings.TrimSpace(string(text)), "\n")), 6)
			if fastExits < 5 || jsonvalue.Dump(record.Value("delay")) != "0.4" || record.Has("gave_up") {
				t.Fatal(jsonvalue.Dump(record))
			}
			stdout, _ := out.take()
			contains(t, stdout, "exited with code 255; runs again in 0.1 s (Ctrl-C stops it for good)")
			contains(t, stdout, "exited with code 255; runs again in 0.4 s (Ctrl-C stops it for good)")
			if status {
				var errors []string
				for _, row := range fake.sidebar() {
					if row.State == "error" {
						errors = append(errors, row.Text)
					}
				}
				want(t, len(errors), 1)
				if !strings.HasPrefix(errors[0], "tunnel is down: exit code 255 at ") {
					t.Fatal(errors[0])
				}
				contains(t, errors[0], "(exit 1); restarting in 0.1 s.")
				want(t, len(fake.notices()), 1)
				return
			}
			var downs []string
			var body string
			for _, notice := range fake.notices() {
				if strings.Contains(notice.Title, "down") && notice.Whole {
					downs = append(downs, notice.Title)
					body = notice.Body
				}
			}
			want(t, downs, []string{"Service tunnel is down; restarting in 0.1 s"})
			contains(t, body, "(exit 1).")
			contains(t, body, "It keeps respawning (backoff up to 0.4 s) and tells once it is back up. Stop it: "+
				"loomux-service stop tunnel")
		})
	}
}

// test_the_delay_doubles_per_fast_exit_and_resets_after_a_long_run
func TestTheDelayDoublesPerFastExitAndResetsAfterALongRun(t *testing.T) {
	home(t)
	svc, _, _ := service(t)
	data := object("respawn", 0.05, "run_started_at", Now())
	var delays []float64
	for _, long := range []bool{false, false, false, true, false} {
		started := Now()
		if long {
			started -= 3600
		}
		data.Set("run_started_at", started)
		delays = append(delays, svc.RecordExit(data, 255, Now(), false, true, true).Delay)
	}
	want(t, delays, []float64{0.05, 0.1, 0.2, 0.05, 0.05})
	want(t, svc.RespawnDelay(object("respawn", int64(2), "fast_exits", int64(30)), true), 300.0)
	want(t, svc.RespawnDelay(object("respawn", int64(500), "fast_exits", int64(3)), true), 500.0)
}
