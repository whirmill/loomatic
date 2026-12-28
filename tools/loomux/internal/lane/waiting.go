package lane

// The wait on one lane (waiting.py).

import (
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// SubmissionConfirmed is whether the wait may skip the ResumeMS pre-wait for work.
func SubmissionConfirmed(marker *jsonvalue.Object) bool {
	submitted := SubmittedOf(marker.Value("submitted"))
	switch submitted {
	case SubmittedWorking, SubmittedBlocked, SubmittedExited:
		kind := ""
		if last, ok := marker.Value("last").(*jsonvalue.Object); ok {
			kind = textOf(last.Value("kind"))
		}
		return orDefault(kind, string(submitted)) != string(SubmittedBlocked)
	case SubmittedUnconfirmed, "":
		return false
	default:
		unreachable(submitted)
	}
	return false
}

// WaitAnswer is a wait's (state, detail): the detail a string, an object or nil by state.
type WaitAnswer struct {
	State  string
	Detail any
}

// detailText is the answer's detail as a string ("" when it is none or no string).
func (a WaitAnswer) detailText() string { return textOf(a.Detail) }

// OutcomeAnswer is a verdict as the wait's (state, detail).
func OutcomeAnswer(tracker *Tracker, verdict Verdict) WaitAnswer {
	switch verdict.Kind {
	case OutcomeCheckpoint:
		return WaitAnswer{"checkpoint", merge(tracker.News, jsonvalue.NewObject("state", orDefault(verdict.Detail,
			"unknown")))}
	case OutcomeGone:
		return WaitAnswer{"", "pane_gone"}
	case OutcomeSettled:
		return WaitAnswer{orDefault(verdict.Detail, "idle"), nil}
	case OutcomeFailed, OutcomeQuiet:
		return WaitAnswer{string(verdict.Kind), verdict.Detail}
	case OutcomeIdleOnJob:
		if verdict.Job != nil {
			idle := 0.0
			if value := tracker.IdleS(time.Now()); value != nil {
				idle = *value
			}
			return WaitAnswer{"job", jsonvalue.NewObject("job", verdict.Job.String(), "age_s", verdict.Job.AgeS,
				"idle_s", idle, "state", orDefault(verdict.Detail, "idle"))}
		}
		return WaitAnswer{string(verdict.Kind), nil}
	case OutcomeBlocked:
		if verdict.Detail != "blocked" {
			return WaitAnswer{"blocked", verdict.Detail}
		}
		return WaitAnswer{string(verdict.Kind), nil}
	case OutcomeResult, OutcomeIdle, OutcomeWorking, OutcomeError:
		return WaitAnswer{string(verdict.Kind), nil}
	default:
		unreachable(verdict.Kind)
	}
	return WaitAnswer{}
}

// sortedKeys is sorted(set).
func sortedKeys(set map[string]bool) []string {
	var out []string
	for key := range set {
		out = append(out, key)
	}
	sortStrings(out)
	return out
}

func noticeOf(marker *jsonvalue.Object) bool { return marker.Truthy("notice") }

// eventFileWait is FileWait on the multiplexer's event stream.
func eventFileWait(lane, path string, marker *jsonvalue.Object, deadline time.Time, on fileWaitOn) (WaitAnswer, error) {
	tracker, err := NewTracker(lane, path, marker, TrackerOptions{Notice: noticeOf(marker), Listening: AdviseLane(lane)})
	if err != nil {
		return WaitAnswer{}, err
	}
	tracker.Hold, tracker.HoldFirm = on.hold, on.firm
	found, why, err := FollowEvents([]*Tracker{tracker}, deadline, FollowOptions{Strict: true, Stop: on.stop,
		Paths: on.paths})
	Reported, ReportedKnown = sortedKeys(tracker.Reported), true
	if err != nil {
		return WaitAnswer{}, err
	}
	if len(found) > 0 {
		return OutcomeAnswer(found[0].Tracker, found[0].Verdict), nil
	}
	if why == "agent_not_found" {
		why = "pane_gone"
	}
	return WaitAnswer{"", why}, nil
}

// fileWaitOn is what a wait's FileWait follows beyond the lane: stop, whether its record changed (then it ends as
// "stopped"); paths, the files whose change wakes it to check; hold, a reloaded send's resume guard.
type fileWaitOn struct {
	stop  func() bool
	paths []string
	hold  *time.Time
	firm  bool // the hold is firm (Tracker.HoldFirm)
}

// FileWait waits until the result file is complete ("result") or the lane is blocked (without a file: until it
// settles); a newer checkpoint ends it too.
func FileWait(lane, path string, marker *jsonvalue.Object, timeoutMS int) (WaitAnswer, error) {
	return fileWait(lane, path, marker, timeoutMS, fileWaitOn{})
}

func fileWait(lane, path string, marker *jsonvalue.Object, timeoutMS int, on fileWaitOn) (WaitAnswer, error) {
	Reported, ReportedKnown = nil, false
	deadline := time.Now().Add(time.Duration(timeoutMS) * time.Millisecond)
	mux, err := CurrentBackend()
	if err != nil {
		return WaitAnswer{}, err
	}
	if mux.EventsUnavailableReason() == "" {
		answer, err := eventFileWait(lane, path, marker, deadline, on)
		if err == nil || !eventsUnavailable(err) {
			return answer, err
		}
		what := "checkpoints are not watched"
		if path != "" {
			what = "polling the result file"
		}
		Log(StatePath(lane, ".log"), fmt.Sprintf("no %s events (%s); %s", mux.Label(), errText(err), what))
	}
	// a held one polls below: a settled screen before the prompt is not its outcome; an advisor lane's too (#470): it
	// ends on its checkpoints, never on settling
	if path == "" && on.hold == nil && !AdviseLane(lane) {
		state, failure, err := waitingState(lane, nil, timeoutMS)
		return WaitAnswer{state, nilIfEmpty(failure)}, err
	}
	tracker, err := NewTracker(lane, path, marker, TrackerOptions{Notice: noticeOf(marker), Listening: AdviseLane(lane)})
	if err != nil {
		return WaitAnswer{}, err
	}
	tracker.Hold, tracker.HoldFirm = on.hold, on.firm
	defer func() { Reported, ReportedKnown = sortedKeys(tracker.Reported), true }()
	for {
		tracker.Refresh()
		verdict := tracker.Judge(nil)
		if verdict.Ends {
			return OutcomeAnswer(tracker, verdict), nil
		}
		if on.stop != nil && on.stop() {
			return WaitAnswer{"", "stopped"}, nil
		}
		left := int(jsonvalue.RoundInt(float64(time.Until(deadline)) / float64(time.Millisecond)))
		if left <= 0 {
			return WaitAnswer{"", "timeout"}, nil
		}
		state, failure, err := waitingState(lane, []string{"blocked"}, min(FilePollMS, left))
		if err != nil {
			return WaitAnswer{}, err
		}
		if state != "" || failure != "timeout" {
			tracker.Refresh()
			if verdict := tracker.Judge(nil); verdict.Ends && (verdict.Kind == OutcomeResult ||
				verdict.Kind == OutcomeCheckpoint) {
				return OutcomeAnswer(tracker, verdict), nil
			}
			return WaitAnswer{state, nilIfEmpty(failure)}, nil
		}
	}
}

// nilIfEmpty is a detail: nil (None) for "".
func nilIfEmpty(text string) any {
	if text == "" {
		return nil
	}
	return text
}

// tell is what this wait tells its caller about the lane's send (written once it has it).
func tell(view *View, kind string, fields *jsonvalue.Object) {
	Stage(view, kind, merge(jsonvalue.NewObject("via", "wait"), fields))
}

// Finished is the result line there: let the lane finish its turn, then report (and close).
func Finished(view *View, lane, path string, marker *jsonvalue.Object, note string, closeOnDone bool,
	reported map[string]bool, snapshot *jsonvalue.Object, seen *jsonvalue.Object) (string, error) {
	return finish(view, lane, path, marker, note, closeOnDone, false, reported, snapshot, seen)
}

// finishTold is a wait --close-on-done on a lane whose result of this send its caller was told already (a listener or
// a wait before, often while the lane was still working: a harness writes its RESULT: line before its turn ends): let
// it settle, then close it at RESULT: done, without telling the result again.
func finishTold(view *View, lane, path string, marker *jsonvalue.Object, note string, snapshot *jsonvalue.Object,
	seen *jsonvalue.Object) (string, error) {
	return finish(view, lane, path, marker, note, true, true, nil, snapshot, seen)
}

func finish(view *View, lane, path string, marker *jsonvalue.Object, note string, closeOnDone, told bool,
	reported map[string]bool, snapshot *jsonvalue.Object, seen *jsonvalue.Object) (string, error) {
	if seen == nil {
		line, sha := ReadResult(path)
		seen = jsonvalue.NewObject("line", strOrNone(line), "sha256", strOrNone(sha))
	}
	state, failure, err := waitingState(lane, SettledUntil, SettleMS)
	if err != nil {
		return "", err
	}
	if closeOnDone && state == "unknown" {
		known, _, err := waitingState(lane, KnownSettled, SettleMS)
		if err != nil {
			return "", err
		}
		state = orDefault(known, state)
	}
	line, sha := ReadResult(path)
	if line == "" {
		line, sha = textOf(seen.Value("line")), textOf(seen.Value("sha256"))
	}
	line = orDefault(line, "RESULT:")
	if told && sha != textOf(seen.Value("sha256")) {
		told = false // the lane rewrote its result while it settled: a new one, told as any
	}
	var after string
	switch {
	case state != "":
		after = fmt.Sprintf(" The lane is %s.", state)
	case failure == "timeout":
		after = fmt.Sprintf(" The lane is still working %d min later: stop it, or close it with %s close %s --wait.",
			SettleMS/60_000, Tool, lane)
	default:
		after = fmt.Sprintf(" The lane state is unknown (%s).", orDefault(failure, "None"))
	}
	again := ""
	if told {
		again = " (told to you before: not given again)"
	} else if view.DeliveredElsewhere(sha) {
		again = " (already delivered before: given again)"
	}
	message := fmt.Sprintf("%s lane %s: %s ends with %s%s.%s%s %s", MuxLabel(), lane, path, jsonvalue.Quote(cut(line,
		160)), again, after, note, ResultStep(lane, line, closeOnDone))
	var counts *jsonvalue.Object
	var texts []any
	if spec, ok := marker.Value("checkpoints").(*jsonvalue.Object); ok && spec.Len() > 0 {
		news := CheckpointNews(spec)
		if items, _ := jsonvalue.List(news.Value("texts")); len(items) > 0 {
			texts = items
			message += fmt.Sprintf(" Checkpoints since the send: %s.", CheckpointText(lane, texts))
			counts = merge(spec, jsonvalue.NewObject("log", orZero(news.Value("log")), "lines", orZero(news.Value("lines"))))
		}
	}
	var settled any
	if state != "" {
		settled = state
	} else if failure == "timeout" {
		settled = "working"
	}
	if told {
		// the result is the caller's already: its settle (once per send, as a listener's), or the checkpoints printed
		// here; a lane that did not settle is left working with no wait (no settle told)
		known := ReportedOf(marker)
		switch {
		case state == "idle" || state == "done":
			known["settled"] = true
			tell(view, "settled", jsonvalue.NewObject("state", state, "checkpoints", nilObject(counts),
				"reported", nilSet(known)))
		case counts != nil:
			tell(view, "checkpoint", jsonvalue.NewObject("texts", texts, "state", orDefault(textOf(settled), "unknown"),
				"checkpoints", counts, "reported", nilSet(known)))
		}
		if state != "idle" && state != "done" && state != "blocked" {
			LeftWorking = true
		}
	} else {
		fields := jsonvalue.NewObject("line", line, "sha256", strOrNone(sha), "file", path, "state", settled,
			"checkpoints", nilObject(counts), "reported", nilSet(reported))
		tell(view, "result", fields)
	}
	if closeOnDone {
		switch {
		case state == "unknown":
			message += fmt.Sprintf(" --close-on-done: left open: its state stayed unknown for %d min (its harness "+
				"reports none, so it may still work); inspect it (%s read %s), then close it with %s close %s --wait, "+
				"or --force once you accept it.", SettleMS/60_000, Tool, lane, Tool, lane)
		case DoneLine.MatchString(line) && (state == "idle" || state == "done"):
			closeMessage, err := closeOnDoneLane(lane, snapshot)
			if err != nil {
				closeMessage = fmt.Sprintf("%s: close failed (%s)", lane, errText(err))
			}
			message += " --close-on-done: " + closeMessage
		case !DoneLine.MatchString(line):
			message += " --close-on-done: left open (its result is not RESULT: done)."
		case state == "" && failure == "timeout":
			message += fmt.Sprintf(" --close-on-done: left open: still working %d min after its RESULT: done; stop "+
				"it, or close it with %s close %s --force once you accept it.", SettleMS/60_000, Tool, lane)
		default:
			message += " --close-on-done: left open (not RESULT: done on an idle lane)."
		}
	}
	return message, nil
}

// closeOnDoneLane closes the lane (a coordinator lane with live lanes of its own is left open, as close without
// --cascade leaves it).
func closeOnDoneLane(lane string, snapshot *jsonvalue.Object) (string, error) {
	cascaded, err := Cascade(lane, snapshot, false)
	if err != nil {
		return "", err
	}
	if cascaded != nil {
		return cascaded.Message, nil
	}
	closed, message, err := CloseLane(lane, snapshot, false)
	if closed {
		reportLeftBehind(lane, snapshot) // its worktree and branch stay here (#407)
	}
	return message, err
}

func orZero(value any) any {
	if value == nil {
		return 0
	}
	return value
}

// nilObject is an object field: nil (None) for a nil object.
func nilObject(object *jsonvalue.Object) any {
	if object == nil {
		return nil
	}
	return object
}

// nilSet is a set field: nil (None) for no set.
func nilSet(set map[string]bool) any {
	if set == nil {
		return nil
	}
	return sortedStrings(set)
}

// WaitMessage is the wait's outcome; a lane machine that cannot be reached is reported, the lane untouched.
func WaitMessage(lane string, minutes float64, note string, closeOnDone, checkpoints bool, snapshot *jsonvalue.Object,
	view *View) string {
	message, err := LaneWaitMessage(lane, minutes, note, closeOnDone, checkpoints, snapshot, view)
	if err != nil {
		if !isLane(err) {
			panic(err)
		}
		LeftWorking = true
		return fmt.Sprintf("%s lane %s: %s.%s The lane itself was not touched and may still work: check %s (%s), "+
			"then re-arm with %s.", MuxLabel(), lane, errText(err), note, MuxLabel(), ServerStatusCommand(""),
			RearmCommand(lane))
	}
	return message
}

// waitSettling, when set, marks the running wait's pid marker settling (on) or not: from then on it delivers an outcome
// of the send it judged, so a send --no-wait it does not follow says the wait delivers that outcome (#444); view is
// the settling round's (the send it judged), nil when not settling.
var waitSettling func(on bool, view *View)

// LaneWaitMessage lets the lane resume, runs the bounded wait and describes its outcome. A send to the lane while it
// waits (send --no-wait, or a failed send's restore) changes its record: the wait follows the record's send from
// then on (its result file, its baseline, its resume guard), never the outcome of the one before (#444).
func LaneWaitMessage(lane string, minutes float64, note string, closeOnDone, checkpoints bool,
	snapshot *jsonvalue.Object, view *View) (string, error) {
	timeout := int(jsonvalue.RoundInt(minutes * 60_000))
	deadline := time.Now().Add(time.Duration(timeout) * time.Millisecond)
	if view == nil {
		view = ViewOf(lane, DeliveryCaller(nil), snapshot, true)
	}
	for reloaded := false; ; reloaded = true {
		message, again, err := waitRound(lane, minutes, timeout, note, closeOnDone, checkpoints, snapshot, view, reloaded)
		if err != nil || !again {
			return message, err
		}
		view = Reread(view)
		Log(StatePath(lane, ".log"), fmt.Sprintf("wait: the record changed (send %s, sent %s, submitted %s): "+
			"following it", orDefault(view.sendIDText(), "None"), jsonvalue.Repr(view.RecordSent()),
			jsonvalue.Repr(view.Record.Value("submitted"))))
		timeout = max(1, int(jsonvalue.RoundInt(float64(time.Until(deadline))/float64(time.Millisecond))))
	}
}

// waitRound is one round of the wait on the record's send as view holds it: (its message, whether the record changed
// before an outcome was final: the wait follows the record's send again).
func waitRound(lane string, minutes float64, timeout int, note string, closeOnDone, checkpoints bool,
	snapshot *jsonvalue.Object, view *View, reloaded bool) (string, bool, error) {
	rearm := RearmCommand(lane)
	changed := RecordChange(view)
	// settled marks the wait settling, then checks the record once more: a send that read the mark unset changed the
	// record before this check (the wait follows it); one that reads it set says no wait covers it.
	settled := func() bool {
		if waitSettling != nil {
			waitSettling(true, view)
		}
		if changed() {
			if waitSettling != nil {
				waitSettling(false, nil)
			}
			return false
		}
		return true
	}
	marker := view.Marker()
	resultFile := view.ResultPath()
	spec := CheckpointSpec(lane, marker, false, checkpoints)
	if spec != nil && AdviseLane(lane) { // every checkpoint after those this caller was told (#470)
		spec = AdviseSpec(lane, view.Who)
	}
	if spec != nil {
		marker.Set("checkpoints", spec)
	} else {
		marker.Delete("checkpoints")
	}
	marker.Set("notice", true)
	prior, _ := marker.Value("delivered").(*jsonvalue.Object)
	unread := func() *jsonvalue.Object {
		if resultFile == "" {
			return nil
		}
		line, sha := ReadResult(resultFile)
		if line != "" && !BeforeSend(marker, sha) && !jsonvalue.Eq(sha, prior.Value("sha256")) {
			return jsonvalue.NewObject("line", line, "sha256", sha)
		}
		return nil
	}
	done := func(message string, err error) (string, bool, error) { return message, false, err }
	if seen := unread(); seen != nil {
		if !settled() {
			return "", true, nil
		}
		return done(Finished(view, lane, resultFile, marker, note, closeOnDone, nil, snapshot, seen))
	}
	// --close-on-done on a result of this send the caller was told already (`RESULT: done (lane working)`, then a
	// refused close): no outcome of the tracker would end on it (a told result, a settle once per send), so it waits
	// here for the lane to settle and closes it
	if closeOnDone && resultFile != "" {
		if line, sha := ReadResult(resultFile); line != "" && !BeforeSend(marker, sha) &&
			jsonvalue.Eq(sha, prior.Value("sha256")) {
			if !settled() {
				return "", true, nil
			}
			return done(finishTold(view, lane, resultFile, marker, note, snapshot,
				jsonvalue.NewObject("line", line, "sha256", sha)))
		}
	}
	// A reloaded round's resume guard is the followed tracker's (Herdr keeps no LookTime), never the resume phase
	// below: that one sees the lane's state only, not its record, results or checkpoints, and before the submission
	// answers the lane working is the send before's turn (#444).
	held := &Tracker{}
	if reloaded {
		held.HoldSend(marker, laneNow())
	}
	hold := held.Hold
	resumed := ""
	var failure any
	// an advisor lane never sent to has no submission to resume (#470): its checkpoints are judged at once
	if !SubmissionConfirmed(marker) && hold == nil && !(AdviseLane(lane) && !view.Assigned()) {
		state, why, err := waitingState(lane, []string{"working"}, min(ResumeMS, timeout))
		if err != nil {
			return "", false, err
		}
		resumed, failure = state, nilIfEmpty(why)
	}
	if resumed == "blocked" {
		failure = nil
	}
	if resumed == "working" {
		kept := []any{}
		previous := map[string]bool{}
		items, _ := jsonvalue.List(marker.Value("reported"))
		for _, item := range items {
			previous[jsonvalue.Str(item)] = true
		}
		for _, kind := range sortedKeys(previous) {
			if !Once[Outcome(kind)] {
				kept = append(kept, kind)
			}
		}
		marker.Set("reported", kept)
		marker.Delete("idle_reported")
		hold = nil
	}
	var reported map[string]bool
	state := ""
	if failure == nil || failure == "timeout" {
		if resultFile != "" || spec != nil || view.Assigned() {
			on := fileWaitOn{stop: changed, hold: hold, firm: held.HoldFirm}
			if view.Directory != "" {
				on.paths = []string{filepath.Join(view.Directory, RecordName)}
			}
			answer, err := waitingFileWait(lane, resultFile, marker, timeout, on)
			if err != nil {
				return "", false, err
			}
			if answer.State == "" && answer.Detail == "stopped" {
				return "", true, nil
			}
			state, failure = answer.State, answer.Detail
			if ReportedKnown {
				reported = map[string]bool{}
				for _, kind := range Reported {
					reported[kind] = true
				}
			}
			if !settled() {
				return "", true, nil
			}
			if state == "result" {
				return done(Finished(view, lane, resultFile, marker, note, closeOnDone, reported, snapshot, nil))
			}
			if found, ok := failure.(*jsonvalue.Object); state == "checkpoint" && ok {
				texts, _ := jsonvalue.List(found.Value("texts"))
				tell(view, "checkpoint", jsonvalue.NewObject("texts", orList(texts), "state", found.Value("state"),
					"checkpoints", merge(spec, jsonvalue.NewObject("log", orZero(found.Value("log")), "lines",
						orZero(found.Value("lines")))), "reported", nilSet(reported), "kinds", found.Value("kinds")))
				return CheckpointMessage(lane, found, note), false, nil
			}
		} else {
			settledState, why, err := waitingState(lane, nil, timeout)
			if err != nil {
				return "", false, err
			}
			state, failure = settledState, nilIfEmpty(why)
			if !settled() {
				return "", true, nil
			}
		}
		told := jsonvalue.NewObject("reported", nilSet(reported))
		detail := textOf(failure)
		switch {
		case state == "failed":
			spent, fields := waitQuotaOnFailure(lane, failure, "wait")
			tell(view, "failed", merge(jsonvalue.NewObject("line", failure), told, fields))
			before := ""
			if resultFile != "" {
				before = fmt.Sprintf(" before %s ended with a RESULT: line", resultFile)
			}
			return fmt.Sprintf("%s lane %s settled on a harness error%s: %s.%s Read its pane first (%s read %s): if "+
				"it only waits on its own job, re-arm with %s; otherwise fix the cause or report it, then send again.%s",
				MuxLabel(), lane, before, jsonvalue.Quote(cut(detail, 200)), note, Tool, lane, rearm, spent), false, nil
		case state == "job":
			if found, ok := failure.(*jsonvalue.Object); ok {
				tell(view, "job", merge(jsonvalue.NewObject("job", found.Value("job"), "age_s", found.Value("age_s"),
					"idle_s", found.Value("idle_s"), "state", found.Value("state")), told))
				Checkpointed, Notice = true, true
				return JobMessage(lane, resultFile, found, note, rearm), false, nil
			}
		case state == "quiet":
			tell(view, "quiet", merge(jsonvalue.NewObject("line", failure), told))
			return fmt.Sprintf("%s lane %s has been idle for %s min without a RESULT: line in %s and without a "+
				"background job of its own; its screen ends with %s.%s Read its pane (%s read %s): if it still waits "+
				"on a job of its own, re-arm with %s; otherwise answer or report.", MuxLabel(), lane,
				jsonvalue.FormatG(IdleGraceS/60), orDefault(resultFile, "None"), jsonvalue.Quote(cut(detail, 200)), note, Tool,
				lane, rearm), false, nil
		}
		if state != "" {
			if state == "blocked" {
				dialog := ""
				fields := told.Copy()
				if detail != "" {
					dialog = fmt.Sprintf(" The dialog says: %s.", jsonvalue.Quote(cut(detail, 300)))
					fields.Set("dialog", cut(detail, 300))
				}
				tell(view, "blocked", fields)
				return fmt.Sprintf("%s lane %s settled: blocked.%s%s Read the dialog in full (%s read %s): %s. Then "+
					"re-arm with %s.", MuxLabel(), lane, dialog, note, Tool, lane, DialogRule, rearm), false, nil
			}
			tell(view, "settled", merge(jsonvalue.NewObject("state", state), told))
			return fmt.Sprintf("%s lane %s settled: %s.%s %s", MuxLabel(), lane, state, note,
				strings.ReplaceAll(ToolWords(ReadResultHint), "{lane}", lane)), false, nil
		}
	} else if !settled() {
		return "", true, nil
	}
	errorText := textOf(failure)
	if errorText == "pane_gone" {
		if seen := unread(); seen != nil {
			return done(Finished(view, lane, resultFile, marker, note, closeOnDone, nil, snapshot, seen))
		}
		tell(view, "gone", jsonvalue.NewObject())
	}
	backend, _ := CurrentBackend()
	unresponsive := "\x00"
	if backend != nil {
		unresponsive = backend.Unresponsive()
	}
	switch {
	case errorText == "timeout":
		LeftWorking = true
		return fmt.Sprintf("%s lane %s: the %s-minute wait timed out.%s Inspect the lane, then re-arm with %s or "+
			"report; never drop it.", MuxLabel(), lane, jsonvalue.FormatG(minutes), note, rearm), false, nil
	case errorText != "" && strings.HasPrefix(errorText, unresponsive):
		LeftWorking = true
		return fmt.Sprintf("%s lane %s: %s did not answer in time (%s).%s The lane itself was not touched and may "+
			"still work: check the server (%s), then re-arm with %s.", MuxLabel(), lane, MuxLabel(), unresponsive, note,
			ServerStatusCommand(""), rearm), false, nil
	case errorText == "pane_gone":
		before := ""
		if resultFile != "" {
			before = fmt.Sprintf(" before %s ended with a RESULT: line", resultFile)
		}
		return fmt.Sprintf("%s lane %s: its pane exited or was closed%s.%s Read its result, then %s status; close %s "+
			"releases the record.", MuxLabel(), lane, before, note, Tool, lane), false, nil
	}
	shown := "None"
	if failure != nil {
		shown = jsonvalue.Str(failure)
	}
	LeftWorking = true // it neither settled nor exited: the lane may still work (#479)
	return fmt.Sprintf("%s lane %s: the wait failed (%s).%s Inspect the lane and its pane.", MuxLabel(), lane, shown,
		note), false, nil
}

func orList(items []any) []any {
	if items == nil {
		return []any{}
	}
	return items
}

// JobMessage is the job notice: idle past JobNoticeS on its own background job, not settled (exit 4).
func JobMessage(lane, resultFile string, found *jsonvalue.Object, note, rearm string) string {
	missing := "without settling"
	if resultFile != "" {
		missing = "without a RESULT: line in " + resultFile
	}
	return fmt.Sprintf("%s lane %s: JOB NOTICE: %s for %s min on its own background job %s, running %s min, %s.%s Not "+
		"settled, reported once per send: read its pane (%s read %s); if it still needs that job, re-arm with %s; if "+
		"it waits on nothing (a stray watcher or dev server), answer or tell it to stop the job.", MuxLabel(), lane,
		orDefault(found.Str("state"), "idle"), jsonvalue.FormatF(floatOf(found.Value("idle_s"))/60, 0),
		jsonvalue.Str(found.Value("job")), jsonvalue.FormatF(floatOf(found.Value("age_s"))/60, 0), missing, note, Tool, lane,
		rearm)
}

var _ = math.Inf

// waitTrace, when set, is told each wait_state and file_wait call a wait makes (the Python tests' spy on them).
var waitTrace func(call string, until []string)

func waitingState(target string, until []string, timeoutMS int) (string, string, error) {
	if waitTrace != nil {
		waitTrace("wait_state", until)
	}
	return WaitState(target, until, timeoutMS)
}

func waitingFileWait(lane, path string, marker *jsonvalue.Object, timeoutMS int, on fileWaitOn) (WaitAnswer, error) {
	if waitTrace != nil {
		waitTrace("file_wait", nil)
	}
	return fileWait(lane, path, marker, timeoutMS, on)
}

// waitQuotaOnFailure is QuotaOnFailure as a wait calls it (a seam: the Python test patches quota.on_failure).
var waitQuotaOnFailure = QuotaOnFailure
