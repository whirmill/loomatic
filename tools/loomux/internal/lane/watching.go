package lane

// `lane watch`: the wait on several lanes (watching.py).

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
)

// WatchName is how a watch's messages begin: "Herdr watch" or "Rex watch" for `lane` on Herdr or Rex, "lane watch"
// for `lane` with no backend chosen.
func WatchName() string {
	if LauncherBackend == "" {
		return "lane watch"
	}
	return LauncherLabel() + " watch"
}

// WatchSpec is what a watch judges a lane by: its assignment record as this caller sees it (view nil: no send, no
// result file).
func WatchSpec(lane string, view *View) *jsonvalue.Object {
	marker := jsonvalue.NewObject("time", 0.0)
	file := ""
	if view != nil {
		marker = view.Marker()
		file = view.ResultPath()
	}
	spec, _ := marker.Value("checkpoints").(*jsonvalue.Object)
	delivered, _ := marker.Value("delivered").(*jsonvalue.Object)
	kept := jsonvalue.NewObject()
	for _, key := range []string{"time", "assigned", "answered", "at_send"} {
		if marker.Has(key) {
			kept.Set(key, marker.Value(key))
		}
	}
	if delivered.Len() > 0 {
		kept.Set("delivered", delivered)
	}
	kept.Set("reported", sortedStrings(ReportedOf(marker)))
	checkpoints := any(spec)
	if spec == nil {
		checkpoints = jsonvalue.NewObject("lane", lane, "file", nil, "pattern", CheckpointPat, "log", 0, "lines", 0)
	}
	baseline := spec == nil
	if AdviseLane(lane) { // every checkpoint after those this caller was told, sent to or not (#470)
		who := Caller
		if view != nil {
			who = view.Who
		}
		checkpoints, baseline = AdviseSpec(lane, who), false
	}
	return jsonvalue.NewObject("lane", lane, "file", strOrNone(file), "marker", kept,
		"result_unsettled", ResultUnsettledOf(marker), "checkpoints", checkpoints, "baseline", baseline,
		"notice", true)
}

// SpecTracker is a watch's tracker of one lane on this machine: a result delivered before is complete, not news, and
// an idle lane is owed nothing before its first send; with no baseline from a send, the checkpoints there now are
// the baseline.
func SpecTracker(spec *jsonvalue.Object) (*Tracker, error) {
	given, _ := spec.Value("marker").(*jsonvalue.Object)
	marker := jsonvalue.NewObject("time", 0.0)
	if given.Len() > 0 {
		marker = given.Copy()
	}
	marker.Set("checkpoints", spec.Value("checkpoints"))
	var unsettled bool
	if spec.Has("result_unsettled") {
		unsettled = jsonvalue.Truthy(spec.Value("result_unsettled"))
	} else {
		unsettled = ResultUnsettledOf(marker)
	}
	path := ""
	if spec.Truthy("file") {
		path = expandUser(jsonvalue.Str(spec.Value("file")))
	}
	lane := jsonvalue.Str(spec.Value("lane"))
	options := TrackerOptions{NotOwed: !jsonvalue.Truthy(given.Value("time")), Notice: spec.Truthy("notice"),
		ResultUnsettled: &unsettled, QuietS: numberOf(spec.Value("quiet_s")), IdleS: numberOf(spec.Value("idle_s")),
		Listening: AdviseLane(lane)}
	tracker, err := NewTracker(lane, path, marker, options)
	if err != nil {
		return nil, err
	}
	if spec.Truthy("baseline") {
		tracker.Baseline()
	}
	return tracker, nil
}

// AdviseLane is whether lane is an advisor lane this machine runs (class advise in its start record here, #470).
func AdviseLane(lane string) bool {
	return LaneName.MatchString(lane) && AdviseRecord(StartRecord(lane))
}

// numberOf is a JSON number as a float (nil for anything else, a bool included).
func numberOf(value any) *float64 {
	if _, isBool := value.(bool); isBool || value == nil {
		return nil
	}
	number, ok := jsonvalue.Float(value)
	if !ok {
		return nil
	}
	return &number
}

// Epoch is a checkpoint's lane-side time when it is a finite Unix epoch, else nil.
func Epoch(value any) any {
	number := numberOf(value)
	if number == nil || math.IsInf(*number, 0) || math.IsNaN(*number) {
		return nil
	}
	return *number
}

// FollowHere follows this machine's lanes until one ends: on the event bus (FollowEvents, on the held subscription
// when given), else by polling them every WatchPollS. Returns (the lanes that ended, why it stopped otherwise, why
// the event bus was not used).
func FollowHere(trackers []*Tracker, deadline time.Time, stop func() bool, tick *float64, bus bool,
	held *Held) ([]Found, string, string, error) {
	unavailable := ""
	names := map[string]bool{}
	name := ""
	for _, tracker := range trackers {
		names[tracker.Backend] = true
		name = tracker.Backend
	}
	reason := "lanes on more than one multiplexer (Herdr and Rex)"
	if len(names) == 1 {
		reason = Named(name).EventsUnavailableReason()
	}
	if bus && reason == "" {
		found, why, err := FollowEvents(trackers, deadline, FollowOptions{Stop: stop, Tick: tick, Held: held})
		if err == nil {
			return found, why, "", nil
		}
		if !eventsUnavailable(err) {
			return nil, "", "", err
		}
		unavailable = errText(err)
	} else if bus {
		unavailable = reason
	}
	var waker *provider.Waker
	if held != nil {
		held.Close()      // polled: no stream
		held.CloseFiles() // nor file wake: the poll judges every lane each WatchPollS
		waker = held.Waker
	}
	step := tick
	if waker == nil && held != nil {
		step = held.Tick(tick)
	}
	pause := WatchPollS
	if step != nil && *step != 0 {
		pause = *step
	}
	for {
		now := laneNow()
		for _, tracker := range trackers {
			tracker.Refresh()
		}
		var found []Found
		for _, tracker := range trackers {
			if verdict := tracker.Judge(&now); verdict.Ends {
				found = append(found, Found{tracker, verdict})
			}
		}
		if len(found) > 0 {
			return reconcile(trackers, found, &now), "", unavailable, nil
		}
		left := deadline.Sub(laneNow())
		if left <= 0 {
			return nil, "timeout", unavailable, nil
		}
		end := laneNow().Add(min(left, seconds(WatchPollS)))
		for laneNow().Before(end) {
			if stop != nil && stop() {
				return nil, "stopped", unavailable, nil
			}
			wait := max(0, min(end.Sub(laneNow()), seconds(pause)))
			if waker != nil {
				wakerWait(waker, wait)
			} else {
				laneSleep(wait)
			}
		}
	}
}

// told is one outcome a watch reports: (lane, kind, state, summary line).
type told struct{ lane, kind, state, line string }

// Watch is `lane watch`: the lanes, where each runs, and what the caller is told about them. It ends at the first
// wake that finds an outcome, whatever its kind: that wake's outcomes (every other lane judged once more with it),
// with a summary and one re-arm line.
type Watch struct {
	Lanes    []string
	Who      string
	views    map[string]*View
	Minutes  float64
	deadline time.Time
	notes    []string
	dropped  map[string]bool
	trackers map[string]*Tracker
	keys     map[string]string // each tracker's send (SendKey)
	waker    *provider.Waker
	held     *Held
	told     []told
	Lines    map[string]string
	order    []string    // Lines' keys in the order they were first told (a Python dict's)
	mine     *mineFollow // a --mine watch's: the caller's lanes, joined and dropped while it runs (#444)
}

// watchLineOrder is WatchLines' keys in insertion order (WatchLanes sets both).
var watchLineOrder []string

// NewWatch is a watch of lanes for minutes, judged by who's cursors.
func NewWatch(lanes []string, minutes float64, who string) *Watch {
	waker := provider.NewWaker()
	unwoken := 2.0
	return &Watch{Lanes: unique(lanes), Who: who, views: map[string]*View{}, Minutes: minutes,
		deadline: laneNow().Add(seconds(minutes * 60)), dropped: map[string]bool{}, trackers: map[string]*Tracker{},
		keys: map[string]string{}, waker: waker, held: &Held{Waker: waker, UnwokenTick: &unwoken}, Lines: map[string]string{}}
}

// unique is list(dict.fromkeys(items)).
func unique(items []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, item := range items {
		if !seen[item] {
			seen[item] = true
			out = append(out, item)
		}
	}
	return out
}

// groups is the lanes still recorded here; lanes without a start record are dropped.
func (w *Watch) groups() []string {
	var local []string
	for _, lane := range w.Lanes {
		record := jsonvalue.NewObject()
		if exists(StatePath(lane, ".lane")) {
			record = LaneRecord(lane)
		}
		if record.Len() == 0 {
			if !w.dropped[lane] {
				w.dropped[lane] = true
				delete(w.trackers, lane)
				if w.mine != nil { // one of the caller's lanes, closed while it runs
					w.notes = append(w.notes, lane+": closed: dropped")
				} else {
					w.notes = append(w.notes, lane+": no start record here (closed, or never started here): dropped")
				}
			}
			continue
		}
		if record.Truthy("machine") {
			if !w.dropped[lane] {
				w.dropped[lane] = true
				w.notes = append(w.notes, fmt.Sprintf("%s: started on %s before forwarding (#220): watch it there; "+
					"dropped", lane, jsonvalue.Str(record.Value("machine"))))
			}
			continue
		}
		local = append(local, lane)
	}
	return local
}

// tracker is this machine's lane, followed across polls and events; a new send (or its submission's answer, or a
// failed send's restore) starts a new tracker. One started while the watch runs has the send's resume guard (#444):
// between Begin and Submit, or after an unconfirmed submission, the lane's settled screen is not its outcome; a first
// one too in a --mine watch's per-machine watch while that send is recent (recentHold).
func (w *Watch) tracker(lane string) (*Tracker, error) {
	tracker := w.trackers[lane]
	if key := w.key(lane); tracker == nil || w.keys[lane] != key {
		view := watchView(lane, w.Who, nil, false)
		w.views[lane] = view
		made, err := SpecTracker(WatchSpec(lane, view))
		if err != nil {
			return nil, err
		}
		if tracker != nil || (w.mine != nil && w.mine.adopted[lane]) {
			made.HoldSend(view.Marker(), laneNow())
		} else if Forwarded != nil && Forwarded.HoldSends {
			recentHold(made, view.Marker(), laneNow())
		}
		tracker = made
		w.trackers[lane], w.keys[lane] = tracker, SendKey(view.Record) // the send it judges, read once
	}
	return tracker, nil
}

// recentHold is the first tracker's resume guard of a --mine watch's per-machine watch (Envelope.HoldSends: it is
// started again whenever a lane there starts or closes, its trackers first ones, #444): a send made within
// SubmitMS+ResumeMS whose submission is unanswered (between Begin and Submit) or unconfirmed holds its lane as the
// tracker that saw the send would, never past that bound; an older send is judged at once. Any other watch judges a
// lane at its first look as it is.
func recentHold(tracker *Tracker, marker *jsonvalue.Object, now time.Time) {
	sent := floatOf(marker.Value("time"))
	if sent <= 0 {
		return
	}
	bound := time.Unix(0, int64(sent*1e9)).Add(time.Duration(SubmitMS+ResumeMS) * time.Millisecond)
	if !now.Before(bound) {
		return
	}
	tracker.HoldSend(marker, now)
	if tracker.Hold != nil && tracker.Hold.After(bound) {
		tracker.Hold = &bound
	}
}

// watchView is ViewOf as a watch's tracker reads it (a seam: a test sends to the lane between its two reads).
var watchView = ViewOf

// key is the lane's send as its record holds it now (SendKey; no provider call).
func (w *Watch) key(lane string) string {
	return SendKey(ViewOf(lane, DefaultCaller, nil, false).Record)
}

// watchEvent is one lane's outcome message, with its kind.
type watchEvent struct{ kind, message string }

// localEvents are this machine's lanes that ended: their reported outcomes and events.
func (w *Watch) localEvents(found []Found) []watchEvent {
	var events []watchEvent
	for _, item := range found {
		tracker, verdict := item.Tracker, item.Verdict
		news := tracker.News
		var counts *jsonvalue.Object
		if (verdict.Kind == OutcomeCheckpoint || verdict.Kind == OutcomeResult) && tracker.Spec != nil {
			logs, _ := jsonvalue.Int(news.Value("log"))
			lines, _ := jsonvalue.Int(news.Value("lines"))
			counts = tracker.Spec.Copy().Set("log", logs).Set("lines", lines)
		}
		var job *watchJob
		if verdict.Job != nil {
			job = &watchJob{verdict.Job.String(), verdict.Job.AgeS, tracker.IdleS(laneNow())}
		}
		texts, _ := jsonvalue.List(news.Value("texts"))
		events = append(events, w.event(tracker.Lane, "", tracker.Path, tracker.Marker, verdict, tracker.State,
			orList(texts), job, copySet(tracker.Reported), counts, news.Value("kinds"), news.Value("checkpoint_t")))
	}
	return events
}

// watchJob is a job notice's (job, age_s, idle_s).
type watchJob struct {
	text string
	age  float64
	idle *float64
}

// event is what the caller reads about one lane's outcome, staged for its record and cursor.
func (w *Watch) event(lane, label, file string, marker *jsonvalue.Object, verdict Verdict, state string, texts []any,
	job *watchJob, reported map[string]bool, checkpoints *jsonvalue.Object, kinds, checkpointT any) watchEvent {
	kind, message := w.message(lane, label, file, verdict, state, texts, job)
	spent := jsonvalue.NewObject()
	if kind == "failed" {
		more, fields := QuotaOnFailure(lane, verdict.Detail, "watch")
		message += more
		if fields != nil {
			spent = fields
		}
	}
	if _, ok := w.Lines[lane]; !ok {
		w.order = append(w.order, lane)
	}
	w.Lines[lane] = message
	w.told = append(w.told, told{lane, kind, state, summaryLine(lane, label, kind, verdict, state)})
	fields := jsonvalue.NewObject("via", "watch", "state", strOrNone(state), "machine", strOrNone(label),
		"reported", nilSet(reported), "checkpoints", nilObject(checkpoints))
	if kind == "checkpoint" {
		var given []any
		if items, ok := kinds.([]any); ok {
			for _, item := range items {
				given = append(given, jsonvalue.Str(item))
			}
		}
		fields.Set("kinds", orNilList(given)).Set("checkpoint_t", Epoch(checkpointT))
	}
	switch kind {
	case "result":
		sha := any(nil)
		if label == "" && file != "" {
			sha = strOrNone(Digest(file))
		}
		fields.Set("line", verdict.Detail).Set("sha256", sha).Set("file", strOrNone(file))
	case "checkpoint":
		fields.Set("texts", texts)
	case "failed", "quiet":
		fields.Set("line", verdict.Detail)
		fields.Update(spent)
	case "idle-on-job":
		var text, age, idle any
		if job != nil {
			text, age = job.text, job.age
			if job.idle != nil {
				idle = *job.idle
			}
		}
		fields.Set("job", text).Set("age_s", age).Set("idle_s", idle)
	}
	if view := w.views[lane]; label == "" && view != nil {
		staged := kind
		if kind == "idle-on-job" {
			staged = "job"
		}
		Stage(view, staged, fields)
	}
	return watchEvent{kind, message}
}

// orNilList is `list or None`.
func orNilList(items []any) any {
	if len(items) == 0 {
		return nil
	}
	return items
}

// message is what the coordinator reads about one lane's outcome.
func (w *Watch) message(lane, label, file string, verdict Verdict, state string, texts []any,
	job *watchJob) (string, string) {
	where := ""
	if label != "" {
		where = " on " + label
	}
	name, _ := LaneBackendName(lane)
	mux := Named(name).Label()
	tool := Tool
	unknown := orDefault(state, "unknown")
	kind := string(verdict.Kind)
	switch verdict.Kind {
	case OutcomeResult:
		message := fmt.Sprintf("%s lane %s: %s%s ends with %s (lane %s). %s", mux, lane, orDefault(file, "."), where,
			jsonvalue.Quote(cut(verdict.Detail, 160)), unknown, ResultStep(lane, verdict.Detail, false))
		if len(texts) > 0 {
			message += fmt.Sprintf(" Checkpoints since the send: %s.", CheckpointText(lane, texts))
		}
		return kind, message
	case OutcomeCheckpoint:
		return kind, fmt.Sprintf("%s lane %s%s: CHECKPOINT %s (still %s).", mux, lane, where, CheckpointText(lane, texts),
			unknown)
	case OutcomeBlocked:
		dialog := ""
		if verdict.Detail != "" && verdict.Detail != "blocked" {
			dialog = fmt.Sprintf(" The dialog says: %s.", jsonvalue.Quote(cut(verdict.Detail, 300)))
		}
		return kind, fmt.Sprintf("%s lane %s%s is blocked (a dialog or question):%s read it in full (%s read %s): "+
			"%s. It ends every watch until then.", mux, lane, where, dialog, tool, lane, DialogRule)
	case OutcomeGone:
		return kind, fmt.Sprintf("%s lane %s%s: no agent in its pane (its harness exited or the pane closed): read "+
			"its result, then %s close %s.", mux, lane, where, tool, lane)
	case OutcomeFailed:
		before := ""
		if file != "" {
			before = fmt.Sprintf(" before %s ended with a RESULT: line", file)
		}
		return kind, fmt.Sprintf("%s lane %s%s settled on a harness error%s: %s. Read its pane first (%s read %s); "+
			"fix the cause or report it, then send again.", mux, lane, where, before,
			jsonvalue.Quote(cut(verdict.Detail, 200)), tool, lane)
	case OutcomeIdleOnJob:
		text, age, idle := "None", 0.0, 0.0
		if job != nil {
			text, age = job.text, job.age
			if job.idle != nil {
				idle = *job.idle
			}
		}
		missing := "without settling"
		if file != "" {
			missing = "without a RESULT: line in " + file
		}
		return kind, fmt.Sprintf("%s lane %s%s: JOB NOTICE: %s for %.0f min on its own background job %s, running "+
			"%.0f min, %s. Not settled, reported once per send: read its pane (%s read %s); if it still needs that "+
			"job, re-arm; if it waits on nothing (a stray watcher or dev server), answer or tell it to stop the job.",
			mux, lane, where, orDefault(state, "None"), idle/60, text, age/60, missing, tool, lane)
	case OutcomeSettled:
		if file != "" {
			return kind, fmt.Sprintf("%s lane %s%s settled: %s, with no background job of its own (its result in %s "+
				"was already delivered while it was working). Read its pane (%s read %s) or close it (%s close %s).",
				mux, lane, where, orDefault(state, "None"), file, tool, lane, tool, lane)
		}
		return kind, fmt.Sprintf("%s lane %s%s settled: %s, with no background job of its own (no result file to "+
			"check: it reports in its pane or checkpoints). Read its pane (%s read %s).", mux, lane, where,
			orDefault(state, "None"), tool, lane)
	}
	tail := ""
	if verdict.Detail != "" {
		tail = "; its screen ends with " + jsonvalue.Quote(cut(verdict.Detail, 200))
	}
	return kind, fmt.Sprintf("%s lane %s%s has been %s for %s min without a RESULT: line in %s and without a "+
		"background job of its own%s: read its pane (%s read %s).", mux, lane, where, orDefault(state, "None"),
		jsonvalue.FormatG(IdleGraceS/60), orDefault(file, "None"), tail, tool, lane)
}

// records are the files a lane's start, close or send changes: every lane's start record, each local lane's
// assignment record.
func (w *Watch) records(local []string) []string {
	paths := []string{}
	for _, lane := range w.Lanes {
		paths = append(paths, StatePath(lane, ".lane"))
	}
	for _, lane := range local {
		paths = append(paths, RecordFile(lane))
	}
	return paths
}

// wakePaths are what wakes a round to check its signature: the records, and each lane's directory (a close moves it
// to the archive, its records with it).
func (w *Watch) wakePaths(local []string) []string {
	paths := w.records(local)
	for _, lane := range w.Lanes {
		paths = append(paths, LaneDir(lane))
	}
	if w.mine != nil { // a lane started, forwarded or closed here (minePaths; mineMoved's backstop for a missed one)
		paths = append(paths, w.mine.paths...)
	}
	return paths
}

// signature is what changes when a lane is started, closed or sent to: its records' stats (nothing is read).
func (w *Watch) signature(local []string) string {
	var rows strings.Builder
	for _, path := range w.records(local) {
		stat := fileStat(nil)
		if path != "" {
			stat = statOf(path)
		}
		if stat == nil {
			rows.WriteString("None;")
			continue
		}
		fmt.Fprintf(&rows, "%d,%d,%d;", stat[0], stat[1], stat[2])
	}
	return rows.String()
}

// Run follows the lanes until the first event (one subscription and one file wake, held across rounds): (message,
// exit).
func (w *Watch) Run() (string, int, error) {
	defer w.held.Close()
	defer w.held.CloseFiles()
	return w.rounds()
}

func (w *Watch) rounds() (string, int, error) {
	bus := true
	tick := WatchTickS
	if w.mine != nil { // its look for lanes started or closed (mineMoved) comes no later than mineEvery: WatchTickS at most
		tick = min(tick, MineBackstopS)
	}
	for {
		if w.mine != nil {
			if w.refreshMine(); w.mine.switched {
				return "", 0, nil
			}
		}
		local := w.groups()
		if len(local) == 0 && w.mine != nil {
			return mineEmptyText(w.notes), 0, nil
		}
		if len(local) == 0 {
			return WatchName() + ": no recorded lane left to watch. " + strings.Join(w.notes, "; "), 0, nil
		}
		if !laneNow().Before(w.deadline) {
			message, code := w.timedOut()
			return message, code, nil
		}
		var trackers []*Tracker
		for _, lane := range local {
			tracker, err := w.tracker(lane)
			if err != nil {
				return "", 0, err
			}
			trackers = append(trackers, tracker)
		}
		seen := w.signature(local)
		w.held.Paths = w.wakePaths(local)
		changed := func() bool { // a lane closed or sent to (or, for --mine, started): start over
			if w.mine != nil && w.mineMoved() {
				return true
			}
			now := w.signature(local)
			if now == seen {
				return false
			}
			seen = now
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
		found, why, unavailable, err := FollowHere(trackers, w.deadline, changed, &tick, bus, w.held)
		if err != nil {
			return "", 0, err
		}
		if unavailable != "" && bus {
			bus = false
			for _, lane := range local {
				name, _ := LaneBackendName(lane)
				Log(StatePath(lane, ".log"), fmt.Sprintf("watch: no %s events (%s); polling every %s s",
					Named(name).Label(), unavailable, jsonvalue.FormatG(WatchPollS)))
			}
		}
		if why == "the lane pane kept moving" {
			bus = false
			w.notes = append(w.notes, fmt.Sprintf("%s: %s; polled from then on", strings.Join(local, ", "), why))
		}
		for _, tracker := range trackers {
			if tracker.Error != "" && tracker.Error != "agent_not_found" && len(found) == 0 {
				w.notes = append(w.notes, tracker.Lane+": "+tracker.Error)
			}
		}
		if found = w.settled(found); len(found) > 0 {
			message, code := w.ended(w.localEvents(found))
			return message, code, nil
		}
		if why == "timeout" {
			message, code := w.timedOut()
			return message, code, nil
		}
	}
}

// watchClosing is what a watch's closing block re-arms, for watchArmed's check once its markers are gone (#444).
type watchClosing struct {
	rearm   []string          // the lanes its Re-arm line names
	line    bool              // whether its message has one Re-arm line of its own (a fan-out's: every group's)
	settled map[string]string // lane: the send (SendKey) of the settled outcome it delivers, lanes of this machine
	minutes float64
	gone    map[string]bool // a --mine watch's lanes their machine no longer records (their pointers here stay)
}

// closing is the running watch's closing block (Watch.ended, FanOutWatch), nil before it ends on an outcome.
var closing *watchClosing

// keysObject is keys as a JSON object (a trailer's "settled").
func keysObject(keys map[string]string) *jsonvalue.Object {
	lanes := make([]string, 0, len(keys))
	for lane := range keys {
		lanes = append(lanes, lane)
	}
	sort.Strings(lanes)
	object := jsonvalue.NewObject()
	for _, lane := range lanes {
		object.Set(lane, keys[lane])
	}
	return object
}

// sentWhileSettling re-arms, in message, every lane of the watch whose settled outcome it delivers and whose record
// holds a newer send now: a send --no-wait while the watch settled told the caller its Re-arm line names that lane
// (#444). Read once the watch's markers are gone: a send that read it settling changed its record before. A lane of
// another machine (a --mine watch's: its machine's watch judged it) moved when this machine forwarded it another send
// since (ForwardedSend, written before that send read the markers). A --mine watch's (mine: the caller's panes) re-arm
// is `lane watch --mine` again, naming those lanes and every lane of the caller's it never followed: started, or
// forwarded, after its last look (a send --no-wait to it said this watch carries on), but those it dropped as gone.
func (c *watchClosing) sentWhileSettling(message string, lanes []string, mine []string) string {
	if c == nil {
		return message
	}
	var moved []string
	for _, lane := range lanes {
		key, ok := c.settled[lane]
		if !ok {
			continue
		}
		if Pointer(lane) != nil {
			if now := ForwardedSend(lane); now != "" && now != sendIDOf(key) {
				moved = append(moved, lane)
				Log(StatePath(lane, ".log"), "watch: sent to while it delivered a settled outcome: re-armed")
			}
			continue
		}
		if now := ViewOf(lane, DefaultCaller, nil, false).Record; now != nil && SendKey(now) != key {
			moved = append(moved, lane)
			Log(StatePath(lane, ".log"), "watch: sent to while it delivered a settled outcome: re-armed")
		}
	}
	var started []string
	if mine != nil {
		for _, lane := range minus(MineLanes(mine), lanes) {
			if !c.gone[lane] { // dropped as gone there: never named again
				started = append(started, lane)
			}
		}
	}
	if len(moved) == 0 && len(started) == 0 {
		return message
	}
	named := map[string]bool{}
	for _, lane := range append(append([]string(nil), c.rearm...), moved...) {
		named[lane] = true
	}
	var names []string
	for _, lane := range lanes {
		if named[lane] {
			names = append(names, lane)
		}
	}
	names = append(names, started...)
	if ForwardResult != nil {
		ForwardResult.Set("rearm", stringsAny(names))
		for _, lane := range moved {
			delete(c.settled, lane)
		}
		ForwardResult.Set("settled", keysObject(c.settled))
	}
	line := fmt.Sprintf("Re-arm: %s watch %s --timeout-min %s", Tool, strings.Join(names, " "),
		jsonvalue.FormatG(c.minutes))
	if mine != nil {
		line = mineRearm(names, c.minutes)
	}
	if !c.line {
		return message + "\n" + line
	}
	shown := splitLines(message)
	for index := len(shown) - 1; index >= 0; index-- {
		if strings.HasPrefix(shown[index], "Re-arm:") {
			shown[index] = line
			return strings.Join(shown, "\n")
		}
	}
	return message + "\n" + line
}

// watchSettling, when set, marks the running watch's pid markers settling (on) or not (#444).
var watchSettling func(on bool)

// watchRelease, when set, removes the running watch's pid markers: a --mine watch over machines ending with no outcome
// (none of the caller's lanes open, or its deadline) follows no send from then on, while its machines' watches end
// (#444).
var watchRelease func()

// watchStopExit is a stopped watch's exit (a seam: a test runs the stop handler in process).
var watchStopExit = os.Exit

// parentPid is this process's parent (a seam): the watch a local child runs for.
var parentPid = os.Getppid

// localParentMarkers are, in a fan-out's local child (a watch over lanes here and on other machines runs this
// machine's lanes in one, its markers in its overlay), its parent watch's pid markers of lanes: the caller's, naming
// the parent. The child marks them settling too, before it re-checks the records: a send --no-wait to one of them
// reads them, never the child's (#444). A --mine parent's own marker too: a send reads it for any lane of the caller's.
func localParentMarkers(lanes []string) []string {
	if Forwarded == nil || !Forwarded.Local {
		return nil
	}
	parent := int64(parentPid())
	var found []string
	if mine, err := MineMarker(Caller); err == nil {
		if pid, ok := jsonvalue.Int(readJSON(mine).Value("pid")); ok && pid == parent {
			found = append(found, mine)
		}
	}
	for _, lane := range lanes {
		meta, err := LaneMeta(lane)
		if err != nil {
			continue
		}
		marker, err := WatchMarker(meta, Caller)
		if err != nil {
			continue
		}
		if pid, ok := jsonvalue.Int(readJSON(marker).Value("pid")); ok && pid == parent {
			found = append(found, marker)
		}
	}
	return found
}

// settled is what the watch delivers of found: it marks itself settling, then drops each lane whose record holds
// another send than the one its tracker judged (sent to, or restored, since: its next round follows that send). A
// send that read the mark unset changed its record before this check; one that reads it set says no wait covers it.
func (w *Watch) settled(found []Found) []Found {
	if len(found) == 0 {
		return found
	}
	if watchSettling != nil {
		watchSettling(true)
	}
	var kept []Found
	for _, item := range found {
		if w.key(item.Tracker.Lane) == w.keys[item.Tracker.Lane] {
			kept = append(kept, item)
		} else {
			Log(StatePath(item.Tracker.Lane, ".log"), fmt.Sprintf("watch: %s of the send before dropped: the record "+
				"changed", item.Verdict.Kind))
		}
	}
	if len(kept) == 0 && watchSettling != nil {
		watchSettling(false)
	}
	return kept
}

// summaryLine is one event in the watch's closing summary: the lane, its outcome and what to run.
func summaryLine(lane, label, kind string, verdict Verdict, state string) string {
	where := ""
	if label != "" {
		where = " on " + label
	}
	unknown := orDefault(state, "unknown")
	switch kind {
	case "result":
		return fmt.Sprintf("%s%s: result %s (lane %s): %s result %s", lane, where, jsonvalue.Quote(cut(verdict.Detail, 120)),
			unknown, Tool, lane)
	case "checkpoint":
		return fmt.Sprintf("%s%s: checkpoint (still %s)", lane, where, unknown)
	case "blocked", "quiet", "idle-on-job":
		shown := kind
		if kind == "idle-on-job" {
			shown = "job notice"
		}
		return fmt.Sprintf("%s%s: %s: %s read %s", lane, where, shown, Tool, lane)
	case "failed":
		return fmt.Sprintf("%s%s: failed %s: %s read %s", lane, where, jsonvalue.Quote(cut(verdict.Detail, 80)), Tool, lane)
	case "gone":
		return fmt.Sprintf("%s%s: gone: %s close %s", lane, where, Tool, lane)
	}
	return fmt.Sprintf("%s%s: settled (%s)", lane, where, unknown)
}

// ended is every event, then the closing block: the summary and the re-arm of every lane without an outcome that
// ends its work here.
func (w *Watch) ended(events []watchEvent) (string, int) {
	tail := ""
	if len(w.notes) > 0 {
		tail = " (" + strings.Join(w.notes, "; ") + ")"
	}
	var messages []string
	for _, event := range events {
		messages = append(messages, event.message)
	}
	text := strings.Join(messages, "\n") + tail
	settled := map[string]bool{}
	for _, item := range w.told {
		if item.kind == "gone" || (item.kind == "settled" || item.kind == "result" && contains(SettledStates,
			item.state)) && !AdviseLane(item.lane) { // an open advisor lane is followed on (#470)
			settled[item.lane] = true
		}
	}
	others := []string{}
	for _, lane := range w.Lanes {
		if !w.dropped[lane] && !settled[lane] {
			others = append(others, lane)
		}
	}
	delivered := map[string]string{}
	for _, lane := range w.Lanes {
		if key, ok := w.keys[lane]; ok && settled[lane] && !w.dropped[lane] {
			delivered[lane] = key
		}
	}
	closing = &watchClosing{rearm: others, line: true, settled: delivered, minutes: w.Minutes}
	if ForwardResult != nil {
		ForwardResult.Set("rearm", stringsAny(others))
		ForwardResult.Set("settled", keysObject(delivered))
	}
	plural := "s"
	if len(w.told) == 1 {
		plural = ""
	}
	text += fmt.Sprintf("\nSummary (%d event%s):", len(w.told), plural)
	for _, item := range w.told {
		text += "\n  " + item.line
	}
	if w.mine != nil {
		text += "\n" + mineRearm(others, w.Minutes)
	} else if len(others) > 0 {
		text += fmt.Sprintf("\nRe-arm: %s watch %s --timeout-min %s", Tool, strings.Join(others, " "),
			jsonvalue.FormatG(w.Minutes))
	} else {
		text += fmt.Sprintf("\nRe-arm: nothing left to watch (every lane settled or is gone): read the results, then "+
			"close the accepted lanes (%s close <lane>).", Tool)
	}
	code := CheckpointExit
	for _, event := range events {
		if event.kind != "checkpoint" && event.kind != "idle-on-job" {
			code = 0
		}
	}
	return text, code
}

func (w *Watch) timedOut() (string, int) {
	LeftWorking = true
	tail := ""
	if len(w.notes) > 0 {
		tail = " (" + strings.Join(w.notes, "; ") + ")"
	}
	var lanes []string
	for _, lane := range w.Lanes {
		if !w.dropped[lane] {
			lanes = append(lanes, lane)
		}
	}
	return fmt.Sprintf("%s: no event from %s in %s min%s. Inspect them (%s status), then re-arm or report.", WatchName(),
		strings.Join(lanes, ", "), jsonvalue.FormatG(w.Minutes), tail, Tool), 0
}

// stringsAny is a []string as JSON list items.
func stringsAny(items []string) []any {
	out := make([]any, len(items))
	for index, item := range items {
		out[index] = item
	}
	return out
}

// WatchLanes is `lane watch`'s follow: until the first wake with an outcome of any lane (message, exit); each lane's
// own event message in WatchLines; judged by Caller's cursors.
func WatchLanes(lanes []string, minutes float64) (string, int, error) {
	running := NewWatch(lanes, minutes, Caller)
	WatchLines = running.Lines
	defer func() { watchLineOrder = running.order }()
	return running.Run()
}

// WatchOwner is the coordinator identity for watch replacement: its pane, else its --as NAME, else its Codex thread.
func WatchOwner(thread string) string {
	if pane := CoordinatorPane(); pane != "" {
		return pane
	}
	if Caller != DefaultCaller {
		return Caller
	}
	if thread != "" {
		return "thread:" + thread
	}
	return ""
}

// WatchMarkerOf is where this caller's watch on lane keeps its pid: watch-<caller>.pid in the lane's metadata
// directory; a forwarded watch, and one on a lane of another machine, keep the legacy `.meta/watch`.
func WatchMarkerOf(lane string) (string, error) {
	if Forwarded != nil || watchPointer(lane) != nil {
		return StatePath(lane, ".watch"), nil
	}
	meta, err := LaneMeta(lane)
	if err != nil {
		return "", err
	}
	return WatchMarker(meta, Caller)
}

// WatchArgs are `lane watch`'s arguments.
type WatchArgs struct {
	Lanes      []string
	Mine       bool     // every open lane whose coordinator is the caller's pane, as they come and go (#444)
	panes      []string // a --mine watch's: the caller's pane as its lanes' records name it (MinePanes)
	TimeoutMin float64
	Foreground bool
	Thread     string
	AsName     *string
}

// WatchMain is `lane watch` in the caller's mode: foreground (Claude Code, Pi, Antigravity) or detached with a Codex
// wake. Each lane's watch marker names it while it runs.
func WatchMain(args *WatchArgs) (int, error) {
	if args.TimeoutMin <= 0 {
		return 0, argError("--timeout-min must be positive")
	}
	Delivery, LeftWorking = nil, false
	clearCall()
	who, err := CallerName(CallerEnv(), args.AsName)
	if err != nil {
		return 0, callerRefusal(err)
	}
	Caller = who
	var bad []string
	for _, lane := range args.Lanes {
		if !LaneName.MatchString(lane) {
			bad = append(bad, lane)
		}
	}
	if len(bad) > 0 {
		return 0, argError("watch takes lane names, not %s", strings.Join(bad, ", "))
	}
	if args.Mine && len(args.Lanes) > 0 {
		return 0, argError("--mine follows every lane of yours: name no lane with it (or name them without it)")
	}
	if !args.Mine && len(args.Lanes) == 0 {
		return 0, argError("watch takes lane names, or --mine (every open lane of yours)")
	}
	if !args.Foreground && args.Thread == "" {
		args.Thread = os.Getenv("CODEX_THREAD_ID")
		args.Foreground = args.Thread == "" && os.Getenv("CLAUDE_CODE_SESSION_ID") != ""
	}
	if !args.Foreground && args.Thread == "" {
		return 0, argError("no Codex thread: run it from a Codex shell command or pass --thread; Claude Code, Pi and " +
			"Antigravity watch with --foreground")
	}
	lanes := unique(args.Lanes)
	if args.Mine {
		if Forwarded == nil {
			args.panes = MinePanes()
		}
		if err := codexOwn.unknown(); err != nil { // --as names a caller, no pane
			return 0, err
		}
		if len(args.panes) == 0 {
			return 0, argError("--mine follows the lanes whose coordinator is your pane: no pane here; name the lanes")
		}
		if lanes = MineLanes(args.panes); len(lanes) == 0 {
			fmt.Fprintf(stdout, "%s: none of your lanes is open (coordinator %s): nothing to watch. Start or send one, "+
				"then %s watch --mine.\n", WatchName(), strings.Join(args.panes, ", "), Tool)
			return 0, nil
		}
	}
	if Forwarded == nil { // a name both here and forwarded is refused before anything
		for _, lane := range lanes {
			if _, err := watchCheckedLane(lane); err != nil {
				return 0, err
			}
		}
	}
	logPath := StatePath(lanes[0], ".log")
	owner := WatchOwner(args.Thread)
	foreign := map[string]bool{}
	if resumed := DetachedState(); resumed != nil { // the detached copy: the original surveyed and replaced
		for _, lane := range jsonvalue.Strings(resumed.Value("foreign")) {
			foreign[lane] = true
		}
		if _, _, err := Detach(nil); err != nil {
			return 0, err
		}
	} else {
		if args.Foreground && AsyncList() {
			fmt.Fprintf(stderr, "%s watch: %s\n", Tool, AsyncRefusal)
			Notify(Tool+" watch refused", "It ran as `... &` inside a compound shell command: run it as its own "+
				"command.")
			return 1, nil
		}
		same := map[int64][]string{}
		var order []int64
		mine, err := MineMarker(Caller)
		if err != nil {
			return 0, err
		}
		earlier := RunningWatch(mine, "") // the caller's --mine watch: its marker holds the lanes it follows now
		if earlier != nil && (earlier.PID == int64(os.Getpid()) || owner == "" || earlier.By != owner) {
			earlier = nil
		}
		if earlier != nil && args.Mine {
			same[earlier.PID] = earlier.Lanes
			order = append(order, earlier.PID)
		}
		for _, lane := range lanes {
			marker, err := WatchMarkerOf(lane)
			if err != nil {
				return 0, err
			}
			running := RunningWatch(marker, lane)
			if running == nil || running.PID == int64(os.Getpid()) {
				continue
			}
			if earlier != nil && running.PID == earlier.PID {
				running.Lanes = earlier.Lanes
			}
			if owner != "" && running.By != "" && running.By == owner {
				if _, ok := same[running.PID]; !ok {
					same[running.PID] = running.Lanes
					order = append(order, running.PID)
				}
			} else {
				foreign[lane] = true
			}
		}
		wanted := map[string]bool{}
		for _, lane := range lanes {
			wanted[lane] = true
		}
		var partial []int64
		var covered []string
		for _, pid := range order {
			if args.Mine && earlier != nil && pid == earlier.PID {
				continue // the caller's lanes, as this one follows them
			}
			for _, lane := range same[pid] {
				if !wanted[lane] {
					partial = append(partial, pid)
					covered = append(covered, same[pid]...)
					break
				}
			}
		}
		if len(partial) > 0 {
			covered = unique(covered)
			union := map[string]bool{}
			for _, lane := range append(append([]string{}, lanes...), covered...) {
				union[lane] = true
			}
			pids := make([]string, len(partial))
			for index, pid := range partial {
				pids[index] = fmt.Sprint(pid)
			}
			if args.Mine {
				fmt.Fprintf(stderr, "%s watch: refused: your running watch (pid %s) also watches %s, which --mine does "+
					"not follow (not a lane of yours; not a lane result). Watch them by name instead: %s watch %s\n", Tool,
					strings.Join(pids, ", "), strings.Join(minus(covered, lanes), ", "), Tool,
					strings.Join(sortedKeys(union), " "))
				return 1, nil
			}
			if earlier != nil && len(partial) == 1 && partial[0] == earlier.PID {
				fmt.Fprintf(stderr, "%s watch: refused: your running %s watch --mine (pid %d) already follows %s, %s "+
					"included: it reports them (not a lane result). To watch only %s, stop it first.\n", Tool, Tool,
					earlier.PID, strings.Join(covered, ", "), strings.Join(lanes, ", "), strings.Join(lanes, " "))
				return 1, nil
			}
			fmt.Fprintf(stderr, "%s watch: refused: your running watch (pid %s) already watches %s, which partially "+
				"overlaps %s (not a lane result). Run the union instead: %s watch %s\n", Tool, strings.Join(pids, ", "),
				strings.Join(covered, ", "), strings.Join(lanes, ", "), Tool, strings.Join(sortedKeys(union), " "))
			return 1, nil
		}
		if args.Foreground {
			ownGroup()
		}
		replacement := fmt.Sprintf("%s watch %s", Tool, strings.Join(lanes, " "))
		if args.Mine {
			replacement = Tool + " watch --mine"
		}
		for _, pid := range order {
			var markers []string
			for _, lane := range same[pid] {
				marker, _ := WatchMarkerOf(lane)
				markers = append(markers, ReplacedMarker(marker))
			}
			if earlier != nil && pid == earlier.PID { // the caller's --mine watch: told through its own marker too
				markers = append(markers, ReplacedMarker(mine))
			}
			if ReplaceWatch(int(pid), same[pid], replacement, 5.0, markers) != nil {
				for _, lane := range same[pid] {
					Log(StatePath(lane, ".log"), fmt.Sprintf("watch replaced pid=%d by pid=%d", pid, os.Getpid()))
				}
			}
		}
		if !args.Foreground {
			detached, _, err := Detach(jsonvalue.NewObject("foreign", stringsAny(sortedKeys(foreign))))
			if err != nil {
				return 0, err
			}
			if !detached {
				fmt.Fprintf(stdout, "armed: %s watch %s wakes Codex thread %s within %s min; log %s.\n", Tool,
					strings.Join(lanes, " "), args.Thread, jsonvalue.FormatG(args.TimeoutMin), logPath)
				return 0, nil
			}
		}
	}
	return watchArmed(args, lanes, foreign, owner, logPath)
}

// armedSet is an armed watch's lanes and the pid markers it keeps: its own (the lanes no other watch holds, and a
// --mine watch's marker) and where a replacement names it. A --mine watch changes them while it runs; its stop
// handler reads them (guarded).
type armedSet struct {
	mu       sync.Mutex
	lanes    []string
	pidFiles []string
	replaced []string
	byLane   map[string]string // a lane's marker, when this watch keeps it
}

// snapshot is the set's lanes, own markers and replacement markers now (copies).
func (a *armedSet) snapshot() ([]string, []string, []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string{}, a.lanes...), append([]string{}, a.pidFiles...), append([]string{}, a.replaced...)
}

// watchArmed arms the watch (its pid markers, its stop handler), follows the lanes and delivers the outcome.
func watchArmed(args *WatchArgs, lanes []string, foreign map[string]bool, owner, logPath string) (int, error) {
	set := &armedSet{byLane: map[string]string{}}
	mine := ""
	if args.Mine {
		marker, err := MineMarker(Caller)
		if err != nil {
			return 0, err
		}
		mine = marker
		set.pidFiles, set.replaced = []string{mine}, []string{ReplacedMarker(mine)}
		os.Remove(unarmedStamp(Caller)) // what `lane rewake` said led to this watch: news again once it ended
	}
	for _, lane := range lanes {
		marker, err := WatchMarkerOf(lane)
		if err != nil {
			return 0, err
		}
		set.lanes = append(set.lanes, lane)
		set.replaced = append(set.replaced, ReplacedMarker(marker))
		if !foreign[lane] {
			set.pidFiles = append(set.pidFiles, marker)
			set.byLane[lane] = marker
		}
	}
	release := func() {
		_, pidFiles, _ := set.snapshot()
		for _, pidFile := range pidFiles {
			releaseMarker(pidFile)
		}
	}
	stopped := func(sig os.Signal) {
		Current.Terminate()
		lanes, _, replaced := set.snapshot()
		replacedBy := WatchReplacedBy(lanes, replaced)
		release()
		for _, marker := range localParentMarkers(lanes) { // a fan-out's local child stopped (a --mine watch's started
			// again with its new lanes): the settling marks it made on its parent's markers go too
			markSettlingFor(marker, int64(parentPid()), false)
		}
		Delivery = nil // nothing it staged reached its caller
		shown := strings.Join(lanes, " ")
		if args.Mine {
			shown = "your lanes (--mine)"
		}
		if args.Foreground {
			if replacedBy != "" {
				fmt.Fprintf(stdout, "%s on %s: replaced by a newer `%s`, which carries on (exit %d: not a lane result, "+
					"ignore it).\n", WatchName(), shown, replacedBy, ReplacedExit)
			} else {
				fmt.Fprintf(stdout, "%s on %s: stopped by %s. Not a lane result: re-arm it if the lanes still work.\n",
					WatchName(), shown, signalName(sig))
			}
		}
		runAtStop()
		if replacedBy != "" {
			watchStopExit(ReplacedExit)
		}
		watchStopExit(0)
	}
	_, _, replaced := set.snapshot()
	setReplacedMarkers(replaced)
	restore := installStop(stopped)
	watchSettling = func(on bool) {
		_, pidFiles, _ := set.snapshot()
		for _, pidFile := range pidFiles {
			markSettling(pidFile, on)
		}
		for _, marker := range localParentMarkers(lanes) { // a fan-out's local child: its parent's markers too
			markSettlingFor(marker, int64(parentPid()), on)
		}
	}
	watchRelease = release
	defer func() { watchSettling, watchRelease = nil, nil }()
	write := func(pidFile, lane string, all []string, fields ...any) (written bool) {
		record := jsonvalue.NewObject(append([]any{"pid", os.Getpid(), "lane", lane, "lanes", stringsAny(all)},
			fields...)...)
		if owner != "" {
			record.Set("by", owner)
		}
		unlessStopping(func() {
			written = os.MkdirAll(filepath.Dir(pidFile), 0o777) == nil && writeJSON(pidFile, record) == nil
		})
		return written
	}
	arm := func(lane string, all []string) { // its marker (unless another watch holds it), and its log line
		set.mu.Lock()
		pidFile := set.byLane[lane]
		set.mu.Unlock()
		if pidFile == "" || !write(pidFile, lane, all) {
			return
		}
		Log(StatePath(lane, ".log"), fmt.Sprintf("watch armed lanes=%s timeout=%smin pid=%d", strings.Join(all, ","),
			jsonvalue.FormatG(args.TimeoutMin), os.Getpid()))
	}
	live := func(lane string) { // armed: a lane closed from now on by another process is never written into again
		ArmLive(lane)
		if Pointer(lane) == nil { // a lane of another machine: its watch there writes its row
			UsageRecord("arm", "target", lane, "caller", Caller, "kind", LaneRecord(lane).Value("kind"))
		}
	}
	for _, lane := range lanes {
		arm(lane, lanes)
	}
	if mine != "" {
		write(mine, "", lanes, "mine", true, "panes", stringsAny(args.panes))
	}
	for _, lane := range lanes {
		ArmLive(lane)
	}
	for _, lane := range lanes {
		if Pointer(lane) == nil { // a lane of another machine: its watch there writes its row
			UsageRecord("arm", "target", lane, "caller", Caller, "kind", LaneRecord(lane).Value("kind"))
		}
	}
	onSet := func(all []string) { // a --mine watch's lanes changed: markers for the new ones, none for the dropped
		set.mu.Lock()
		var added, dropped []string
		for _, lane := range all {
			if !contains(set.lanes, lane) {
				added = append(added, lane)
			}
		}
		for _, lane := range set.lanes {
			if !contains(all, lane) {
				dropped = append(dropped, lane)
			}
		}
		set.lanes = append([]string{}, all...)
		for _, lane := range added {
			marker, err := WatchMarkerOf(lane)
			if err != nil {
				continue
			}
			set.replaced = append(set.replaced, ReplacedMarker(marker))
			if running := RunningWatch(marker, lane); running == nil || running.PID == int64(os.Getpid()) {
				set.pidFiles = append(set.pidFiles, marker)
				set.byLane[lane] = marker
			}
		}
		var gone []string
		for _, lane := range dropped {
			if marker := set.byLane[lane]; marker != "" {
				gone = append(gone, marker)
				delete(set.byLane, lane)
				var kept []string
				for _, pidFile := range set.pidFiles {
					if pidFile != marker {
						kept = append(kept, pidFile)
					}
				}
				set.pidFiles = kept
			}
		}
		held := map[string]string{} // the lanes it followed already, their markers its own
		for _, lane := range all {
			if marker := set.byLane[lane]; marker != "" && !contains(added, lane) {
				held[lane] = marker
			}
		}
		set.mu.Unlock()
		_, _, replaced := set.snapshot()
		setReplacedMarkers(replaced)
		for _, marker := range gone {
			releaseMarker(marker)
		}
		// its own marker first, then every lane marker it keeps, all naming every lane it follows now: a narrower watch
		// that reads any of them (its own marker missed) is refused, never replaces it (#444)
		write(mine, "", all, "mine", true, "panes", stringsAny(args.panes))
		for _, lane := range all {
			if marker := held[lane]; marker != "" {
				if pid, ok := jsonvalue.Int(readJSON(marker).Value("pid")); ok && pid == int64(os.Getpid()) {
					write(marker, lane, all) // never over a newer watch's
				}
			}
		}
		for _, lane := range added {
			arm(lane, all)
			live(lane)
		}
	}
	WatchLines, watchLineOrder, closing = map[string]string{}, nil, nil
	var pending []*Pending
	var message string
	var code int
	err := func() error {
		defer release()
		if args.Mine { // the caller's lanes, here and on other machines, as they come and go
			var failure error
			message, code, pending, failure = WatchMine(lanes, args.TimeoutMin, args.panes, onSet)
			if afterWatch != nil {
				afterWatch()
			}
			return failure
		}
		if anyForwarded(lanes) { // lanes on other machines: one watch per machine, the first outcome ends them all
			message, code, pending = fanOutWatch(lanes, args.TimeoutMin)
			return nil
		}
		var failure error
		message, code, failure = watchLanes(lanes, args.TimeoutMin)
		if afterWatch != nil {
			afterWatch()
		}
		return failure
	}()
	if err != nil {
		restore()
		clearCall()
		return 0, err
	}
	lanes, _, _ = set.snapshot()
	var panes []string // a --mine watch's: the caller's
	if args.Mine {
		panes = append([]string{}, args.panes...)
	}
	message = closing.sentWhileSettling(message, lanes, panes)
	if line := watchGap(message, lanes); line != "" {
		Log(logPath, line)
		message = beforeRearm(message, line)
	}
	own, ended := WatchLines, watchLineOrder
	for _, lane := range lanes { // each lane's own event; the others name the lanes that ended this watch
		line, ok := own[lane]
		if !ok || line == "" {
			if len(own) > 0 {
				line = fmt.Sprintf("ended by %s (no event of its own)", strings.Join(ended, ", "))
			} else if first := splitLines(message); len(first) > 0 {
				line = first[0]
			} else {
				panic("IndexError: list index out of range")
			}
		}
		Log(StatePath(lane, ".log"), "watch: "+cut(line, 300))
	}
	beginDelivering()
	defer func() {
		restore()
		endDelivering()
		clearCall()
	}()
	exitCode := 0
	delivered, announced := false, false
	if args.Foreground {
		_, failure := fmt.Fprintln(stdout, message)
		delivered = failure == nil
		exitCode = code
	} else {
		woken := Wake(cut(orDefault(strings.Join(lanes, ","), "mine"), 60), args.Thread, message, logPath, ": watch event")
		delivered, announced = woken == Queued, woken == Notified
	}
	commitDelivery(delivered, announced)
	if delivered {
		for _, taken := range pending {
			taken.Take()
		}
	} else if announced {
		for _, taken := range pending {
			taken.Announce()
		}
	}
	return exitCode, nil
}

// minus is items without those in drop.
func minus(items, drop []string) []string {
	var out []string
	for _, item := range items {
		if !contains(drop, item) {
			out = append(out, item)
		}
	}
	return out
}

// anyForwarded and fanOutWatch are AnyForwarded and FanOutWatch (seams: the Python tests patch watching's).
var anyForwarded, fanOutWatch = AnyForwarded, FanOutWatch

// watchPointer, watchCheckedLane, watchLanes, ownGroup and commitDelivery are Pointer, CheckedLane, WatchLanes, OwnGroup and
// Commit as the watch and wait sites call them
// (seams: the Python tests patch watching.pointer, checked_lane, watch, own_group and delivery.commit).
var (
	watchPointer     = Pointer
	watchCheckedLane = CheckedLane
	watchLanes       = WatchLanes
	ownGroup         = OwnGroup
	commitDelivery   = Commit
)

// afterWatch, when set, runs once a local watch found its outcome, before it delivers (the Python tests' paused watch).
var afterWatch func()
