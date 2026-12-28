package lane

// `lane subscribe --mine` (#550), hidden from `lane help` because only the harness adapters and contracts start it:
// `lane watch --mine`'s follow that does not end at its first outcome. It keeps its multiplexer stream and file watch
// open, joins and drops the caller's lanes in place, and writes one line per event (subscribe_event.go). The records
// stay the only store of events: what the caller was told is its cursor (and its place in the lane, heard), moved on
// only once the event's line is written, so a listener killed in between repeats the event and never loses it (its
// reader drops an id it has seen). Its first lines say where each lane stands now, told or not. It drives no lane: it
// only reads, writes its lines and keeps what it told. While it is really alive it counts as an armed wait on the
// caller's lanes here (subscribe_live.go, #551). The caller's lanes on another machine come over one stream per
// machine, whose far end runs this same listener for them (#552: subscribe_far.go here, subscribe_there.go there).

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// SubscribeRoundS bounds one follow of a listener: past it the lanes are read again and an event stream it fell back
// from is tried again.
const SubscribeRoundS = 600.0

// SubscribeArgs are `lane subscribe`'s arguments.
type SubscribeArgs struct {
	Mine   bool
	JSON   bool
	AsName *string
	// Agy pushes its events to the agy conversation its environment names instead of writing them (agy_listener.go, #555).
	Agy bool
	// rewake is the hook's run it is, ending at its first batch (rewake.go, #587); nil for any other listener.
	rewake *rewake
	// ConsumerPID is the process that gets its events, 0 for its parent: it lives as long as that one.
	ConsumerPID int
	// CodexThread is the Codex thread its events are pushed to instead of being written (codex_listener.go, #554).
	CodexThread string
	// Generation is the pane's record it was started under (listener_keeper.go): it starts only while that is the current
	// one ("": unchecked).
	Generation string
	// Supervise keeps such a listener running, as its exits say, instead of being one.
	Supervise bool
}

// kept is the harness a listener of args pushes to, and where; nil for one that writes its lines.
func (args *SubscribeArgs) kept() (*keptHarness, string) {
	switch {
	case args.Agy:
		return agyKept, os.Getenv(agyConversation)
	case args.CodexThread != "":
		return codexKept, args.CodexThread
	}
	return nil, ""
}

// SubscribeLock is the lock file of who's listener: one per caller pane.
func SubscribeLock(who string) (string, error) {
	marker, err := MineMarker(who)
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(marker), "subscribe-"+who+".lock"), nil
}

// subscribeOut is where the event lines go, and subscribeClosed closes its channel once their reader is gone (seams: a
// test reads the lines as they come, and goes away).
var (
	subscribeOut    = func() io.Writer { return stdout }
	subscribeClosed = readerClosed
)

// readerClosed is a channel closed once out's reader is gone (a pipe, a socket or a terminal closed at its other
// end); one that never closes for anything else.
func readerClosed(out io.Writer) <-chan struct{} {
	gone := make(chan struct{})
	if file, ok := out.(*os.File); ok {
		fd := int(file.Fd())
		go func() {
			if awaitReaderClosed(fd) {
				close(gone)
			}
		}()
	}
	return gone
}

// subscribeCaller is the caller's pane as its multiplexer knows it: a listener runs for the pane it is in and no other.
// The environment may name another one (a shared Codex app-server inherits the HERDR_PANE_ID of the pane that started
// it): refused, as an --as naming another is, since its lock and its cursors would be that caller's.
func subscribeCaller(asName *string) (string, error) {
	if LauncherBackend == "" {
		return "", FailCode(2, "%s", NoChoice())
	}
	here := NewLocalPanes(nil)
	row := here.Own(LauncherBackend)
	own, _ := row.Value("pane_id").(string)
	if own == "" || !callerName.MatchString(own) {
		return "", Fail("refused: a listener runs in its caller's own pane, and %s knows none here (%s); nothing was "+
			"started", LauncherLabel(), orDefault(here.OwnError(LauncherBackend), "no pane"))
	}
	named, err := CallerName(CallerEnv(), nil)
	if err != nil {
		return "", err
	}
	if named != DefaultCaller && named != own {
		return "", Fail("refused: the environment names another caller's pane (%s) and %s says yours is %s: a listener "+
			"runs for its own; nothing was started", named, LauncherLabel(), own)
	}
	if asName != nil && *asName != own {
		return "", Fail("refused: a listener for another caller's pane (%s; yours: %s): each session starts its own; "+
			"nothing was started", *asName, own)
	}
	return own, nil
}

// SubscribeMain is `lane subscribe --mine`: it runs until none of the caller's lanes is open (last line `end`), its
// reader or its consumer is gone, a newer one of the same pane replaces it (exit 5) or it is stopped.
func SubscribeMain(args *SubscribeArgs) (int, error) {
	if !args.Mine {
		return 0, argError("subscribe takes --mine (every open lane of yours)")
	}
	if args.Agy {
		if err := agyListenerArgs(args); err != nil {
			return 0, err
		}
		if args.ConsumerPID == 0 {
			return askedAgyListener(args.AsName)
		}
	} else if err := codexListenerArgs(args); err != nil {
		return 0, err
	}
	kept, target := args.kept()
	if Forwarded != nil {
		return subscribeForwarded(args)
	}
	if args.Supervise {
		return kept.supervise(args, target)
	}
	consumer := int64(args.ConsumerPID)
	if consumer < 0 || consumer == 1 {
		return 0, argError("--consumer-pid must be the pid of the process that gets the events")
	}
	if consumer == 0 {
		consumer = int64(parentPid())
	}
	Delivery = nil
	clearCall()
	who, err := subscribeCaller(args.AsName)
	if err != nil {
		return 0, err
	}
	Caller = who
	path, err := SubscribeLock(who)
	if err != nil {
		return 0, err
	}
	marker, err := ListenerMarker(who)
	if err != nil {
		return 0, err
	}
	mark, err := newListenerMark(who, consumer, args.Agy || args.rewake != nil) // refused before an earlier listener is told to stop
	if err != nil {
		return 0, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return 0, Fail("%s", osErrorText(err))
	}
	up := func() {}
	if kept != nil && args.Generation != "" { // neither beside another start nor once that recorded another one
		if up, err = kept.hold(who, time.Now().Add(seconds(listenerUpS))); err != nil {
			return 0, err
		}
		defer up()
		if !kept.current(who, args.Generation) {
			fmt.Fprintf(stderr, "%s subscribe: a later start of your pane (%s) recorded another listener: start none (exit %d).\n",
				Tool, who, ReplacedExit)
			return ReplacedExit, nil
		}
	}
	var yields func(earlier *listenerMark) bool
	if args.rewake != nil {
		rows, ok := processRows()
		if !ok {
			return 0, Fail("refused: ps does not answer; nothing was started")
		}
		if hosted(rows, consumer, mark.pane.pid) {
			return 0, errNotOurs
		}
		yields = func(earlier *listenerMark) bool { return earlier.consumer.same(mark.consumer) }
	}
	release, lost, err := replaceListener(path, marker, who, yields)
	if err != nil {
		return 0, err
	}
	var over atomic.Bool // its run ended by itself: only the message below may still be under way
	defer installStop(func(sig os.Signal) {
		Current.Terminate()
		runAtStop() // nothing once its run ended
		number, _ := sig.(syscall.Signal)
		releaseMarker(marker)     // its own only: a newer listener may run by now
		code := 128 + int(number) // no `end` line: its lanes are still open
		if args.rewake != nil {
			code = args.rewake.done() // the lock is still held
		} else if over.Load() {
			code = 0
		} else if replaced := ReplacedMarker(marker); namesThisProcess(replaced) {
			code = ReplacedExit
			fmt.Fprintf(stderr, "%s subscribe: a newer listener of your pane (%s; pid %s) took over: start none (exit %d).\n",
				Tool, who, jsonvalue.Str(readJSON(replaced).Value("by")), code)
		}
		watchStopExit(code)
	})()
	// What ends it, last first: its marker, its lock (so that the next listener waits for neither), the message under way,
	// and only then the handler, without which a stop would leave that message's process behind.
	var telling chan struct{} // closed at that message's end; nil without one
	enough := make(chan struct{})
	defer func() {
		if telling == nil {
			return
		}
		select {
		case <-telling:
		case <-time.After(seconds(codexDrainS)):
			close(enough)
			<-telling
		}
	}()
	defer release()             // the kernel lets it go with a killed process
	defer releaseMarker(marker) // before the lock: never a newer one's
	served := anyExited(mark.consumer, mark.pane, mark.harness)
	if rows, ok := processRows(mark.consumer.pid, mark.pane.pid, mark.harness.pid); !ok || !mark.serves(rows) {
		return 0, Fail("refused: its consumer (pid %d) or your pane's harness ended meanwhile, or ps does not answer; nothing "+
			"was started", consumer) // read again now that they are watched: one that ended before would not be reported
	}
	out := subscribeOut()
	var gone <-chan struct{}
	var push func(event) error
	switch {
	case args.rewake != nil:
		gone, push = args.rewake.end, args.rewake.push
	case kept == nil:
		gone = subscribeClosed(out)
	default: // it writes nothing: only a push that fails, or its consumer's end, ends it
		push = kept.push(target, kept.log(who, args.Generation))
	}
	l := newListener(MineLanes([]string{who}), &mineFollow{panes: []string{who}}, args.JSON, out, gone)
	l.served, l.watch.mine.rebound, l.push = served, l.farMoved, push
	atStop(l.far.unmark)
	if args.rewake != nil {
		if err := args.rewake.up(l, who); err != nil {
			return 0, err
		}
		defer args.rewake.done()
	}
	if err := mark.write(marker); err != nil { // from now on it is an armed wait
		return 0, Fail("%s", osErrorText(err))
	}
	if args.rewake != nil {
		args.rewake.armed = true
		os.Remove(unarmedStamp(who)) // why it could not is news again
	}
	up()
	if args.CodexThread != "" && lost != "" && lost != args.CodexThread {
		telling = make(chan struct{})
		go func() {
			defer close(telling)
			tellReplacedThread(who, lost, args.Generation, enough)
		}()
	}
	code, err := l.run()
	over.Store(err == nil && code == 0)
	return code, err
}

// listener is one running `lane subscribe --mine`.
type listener struct {
	watch  *Watch
	json   bool
	out    io.Writer
	push   func(e event) error // hands an event over instead of out: nil once its reader has it
	mark   string              // this run's mark: what tells its resync and end lines from another run's
	heard  map[string]*heard
	far    *farLanes       // the caller's lanes on other machines, by machine
	there  *streamThere    // set in a stream's far end: its lines go to the machine that follows it
	gone   <-chan struct{} // closed once its reader is gone
	served <-chan struct{} // closed once its consumer, or the caller's pane or harness, is
	failed error           // the write that failed
}

func newListener(lanes []string, mine *mineFollow, asJSON bool, out io.Writer, gone <-chan struct{}) *listener {
	watch := NewWatch(lanes, 0, Caller)
	mine.adopted = map[string]bool{}
	watch.mine = mine
	l := &listener{watch: watch, json: asJSON, out: out, gone: gone,
		mark:  strconv.FormatInt(laneNow().UnixMilli(), 36) + "-" + strconv.FormatInt(int64(os.Getpid()), 36),
		heard: map[string]*heard{}, far: &farLanes{peers: map[string]*farPeer{}, marks: map[string]bool{},
			wake: watch.waker.Set}}
	return l
}

// over is whether nobody gets its lines any more.
func (l *listener) over() bool {
	select {
	case <-l.gone:
		return true
	case <-l.served:
		return true
	default:
		return l.failed != nil
	}
}

// ended is the exit of a listener whose reader or consumer is gone: 0 when it closed the stream, 1 for another failed write.
func (l *listener) ended() (int, error) {
	if l.failed != nil && !isBrokenPipe(l.failed) {
		return 0, Fail("its line could not be written (%s): stopped; the event is told again at the next start",
			osErrorText(l.failed))
	}
	return 0, nil
}

func (l *listener) run() (int, error) {
	w := l.watch
	defer w.held.Close()
	defer w.held.CloseFiles()
	defer l.endFar()
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-l.gone:
			w.waker.Set()
		case <-l.served:
			w.waker.Set()
		case <-done:
		}
	}()
	tick := min(WatchTickS, MineBackstopS)
	bus, first, polled := true, true, false
	for {
		if l.over() { // before its lanes are read again, and a place kept for one
			return l.ended()
		}
		w.refreshMine()
		local := w.groups()
		w.notes = nil
		if l.there != nil {
			l.there.follows(local)
		} else {
			l.followFar()
			if !first { // the first round's after its first line: a stream that ended at once is told after it (#625)
				l.drainFar()
			}
		}
		if len(w.Lanes) == 0 {
			if l.there == nil {
				l.emit(l.endEvent())
			}
			return l.ended()
		}
		for lane, h := range l.heard {
			if !contains(local, lane) {
				delete(l.heard, lane)
			} else if h.generation != generationOf(StartRecord(lane)) { // another lane of that name since the last round
				delete(l.heard, lane)
				delete(w.trackers, lane)
				w.mine.adopted[lane] = true
			}
		}
		var trackers []*Tracker
		for _, lane := range local {
			tracker, err := l.track(lane)
			if err != nil {
				return 0, err
			}
			trackers = append(trackers, tracker)
		}
		if first {
			for _, tracker := range trackers {
				l.resync(tracker)
			}
			if len(trackers) == 0 { // no lane to say it runs with, until a stream or a new lane does
				l.emit(l.readyEvent())
			}
			if l.there == nil {
				l.drainFar()
			}
			first = false
		}
		if l.over() {
			return l.ended()
		}
		seen := w.signature(local)
		w.held.Paths = w.wakePaths(local)
		found, why, unavailable, err := FollowHere(trackers, laneNow().Add(seconds(SubscribeRoundS)),
			func() bool { return l.moved(local, &seen) }, &tick, bus, w.held)
		if err != nil {
			return 0, err
		}
		if unavailable != "" && len(trackers) > 0 && !polled {
			for _, lane := range local {
				Log(StatePath(lane, ".log"), fmt.Sprintf("subscribe: no events (%s); polled every %s s", unavailable,
					jsonvalue.FormatG(WatchPollS)))
			}
		}
		polled = unavailable != ""
		bus = why != "the lane pane kept moving" // polled for one round
		for _, item := range found {
			l.tell(item.Tracker, item.Verdict)
		}
	}
}

// moved is whether a follow starts over: the reader is gone, or a lane was started, closed or sent to (as Watch.rounds
// judges it).
func (l *listener) moved(local []string, seen *string) bool {
	w := l.watch
	if l.there == nil {
		l.drainFar()
	}
	if l.over() || w.mineMoved() {
		return true
	}
	now := w.signature(local)
	if now == *seen {
		return false
	}
	*seen = now
	if !equalStrings(w.groups(), local) {
		return true
	}
	for _, lane := range local {
		if w.key(lane) != w.keys[lane] {
			return true
		}
	}
	return false
}

// track is lane's tracker as the watch keeps it. When a send replaced it, what the one before had not told yet is told
// first: the new send's own baseline would hide it. Each counts the lane's checkpoints from the last one told.
func (l *listener) track(lane string) (*Tracker, error) {
	w := l.watch
	old, view := w.trackers[lane], w.views[lane]
	tracker, err := w.tracker(lane)
	if err != nil || tracker == old {
		return tracker, err
	}
	if old != nil && l.heard[lane] != nil {
		l.files(old, view)
	}
	h := l.heard[lane]
	if h == nil {
		ArmLive(lane)
		if l.there != nil {
			h = l.there.heardOf(lane, tracker, w.views[lane])
		} else {
			h = readHeard(lane, w.Who, tracker, w.views[lane])
		}
		l.heard[lane] = h
		if !w.mine.adopted[lane] {
			recentHold(tracker, w.views[lane].Marker(), laneNow())
		}
		Log(StatePath(lane, ".log"), fmt.Sprintf("subscribe: listening pid=%d", os.Getpid()))
	}
	h.send = ""
	if view := w.views[lane]; view.Assigned() {
		h.send = view.sendIDText() + jsonvalue.Str(view.RecordSent())
	}
	h.count(tracker)
	tracker.Told = func(verdict Verdict) bool {
		if stateOutcome(verdict.Kind) && closedBy(lane, w.Who) {
			return true // its caller is closing it: nothing to tell, unless that close fails (judged again at the backstop)
		}
		return h.told(tracker, verdict)
	}
	return tracker, nil
}

// beforeTell runs as tell is about to tell a state of lane (a seam: a close that starts between the judgement and its
// telling).
var beforeTell = func(string, Verdict) {}

// stateOutcome is whether an outcome is told of the lane's state, not of its files (a result, a checkpoint): what a close
// of the lane makes moot.
func stateOutcome(kind Outcome) bool { return kind != OutcomeResult && kind != OutcomeCheckpoint }

// tell writes what ended a follow for one lane, then moves its cursor and its tracker on: every checkpoint and result
// its files hold, or its state. A state judged by a send that is no longer the lane's is dropped, as a watch does.
func (l *listener) tell(tracker *Tracker, verdict Verdict) {
	w := l.watch
	lane := tracker.Lane
	tracker.Fresh = true // judged again at once: what this outcome hid
	if verdict.Kind == OutcomeResult || verdict.Kind == OutcomeCheckpoint {
		l.files(tracker, w.views[lane])
		return
	}
	if l.over() || w.key(lane) != w.keys[lane] {
		return
	}
	h := l.heard[lane]
	if record := StartRecord(lane); record == nil || generationOf(record) != h.generation {
		return // closed, or started again, since it was judged (#604): its tracker goes with it
	}
	beforeTell(lane, verdict)
	if closedBy(lane, w.Who) {
		// being closed by its caller (#604): its next command would fail. Judge marked a once-per-send outcome reported as
		// it returned it, so that mark is taken back: told if that close fails, as Told holds it back meanwhile.
		delete(tracker.Reported, string(verdict.Kind))
		return
	}
	// the watch's own report of it: its words, its record and cursor staged, a quota error's marker set
	reported := w.localEvents([]Found{{tracker, verdict}})[0].message
	w.told, w.order = nil, nil
	kind, text, next := stateText(tracker, verdict, reported)
	key := h.key(verdict)
	_, digest, _ := strings.Cut(key, ":")
	if h.Telling != key { // its number, held for it before its line: told again after a kill, it keeps it
		if h.Telling != "" { // another state's, its telling cut short: that number may have been read
			h.States++
		}
		h.Telling = key
		h.save()
	}
	if !l.emit(event{ID: h.id(kind, fmt.Sprintf("s%d-%s", h.States+1, digest)), Kind: kind, Lane: lane, Text: text,
		Next: next}) {
		Delivery = nil
		return
	}
	l.deliver(lane) // the records others read first: killed here, the place is behind them, never ahead
	h.States, h.Telling, h.Standing = h.States+1, "", ""
	if !Once[verdict.Kind] { // a once-per-send outcome is the cursor's to hold back (Tracker.Reported)
		h.Standing = key
	}
	h.save()
}

// files tells what the lane's files hold past the cursor: each checkpoint, then the result.
func (l *listener) files(tracker *Tracker, view *View) {
	h := l.heard[tracker.Lane]
	logged := LoggedCheckpoints(tracker.Lane)
	for index := min(h.Log, len(logged)); index < len(logged) && !l.over(); index++ {
		row := logged[index]
		kind, text := checkpointEvent(row)
		if !l.emit(event{ID: h.id(kind, strconv.Itoa(index+1)), Kind: kind, Lane: tracker.Lane, Text: text,
			Next: Tool + " checkpoints " + tracker.Lane}) {
			return
		}
		h.Log = index + 1
		h.count(tracker)
		var at any
		if row.Time != nil {
			at = Epoch(*row.Time)
		}
		l.commit(view, "checkpoint", jsonvalue.NewObject("via", "subscribe", "state", strOrNone(tracker.State),
			"reported", copySet(tracker.Reported), "checkpoints", tracker.Spec, "kinds", []any{row.Kind},
			"checkpoint_t", at, "texts", []any{DecisionText(row.Text, row.Kind)}))
		h.save() // after the caller's cursor: killed in between, the place catches up with it (readHeard)
	}
	line, sha := freshOf(tracker) // the line and the digest of one read: the cursor never holds a content not told
	if line == "" || CallerDelivered(tracker.Marker, sha) || l.over() {
		return
	}
	if !l.emit(event{ID: h.id("result", resultMark(view, sha)), Kind: "result", Lane: tracker.Lane,
		Text: fmt.Sprintf("%s (lane %s)", line, orDefault(tracker.State, "unknown")),
		Next: Tool + " result " + tracker.Lane}) {
		return
	}
	tracker.Marker.Set("delivered", jsonvalue.NewObject("sha256", sha, "line", line, "state", strOrNone(tracker.State)))
	tracker.ResultUnsettled = ResultUnsettledOf(tracker.Marker)
	l.commit(view, "result", jsonvalue.NewObject("via", "subscribe", "state", strOrNone(tracker.State), "line", line,
		"sha256", sha, "file", tracker.Path, "reported", copySet(tracker.Reported), "checkpoints", tracker.Spec))
}

// freshOf is the result file's RESULT: line and digest, read once ("" for none, or none of the tracker's send).
func freshOf(tracker *Tracker) (string, string) {
	if tracker.Path == "" {
		return "", ""
	}
	line, sha := ReadResult(tracker.Path)
	if BeforeSend(tracker.Marker, sha) {
		return "", ""
	}
	return line, sha
}

// commit moves the caller's cursor of view on, its event's line written.
func (l *listener) commit(view *View, kind string, fields *jsonvalue.Object) {
	if view == nil {
		return
	}
	Stage(view, kind, fields)
	l.deliver(view.Target)
}

// deliver commits what was staged of lane, its event's line written: in a stream's far end the caller's cursor goes back to its
// machine.
func (l *listener) deliver(lane string) {
	commitDelivery(true, false)
	if l.there != nil {
		l.there.delivered(lane)
	}
}

// resync says where a lane stands at the listener's start, from its records and its pane now: `seen` when the caller was
// told all of it and nothing of it waits for the caller: a dialog, an ended agent or an idle lane that owes a result
// does, told or not (it may be another one than the one told), and so does a settled lane whose outcome is still to be
// told.
func (l *listener) resync(tracker *Tracker) {
	if l.over() {
		return
	}
	lane := tracker.Lane
	tracker.Refresh()
	state, next := orDefault(tracker.State, "unknown"), Tool+" status"
	waits := false
	switch {
	case tracker.State == "blocked":
		waits, next = true, Tool+" read "+lane
		if tracker.Note != "" {
			state += " on " + jsonvalue.Quote(cut(tracker.Note, 120))
		}
	case tracker.Error == "agent_not_found" && closedBy(lane, l.watch.Who):
		state = "being closed by you" // gone is told if that close fails, as while the listener runs (track)
	case tracker.Error == "agent_not_found":
		waits, state, next = true, "no agent in its pane", Tool+" close "+lane
	case tracker.Error != "":
		state = "unknown (" + tracker.Error + ")"
	}
	logged := len(LoggedCheckpoints(lane))
	untold := max(0, logged-l.heard[lane].Log)
	if untold > 0 && !waits {
		next = Tool + " checkpoints " + lane
	}
	result := "none"
	line, sha := freshOf(tracker)
	if line != "" {
		result = cut(line, 120)
		if !CallerDelivered(tracker.Marker, sha) {
			waits, result, next = true, result+" (not told yet)", Tool+" result "+lane
		}
	}
	owes := line == "" && tracker.Path != "" && tracker.Owed &&
		(!tracker.Listening || PendingConsultation(lane, tracker.Path))
	if !waits && contains(SettledStates, tracker.State) && (owes || tracker.Hold != nil || tracker.outcomeDue()) {
		if waits = true; untold == 0 { // else what the lane recorded is read first
			next = Tool + " read " + lane
		}
	}
	l.emit(event{ID: l.heard[lane].id("resync", l.mark), Kind: "resync", Lane: lane, Seen: !waits && untold == 0,
		Text: fmt.Sprintf("%s; result: %s; checkpoints: %d, %d not told yet", state, result, logged, untold), Next: next})
}

// outcomeDue is whether the tracker's next judgement tells a settled lane's outcome (a checkpoint or a result is counted
// apart), judged on a copy: the tracker still tells it.
func (t *Tracker) outcomeDue() bool {
	probe := *t
	probe.Reported = copySet(t.Reported)
	verdict := probe.Judge(nil)
	return verdict.Ends && heldBack[verdict.Kind]
}

// endEvent is a listener's last line: none of the caller's lanes is open.
func (l *listener) endEvent() event {
	return event{ID: eventID("mine", shortDigest(Caller), "end", l.mark), Kind: "end",
		Text: "none of your lanes is open: nothing left to listen to; start it again after your next lane start",
		Next: Tool + " subscribe --mine"}
}

// readyEvent is the first line of a listener that starts with none of the caller's lanes on this machine: it runs, and
// counts as an armed wait for those started here from now on.
func (l *listener) readyEvent() event {
	return event{ID: eventID("mine", shortDigest(Caller), "ready", l.mark), Kind: "ready", Seen: true,
		Text: "listening; none of your lanes is on this machine yet", Next: Tool + " status"}
}

// emit writes event's line, whole, with one write: whether its reader has it.
func (l *listener) emit(e event) bool {
	if l.over() {
		return false
	}
	if l.there != nil {
		return l.there.tell(e)
	}
	if l.push != nil {
		l.failed = l.push(e)
		return l.failed == nil
	}
	if _, err := l.out.Write([]byte(e.Line(l.json))); err != nil {
		l.failed = err
		return false
	}
	return true
}

// HeardPrefix names, in a lane's .meta directory, what a caller's listener told it of the lane beyond its cursor.
const HeardPrefix = "heard-"

// heard is a caller's place in one lane's events, kept across its listeners and the lane's sends (the caller's cursor
// starts over with each send, and a lane never sent to has none): the checkpoints told, how many states were told, the
// one whose number is held while it is told (Telling) and the dialog or ended agent still standing. It is written after
// the caller's cursor, so it may be behind it, never ahead.
type heard struct {
	lane, generation, path string
	send                   string // the send the lane works on: the same dialog in the next one is another
	Log, States            int
	Telling, Standing      string
	keep                   func(place *jsonvalue.Object) // keeps it elsewhere than at path (a stream's far end)
}

// readHeard is who's place in lane: as its last listener left it, or for a first one the checkpoint baseline tracker has
// (kept at once: a send before the next start would move the record's). A wait or watch may have told more since.
func readHeard(lane, who string, tracker *Tracker, view *View) *heard {
	h := &heard{lane: lane, path: heardPath(lane, who)}
	h.read(readJSON(h.path), tracker, view)
	return h
}

// read takes the place kept (nil for none) as this listener's start.
func (h *heard) read(kept *jsonvalue.Object, tracker *Tracker, view *View) {
	record := StartRecord(h.lane)
	if record == nil { // closed meanwhile: no place to keep
		return
	}
	h.generation = generationOf(record)
	told := func() int { // the checkpoints tracker does not count as news
		news := CheckpointNews(tracker.Spec)
		texts, _ := jsonvalue.List(news.Value("texts"))
		log, _ := jsonvalue.Int(news.Value("log"))
		return max(0, int(log)-len(texts))
	}
	if kept == nil || kept.Str("generation") != h.generation {
		h.Log = told()
		h.save()
		return
	}
	number := func(key string) int {
		value, _ := jsonvalue.Int(kept.Value(key))
		return max(0, int(value))
	}
	h.Log, h.States = number("log"), number("states")
	h.Telling, h.Standing = kept.Str("telling"), kept.Str("standing")
	if view != nil && view.CurrentCursor() || AdviseLane(h.lane) {
		if since := told(); since > h.Log {
			h.Log = since
			h.save() // kept: the next send starts the cursor over
		}
	}
}

// save keeps the caller's place, never in the directory of a lane closed (or started again) meanwhile.
func (h *heard) save() {
	record := StartRecord(h.lane)
	if h.path == "" && h.keep == nil || record == nil || generationOf(record) != h.generation {
		return
	}
	data := jsonvalue.NewObject("generation", h.generation, "log", h.Log, "standing", h.Standing, "states", h.States,
		"telling", h.Telling)
	if h.keep != nil {
		h.keep(data)
		return
	}
	if err := shared.WritePrivate(h.path, []byte(jsonvalue.Dump(data)), true); err != nil {
		Log(StatePath(h.lane, ".log"), "subscribe: the caller's place was not kept: "+osErrorText(err))
	}
}

// count makes tracker's news the checkpoints after the last one told.
func (h *heard) count(tracker *Tracker) {
	tracker.Spec = merge(tracker.Spec, jsonvalue.NewObject("lane", h.lane, "log", h.Log, "lines", 0))
}

// told is whether verdict is the state the caller was told and that stands since; a lane seen out of it is told of it
// again the next time, and one seen out of a state whose telling was cut short leaves that number to it.
func (h *heard) told(tracker *Tracker, verdict Verdict) bool {
	moved := false
	if h.Standing != "" && left(tracker, h.Standing) {
		h.Standing, moved = "", true
	}
	if h.Telling != "" && left(tracker, h.Telling) {
		h.States, h.Telling, moved = h.States+1, "", true
	}
	if moved {
		h.save()
	}
	return h.Standing != "" && h.Standing == h.key(verdict)
}

// id is the lane's event of kind numbered (or digested) seq.
func (h *heard) id(kind, seq string) string { return eventID(h.lane, h.generation, kind, seq) }

// key is what a state is known by: its outcome, then the digest of the outcome, its words and the send it came in (a
// second dialog, or the same one in the next send, is another, and so is a second outcome with the same words).
func (h *heard) key(verdict Verdict) string {
	return string(verdict.Kind) + ":" + shortDigest(string(verdict.Kind), verdict.Detail, h.send)
}

// left is whether the lane was seen out of the state standing: at work, or settled after a dialog; its agent back
// after it was gone. An unknown or unanswered state says nothing.
func left(tracker *Tracker, standing string) bool {
	switch Outcome(strings.SplitN(standing, ":", 2)[0]) {
	case OutcomeBlocked:
		return tracker.State == "working" || contains(SettledStates, tracker.State)
	case OutcomeGone:
		return tracker.State != "" && tracker.State != "unknown" && tracker.Error == ""
	}
	return tracker.State == "working"
}
