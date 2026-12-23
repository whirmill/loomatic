package service

// test_mux_service_generic.py, the runner's signals, readiness and identity.

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

func statuses(status bool) []shared.Capability {
	if status {
		return []shared.Capability{shared.ProgramStatus}
	}
	return nil
}

var statusNames = map[bool]string{true: "program-status", false: "without"}

// test_a_ctrl_c_by_hand_stops_it_for_good_even_when_the_command_exits_255
func TestACtrlCByHandStopsItForGoodEvenWhenTheCommandExits255(t *testing.T) {
	for _, status := range []bool{true, false} {
		t.Run(statusNames[status], func(t *testing.T) {
			home(t)
			svc, fake, out := service(t, statuses(status)...)
			noExec(svc)
			_, runToken := recordRun(svc, fake, "ssh", "respawn", 0.1, "health", "up")
			runRunner(svc, "ssh", runToken, "sh", "-c", "kill -INT $PPID; sleep 0.2; exit 255")
			record := svc.Store.Read("ssh")
			want(t, []string{record.Str("health"), jsonvalue.Str(record.Value("exits"))}, []string{"interrupted", "1"})
			stdout, _ := out.take()
			contains(t, stdout, "exited with code 255; not run again (interrupted by hand)")
			if status {
				sidebar := fake.sidebar()
				last := sidebar[len(sidebar)-1]
				if last.State != "idle" || !strings.Contains(last.Text, "interrupted by hand") ||
					len(fake.notices()) != 0 {
					t.Fatalf("%+v", last)
				}
				return
			}
			notices := fake.notices()
			want(t, len(notices), 1)
			want(t, notices[0].Title, "Service ssh interrupted by hand")
		})
	}
}

// test: a Ctrl-C the runner notes just after the exit check (the command sent it as it exited) still ends the respawn
// pause: the fake's notice of the exit, which comes after the check and before the pause, delivers it
func TestACtrlCNotedJustAfterTheExitCheckEndsTheRespawnPause(t *testing.T) {
	root := home(t)
	svc, fake, out := service(t)
	noExec(svc)
	_, runToken := recordRun(svc, fake, "ssh", "respawn", 0.3, "health", "up")
	runs := filepath.Join(root, "runs")
	runner := svc.NewRunner("ssh", runToken, []string{"sh", "-c", fmt.Sprintf("echo run >> %s; exit 255", runs)})
	var once sync.Once
	fake.onNotify = func(title string) {
		if !strings.Contains(title, "is down") {
			return
		}
		once.Do(func() {
			syscall.Kill(os.Getpid(), syscall.SIGINT)
			for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
				runner.mu.Lock()
				noted := len(runner.interrupts)
				runner.mu.Unlock()
				if noted > 0 {
					return
				}
			}
			t.Error("the interrupt was never noted")
		})
	}
	runner.Run()
	text, _ := os.ReadFile(runs)
	want(t, strings.Count(string(text), "run\n"), 1)
	record := svc.Store.Read("ssh")
	if record.Str("health") != "interrupted" || record.Has("next_run_at") {
		t.Fatal(jsonvalue.Dump(record))
	}
	stdout, _ := out.take()
	contains(t, stdout, "exited with code 255; runs again in 0.3 s (Ctrl-C stops it for good)")
	contains(t, stdout, "not run again (interrupted while it waited to respawn)")
}

// test_a_hangup_records_the_pane_gone_and_tells
func TestAHangupRecordsThePaneGoneAndTells(t *testing.T) {
	for _, status := range []bool{true, false} {
		t.Run(statusNames[status], func(t *testing.T) {
			home(t)
			svc, fake, _ := service(t, statuses(status)...)
			seen := noExec(svc)
			pane, runToken := recordRun(svc, fake, "web", "health", "up")
			runRunner(svc, "web", runToken, "sh", "-c", "kill -HUP $PPID; sleep 5")
			record := svc.Store.Read("web")
			if !record.Truthy("gone_at") || record.Has("shell_pid") || len(*seen) != 0 {
				t.Fatal(jsonvalue.Dump(record))
			}
			if status {
				sidebar := fake.sidebar()
				last := sidebar[len(sidebar)-1]
				if last.State != "error" || !strings.HasPrefix(last.Text, "web terminated unexpectedly (pane closed by "+
					"hand at ") {
					t.Fatalf("%+v", last)
				}
				notices := fake.notices()
				want(t, len(notices), 1)
				want(t, notices[0].Here, true)
				return
			}
			want(t, fake.notices(), []fakes.Notice{{Title: "Service web: its pane closed", Body: fmt.Sprintf("Pane %s "+
				"closed while the service ran (closed by hand, or its shell ended). Restart: loomux-service restart web",
				pane), Sound: "request", Whole: true}})
		})
	}
}

// test_up_is_told_once_and_back_up_after_down
func TestUpIsToldOnceAndBackUpAfterDown(t *testing.T) {
	for _, status := range []bool{true, false} {
		t.Run(statusNames[status], func(t *testing.T) {
			home(t)
			svc, fake, _ := service(t, statuses(status)...)
			svc.Store.Write("web", object("token", "t1", "health", "starting", "cwd", "/srv", "command", []any{"x"}))
			markUp(svc, "web", "t1")
			markUp(svc, "web", "t1")
			svc.Store.Update("web", "t1", "health", "down", "down_at", Now())
			markUp(svc, "web", "t1")
			if status {
				sidebar := fake.sidebar()
				want(t, []string{sidebar[0].State, sidebar[1].State}, []string{"idle", "done"})
				want(t, len(sidebar), 2)
				if !strings.HasPrefix(sidebar[1].Text, "web is back up at ") || len(fake.notices()) != 0 {
					t.Fatalf("%+v", sidebar[1])
				}
				return
			}
			want(t, len(fake.sidebar()), 0)
			notices := fake.notices()
			want(t, len(notices), 1)
			if !notices[0].Whole || notices[0].Title != "Service web is back up" ||
				!strings.HasPrefix(notices[0].Body, "Up again at ") ||
				!strings.HasSuffix(notices[0].Body, ". Stop it: loomux-service stop web") {
				t.Fatalf("%+v", notices[0])
			}
		})
	}
}

// test_readiness_counts_only_the_services_own_lines_after_the_runs_marker
func TestReadinessCountsOnlyTheServicesOwnLinesAfterTheRunsMarker(t *testing.T) {
	home(t)
	svc, _, _ := service(t)
	svc.Store.Write("web", object("token", "tok1", "health", "starting", "ready", "policy", "timeout_s", int64(5),
		"cwd", "/srv", "command", []any{"x"}))
	screens := []string{"policy loaded (an earlier run)\nmux-service web (tok1): restart policy: runs once",
		"loomux-service web (tok1): run 1 (tok1.1.5)\nmux-service web (tok1): restart policy: runs once",
		"loomux-service web (tok1): run 1 (tok1.1.5)\nbooting\npolicy loaded"}
	var seen []string
	var asked []int
	output := func(lines int) string {
		if svc.Store.Read("web").Value("health") != "starting" {
			t.Error("read after up")
		}
		asked = append(asked, lines)
		next := ""
		if len(seen) < len(screens) {
			next = screens[len(seen)]
		}
		seen = append(seen, next)
		return next
	}
	watchUp(svc, "web", "tok1", output, svc.Store.Read("web"), "tok1.1.5", newEvent())
	want(t, []any{svc.Store.Read("web").Value("health"), len(seen)}, []any{"up", 3})
	want(t, asked, []int{200, 200, 200})
	svc.Store.Write("api", object("token", "t2", "health", "starting", "ready", "x", "timeout_s", int64(5),
		"stopped_at", Now()))
	watchUp(svc, "api", "t2", func(int) string { t.Fatal("read a stopped service"); return "" },
		svc.Store.Read("api"), "t2.1.1", newEvent())
}

// test_the_runner_reads_only_its_own_pane_where_it_is_now
func TestTheRunnerReadsOnlyItsOwnPaneWhereItIsNow(t *testing.T) {
	home(t)
	svc, fake, _ := service(t)
	pane, runToken := recordRun(svc, fake, "web")
	fake.setPane(pane, func(p *fakes.Pane) { p.Screen = "mine\n" })
	reader := svc.NewRunner("web", runToken, []string{"x"})
	want(t, reader.output(10), "mine")
	fake.setPane(pane, func(p *fakes.Pane) { p.Label, p.Screen = "someone-else", "foreign policy line\n" })
	want(t, reader.output(10), "")
	fake.setPane(pane, func(p *fakes.Pane) { p.Label = "svc-web" })
	moved := fake.move(pane)
	fake.setPane(moved, func(p *fakes.Pane) { p.Screen = "moved policy line\n" })
	want(t, reader.output(10), "moved policy line")
	want(t, svc.Store.Read("web").Value("pane_id"), moved)
}

// test_an_older_panes_shell_that_ended_with_its_pane_is_gone_and_one_unverifiable_in_a_live_pane_is_refused
func TestAnOlderPanesShellThatEndedWithItsPaneIsGoneAndOneUnverifiableInALivePaneIsRefused(t *testing.T) {
	home(t)
	svc, fake, _ := service(t)
	shell := exec.Command("true")
	shell.Run() // a PID ps no longer knows
	pane := fake.addPane("svc-web", "")
	data := func() Record {
		return object("token", "t1", "pane_id", pane, "workspace_id", "ws1",
			"pane_shell", []any{int64(shell.Process.Pid), "Sun Jan  1 00:00:00 2023"})
	}
	_, err := svc.WhereNow("web", data())
	refused(t, err, "cannot verify shell identity for "+regexp.QuoteMeta(pane))
	fake.locate = func(ids provider.IDs, label string) (provider.IDs, error) {
		found, err := fake.locateNow(ids, label)
		fake.vanish(pane) // the pane closes right after the provider found it
		return found, err
	}
	found, err := svc.WhereNow("web", data())
	if err != nil {
		t.Fatalf("a pane that closed is gone, not unverifiable: %v", err)
	}
	if found != nil {
		t.Fatal("found")
	}
}

// test_runner_identity_tolerates_clock_drift_and_falls_back_to_the_string
func TestRunnerIdentityToleratesClockDriftAndFallsBackToTheString(t *testing.T) {
	saved := pidIdentity
	t.Cleanup(func() { pidIdentity = saved })
	identity := "Mon Dec  7 02:00:10 2026"
	pidIdentity = func(any) (bool, string) { return true, identity }
	check := func(expected bool, pairs ...any) {
		t.Helper()
		if got := RunnerAlive(object(append([]any{"runner_pid", int64(42)}, pairs...)...)); got != expected {
			t.Fatalf("%v: %v", pairs, got)
		}
	}
	check(true, "runner_started", "Mon Dec  7 02:00:08 2026")
	check(true, "runner_started", "Mon Dec  7 02:00:12 2026")
	check(false, "runner_started", "Mon Dec  7 02:00:07 2026")
	check(false, "runner_started", "Mon Dec  7 02:00:13 2026")
	check(false, "runner_started", "not-a-date")
	identity = "weird-format"
	check(true, "runner_started", "weird-format")
	check(false, "runner_started", "other-format")
	check(false, "shell_pid", int64(7))
}

// test_a_zombie_runner_counts_as_dead (the ps half: shared's TestPidIdentityOfAZombie)
func TestAZombieRunnerCountsAsDead(t *testing.T) {
	zombie := exec.Command("true")
	if err := zombie.Start(); err != nil {
		t.Fatal(err)
	}
	defer zombie.Wait()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		out, _ := exec.Command("ps", "-o", "stat=", "-p", fmt.Sprint(zombie.Process.Pid)).Output()
		if strings.HasPrefix(strings.TrimSpace(string(out)), "Z") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	alive, started := shared.PidIdentity(zombie.Process.Pid)
	want(t, []any{alive, started}, []any{false, ""})
	if RunnerAlive(object("runner_pid", int64(zombie.Process.Pid))) {
		t.Fatal("a zombie runner is alive")
	}
}

// test_a_ps_failure_conservatively_counts_as_alive (the ps half: shared's TestPidIdentityWhenPsFails)
func TestAPsFailureConservativelyCountsAsAlive(t *testing.T) {
	saved := pidIdentity
	t.Cleanup(func() { pidIdentity = saved })
	pidIdentity = func(any) (bool, string) { return true, "" } // what PidIdentity says when ps fails
	if !RunnerAlive(object("runner_pid", int64(99999), "runner_started", "Mon Dec  7 02:00:10 2026")) ||
		!RunnerAlive(object("runner_pid", int64(99999), "started_at", 1.0)) {
		t.Fatal("a runner ps cannot read counts as dead")
	}
}

// test_the_runner_names_a_signal_in_its_exit_line_and_says_a_stop
func TestTheRunnerNamesASignalInItsExitLineAndSaysAStop(t *testing.T) {
	root := home(t)
	svc, fake, out := service(t)
	noExec(svc)
	runs := filepath.Join(root, "runs")
	_, runToken := recordRun(svc, fake, "quiet", "respawn", 0.1, "health", "up")
	script := fmt.Sprintf(`echo r >> %s; [ "$(wc -l < %s)" -ge 2 ] && { sleep 0.6; exit 0; }; kill -TERM $$`, runs,
		runs)
	go func() {
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			if text, err := os.ReadFile(runs); err == nil && len(strings.Split(strings.TrimSpace(string(text)), "\n")) >= 2 {
				svc.Store.Update("quiet", runToken, "stopping_at", Now()) // what `stop` marks first
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	runRunner(svc, "quiet", runToken, "sh", "-c", script)
	lines := runnerLines(t, out, "quiet", runToken)
	matches := func(pattern, line string) {
		t.Helper()
		if !regexp.MustCompile(pattern).MatchString(line) {
			t.Fatalf("%q !~ %q (%q)", line, pattern, lines)
		}
	}
	matches(`^restart policy: respawns 0.1 s after each exit \(doubling up to [0-9.]+ s while it exits within `+
		`[0-9.]+ s\); a Ctrl-C by hand ends it$`, lines[2])
	matches(`^exited with code 143 \(SIGTERM\); runs again in [0-9.]+ s \(Ctrl-C stops it for good\)$`, lines[4])
	matches(`^started .* \(run 2\) in /srv$`, lines[5])
	want(t, lines[len(lines)-1], "exited with code 0; not run again (stopped by loomux-service stop)")
}

// test: a Ctrl-C that reaches the runner just before the command exits (ssh exits 255 at once) is the exit check's,
// however late the runner's signal goroutine notes it: interrupted by hand, never run again, with --respawn or without
func TestACtrlCJustBeforeTheExitIsTheExitChecksHoweverLateItIsNoted(t *testing.T) {
	for _, respawn := range []bool{true, false} {
		t.Run(map[bool]string{true: "respawn", false: "once"}[respawn], func(t *testing.T) {
			home(t)
			svc, fake, out := service(t)
			noExec(svc)
			fields := []any{"health", "up"}
			if respawn {
				fields = append(fields, "respawn", 0.1)
			}
			_, runToken := recordRun(svc, fake, "ssh", fields...)
			noting = func() { time.Sleep(300 * time.Millisecond) }
			t.Cleanup(func() { noting = nil })
			runRunner(svc, "ssh", runToken, "sh", "-c", "kill -INT $PPID; exit 255")
			record := svc.Store.Read("ssh")
			want(t, []string{record.Str("health"), jsonvalue.Str(record.Value("exits"))}, []string{"interrupted", "1"})
			stdout, _ := out.take()
			contains(t, stdout, "exited with code 255; not run again (interrupted by hand)")
			if strings.Contains(stdout, "runs again") {
				t.Fatal(stdout)
			}
		})
	}
}

// settleHooks gives a test a short SettleS and counts the runner's marks; a mark numbered in skip is never sent (it
// never comes), the others are sent as the runner sends them, once before's signals reached the runner. A signal that
// kill sent but whose handler still runs on another thread can reach the runtime's queue after a mark sent at once
// (the residual window of settleSignal, #425): each is awaited on a channel of its own, which the os/signal loop
// fills in the same pass as the runner's, before it can take the mark.
func settleHooks(t *testing.T, bound float64, skip map[int32]bool, before ...syscall.Signal) *atomic.Int32 {
	t.Helper()
	savedMark, savedBound := markSelf, SettleS
	t.Cleanup(func() { markSelf, SettleS = savedMark, savedBound })
	SettleS = bound
	marked := new(atomic.Int32)
	markSelf = func() {
		if skip[marked.Add(1)] {
			return
		}
		for _, signum := range before {
			arrived := make(chan os.Signal, 1)
			signal.Notify(arrived, signum)
			syscall.Kill(os.Getpid(), signum)
			select {
			case <-arrived:
			case <-time.After(5 * time.Second): // never came: the test's assertion reports it
			}
			signal.Stop(arrived)
		}
		savedMark()
	}
	return marked
}

func noted(runner *Runner) int {
	runner.mu.Lock()
	defer runner.mu.Unlock()
	return len(runner.interrupts)
}

// test: a settle past its bound (its mark never came) leaves the next settle as it was: that one sends its own mark,
// notes the Ctrl-C that came before it and returns on it, never waiting out its bound
func TestASettlePastItsBoundLeavesTheNextOneItsOwnMark(t *testing.T) {
	home(t)
	svc, fake, _ := service(t)
	_, runToken := recordRun(svc, fake, "ssh", "health", "up")
	runner := svc.NewRunner("ssh", runToken, []string{"true"})
	marked := settleHooks(t, 1.0, map[int32]bool{1: true})
	noting = func() { time.Sleep(100 * time.Millisecond) }
	t.Cleanup(func() { noting = nil })
	stop := runner.signals()
	t.Cleanup(stop)
	began := time.Now()
	runner.settle()
	if took := time.Since(began); took < time.Second {
		t.Fatalf("the first settle returned after %v without its mark", took)
	}
	syscall.Kill(os.Getpid(), syscall.SIGINT)
	began = time.Now()
	runner.settle()
	took := time.Since(began)
	if marked.Load() != 2 {
		t.Fatalf("the second settle sent no mark of its own (%d marks, %v)", marked.Load(), took)
	}
	if took >= time.Second {
		t.Fatalf("the second settle waited out its bound (%v)", took)
	}
	if noted(runner) != 1 {
		t.Fatalf("the Ctrl-C before the second settle was not noted when it returned (%d)", noted(runner))
	}
}

// test: a mark that reached the runner before a settle asked (a timed-out settle's late mark) never answers it: the
// settle returns on its own mark, once the signals that reached the runner before that mark are noted
func TestAMarkSentBeforeASettleNeverAnswersIt(t *testing.T) {
	for round := range 6 { // the old code took the early mark about one round in two
		t.Run(fmt.Sprint(round), func(t *testing.T) {
			home(t)
			svc, fake, _ := service(t)
			_, runToken := recordRun(svc, fake, "ssh", "health", "up")
			runner := svc.NewRunner("ssh", runToken, []string{"true"})
			marked := settleHooks(t, 1.0, map[int32]bool{1: true}, syscall.SIGINT)
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			t.Cleanup(func() { once.Do(func() { close(release) }) })
			var notes atomic.Int32
			noting = func() {
				if notes.Add(1) == 1 { // the first SIGINT holds the signals goroutine while the late mark comes
					close(entered)
					<-release
					return
				}
				time.Sleep(100 * time.Millisecond)
			}
			t.Cleanup(func() { noting = nil })
			stop := runner.signals()
			t.Cleanup(stop)
			runner.settle() // past its bound: its mark never came
			syscall.Kill(os.Getpid(), syscall.SIGINT)
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("the SIGINT was never noted")
			}
			syscall.Kill(os.Getpid(), settleSignal) // the first settle's late mark
			time.Sleep(50 * time.Millisecond)
			settled := make(chan struct{})
			go func() { runner.settle(); close(settled) }()
			time.Sleep(50 * time.Millisecond) // the second ask waits for the signals goroutine
			once.Do(func() { close(release) })
			select {
			case <-settled:
			case <-time.After(5 * time.Second):
				t.Fatal("the second settle never returned")
			}
			if marked.Load() != 2 || noted(runner) != 2 {
				t.Fatalf("the second settle returned on the earlier mark (%d marks, %d interrupts noted)",
					marked.Load(), noted(runner))
			}
		})
	}
}

// test: stop returns only once the signals goroutine is done: a SIGINT it is still noting is noted before stop
// returns, never after it (a test's noting hook, the runner's state)
func TestStopReturnsOnceTheSignalsGoroutineIsDone(t *testing.T) {
	home(t)
	svc, fake, _ := service(t)
	_, runToken := recordRun(svc, fake, "ssh", "health", "up")
	runner := svc.NewRunner("ssh", runToken, []string{"true"})
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	noting = func() {
		close(entered)
		<-release
	}
	t.Cleanup(func() { noting = nil })
	stop := runner.signals()
	syscall.Kill(os.Getpid(), syscall.SIGINT)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the SIGINT was never noted")
	}
	stopped := make(chan struct{})
	go func() { stop(); close(stopped) }()
	select {
	case <-stopped:
		t.Fatal("stop returned while the signals goroutine was still noting a SIGINT")
	case <-time.After(200 * time.Millisecond):
	}
	once.Do(func() { close(release) })
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("stop never returned")
	}
	if noted(runner) != 1 {
		t.Fatalf("%d interrupts noted when stop returned", noted(runner))
	}
}
