package lane

// #604: a state notice of a lane its caller closes. What a listener has not handed over yet is dropped while that close
// runs and once the lane is closed, as `gone` is (#581); what a harness already holds (Codex queues what it is pushed until
// its turn ends) names no command that fails on the closed lane. On the Rex and Herdr fakes, on virtual time.

import (
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// The scene of the live test: a Codex coordinator is pushed its lane's result while the lane still works, then the lane's
// settled notice; it closes the lane in that turn, and only then does Codex show what it queued. Each queued event's next
// command, run then, does not fail.
func TestANoticeQueuedBeforeItsCallersCloseNamesNoCommandThatFailsOnTheClosedLane(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, result := sentWorking(t, e, "lane-a")
		asked := queued(t, func(string) error { return nil }) // Codex's queue: shown once the coordinator's turn ends
		closed := make(chan struct{})
		saved := subscribeClosed
		t.Cleanup(func() { subscribeClosed = saved })
		subscribeClosed = func(io.Writer) <-chan struct{} { return nil }
		anyExited = func(...liveProcess) <-chan struct{} { return closed } // restored with the engine's
		end := sync.OnceFunc(func() { close(closed) })
		e.unblock(end)
		listening := codexListen(e)
		time.Sleep(time.Second) // sleep virtual: its resync is told by then
		os.WriteFile(result, []byte("done\nRESULT: done\n"), 0o644)
		time.Sleep(time.Second) // sleep virtual: the result, told while the lane works
		shown := len(asked())   // what an idle Codex showed at once: the turn in which its coordinator closes the lane
		if shown == 0 || !strings.Contains(asked()[shown-1], "\nlane-event result ") {
			t.Fatalf("the result was not queued: %q", asked())
		}
		e.idle(pane)
		settled := func() bool {
			return slices.ContainsFunc(asked(), func(message string) bool {
				return strings.Contains(message, "\nlane-event notice ") && strings.Contains(message, `text="settled: `)
			})
		}
		if !waitUntil(20*time.Minute, settled) {
			t.Fatalf("no settled notice was queued: %q", asked())
		}
		end() // one run at a time in this engine: what Codex holds stays queued all the same
		listening.wait(t, time.Minute)
		if code, out, errs := e.run("close", "lane-a"); code != 0 {
			t.Fatalf("its caller's close: %d %s %s", code, out, errs)
		}
		for _, message := range asked()[shown:] { // what Codex shows once that turn ends
			_, next, _ := strings.Cut(message, " next: ")
			words := strings.Fields(next)
			if len(words) < 2 || words[0] != Tool {
				t.Errorf("its next command: %q", message)
				continue
			}
			if code, out, errs := e.run(words[1:]...); code != 0 {
				t.Errorf("%q, run after the close: %d %s %s", next, code, out, errs)
			}
		}
	})
}

// A settled notice judged while its caller's own close runs is not told; it is told once that close fails, and another
// caller's close stops nothing.
func TestASubscriberTellsNoSettledNoticeOfALaneItsCallerIsClosing(t *testing.T) {
	own := int64(os.Getpid())
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		panes, results := map[string]string{}, map[string]string{}
		for _, lane := range []string{"lane-a", "lane-b"} {
			panes[lane], results[lane] = sentWorking(t, e, lane)
		}
		r := subscribed(t, e, nil)
		r.await(t, 2, "resync")
		for _, lane := range []string{"lane-a", "lane-b"} {
			os.WriteFile(results[lane], []byte("done\nRESULT: done\n"), 0o644)
		}
		r.await(t, 2, "result")
		mine := closingMark(t, "lane-a", e.fake.Own, "", own)
		closingMark(t, "lane-b", "w7:p7", "", own) // another caller's close
		for _, pane := range panes {
			e.idle(pane)
		}
		notices := r.await(t, 1, "notice")
		time.Sleep(10 * time.Minute) // sleep virtual: past every backstop
		if notices = r.events("notice"); len(notices) != 1 || notices[0].Lane != "lane-b" ||
			!strings.HasPrefix(notices[0].Text, "settled: ") {
			t.Errorf("while lane-a's close runs: %+v", notices)
		}
		os.Remove(mine) // that close failed: the lane is still open
		if notices = r.await(t, 2, "notice"); notices[1].Lane != "lane-a" || !strings.HasPrefix(notices[1].Text, "settled: ") {
			t.Errorf("after a failed close: %+v", notices)
		}
		r.stop(t)
	})
}

// A close that starts after Judge returned a once-per-send outcome and before the listener tells it drops that notice; when
// that close fails, the notice is told all the same (Judge had marked it reported as it returned it).
func TestASettledNoticeDroppedByACloseBetweenItsJudgementAndItsTellingIsToldIfThatCloseFails(t *testing.T) {
	own := int64(os.Getpid())
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, result := sentWorking(t, e, "lane-a")
		r := subscribed(t, e, nil)
		r.await(t, 1, "resync")
		os.WriteFile(result, []byte("done\nRESULT: done\n"), 0o644)
		r.await(t, 1, "result")
		var mu sync.Mutex
		var mark string
		saved := beforeTell
		t.Cleanup(func() { beforeTell = saved })
		beforeTell = func(lane string, verdict Verdict) {
			mu.Lock()
			defer mu.Unlock()
			if mark == "" && verdict.Kind == OutcomeSettled && !closedBy(lane, e.fake.Own) {
				mark = closingMark(t, lane, e.fake.Own, "", own) // the close begins now: judged, not told yet
			}
		}
		e.idle(pane)
		time.Sleep(10 * time.Minute) // sleep virtual: past every backstop
		mu.Lock()
		dropped := mark
		mu.Unlock()
		if dropped == "" || len(r.events("notice")) != 0 {
			t.Fatalf("no settled notice judged, or told while its close runs: %q %+v", dropped, r.events("notice"))
		}
		os.Remove(dropped) // that close failed: the lane is still open, on the same send
		if notices := r.await(t, 1, "notice"); notices[0].Lane != "lane-a" || !strings.HasPrefix(notices[0].Text, "settled: ") {
			t.Errorf("after the failed close: %+v", notices)
		}
		r.stop(t)
	})
}
