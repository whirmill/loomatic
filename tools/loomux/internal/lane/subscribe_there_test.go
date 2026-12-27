package lane

// #552: the far end of a listener's stream, on the Rex and Herdr fakes in process and on virtual time: this machine's
// record moves only once the caller acknowledged that the event's line is written there, and the caller's cursor and
// place go back to it only then; it follows the lanes the caller names, by the instance its pointers bind, and ends
// with its caller, or with nothing left.

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

const thereNonce = "0123456789abcdef0123456789abcdef"

// thereRun is a stream's far end run in process for the caller w9:p9 on the machine mac, and what it wrote.
type thereRun struct {
	in     *io.PipeWriter
	mu     sync.Mutex
	frames []*jsonvalue.Object
	silent bool // the caller neither acknowledges nor pings
	skips  bool // it answers that it did not write the line
	done   chan struct{}
	code   int
	err    error
}

// asNamed is lane as the caller names it: the instance it is now, with the cursor and place it kept (nil for none).
func asNamed(lane string, cursor, place *jsonvalue.Object) *jsonvalue.Object {
	item := jsonvalue.NewObject("expect", Expected(StartRecord(lane)), "cursor", jsonvalue.NewObject("who", "w9:p9"))
	if cursor != nil {
		item.Object("cursor").Set("cursor", cursor)
	}
	if place != nil {
		item.Set("place", place)
	}
	return item
}

// streamedHere runs the far end over lanes. It answers as a caller whose every line is written, unless told otherwise.
func streamedHere(t *testing.T, e *engine, lanes *jsonvalue.Object, silent bool) *thereRun {
	t.Helper()
	e.statePath("lane-a", ".lane") // the engine's settings
	LauncherBackend, Caller, Overlay, ForwardResult = e.name, "w9:p9", e.base+"/overlay", jsonvalue.NewObject()
	Forwarded = &Envelope{Argv: []string{SubscribeCommand}, Nonce: thereNonce, Caller: jsonvalue.NewObject("machine", "mac",
		"pane", "w9:p9"), Cursors: jsonvalue.NewObject(), Expect: jsonvalue.NewObject()}
	inRead, inWrite := io.Pipe()
	outRead, outWrite := io.Pipe()
	r := &thereRun{in: inWrite, silent: silent, done: make(chan struct{})}
	e.unblock(func() { inWrite.Close(); outRead.Close() })
	go r.read(outRead)
	e.running.Add(1)
	s := newStreamThere(inRead, outWrite, lanes)
	go func() {
		r.code, r.err = s.listen()
		outWrite.Close()
		e.running.Add(-1)
		close(r.done)
	}()
	t.Cleanup(func() { e.released(); <-r.done; inRead.Close() })
	return r
}

func (r *thereRun) read(out io.Reader) {
	reader := bufio.NewReader(out)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		frame := jsonvalue.DecodeObject(strings.TrimPrefix(line, StreamMark))
		if !strings.HasPrefix(line, StreamMark) || frame.Str("nonce") != thereNonce {
			panic("no frame: " + line)
		}
		r.mu.Lock()
		r.frames = append(r.frames, frame)
		silent, skips := r.silent, r.skips
		r.mu.Unlock()
		if number := frame.Value("event"); number != nil && !silent {
			go r.say(map[bool]string{false: "ack", true: "skip"}[skips], number)
		}
	}
}

func (r *thereRun) say(fields ...any) {
	io.WriteString(r.in, jsonLine(jsonvalue.NewObject(fields...))+"\n")
}

func (r *thereRun) set(silent, skips bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.silent, r.skips = silent, skips
}

// having are the frames with key so far, those of an event only of kind when given.
func (r *thereRun) having(key string, kind ...string) []*jsonvalue.Object {
	r.mu.Lock()
	defer r.mu.Unlock()
	var found []*jsonvalue.Object
	for _, frame := range r.frames {
		if frame.Has(key) && (len(kind) == 0 || frame.Str("kind") == kind[0]) {
			found = append(found, frame)
		}
	}
	return found
}

func (r *thereRun) await(t *testing.T, n int, key string, kind ...string) []*jsonvalue.Object {
	t.Helper()
	if !waitUntil(time.Minute, func() bool { return len(r.having(key, kind...)) >= n }) {
		t.Fatalf("%d frame(s) %s %v never came: %s", n, key, kind, r.shown())
	}
	return r.having(key, kind...)
}

func (r *thereRun) shown() string {
	var lines []string
	for _, frame := range r.having("nonce") {
		lines = append(lines, jsonLine(frame))
	}
	return strings.Join(lines, "\n")
}

func (r *thereRun) ends(t *testing.T, within time.Duration) {
	t.Helper()
	select {
	case <-r.done:
		if r.code != 0 || r.err != nil {
			t.Errorf("ended: %d %v", r.code, r.err)
		}
	case <-time.After(within):
		t.Fatalf("still running after %v", within)
	}
}

func TestAStreamCommitsAnEventOnlyOnceItsCallerWroteIt(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, result := sentWorking(t, e, "lane-a")
		log, record := e.statePath("lane-a", ".checkpoints"), RecordFile("lane-a")
		lanes := func() *jsonvalue.Object { return jsonvalue.NewObject("lane-a", asNamed("lane-a", nil, nil)) }
		os.WriteFile(result, []byte("done\nRESULT: done\n"), 0o644)
		r := streamedHere(t, e, lanes(), true)
		if up := r.await(t, 1, "serving"); !reflect.DeepEqual(up[0].Object("serving").Keys(), []string{"lane-a"}) ||
			up[0].Object("missing").Len() != 0 || !r.having("nonce")[0].Has("hello") {
			t.Error(r.shown())
		}
		first := r.await(t, 1, "event", "resync")[0]
		r.say("ack", first.Value("event"))
		told := r.await(t, 1, "event", "result")[0]
		if told.Str("next") != "lane result lane-a" || !strings.HasPrefix(told.Str("text"), "RESULT: done") {
			t.Errorf("%v", told)
		}
		// sleep virtual: the caller has not answered yet
		time.Sleep(10 * time.Second)
		if readJSON(record).Truthy("delivered") || len(r.having("rows")) != 0 {
			t.Error("committed before the caller wrote the line")
		}
		r.in.Close() // the connection drops: it ends, and commits nothing
		r.ends(t, 5*time.Second)
		if readJSON(record).Truthy("delivered") || len(r.having("rows")) != 0 {
			t.Error("committed with its caller gone")
		}
		r = streamedHere(t, e, lanes(), false)
		again := r.await(t, 1, "event", "result")[0]
		rows := r.await(t, 1, "rows")[0]
		if again.Str("id") != told.Str("id") || readJSON(record).Value("delivered") != digestOf(t, result) {
			t.Errorf("told again as %v; the record %v", again, readJSON(record))
		}
		row, _ := rows.Value("rows").([]any)[0].(*jsonvalue.Object)
		if row.Str("target") != "lane-a" || row.Str("who") != "w9:p9" || row.Object("fields").Str("line") != "RESULT: done" {
			t.Errorf("%v", rows)
		}
		if exists(heardPath("lane-a", "w9:p9")) || exists(cursorFile(e, "lane-a")) {
			t.Error("the caller's place or cursor was kept on this machine")
		}
		checkpoint(t, log, pane, "news")
		r.await(t, 1, "event", "checkpoint")
		places := r.await(t, 2, "place")
		cursor := movedCursor(nil, row)
		place := places[len(places)-1].Object("place")
		if !jsonvalue.Eq(rows.Value("expect"), Expected(StartRecord("lane-a"))) || !jsonvalue.Eq(told.Value("expect"),
			rows.Value("expect")) || place.Str("log") != "1" || places[0].Str("lane") != "lane-a" {
			t.Errorf("%v", places)
		}
		r.in.Close()
		r.ends(t, 5*time.Second)
		// the next stream starts where the caller stands: its cursor and place, sent back with the lane
		r = streamedHere(t, e, jsonvalue.NewObject("lane-a", asNamed("lane-a", cursor, place)), false)
		if seen := r.await(t, 1, "event", "resync")[0]; !seen.Truthy("seen") {
			t.Errorf("%v", seen)
		}
		// sleep virtual: nothing more to tell
		time.Sleep(20 * time.Second)
		if events := r.having("event"); len(events) != 1 {
			t.Errorf("told again after its commit: %v", events)
		}
	})
}

func TestAStreamMovesTheCursorItJudgesByWithEachDelivery(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		_, result := sentWorking(t, e, "lane-a")
		record := RecordFile("lane-a")
		r := streamedHere(t, e, jsonvalue.NewObject("lane-a", asNamed("lane-a", nil, nil)), false)
		r.await(t, 1, "event", "resync")
		os.WriteFile(result, []byte("done\nRESULT: done\n"), 0o644)
		r.await(t, 1, "event", "result")
		r.await(t, 1, "rows")
		// an addendum to the same assignment: its first result, told, is not news again
		addendum := readJSON(record).Set("sent", nowSeconds()+1)
		swapFile(t, record, []byte(jsonvalue.Dump(addendum)))
		stop := time.NewTicker(10 * time.Second)
		defer stop.Stop()
		for range 3 { // sleep virtual: the caller pings, the lane is judged by the new send
			<-stop.C
			r.say("ping", 1)
		}
		if told := r.having("event", "result"); len(told) != 1 {
			t.Errorf("told %d times", len(told))
		}
	})
}

func TestAStreamFollowsTheLanesItsCallerNames(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		_, resultA := sentWorking(t, e, "lane-a")
		paneB, _ := sentWorking(t, e, "lane-b")
		logB, dirB := e.statePath("lane-b", ".checkpoints"), LaneDir("lane-b")
		both := jsonvalue.NewObject("lane-a", asNamed("lane-a", nil, nil), "lane-b", asNamed("lane-b", nil, nil))
		other := jsonvalue.NewObject("expect", jsonvalue.NewObject("pane_id", "w0:p0", "generation", "another"))
		r := streamedHere(t, e, jsonvalue.NewObject("lane-a", both.Value("lane-a"), "lane-z", other), false)
		state := func(n int, serving, missing string) {
			t.Helper()
			up := r.await(t, n, "serving")[n-1]
			if got := strings.Join(up.Object("serving").Keys(), " "); got != serving ||
				strings.Join(up.Object("missing").Keys(), " ") != missing {
				t.Errorf("state %d: %v", n, up)
			}
		}
		state(1, "lane-a", "lane-z")
		r.await(t, 1, "event", "resync")
		saved := psCommand
		psCommand = func(int64) (string, bool) { return "lane forwarded --interface 2", true }
		defer func() { psCommand = saved }()
		meta, _ := LaneMeta("lane-a")
		if found := WaitMarkers(meta, StreamPrefix); len(found) != 1 || !WaitArmed("lane-a") || AnyWait("lane-a") == nil ||
			WaitArmed("lane-b") || CallerWait("lane-a", "w9:p9") == nil || CallerWait("lane-a", "w1:p1") != nil {
			t.Errorf("no armed wait on lane-a there: %v", found)
		}
		r.say("lanes", both)
		state(2, "lane-a lane-b", "")
		checkpoint(t, logB, paneB, "joined")
		if told := r.await(t, 1, "event", "checkpoint"); told[0].Str("lane") != "lane-b" {
			t.Errorf("%v", told)
		}
		r.set(false, true) // the caller let lane-a go: it writes none of its lines
		os.WriteFile(resultA, []byte("done\nRESULT: done\n"), 0o644)
		r.await(t, 1, "event", "result")
		r.say("lanes", jsonvalue.NewObject("lane-b", both.Value("lane-b")))
		state(3, "lane-b", "")
		if len(r.having("event", "result")) != 1 {
			t.Errorf("told again to a caller that let it go: %s", r.shown())
		}
		if readJSON(RecordFile("lane-a")).Truthy("delivered") || len(WaitMarkers(meta, StreamPrefix)) != 0 {
			t.Error("lane-a: committed though never written, or still marked")
		}
		// started again under its name: the same lanes, and the caller is told that it is the new one that is served
		start, _ := LaneMeta("lane-b")
		again := readJSON(start+"/lane.json").Set("generation", "gen-new")
		writeJSONFile(t, start+"/lane.json", again)
		state(4, "", "lane-b")
		r.ends(t, time.Minute) // nothing left
		r = streamedHere(t, e, jsonvalue.NewObject("lane-b", both.Value("lane-b"), "lane-a", both.Value("lane-a")), false)
		state(1, "lane-a", "lane-b")
		r.say("lanes", jsonvalue.NewObject("lane-b", asNamed("lane-b", nil, nil), "lane-a", both.Value("lane-a")))
		state(2, "lane-a lane-b", "")
		if up := r.having("serving")[1].Object("serving").Object("lane-b"); up.Str("generation") != "gen-new" {
			t.Errorf("served as %v", up)
		}
		os.Rename(LaneDir("lane-a"), e.base+"/closed-a")
		os.Rename(dirB, e.base+"/closed-b")
		if last := r.await(t, 3, "serving"); last[len(last)-1].Object("serving").Len() > 1 {
			t.Error(r.shown())
		}
		r.ends(t, time.Minute) // nothing left
		if left, _ := filepath.Glob(e.base + "/closed-b/.meta/" + StreamPrefix + "*"); len(r.having("event", "end")) != 0 {
			t.Errorf("an end line is the caller's own: %v (%v)", r.having("event", "end"), left)
		}
	})
}

func TestAStreamEndsWhenItsCallerIsSilent(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		sentWorking(t, e, "lane-a")
		meta, _ := LaneMeta("lane-a")
		r := streamedHere(t, e, jsonvalue.NewObject("lane-a", asNamed("lane-a", nil, nil)), false)
		r.await(t, 1, "event", "resync")
		ticker := time.NewTicker(seconds(StreamPingS))
		for range 20 { // sleep virtual: a caller that pings keeps it
			<-ticker.C
			r.say("ping", 1)
		}
		ticker.Stop()
		select {
		case <-r.done:
			t.Fatal("it ended with its caller there")
		default:
		}
		if pongs := r.await(t, 20, "pong"); len(pongs) != 20 || len(WaitMarkers(meta, StreamPrefix)) != 1 {
			t.Errorf("%d pongs", len(pongs))
		}
		at := time.Now()
		r.ends(t, 2*time.Minute)
		if took := time.Since(at); took < seconds(StreamSilenceS-StreamPingS) || took > seconds(StreamSilenceS+1) ||
			len(WaitMarkers(meta, StreamPrefix)) != 0 {
			t.Errorf("silent for %v; its markers %v", took, WaitMarkers(meta, StreamPrefix))
		}
	})
}

func TestAStreamSendsAQuotaMarkerBackOnce(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, _ := sentWorking(t, e, "lane-a")
		log := e.statePath("lane-a", ".checkpoints")
		os.MkdirAll(e.base+"/overlay/.quota", 0o755)
		r := streamedHere(t, e, jsonvalue.NewObject("lane-a", asNamed("lane-a", nil, nil)), false)
		r.await(t, 1, "event", "resync")
		writeJSONFile(t, e.base+"/overlay/.quota/claude.json", jsonvalue.NewObject("key", "claude")) // as QuotaOnFailure sets it
		checkpoint(t, log, pane, "one")
		first := r.await(t, 1, "rows")
		checkpoint(t, log, pane, "two")
		if rows := r.await(t, 2, "rows"); len(first[0].Value("quota").([]any)) != 1 || len(rows[1].Value("quota").([]any)) != 0 {
			t.Errorf("%v", rows)
		}
	})
}

func TestAStreamEndsOnAnOversizedLineAndSendsNoneItself(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, result := sentWorking(t, e, "lane-a")
		log := e.statePath("lane-a", ".checkpoints")
		r := streamedHere(t, e, jsonvalue.NewObject("lane-a", asNamed("lane-a", nil, nil)), false)
		r.await(t, 1, "event", "resync")
		checkpoint(t, log, pane, strings.Repeat("long ", StreamLineMax/2))
		os.WriteFile(result, []byte("done\nRESULT: done "+strings.Repeat("y", 2*StreamLineMax)+"\n"), 0o644)
		r.await(t, 1, "event", "result")
		r.await(t, 2, "rows")
		for _, frame := range r.having("nonce") {
			if size := len(jsonLine(frame)); size > StreamLineMax/4 {
				t.Errorf("a line of %d bytes: %.120s", size, jsonLine(frame))
			}
		}
		go func() { // no end of line ever comes; what is written once it read no more is let go at the test's end
			chunk := strings.Repeat("x", 1<<20)
			for range EnvelopeMax>>20 + 1 {
				if _, err := io.WriteString(r.in, chunk); err != nil {
					return
				}
			}
		}()
		r.ends(t, 5*time.Second)
	})
}

// #581: a close forwarded by the stream's own caller takes the pane down there: no `gone` goes to that caller.
func TestAStreamTellsNoGoneOfALaneItsCallerIsClosingFromItsMachine(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		paneA, _ := sentWorking(t, e, "lane-a")
		paneB, _ := sentWorking(t, e, "lane-b")
		closingMark(t, "lane-a", "w9:p9", "mac", int64(os.Getpid()))
		closingMark(t, "lane-b", "w9:p9", "", int64(os.Getpid())) // this machine's own w9:p9, not the caller's
		r := streamedHere(t, e, jsonvalue.NewObject("lane-a", asNamed("lane-a", nil, nil), "lane-b",
			asNamed("lane-b", nil, nil)), false)
		r.await(t, 2, "event", "resync")
		e.fake.Vanish(paneA)
		e.fake.Vanish(paneB)
		for range 20 { // past every backstop, the caller's pings keeping the stream
			// sleep virtual: under the caller's silence bound
			time.Sleep(20 * time.Second)
			r.say("ping", 1)
		}
		if gone := r.having("event", "gone"); len(gone) != 1 || gone[0].Str("lane") != "lane-b" {
			t.Errorf("%s", r.shown())
		}
		r.in.Close()
		r.ends(t, time.Minute)
	})
}
