package lane

// tools/mux/tests/lane/test_lane_wait_record.py, part 3: pre-submit idles, a reconnect, a lane's own loomux-job, and a
// quota failure kept for reroute.

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
)

func stampAt(seconds float64) *provider.Stamp {
	return &provider.Stamp{Time: time.Unix(0, int64(seconds*1e9)).UTC()}
}

func TestPreSubmitIdleNeverSettlesTheWait(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		pane := e.lane("lane-p", "idle")
		e.run("send", "lane-p", "task", "--no-wait")
		record, _ := recordOf(e, pane, "lane-p")
		if deref(e.paneView(pane).Agent) != "working" {
			t.Fatal("not working")
		}
		sent := floatOf(record.Value("sent"))
		e.fake.Pending = []*provider.Event{{Kind: "state", Panes: []string{pane}, State: "idle", HasState: true, UpdatedAt: stampAt(sent - 2)},
			{Kind: "state", Panes: []string{pane}, State: "blocked", HasState: true, Note: "pick one", UpdatedAt: stampAt(sent + 1)}}
		if code, out, errs := e.run("wait", "lane-p", "--foreground", "--timeout-min", "0.05"); code != 0 || !strings.Contains(out, "settled: blocked") ||
			!strings.Contains(out, "pick one") || strings.Contains(out, "settled: idle") {
			t.Error(out, errs)
		}
	})
}

func TestAReconnectRescansAfterSubscribing(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		pane, path := task(t, e, "bare-a")
		e.fake.Drops = 1
		e.fake.OnDrop = func() {
			os.WriteFile(path, []byte(waitResult), 0o644)
			e.setAgent(pane, "idle")
		}
		e.fake.resetCalls()
		if code, out, errs := e.run("wait", pane, "--foreground", "--timeout-min", "0.05"); code != 0 || !strings.Contains(out, path+" ends with 'RESULT: done'") {
			t.Fatal(out, errs)
		}
		calls := e.fake.callList()
		var subscribed []int
		for index, call := range calls {
			if call[0] == "events" {
				subscribed = append(subscribed, index)
			}
		}
		looked := false
		if len(subscribed) == 2 {
			for _, call := range calls[subscribed[1]:] {
				looked = looked || call[0] == "look"
			}
		}
		if len(subscribed) != 2 || !looked || strings.Contains(fileText(e.statePath(pane, ".log")), "polling") {
			t.Errorf("%v %v", subscribed, calls)
		}
	})
}

func TestIdleOnAnInstanceFilteredMuxJobSuppressesSettle(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		e.lane("lane-j", "idle")
		e.run("send", "lane-j", "task", "--no-wait")
		e.setAgent(e.fake.NamedAgent("lane-j"), "idle")
		rows := []*jsonvalue.Object{
			jsonvalue.NewObject("name", "old", "owner_lane", "lane-j", "owner_generation", "gen-earlier", "state", "running"),
			jsonvalue.NewObject("name", "theirs", "owner_lane", "lane-k", "owner_generation", "gen-lane-k", "state", "running"),
			jsonvalue.NewObject("name", "tests", "owner_lane", "lane-j", "owner_generation", "gen-lane-j", "state", "running", "duration_s", 90.0)}
		savedRows, savedJob := muxJobRows, trackerJob
		t.Cleanup(func() { muxJobRows, trackerJob = savedRows, savedJob })
		muxJobRows = func() ([]*jsonvalue.Object, error) { return rows, nil }
		trackerJob = func(lane, pane string, since float64) *Job { return OwnMuxJob(lane, pane, since) } // own_job: none
		if code, out, errs := e.run("wait", "lane-j", "--foreground", "--timeout-min", "0.005"); code != 0 || !strings.Contains(out, "wait timed out") ||
			!strings.Contains(fileText(e.statePath("lane-j", ".log")), "own background job pid 0 (loomux-job, tests)") {
			t.Fatal(out, errs)
		}
		rows = rows[:2]
		if code, out, errs := e.run("wait", "lane-j", "--foreground", "--timeout-min", "0.02"); code != 0 || !strings.Contains(out, "settled: idle") {
			t.Error(out, errs)
		}
	})
}

func TestAQuotaFailureIsKeptForRerouteInTheAssignmentRecord(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		pane := e.lane("lane-q", "idle")
		e.run("send", "lane-q", "task", "--no-wait")
		e.setAgent(pane, "idle")
		e.setPane(pane, func(p *fakes.Pane) { p.Note = strPtr("usage limit reached") })
		spent := jsonvalue.NewObject("key", "claude/model-a", "until", nil, "how", "test", "class", "quota", "origin", "screen")
		saved := waitQuotaOnFailure
		t.Cleanup(func() { waitQuotaOnFailure = saved })
		waitQuotaOnFailure = func(string, any, string) (string, *jsonvalue.Object) {
			return " QUOTA: claude/model-a.", jsonvalue.NewObject("quota", spent)
		}
		if code, out, errs := e.run("wait", "lane-q", "--foreground", "--timeout-min", "0.02"); code != 0 || !strings.Contains(out, "settled on a harness error") {
			t.Fatal(out, errs)
		}
		record, _ := recordOf(e, pane, "lane-q")
		failure, _ := record.Value("failure").(*jsonvalue.Object)
		if failure == nil || !sameRecord(failure.Value("quota").(*jsonvalue.Object), spent) || failure.Value("line") != "usage limit reached" ||
			QuotaFailure("lane-q", nil).Value("line") != "usage limit reached" {
			t.Fatal(record)
		}
		e.setPane(pane, func(p *fakes.Pane) { p.Note = nil })
		e.run("send", "lane-q", "again", "--no-wait")
		if record, _ = recordOf(e, pane, "lane-q"); record.Value("failure") != nil || QuotaFailure("lane-q", nil) != nil {
			t.Error(record)
		}
	})
}

func TestAPreSubmitIdleReadByALookNeverSettlesTheWait(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		pane := e.lane("lane-l", "idle")
		e.setPane(pane, func(p *fakes.Pane) { p.Steps = []string{"idle"} })
		e.run("send", "lane-l", "task", "--no-wait")
		record, _ := recordOf(e, pane, "lane-l")
		if deref(e.paneView(pane).Agent) != "idle" {
			t.Fatal(deref(e.paneView(pane).Agent))
		}
		sent := floatOf(record.Value("sent"))
		before := sent - 2
		e.setPane(pane, func(p *fakes.Pane) { p.Stamp = &before })
		e.fake.Pending = []*provider.Event{{Kind: "state", Panes: []string{pane}, State: "blocked", HasState: true, Note: "pick one", UpdatedAt: stampAt(sent + 1)}}
		if code, out, errs := e.run("wait", "lane-l", "--foreground", "--timeout-min", "0.05"); code != 0 || !strings.Contains(out, "settled: blocked") ||
			!strings.Contains(out, "pick one") || strings.Contains(out, "settled: idle") {
			t.Error(out, errs)
		}
	})
}
