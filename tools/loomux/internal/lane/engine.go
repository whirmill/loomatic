package lane

// A lane's situation, decided one way for `wait`, `watch` and `status` (engine.py): Judge classifies one observation
// into exactly one outcome; a Tracker follows one lane across observations.

import (
	"fmt"
	"os"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
)

// SettledStates are the agent states a lane settles in.
var SettledStates = []string{"idle", "done"}

// Once are the outcomes reported once per send.
var Once = map[Outcome]bool{OutcomeFailed: true, OutcomeSettled: true, OutcomeQuiet: true, OutcomeIdleOnJob: true}

// Observation is one observation of a lane (engine.Look), its expensive parts asked for only when needed.
type Observation struct {
	State           string
	Error           string
	HasFile         bool
	Result          string
	Delivered       bool
	Checkpoints     []any
	Owed            bool
	QuietS          *float64
	Reported        map[string]bool
	Screen          func() []string
	Job             func() *Job
	GraceS          float64
	IdleS           *float64
	Notice          bool
	NoticeS         float64
	Failure         string
	Dialog          string
	ResultUnsettled bool
	// Listening: an advisor lane a wait or watch follows (#470): it never settles unless a consultation's result is
	// owed (Pending)
	Listening bool
	// Pending: the advisor lane owes a consultation's result (PendingConsultation, #533)
	Pending bool
}

// NewObservation is Look(state) with its defaults.
func NewObservation(state string) Observation {
	return Observation{State: state, Owed: true, Reported: map[string]bool{}, Screen: func() []string { return nil },
		Job: func() *Job { return nil }, GraceS: IdleGraceS, NoticeS: JobNoticeS}
}

// Verdict is an outcome and whether the wait or watch reports it now.
type Verdict struct {
	Kind   Outcome
	Ends   bool
	Detail string
	Job    *Job
}

// HarnessError is a harness error marker on one of the last ErrorTail screen lines ("" for none).
func HarnessError(lines []string) string {
	last := lastN(lines, ErrorTail)
	for index := len(last) - 1; index >= 0; index-- {
		if ErrorLine.MatchString(last[index]) {
			return last[index]
		}
	}
	return ""
}

// Judge is the lane's outcome, by precedence: a fresh result first, then checkpoints. A result already delivered
// never hides a checkpoint recorded after it (#476, any lane: the caller's checkpoint baseline moved with the result).
func Judge(look Observation) Verdict {
	if look.Result != "" && !(look.Delivered && (look.ResultUnsettled || len(look.Checkpoints) > 0)) {
		return Verdict{OutcomeResult, !look.Delivered, look.Result, nil}
	}
	if len(look.Checkpoints) > 0 {
		return Verdict{OutcomeCheckpoint, true, orDefault(look.State, "unknown"), nil}
	}
	if look.State == "blocked" {
		return Verdict{OutcomeBlocked, true, orDefault(look.Dialog, "blocked"), nil}
	}
	if look.Error == "agent_not_found" {
		return Verdict{OutcomeGone, true, "", nil}
	}
	if look.Error != "" {
		return Verdict{OutcomeError, false, look.Error, nil}
	}
	if !contains(SettledStates, look.State) {
		return Verdict{OutcomeWorking, false, look.State, nil}
	}
	if !look.Owed || look.Listening && !look.Pending {
		// an advisor lane owing no consultation's result (#470, #533): the owner's turns in its pane are no outcome
		return Verdict{OutcomeIdle, false, look.State, nil}
	}
	once := func(kind Outcome) bool { return !look.Reported[string(kind)] }
	failure := look.Failure
	if failure == "" {
		failure = HarnessError(look.Screen())
	}
	if failure != "" {
		return Verdict{OutcomeFailed, once(OutcomeFailed), failure, nil}
	}
	if job := look.Job(); job != nil {
		due := look.Notice && look.IdleS != nil && *look.IdleS >= look.NoticeS
		return Verdict{OutcomeIdleOnJob, due && once(OutcomeIdleOnJob), look.State, job}
	}
	if !look.HasFile || (look.Delivered && look.ResultUnsettled) {
		return Verdict{OutcomeSettled, once(OutcomeSettled), look.State, nil}
	}
	if look.QuietS != nil && *look.QuietS >= look.GraceS {
		screen := look.Screen()
		last := "(empty screen)"
		if len(screen) > 0 {
			last = screen[len(screen)-1]
		}
		return Verdict{OutcomeQuiet, once(OutcomeQuiet), last, nil}
	}
	return Verdict{OutcomeIdle, false, look.State, nil}
}

// CallerDelivered is whether the caller was given the result of digest sha: its cursor's delivered result, as the
// marker carries it (never the record's delivered, another caller's maybe; a caller with no cursor has none).
func CallerDelivered(marker *jsonvalue.Object, sha string) bool {
	prior, ok := marker.Value("delivered").(*jsonvalue.Object)
	return ok && prior.Truthy("sha256") && jsonvalue.Eq(sha, prior.Value("sha256"))
}

// ResultUnsettledOf is whether this send's delivered result was told while the lane was still unsettled.
func ResultUnsettledOf(marker *jsonvalue.Object) bool {
	delivered, ok := marker.Value("delivered").(*jsonvalue.Object)
	if !ok {
		return false
	}
	state, ok := delivered.Value("state").(string)
	return ok && state != "" && !contains(SettledStates, state)
}

// ReportedOf is the once-per-send outcomes already reported for this send.
func ReportedOf(marker *jsonvalue.Object) map[string]bool {
	kinds := map[string]bool{}
	items, _ := jsonvalue.List(marker.Value("reported"))
	if !jsonvalue.Truthy(marker.Value("reported")) {
		items = nil
	}
	for _, kind := range items {
		if text, ok := kind.(string); ok {
			kinds[text] = true
		}
	}
	if marker.Truthy("idle_reported") {
		kinds["settled"], kinds["quiet"] = true, true
	}
	return kinds
}

// fileStat is one judged file's (inode, mtime, size); nil when it cannot be read.
type fileStat *[3]int64

// laneNow, laneSleep and wakerWait are the watch's clock, its sleep and its pause on a waker (true: woken) (seams:
// the Python tests patch the time module of following, watching and engine, and events.Waker.wait).
var (
	laneNow   = time.Now
	laneSleep = time.Sleep
	wakerWait = func(waker *provider.Waker, wait time.Duration) bool {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-waker.C():
			return true
		case <-timer.C:
			return false
		}
	}
)

// Tracker is one lane followed by a wait or a watch, on the machine where the lane runs.
type Tracker struct {
	Lane            string
	Path            string // the result file ("" for none)
	Marker          *jsonvalue.Object
	Backend         string
	Note            string
	Spec            *jsonvalue.Object
	Since           float64
	Owed            bool
	ResultUnsettled bool
	Reported        map[string]bool
	Pane            string
	State           string
	Error           string
	NoticeOn        bool
	idleSince       *time.Time
	quietFrom       *time.Time
	seedQuiet       *float64
	seedIdle        *float64
	probed          *time.Time
	screen          []string
	screenRead      bool
	job             *Job
	jobRead         bool
	noted           string
	News            *jsonvalue.Object
	Fresh           bool
	Sighted         bool
	judgedFiles     []fileStat
	judged          bool
	// Hold is a reloaded send's resume guard (#444): until then, unless the lane was seen working or blocked since,
	// a settled lane (settled, failed, quiet, idle on a job) is the screen before the prompt, not the send's outcome.
	Hold *time.Time
	// HoldFirm is a hold of a send whose submission has no answer yet (between Begin and Submit): the lane seen working
	// or blocked is then still the send before's turn, so only the hold's end lifts it.
	HoldFirm bool
	// Listening is a wait's or watch's tracker of an advisor lane (#470): it keeps following it once its result was
	// delivered, for the decision, message or alert it records next.
	Listening bool
	// Told, when set (`lane subscribe`'s trackers, #550; nil for a wait's or watch's), is asked for each verdict: true
	// for one its caller was told already, which then ends nothing (a dialog still open, an agent still gone).
	Told func(Verdict) bool
}

// HoldSend sets the tracker's resume guard for the send marker holds, read at now (ResumeHold): a firm one while its
// submission has no answer yet.
func (t *Tracker) HoldSend(marker *jsonvalue.Object, now time.Time) {
	t.Hold = ResumeHold(marker, now)
	t.HoldFirm = t.Hold != nil && marker.Value("submitted") == nil
}

// heldBack are the outcomes a resume guard holds back: a settled lane's.
var heldBack = map[Outcome]bool{OutcomeSettled: true, OutcomeFailed: true, OutcomeQuiet: true, OutcomeIdleOnJob: true}

// TrackerOptions are a Tracker's keyword arguments.
type TrackerOptions struct {
	NotOwed         bool
	QuietS, IdleS   *float64
	Notice          bool
	ResultUnsettled *bool
	Listening       bool
}

// NewTracker follows lane with its result file path and marker.
func NewTracker(lane, path string, marker *jsonvalue.Object, options TrackerOptions) (*Tracker, error) {
	backend, err := LaneBackendName(lane)
	if err != nil {
		return nil, err
	}
	t := &Tracker{Lane: lane, Path: path, Marker: marker, Backend: backend, Owed: !options.NotOwed,
		NoticeOn: options.Notice, seedQuiet: options.QuietS, seedIdle: options.IdleS, Fresh: true,
		Listening: options.Listening}
	if spec, ok := marker.Value("checkpoints").(*jsonvalue.Object); ok && (spec.Truthy("lane") || spec.Truthy("file")) {
		t.Spec = spec
	}
	t.Since = floatOf(marker.Value("time"))
	if options.ResultUnsettled != nil {
		t.ResultUnsettled = *options.ResultUnsettled
	} else {
		t.ResultUnsettled = ResultUnsettledOf(marker)
	}
	t.Reported = ReportedOf(marker)
	return t, nil
}

// OnBackend runs body on the lane's multiplexer.
func (t *Tracker) OnBackend(body func()) {
	Using(t.Backend, func() struct{} { body(); return struct{}{} })
}

// Refresh asks the lane's multiplexer for its pane and state now.
func (t *Tracker) Refresh() {
	var seen Look
	var at *float64
	t.OnBackend(func() {
		seen, _ = LaneLook(t.Lane, true, nil)
		at = LookTime(seen.Pane)
	})
	t.See(seen.State, seen.Error, seen.Pane, nil, seen.Note, at)
}

// See takes one observed state; at: when its multiplexer stamped the report (nil when it keeps no time).
func (t *Tracker) See(state, failure, pane string, when *time.Time, note string, at *float64) {
	if at != nil && contains(SettledStates, state) && *at < t.Since {
		if pane != "" && pane != t.Pane {
			t.Pane, t.Fresh = pane, true
		}
		t.Sighted = true
		return
	}
	now := laneNow()
	if when != nil {
		now = *when
	}
	if state != t.State || failure != t.Error || note != t.Note || (pane != "" && pane != t.Pane) {
		t.Fresh = true
	}
	t.Sighted = true
	if pane != "" {
		t.Pane = pane
	}
	if (state == "working" || state == "blocked") && !t.HoldFirm {
		t.Hold = nil // the prompt is in: the guard is over
	}
	t.State, t.Error, t.Note = state, failure, note
	if contains(SettledStates, state) {
		if t.quietFrom == nil {
			quiet, idle := t.seedQuiet, t.seedIdle
			value := func(p *float64) float64 {
				if p == nil {
					return 0
				}
				return *p
			}
			idleSince := now.Add(-seconds(max(value(idle), value(quiet))))
			quietOffset := value(idle)
			if quiet != nil {
				quietOffset = *quiet
			}
			quietFrom := now.Add(-seconds(quietOffset))
			t.idleSince, t.quietFrom, t.probed = &idleSince, &quietFrom, nil
		}
	} else {
		if state == "working" {
			for kind := range Once {
				delete(t.Reported, string(kind))
			}
		}
		t.quietFrom, t.idleSince = nil, nil
	}
	t.seedQuiet, t.seedIdle = nil, nil
}

// QuietS is how long it has been idle with no own job seen (nil: not idle).
func (t *Tracker) QuietS(now time.Time) *float64 {
	if t.quietFrom == nil {
		return nil
	}
	value := max(0, now.Sub(*t.quietFrom).Seconds())
	return &value
}

// IdleS is how long it has been idle, own job or not (nil: not idle).
func (t *Tracker) IdleS(now time.Time) *float64 {
	if t.idleSince == nil {
		return nil
	}
	value := max(0, now.Sub(*t.idleSince).Seconds())
	return &value
}

// Due is when this lane's outcome may change without an event (nil for never).
func (t *Tracker) Due() *time.Time {
	if t.quietFrom == nil || t.idleSince == nil {
		return nil
	}
	moments := []time.Time{t.quietFrom.Add(seconds(IdleGraceS))}
	if t.NoticeOn && !t.Reported["idle-on-job"] {
		moments = append(moments, t.idleSince.Add(seconds(JobNoticeS)))
	}
	var due *time.Time
	for _, moment := range moments {
		if t.probed != nil && !moment.After(*t.probed) {
			continue
		}
		if due == nil || moment.Before(*due) {
			copied := moment
			due = &copied
		}
	}
	if t.Hold != nil && (due == nil || t.Hold.Before(*due)) {
		copied := *t.Hold // judged again once the guard is over
		due = &copied
	}
	return due
}

// FilesStat is the stats of the files it is judged by.
func (t *Tracker) FilesStat() []fileStat {
	var rows []fileStat
	for _, path := range t.FilePaths() {
		rows = append(rows, statOf(path))
	}
	return rows
}

// FilePaths are the files it is judged by: its result file, its checkpoints log and the checkpoints' own file.
func (t *Tracker) FilePaths() []string {
	var paths []string
	if t.Path != "" {
		paths = append(paths, t.Path)
	}
	if t.Spec != nil && t.Spec.Truthy("lane") {
		paths = append(paths, StatePath(jsonvalue.Str(t.Spec.Value("lane")), ".checkpoints"))
	}
	if t.Spec != nil && t.Spec.Truthy("file") {
		paths = append(paths, expandUser(jsonvalue.Str(t.Spec.Value("file"))))
	}
	return paths
}

func sameStats(a, b []fileStat) bool {
	if len(a) != len(b) {
		return false
	}
	for index := range a {
		if (a[index] == nil) != (b[index] == nil) || (a[index] != nil && *a[index] != *b[index]) {
			return false
		}
	}
	return true
}

// OwesJudging is whether a follower judges it now.
func (t *Tracker) OwesJudging(now time.Time) bool {
	due := t.Due()
	if t.Fresh || (due != nil && !due.After(now)) {
		return true
	}
	if t.Sighted {
		t.Sighted = false
		return !t.judged || !sameStats(t.FilesStat(), t.judgedFiles)
	}
	return false
}

// Screen is its last screen lines (read once per idle stretch).
func (t *Tracker) Screen() []string {
	if !t.screenRead {
		t.screenRead = true
		t.OnBackend(func() { t.screen = lastN(orEmpty(trackerScreen(t.Lane)), ScreenTail) })
	}
	return t.screen
}

func orEmpty(lines []string) []string {
	if lines == nil {
		return []string{}
	}
	return lines
}

// Job is its own background job, if one runs (read once per idle stretch).
func (t *Tracker) Job() *Job {
	if !t.jobRead {
		t.jobRead = true
		t.OnBackend(func() { t.job = trackerJob(t.Lane, t.Pane, t.Since) })
		if t.job != nil {
			now := laneNow()
			t.quietFrom = &now
			if t.job.String() != t.noted {
				Log(StatePath(t.Lane, ".log"), fmt.Sprintf("idle on its own background job %s: still waiting", t.job))
				t.noted = t.job.String()
			}
		}
	}
	return t.job
}

// Baseline counts the checkpoints there are now: only later ones are news.
func (t *Tracker) Baseline() {
	if t.Spec != nil {
		t.Spec = merge(t.Spec, CheckpointCounts(t.Spec))
	}
}

// Judge decides with the result file and checkpoints read now.
func (t *Tracker) Judge(when *time.Time) Verdict {
	now := laneNow()
	if when != nil {
		now = *when
	}
	t.Fresh, t.Sighted = false, false
	t.judgedFiles, t.judged = t.FilesStat(), true
	if t.quietFrom != nil {
		due := t.Due()
		if t.probed == nil || (due != nil && !due.After(now)) {
			t.screen, t.screenRead, t.job, t.jobRead = nil, false, nil, false
			probed := now
			t.probed = &probed
		}
	}
	result, delivered := "", false
	if t.Path != "" {
		line, sha := ReadResult(t.Path)
		result = line
		if result != "" && BeforeSend(t.Marker, sha) {
			result = ""
		}
		if result != "" {
			delivered = CallerDelivered(t.Marker, sha)
		}
	}
	t.News = nil
	if t.Spec != nil {
		t.News = CheckpointNews(t.Spec)
	}
	texts, _ := jsonvalue.List(t.News.Value("texts"))
	look := Observation{State: t.State, Error: t.Error, HasFile: t.Path != "", Result: result, Delivered: delivered,
		Checkpoints: texts, Owed: t.Owed, QuietS: t.QuietS(now), Reported: copySet(t.Reported), Screen: t.Screen,
		Job: t.Job, GraceS: IdleGraceS, IdleS: t.IdleS(now), Notice: t.NoticeOn, NoticeS: JobNoticeS,
		ResultUnsettled: t.ResultUnsettled, Listening: t.Listening, Pending: t.Listening && PendingConsultation(t.Lane, t.Path)}
	if contains(SettledStates, t.State) {
		look.Failure = t.Note
	}
	if t.State == "blocked" {
		look.Dialog = t.Note
	}
	verdict := Judge(look)
	if t.Hold != nil && !now.Before(*t.Hold) {
		t.Hold = nil
	}
	if t.Hold != nil && verdict.Ends && heldBack[verdict.Kind] {
		return Verdict{OutcomeIdle, false, t.State, nil} // not reported: the send's own outcome is still to come
	}
	if t.Told != nil && t.Told(verdict) {
		verdict.Ends = false
	}
	if verdict.Ends && Once[verdict.Kind] {
		t.Reported[string(verdict.Kind)] = true
	}
	return verdict
}

// trackerScreen and trackerJob are what a Tracker reads of its lane (engine.lane_screen and engine.own_job, which the
// Python tests replace): its screen, its own background job.
var (
	trackerScreen = LaneScreen
	trackerJob    = func(lane, pane string, since float64) *Job {
		if job := OwnJob(pane, since, nil); job != nil {
			return job
		}
		return OwnMuxJob(lane, pane, since)
	}
)

func copySet(set map[string]bool) map[string]bool {
	out := map[string]bool{}
	for key, value := range set {
		out[key] = value
	}
	return out
}

// statOf is a file's (inode, mtime ns, size); nil when it cannot be read.
func statOf(path string) fileStat {
	info, err := os.Stat(path)
	if err != nil {
		return nil
	}
	ino, mtime := inodeOf(info)
	return &[3]int64{ino, mtime, info.Size()}
}
