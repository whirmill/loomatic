package lane

// The far end of a listener's stream (#552): `lane forwarded` running `subscribe` for a caller on another machine. It is
// the same listener (subscribe.go) over the lanes the caller names; only what it writes to differs. An event is a frame,
// told once the caller acknowledged that its line is written there; the caller's cursor and place are kept on its
// machine, so each goes back as a frame after that. It ends when its input does (the SSH connection's end), when the
// caller is silent for StreamSilenceS, or when it has no lane left. While it runs it is an armed wait on its lanes on
// this machine (their `lane checkpoint` and `lane status`): a marker per lane and caller, stream-<digest>.pid.

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// StreamPrefix names, in a lane's .meta directory, the pid markers of the streams that follow it for a caller on
// another machine.
const StreamPrefix = "stream-"

// streamBackstopS is how long a stream has to end by itself once its caller is gone (a multiplexer call may hold it).
const streamBackstopS = 5.0

// subscribeForwarded is `lane subscribe --mine --as WHO` forwarded here, its lanes in the envelope's payload.
func subscribeForwarded(args *SubscribeArgs) (int, error) {
	if !ForwardedHere() || args.AsName == nil || !callerName.MatchString(*args.AsName) || Forwarded.Payload == nil {
		return 0, Fail("a forwarded subscribe names its caller (--as) and carries its lanes")
	}
	Delivery = nil
	clearCall()
	Caller = *args.AsName
	s := newStreamThere(os.Stdin, stdout, Forwarded.Payload.Object("lanes"))
	atStop(s.unmark)
	go func() {
		<-s.gone
		time.Sleep(seconds(streamBackstopS))
		syscall.Kill(os.Getpid(), sigterm)
	}()
	return s.listen()
}

// streamThere is a stream's far end: its lanes as the caller last named them, and its lines out.
type streamThere struct {
	out     io.Writer
	lanes   map[string]*jsonvalue.Object // the lanes named: the instance expected, the caller's cursor and place
	waker   func()
	state   string // the last serving frame
	number  int    // the last event's
	let     bool   // the caller let a lane go since the last look
	answers chan answer
	gone    chan struct{} // closed once the caller is
	leave   func()

	writing sync.Mutex
	mu      sync.Mutex
	next    *jsonvalue.Object // lanes named since the last look
	marked  map[string]string // the lanes it serves: their markers
}

// answer is the caller's to one event: its line was written there or not.
type answer struct {
	number  int64
	written bool
}

func newStreamThere(in io.Reader, out io.Writer, lanes *jsonvalue.Object) *streamThere {
	s := &streamThere{out: out, lanes: map[string]*jsonvalue.Object{}, answers: make(chan answer, 16),
		gone: make(chan struct{}), waker: func() {}, marked: map[string]string{}}
	s.leave = sync.OnceFunc(func() { close(s.gone) })
	s.take(lanes)
	go s.read(in)
	return s
}

// listen runs the listener over the stream until its caller is gone or no lane is left.
func (s *streamThere) listen() (int, error) {
	defer s.unmark()
	l := newListener(s.given(), &mineFollow{given: s.given, changed: s.renamed}, true, s.out, s.gone)
	l.there = s
	s.mu.Lock()
	s.waker = l.watch.waker.Set
	s.mu.Unlock()
	s.frame("hello", true)
	return l.run()
}

// read takes the caller's lines until its input ends or it is silent for StreamSilenceS.
func (s *streamThere) read(in io.Reader) {
	defer s.leave()
	silence := time.AfterFunc(seconds(StreamSilenceS), s.leave)
	defer silence.Stop()
	reader := bufio.NewReader(in)
	for {
		line, long, err := readStreamLine(reader, EnvelopeMax)
		if err != nil || long { // too long to be the caller's: nothing it says can be told from here on
			return
		}
		silence.Reset(seconds(StreamSilenceS))
		message := jsonvalue.DecodeObject(string(line))
		if message.Has("ping") {
			s.frame("pong", true)
		}
		for _, name := range []string{"ack", "skip"} {
			if number, ok := jsonvalue.Int(message.Value(name)); ok {
				select {
				case s.answers <- answer{number, name == "ack"}:
				case <-s.gone:
					return
				}
			}
		}
		if lanes := message.Object("lanes"); lanes != nil {
			s.mu.Lock()
			s.next = lanes
			wake := s.waker
			s.mu.Unlock()
			wake()
		}
	}
}

// frame writes one line to the caller; false once it cannot be.
func (s *streamThere) frame(fields ...any) bool {
	line := StreamMark + jsonLine(jsonvalue.NewObject(fields...).Set("nonce", Forwarded.Nonce)) + "\n"
	s.writing.Lock()
	_, err := io.WriteString(s.out, line)
	s.writing.Unlock()
	if err != nil {
		s.leave()
	}
	return err == nil
}

// about is frame, about lane: with the instance the caller named it by, so that nothing of a lane it closed since is
// taken for another one of its name.
func (s *streamThere) about(lane string, fields ...any) bool {
	var expect any
	if item := s.lanes[lane]; item != nil {
		expect = item.Value("expect")
	}
	return s.frame(append([]any{"lane", lane, "expect", expect}, fields...)...)
}

// renamed takes the lanes the caller named since the last look: whether they changed.
func (s *streamThere) renamed() bool {
	s.mu.Lock()
	next := s.next
	s.next = nil
	s.mu.Unlock()
	let := s.let
	s.let = false
	if next != nil {
		s.take(next)
	}
	return let || next != nil
}

// take makes lanes the ones followed. The caller's cursor of a lane followed already stays as this stream moved it.
func (s *streamThere) take(lanes *jsonvalue.Object) {
	now := map[string]*jsonvalue.Object{}
	for _, lane := range lanes.Keys() {
		item := lanes.Object(lane)
		if !LaneName.MatchString(lane) || item.Object("expect") == nil {
			continue
		}
		if kept := s.lanes[lane]; kept != nil && jsonvalue.Eq(kept.Value("expect"), item.Value("expect")) {
			now[lane] = kept
			continue
		}
		now[lane] = item
		cursor := item.Object("cursor")
		if cursor == nil {
			cursor = jsonvalue.NewObject("who", Caller)
		}
		Forwarded.Cursors.Set(lane, cursor)
	}
	s.lanes = now
}

// given are the lanes named that this machine records, the instance the caller's pointer binds, once started.
func (s *streamThere) given() []string {
	found := map[string]bool{}
	for lane, item := range s.lanes {
		if record := StartRecord(lane); SameIdentity(record, item.Object("expect")) && !record.Truthy("starting") {
			found[lane] = true
		}
	}
	return sortedKeys(found)
}

// follows says which lanes are followed from now on, and which of those named this machine does not record; their
// markers here with them.
func (s *streamThere) follows(lanes []string) {
	serving, missing := jsonvalue.NewObject(), jsonvalue.NewObject()
	for _, lane := range sortedLanes(s.lanes) {
		if expect := s.lanes[lane].Object("expect"); contains(lanes, lane) {
			serving.Set(lane, expect)
		} else if !SameIdentity(StartRecord(lane), expect) {
			missing.Set(lane, expect)
		}
	}
	s.mark(lanes)
	fields := []any{"serving", serving, "missing", missing}
	if state := jsonvalue.Dump(jsonvalue.NewObject(fields...)); state != s.state {
		s.state = state
		s.frame(fields...)
	}
}

// mark keeps a pid marker for each of lanes, and only for them.
func (s *streamThere) mark(lanes []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for lane, path := range s.marked {
		if !contains(lanes, lane) {
			releaseMarker(path)
			delete(s.marked, lane)
		}
	}
	for _, lane := range lanes {
		meta, err := LaneMeta(lane)
		if err != nil || s.marked[lane] != "" {
			continue
		}
		path := filepath.Join(meta, StreamPrefix+shortDigest(Forwarded.Machine(), Caller)+".pid")
		if writeJSON(path, jsonvalue.NewObject("pid", os.Getpid(), "lane", lane, "who", Caller, "machine",
			Forwarded.Machine())) == nil {
			s.marked[lane] = path
		}
	}
}

func (s *streamThere) unmark() { s.mark(nil) }

// tell sends event and waits until the caller wrote its line; false when it did not.
func (s *streamThere) tell(e event) bool {
	s.number++
	if !s.about(e.Lane, "event", s.number, "id", e.ID, "kind", e.Kind, "seen", e.Seen, "text", cut(oneLine(e.Text), streamTextMax),
		"next", e.Next) {
		return false
	}
	for {
		select {
		case got := <-s.answers:
			if got.number != int64(s.number) {
				continue
			}
			if !got.written { // the caller let the lane go: not found again until it names the lane
				delete(s.lanes, e.Lane)
				s.let = true
			}
			return got.written
		case <-s.gone:
			return false
		}
	}
}

// heardOf is the caller's place in lane as its machine keeps it: each change goes back there.
func (s *streamThere) heardOf(lane string, tracker *Tracker, view *View) *heard {
	h := &heard{lane: lane, keep: func(place *jsonvalue.Object) {
		if item := s.lanes[lane]; item != nil {
			item.Set("place", place) // where it starts from if the lane leaves and joins again
		}
		s.about(lane, "place", place)
	}}
	h.read(s.lanes[lane].Object("place"), tracker, view)
	return h
}

// delivered sends back what lane's event just told moves on the caller's machine: its cursor, and the quota marker a
// failure set. The cursor this stream judges by moves with it.
func (s *streamThere) delivered(lane string) {
	rows, _ := jsonvalue.List(ForwardResult.Value("deliveries"))
	ForwardResult.Delete("deliveries")
	quota := []any{}
	found, _ := filepath.Glob(filepath.Join(globEscape(filepath.Join(Overlay, ".quota")), "*.json"))
	sort.Strings(found)
	for _, path := range found {
		if marker := readJSON(path); Overlay != "" && marker != nil {
			quota = append(quota, marker)
			os.Remove(path) // sent once: the caller may clear it there
		}
	}
	if len(rows) == 0 && len(quota) == 0 {
		return
	}
	for _, item := range rows {
		row, ok := item.(*jsonvalue.Object)
		if !ok {
			continue
		}
		if fields := row.Object("fields"); fields.Has("line") {
			fields.Set("line", cut(fields.Str("line"), streamTextMax)) // the caller keeps it, and sends it with every stream
		}
		cursor := Forwarded.Cursors.Object(lane)
		if cursor == nil || row.Str("target") != lane {
			continue
		}
		if told, ok := jsonvalue.Int(row.Value("told")); ok {
			cursor.Set("told", told)
		}
		if moved := movedCursor(cursor.Object("cursor"), row); moved != nil {
			cursor.Set("cursor", moved)
		}
	}
	s.about(lane, "rows", rows, "quota", quota)
}
