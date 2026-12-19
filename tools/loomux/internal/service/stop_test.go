package service

// test_mux_service_generic.py, stop.

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
	"github.com/whirmill/loomatic/tools/loomux/internal/pyjson"
)

// test_stop_marks_interrupts_waits_closes_and_keeps_a_stopped_record
func TestStopMarksInterruptsWaitsClosesAndKeepsAStoppedRecord(t *testing.T) {
	root := home(t)
	svc, fake, out := service(t)
	mustStart(t, svc, root, "web", []string{"sleep", "60"}, startOptions{ready: ptr("up")})
	pane := svc.Store.Read("web").Str("pane_id")
	out.take()
	want(t, svc.Stop([]string{"web", "other"}), 1)
	stdout, _ := out.take()
	want(t, stdout, fmt.Sprintf("web: stopped, pane %s closed\nother: not started by loomux-service\n", pane))
	if !fake.called("send_keys", pane, "ctrl+c") || fake.has(pane) {
		t.Fatal("not interrupted and closed")
	}
	record := svc.Store.Read("web")
	if !record.Truthy("stopped_at") || pyjson.Dump(record.Value("command")) != `["sleep", "60"]` ||
		record.Value("ready") != "up" {
		t.Fatal(pyjson.Dump(record))
	}
	for _, key := range []string{"pane_id", "runner_pid", "stopping_at", "gone_at", "health"} {
		if record.Has(key) {
			t.Fatal(key)
		}
	}
	calls := len(fake.calls())
	want(t, svc.Stop([]string{"web"}), 0)
	stdout, _ = out.take()
	want(t, stdout, "web: already stopped\n")
	if len(fake.calls()) != calls || !same(svc.Store.Read("web"), record) {
		t.Fatal("a provider call or a change")
	}
	svc.List()
	stdout, _ = out.take()
	want(t, stdout, "web\tstopped\t-\tsleep 60\trestart: loomux-service restart web\n")
}

// test_a_service_that_ignores_ctrl_c_is_reported_and_its_mark_cleared
func TestAServiceThatIgnoresCtrlCIsReportedAndItsMarkCleared(t *testing.T) {
	root := home(t)
	os.Setenv("LOOMUX_SERVICE_STOP_S", "0.3")
	svc, fake, out := service(t)
	fake.stubborn = true
	mustStart(t, svc, root, "web", nil, startOptions{})
	pane := svc.Store.Read("web").Str("pane_id")
	out.take()
	want(t, svc.Stop([]string{"web"}), 1)
	stdout, _ := out.take()
	want(t, stdout, fmt.Sprintf("web: still running in %s after Ctrl-C; inspect it (fake read %s)\n", pane, pane))
	record := svc.Store.Read("web")
	if record.Has("stopping_at") || record.Has("stopped_at") || !fake.has(pane) {
		t.Fatal(pyjson.Dump(record))
	}
}

// test_stop_never_signals_or_closes_a_pane_that_is_not_the_services
func TestStopNeverSignalsOrClosesAPaneThatIsNotTheServices(t *testing.T) {
	root := home(t)
	svc, fake, _ := service(t)
	mustStart(t, svc, root, "web", nil, startOptions{})
	pane := svc.Store.Read("web").Str("pane_id")
	fake.setPane(pane, func(p *fakes.Pane) { p.Label = "someone-else" })
	svc.Stop([]string{"web"})
	if fake.called("send_keys", pane, "ctrl+c") || fake.called("close_pane", pane) || !fake.has(pane) {
		t.Fatal("touched a pane that is not the service's")
	}
}

// test_a_moved_pane_is_followed_recorded_and_stopped_where_it_is
func TestAMovedPaneIsFollowedRecordedAndStoppedWhereItIs(t *testing.T) {
	root := home(t)
	svc, fake, out := service(t)
	mustStart(t, svc, root, "web", nil, startOptions{})
	old := svc.Store.Read("web").Str("pane_id")
	fake.move(old)
	moved := fake.panes("svc-web")[0]
	out.take()
	svc.List()
	stdout, _ := out.take()
	if !strings.HasPrefix(stdout, fmt.Sprintf("web\trunning, not ready yet\t%s\t", moved)) {
		t.Fatal(stdout)
	}
	want(t, svc.Store.Read("web").Value("pane_id"), moved)
	want(t, svc.Stop([]string{"web"}), 0)
	if fake.has(moved) {
		t.Fatal("still open")
	}
}

// test_a_pane_without_a_recorded_runner_moved_during_the_stop_is_waited_on_and_closed_where_it_is
func TestAPaneWithoutARecordedRunnerMovedDuringTheStopIsWaitedOnAndClosedWhereItIs(t *testing.T) {
	home(t)
	svc, fake, out := service(t)
	fake.begin = false
	pane := fake.addPane("svc-web", "", func(p *fakes.Pane) { p.Busy = true })
	svc.Store.Write("web", object("token", "tok1", "pane_id", pane, "workspace_id", "ws1", "cwd", "/srv",
		"command", []any{"serve"}, "health", "up"))
	var moved []string
	fake.keysHook = func(target string, keys ...string) error {
		err := fake.sendKeys(target, keys...)
		now := fake.move(target)
		moved = append(moved, now)
		time.AfterFunc(300*time.Millisecond, func() { fake.setPane(now, func(p *fakes.Pane) { p.Busy = false }) })
		return err
	}
	out.take()
	code := svc.Stop([]string{"web"})
	stdout, _ := out.take()
	want(t, code, 0)
	want(t, len(moved), 1)
	now := moved[0]
	want(t, stdout, fmt.Sprintf("web: stopped, pane %s closed\n", now))
	calls := fake.calls()
	sent := -1
	for index, call := range calls {
		if fmt.Sprintf("%v", call) == fmt.Sprintf("%v", []any{"send_keys", pane, "ctrl+c"}) {
			sent = index
		}
	}
	for _, call := range calls[sent:] {
		if fmt.Sprintf("%v", call) == fmt.Sprintf("%v", []any{"pane_busy", pane}) {
			t.Fatal("asked the old ID")
		}
	}
	if !fake.called("pane_busy", now) || !fake.called("close_pane", now) || fake.has(now) ||
		!svc.Store.Read("web").Truthy("stopped_at") {
		t.Fatal("not waited on and closed where it is")
	}
}

// test_a_stop_that_fails_clears_only_its_own_mark_and_keeps_a_newer_record
func TestAStopThatFailsClearsOnlyItsOwnMarkAndKeepsANewerRecord(t *testing.T) {
	root := home(t)
	svc, fake, out := service(t)
	mustStart(t, svc, root, "web", nil, startOptions{})
	pane := svc.Store.Read("web").Str("pane_id")
	newer := object("cwd", "/srv", "command", []any{"new"}, "token", "new1", "workspace_id", "ws1",
		"pane_id", "ws1:p77", "stopping_at", Now())
	fake.close = func(target string) {
		fake.closePane(target)
		svc.Store.Write("web", newer)
	}
	out.take()
	want(t, svc.Stop([]string{"web"}), 1)
	stdout, _ := out.take()
	want(t, stdout, "web: its record changed during stop (a newer start?); run loomux-service list; record kept\n")
	if !same(svc.Store.Read("web"), newer) || fake.has(pane) {
		t.Fatal("the newer record changed, or the pane is open")
	}
	os.Remove(svc.Store.Path("web"))
	mustStart(t, svc, root, "web", nil, startOptions{})
	fake.close = nil
	fake.stubborn = true
	fake.keysHook = func(string, ...string) error { return svc.Store.Write("web", newer) }
	want(t, svc.Stop([]string{"web"}), 1)
	if !same(svc.Store.Read("web"), newer) {
		t.Fatal("the newer record's mark was cleared")
	}
}

// test_stop_and_start_refuse_while_the_runner_lives_and_its_pane_cannot_be_found
func TestStopAndStartRefuseWhileTheRunnerLivesAndItsPaneCannotBeFound(t *testing.T) {
	root := home(t)
	svc, fake, out := service(t)
	proc, started := liveProcess(t)
	mustStart(t, svc, root, "alive", nil, startOptions{})
	record := svc.Store.Read("alive")
	pane := record.Str("pane_id")
	svc.Store.Update("alive", record.Str("token"), "runner_pid", int64(proc), "runner_started", started)
	var hidden *fakes.Pane
	fake.do(func() {
		hidden = fake.Panes[pane]
		fake.Provider.Vanish(pane)
	})
	out.take()
	want(t, svc.Stop([]string{"alive"}), 1)
	stdout, _ := out.take()
	contains(t, stdout, "is still alive")
	contains(t, stdout, "record kept")
	contains(t, stdout, fmt.Sprintf("confirm/kill pid %d", proc))
	contains(t, stdout, svc.Store.Path("alive"))
	if kept := svc.Store.Read("alive"); kept == nil || kept.Has("stopping_at") {
		t.Fatal("record not kept, or its mark not cleared")
	}
	_, err := start(svc, root, "alive", nil, startOptions{})
	refused(t, err, fmt.Sprintf("runner pid %d still alive", proc))
	fake.do(func() {
		fake.Panes[pane] = hidden
		fake.Order = append(fake.Order, pane)
	})
	svc.Store.Update("alive", record.Str("token"), "runner_pid", nil, "runner_started", nil)
	want(t, svc.Stop([]string{"alive"}), 0)
	if !svc.Store.Read("alive").Truthy("stopped_at") {
		t.Fatal("not stopped")
	}
}

// test_a_reused_or_older_runner_pid_never_blocks_stop_and_never_signals_its_process
func TestAReusedOrOlderRunnerPIDNeverBlocksStopAndNeverSignalsItsProcess(t *testing.T) {
	root := home(t)
	svc, _, out := service(t)
	proc, started := liveProcess(t)
	parsed, _ := time.Parse("Mon Jan _2 15:04:05 2006", started)
	began := float64(parsed.Unix())
	base := func(pairs ...any) Record {
		return object(append([]any{"cwd", "/srv", "command", []any{"sleep", "600"}, "workspace_id", "ws1",
			"runner_pid", int64(proc)}, pairs...)...)
	}
	svc.Store.Write("reused", base("token", "t1", "pane_id", "ws1:p91", "runner_started", "Thu Jan  1 00:00:00 1970"))
	want(t, svc.Stop([]string{"reused"}), 0)
	svc.Store.Write("same", base("token", "t2", "pane_id", "ws1:p92", "runner_started", started))
	want(t, svc.Stop([]string{"same"}), 1)
	if svc.Store.Read("same").Has("stopped_at") {
		t.Fatal("stopped a live runner's record")
	}
	svc.Store.Write("legacy-reused", base("token", "t3", "pane_id", "ws1:p93", "started_at", began-3600,
		"run_started_at", began-3600))
	want(t, svc.Stop([]string{"legacy-reused"}), 0)
	svc.Store.Write("legacy-start", base("token", "t4", "pane_id", "ws1:p94", "started_at", began-3600))
	mustStart(t, svc, root, "legacy-start", nil, startOptions{})
	svc.Store.Write("legacy-live", base("token", "t5", "pane_id", "ws1:p95", "started_at", began))
	out.take()
	want(t, svc.Stop([]string{"legacy-live"}), 1)
	stdout, _ := out.take()
	contains(t, stdout, svc.Store.Path("legacy-live"))
	contains(t, stdout, fmt.Sprintf("confirm/kill pid %d", proc))
	contains(t, stdout, "remove")
	if !processAlive(proc) {
		t.Fatal("the unrelated process was signalled")
	}
}

// test_stop_reads_the_record_first_and_skips_what_it_says_is_over
func TestStopReadsTheRecordFirstAndSkipsWhatItSaysIsOver(t *testing.T) {
	home(t)
	svc, fake, _ := service(t)
	base := func(pairs ...any) Record {
		return object(append([]any{"cwd", "/srv", "command", []any{"sleep", "600"}, "workspace_id", "ws1"},
			pairs...)...)
	}
	svc.Store.Write("done-gone", base("token", "t1", "pane_id", "ws1:p92", "gone_at", Now()-5))
	calls := len(fake.calls())
	want(t, svc.Stop([]string{"done-gone"}), 0)
	if len(fake.calls()) != calls || !svc.Store.Read("done-gone").Truthy("stopped_at") {
		t.Fatal("a provider call, or not stopped")
	}
	left := fake.addPane("svc-stopped-open", "")
	svc.Store.Write("stopped-open", base("token", "t2", "pane_id", left, "stopped_at", Now()-5))
	want(t, svc.Stop([]string{"stopped-open"}), 0)
	if fake.has(left) || fake.called("send_keys", left, "ctrl+c") {
		t.Fatal("not closed, or interrupted")
	}
	svc.Store.Write("stopped-closed", base("token", "t3", "pane_id", "ws1:p93", "stopped_at", Now()-5))
	before := len(fake.calls())
	want(t, svc.Stop([]string{"stopped-closed"}), 0)
	for _, call := range fake.calls()[before:] {
		if call[0] == "send_keys" || call[0] == "close_pane" {
			t.Fatal(call)
		}
	}
	idle := fake.addPane("svc-exited", "")
	svc.Store.Write("exited", base("token", "t4", "pane_id", idle, "shell_pid", int64(1),
		"exit", object("code", int64(0), "at", Now())))
	want(t, svc.Stop([]string{"exited"}), 0)
	if fake.has(idle) || fake.called("send_keys", idle, "ctrl+c") {
		t.Fatal("not closed, or interrupted")
	}
}
