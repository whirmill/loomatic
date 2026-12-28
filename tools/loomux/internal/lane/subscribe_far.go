package lane

// The caller's lanes on other machines, as its listener follows them (#552): one stream per machine
// (forwarding_stream.go), whose peer runs the listener there. Everything it sends is handled on the listener's own
// goroutine, in order (drainFar): the line is written, then acknowledged, then the caller's cursor and place that come
// back are kept here, so nothing the listener did not write is ever committed. A stream that ends is started again with
// a bounded backoff and says first where its lanes stand. While one serves, its marker here makes this listener an
// armed wait on its lanes (streamOn): no check asks the other machine.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

const (
	// farGoneS is how long a lane its machine no longer records keeps its pointer here before the caller is told: a
	// `lane close` run here drops it a moment after the lane is gone there.
	farGoneS = 30.0
	// farDropsMax is how many times in a row a stream may end soon after it served before the caller is told.
	farDropsMax = 4
)

// farItem is what a machine's stream, or a timer about it, hands the listener: a frame, the stream's end, a retry due
// or a lane gone there for farGoneS.
type farItem struct {
	peer  *farPeer
	link  *streamLink
	frame *jsonvalue.Object
	end   *streamEnd
	gone  string
}

// farPeer is one other machine the caller has lanes on.
type farPeer struct {
	machine string
	lanes   map[string]*jsonvalue.Object // the lanes followed there: their pointers
	missing map[string]string            // those it does not record: the identity it was asked for
	link    *streamLink                  // nil while none runs
	sent    string                       // the lanes the running stream was told
	upAt    time.Time                    // when the running stream first served (zero: not yet)
	served  []string                     // the lanes it serves
	tries   int                          // the streams that failed in a row
	told    bool                         // the caller was told of this outage
	outages int
	retry   *time.Timer
}

// farLanes are a listener's other machines, and what their streams handed it and it did not handle yet.
type farLanes struct {
	peers  map[string]*farPeer
	ending []*streamLink // the streams this listener ended
	wake   func()

	mu    sync.Mutex
	inbox []farItem
	marks map[string]bool // the streams' markers here
}

// unmark removes the streams' markers (also from the stop handler, on its own goroutine).
func (f *farLanes) unmark() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for path := range f.marks {
		os.Remove(path)
	}
	f.marks = map[string]bool{}
}

// mark writes one marker (nil removes it).
func (f *farLanes) mark(path string, marker *jsonvalue.Object) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if marker != nil && writeJSON(path, marker) == nil {
		f.marks[path] = true
	} else if f.marks[path] || marker != nil {
		os.Remove(path)
		delete(f.marks, path)
	}
}

func (f *farLanes) post(item farItem) {
	f.mu.Lock()
	f.inbox = append(f.inbox, item)
	f.mu.Unlock()
	f.wake()
}

func (f *farLanes) take() []farItem {
	f.mu.Lock()
	defer f.mu.Unlock()
	items := f.inbox
	f.inbox = nil
	return items
}

// identityOf tells the lane a pointer binds from another one of its name.
func identityOf(pointer *jsonvalue.Object) string { return jsonvalue.Dump(Expected(pointer)) }

// farPointers are the caller's lanes on other machines, by machine.
func (l *listener) farPointers() map[string]map[string]*jsonvalue.Object {
	found := map[string]map[string]*jsonvalue.Object{}
	for _, lane := range l.watch.Lanes {
		if record := watchPointer(lane); record != nil {
			machine := jsonvalue.Str(record.Value("machine"))
			if found[machine] == nil {
				found[machine] = map[string]*jsonvalue.Object{}
			}
			found[machine][lane] = record
		}
	}
	return found
}

// farMoved is whether a lane's pointer binds another lane of its name than the one followed (closed and started again
// between two looks).
func (l *listener) farMoved() bool {
	for machine, lanes := range l.farPointers() {
		peer := l.far.peers[machine]
		for lane, record := range lanes {
			if peer == nil || peer.lanes[lane] == nil || identityOf(peer.lanes[lane]) != identityOf(record) {
				return true
			}
		}
	}
	return false
}

// followFar makes the streams follow the caller's lanes as they are now: a running one is told the lanes that joined
// and left it, one is started for a machine that has none, and one with no lane left is ended.
func (l *listener) followFar() {
	now := l.farPointers()
	for machine, peer := range l.far.peers {
		if now[machine] == nil {
			l.endPeer(peer)
			delete(l.far.peers, machine)
		}
	}
	for machine, lanes := range now {
		peer := l.far.peers[machine]
		if peer == nil {
			peer = &farPeer{machine: machine, missing: map[string]string{}}
			l.far.peers[machine] = peer
		}
		peer.lanes = lanes
		for lane, identity := range peer.missing {
			if lanes[lane] == nil || identityOf(lanes[lane]) != identity {
				delete(peer.missing, lane)
			}
		}
		if peer.link == nil {
			if peer.retry == nil {
				l.dialFar(peer)
			}
			continue
		}
		if names := peer.names(); names != peer.sent && !peer.upAt.IsZero() &&
			peer.link.send(jsonvalue.NewObject("lanes", peer.request())) {
			peer.sent = names
		}
	}
}

// names is what tells peer's lanes from others: each one and the instance its pointer binds.
func (p *farPeer) names() string {
	var names []string
	for lane, record := range p.lanes {
		names = append(names, lane+" "+identityOf(record))
	}
	sort.Strings(names)
	return strings.Join(names, "\n")
}

// request is peer's lanes as its stream is told them: the instance each pointer binds, and the caller's cursor and
// place in it, kept here.
func (p *farPeer) request() *jsonvalue.Object {
	lanes := jsonvalue.NewObject()
	for _, lane := range sortedLanes(p.lanes) {
		item := jsonvalue.NewObject("expect", Expected(p.lanes[lane]), "cursor", cursorOf(lane, Caller))
		if place := placeOf(readJSON(heardPath(lane, Caller))); place != nil {
			item.Set("place", place)
		}
		lanes.Set(lane, item)
	}
	return lanes
}

func sortedLanes(lanes map[string]*jsonvalue.Object) []string {
	names := map[string]bool{}
	for lane := range lanes {
		names[lane] = true
	}
	return sortedKeys(names)
}

// dialFar starts peer's stream, unless its machine records none of its lanes.
func (l *listener) dialFar(peer *farPeer) {
	if len(peer.missing) == len(peer.lanes) {
		return
	}
	command := NewCommand(append([]string{SubscribeCommand, "--mine"}, asCaller(Caller)...)...)
	command.Held, command.Who = true, Caller
	command.Payload = jsonvalue.NewObject("lanes", peer.request())
	var target Target
	for _, record := range peer.lanes {
		target = TargetOf(record)
	}
	peer.sent, peer.upAt, peer.served = peer.names(), time.Time{}, nil
	var link *streamLink
	opened := make(chan struct{})
	link = openStream(target, command, func(frame *jsonvalue.Object, end *streamEnd) {
		<-opened
		l.far.post(farItem{peer: peer, link: link, frame: frame, end: end})
	})
	peer.link = link
	close(opened)
	farDialed()
}

// farDialed is a seam: the tests' pause once a stream is started, before the listener handles what it handed over
// (#625: one that ends at once is handed over by then).
var farDialed = func() {}

// drainFar handles what the streams handed over since the last time, in order. What comes meanwhile wakes the listener
// again: a machine that never stops writing holds up no other lane.
func (l *listener) drainFar() {
	for _, item := range l.far.take() {
		if item.frame != nil {
			item.link.handled()
		}
		peer := item.peer
		if l.far.peers[peer.machine] != peer || item.link != nil && item.link != peer.link {
			continue // a machine dropped meanwhile, or a stream this one replaced
		}
		switch {
		case item.gone != "":
			l.tellGone(peer, item.gone)
		case item.end != nil:
			l.farEnded(peer, item.end)
		case item.frame != nil:
			l.farFrame(peer, item.frame)
		case peer.link == nil: // its retry is due
			peer.retry = nil
			l.dialFar(peer)
		}
	}
}

// followed is lane's pointer as it is on disk now, when it still binds the lane peer's stream was asked for and frame is
// about; nil for a lane closed or started again since, which the listener may not have seen yet.
func (p *farPeer) followed(lane string, frame *jsonvalue.Object) *jsonvalue.Object {
	asked, now := p.lanes[lane], Pointer(lane)
	if asked == nil || now == nil || identityOf(now) != identityOf(asked) || !jsonvalue.Eq(frame.Value("expect"),
		Expected(now)) {
		return nil
	}
	return now
}

// farFrame handles one line of peer's stream.
func (l *listener) farFrame(peer *farPeer, frame *jsonvalue.Object) {
	if peer.link.halted() { // the listener ended it: what it says after that is told again by the next one
		return
	}
	lane := frame.Str("lane")
	switch {
	case frame.Has("serving"):
		l.farServing(peer, frame.Object("serving"), frame.Object("missing"))
	case frame.Has("event"):
		if peer.link.ended() || l.over() { // it could not be acknowledged: the next stream tells it
			return
		}
		answer := "skip"
		if peer.followed(lane, frame) == nil {
			peer.sent = "" // the peer lets the lane go: it is told the lanes again at the next look
		} else {
			e, ok := farEvent(frame, lane, peer.machine)
			if !ok {
				peer.link.fail("it sent an event no listener writes")
				return
			}
			if !l.emit(e) {
				return
			}
			answer = "ack"
		}
		peer.link.send(jsonvalue.NewObject(answer, frame.Value("event")))
	case frame.Has("place"), frame.Has("rows"):
		timeout := lockTimeout()
		// Under the lock its cursors are dropped with (DropKeptCursors, once its pointer is gone): nothing is written for
		// a lane closed in between. Not kept: told again.
		RecordsLocked(&timeout, true, func() error {
			if peer.followed(lane, frame) == nil {
				return nil
			}
			if frame.Has("rows") {
				KeepCursors(frame.Value("rows"), Caller, []string{lane})
				applyQuota(frame)
			} else if place := placeOf(frame.Object("place")); place != nil {
				_ = shared.WritePrivate(heardPath(lane, Caller), []byte(jsonvalue.Dump(place)), true)
			}
			return nil
		})
	}
}

// farServing takes which lanes peer's stream serves now, and which its machine does not record, each by its instance.
func (l *listener) farServing(peer *farPeer, serving, missing *jsonvalue.Object) {
	is := func(lane string, expect any) bool {
		return peer.lanes[lane] != nil && jsonvalue.Eq(expect, Expected(peer.lanes[lane]))
	}
	if peer.upAt.IsZero() {
		peer.upAt = time.Now()
	}
	peer.served = nil
	for _, lane := range serving.Keys() {
		if is(lane, serving.Value(lane)) {
			peer.served = append(peer.served, lane)
			delete(peer.missing, lane)
		}
	}
	for _, lane := range missing.Keys() {
		if is(lane, missing.Value(lane)) && peer.missing[lane] != identityOf(peer.lanes[lane]) {
			peer.missing[lane] = identityOf(peer.lanes[lane])
			time.AfterFunc(seconds(farGoneS), func() { l.far.post(farItem{peer: peer, gone: lane}) })
		}
	}
	l.markStream(peer)
	l.followFar() // the lanes that changed before it served
}

// tellGone tells the caller of a lane peer's machine no longer records, its pointer still here.
func (l *listener) tellGone(peer *farPeer, lane string) {
	record := Pointer(lane)
	if record == nil || peer.missing[lane] != identityOf(record) || peer.lanes[lane] == nil {
		return
	}
	l.emit(event{ID: eventID(lane, generationOf(record), "notice", "gone-"+l.mark), Kind: "notice", Lane: lane,
		Machine: peer.machine, Text: "that machine no longer records it (closed there, or the name is another lane's): not " +
			"followed any more; closing it here drops its pointer", Next: Tool + " close " + lane})
}

// farEnded takes the end of peer's stream: its lanes are not followed until the next one serves. The caller is told
// once per outage, when a stream could not be started again (or keeps ending as soon as it served).
func (l *listener) farEnded(peer *farPeer, end *streamEnd) {
	served := !peer.upAt.IsZero()
	steady := served && time.Since(peer.upAt) >= seconds(StreamRetryMaxS)
	peer.link, peer.served = nil, nil
	l.markStream(peer)
	if steady {
		peer.tries, peer.told = 0, false
	}
	pause := min(StreamRetryS*float64(int(1)<<min(peer.tries, 16)), StreamRetryMaxS)
	peer.tries++
	if end.why != "" && !peer.told && (!served || peer.tries >= farDropsMax) {
		peer.told = true
		peer.outages++
		what, next := "cannot be followed", Tool+" status"
		if end.refused {
			next = Tool + " watch --mine"
		}
		if served {
			what = "keeps ending its event stream"
		}
		l.emit(event{ID: eventID("peer", shortDigest(Caller, peer.machine), "notice", fmt.Sprintf("%s-%d", l.mark,
			peer.outages)), Kind: "notice", Machine: peer.machine, Next: next,
			Text: fmt.Sprintf("%s %s: %s. Its lanes (%s) are not followed until it serves them again: retried every %s s at "+
				"most", peer.machine, what, end.why, strings.Join(sortedLanes(peer.lanes), ", "),
				jsonvalue.FormatG(StreamRetryMaxS))})
	}
	peer.retry = time.AfterFunc(seconds(pause), func() { l.far.post(farItem{peer: peer}) })
}

// endPeer ends peer's stream and its marker: none of the caller's lanes is there any more, or the listener ends.
func (l *listener) endPeer(peer *farPeer) {
	if peer.retry != nil {
		peer.retry.Stop()
	}
	peer.served = nil
	l.markStream(peer)
	if peer.link != nil {
		peer.link.stop()
		l.far.ending = append(l.far.ending, peer.link)
	}
}

// endFar ends every stream and waits for them, so that none outlives the listener.
func (l *listener) endFar() {
	for _, peer := range l.far.peers {
		l.endPeer(peer)
	}
	for _, link := range l.far.ending {
		<-link.done
	}
	l.far.peers = map[string]*farPeer{}
}

var (
	farKinds = map[string]bool{"result": true, "blocked": true, "gone": true, "notice": true, "checkpoint": true,
		"question": true, "alert": true, "decision": true, "message": true, "resync": true}
	farID   = regexp.MustCompile(`^[A-Za-z0-9._-]{1,200}$`)
	farNext = regexp.MustCompile(`^(?:status|(?:read|result|checkpoints|close) ([A-Za-z0-9._-]+))$`)
)

// farEvent is a peer's event of lane as its reader here gets it; ok false for what no listener writes. Its text is data;
// its next command is one of the listener's own about that lane, never what another machine worded.
func farEvent(frame *jsonvalue.Object, lane, machine string) (event, bool) {
	e := event{ID: frame.Str("id"), Kind: frame.Str("kind"), Lane: lane, Machine: machine, Seen: frame.Truthy("seen"),
		Text: frame.Str("text"), Next: Tool + " status"}
	if !farKinds[e.Kind] || !farID.MatchString(e.ID) || !strings.HasPrefix(e.ID, lane+".") {
		return e, false
	}
	next := strings.TrimPrefix(frame.Str("next"), "lane ")
	if found := farNext.FindStringSubmatch(next); found != nil && (found[1] == "" || found[1] == lane) {
		e.Next = Tool + " " + next
	}
	return e, true
}

// heardPath is who's place in lane's events here; "" for a name either cannot have.
func heardPath(lane, who string) string {
	meta, err := LaneMeta(lane)
	if err != nil || !callerName.MatchString(who) {
		return ""
	}
	return filepath.Join(meta, HeardPrefix+who)
}

var (
	placeGeneration = regexp.MustCompile(`^[A-Za-z0-9]{1,64}$`)
	placeState      = regexp.MustCompile(`^[a-z0-9:-]{0,128}$`)
)

// placeOf is a place as a listener keeps it (heard.save): its own fields, each of its type and size, and nothing else;
// nil for anything else. It is written here and goes back with every stream.
func placeOf(place *jsonvalue.Object) *jsonvalue.Object {
	kept := jsonvalue.NewObject()
	for _, field := range []struct {
		name string
		text *regexp.Regexp // nil for a count
	}{{"generation", placeGeneration}, {"log", nil}, {"standing", placeState}, {"states", nil}, {"telling", placeState}} {
		value := place.Value(field.name)
		if field.text != nil {
			if text, ok := value.(string); !ok || !field.text.MatchString(text) {
				return nil
			}
		} else {
			number, ok := jsonvalue.Int(value)
			if _, isBool := value.(bool); !ok || isBool || number < 0 {
				return nil
			}
			value = number
		}
		kept.Set(field.name, value)
	}
	return kept
}

// StreamMarker is where who's listener says its stream to machine serves: stream-<who>-<machine's digest>.pid, beside
// the listener's own marker.
func StreamMarker(who, machine string) (string, error) {
	marker, err := ListenerMarker(who)
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(marker), "stream-"+who+"-"+shortDigest(machine)+".pid"), nil
}

// markStream keeps peer's marker while its stream serves a lane: the stream's process, this listener's, and the lanes
// it serves by the instance their pointers bind. Removed as soon as the stream ends.
func (l *listener) markStream(peer *farPeer) {
	path, err := StreamMarker(Caller, peer.machine)
	if err != nil {
		return
	}
	var stream, own liveProcess
	if len(peer.served) > 0 {
		pid, self := peer.link.pid(), int64(os.Getpid())
		if rows, ok := processRows(pid, self); ok && pid > 1 {
			stream, own = liveProcess{pid, rows[pid].since}, liveProcess{self, rows[self].since}
		}
	}
	if stream.since == 0 || own.since == 0 { // ended, or ps does not answer: not armed
		l.far.mark(path, nil)
		return
	}
	lanes := jsonvalue.NewObject()
	for _, lane := range peer.served {
		lanes.Set(lane, identityOf(peer.lanes[lane]))
	}
	l.far.mark(path, stream.record().Set("listener", own.record()).Set("machine", peer.machine).Set("lanes", lanes))
}

// streamOn is who's live listener while its stream to the machine of lane, a lane of who's there (pointer), serves it.
func streamOn(lane, who string, pointer *jsonvalue.Object) *listenerMark {
	path, err := StreamMarker(who, jsonvalue.Str(pointer.Value("machine")))
	if err != nil || !mineOf(pointer, []string{who}) {
		return nil
	}
	marker := readJSON(path)
	stream, ok := processIn(marker)
	owner, known := processIn(marker.Object("listener"))
	if !ok || !known || !jsonvalue.Eq(marker.Value("machine"), pointer.Value("machine")) ||
		marker.Object("lanes").Str(lane) != identityOf(pointer) {
		return nil
	}
	m, rows := liveListener(who, stream.pid)
	if m == nil || m.listener != owner || !stream.in(rows) {
		return nil
	}
	return m
}
