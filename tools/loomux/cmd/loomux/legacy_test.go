package main

// test_mux_herdr_provider.py's LegacyServicePaneTests: herdr-service on the panes an older herdr-service started.

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tools/loomux/internal/pty"
)

func args(words ...string) []string { return words }

// test_the_runner_prints_a_header_and_the_hook_an_exit_line
func TestTheRunnerPrintsAHeaderAndTheHookAnExitLine(t *testing.T) {
	l := newLegacy(t)
	l.start("once", args("--cwd", "/tmp", "--", "sh", "-c", "exit 3"), nil)
	token := l.record("once")["token"].(string)
	done := l.runInPane(l.typed("w1:p1"))
	prefix := fmt.Sprintf("herdr-service once (%s): ", token)
	var lines []string
	for _, line := range strings.Split(strings.TrimRight(done.stdout, "\n"), "\n") {
		if !strings.HasPrefix(line, prefix) {
			t.Fatalf("line without the prefix: %q in %q", line, done.stdout)
		}
		lines = append(lines, strings.TrimPrefix(line, prefix))
	}
	tmp, _ := filepath.EvalSymlinks("/tmp")
	if !regexp.MustCompile(`^started \d{4}-\d\d-\d\d \d\d:\d\d:\d\d \(run 1\) in ` + regexp.QuoteMeta(tmp) + `$`).MatchString(lines[0]) {
		t.Fatalf("header %q", lines[0])
	}
	if want := []string{"command: sh -c 'exit 3'",
		"restart policy: runs once, no respawn (start it again: herdr-service restart once)",
		"stop: herdr-service stop once",
		"exited with code 3; not run again (no --respawn; start it again: herdr-service restart once)"}; !slices.Equal(lines[1:], want) {
		t.Fatalf("lines %q", lines[1:])
	}
	// With --respawn, the hook says when it runs again; a signal is named.
	l.start("loop", args("--cwd", "/tmp", "--respawn", "0.1", "--", "sleep", "9"), nil)
	token = l.record("loop")["token"].(string)
	l.editRecord("loop", func(data map[string]any) { data["run_started_at"] = nowS() - 3600 })
	hook := l.tool_(args("exited", "loop", "143", "--respawn", "--token", token))
	if want := fmt.Sprintf("herdr-service loop (%s): exited with code 143 (SIGTERM); runs again in 0.1 s (Ctrl-C stops "+
		"it for good)\n", token); hook.code != 0 || hook.stdout != want {
		t.Fatalf("hook %+v", hook)
	}
}

// test_stop_interrupts_waits_closes_and_verifies
func TestStopInterruptsWaitsClosesAndVerifies(t *testing.T) {
	l := newLegacy(t)
	l.start("web", args("--cwd", "/tmp", "--", "sleep", "9"), nil)
	result := l.tool_(args("stop", "web", "other"))
	if result.code != 1 || !strings.Contains(result.stdout, "web: stopped, pane w1:p1 closed") ||
		!strings.Contains(result.stdout, "other: not started by herdr-service") ||
		!slices.Contains(l.calls(), "pane send-keys w1:p1 ctrl+c") {
		t.Fatalf("stop %+v %v", result, l.calls())
	}
	if listed := l.tool_(args("list")).stdout; listed != "web\tstopped\t-\tsleep 9\trestart: herdr-service restart web\n" {
		t.Fatalf("list %q", listed)
	}
	stopped, calls := l.record("web"), l.calls()
	if code := l.tool_(args("stop", "web")).code; code != 0 || !slices.Equal(l.calls(), calls) ||
		fmt.Sprint(l.record("web")) != fmt.Sprint(stopped) {
		t.Fatalf("a second stop: %d", code)
	}
}

// test_a_pane_closed_while_the_command_runs_is_recorded_by_the_runner (#141)
func TestAPaneClosedWhileTheCommandRunsIsRecordedByTheRunner(t *testing.T) {
	l := newLegacy(t)
	l.start("web", args("--cwd", "/tmp", "--", "sleep", "30"), nil)
	token := l.record("web")["token"].(string)
	before := l.record("web")["run_started_at"]
	runner := l.command(args(l.tool, "run", "web", "--token", token, "--", "sleep", "30"),
		"FAKE_LOCK_PROBE_ON=notification show")
	if err := runner.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { runner.Process.Kill() })
	waitFor(t, func() bool { return l.record("web")["run_started_at"] != before }, 20)
	time.Sleep(200 * time.Millisecond) // its SIGHUP handler is set before the command starts
	runner.Process.Signal(syscall.SIGHUP)
	runner.Wait()
	if code := runner.ProcessState.ExitCode(); code != 128+int(syscall.SIGHUP) {
		t.Fatalf("runner exit %d", code)
	}
	if l.record("web")["gone_at"] == nil {
		t.Fatal("no gone_at")
	}
	var probes, closed []string
	for _, call := range l.calls() {
		if strings.HasPrefix(call, "probe:") {
			probes = append(probes, call)
		}
	}
	if !slices.Equal(probes, []string{"probe: lock free during notification show"}) {
		t.Fatalf("probes %v", probes)
	}
	l.tool_(args("exited", "web", "129", "--token", token, "--proto", "2"))
	l.tool_(args("closed", "w1:p1"))
	for _, shown := range l.notifications() {
		if strings.Contains(shown, "its pane closed") {
			closed = append(closed, shown)
		}
	}
	if len(closed) != 1 || !strings.Contains(closed[0], "Pane w1:p1 closed while the service ran") {
		t.Fatalf("notifications %v", l.notifications())
	}
	l.start("api", args("--cwd", "/tmp", "--", "sleep", "30"), nil)
	token = l.record("api")["token"].(string)
	reload := l.tool_(args("run", "api", "--token", token, "--", "sh", "-c", "kill -HUP $$"))
	if reload.code != 128+int(syscall.SIGHUP) || l.record("api")["gone_at"] != nil {
		t.Fatalf("a reload: %+v %v", reload, l.record("api"))
	}
}

// test_a_lane_services_pane_shell_keeps_the_lanes_markers_after_its_command (#141)
func TestALaneServicesPaneShellKeepsTheLanesMarkersAfterItsCommand(t *testing.T) {
	l := newLegacy(t)
	l.start("api", args("--cwd", "/tmp", "--", "true"), map[string]string{"LOOMATIC_LANE": "lane-z"})
	token := l.record("api")["token"].(string)
	line := l.typed("w1:p1")
	if !strings.HasSuffix(line, fmt.Sprintf("--proto 2; exec %s shell api --token %s --lane lane-z }", l.tool, token)) {
		t.Fatalf("line %q", line)
	}
	done := l.runInPane(line)
	lines := strings.Split(strings.TrimRight(done.stdout, "\n"), "\n")
	last := lines[len(lines)-1]
	if !strings.HasSuffix(last, " lane-z") || strings.Contains(last, "mux_lane/shims") {
		t.Fatalf("pane shell %q %q", done.stdout, done.stderr)
	}
	l.start("db", args("--cwd", "/tmp", "--respawn", "5", "--", "true"), map[string]string{"LOOMATIC_LANE": "lane-z"})
	if !strings.Contains(l.typed("w1:p2"), "; _herdr_service_rc=$?; (( _herdr_service_rc == 0 )) || exec ") {
		t.Fatalf("respawn line %q", l.typed("w1:p2"))
	}
	l.start("web", args("--cwd", "/tmp", "--", "true"), nil)
	if strings.Contains(l.typed("w1:p3"), " shell ") {
		t.Fatalf("a coordinator's line %q", l.typed("w1:p3"))
	}
}

// test_a_service_that_ignores_ctrl_c_is_reported_not_killed
func TestAServiceThatIgnoresCtrlCIsReportedNotKilled(t *testing.T) {
	l := newLegacy(t)
	l.start("stubborn", args("--cwd", "/tmp", "--", "./daemon"), nil)
	result := l.tool_(args("stop", "stubborn"), "FAKE_STUBBORN=1", "LOOMUX_SERVICE_STOP_S=1")
	if result.code != 1 || !strings.Contains(result.stdout, "still running in w1:p1 after Ctrl-C") ||
		slices.Contains(l.calls(), "pane close w1:p1") || !strings.Contains(l.tool_(args("list")).stdout, "running") {
		t.Fatalf("%+v", result)
	}
}

// test_an_exit_on_its_own_notifies_records_and_lists_exited
func TestAnExitOnItsOwnNotifiesRecordsAndListsExited(t *testing.T) {
	l := newLegacy(t)
	l.start("tunnel", args("--cwd", "/tmp", "--", "sh", "-c", "exit 3"), nil)
	l.finish("w1:p1")
	if shell := l.runInPane(l.typed("w1:p1")); shell.stderr != "" {
		t.Fatalf("stderr %q", shell.stderr)
	}
	record := l.record("tunnel")
	exit := record["exit"].(map[string]any)
	if exit["code"] != 3.0 || record["health"] != "down" || nowS()-exit["at"].(float64) > 60 {
		t.Fatalf("record %v", record)
	}
	shown := l.notifications()
	if len(shown) != 1 || !strings.Contains(shown[0], "notification show Service tunnel exited --body Exit code 3 at ") ||
		!strings.Contains(shown[0], "pane w1:p1 is idle. Last output: Traceback: port 8000 already in use") ||
		!strings.Contains(shown[0], "Restart: herdr-service restart tunnel --sound request") {
		t.Fatalf("notifications %v", shown)
	}
	listed := l.tool_(args("list")).stdout
	if !regexp.MustCompile(`^tunnel\texited \(code 3 at \d{4}-\d\d-\d\d \d\d:\d\d:\d\d, shell idle\)\tw1:p1\t` +
		`sh -c 'exit 3'\trestart: herdr-service restart tunnel; stop: herdr-service stop tunnel\n$`).MatchString(listed) {
		t.Fatalf("list %q", listed)
	}
}

// test_a_stopped_service_exits_quietly
func TestAStoppedServiceExitsQuietly(t *testing.T) {
	l := newLegacy(t)
	l.start("web", args("--cwd", "/tmp", "--", "true"), nil)
	line := l.typed("w1:p1")
	if code := l.tool_(args("stop", "web")).code; code != 0 {
		t.Fatalf("stop %d", code)
	}
	stopped := fmt.Sprint(l.record("web"))
	l.runInPane(line) // the stopped spec carries this token, but must not change
	if fmt.Sprint(l.record("web")) != stopped {
		t.Fatal("the stopped spec changed")
	}
	l.start("web", args("--cwd", "/tmp", "--", "true"), nil)
	record := l.record("web")
	record["stopping_at"] = nowS() // a stop in progress
	l.writeRecord("web", record)
	l.runInPane(l.typed("w1:p2"))
	if l.record("web")["exit"] != nil || len(l.notifications()) != 0 || !strings.Contains(l.tool_(args("list")).stdout, "stopping") {
		t.Fatalf("a stopping service told: %v %v", l.record("web"), l.notifications())
	}
	l.runInPane(line) // an older start's hook: its token is stale
	if l.record("web")["exit"] != nil || len(l.notifications()) != 0 {
		t.Fatal("a stale hook told")
	}
}

// test_respawn_backs_off_notifies_once_and_never_gives_up
func TestRespawnBacksOffNotifiesOnceAndNeverGivesUp(t *testing.T) {
	l := newLegacy(t)
	l.start("tunnel", args("--cwd", "/tmp", "--respawn", "0.1", "--", "sh", "-c", `echo run >> "$RUNS"; exit 255`), nil)
	line := l.typed("w1:p1")
	token := l.record("tunnel")["token"].(string)
	if !strings.HasPrefix(line, fmt.Sprintf("while :; do { XDG_STATE_HOME=%s %s run tunnel --token %s -- sh -c ", l.xdg, l.tool, token)) ||
		!strings.HasSuffix(line, fmt.Sprintf(" exited tunnel $? --token %s --proto 2 --respawn; _herdr_service_rc=$? }; "+
			"(( _herdr_service_rc == 0 )) || break; done", token)) {
		t.Fatalf("line %q", line)
	}
	runs := filepath.Join(l.base, "runs")
	shell := l.command(args(zshPath(t), "-f", "-c", line), "RUNS="+runs, "LOOMUX_SERVICE_BACKOFF_MAX_S=0.4")
	if err := shell.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { shell.Process.Kill() })
	waitFor(t, func() bool {
		data, _ := os.ReadFile(runs)
		return len(strings.Fields(string(data))) >= 6
	}, 20)
	record := l.record("tunnel")
	if record["fast_exits"].(float64) < 5 || record["health"] != "down" || record["delay"] != 0.4 || record["gave_up"] != nil {
		t.Fatalf("record %v", record)
	}
	shown := l.notifications()
	if len(shown) != 1 || !strings.Contains(shown[0], "Service tunnel is down; restarting in 0.1 s --body Exit code 255 at ") ||
		!strings.Contains(shown[0], "(exit 1). Last output: Traceback: port 8000 already in use It keeps respawning (backoff "+
			"up to 0.4 s) and tells once it is back up. Stop it: herdr-service stop tunnel") {
		t.Fatalf("notifications %v", shown)
	}
	l.editRecord("tunnel", func(data map[string]any) { data["stopping_at"] = nowS() }) // what `stop` marks first
	done := make(chan error, 1)
	go func() { done <- shell.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the loop did not end with 0: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the loop did not break")
	}
	if len(l.notifications()) != 1 {
		t.Fatalf("notifications %v", l.notifications())
	}
}

// test_the_delay_doubles_per_fast_exit_and_resets_after_a_long_run
func TestTheDelayDoublesPerFastExitAndResetsAfterALongRun(t *testing.T) {
	l := newLegacy(t)
	l.start("tunnel", args("--cwd", "/tmp", "--respawn", "0.05", "--", "ssh", "-N", "box"), nil)
	token := l.record("tunnel")["token"].(string)
	var delays []float64
	for _, longRun := range []bool{false, false, false, true, false} {
		if longRun {
			l.editRecord("tunnel", func(data map[string]any) { data["run_started_at"] = nowS() - 3600 })
		}
		if result := l.tool_(args("exited", "tunnel", "255", "--respawn", "--token", token, "--proto", "2")); result.code != 0 {
			t.Fatalf("%+v", result)
		}
		delays = append(delays, l.record("tunnel")["delay"].(float64))
	}
	if !slices.Equal(delays, []float64{0.05, 0.1, 0.2, 0.05, 0.05}) || len(l.notifications()) != 2 ||
		l.record("tunnel")["next_run_at"] != nil {
		t.Fatalf("delays %v, notifications %v", delays, l.notifications())
	}
}

// test_a_line_typed_by_an_older_herdr_service_still_respawns: protocol 1 (no --proto), the hook answers at once.
func TestALineTypedByAnOlderHerdrServiceStillRespawns(t *testing.T) {
	l := newLegacy(t)
	l.start("tunnel", args("--cwd", "/tmp", "--respawn", "5", "--", "ssh", "-N", "box"), nil)
	token := l.record("tunnel")["token"].(string)
	l.editRecord("tunnel", func(data map[string]any) { delete(data, "health") }) // before health was kept
	for range 7 {                                                                // fast exits: the old hook gave up after 5
		started := time.Now()
		if code := l.tool_(args("exited", "tunnel", "255", "--respawn", "--token", token)).code; code != 0 ||
			time.Since(started) > 4*time.Second {
			t.Fatalf("exit %d after %s", code, time.Since(started))
		}
	}
	record := l.record("tunnel")
	if record["exits"] != 7.0 || record["fast_exits"] != 7.0 || record["health"] != "down" || record["next_run_at"] != nil ||
		len(l.notifications()) != 1 {
		t.Fatalf("record %v", record)
	}
	listed := l.tool_(args("list")).stdout
	if !strings.Contains(listed, "tunnel\trunning, not ready again yet (respawn after 5 s; last exit code 255 at ") ||
		!strings.Contains(listed, "\tstop: herdr-service stop tunnel\n") {
		t.Fatalf("list %q", listed)
	}
}

// test_replacement_during_stop_lookup_or_close_keeps_its_record
func TestReplacementDuringStopLookupOrCloseKeepsItsRecord(t *testing.T) {
	l := newLegacy(t)
	for _, call := range []string{"pane get", "pane close"} {
		t.Run(call, func(t *testing.T) {
			os.WriteFile(l.state, []byte(`{"panes": {}, "created": []}`), 0o644)
			os.Remove(l.recordPath("web"))
			l.start("web", args("--cwd", "/tmp", "--", "old"), nil)
			replacement := l.record("web")
			replacement["token"], replacement["stopping_at"] = "replacement", 7.0
			raw, _ := json.Marshal(replacement)
			calls := len(l.calls())
			result := l.tool_(args("stop", "web"), "FAKE_REPLACE_ON="+call, "FAKE_REPLACEMENT="+string(raw))
			if result.code != 1 || fmt.Sprint(l.record("web")) != fmt.Sprint(replacement) {
				t.Fatalf("%+v %v", result, l.record("web"))
			}
			if call == "pane get" {
				for _, made := range l.calls()[calls:] {
					if strings.HasPrefix(made, "pane send-keys") || strings.HasPrefix(made, "pane close") {
						t.Fatalf("acted on the replacement: %q", made)
					}
				}
			}
		})
	}
}

// test_closed_hook_cannot_mark_a_replacement_gone
func TestClosedHookCannotMarkAReplacementGone(t *testing.T) {
	l := newLegacy(t)
	l.start("web", args("--cwd", "/tmp", "--", "old"), nil)
	active := l.record("web")
	for _, token := range []string{"stale-token", active["token"].(string)} { // a live pane is never reported closed
		if code := l.tool_(args("closed", "w1:p1", "--name", "web", "--token", token)).code; code != 0 ||
			fmt.Sprint(l.record("web")) != fmt.Sprint(active) {
			t.Fatalf("%s: %d %v", token, code, l.record("web"))
		}
	}
	l.setState(func(state map[string]any) { delete(panesOf(state), "w1:p1") })
	replacement := l.record("web")
	replacement["token"] = "replacement"
	raw, _ := json.Marshal(replacement)
	if code := l.tool_(args("closed", "w1:p1", "--name", "web", "--token", active["token"].(string)),
		"FAKE_REPLACE_ON=pane list", "FAKE_REPLACEMENT="+string(raw)).code; code != 0 ||
		fmt.Sprint(l.record("web")) != fmt.Sprint(replacement) || len(l.notifications()) != 0 {
		t.Fatalf("%d %v %v", code, l.record("web"), l.notifications())
	}
}

// test_a_closed_pane_notifies_once_and_not_after_a_stop_or_a_told_exit
func TestAClosedPaneNotifiesOnceAndNotAfterAStopOrAToldExit(t *testing.T) {
	l := newLegacy(t)
	l.start("web", args("--cwd", "/tmp", "--", "sleep", "9"), nil)
	l.setState(func(state map[string]any) { delete(panesOf(state), "w1:p1") })
	if listed := l.tool_(args("list")).stdout; !strings.Contains(listed, "web\tgone\tw1:p1\t") {
		t.Fatalf("list %q", listed)
	}
	for range 2 { // pane.exited and pane.closed
		if code := l.tool_(args("closed", "w1:p1")).code; code != 0 {
			t.Fatalf("closed %d", code)
		}
	}
	if listed := l.tool_(args("list")).stdout; !regexp.MustCompile(
		`(?m)^web\tgone \(closed by hand at \d{4}-\d\d-\d\d \d\d:\d\d:\d\d\)\tw1:p1\t`).MatchString(listed) {
		t.Fatalf("list %q", listed)
	}
	shown := l.notifications()
	if len(shown) != 1 || !strings.Contains(shown[0], "Service web: its pane closed --body Pane w1:p1 closed while the service ran") ||
		!strings.Contains(shown[0], "Restart: herdr-service restart web") {
		t.Fatalf("notifications %v", shown)
	}
	if code := l.tool_(args("closed", "w9:p9")).code; code != 0 { // not a service pane
		t.Fatalf("closed w9:p9 %d", code)
	}
	l.start("api", args("--cwd", "/tmp", "--", "./serve"), nil)
	token := l.record("api")["token"].(string)
	l.finish("w1:p2")
	l.tool_(args("exited", "api", "1", "--token", token))
	l.setState(func(state map[string]any) { delete(panesOf(state), "w1:p2") })
	l.tool_(args("closed", "w1:p2"))
	if len(l.notifications()) != 2 { // the exit, not the close after it
		t.Fatalf("notifications %v", l.notifications())
	}
	l.start("db", args("--cwd", "/tmp", "--", "./db"), nil)
	record := l.record("db")
	record["stopping_at"] = nowS()
	l.writeRecord("db", record)
	l.tool_(args("closed", "w1:p3"))
	if len(l.notifications()) != 2 {
		t.Fatalf("notifications %v", l.notifications())
	}
}

// test_the_runner_notes_ctrl_c_even_when_the_command_exits_255: ssh catches SIGINT and exits 255; only the runner can
// tell the exit was a Ctrl-C.
func TestTheRunnerNotesCtrlCEvenWhenTheCommandExits255(t *testing.T) {
	l := newLegacy(t)
	l.start("tunnel", args("--cwd", "/tmp", "--respawn", "1", "--", "ssh", "-N", "box"), nil)
	token := l.record("tunnel")["token"].(string)
	ready := filepath.Join(l.base, "trapping")
	runner := l.command(args(l.tool, "run", "tunnel", "--token", token, "--", "sh", "-c",
		"trap 'exit 255' INT; : > "+ready+"; while :; do sleep 0.1; done"))
	runner.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := runner.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Kill(-runner.Process.Pid, syscall.SIGKILL) })
	waitFor(t, func() bool { _, err := os.Stat(ready); return err == nil }, 20)
	syscall.Kill(-runner.Process.Pid, syscall.SIGINT) // what the terminal does on Ctrl-C: the whole foreground group
	runner.Wait()
	if code := runner.ProcessState.ExitCode(); code != 255 || l.record("tunnel")["interrupted_at"] == nil {
		t.Fatalf("runner exit %d, record %v", code, l.record("tunnel"))
	}
	hook := l.tool_(args("exited", "tunnel", "255", "--respawn", "--token", token, "--proto", "2"))
	shown := l.notifications()
	if hook.code != 1 || l.record("tunnel")["health"] != "interrupted" || len(shown) != 1 ||
		!strings.Contains(shown[0], "Service tunnel interrupted by hand --body Ctrl-C at ") ||
		!strings.Contains(shown[0], "(exit code 255); not restarted.") {
		t.Fatalf("hook %+v, notifications %v", hook, shown)
	}
	l.finish("w1:p1")
	if listed := l.tool_(args("list")).stdout; !strings.Contains(listed, "interrupted by hand (Ctrl-C)") {
		t.Fatalf("list %q", listed)
	}
}

// test_ctrl_c_typed_in_an_interactive_zsh_is_caught_and_not_respawned
func TestCtrlCTypedInAnInteractiveZshIsCaughtAndNotRespawned(t *testing.T) {
	l := newLegacy(t)
	zsh := zshPath(t)
	l.start("tunnel", args("--cwd", "/tmp", "--respawn", "0.2", "--", "sh", "-c",
		`trap 'exit 255' INT; echo run >> "$RUNS"; while :; do sleep 0.1; done`), nil)
	line, runs := l.typed("w1:p1"), filepath.Join(l.base, "runs")
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	shell := l.command(args(zsh, "-f", "-i"), "RUNS="+runs, "PS1=% ")
	shell.Stdin, shell.Stdout, shell.Stderr = slave, slave, slave
	shell.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := shell.Start(); err != nil {
		t.Fatal(err)
	}
	slave.Close()
	var output strings.Builder
	var guard sync.Mutex
	seen := func() string { guard.Lock(); defer guard.Unlock(); return output.String() }
	read := make(chan struct{})
	go func() {
		buffer := make([]byte, 4096)
		for {
			n, err := master.Read(buffer)
			guard.Lock()
			output.Write(buffer[:n])
			guard.Unlock()
			if err != nil {
				close(read)
				return
			}
		}
	}()
	defer func() {
		master.Write([]byte("exit\n"))
		time.Sleep(500 * time.Millisecond)
		shell.Process.Kill()
		shell.Wait()
		master.Close()
		<-read
	}()
	time.Sleep(500 * time.Millisecond)
	master.Write([]byte(line + "\n"))
	waitFor(t, func() bool { _, err := os.Stat(runs); return err == nil }, 20)
	time.Sleep(500 * time.Millisecond)
	master.Write([]byte{0x03})
	time.Sleep(2 * time.Second)
	master.Write([]byte("echo LOOP-ENDED\n"))
	waitFor(t, func() bool { return strings.Contains(seen(), "LOOP-ENDED\r\n") }, 10)
	data, _ := os.ReadFile(runs)
	if count := len(strings.Split(strings.TrimRight(string(data), "\n"), "\n")); count != 1 ||
		l.record("tunnel")["health"] != "interrupted" {
		t.Fatalf("runs %d, record %v", count, l.record("tunnel"))
	}
}

// test_back_up_when_the_ready_line_matches_again_on_a_new_run
func TestBackUpWhenTheReadyLineMatchesAgainOnANewRun(t *testing.T) {
	l := newLegacy(t)
	l.start("tunnel", args("--cwd", "/tmp", "--ready", "forward success", "--respawn", "1", "--", "ssh", "-N", "box"), nil)
	token := l.record("tunnel")["token"].(string)
	output := func(lines ...any) {
		l.setState(func(state map[string]any) {
			outputs, _ := state["output"].(map[string]any)
			if outputs == nil {
				outputs = map[string]any{}
				state["output"] = outputs
			}
			outputs["w1:p1"] = lines
		})
	}
	output("debug1: remote forward success for: listen 1080", "connect failed: Connection refused",
		"debug1: channel 0: free", "debug3: send packet: type 1")
	l.editRecord("tunnel", func(data map[string]any) { data["run_started_at"] = nowS() - 3600 })
	if code := l.tool_(args("exited", "tunnel", "255", "--respawn", "--token", token)).code; code != 0 {
		t.Fatalf("exited %d", code)
	}
	if down := l.notifications(); len(down) != 1 || !strings.Contains(down[0], "Last output: connect failed: Connection refused It keeps") {
		t.Fatalf("down %v", down) // not the debug lines
	}
	runner := l.command(args(l.tool, "run", "tunnel", "--token", token, "--", "sleep", "30"), "LOOMUX_SERVICE_POLL_S=0.1")
	runner.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	pipe, _ := runner.StdoutPipe()
	if err := runner.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Kill(-runner.Process.Pid, syscall.SIGKILL); runner.Wait() })
	reader := bufio.NewReader(pipe)
	readLine := func() string { line, _ := reader.ReadString('\n'); return strings.TrimSpace(line) }
	var header []string
	for range 4 { // the header comes before the marker
		header = append(header, readLine())
	}
	if !regexp.MustCompile(`^herdr-service tunnel \(` + token + `\): started .* \(run 2\) in `).MatchString(header[0]) {
		t.Fatalf("header %q", header)
	}
	marker := readLine()
	if !regexp.MustCompile(`^herdr-service: tunnel run 2 \(` + token + `\.\d+\)$`).MatchString(marker) {
		t.Fatalf("marker %q", marker)
	}
	time.Sleep(600 * time.Millisecond) // the old run's ready line, with no marker shown yet, is not this run's
	if health := l.record("tunnel")["health"]; health != "down" {
		t.Fatalf("health %v", health)
	}
	output("debug1: remote forward success for: listen 1080", marker, "debug1: Authenticated",
		"debug1: remote forward success for: listen 1080")
	waitFor(t, func() bool { return l.record("tunnel")["health"] == "up" }, 20)
	waitFor(t, func() bool { return len(l.notifications()) == 2 }, 20) // told after the record is written
	shown := l.notifications()
	if len(shown) != 2 || !strings.Contains(shown[1], "Service tunnel is back up --body Up again at ") ||
		!strings.Contains(shown[1], "down since ") {
		t.Fatalf("notifications %v", shown)
	}
}

// test_a_moved_pane_is_followed_by_its_label
func TestAMovedPaneIsFollowedByItsLabel(t *testing.T) {
	l := newLegacy(t)
	l.start("web", args("--cwd", "/tmp", "--", "sleep", "9"), nil)
	l.setState(func(state map[string]any) { // move_web
		panes := panesOf(state)
		moved := panes["w1:p1"].(map[string]any)
		delete(panes, "w1:p1")
		moved["tab"] = "w2:t3"
		panes["w2:p5"] = moved
	})
	if listed := l.tool_(args("list")).stdout; !strings.Contains(listed, "web\trunning, not ready yet\tw2:p5\t") {
		t.Fatalf("list %q", listed)
	}
	if record := l.record("web"); record["pane_id"] != "w2:p5" || record["tab_id"] != "w2:t3" {
		t.Fatalf("record %v", record)
	}
	if code := l.tool_(args("closed", "w1:p1")).code; code != 0 || len(l.notifications()) != 0 { // the old ID's close
		t.Fatalf("closed %d %v", code, l.notifications())
	}
	again := l.tool_(args("start", "web", "--cwd", "/tmp", "--", "sleep", "9"))
	if again.code != 1 || !strings.Contains(again.stderr, "web already has pane w2:p5 (running, not ready yet)") {
		t.Fatalf("start again %+v", again)
	}
	stopped := l.tool_(args("stop", "web"))
	if !strings.Contains(stopped.stdout, "web: stopped, pane w2:p5 closed") || !slices.Contains(l.calls(), "pane send-keys w2:p5 ctrl+c") {
		t.Fatalf("stop %+v", stopped)
	}
	l.setState(func(state map[string]any) {
		panesOf(state)["w1:p1"] = map[string]any{"fg": []any{}, "label": "svc-web"}
		panesOf(state)["w3:p1"] = map[string]any{"fg": []any{}, "label": "svc-other"}
	})
	stray := l.tool_(args("start", "web", "--cwd", "/tmp", "--", "sleep", "9")) // labeled, but not recorded
	if stray.code != 1 || !strings.Contains(stray.stderr, "pane w1:p1 is labeled svc-web but herdr-service has no record of it") {
		t.Fatalf("stray %+v", stray)
	}
	for _, call := range l.calls() {
		if strings.HasPrefix(call, "tab create") && strings.Contains(call, "svc-web") && strings.Contains(call, "w1:p1") {
			t.Fatalf("created %q", call)
		}
	}
}

func noSignalOrClose(t *testing.T, calls []string) {
	t.Helper()
	for _, call := range calls {
		if strings.HasPrefix(call, "pane send-keys") || strings.HasPrefix(call, "pane close") {
			t.Fatalf("signalled or closed: %q", call)
		}
	}
}

// test_an_id_reused_by_another_pane_is_never_signalled_or_closed
func TestAnIDReusedByAnotherPaneIsNeverSignalledOrClosed(t *testing.T) {
	l := newLegacy(t)
	for _, c := range []struct {
		label any
		birth string
	}{{nil, ""}, {"someone-else", ""}, {"svc-web", "Mon Jan 2 00:00:00 2023"}} {
		t.Run(fmt.Sprint(c.label), func(t *testing.T) {
			os.WriteFile(l.state, []byte(`{"panes": {}, "created": []}`), 0o644)
			l.start("web", args("--cwd", "/tmp", "--", "sleep", "9"), nil)
			l.setState(func(state map[string]any) { panesOf(state)["w1:p1"].(map[string]any)["label"] = c.label })
			if listed := l.tool_(args("list"), "FAKE_SHELL_BIRTH="+c.birth).stdout; !strings.Contains(listed, "web\tgone\tw1:p1") {
				t.Fatalf("list %q", listed)
			}
			calls := len(l.calls())
			if code := l.tool_(args("stop", "web"), "FAKE_SHELL_BIRTH="+c.birth).code; code != 0 {
				t.Fatalf("stop %d", code)
			}
			noSignalOrClose(t, l.calls()[calls:])
			data, _ := os.ReadFile(l.state)
			if !strings.Contains(string(data), `"w1:p1"`) {
				t.Fatal("the other pane was closed")
			}
		})
	}
}

// test_stop_refuses_an_ambiguous_live_pane_at_its_stored_or_moved_id
func TestStopRefusesAnAmbiguousLivePaneAtItsStoredOrMovedID(t *testing.T) {
	l := newLegacy(t)
	l.start("web", args("--cwd", "/tmp", "--", "sleep", "9"), nil)
	l.editRecord("web", func(data map[string]any) {
		data["retry_spec"] = map[string]any{"command": []any{"old"}, "workspace_id": "w7", "workspace_override": true}
	})
	before := fmt.Sprint(l.record("web"))
	for _, pane := range []string{"w1:p1", "w2:p5"} {
		if pane != "w1:p1" {
			l.setState(func(state map[string]any) {
				panes := panesOf(state)
				panes[pane] = panes["w1:p1"]
				delete(panes, "w1:p1")
			})
		}
		for _, probe := range []string{"FAKE_NO_SHELL_PID=1", "FAKE_SHELL_BIRTH=", "FAKE_SHELL_BIRTH=not a timestamp"} {
			t.Run(pane+" "+probe, func(t *testing.T) {
				calls := len(l.calls())
				result := l.tool_(args("stop", "web"), probe)
				if result.code != 1 || !strings.Contains(result.stdout, "cannot verify shell identity for "+pane) ||
					fmt.Sprint(l.record("web")) != before {
					t.Fatalf("%+v", result)
				}
				noSignalOrClose(t, l.calls()[calls:])
				data, _ := os.ReadFile(l.state)
				if !strings.Contains(string(data), `"`+pane+`"`) {
					t.Fatal("the pane was closed")
				}
				if listed := l.tool_(args("list"), probe).stdout; !strings.Contains(listed, "web\tunknown (cannot verify shell identity") {
					t.Fatalf("list %q", listed)
				}
			})
		}
	}
}

// test_an_unknown_hook_protocol_is_told_and_not_respawned
func TestAnUnknownHookProtocolIsToldAndNotRespawned(t *testing.T) {
	l := newLegacy(t)
	l.start("web", args("--cwd", "/tmp", "--respawn", "1", "--", "./serve"), nil)
	token := l.record("web")["token"].(string)
	result := l.tool_(args("exited", "web", "1", "--respawn", "--token", token, "--proto", "2", "--future", "x"))
	shown := l.notifications()
	if result.code != 1 || len(shown) != 1 || !strings.Contains(shown[0], "Service web: its pane runs an unknown hook protocol 3") ||
		!strings.Contains(shown[0], "herdr-service restart web") {
		t.Fatalf("%+v %v", result, shown)
	}
}

// test_bad_usage
func TestLegacyBadUsage(t *testing.T) {
	l := newLegacy(t)
	for _, argv := range [][]string{
		{"start", "web", "--cwd", "/tmp"},
		{"start", "Web Server", "--cwd", "/tmp", "--", "x"},
		{"start", "web", "--cwd", "/tmp", "--respawn", "0", "--", "x"},
	} {
		if code := l.tool_(argv).code; code != 2 {
			t.Fatalf("%q: %d", argv, code)
		}
	}
	if help := l.tool_(args("--help")).stdout; strings.Contains(strings.SplitN(help, "\n\n", 2)[0], "exited") {
		t.Fatalf("help names the hook: %q", help)
	}
}
