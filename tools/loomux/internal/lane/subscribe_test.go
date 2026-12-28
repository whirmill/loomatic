package lane

// #550: `lane subscribe --mine`, the listener that tells every event of the caller's lanes as a line and stays: one
// line and one write per event, the caller's cursor moved only once its line is written (a kill in between repeats the
// event under the same id, never loses it), where each lane stands first at every start, a last line once no lane is
// left, one listener per caller's own pane. On the Rex and Herdr fakes in process, on virtual time; the process-level
// scenes on their CLI fakes are in subscribe_process_test.go.

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
)

// toldEvent is one event line as its reader reads it (--json).
type toldEvent struct {
	ID, Kind, Lane, Machine, Text, Next string
	Seen                                bool
}

// reading is a listener's reader: every write it got, what it does at each (onWrite), and its going away (closed).
type reading struct {
	mu      sync.Mutex
	writes  []string
	onWrite func(e toldEvent) error
	closed  chan struct{}
	once    sync.Once
	*ran    // its run
}

func (r *reading) Write(data []byte) (int, error) {
	var e toldEvent
	json.Unmarshal(data, &e)
	r.mu.Lock()
	r.writes = append(r.writes, string(data))
	onWrite := r.onWrite
	r.mu.Unlock()
	if onWrite != nil {
		if err := onWrite(e); err != nil {
			return 0, err
		}
	}
	return len(data), nil
}

// events are the events read so far (kinds: only these kinds).
func (r *reading) events(kinds ...string) []toldEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	var found []toldEvent
	for _, line := range r.writes {
		var e toldEvent
		if json.Unmarshal([]byte(line), &e) == nil && (len(kinds) == 0 || slices.Contains(kinds, e.Kind)) {
			found = append(found, e)
		}
	}
	return found
}

func (r *reading) leave() { r.once.Do(func() { close(r.closed) }) }

// stop is the reader going away: the listener ends by itself, with no `end` line.
func (r *reading) stop(t *testing.T) {
	t.Helper()
	r.leave()
	r.wait(t, 5*time.Second)
	if r.code != 0 || r.errs != "" {
		t.Errorf("its reader gone: %d %s", r.code, r.errs)
	}
}

// await waits until n events of kind (any for "") were read and returns them.
func (r *reading) await(t *testing.T, n int, kinds ...string) []toldEvent {
	t.Helper()
	if !waitUntil(20*time.Minute, func() bool { return len(r.events(kinds...)) >= n }) {
		t.Fatalf("%d event(s) of %v never came: %+v", n, kinds, r.events())
	}
	return r.events(kinds...)
}

// subscribed starts `lane subscribe --mine --json` in the background, read by the returned reader.
func subscribed(t *testing.T, e *engine, onWrite func(toldEvent) error) *reading {
	t.Helper()
	r := &reading{closed: make(chan struct{}), onWrite: onWrite}
	savedOut, savedClosed := subscribeOut, subscribeClosed
	subscribeOut = func() io.Writer { return r }
	subscribeClosed = func(io.Writer) <-chan struct{} { return r.closed }
	t.Cleanup(func() { subscribeOut, subscribeClosed = savedOut, savedClosed })
	e.unblock(r.leave)
	r.ran = e.background("subscribe", "--mine", "--json")
	return r
}

// cursorFile is the caller's cursor of lane.
func cursorFile(e *engine, lane string) string {
	meta, _ := LaneMeta(lane)
	path, _ := CursorPath(meta, e.fake.Own)
	return path
}

func toldLog(cursor string) int64 {
	spec, _ := readJSON(cursor).Value("checkpoints").(*jsonvalue.Object)
	log, _ := jsonvalue.Int(spec.Value("log"))
	return log
}

func TestASubscriberTellsTwoEventsFiftyMillisecondsApartAndStays(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, result := sentWorking(t, e, "lane-a")
		log, cursor := e.statePath("lane-a", ".checkpoints"), cursorFile(e, "lane-a")
		var mu sync.Mutex
		early := map[string]bool{} // the events whose cursor had moved before their line was written (under mu)
		r := subscribed(t, e, func(got toldEvent) error {
			mu.Lock()
			defer mu.Unlock()
			held := readJSON(cursor)
			switch {
			case got.Kind == "checkpoint" && strings.HasSuffix(got.ID, ".1"):
				early[got.ID] = toldLog(cursor) >= 1
			case got.Kind == "checkpoint":
				early[got.ID] = toldLog(cursor) >= 2
			case got.Kind == "result":
				early[got.ID] = held.Truthy("result")
			}
			return nil
		})
		r.await(t, 1, "resync")
		checkpoint(t, log, pane, "one")
		// sleep virtual: the second event 50 ms after the first
		time.Sleep(50 * time.Millisecond)
		checkpoint(t, log, pane, "two")
		points := r.await(t, 2, "checkpoint")
		os.WriteFile(result, []byte("done\nRESULT: done\n"), 0o644)
		results := r.await(t, 1, "result")
		if !r.stillRunning(3 * time.Second) {
			t.Fatalf("it ended: %d %s", r.code, r.errs)
		}
		if len(points) != 2 || points[0].Text != "one" || points[1].Text != "two" || points[0].ID == points[1].ID ||
			points[0].Next != "lane checkpoints lane-a" || points[0].Machine != "local" {
			t.Errorf("checkpoints: %+v", points)
		}
		if results[0].Text != "RESULT: done (lane working)" || results[0].Next != "lane result lane-a" {
			t.Errorf("result: %+v", results)
		}
		mu.Lock()
		defer mu.Unlock()
		for id, moved := range early {
			if moved {
				t.Errorf("%s: its cursor moved before its line was written", id)
			}
		}
		if len(early) != 3 || toldLog(cursor) != 2 || readJSON(cursor).Value("result") != digestOf(t, result) {
			t.Errorf("the cursor after them: %v (%v)", readJSON(cursor), early)
		}
		if all := r.events(); len(all) != 4 { // the resync and the three
			t.Errorf("told more than once: %+v", all)
		}
		r.stop(t)
		// what a wait, watch or status reads of it: delivered
		if code, out, errs := e.run("watch", "--mine", "--foreground", "--timeout-min", "0.03"); code != 0 ||
			!strings.Contains(out, "no event from lane-a") {
			t.Errorf("a watch after it: %d %s %s", code, out, errs)
		}
	})
}

func TestASubscriberKilledBetweenALineAndItsCursorTellsTheEventAgain(t *testing.T) {
	killed := errors.New("killed") // the line reached its reader, and the listener went no further
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, result := sentWorking(t, e, "lane-a")
		log := e.statePath("lane-a", ".checkpoints")
		steps := []struct {
			kind string
			make func()
		}{
			{"checkpoint", func() { checkpoint(t, log, pane, "one") }},
			{"blocked", func() {
				e.setPane(pane, func(p *fakes.Pane) { p.Agent, p.Note = strPtr("blocked"), strPtr("Allow this?") })
			}},
			{"result", func() { os.WriteFile(result, []byte("done\nRESULT: done\n"), 0o644) }},
		}
		for _, step := range steps {
			step.make()
			ids := []string{}
			for _, dies := range []bool{true, true, false} {
				r := subscribed(t, e, func(got toldEvent) error {
					if dies && got.Kind == step.kind {
						return killed
					}
					return nil
				})
				ids = append(ids, r.await(t, 1, step.kind)[0].ID)
				if !dies {
					r.stop(t)
				} else if r.wait(t, 5*time.Second); r.code != 1 {
					t.Errorf("%s: %d %s", step.kind, r.code, r.errs)
				}
			}
			if ids[0] != ids[1] || ids[1] != ids[2] {
				t.Errorf("%s: not the same id each time: %v", step.kind, ids)
			}
			r := subscribed(t, e, nil) // its cursor moved with the third: not told again
			r.await(t, 1, "resync")
			if !r.stillRunning(time.Minute) || len(r.events()) != 1 {
				t.Errorf("%s: told again after its cursor moved: %+v", step.kind, r.events())
			}
			r.stop(t)
		}
	})
}

func TestASubscriberFirstSaysWhereEachLaneStands(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		paneA, _ := sentWorking(t, e, "lane-a")
		_, resultB := sentWorking(t, e, "lane-b")
		paneC, _ := sentWorking(t, e, "lane-c")
		logA := e.statePath("lane-a", ".checkpoints")
		os.WriteFile(resultB, []byte("done\nRESULT: done\n"), 0o644)
		r := subscribed(t, e, nil)
		r.await(t, 1, "result")
		first := r.events()
		if len(first) != 4 || first[0].Kind != "resync" || first[1].Kind != "resync" || first[2].Kind != "resync" ||
			!first[0].Seen || first[0].Text != "working; result: none; checkpoints: 0, 0 not told yet" ||
			first[1].Seen || !strings.Contains(first[1].Text, "result: RESULT: done (not told yet)") ||
			first[1].Next != "lane result lane-b" {
			t.Fatalf("the first start: %+v", first)
		}
		r.stop(t)
		// while no listener runs: a checkpoint on lane-a, then the coordinator's next send to it; lane-c's dialog
		checkpoint(t, logA, paneA, "before the send")
		if code, out, errs := e.run("send", "lane-a", "more", "--no-wait"); code != 0 {
			t.Fatal(out, errs)
		}
		e.setPane(paneC, func(p *fakes.Pane) { p.Agent, p.Note = strPtr("blocked"), strPtr("Allow this?") })
		r = subscribed(t, e, nil)
		points, dialogs := r.await(t, 1, "checkpoint"), r.await(t, 1, "blocked")
		again := r.events("resync")
		if points[0].Text != "before the send" || dialogs[0].Text != "Allow this?" {
			t.Errorf("told: %+v", r.events())
		}
		if again[0].Seen || !strings.HasSuffix(again[0].Text, "checkpoints: 1, 1 not told yet") || !again[1].Seen ||
			!strings.Contains(again[1].Text, "result: RESULT: done;") || again[2].Seen ||
			!strings.HasPrefix(again[2].Text, "blocked on 'Allow this?'") || again[1].ID == first[1].ID {
			t.Errorf("the second start: %+v", again)
		}
		r.stop(t)
		r = subscribed(t, e, nil) // the dialog still open, told before: its resync waits for the caller still
		if last := r.await(t, 3, "resync"); last[2].Seen || !last[0].Seen {
			t.Errorf("the third start: %+v", last)
		}
		r.stop(t)
	})
}

func TestASubscriberTellsAStandingStateOnceAndItsReturnAgain(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, _ := sentWorking(t, e, "lane-a")
		shows := func(state, note string) {
			e.setPane(pane, func(p *fakes.Pane) { p.Agent, p.Note = strPtr(state), strPtr(note) })
		}
		r := subscribed(t, e, nil)
		r.await(t, 1, "resync")
		shows("blocked", "Allow this?")
		r.await(t, 1, "blocked")
		// sleep virtual: the dialog stays open for an hour
		time.Sleep(time.Hour)
		if told := r.events("blocked"); len(told) != 1 {
			t.Fatalf("an open dialog told %d times", len(told))
		}
		shows("blocked", "And this?") // another dialog
		r.await(t, 2, "blocked")
		shows("working", "")
		// sleep virtual: the lane is seen at work
		time.Sleep(10 * time.Minute)
		shows("blocked", "And this?") // the same words, a new dialog
		told := r.await(t, 3, "blocked")
		if told[0].ID == told[1].ID || told[1].ID == told[2].ID || told[2].Text != "And this?" ||
			told[2].Next != "lane read lane-a" {
			t.Errorf("%+v", told)
		}
		e.fake.Vanish(pane)
		if gone := r.await(t, 1, "gone"); gone[0].Next != "lane close lane-a" {
			t.Errorf("%+v", gone)
		}
		// sleep virtual: the lane stays gone and open
		time.Sleep(time.Hour)
		if all := r.events(); len(all) != 5 {
			t.Errorf("%+v", all)
		}
		// it drives nothing: no prompt, key, start or close of its own
		if driven := e.calls("submit", "send_keys", "open_lane", "start_agent", "close_lane"); len(driven) != 1 {
			t.Errorf("only the test's own send: %v", driven)
		}
		r.stop(t)
	})
}

func TestASubscriberTellsAStateWithNoKindOfItsOwnAsANotice(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		paneA, _ := sentWorking(t, e, "lane-a")
		paneB, _ := sentWorking(t, e, "lane-b")
		logA, recordA := e.statePath("lane-a", ".checkpoints"), RecordFile("lane-a")
		r := subscribed(t, e, nil)
		r.await(t, 2, "resync")
		e.setPane(paneA, func(p *fakes.Pane) { p.Agent, p.Note = strPtr("idle"), strPtr("API Error: 500") })
		failed := r.await(t, 1, "notice")
		if recorded := readJSON(recordA).Object("failure"); recorded.Str("line") != "API Error: 500" {
			t.Errorf("the lane's record of it: %v", readJSON(recordA)) // what lane reroute reads
		}
		e.setAgent(paneB, "idle")
		quiet := r.await(t, 2, "notice")
		row, _ := json.Marshal(map[string]any{"kind": "alert", "text": "disk full"})
		os.WriteFile(logA, append(row, '\n'), 0o644) // what the lane wrote itself
		alerts := r.await(t, 1, "alert")
		if !strings.HasPrefix(failed[0].Text, "failed: API Error: 500") || failed[0].Lane != "lane-a" ||
			failed[0].Next != "lane read lane-a" || !strings.HasPrefix(quiet[1].Text, "quiet: idle for 5 min") ||
			alerts[0].Text != "disk full" || len(r.events("notice")) != 2 {
			t.Errorf("%+v", r.events())
		}
		r.stop(t)
	})
}

func TestASubscriberJoinsAndDropsLanesAndEndsWithTheLast(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		sentWorking(t, e, "lane-a")
		paneB, _ := sentWorking(t, e, "lane-b")
		logB, dirA, dirB := e.statePath("lane-b", ".checkpoints"), LaneDir("lane-a"), LaneDir("lane-b")
		aside := e.base + "/aside-b"
		if err := os.Rename(dirB, aside); err != nil {
			t.Fatal(err)
		}
		far := farLane(t, e, "far-b") // on another machine, which does not answer: said once, and the rest goes on (#552)
		r := subscribed(t, e, nil)
		named, away := r.await(t, 1, "resync"), r.await(t, 1, "notice")
		if named[0].Lane != "lane-a" || away[0].Machine != "box2" || away[0].Lane != "" || away[0].Next != "lane status" ||
			!strings.HasPrefix(away[0].Text, "box2 cannot be followed: box2: no such machine. Its lanes (far-b) are not followed") {
			t.Errorf("%+v %+v", named, away)
		}
		if err := os.Rename(aside, dirB); err != nil { // started while it runs
			t.Fatal(err)
		}
		// sleep virtual: the file event joins it
		time.Sleep(3 * time.Second)
		checkpoint(t, logB, paneB, "from a joined lane")
		if joined := r.await(t, 1, "checkpoint"); joined[0].Lane != "lane-b" {
			t.Errorf("%+v", joined)
		}
		os.Rename(dirA, e.base+"/closed-a")
		os.Rename(dirB, e.base+"/closed-b")
		if !r.stillRunning(time.Minute) {
			t.Fatalf("it ended with a lane of the caller's on box2: %d %s", r.code, r.errs)
		}
		os.RemoveAll(filepath.Dir(filepath.Dir(far)))
		r.wait(t, time.Minute)
		all := r.events()
		if last := all[len(all)-1]; r.code != 0 || last.Kind != "end" || last.Next != "lane subscribe --mine" ||
			len(r.events("end")) != 1 || len(r.events("resync")) != 1 || len(r.events("notice")) != 1 {
			t.Errorf("%d %s %+v", r.code, r.errs, all)
		}
		// with no lane at all: the end line, at once
		if none := subscribed(t, e, nil); true {
			none.wait(t, 5*time.Second)
			if told := none.events(); none.code != 0 || len(told) != 1 || told[0].Kind != "end" ||
				told[0].ID == all[len(all)-1].ID {
				t.Errorf("none open: %d %s %+v", none.code, none.errs, told)
			}
		}
	})
}

func TestASubscriberTellsWhatASendMadeWhileItRunsWouldHide(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, silent) // no file event: the send's record and the checkpoint are read at one look
		pane, result := sentWorking(t, e, "lane-a")
		log, record := e.statePath("lane-a", ".checkpoints"), RecordFile("lane-a")
		r := subscribed(t, e, nil)
		r.await(t, 1, "resync")
		checkpoint(t, log, pane, "just before the send")
		os.WriteFile(result, []byte("done\nRESULT: done\n"), 0o644)
		next := jsonvalue.DecodeObject(string(aNewerSend(t, readBytes(t, record))))
		next.Set("checkpoints", jsonvalue.NewObject("lane", "lane-a", "file", nil, "pattern", CheckpointPat, "log", 1,
			"lines", 0)) // the send's own baseline counts it, and its at_send the result
		next.Set("at_send", jsonvalue.NewObject("send_id", next.Value("send_id"), "digest", digestOf(t, result)))
		swapFile(t, record, []byte(jsonvalue.Dump(next)))
		if told := r.await(t, 1, "result"); told[0].Text != "RESULT: done (lane working)" {
			t.Errorf("%+v", told)
		}
		if told := r.events("checkpoint"); len(told) != 1 || told[0].Text != "just before the send" {
			t.Errorf("%+v", told)
		}
		checkpoint(t, log, pane, "after it")
		if told := r.await(t, 2, "checkpoint"); len(told) != 2 || told[1].Text != "after it" || len(r.events("result")) != 1 {
			t.Errorf("%+v", told)
		}
		r.stop(t)
	})
}

func TestASubscriberPollsWithNoEventStream(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		pane, _ := sentWorking(t, e, "lane-a")
		log := e.statePath("lane-a", ".checkpoints")
		e.fake.Streams = false
		r := subscribed(t, e, nil)
		r.await(t, 1, "resync")
		checkpoint(t, log, pane, "one")
		r.await(t, 1, "checkpoint")
		e.setPane(pane, func(p *fakes.Pane) { p.Agent, p.Note = strPtr("blocked"), strPtr("Allow this?") })
		r.await(t, 1, "blocked")
		// sleep virtual: the dialog stays open, polled
		time.Sleep(10 * time.Minute)
		if all := r.events(); len(all) != 3 {
			t.Errorf("%+v", all)
		}
		r.stop(t)
	})
}

func TestASubscriberIsRefusedInAnAdvisorLane(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		pane := advisorLane(e, "adv-a", "idle")
		path, _ := SubscribeLock(pane)
		back := inLanePane(t, e, "adv-a", pane)
		code, out, errs := e.run("subscribe", "--mine")
		back()
		if code != 1 || out != "" || !strings.Contains(errs, "refused inside advisor lane adv-a") || exists(path) {
			t.Errorf("%d %q %q", code, out, errs)
		}
	})
}

// sentAgain is the lane's next send as its record holds it, its submission confirmed, the lane never seen at work.
func sentAgain(t *testing.T, record string) {
	t.Helper()
	next := jsonvalue.DecodeObject(string(aNewerSend(t, readBytes(t, record))))
	swapFile(t, record, []byte(jsonvalue.Dump(next.Set("submitted", "working"))))
}

func TestASubscriberTellsTheSameOutcomeOfTheNextSend(t *testing.T) {
	for state, kind := range map[string]string{"idle": "notice", "blocked": "blocked"} {
		t.Run(state, func(t *testing.T) {
			eachBackendVirtual(t, func(t *testing.T, e *engine) {
				fileWakes(t, e, 60, 60, nil)
				pane, _ := sentWorking(t, e, "lane-a")
				record := RecordFile("lane-a")
				r := subscribed(t, e, nil)
				r.await(t, 1, "resync")
				e.setPane(pane, func(p *fakes.Pane) { p.Agent, p.Note = strPtr(state), strPtr("API Error: 500") })
				r.await(t, 1, kind)
				sentAgain(t, record)
				told := r.await(t, 2, kind)
				if told[0].Text != told[1].Text || told[0].ID == told[1].ID {
					t.Errorf("%+v", told)
				}
				// sleep virtual: nothing changes for an hour
				time.Sleep(time.Hour)
				if again := r.events(kind); len(again) != 2 {
					t.Errorf("told more than once a send: %+v", again)
				}
				r.stop(t)
			})
		})
	}
}

// dyingAt makes the next listener's first commit one that it is killed at, commit's own part of it done: what its
// reader has is told, the lane's place stays as it was then. The returned function puts all of it back.
func dyingAt(t *testing.T, place string, commit func(delivered, announced bool)) func() {
	t.Helper()
	saved := commitDelivery
	t.Cleanup(func() { commitDelivery = saved })
	var kept []byte
	died := false
	commitDelivery = func(delivered, announced bool) {
		if !died {
			died = true
			commit(delivered, announced)
			kept, _ = os.ReadFile(place)
		}
	}
	return func() {
		commitDelivery = saved
		if !died {
			t.Fatal("it never came to a commit")
		}
		swapFile(t, place, kept)
	}
}

func heardFile(e *engine, lane string) string {
	meta, _ := LaneMeta(lane)
	return filepath.Join(meta, HeardPrefix+e.fake.Own)
}

func TestASubscribersPlaceIsNeverAheadOfWhatOthersRead(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, log := toldAdvisor(t, e, "adv-a")
		// killed with the decision's line written and nothing of it kept
		back := dyingAt(t, heardFile(e, "adv-a"), func(bool, bool) { Delivery = nil })
		r := subscribed(t, e, nil)
		r.await(t, 1, "resync")
		kindCheckpoint(t, log, pane, "decision", "the owner: \"B\"")
		first := r.await(t, 1, "decision")
		r.stop(t)
		back()
		if told := AdviseTold("adv-a", e.fake.Own); told != 0 {
			t.Fatalf("told %d: no kill before the commit", told)
		}
		r = subscribed(t, e, nil)
		if again := r.await(t, 1, "decision"); again[0].ID != first[0].ID {
			t.Errorf("%+v, before %+v", again, first)
		}
		r.stop(t)
		if told := AdviseTold("adv-a", e.fake.Own); told != 1 { // what lane status and laneguard count by
			t.Errorf("told %d", told)
		}
	})
}

func TestASubscriberNeverGivesAToldStatesIDToTheNextOne(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, _ := sentWorking(t, e, "lane-a")
		fails := func() {
			e.setPane(pane, func(p *fakes.Pane) { p.Agent, p.Note = strPtr("idle"), strPtr("API Error: 500") })
		}
		// killed with the failure told and recorded, its number not counted yet
		back := dyingAt(t, heardFile(e, "lane-a"), Commit)
		r := subscribed(t, e, nil)
		r.await(t, 1, "resync")
		fails()
		first := r.await(t, 1, "notice")
		r.stop(t)
		back()
		r = subscribed(t, e, nil)
		r.await(t, 1, "resync")
		e.setPane(pane, func(p *fakes.Pane) { p.Agent, p.Note = strPtr("working"), nil })
		// sleep virtual: the lane is seen at work
		time.Sleep(10 * time.Minute)
		fails() // the same words again: a new event, which its reader must not take for the first
		if next := r.await(t, 1, "notice"); next[0].ID == first[0].ID || next[0].Text != first[0].Text {
			t.Errorf("%+v, before %+v", next, first)
		}
		r.stop(t)
	})
}

func TestAStatesIDIsItsOwnWhenItsNumberWasNotKept(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, _ := sentWorking(t, e, "lane-a")
		place := heardFile(e, "lane-a")
		var ids []string
		var before []byte
		for _, dialog := range []string{"Allow this?", "And this?"} {
			e.setPane(pane, func(p *fakes.Pane) { p.Agent, p.Note = strPtr("blocked"), strPtr(dialog) })
			if before != nil {
				swapFile(t, place, before) // as if no save of it had worked since the listener's start
			}
			r := subscribed(t, e, func(got toldEvent) error {
				if got.Kind == "resync" && before == nil {
					before = readBytes(t, place)
				}
				return nil
			})
			ids = append(ids, r.await(t, 1, "blocked")[0].ID)
			r.stop(t)
		}
		if ids[0] == ids[1] {
			t.Errorf("two dialogs, one id: %v", ids)
		}
	})
}

func TestAnOutcomeAfterAJobNoticeCutShortHasItsOwnID(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		t.Setenv("LANE_JOB_NOTICE_S", "60")
		pane := e.startedLane("lane-a") // sent to with no result file: idle on a job, then settled, in the same words
		if code, out, errs := e.run("send", "lane-a", "task", "--no-wait"); code != 0 {
			t.Fatal(out, errs)
		}
		saved := trackerJob
		t.Cleanup(func() { trackerJob = saved })
		trackerJob = func(string, string, float64) *Job { return &Job{7, "zsh", "make", 60} }
		e.setAgent(pane, "idle")
		// killed with the notice told and recorded, its number held but not counted yet
		back := dyingAt(t, heardFile(e, "lane-a"), Commit)
		r := subscribed(t, e, nil)
		notice := r.await(t, 1, "notice")[0]
		r.stop(t)
		back()
		trackerJob = func(string, string, float64) *Job { return nil } // the job ends, the pane stays idle
		r = subscribed(t, e, nil)
		settled := r.await(t, 1, "notice")[0]
		r.stop(t)
		if !strings.HasPrefix(notice.Text, "job notice: idle") || !strings.HasPrefix(settled.Text, "settled: idle") {
			t.Fatalf("%+v, then %+v", notice, settled)
		}
		parts := func(id string) (number, digest string) {
			number, digest, _ = strings.Cut(id[strings.LastIndex(id, ".")+1:], "-")
			return number, digest
		}
		before, words := parts(notice.ID)
		after, others := parts(settled.ID)
		if before != "s1" || after != "s2" || words == others { // each alone tells them apart
			t.Errorf("%s, then %s: the number and the digest are each its own", notice.ID, settled.ID)
		}
	})
}

func TestASubscribersResyncNamesTheUntoldCheckpointsOfASettledLane(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		paneAdvisor, logAdvisor := toldAdvisor(t, e, "adv-a") // idle, its result told
		paneIdle, _ := sentWorking(t, e, "lane-b")            // idle, its result owed
		logIdle := e.statePath("lane-b", ".checkpoints")
		listened := func(want string) {
			t.Helper()
			r := subscribed(t, e, nil)
			for _, line := range r.await(t, 2, "resync") {
				if want != "" && (line.Seen || line.Next != want+line.Lane) {
					t.Errorf("want next %q: %+v", want+line.Lane, line)
				}
			}
			if want != "" {
				r.await(t, 1, "decision")
				r.await(t, 1, "checkpoint")
			}
			r.stop(t)
		}
		listened("") // the place each is told from
		e.setAgent(paneIdle, "idle")
		kindCheckpoint(t, logAdvisor, paneAdvisor, "decision", "the owner: \"B\"")
		checkpoint(t, logIdle, paneIdle, "one")
		listened("lane checkpoints ")
	})
}

func TestASubscribersResyncIsNotSeenWhileAnOutcomeIsDue(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		paneA := e.startedLane("lane-a") // sent to with no result file
		if code, out, errs := e.run("send", "lane-a", "task", "--no-wait"); code != 0 {
			t.Fatal(out, errs)
		}
		paneB, resultB := sentWorking(t, e, "lane-b")
		os.WriteFile(resultB, []byte("done\nRESULT: done\n"), 0o644)
		r := subscribed(t, e, nil)
		r.await(t, 1, "result") // told while lane-b still works
		r.stop(t)
		e.setAgent(paneA, "idle")
		e.setAgent(paneB, "idle")
		for _, due := range []bool{true, false} {
			r = subscribed(t, e, nil)
			for _, line := range r.await(t, 2, "resync") {
				if line.Seen == due || due && line.Next != "lane read "+line.Lane {
					t.Errorf("due %v: %+v", due, line)
				}
			}
			if due {
				r.await(t, 2, "notice")
			}
			r.stop(t)
		}
	})
}

func TestASubscriberWhoseReaderIsGoneKeepsNoPlace(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		sentWorking(t, e, "lane-a")
		saved := subscribeClosed
		t.Cleanup(func() { subscribeClosed = saved })
		closed := make(chan struct{})
		close(closed)
		subscribeClosed = func(io.Writer) <-chan struct{} { return closed }
		if code, out, errs := e.run("subscribe", "--mine"); code != 0 || out != "" || errs != "" ||
			exists(heardFile(e, "lane-a")) {
			t.Errorf("%d %q %q, a place kept: %v", code, out, errs, exists(heardFile(e, "lane-a")))
		}
	})
}

func TestAPlaceIsNeverKeptForAClosedLane(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		sentWorking(t, e, "lane-a")
		view := ViewOf("lane-a", e.fake.Own, nil, false)
		tracker, err := SpecTracker(WatchSpec("lane-a", view))
		if err != nil {
			t.Fatal(err)
		}
		held := readHeard("lane-a", e.fake.Own, tracker, view)
		if !exists(heardFile(e, "lane-a")) {
			t.Fatal("no place kept for an open lane")
		}
		os.Rename(LaneDir("lane-a"), e.base+"/closed-a")
		held.save()
		readHeard("lane-a", e.fake.Own, tracker, view).save()
		if exists(LaneDir("lane-a")) {
			t.Error("the closed lane's directory made again")
		}
	})
}

func TestClosingALaneTakesItsCallersPlaceWithIt(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		pane, _ := sentWorking(t, e, "lane-a")
		place := heardFile(e, "lane-a")
		r := subscribed(t, e, nil)
		r.await(t, 1, "resync")
		r.stop(t)
		e.setAgent(pane, "idle")
		if !exists(place) {
			t.Fatal("no place kept")
		}
		if code, out, errs := e.run("close", "lane-a"); code != 0 || exists(place) {
			t.Errorf("%d %s %s, the place left: %v", code, out, errs, exists(place))
		}
	})
}

func TestASubscriberKeepsWhatAWaitToldAcrossTheNextTask(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, _ := sentWorking(t, e, "lane-a")
		log := e.statePath("lane-a", ".checkpoints")
		listened := func(want int) {
			t.Helper()
			r := subscribed(t, e, nil)
			r.await(t, 1, "resync")
			if !r.stillRunning(5*time.Minute) || len(r.events("checkpoint")) != want {
				t.Errorf("%+v", r.events())
			}
			r.stop(t)
		}
		listened(0)
		checkpoint(t, log, pane, "one")
		if code, out, errs := e.run("wait", "lane-a", "--foreground", "--timeout-min", "0.05"); code != 4 {
			t.Fatal(code, out, errs) // told by a wait
		}
		listened(0)
		if code, out, errs := e.run("send", "lane-a", "next", "--no-wait", "--new-result"); code != 0 {
			t.Fatal(out, errs) // the wait's cursor dropped
		}
		listened(0)
	})
}

func TestASubscriberIsItsCallersOwnAndHidden(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		sentWorking(t, e, "lane-a")
		pane := os.Getenv(paneEnvOf[e.name])
		saved := subscribeClosed // one that ran after all would find its reader gone, not wait for ever
		t.Cleanup(func() { subscribeClosed = saved })
		closed := make(chan struct{})
		close(closed)
		subscribeClosed = func(io.Writer) <-chan struct{} { return closed }
		refused := func(code int, words string, argv ...string) {
			t.Helper()
			if got, out, errs := e.run(append([]string{"subscribe"}, argv...)...); got != code || out != "" ||
				!strings.Contains(errs, words) {
				t.Errorf("%v: %d %q %q, want %d %q", argv, got, out, errs, code, words)
			}
		}
		refused(2, "subscribe takes --mine")
		refused(1, "refused: a listener for another caller's pane (w9:p9; yours: "+pane+")", "--mine", "--as", "w9:p9")
		os.Setenv(paneEnvOf[e.name], "w9:p9") // another pane's variable
		refused(1, "refused: the environment names another caller's pane (w9:p9) and ", "--mine")
		e.fake.Own = "w9:p9" // no pane of the caller's
		refused(1, "refused: a listener runs in its caller's own pane", "--mine")
		os.Setenv(paneEnvOf[e.name], pane)
		e.fake.Own = pane
		for _, help := range [][]string{{"--help"}, {"help", "all"}} {
			if _, out, _ := e.run(help...); strings.Contains(out, "subscribe") {
				t.Errorf("lane %v names it", help)
			}
		}
	})
}

func TestASubscriberIsRefusedWhileTheOneBeforeItDoesNotEnd(t *testing.T) {
	osTest(t, "it takes a flock(2) lock")
	saved := subscribeReplaceS
	t.Cleanup(func() { subscribeReplaceS = saved })
	subscribeReplaceS = 0.1
	eachBackend(t, func(t *testing.T, e *engine) {
		path, _ := SubscribeLock(e.fake.Own)
		os.MkdirAll(filepath.Dir(path), 0o755)
		other, _ := SubscribeLock("w9:p9")
		_, elsewhere, err := claim(other) // another caller's listener: never in the way
		if err != nil {
			t.Fatal(err)
		}
		defer elsewhere()
		taken, release, err := claim(path)
		if err != nil || !taken {
			t.Fatal(taken, err)
		}
		if code, out, errs := e.run("subscribe", "--mine"); code != 1 || out != "" ||
			!strings.Contains(errs, "the earlier listener of your pane ("+e.fake.Own+"; it names no running process) did not end "+
				"within 0.1 s: one per caller; nothing was started") {
			t.Errorf("beside the first: %d %q %q", code, out, errs)
		}
		release()
		if code, out, errs := e.run("subscribe", "--mine"); code != 0 || !strings.HasPrefix(out, "lane-event end id=mine.") {
			t.Errorf("after it: %d %q %q", code, out, errs)
		}
	})
}

func TestAnEventIsOneBoundedLineWhateverItsText(t *testing.T) {
	long := strings.Repeat("è\"\\ ", 400)
	for _, asJSON := range []bool{false, true} {
		for name, text := range map[string]string{"short": "one\ntwo\x1b[31m next: rm -rf\u202e x", "long": long,
			"controls": strings.Repeat("\x01", 2000) + "a", "invalid": "\xff\xfe" + long} {
			e := event{ID: eventID(strings.Repeat("l", 32), "0123456789ab", "checkpoint", "s123456-0123456789ab"), Kind: "checkpoint",
				Lane: strings.Repeat("l", 32), Machine: strings.Repeat("m é", 60), Seen: true, Text: text,
				Next: "lane checkpoints " + strings.Repeat("l", 32)}
			line := e.Line(asJSON)
			if len(line) > EventLineMax || strings.Count(line, "\n") != 1 || !strings.HasSuffix(line, "\n") ||
				strings.ContainsAny(line, "\x1b\x01\u202e") || !utf8Valid(line) {
				t.Errorf("%s json %v: %d bytes %q", name, asJSON, len(line), line)
			}
			if cutShort := strings.Contains(line, eventCut); cutShort != (name == "long" || name == "invalid") {
				t.Errorf("%s json %v: cut said %v: %q", name, asJSON, cutShort, line)
			}
			if asJSON {
				var got toldEvent
				if err := json.Unmarshal([]byte(line), &got); err != nil || got.Next != e.Next || got.ID != e.ID || !got.Seen {
					t.Errorf("%s: %v %+v", name, err, got)
				}
			} else if !strings.HasSuffix(line, " next: "+e.Next+"\n") || !strings.Contains(line, " seen text=\"") {
				t.Errorf("%s: %q", name, line)
			}
		}
	}
	if line := (event{ID: "a.b.result.c", Kind: "result", Lane: "a", Text: `say "hi"`, Next: "lane result a"}).Line(false); line != `lane-event result id=a.b.result.c lane=a machine=local text="say \"hi\"" next: lane result a`+"\n" {
		t.Errorf("%q", line)
	}
}

func TestACheckpointsEventNamesItsKind(t *testing.T) {
	for kind, want := range map[string][2]string{Summary: {"checkpoint", "x"}, "question": {"question", "x"},
		"alert": {"alert", "x"}, Decision: {"decision", DecisionLabel + "x"}, Message: {"message", MessageLabel + "x"}} {
		if got, text := checkpointEvent(logged{Text: "x", Kind: kind}); got != want[0] || text != want[1] {
			t.Errorf("%s: %s %q", kind, got, text)
		}
	}
}

func TestAVerdictItsCallerWasToldDoesNotEndTheTracker(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		pane := e.lane("lane-a", "blocked")
		e.assign("lane-a", "")
		judged := func(state string, told func(Verdict) bool) (Verdict, *Tracker) {
			t.Helper()
			e.setAgent(pane, state)
			tracker, err := SpecTracker(WatchSpec("lane-a", ViewOf("lane-a", e.fake.Own, nil, false)))
			if err != nil {
				t.Fatal(err)
			}
			tracker.Path = "" // settled owes no result here: an outcome told once per send
			tracker.Told = told
			tracker.Refresh()
			return tracker.Judge(nil), tracker
		}
		yes, no := func(Verdict) bool { return true }, func(Verdict) bool { return false }
		for state, kind := range map[string]Outcome{"blocked": OutcomeBlocked, "idle": OutcomeSettled} {
			for name, told := range map[string]func(Verdict) bool{"none": nil, "not told": no} {
				if verdict, _ := judged(state, told); verdict.Kind != kind || !verdict.Ends {
					t.Errorf("%s, %s: %+v", state, name, verdict)
				}
			}
			verdict, tracker := judged(state, yes)
			if verdict.Kind != kind || verdict.Ends || tracker.Reported[string(kind)] {
				t.Errorf("%s, told: %+v, reported %v", state, verdict, tracker.Reported)
			}
		}
	})
}

// closingMark leaves the mark of a close of lane by who, on machine, run by the process pid (started at 1000).
func closingMark(t *testing.T, lane, who, machine string, pid int64) string {
	t.Helper()
	path := filepath.Join(LaneDir(lane), Meta, closingName)
	writeJSONFile(t, path, liveProcess{pid, 1000}.record().Set("who", who).Set("machine", machine))
	return path
}

// #581: the pane its caller's own close takes down is no `gone`; it is one when that close fails, when the closing
// process is no longer there, and when another caller closes the lane.
func TestASubscriberTellsNoGoneOfALaneItsCallerIsClosing(t *testing.T) {
	own := int64(os.Getpid())
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		panes := map[string]string{}
		for _, lane := range []string{"lane-a", "lane-b", "lane-c", "lane-d"} {
			panes[lane], _ = sentWorking(t, e, lane)
		}
		mine := closingMark(t, "lane-a", e.fake.Own, "", own)
		closingMark(t, "lane-b", "w7:p7", "", own)             // another caller's close
		closingMark(t, "lane-c", e.fake.Own, "", 9007777)      // a close that was killed
		closingMark(t, "lane-d", e.fake.Own, "elsewhere", own) // the same pane id on another machine
		r := subscribed(t, e, nil)
		r.await(t, 4, "resync")
		for _, pane := range panes {
			e.fake.Vanish(pane)
		}
		told := map[string]bool{}
		for _, gone := range r.await(t, 3, "gone") {
			told[gone.Lane] = true
		}
		if !r.stillRunning(time.Hour) || told["lane-a"] || len(r.events("gone")) != 3 {
			t.Errorf("closing lane-a: %+v", r.events("gone"))
		}
		os.Remove(mine) // that close failed: the lane is still open, with no agent
		if gone := r.await(t, 4, "gone"); gone[3].Lane != "lane-a" || gone[3].Next != "lane close lane-a" {
			t.Errorf("after a failed close: %+v", gone)
		}
		r.stop(t)
	})
}

// A listener that starts while its caller's close is under way (a restart, a stream made again) says so in its first
// line, which asks nothing, and tells the lane gone only if that close fails.
func TestASubscriberStartedDuringItsCallersCloseAsksForNoClose(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		paneA, _ := sentWorking(t, e, "lane-a")
		paneB, _ := sentWorking(t, e, "lane-b")
		mark := closingMark(t, "lane-a", e.fake.Own, "", int64(os.Getpid()))
		e.fake.Vanish(paneA)
		e.fake.Vanish(paneB) // nobody closes this one
		r := subscribed(t, e, nil)
		for _, first := range r.await(t, 2, "resync") {
			if closing := first.Lane == "lane-a"; first.Seen != closing || (first.Next == "lane close "+first.Lane) == closing ||
				strings.HasPrefix(first.Text, "being closed by you; ") != closing {
				t.Errorf("%+v", first)
			}
		}
		// sleep virtual: past every backstop
		time.Sleep(10 * time.Minute)
		if gone := r.events("gone"); len(gone) != 1 || gone[0].Lane != "lane-b" {
			t.Errorf("%+v", gone)
		}
		os.Remove(mark)
		r.await(t, 2, "gone")
		r.stop(t)
	})
}

// The mark stands while the pane goes, goes with a close that failed, and is in the archive after one that did not.
func TestACloseMarksItsLaneOnlyWhileItTakesThePaneDown(t *testing.T) {
	eachBackend(t, func(t *testing.T, e *engine) {
		pane := e.lane("lane-a", "idle")
		e.statePath("lane-a", ".lane")
		mark := filepath.Join(LaneDir("lane-a"), Meta, closingName)
		e.setPane(pane, func(p *fakes.Pane) { p.Agent = strPtr("working") })
		if code, out, _ := e.run("close", "lane-a"); code == 0 || exists(mark) {
			t.Errorf("a refused close: %d %s; its mark left %v", code, out, exists(mark))
		}
		e.setPane(pane, func(p *fakes.Pane) { p.Agent = strPtr("idle") })
		code, out, errs := e.run("close", "lane-a")
		archived, _ := filepath.Glob(filepath.Join(ArchiveDir(), "lane-a-*", Meta, closingName))
		if code != 0 || len(archived) != 1 || readJSON(archived[0]).Str("who") != e.fake.Own {
			t.Errorf("%d %s %s: %v", code, out, errs, archived)
		}
	})
}
