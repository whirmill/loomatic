package lane

// #552: the listener's end of a stream to another machine, on the Rex and Herdr fakes in process and on virtual time: a
// line written, then acknowledged, then the cursor that comes back kept here; the stream started again with a bounded
// backoff when it drops, with nothing lost; lanes joining and leaving it without a new one; an armed wait only while it
// serves. The peer is farBox; its real end is in subscribe_there_test.go and the two together, over the ssh fakes, in
// subscribe_stream_test.go.

import (
	"bufio"
	"errors"
	"io"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// farBox answers as box2 to each stream a listener starts: unreachable while down.
type farBox struct {
	mu    sync.Mutex
	down  bool
	calls []*farCall
	dials []time.Time
	stuck bool // the next stream's peer reads nothing after the envelope
}

// farCall is one stream as its peer has it: the envelope it was sent and the caller's lines after it.
type farCall struct {
	machine  string
	envelope *jsonvalue.Object
	out      *io.PipeWriter
	in       *io.PipeReader
	pid      int64
	exit     chan struct{} // closed once its process is to end
	once     sync.Once
	mu       sync.Mutex
	lines    []*jsonvalue.Object
	ended    bool // its input ended
	deaf     bool // it answers no ping
	stuck    bool // it reads nothing after the envelope
}

func newFarBox(t *testing.T, e *engine) *farBox {
	t.Helper()
	b := &farBox{}
	dialStream = func(target Target, iface int) (*streamCall, error) { return b.dial(e, target) }
	e.unblock(func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		for _, call := range b.calls {
			call.drop()
		}
	})
	return b
}

func (b *farBox) dial(e *engine, target Target) (*streamCall, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.dials = append(b.dials, time.Now())
	if b.down {
		return nil, Fail("ssh: connect to host %s port 22: No route to host", target.SSHTarget)
	}
	inRead, inWrite := io.Pipe()
	outRead, outWrite := io.Pipe()
	call := &farCall{machine: target.Label, stuck: b.stuck, out: outWrite, in: inRead, pid: int64(9007000 + len(b.calls)), exit: make(chan struct{})}
	e.ps.setRow(call.pid, &processRow{1, 0, 0, 1000, "ssh box2"})
	b.stuck = false
	b.calls = append(b.calls, call)
	ready := make(chan struct{})
	go call.read(ready)
	var in io.WriteCloser = inWrite
	if call.stuck {
		in = &stuckInput{WriteCloser: inWrite, exit: call.exit}
	}
	return &streamCall{PID: call.pid, In: in, Out: outRead, Kill: call.drop, Wait: func() (int, string) {
		<-call.exit
		e.ps.setRow(call.pid, nil)
		return 255, "Connection to box2 closed by remote host."
	}}, nil
}

// stuckInput is the input of a peer that reads no more after the envelope: every later write waits for its process's end
// (on a channel, so that the virtual clock goes on).
type stuckInput struct {
	io.WriteCloser
	exit   chan struct{}
	writes atomic.Int32
}

func (in *stuckInput) Write(data []byte) (int, error) {
	if in.writes.Add(1) == 1 {
		return in.WriteCloser.Write(data)
	}
	<-in.exit
	return 0, io.ErrClosedPipe
}

// read takes the envelope and the lines after it, answering pings.
func (c *farCall) read(ready chan struct{}) {
	reader := bufio.NewReader(c.in)
	for {
		line, err := reader.ReadString('\n')
		c.mu.Lock()
		if err != nil {
			c.ended = true
			c.mu.Unlock()
			c.drop() // its input ended: it ends, as the real one does
			return
		}
		message := jsonvalue.DecodeObject(line)
		answers := !c.deaf && message.Has("ping")
		if c.envelope == nil {
			c.envelope = message
		} else if !message.Has("ping") {
			c.lines = append(c.lines, message)
		}
		c.mu.Unlock()
		if answers {
			go c.say("pong", true)
		}
		if c.stuck {
			<-c.exit
			return
		}
	}
}

// drop is the connection's end.
func (c *farCall) drop() {
	c.once.Do(func() {
		c.out.Close()
		c.in.CloseWithError(errors.New("closed"))
		close(c.exit)
	})
}

// say writes one frame to the listener.
func (c *farCall) say(fields ...any) {
	c.mu.Lock()
	nonce := c.envelope.Value("nonce")
	c.mu.Unlock()
	io.WriteString(c.out, StreamMark+jsonLine(jsonvalue.NewObject(fields...).Set("nonce", nonce))+"\n")
}

// told are the caller's lines after the envelope, but its pings.
func (c *farCall) told() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var lines []string
	for _, line := range c.lines {
		lines = append(lines, jsonLine(line))
	}
	return lines
}

func (c *farCall) over() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.ended }

// lanes are the lanes the envelope carries.
func (c *farCall) lanes() *jsonvalue.Object { return c.envelope.Object("payload").Object("lanes") }

func (b *farBox) setDown(down bool) { b.mu.Lock(); defer b.mu.Unlock(); b.down = down }

func (b *farBox) dialed() []time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]time.Time{}, b.dials...)
}

// call is the n-th stream (from 0), once its envelope came.
func (b *farBox) call(t *testing.T, n int) *farCall {
	t.Helper()
	var found *farCall
	if !waitUntil(10*time.Minute, func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		if len(b.calls) > n {
			found = b.calls[n]
			found.mu.Lock()
			defer found.mu.Unlock()
			return found.envelope != nil
		}
		return false
	}) {
		t.Fatalf("stream %d never started", n)
	}
	return found
}

// serve says the stream serves lanes.
func (c *farCall) serve(lanes ...string) {
	c.say("hello", true)
	c.serving(lanes, nil)
}

// serving says which lanes the stream serves and which its machine does not record.
func (c *farCall) serving(lanes, missing []string) {
	named := func(lanes []string) *jsonvalue.Object {
		found := jsonvalue.NewObject()
		for _, lane := range lanes {
			found.Set(lane, c.expect(lane))
		}
		return found
	}
	c.say("serving", named(lanes), "missing", named(missing))
}

// expect is the instance the caller named lane by last.
func (c *farCall) expect(lane string) any {
	c.mu.Lock()
	defer c.mu.Unlock()
	named := c.lanes()
	for _, line := range c.lines {
		if lanes := line.Object("lanes"); lanes != nil {
			named = lanes
		}
	}
	return named.Object(lane).Value("expect")
}

// result says lane's result, as event number n.
func (c *farCall) result(n int, lane string) {
	c.say("event", n, "id", lane+".gen.result.abc", "kind", "result", "lane", lane, "expect", c.expect(lane), "seen", false, "text",
		"RESULT: done (lane idle)", "next", "lane result "+lane)
}

// commit sends back what the peer sends once that result was acknowledged.
func (c *farCall) commit(lane, who string) {
	c.say("lane", lane, "expect", c.expect(lane), "rows", []any{jsonvalue.NewObject("target", lane, "who", who, "send_id", "s1", "sent", 10.0, "kind", "result",
		"fields", jsonvalue.NewObject("sha256", strings.Repeat("a", 64), "line", "RESULT: done"))}, "quota", []any{})
	c.say("lane", lane, "expect", c.expect(lane), "place", jsonvalue.NewObject("generation", "gen", "log", 2, "standing", "", "states", 1,
		"telling", ""))
}

// acked is whether the caller acknowledged event n.
func (c *farCall) acked(n string) bool { return contains(c.told(), `{"ack":`+n+`}`) }

// away stands far-b's and any other named lane's pointers, and returns the caller's cursor and place files of far-b.
func away(t *testing.T, e *engine, lanes ...string) (string, string) {
	t.Helper()
	for _, lane := range lanes {
		farLane(t, e, lane)
	}
	return cursorFile(e, "far-b"), heardPath("far-b", e.fake.Own)
}

func TestAFarEventIsWrittenThenAcknowledgedThenItsCursorKept(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		sentWorking(t, e, "lane-a")
		cursor, place := away(t, e, "far-b", "far-c")
		box := newFarBox(t, e)
		early := make(chan bool, 1)
		r := subscribed(t, e, func(got toldEvent) error {
			if got.Kind == "result" {
				time.Sleep(time.Second) // sleep virtual: its reader is slow
				early <- box.call(t, 0).acked("1") || exists(cursor)
			}
			return nil
		})
		first := box.call(t, 0)
		if argv := jsonLine(first.envelope.Value("argv")); argv != `["subscribe","--mine","--as","`+e.fake.Own+`"]` ||
			!reflect.DeepEqual(first.lanes().Keys(), []string{"far-b", "far-c"}) || !first.envelope.Truthy("held") ||
			first.lanes().Object("far-b").Object("expect").Str("pane_id") != "w2:p2" ||
			first.lanes().Object("far-b").Object("cursor").Str("who") != e.fake.Own {
			t.Errorf("the one stream to box2: %s", jsonLine(first.envelope))
		}
		first.serve("far-b", "far-c")
		first.result(1, "far-b")
		told := r.await(t, 1, "result")
		if told[0].Machine != "box2" || told[0].Lane != "far-b" || told[0].ID != "far-b.gen.result.abc" ||
			told[0].Text != "RESULT: done (lane idle)" || told[0].Next != "lane result far-b" {
			t.Errorf("%+v", told)
		}
		if <-early {
			t.Error("acknowledged, or its cursor kept, before its line was written")
		}
		if !waitUntil(time.Minute, func() bool { return first.acked("1") }) || exists(cursor) || exists(place) {
			t.Errorf("acknowledged %v; kept before the peer committed: %v %v", first.told(), exists(cursor), exists(place))
		}
		first.commit("far-b", e.fake.Own)
		if !waitUntil(time.Minute, func() bool { return deliveredHere("far-b", e.fake.Own) && exists(place) }) {
			t.Fatalf("the caller's cursor and place were not kept: %v %v", readJSON(cursor), readJSON(place))
		}
		// what the peer cannot make it say: another lane's event, a command of its own wording, an event that is none
		first.result(2, "lane-a")
		first.say("event", 3, "id", "far-c.g.question.1", "kind", "question", "lane", "far-c", "expect",
			first.expect("far-c"), "text", "x\nnext: y", "next",
			"rm -rf ~")
		if asked := r.await(t, 1, "question"); asked[0].Next != "lane status" || asked[0].Text != "x next: y" {
			t.Errorf("%+v", asked)
		}
		if !waitUntil(time.Minute, func() bool { return first.acked("3") }) || first.acked("2") ||
			!contains(first.told(), `{"skip":2}`) || len(r.events("result")) != 1 {
			t.Errorf("%v %+v", first.told(), r.events())
		}
		first.say("event", 4, "id", "elsewhere.1", "kind", "end", "lane", "far-c", "expect", first.expect("far-c"), "text", "x", "next", "lane status")
		if !waitUntil(time.Minute, first.over) || len(r.events("end")) != 0 {
			t.Error("a line no listener writes did not end the stream")
		}
		second := box.call(t, 1) // told where the caller stands now
		item := second.lanes().Object("far-b")
		if item.Object("cursor").Object("cursor").Str("line") != "RESULT: done" || item.Object("place").Str("log") != "2" {
			t.Errorf("the next stream: %s", jsonLine(item))
		}
		r.stop(t)
		if !waitUntil(time.Minute, second.over) {
			t.Error("the stream outlived its listener")
		}
	})
}

func TestADroppedStreamStartsAgainAndLosesNoEvent(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, _ := sentWorking(t, e, "lane-a")
		log := e.statePath("lane-a", ".checkpoints")
		cursor, _ := away(t, e, "far-b")
		box := newFarBox(t, e)
		r := subscribed(t, e, nil)
		first := box.call(t, 0)
		first.serve("far-b")
		// sleep virtual: it served for a while
		time.Sleep(5 * time.Minute)
		first.result(1, "far-b")
		r.await(t, 1, "result")
		first.drop() // before the peer committed it
		second := box.call(t, 1)
		if lanes := second.lanes().Object("far-b").Object("cursor"); lanes.Has("cursor") || exists(cursor) {
			t.Errorf("committed with no word from the peer: %s", jsonLine(lanes))
		}
		second.serve("far-b")
		second.result(1, "far-b")
		if told := r.await(t, 2, "result"); told[0] != told[1] {
			t.Errorf("told again as another event: %+v", told)
		}
		second.commit("far-b", e.fake.Own)
		if !waitUntil(time.Minute, func() bool { return deliveredHere("far-b", e.fake.Own) }) {
			t.Error("not kept")
		}
		if len(r.events("notice")) != 0 {
			t.Errorf("a drop that was made good is no news: %+v", r.events("notice"))
		}
		// box2 unreachable for an hour: said once, tried again ever less often, the lane here followed meanwhile
		// sleep virtual: it served for a while
		time.Sleep(5 * time.Minute)
		box.setDown(true)
		before := len(box.dialed())
		second.drop()
		away := r.await(t, 1, "notice")
		checkpoint(t, log, pane, "still here")
		r.await(t, 1, "checkpoint")
		// sleep virtual: an hour with no box2
		time.Sleep(time.Hour)
		dials := box.dialed()[before:]
		var gaps []float64
		for index := 1; index < len(dials); index++ {
			gaps = append(gaps, dials[index].Sub(dials[index-1]).Round(time.Second).Seconds())
		}
		if len(gaps) < 40 || !reflect.DeepEqual(gaps[:7], []float64{2, 4, 8, 16, 32, 60, 60}) || gaps[len(gaps)-1] != 60 {
			t.Errorf("retried after %v", gaps)
		}
		if len(r.events("notice")) != 1 || away[0].Machine != "box2" || !strings.HasPrefix(away[0].Text,
			"box2 cannot be followed: ssh: connect to host box2 port 22: No route to host. Its lanes (far-b) are not") {
			t.Errorf("%+v", r.events("notice"))
		}
		box.setDown(false)
		third := box.call(t, 2)
		third.serve("far-b")
		third.say("event", 1, "id", "far-b.gen.resync.m", "kind", "resync", "lane", "far-b", "expect", third.expect("far-b"), "seen", true, "text", "idle",
			"next", "lane status")
		if back := r.await(t, 2, "resync"); back[1].Lane != "far-b" || !back[1].Seen {
			t.Errorf("%+v", back)
		}
		// sleep virtual: the outage is over; the next one is news again
		time.Sleep(5 * time.Minute)
		box.setDown(true)
		third.drop()
		if again := r.await(t, 2, "notice"); again[0].ID == again[1].ID {
			t.Errorf("%+v", again)
		}
		r.stop(t)
	})
}

// A listener that starts with none of the caller's lanes here says at once that it runs, once, whatever the other
// machine does: from then on it covers a lane started here (#553 review). One that has a lane here says that lane's
// resync instead.
func TestAListenerWithNoLaneHereSaysItIsReady(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		sentWorking(t, e, "lane-a")
		aside := e.base + "/aside-a"
		dir := LaneDir("lane-a")
		os.Rename(dir, aside)
		away(t, e, "far-b")
		box := newFarBox(t, e)
		box.setDown(true)
		covered := make(chan bool, 8)
		r := subscribed(t, e, func(got toldEvent) error {
			if got.Kind == "ready" {
				os.Rename(aside, dir)
				covered <- MineCoverage("lane-a", e.fake.Own) != nil
			}
			return nil
		})
		r.await(t, 1, "notice")
		if !r.stillRunning(time.Minute) {
			t.Fatalf("it ended: %d %s", r.code, r.errs)
		}
		all := r.events()
		if all[0].Kind != "ready" || !all[0].Seen || all[0].Lane != "" || len(r.events("ready")) != 1 {
			t.Fatalf("%+v", all)
		}
		if !<-covered {
			t.Error("ready, and a lane started here is not covered")
		}
		r.stop(t)
		again := subscribed(t, e, nil)
		again.await(t, 1, "resync")
		if told := again.events("ready"); len(told) != 0 {
			t.Errorf("with a lane here: %+v", told)
		}
		again.stop(t)
	})
}

// A far stream that ends at once is told after the listener's first line, its ready or the resync of a lane here (#625):
// its end is handed over before the listener first looks at what its streams handed it.
func TestAFarStreamThatEndsAtOnceIsToldAfterTheFirstLine(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		away(t, e, "far-b")
		box := newFarBox(t, e)
		box.setDown(true)
		before := farDialed
		farDialed = func() { time.Sleep(time.Millisecond) } // sleep virtual: the stream ends meanwhile
		t.Cleanup(func() { farDialed = before })
		r := subscribed(t, e, nil)
		r.await(t, 1, "notice")
		if all := r.events(); len(all) < 2 || all[0].Kind != "ready" || all[1].Kind != "notice" ||
			all[1].Machine != "box2" {
			t.Errorf("no lane here: %+v", all)
		}
		r.stop(t)
		sentWorking(t, e, "lane-a")
		again := subscribed(t, e, nil)
		again.await(t, 1, "notice")
		if all := again.events(); len(all) < 2 || all[0].Kind != "resync" || all[0].Lane != "lane-a" ||
			all[1].Kind != "notice" || all[1].Machine != "box2" {
			t.Errorf("with a lane here: %+v", all)
		}
		again.stop(t)
	})
}

func TestAFarEventNotWrittenIsNeverAcknowledged(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		cursor, _ := away(t, e, "far-b")
		box := newFarBox(t, e)
		r := subscribed(t, e, func(got toldEvent) error {
			if got.Kind == "ready" { // written before the disk was full
				return nil
			}
			return errors.New("disk full")
		})
		first := box.call(t, 0)
		first.serve("far-b")
		first.result(1, "far-b")
		r.wait(t, time.Minute)
		if r.code != 1 || first.acked("1") || !first.over() || exists(cursor) {
			t.Errorf("%d %s; %v", r.code, r.errs, first.told())
		}
	})
}

func TestAStreamThatStopsAnsweringIsStartedAgain(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		away(t, e, "far-b")
		box := newFarBox(t, e)
		r := subscribed(t, e, nil)
		first := box.call(t, 0)
		first.serve("far-b")
		// sleep virtual: its pings are answered
		time.Sleep(10 * time.Minute)
		if len(box.dialed()) != 1 {
			t.Fatal("a live stream was started again")
		}
		at := time.Now()
		first.mu.Lock()
		first.deaf = true // the connection died with no end of input
		first.mu.Unlock()
		box.call(t, 1)
		if took := time.Since(at); took > seconds(StreamSilenceS+2*StreamPingS) || MineCoverage("far-b", e.fake.Own) != nil {
			t.Errorf("after %v; still armed %v", took, MineCoverage("far-b", e.fake.Own))
		}
		r.stop(t)
	})
}

func TestFarLanesJoinAndLeaveTheirMachinesStream(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		sentWorking(t, e, "lane-a")
		away(t, e, "far-b", "far-c")
		pointer := func(lane string) string { return LaneDir(lane) }
		aside := e.base + "/aside-c"
		if err := os.Rename(pointer("far-c"), aside); err != nil {
			t.Fatal(err)
		}
		box := newFarBox(t, e)
		r := subscribed(t, e, nil)
		first := box.call(t, 0)
		first.serve("far-b")
		named := func(lanes ...string) func() bool {
			return func() bool {
				told := first.told()
				if len(told) == 0 {
					return false
				}
				return reflect.DeepEqual(jsonvalue.DecodeObject(told[len(told)-1]).Object("lanes").Keys(), lanes)
			}
		}
		os.Rename(aside, pointer("far-c")) // started while it runs
		if !waitUntil(time.Minute, named("far-b", "far-c")) {
			t.Fatalf("far-c never joined: %v", first.told())
		}
		first.serve("far-b", "far-c")
		os.Rename(pointer("far-b"), e.base+"/closed-b")
		if !waitUntil(time.Minute, named("far-c")) {
			t.Fatalf("far-b never left: %v", first.told())
		}
		// started again under the same name between two looks: another lane
		record := readJSON(PointerPath("far-c")).Set("pane_id", "w3:p3")
		writeJSON(PointerPath("far-c"), record)
		if !waitUntil(time.Minute, func() bool { return strings.Contains(strings.Join(first.told(), "\n"), `"w3:p3"`) }) {
			t.Errorf("the lane of its name now was never named: %v", first.told())
		}
		first.say("serving", jsonvalue.NewObject("far-c", jsonvalue.NewObject("pane_id", "w2:p2")), "missing",
			jsonvalue.NewObject()) // said before it read of the new one
		// sleep virtual: the listener takes it
		time.Sleep(time.Second)
		if armed := func() bool { return MineCoverage("far-c", e.fake.Own) != nil }; armed() {
			t.Error("armed for the lane of its name now, which the stream does not serve yet")
		} else if first.serve("far-c"); !waitUntil(time.Minute, armed) {
			t.Error("the lane of its name now is served, yet not armed")
		}
		// what the stream still says of the lane that had the name is not the new one's
		old := jsonvalue.NewObject("pane_id", "w2:p2")
		first.say("lane", "far-c", "expect", old, "rows", []any{jsonvalue.NewObject("target", "far-c", "who", e.fake.Own, "send_id",
			"s1", "sent", 10.0, "kind", "result", "fields", jsonvalue.NewObject("sha256", "aa", "line", "RESULT: done"))})
		first.say("event", 9, "id", "far-c.g.alert.1", "kind", "alert", "lane", "far-c", "expect", old, "text", "late")
		if !waitUntil(time.Minute, func() bool { return contains(first.told(), `{"skip":9}`) }) || len(r.events("alert")) != 0 ||
			deliveredHere("far-c", e.fake.Own) {
			t.Errorf("the closed lane's result or event taken for the new one's: %v %+v", first.told(), r.events("alert"))
		}
		if len(box.dialed()) != 1 || first.over() {
			t.Error("the stream was started again")
		}
		os.Rename(pointer("far-c"), e.base+"/closed-c")
		if !waitUntil(time.Minute, first.over) {
			t.Error("the stream of a machine with no lane left still runs")
		}
		if !r.stillRunning(time.Minute) || len(box.dialed()) != 1 || len(r.events("notice")) != 0 {
			t.Errorf("%d %s; %d streams; %+v", r.code, r.errs, len(box.dialed()), r.events())
		}
		r.stop(t)
	})
}

func TestALaneItsMachineNoLongerRecordsIsSaidOnce(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		away(t, e, "far-b", "far-c")
		box := newFarBox(t, e)
		r := subscribed(t, e, nil)
		first := box.call(t, 0)
		first.serve("far-b", "far-c")
		first.serving(nil, []string{"far-b", "far-c"})
		// sleep virtual: far-c is being closed from here, its pointer goes a moment later
		time.Sleep(2 * time.Second)
		os.Rename(LaneDir("far-c"), e.base+"/closed-c")
		first.drop() // nothing left there: it ends
		gone := r.await(t, 1, "notice")
		if !r.stillRunning(time.Hour) || len(r.events()) != 2 || r.events()[0].Kind != "ready" || gone[0].Lane != "far-b" || gone[0].Machine != "box2" ||
			gone[0].Next != "lane close far-b" || len(box.dialed()) != 1 {
			t.Errorf("%d streams, %+v", len(box.dialed()), r.events())
		}
		r.stop(t)
	})
}

func TestAnOlderMachineThatStreamsNoEventsIsSaidOnce(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		away(t, e, "far-b")
		box := newFarBox(t, e)
		r := subscribed(t, e, nil)
		for n := range 3 {
			call := box.call(t, n)
			io.WriteString(call.out, Trailer+`{"interface":4,"error":"envelope","message":"invalid envelope: \"subscribe\" is not a forwarded command; nothing was done here"}`+"\n")
			call.drop()
		}
		box.call(t, 3)
		if told := r.events("notice"); len(told) != 1 || told[0].Next != "lane watch --mine" ||
			!strings.Contains(told[0].Text, "its lane streams no events to this one (sync the mux component") {
			t.Errorf("%+v", told)
		}
		r.stop(t)
	})
}

// The armed rule for a lane on another machine, one for every check: the listener alive and its stream serving the
// lane. The marker is the listener's own (the run before left it as it served).
func TestAFarLaneIsArmedOnlyWhileItsStreamServesIt(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		away(t, e, "far-b", "far-c")
		own := e.fake.Own
		marker, _ := StreamMarker(own, "box2")
		box := newFarBox(t, e)
		r := subscribed(t, e, nil)
		armed := func(lane string) bool {
			t.Helper()
			got := []bool{WaitArmed(lane), AnyWait(lane) != nil, CallerWait(lane, own) != nil, MineCoverage(lane, own) != nil,
				listenerOn(lane, "w7:p7") != nil}
			if want := []bool{got[0], got[0], got[0], got[0], false}; !reflect.DeepEqual(got, want) {
				t.Errorf("%s: WaitArmed, AnyWait, CallerWait, MineCoverage, another's: %v", lane, got)
			}
			return got[0]
		}
		first := box.call(t, 0)
		if armed("far-b") {
			t.Error("armed before the stream served it")
		}
		first.serve("far-b")
		covered := func(lane string) bool { return MineCoverage(lane, own) != nil } // one check: it changes meanwhile
		if !waitUntil(time.Minute, func() bool { return covered("far-b") }) || !armed("far-b") || armed("far-c") {
			t.Errorf("served: far-b %v; not served: far-c %v", armed("far-b"), armed("far-c"))
		}
		if lines := (&statusListeners{order: []string{own}, found: map[string]*listenerMark{own: LiveListener(own)}}).lines(); len(lines) != 1 ||
			!strings.HasSuffix(lines[0], "; it follows that pane's lanes on this machine and, on other machines, far-b") {
			t.Errorf("lane status: %v", lines)
		}
		content := readBytes(t, marker)
		reused := processRow{1, 0, 0, 1000 + startToleranceS + 1, "ssh elsewhere"}
		e.ps.setRow(first.pid, &reused)
		if armed("far-b") {
			t.Error("armed by another process with the stream's pid")
		}
		e.ps.setRow(first.pid, &processRow{1, 0, 0, 1000, "ssh box2"})
		pointer := readBytes(t, PointerPath("far-b"))
		writeJSON(PointerPath("far-b"), jsonvalue.DecodeObject(string(pointer)).Set("pane_id", "w9:p9"))
		if armed("far-b") {
			t.Error("armed for another lane of its name")
		}
		shared.WritePrivate(PointerPath("far-b"), pointer, false)
		box.setDown(true)
		first.drop()
		if !waitUntil(time.Minute, func() bool { return !exists(marker) }) || armed("far-b") {
			t.Error("armed with its stream down")
		}
		box.setDown(false)
		box.call(t, 1).serve("far-b", "far-c")
		if !waitUntil(time.Minute, func() bool { return covered("far-c") }) || !armed("far-b") || !armed("far-c") {
			t.Error("not armed again")
		}
		r.stop(t)
		if exists(marker) {
			t.Error("its marker outlived the listener")
		}
		// a marker a killed listener left: another listener's stream, and no listener's at all
		os.WriteFile(marker, content, 0o600)
		e.ps.setRow(9007000, &processRow{1, 0, 0, 1000, "ssh box2"})
		if armed("far-b") {
			t.Error("armed with no listener")
		}
		marked(t, e)
		if armed("far-b") {
			t.Error("armed by an earlier listener's stream")
		}
	})
}

// The Stop guard, laneguard and the sends' coverage line judge a far lane by that same rule, from files and pids only.
func TestTheStopGuardCountsAStreamThatServes(t *testing.T) {
	eachStopScene(t, func(t *testing.T, s *stopScene) {
		farLane(t, s.engine, "far-b")
		own := s.fake.Own
		listener := marked(t, s.engine)
		path, _ := StreamMarker(own, "box2")
		writeJSONFile(t, path, jsonvalue.NewObject("pid", 9005009, "started", 1100, "machine", "box2", "listener",
			testMark.listener.record(), "lanes", jsonvalue.NewObject("far-b", identityOf(Pointer("far-b")))))
		for _, serves := range []bool{true, false, true} {
			s.ps.setRow(9005009, map[bool]*processRow{true: {9005001, 0, 0, 1100, "ssh box2"}}[serves])
			s.fresh()
			reason, guarded := s.stop(stopNow), (&Guard{s.fake}).unwaitedLanes(own)
			if (reason == "") != serves || (len(guarded) == 0) != serves || !serves && !strings.Contains(reason, "far-b (on box2)") {
				t.Errorf("serves %v: %q, laneguard %v", serves, reason, guarded)
			}
			line := remoteCoverage("far-b", own, s.base+"/none", "sent. No wait is armed: arm one")
			if strings.Contains(line, "Your listener (pid 9005001) carries on.") != serves {
				t.Errorf("serves %v: %q", serves, line)
			}
		}
		os.Remove(listener)
		s.fresh()
		if s.stop(stopNow) == "" {
			t.Error("covered by a stream with no listener")
		}
	})
}

func TestADroppedPointerTakesTheListenersPlaceWithIt(t *testing.T) {
	keptState(t)
	target := Target{Label: "box2", Backend: "herdr", SSHTarget: "me@box"}
	if err := WritePointer("far-b", target, jsonvalue.NewObject("pane_id", "w2:p2"), "w1:p1"); err != nil {
		t.Fatal(err)
	}
	writeJSON(heardPath("far-b", "w1:p1"), jsonvalue.NewObject("generation", "g", "log", 3))
	if !DropPointer("far-b", nil) || exists(LaneDir("far-b")) {
		t.Error("a new lane of its name would find the old one's place")
	}
}

// farOn stands lane's pointer to machine.
func farOn(t *testing.T, e *engine, lane, machine string) {
	t.Helper()
	pointer := farLane(t, e, lane)
	writeJSONFile(t, pointer, readJSON(pointer).Set("machine", machine))
}

func TestAPeerThatReadsNoMoreHoldsUpNoOtherLane(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		pane, _ := sentWorking(t, e, "lane-a")
		log := e.statePath("lane-a", ".checkpoints")
		farOn(t, e, "far-b", "box2")
		box := newFarBox(t, e)
		box.stuck = true
		r := subscribed(t, e, nil)
		stuck := box.call(t, 0)
		farThere := PointerPath("far-c") // on another machine, joined once the first one hangs
		stuck.serve("far-b")
		stuck.result(1, "far-b") // its acknowledgement is never read
		r.await(t, 1, "result")
		flooding := make(chan struct{})
		go func() { // yet it goes on writing: it is never silent
			defer close(flooding)
			for !stuck.exited() {
				stuck.say("pong", true)
				stuck.say("serving", jsonvalue.NewObject("far-b", stuck.expect("far-b")), "missing", jsonvalue.NewObject())
				time.Sleep(5 * time.Second) // sleep virtual: a peer that keeps writing
			}
		}()
		os.MkdirAll(LaneDir("far-c")+"/.meta", 0o755)
		writeJSONFile(t, farThere, readJSON(PointerPath("far-b")).Set("machine", "box3"))
		at := time.Now()
		other := box.call(t, 1)
		if other.machine != "box3" {
			t.Fatalf("the second stream is to %s", other.machine)
		}
		other.serve("far-c")
		other.say("event", 1, "id", "far-c.g.question.1", "kind", "question", "lane", "far-c", "expect", other.expect("far-c"),
			"text", "there?", "next", "lane checkpoints far-c")
		checkpoint(t, log, pane, "here")
		r.await(t, 1, "question")
		r.await(t, 1, "checkpoint")
		if took := time.Since(at); took > 10*time.Second || stuck.exited() {
			t.Errorf("the other lanes waited %v for it (its stream ended: %v)", took, stuck.exited())
		}
		again := box.call(t, 2)
		if took := time.Since(at); again.machine != "box2" || took > seconds(StreamWriteS+3*streamStopS+ReaderJoinS) {
			t.Errorf("started again to %s after %v", again.machine, took)
		}
		<-flooding
		if other.over() {
			t.Error("the other machine's stream ended with it")
		}
		r.stop(t)
	})
}

// exited is whether its process was ended.
func (c *farCall) exited() bool {
	select {
	case <-c.exit:
		return true
	default:
		return false
	}
}

// slowInput is a peer's input that takes each write in pieces, slowly, and refuses one inside another.
type slowInput struct {
	mu   sync.Mutex
	busy bool
	torn bool
	got  strings.Builder
	slow func()        // the time a piece takes
	hold chan struct{} // nothing more goes through until it is closed (nil: all does)
}

func (w *slowInput) Write(data []byte) (int, error) {
	size := len(data)
	w.mu.Lock()
	w.torn = w.torn || w.busy
	w.busy = true
	held := w.hold != nil && w.got.Len() > 0
	w.mu.Unlock()
	if held {
		<-w.hold
		return 0, io.ErrClosedPipe
	}
	for len(data) > 0 {
		piece := data[:min(len(data), 512)]
		w.mu.Lock()
		w.got.Write(piece)
		w.mu.Unlock()
		data = data[len(piece):]
		if w.slow != nil {
			w.slow()
		}
	}
	w.mu.Lock()
	w.busy = false
	w.mu.Unlock()
	return size, nil
}

func (w *slowInput) Close() error { return nil }

// linkOn is a stream whose peer writes on out and whose input is in; its end goes to the channel.
func linkOn(t *testing.T, e *engine, in io.WriteCloser, frames func(*jsonvalue.Object)) (*streamLink, *io.PipeWriter,
	chan *streamEnd) {
	t.Helper()
	outRead, outWrite := io.Pipe()
	exit := make(chan struct{})
	kill := sync.OnceFunc(func() { close(exit); outWrite.Close() })
	dialStream = func(Target, int) (*streamCall, error) {
		return &streamCall{PID: 7, In: in, Out: outRead, Kill: kill, Wait: func() (int, string) { <-exit; return 255, "gone" }}, nil
	}
	ends := make(chan *streamEnd, 1)
	command := NewCommand(SubscribeCommand, "--mine")
	link := openStream(Target{Label: "box2"}, command, func(frame *jsonvalue.Object, end *streamEnd) {
		if end != nil {
			ends <- end
		} else if frames != nil {
			frames(frame)
		}
	})
	t.Cleanup(func() { kill(); <-link.done })
	return link, outWrite, ends
}

// hears makes the peer's first line read: from then on it is written to.
func hears(t *testing.T, s *streamLink, out io.Writer) {
	t.Helper()
	io.WriteString(out, StreamMark+`{"hello":true,"nonce":"`+s.nonce+`"}`+"\n")
	if !waitUntil(time.Minute, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.heard }) {
		t.Fatal("its first line was not read")
	}
}

func TestAStreamsLinesNeverInterleaveAndNoneWaitsForThePeer(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		in := &slowInput{slow: func() { time.Sleep(time.Millisecond) }} // sleep virtual: a pipe that empties slowly
		link, out, _ := linkOn(t, e, in, nil)
		hears(t, link, out)
		lanes := jsonvalue.NewObject("lanes", jsonvalue.NewObject("far-b", strings.Repeat("x", 20000)))
		var senders sync.WaitGroup
		for index := range 30 {
			senders.Add(1)
			go func() {
				defer senders.Done()
				message := lanes
				if index%3 != 0 {
					message = jsonvalue.NewObject("ping", index)
				}
				if at := time.Now(); !link.send(message) || time.Since(at) != 0 {
					t.Errorf("line %d: not queued at once", index)
				}
			}()
		}
		senders.Wait()
		whole := func() (lines int, busy, torn bool) {
			in.mu.Lock()
			defer in.mu.Unlock()
			return strings.Count(in.got.String(), "\n"), in.busy, in.torn
		}
		// every line in, and the last write returned: a line's newline comes before its last piece's time, and the link
		// never joins its writer (it waits for no peer), so a test that ended on the newline alone would leave the writer
		// asleep in Write, which ends the bubble in a deadlock (#612)
		if !waitUntil(10*time.Second, func() bool { lines, busy, _ := whole(); return lines >= 31 && !busy }) {
			lines, busy, _ := whole()
			t.Errorf("%d lines, a write still going on %v", lines, busy)
		}
		if _, _, torn := whole(); torn {
			t.Error("one line inside another")
		}
		for index, line := range strings.Split(strings.TrimSuffix(in.got.String(), "\n"), "\n") {
			if jsonvalue.DecodeObject(line) == nil {
				t.Errorf("line %d is torn: %.80q", index, line)
			}
		}
	})
}

func TestAStreamWhosePeerFallsBehindEnds(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		in := &slowInput{hold: make(chan struct{})}
		link, out, ends := linkOn(t, e, in, nil)
		hears(t, link, out)
		at, queued := time.Now(), 0
		for link.send(jsonvalue.NewObject("ack", 1)) {
			queued++
		}
		if time.Since(at) != 0 || queued < streamQueue || queued > streamQueue+1 || !link.ended() {
			t.Errorf("%d queued in %v", queued, time.Since(at))
		}
		if end := <-ends; end.why != "it reads this machine's answers no more" || end.refused {
			t.Errorf("%+v", end)
		}
		close(in.hold)
	})
}

func TestALateFrameOfAClosedOrRestartedLaneIsNotTheNewOnes(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, silent) // the listener does not see the pointers change
		away(t, e, "far-b", "far-c")
		own := e.fake.Own
		box := newFarBox(t, e)
		r := subscribed(t, e, nil)
		first := box.call(t, 0)
		first.serve("far-b", "far-c")
		if !waitUntil(time.Minute, func() bool { return MineCoverage("far-c", own) != nil }) {
			t.Fatal("never served")
		}
		closed := LaneDir("far-b")
		if !DropPointer("far-b", nil) { // closed here
			t.Fatal("not dropped")
		}
		os.RemoveAll(closed)
		writeJSON(PointerPath("far-c"), readJSON(PointerPath("far-c")).Set("pane_id", "w4:p4")) // started again
		toldC := toldPath("far-c", own)
		for index, lane := range []string{"far-b", "far-c"} {
			first.say("lane", lane, "expect", first.expect(lane), "rows", []any{jsonvalue.NewObject("target", lane, "who", own,
				"send_id", "s1", "sent", 10.0, "told", 5, "kind", "result", "fields", jsonvalue.NewObject("sha256",
					strings.Repeat("a", 64), "line", "RESULT: done"))}, "quota", []any{})
			first.say("lane", lane, "expect", first.expect(lane), "place", aPlace(3))
			first.result(index+1, lane)
		}
		if !waitUntil(5*time.Second, func() bool { return contains(first.told(), `{"skip":2}`) }) || !contains(first.told(), `{"skip":1}`) {
			t.Errorf("not refused: %v", first.told())
		}
		if len(r.events("result")) != 0 {
			t.Errorf("the old lanes' events were told: %+v", r.events())
		}
		if exists(closed) || exists(cursorFile(e, "far-c")) || exists(toldC) || exists(heardPath("far-c", own)) ||
			deliveredHere("far-c", own) || AdviseTold("far-c", own) != 0 {
			t.Errorf("kept for a closed lane (%v) or for the new one: cursor %v, told %v", exists(closed),
				readJSON(cursorFile(e, "far-c")), readJSON(toldC))
		}
		r.stop(t)
	})
}

// aPlace is a caller's place in a lane, at log checkpoints told.
func aPlace(log int) *jsonvalue.Object {
	return jsonvalue.NewObject("generation", "0a1b2c3d", "log", log, "standing", "", "states", 0, "telling", "")
}

func TestAPlaceIsKeptOnlyAsAListenerWritesIt(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		_, path := away(t, e, "far-b")
		box := newFarBox(t, e)
		r := subscribed(t, e, nil)
		first := box.call(t, 0)
		first.serve("far-b")
		say := func(place *jsonvalue.Object) {
			first.say("lane", "far-b", "expect", first.expect("far-b"), "place", place)
			// sleep virtual: the listener takes it
			time.Sleep(time.Second)
		}
		say(aPlace(2).Set("standing", "blocked:0123456789ab").Set("extra", strings.Repeat("x", 100000)))
		kept := aPlace(2).Set("standing", "blocked:0123456789ab")
		if got := readJSON(path); jsonvalue.Dump(got) != jsonvalue.Dump(kept) {
			t.Errorf("kept %.300s", jsonvalue.Dump(got))
		}
		for name, place := range map[string]*jsonvalue.Object{
			"an oversized text": aPlace(9).Set("telling", strings.Repeat("a", 129)),
			"no text":           aPlace(9).Set("standing", jsonvalue.NewObject("a", 1)),
			"a long generation": aPlace(9).Set("generation", strings.Repeat("a", 65)),
			"no count":          aPlace(9).Set("log", "9"),
			"a negative count":  aPlace(9).Set("states", -1),
			"a boolean count":   aPlace(9).Set("log", true),
			"a field missing":   jsonvalue.NewObject("generation", "g", "log", 9),
		} {
			if say(place); readJSON(path).Str("log") != "2" {
				t.Errorf("%s was kept: %.300s", name, jsonvalue.Dump(readJSON(path)))
			}
		}
		// one already on disk is not sent on either
		writeJSONFile(t, path, aPlace(2).Set("extra", strings.Repeat("x", 100000)))
		first.drop()
		if item := box.call(t, 1).lanes().Object("far-b"); len(jsonLine(item)) > 1000 || item.Object("place").Str("log") != "2" {
			t.Errorf("sent on: %d bytes", len(jsonLine(item)))
		}
		r.stop(t)
	})
}

func TestAnOversizedLineEndsTheStreamAndNoneIsKept(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		frames := make(chan *jsonvalue.Object, 4)
		link, out, ends := linkOn(t, e, &slowInput{}, func(frame *jsonvalue.Object) { frames <- frame })
		hears(t, link, out)
		big := strings.Repeat("x", 3*StreamLineMax)
		io.WriteString(out, big+StreamMark+"\n") // a login shell's noise: passed over
		io.WriteString(out, StreamMark+`{"serving":{},"nonce":"`+link.nonce+`"}`+"\n")
		select {
		case <-frames:
		case <-time.After(10 * time.Second):
			t.Fatal("the frame after the noise never came")
		}
		written := make(chan int, 1)
		go func() { // no end of line comes
			count, err := io.WriteString(out, StreamMark)
			for err == nil && count < 3*StreamLineMax {
				n := 0
				n, err = io.WriteString(out, big[:4096])
				count += n
			}
			written <- count
		}()
		if count := <-written; count > StreamLineMax+16384 {
			t.Errorf("%d bytes of one line were read", count)
		}
		select {
		case end := <-ends:
			if !strings.HasPrefix(end.why, "it sent a line above ") || end.refused {
				t.Errorf("%+v", end)
			}
		case <-time.After(10 * time.Second):
			t.Error("the stream goes on")
		}
	})
}

func TestAnEnvelopeRefusedForItselfIsNoOldVersion(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		for message, refused := range map[string]bool{
			`invalid envelope: "subscribe" is not a forwarded command; nothing was done here`:                      true,
			"invalid envelope: no complete envelope line on stdin (or one above the bound); nothing was done here": false} {
			_, out, ends := linkOn(t, e, &slowInput{}, nil)
			io.WriteString(out, Trailer+jsonLine(jsonvalue.NewObject("error", "envelope", "message", message))+"\n")
			out.Close()
			end := <-ends
			if end.refused != refused || !refused && end.why != message {
				t.Errorf("%s: %+v", message, end)
			}
		}
		// one this machine would send too large is not sent, and says so
		dialStream = func(Target, int) (*streamCall, error) { t.Error("sent"); return nil, Fail("sent") }
		command := NewCommand(SubscribeCommand, "--mine")
		command.Payload = jsonvalue.NewObject("lanes", strings.Repeat("x", EnvelopeMax))
		ends := make(chan *streamEnd, 1)
		openStream(Target{Label: "box2"}, command, func(_ *jsonvalue.Object, end *streamEnd) { ends <- end })
		if end := <-ends; end.refused || !strings.Contains(end.why, "too large to send") {
			t.Errorf("%+v", end)
		}
	})
}

func TestNothingAfterARejectedEventCounts(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, nil)
		cursor, place := away(t, e, "far-b")
		box := newFarBox(t, e)
		var lines strings.Builder
		wrote := make(chan struct{})
		r := subscribed(t, e, func(got toldEvent) error {
			if got.Kind == "question" { // the rest is queued behind it before the listener goes on
				<-wrote
			}
			return nil
		})
		first := box.call(t, 0)
		first.serve("far-b")
		nonce, expect := first.envelope.Value("nonce"), first.expect("far-b")
		line := func(fields ...any) {
			lines.WriteString(StreamMark + jsonLine(jsonvalue.NewObject(fields...).Set("lane", "far-b").Set("expect", expect).
				Set("nonce", nonce)) + "\n")
		}
		line("event", 1, "id", "far-b.g.question.1", "kind", "question", "text", "ok?", "next", "lane status")
		line("event", 2, "id", "elsewhere", "kind", "end", "text", "x")
		line("event", 3, "id", "far-b.g.alert.1", "kind", "alert", "text", "valid", "next", "lane status")
		line("rows", []any{jsonvalue.NewObject("target", "far-b", "who", e.fake.Own, "send_id", "s1", "sent", 10.0, "kind",
			"result", "fields", jsonvalue.NewObject("sha256", "aa", "line", "RESULT: done"))}, "quota", []any{})
		line("place", aPlace(3))
		io.WriteString(first.out, lines.String())
		// sleep virtual: every line is read and queued
		time.Sleep(time.Second)
		close(wrote)
		box.call(t, 1)
		if told := r.events(); len(told) != 2 || told[0].Kind != "ready" || told[1].Kind != "question" || exists(cursor) || exists(place) {
			t.Errorf("after a rejected event: %+v; cursor kept %v, place kept %v", told, exists(cursor), exists(place))
		}
		if first.acked("3") || first.acked("2") {
			t.Errorf("acknowledged: %v", first.told())
		}
		r.stop(t)
	})
}

func TestAPeerCannotFillTheListenersInbox(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		var posted atomic.Int32
		link, out, _ := linkOn(t, e, &slowInput{}, func(*jsonvalue.Object) { posted.Add(1) })
		hears(t, link, out)
		frame := StreamMark + `{"serving":{},"nonce":"` + link.nonce + `"}` + "\n"
		go func() {
			for range streamAhead + 50 {
				if _, err := io.WriteString(out, frame); err != nil {
					return
				}
			}
		}()
		// sleep virtual: it writes all it can
		time.Sleep(time.Second)
		if got := posted.Load(); got != streamAhead {
			t.Errorf("%d frames posted with none handled", got)
		}
		link.handled()
		time.Sleep(time.Second) // sleep virtual: room for one more
		if got := posted.Load(); got != streamAhead+1 {
			t.Errorf("%d frames posted with one handled", got)
		}
	})
}

func TestNothingIsTakenFromAStreamThisSideEnded(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		var posted atomic.Int32
		link, out, _ := linkOn(t, e, &slowInput{}, func(*jsonvalue.Object) { posted.Add(1) })
		hears(t, link, out)
		end := link.stop // by its name alone the layers' guard would take it for a process fixture's
		end()
		for range 20 { // it has streamStopS to end by itself
			io.WriteString(out, StreamMark+`{"serving":{},"nonce":"`+link.nonce+`"}`+"\n")
		}
		if posted.Load() != 0 || !link.ended() || link.send(jsonvalue.NewObject("ping", 1)) {
			t.Errorf("%d frames posted; ended %v", posted.Load(), link.ended())
		}
	})
}

func TestOneLookTakesOnlyWhatWasThere(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		away(t, e, "far-b")
		Caller = e.fake.Own
		peer := &farPeer{machine: "box2", missing: map[string]string{}, retry: time.NewTimer(time.Hour),
			lanes: map[string]*jsonvalue.Object{"far-b": Pointer("far-b")}}
		peer.missing["far-b"] = identityOf(peer.lanes["far-b"])
		again := farItem{peer, nil, nil, nil, "far-b"} // unkeyed: the layers' guard reads a key as the helper of its name
		var l *listener
		written := 0
		l = newListener([]string{"far-b"}, &mineFollow{}, true, writerFunc(func(data []byte) (int, error) {
			if written++; written > 5 {
				t.Fatal("a machine that never stops holds the listener")
			}
			l.far.post(again) // it says more while this is handled
			return len(data), nil
		}), nil)
		l.far.peers["box2"] = peer
		l.far.post(again)
		if l.drainFar(); written != 1 || len(l.far.take()) != 1 {
			t.Errorf("%d handled in one look", written)
		}
	})
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(data []byte) (int, error) { return f(data) }

func TestALaneLetGoIsAskedForAgain(t *testing.T) {
	eachBackendVirtual(t, func(t *testing.T, e *engine) {
		fileWakes(t, e, 60, 60, silent)
		away(t, e, "far-b", "far-c")
		box := newFarBox(t, e)
		r := subscribed(t, e, nil)
		first := box.call(t, 0)
		first.serve("far-b", "far-c")
		if !waitUntil(time.Minute, func() bool { return MineCoverage("far-b", e.fake.Own) != nil }) {
			t.Fatal("never served")
		}
		aside := e.base + "/aside"
		os.Rename(LaneDir("far-b"), aside) // for a moment, unseen by the listener
		first.result(1, "far-b")
		if !waitUntil(5*time.Second, func() bool { return contains(first.told(), `{"skip":1}`) }) {
			t.Fatalf("%v", first.told())
		}
		os.Rename(aside, LaneDir("far-b"))
		first.serve("far-c") // the peer let it go
		if !waitUntil(5*time.Second, func() bool { return strings.Contains(strings.Join(first.told(), "\n"), `{"lanes":{"far-b":`) }) {
			t.Errorf("never asked for again: %v", first.told())
		}
		r.stop(t)
	})
}
