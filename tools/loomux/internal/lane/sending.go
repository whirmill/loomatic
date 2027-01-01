package lane

// `lane send` and `wait` (sending.py): submit a prompt, then wait on the lane here or in a detached process. Go cannot
// fork: the detached wait is this program run again (Detach) with what the submission left, and resumes at the wait.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// ArgError is a command line the command refuses as argparse's parser.error would: usage, then the message, exit 2.
type ArgError struct{ Message string }

func (e *ArgError) Error() string { return e.Message }

func argError(format string, args ...any) error { return &ArgError{fmt.Sprintf(format, args...)} }

// SendArgs are send's and wait's arguments.
type SendArgs struct {
	Command       string // "send" or "wait"
	Lane          string
	Text          *string
	TextFile      *string
	Brief         bool
	NewResult     bool
	NoWait        bool
	CloseOnDone   bool
	Foreground    bool
	Thread        string
	NoDetach      bool
	TimeoutMin    float64
	AsName        *string
	NoCheckpoints bool
	// Bound is the instance a reroute's brief resend is bound to (#651: BoundIdentity of the restart's new lane); an
	// ordinary send has none.
	Bound *jsonvalue.Object
}

// sendBound is the instance a send submits to only: a reroute's resend's, else the one the caller's pointer binds for a
// send forwarded here; nil for an ordinary send typed here.
func sendBound(args *SendArgs) *jsonvalue.Object {
	if args.Bound != nil {
		return args.Bound
	}
	return expectedHere(args.Lane)
}

// boundSendRefused refuses a bound send whose lane is not its instance: nothing was sent.
func boundSendRefused(lane, refusal string) int {
	Log(StatePath(lane, ".log"), "send refused: "+refusal)
	fmt.Fprintf(stderr, "%s lane %s: refused: %s; nothing was sent.\n", MuxLabel(), lane, refusal)
	return notSent()
}

// beforeBoundSubmit runs after a send's early checks, before boundSubmit (a test seam: the name replaced in between).
var beforeBoundSubmit = func(string) {}

// boundSubmit holds the lane's start/close claim from the identity check to the submission, so no close or start of
// the name runs between them (#651): the release, or a refusal. A send with no bound instance takes nothing.
func boundSubmit(lane string, bound *jsonvalue.Object) (func(), string, error) {
	if bound == nil {
		return func() {}, "", nil
	}
	claimed, release, err := LaneClaim(lane)
	if err != nil {
		return nil, "", err
	}
	if !claimed {
		return nil, fmt.Sprintf("another %s start or close of %s is running", Tool, lane), nil
	}
	refusal := ""
	err = RecordsLocked(nil, true, func() error {
		if current := StartRecord(lane); !SameIdentity(current, bound) {
			refusal = fmt.Sprintf("its start record is not the instance this send is bound to (pane %s): the name was "+
				"closed or started again", jsonvalue.Str(bound.Value("pane_id")))
		}
		return nil
	})
	if err != nil || refusal != "" {
		release()
		return nil, refusal, err
	}
	return release, "", nil
}

func notSent() int {
	if ForwardResult != nil {
		ForwardResult.Set("send_refused", true)
	}
	return 1
}

func unrecorded(lane string, err error) int {
	Log(StatePath(lane, ".log"), "send refused: no assignment record: "+errText(err))
	fmt.Fprintf(stderr, "%s lane %s: refused: its assignment record cannot be kept (%s), so a wait could not tell its "+
		"result from an older one; nothing was sent. Check %s (%s) and send again once it names the pane's instance.\n",
		MuxLabel(), lane, errText(err), MuxLabel(), ServerStatusCommand(""))
	return notSent()
}

func noPane(lane string) int {
	Log(StatePath(lane, ".log"), "send refused: no pane instance to key its assignment record to (agent_not_found)")
	fmt.Fprintf(stderr, "%s lane %s: refused: no live pane to key its assignment record to (agent_not_found: its pane is "+
		"gone, or no agent has the name); nothing was sent. Inspect the lane and its pane.\n", MuxLabel(), lane)
	return notSent()
}

// printTo is print(text, file=None if foreground else sys.stderr).
func printTo(foreground bool, text string) {
	if foreground {
		fmt.Fprintln(stdout, text)
	} else {
		fmt.Fprintln(stderr, text)
	}
}

// SendOrWait submits a prompt (send), then waits on the lane here or in a detached process.
func SendOrWait(args *SendArgs) (int, error) {
	if args.TimeoutMin <= 0 {
		return 0, argError("--timeout-min must be positive")
	}
	Delivery, Checkpointed, Notice, LeftWorking = nil, false, false, false
	clearCall()
	who, err := CallerName(CallerEnv(), args.AsName)
	if err != nil {
		return 0, callerRefusal(err)
	}
	var remote *jsonvalue.Object
	if Forwarded == nil && LaneName.MatchString(args.Lane) {
		if remote, err = CheckedLane(args.Lane); err != nil {
			return 0, err
		}
	}
	resumed := DetachedState()
	if resumed != nil {
		return armAndWait(args, who, remote, resumed)
	}
	resultPath := ""
	if args.Command == "send" {
		given := 0
		for _, set := range []bool{args.Text != nil, args.TextFile != nil, args.Brief} {
			if set {
				given++
			}
		}
		if given != 1 {
			return 0, argError("send takes the text, --file PATH or --brief, exactly one of them")
		}
		if args.Brief && args.NewResult {
			return 0, argError("--brief waits on the brief's result file: it excludes --new-result")
		}
		if args.Brief && remote == nil {
			record := LaneRecord(args.Lane)
			if !record.Truthy("brief") || !record.Truthy("brief_result") {
				return 0, argError("--brief: no brief for %s (%s brief writes it)", args.Lane, Tool)
			}
			text := Kickoff(record)
			args.Text, resultPath = &text, jsonvalue.Str(record.Value("brief_result"))
		}
		if args.TextFile != nil {
			data, err := os.ReadFile(expandUser(*args.TextFile))
			if err == nil && !utf8Valid(string(data)) {
				err = fmt.Errorf("'utf-8' codec can't decode bytes: invalid start byte")
			}
			if err != nil {
				return 0, argError("--file %s: %s", *args.TextFile, osErrorText(err))
			}
			text := pyRstrip(strings.TrimPrefix(string(data), "\uFEFF"))
			if strings.TrimSpace(text) == "" {
				return 0, argError("--file %s is empty: nothing to send", *args.TextFile)
			}
			args.Text = &text
		}
	}
	noWait := args.Command == "send" && args.NoWait
	if noWait && (args.CloseOnDone || args.Foreground || args.Thread != "") {
		return 0, argError("--no-wait arms no wait: it excludes --close-on-done, --foreground and --thread")
	}
	if !noWait && !args.Foreground && args.Thread == "" {
		args.Thread = os.Getenv("CODEX_THREAD_ID")
		args.Foreground = args.Thread == "" && os.Getenv("CLAUDE_CODE_SESSION_ID") != ""
	}
	if !noWait && !args.Foreground && args.Thread == "" {
		return 0, argError("no Codex thread: run it from a Codex shell command or pass --thread; Claude Code " +
			"(CLAUDE_CODE_SESSION_ID), Pi (the lane_wait tool) and Antigravity wait with --foreground")
	}
	if args.Foreground && AsyncList() {
		fmt.Fprintf(stderr, "%s %s %s: %s\n", Tool, args.Command, args.Lane, AsyncRefusal)
		Log(StatePath(args.Lane, ".log"), fmt.Sprintf("refused %s: run as `... &` in a compound shell command",
			args.Command))
		Notify(fmt.Sprintf("%s %s %s refused", Tool, args.Command, args.Lane), "It ran as `... &` inside a compound "+
			"shell command; nothing was sent. Run one command per lane (or send --no-wait).")
		return 1, nil
	}
	snapshot := StartRecord(args.Lane)
	if args.Command == "send" && args.Bound != nil && Forwarded == nil {
		if refusal := boundRefusal(args.Lane, "send", remote, args.Bound); refusal != "" {
			return boundSendRefused(args.Lane, refusal), nil
		}
	}
	if bound := sendBound(args); args.Command == "send" && remote == nil && bound != nil &&
		!SameIdentity(snapshot, bound) {
		return boundSendRefused(args.Lane, fmt.Sprintf("its start record is not the instance this send is bound to "+
			"(pane %s): the name was closed or started again", jsonvalue.Str(bound.Value("pane_id")))), nil
	}
	if args.CloseOnDone && (AdviseRecord(snapshot) || AdviseRecord(remote)) {
		return 0, Fail("--close-on-done is refused for an advisor lane (class %s): an advisor stays open between "+
			"consultations; end it with %s close %s; nothing was sent or armed", ClassAdvise, Tool, args.Lane)
	}
	UseRecord(snapshot)
	view := &View{Target: args.Lane, Who: who}
	if remote == nil {
		view = ViewOf(args.Lane, who, snapshot, true)
	}
	pidPath, err := view.PidPath()
	if err != nil {
		return 0, err
	}
	running := RunningWait(pidPath, args.Lane)
	note := ""
	if args.Command == "send" && args.NewResult && !LaneName.MatchString(args.Lane) {
		return 0, argError("--new-result needs the lane's name, not a pane ID")
	}
	if args.CloseOnDone && !(args.Command == "send" && (args.NewResult || args.Brief)) &&
		((remote == nil && view.ResultPath() == "") || (remote != nil && args.Command == "send")) {
		return 0, argError("--close-on-done needs a result file (send --new-result or --brief, or an assignment that " +
			"names one): only a RESULT: done line closes a lane")
	}
	var plan *Assigning
	if args.Command == "send" && remote == nil {
		briefPath := ""
		if args.Brief {
			briefPath = resultPath
		}
		if view.Error != "" {
			return unrecorded(args.Lane, Fail("%s", view.Error)), nil
		}
		if view.Directory != "" && view.Where != nil {
			plan, err = AssigningFor(args.Lane, snapshot, briefPath, args.NewResult, view.Directory, view.Where)
			if err != nil {
				return unrecorded(args.Lane, err), nil
			}
		}
		if plan == nil {
			return noPane(args.Lane), nil
		}
		if refused := AssignmentRefusal(plan, briefPath); refused != "" {
			return 0, argError("%s", refused)
		}
	}
	checkpoints := !args.NoCheckpoints
	if args.Command == "send" && args.Brief && remote == nil {
		text := Kickoff(LaneRecord(args.Lane))
		args.Text = &text
	}
	path := StatePath(args.Lane, ".log")
	os.MkdirAll(filepath.Dir(path), 0o777)
	if snapshot.Len() > 0 {
		if backend, err := CurrentBackend(); err == nil && backend.RestoresIdentity() {
			LaneLook(args.Lane, true, snapshot)
		}
	}
	if args.Command == "send" && remote != nil {
		machine := jsonvalue.Str(remote.Value("machine"))
		submitted, err := ForwardSend(args.Lane, derefOr(args.Text, ""), args.Brief, args.NewResult, remote)
		if err != nil {
			return 0, err
		}
		if submitted.Code == 2 && submitted.Refused() == "" {
			Log(path, fmt.Sprintf("send to %s refused on %s: %s", args.Lane, machine, LastError(submitted)))
			return 2, nil
		}
		if submitted.Code != 0 {
			failure := strings.TrimSpace(submitted.Stdout + submitted.Stderr)
			if failure == "" {
				failure = fmt.Sprintf("send on %s failed", machine)
			}
			Log(path, fmt.Sprintf("sent to %s on %s: %s", args.Lane, machine, cut(failure, 300)))
			refusedThere := submitted.Trailer != nil && submitted.Trailer.Truthy("send_refused")
			if !refusedThere {
				printTo(args.Foreground, failure)
			}
			if submitted.Refused() != "" || refusedThere || !args.Foreground {
				return 1, nil
			}
			return 0, nil
		}
		Log(path, fmt.Sprintf("sent to %s on %s", args.Lane, machine))
		sendID, _ := submitted.Trailer.Object("send_ids").Value(args.Lane).(string)
		DropStaleCursors(args.Lane, sendID)
		NoteForwardedSend(args.Lane, sendID) // before it reads the caller's markers here (#444)
		if noWait {
			text := remoteCoverage(args.Lane, who, pidPath, strings.TrimRight(submitted.Stdout, "\n"))
			fmt.Fprintln(stdout, text)
			if line := NoNetLine(args.Lane); line != "" && strings.Contains(text, " No wait is armed: ") {
				fmt.Fprintln(stdout, line)
			}
			return 0, nil
		}
	} else if args.Command == "send" && args.NewResult {
		allocated, err := NewResultFile(args.Lane)
		if err != nil {
			fmt.Fprintf(stderr, "%s lane %s: no result file allocated (%s); nothing was sent.\n", MuxLabel(), args.Lane,
				errText(err))
			return notSent(), nil
		}
		resultPath = allocated
		text := *args.Text + fmt.Sprintf("\n\nWrite your whole result to %s, in English; its last line is "+
			"`RESULT: done` or `RESULT: BLOCKED <reason>`, with nothing after it.", resultPath)
		args.Text = &text
		note = fmt.Sprintf(" New result file %s.", resultPath)
	}
	if args.Command == "send" && remote == nil {
		code, done, err := submitSend(args, who, plan, snapshot, resultPath, path, &note, pidPath, noWait, checkpoints)
		if done || err != nil {
			return code, err
		}
	}
	by := fmt.Sprintf("%s %s", Tool, args.Command)
	replaced, err := ReplaceRunning(pidPath, running, by)
	if err != nil {
		return 0, err
	}
	if replaced != nil {
		Log(path, fmt.Sprintf("replaced the earlier wait pid=%d", *replaced))
	}
	// thread: the copy re-runs this argv, which may name none (CODEX_THREAD_ID resolved it here; the Python's forked
	// child kept it in memory).
	state := jsonvalue.NewObject("note", note, "result", resultPath, "snapshot", snapshot, "thread", args.Thread)
	if args.Foreground {
		ownGroup()
	} else if !args.NoDetach {
		detached, _, err := Detach(state)
		if err != nil {
			return 0, err
		}
		if !detached {
			fmt.Fprintf(stdout, "armed: %s %s %s wakes Codex thread %s within %s min; log %s.%s\n", Tool, args.Command,
				args.Lane, args.Thread, jsonvalue.FormatG(args.TimeoutMin), path, note)
			return 0, nil
		}
	}
	return waitArmed(args, who, remote, view, snapshot, note, resultPath, pidPath, path, checkpoints)
}

// submitSend is a local send's submission: (exit code, whether the command ends here).
func submitSend(args *SendArgs, who string, plan *Assigning, snapshot *jsonvalue.Object, resultPath, path string,
	note *string, pidPath string, noWait, checkpoints bool) (int, bool, error) {
	sent := now()
	marker := jsonvalue.NewObject("time", sent)
	spec, err := checkpointSpecChecked(args.Lane, marker, checkpoints)
	if err != nil {
		printTo(args.Foreground, fmt.Sprintf("%s lane %s: %s; nothing was sent.", MuxLabel(), args.Lane, errText(err)))
		if args.Foreground {
			return 0, true, nil
		}
		return 1, true, nil
	}
	if spec != nil {
		marker.Set("checkpoints", spec)
	}
	beforeBoundSubmit(args.Lane)
	release, refusal, err := boundSubmit(args.Lane, sendBound(args))
	if err != nil {
		return 0, true, err
	}
	if refusal != "" {
		return boundSendRefused(args.Lane, refusal), true, nil
	}
	submitted := false
	defer func() {
		if !submitted {
			release()
		}
	}()
	if plan != nil {
		if _, err := plan.Begin(resultPath, spec, &sent); err != nil {
			if isKind(err, lockBusyErr) {
				fmt.Fprintf(stderr, "%s lane %s: state lock busy: nothing was sent (not a lane result).\n", MuxLabel(),
					args.Lane)
				return notSent(), true, nil
			}
			if isLane(err) {
				return 0, true, err
			}
			return unrecorded(args.Lane, err), true, nil
		}
	}
	failure, submittedNote, shown, err := Submit(args.Lane, *args.Text)
	submitted = true
	release() // the submission is made: a close or start of the name may run again
	if err != nil {
		return 0, true, err
	}
	*note += submittedNote
	if plan != nil && plan.Snapshot != nil {
		if line, err := plan.Submitted(failure, shown); err != nil {
			Log(path, "assignment not updated after the submission: "+errText(err))
		} else {
			Log(path, "assignment: "+line)
		}
	}
	if failure != nil {
		Log(path, fmt.Sprintf("sent to %s: %s", args.Lane, *failure))
	} else {
		Log(path, fmt.Sprintf("sent to %s%s", args.Lane, *note))
	}
	var sentID any
	if plan != nil && plan.Snapshot != nil {
		sentID = plan.Snapshot.Value("send_id")
	}
	if id, ok := sentID.(string); ok && ForwardResult != nil && failure == nil {
		ids, _ := ForwardResult.Value("send_ids").(*jsonvalue.Object)
		if ids == nil {
			ids = jsonvalue.NewObject()
			ForwardResult.Set("send_ids", ids)
		}
		ids.Set(args.Lane, id)
	}
	outcome := any(nil)
	if failure != nil {
		outcome = "failed"
	} else if shown != "" {
		outcome = shown
	}
	UsageRecord("send", "target", args.Lane, "send_id", sentID, "caller", who, "backend", backendName(), "kind",
		snapshot.Value("kind"), "outcome", outcome, "armed", !noWait)
	if failure != nil {
		printTo(args.Foreground, *failure)
		if args.Foreground {
			return 0, true, nil
		}
		return 1, true, nil
	}
	if noWait {
		coverage := Coverage(args.Lane, who, pidPath)
		fmt.Fprintf(stdout, "%s lane %s: sent (--no-wait).%s%s\n", MuxLabel(), args.Lane, *note, coverage)
		if line := NoNetLine(args.Lane); line != "" && strings.HasPrefix(coverage, " No wait is armed: ") {
			fmt.Fprintln(stdout, line)
		}
		return 0, true, nil
	}
	return 0, false, nil
}

// Coverage is what a send --no-wait says of the caller's wait or watch on the lane (never another caller's), read
// once the record holds the send (#444): it carries on (it follows the record's send), unless it is settling, already
// delivering an outcome of the send before: then it wakes the caller with that outcome, and the caller re-arms (the
// wait's message, the watch's Re-arm line, names the lane: its record moved while it settled). A live listener of the
// caller's that follows the lane carries on too.
func Coverage(lane, who, pidPath string) string {
	settling := ""
	if running := RunningWait(pidPath, lane); running != nil {
		if !running.Settling {
			return fmt.Sprintf(" The armed wait (pid %d) carries on.", running.PID)
		}
		settling = fmt.Sprintf(" Your wait (pid %d) is delivering the outcome of the send before and will wake you: "+
			"when it does, re-arm: %s.", running.PID, RearmCommand(lane))
	}
	if LaneName.MatchString(lane) && Pointer(lane) == nil {
		if meta, err := LaneMeta(lane); err == nil {
			if marker, err := WatchMarker(meta, who); err == nil {
				if running := RunningWatch(marker, lane); running != nil && !running.Settling {
					return fmt.Sprintf(" Your watch (pid %d) carries on.", running.PID)
				} else if running != nil && settling == "" {
					settling = fmt.Sprintf(" Your watch (pid %d) is delivering the outcome of the send before and "+
						"will wake you: when it does, re-arm with its Re-arm line (it names %s).", running.PID, lane)
				}
			}
		}
	}
	if running := MineCoverage(lane, who); running != nil && !running.Settling && !laneWatchSettling(lane, who,
		running.PID) { // before it saw the lane too
		return fmt.Sprintf(" Your %s (pid %d) carries on.", running.kind(), running.PID)
	} else if running != nil && settling == "" {
		settling = fmt.Sprintf(" Your watch (pid %d) is delivering the outcome of the send before and will wake you: "+
			"when it does, re-arm with its Re-arm line (%s watch --mine follows %s).", running.PID, Tool, lane)
	}
	if settling != "" {
		return settling
	}
	if LaneName.MatchString(lane) && OwnerFacing(StartRecord(lane)) {
		return " It answers to the owner in its pane: arm no wait on it."
	}
	if Forwarded == nil && rewoken(lane) { // the caller's machine rewrites the line below (remoteCoverage)
		return rewokenCoverage()
	}
	return fmt.Sprintf(" No wait is armed: %s wait %s, or %s watch.", Tool, lane, Tool)
}

// rewokenCoverage is Coverage's answer for a lane whose events the caller's rewake hook tells it.
func rewokenCoverage() string {
	return " Its events reach you by themselves: " + rewokenNoWait() + "."
}

// laneWatchSettling is whether the lane's watch marker of who here names pid settling: a --mine watch whose lane
// marker says it delivers an outcome does, whatever its own marker says.
func laneWatchSettling(lane, who string, pid int64) bool {
	if !LaneName.MatchString(lane) {
		return false
	}
	meta, err := LaneMeta(lane)
	if err != nil {
		return false
	}
	marker, err := WatchMarker(meta, who)
	if err != nil {
		return false
	}
	running := RunningWatch(marker, lane)
	return running != nil && running.PID == pid && running.Settling
}

// remoteCoverage is what a send --no-wait to a lane of another machine says: its machine's line, which knows no wait
// or watch of this one, unless the caller's own wait here on the lane (pidPath, its directory here: a forwarded wait
// follows the record's send there) or --mine watch here follows it, or that watch is settling (it delivers an outcome
// and wakes the caller, its Re-arm line naming the lane).
func remoteCoverage(lane, who, pidPath, text string) string {
	at := strings.Index(text, " No wait is armed: ")
	if at < 0 {
		return text
	}
	covered := ""
	if running := RunningWait(pidPath, lane); running != nil && !running.Settling {
		covered = fmt.Sprintf(" The armed wait (pid %d) carries on.", running.PID)
	} else if running := MineCoverage(lane, who); running != nil && !running.Settling {
		covered = fmt.Sprintf(" Your %s (pid %d) carries on.", running.kind(), running.PID)
	} else if running != nil {
		covered = fmt.Sprintf(" Your watch (pid %d) is delivering the outcome of the send before and will wake you: "+
			"when it does, re-arm with its Re-arm line (%s watch --mine follows %s).", running.PID, Tool, lane)
	}
	if covered == "" && rewoken(lane) {
		covered = rewokenCoverage()
	}
	if covered == "" {
		return text
	}
	rest := text[at:]
	if end := strings.Index(rest, "\n"); end >= 0 {
		return text[:at] + covered + rest[end:]
	}
	return text[:at] + covered
}

// checkpointSpecChecked is checkpoint_spec(..., fresh=True, watched=checkpoints), its LaneError returned.
func checkpointSpecChecked(lane string, marker *jsonvalue.Object, watched bool) (spec *jsonvalue.Object, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			if laneErr, ok := recovered.(*LaneError); ok {
				spec, err = nil, laneErr
				return
			}
			panic(recovered)
		}
	}()
	return CheckpointSpec(lane, marker, true, watched), nil
}

func backendName() any {
	if backend, err := CurrentBackend(); err == nil {
		return backend.Name()
	}
	return nil
}

// armAndWait is the detached copy's part: the wait the original armed, never a second submission.
func armAndWait(args *SendArgs, who string, remote, state *jsonvalue.Object) (int, error) {
	if args.Thread == "" {
		args.Thread = state.Str("thread")
	}
	snapshot, _ := state.Value("snapshot").(*jsonvalue.Object)
	if snapshot == nil {
		snapshot = jsonvalue.NewObject()
	}
	UseRecord(snapshot)
	view := &View{Target: args.Lane, Who: who}
	if remote == nil {
		view = ViewOf(args.Lane, who, snapshot, true)
	}
	pidPath, err := view.PidPath()
	if err != nil {
		return 0, err
	}
	if _, _, err := Detach(nil); err != nil {
		return 0, err
	}
	return waitArmed(args, who, remote, view, snapshot, state.Str("note"), state.Str("result"), pidPath,
		StatePath(args.Lane, ".log"), !args.NoCheckpoints)
}

// waitMessage and stopExit are WaitMessage and a stopped wait's exit (seams: the Python tests patch
// sending.wait_message and os._exit).
var (
	waitMessage = WaitMessage
	stopExit    = os.Exit
)

// waitArmed arms the wait (its pid marker, its stop handler), waits and delivers the outcome.
func waitArmed(args *SendArgs, who string, remote *jsonvalue.Object, view *View, snapshot *jsonvalue.Object, note,
	resultPath, pidPath, path string, checkpoints bool) (int, error) {
	releasePid := func() { releaseMarker(Moved(pidPath)) }
	stopped := func(sig os.Signal) {
		Current.Terminate()
		message := StoppedMessage(args.Lane, pidPath)
		Log(Moved(path), fmt.Sprintf("stopped by %s: %s", signalName(sig), message))
		Delivery = nil
		releasePid()
		if args.Foreground {
			fmt.Fprintln(stdout, message)
		}
		runAtStop()
		if strings.Contains(message, fmt.Sprintf("(exit %d:", ReplacedExit)) {
			stopExit(ReplacedExit)
		}
		stopExit(0)
	}
	ReplacedMarkers = []string{ReplacedMarker(pidPath)}
	restore := installStop(stopped)
	unlessStopping(func() {
		os.MkdirAll(filepath.Dir(pidPath), 0o777)
		writeJSON(pidPath, jsonvalue.NewObject("pid", os.Getpid(), "lane", args.Lane))
	})
	var settled *View // the settling round's view: the send it delivers an outcome of (#444)
	waitSettling = func(on bool, view *View) {
		markSettling(Moved(pidPath), on)
		settled = view
	}
	defer func() { waitSettling = nil }()
	ArmLive(args.Lane)
	if remote == nil {
		view = Reread(view)
		UsageRecord("arm", "target", args.Lane, "send_id", view.SendID(), "caller", who, "backend", backendName(),
			"kind", snapshot.Value("kind"))
	}
	line := fmt.Sprintf("armed lane=%s timeout=%smin pid=%d", args.Lane, jsonvalue.FormatG(args.TimeoutMin), os.Getpid())
	if !args.Foreground {
		line += " thread=" + args.Thread
	}
	if judged := orDefault(resultPath, view.ResultPath()); judged != "" {
		line += " result=" + judged
	}
	if args.CloseOnDone {
		line += " close_on_done"
	}
	Log(path, line)
	var pending *Pending
	var message string
	forwardedCode := 0
	noted := "" // a forwarded wait's: the last send this machine forwarded the lane as it armed (#444)
	if remote != nil {
		noted = ForwardedSend(args.Lane)
		message, forwardedCode, pending = forwardWait(args.Lane, args.TimeoutMin, args.CloseOnDone, args.AsName, remote)
	} else {
		message = waitMessage(args.Lane, args.TimeoutMin, note, args.CloseOnDone, checkpoints, snapshot, view)
		path, pidPath = Moved(path), Moved(pidPath)
		for index, marker := range ReplacedMarkers {
			ReplacedMarkers[index] = Moved(marker)
		}
	}
	Log(path, message)
	releasePid()
	if (settled != nil && SentSince(settled)) || forwardedSentSince(args.Lane, noted, pending, message) {
		// sent to while it settled: that send said this wait wakes the caller
		rearm := SentWhileSettling(args.Lane)
		Log(path, rearm)
		message += "\n" + rearm
		LeftWorking = true // the lane works on that send with no wait armed (#479)
	}
	if line := waitGap(args.Lane, who, pending); line != "" {
		Log(path, line)
		message += "\n" + line
	}
	beginDelivering()
	defer func() {
		restore()
		endDelivering()
		clearCall()
	}()
	exitCode := 0
	announced, delivered := false, false
	if args.Foreground {
		_, err := fmt.Fprintln(stdout, message)
		delivered = err == nil
		if Checkpointed {
			exitCode = CheckpointExit
		}
		if remote != nil && forwardedCode != 0 && forwardedCode != CheckpointExit {
			exitCode = forwardedCode
		}
	} else {
		title := " needs its coordinator"
		if Notice {
			title = ": job notice"
		} else if Checkpointed {
			title = ": checkpoint"
		}
		woken := Wake(args.Lane, args.Thread, message, path, title)
		delivered, announced = woken == Queued, woken == Notified
	}
	commitDelivery(delivered, announced)
	if delivered && pending != nil {
		pending.Take()
	}
	return exitCode, nil
}

// forwardWait is ForwardWait (a seam: a test answers a forwarded wait as its machine would).
var forwardWait = ForwardWait

// forwardedSentSince is whether a forwarded wait on lane (noted: the send this machine last forwarded it as the wait
// armed) delivers the outcome of another send than one this machine forwarded it since: a send --no-wait while its
// answer came back (its machine's wait released without seeing it) read the caller's wait here and said it carries
// on (remoteCoverage, #444). Its machine's own line when it saw that send is never repeated.
func forwardedSentSince(lane, noted string, pending *Pending, message string) bool {
	if pending == nil || pending.Answer == nil || pending.Answer.Trailer == nil ||
		strings.Contains(message, fmt.Sprintf(" lane %s was sent to while this wait delivered", lane)) {
		return false
	}
	now := ForwardedSend(lane)
	if now == "" || now == noted {
		return false
	}
	items, _ := jsonvalue.List(pending.Answer.Trailer.Value("deliveries"))
	for _, item := range items {
		row, ok := item.(*jsonvalue.Object)
		if !ok || jsonvalue.Str(row.Value("target")) != lane {
			continue
		}
		if delivered, ok := row.Value("send_id").(string); ok && delivered != "" {
			return delivered != now
		}
	}
	return false
}

// SentWhileSettling is what a settling wait adds to its outcome once its markers are gone, when its lane's record
// holds a newer send than the one it delivers an outcome of: a send --no-wait told the caller it re-arms then (#444).
func SentWhileSettling(lane string) string {
	return fmt.Sprintf("%s lane %s was sent to while this wait delivered the outcome above: re-arm with %s.", MuxLabel(),
		lane, RearmCommand(lane))
}

// SettlingMarker is where the wait or watch whose pid marker is at path says it is settling: delivering an outcome of
// the send it judged, it follows no later send (#444). Its own file, so a replacement writing the pid marker is never
// raced by a rewrite of it.
func SettlingMarker(path string) string { return path + ".settling" }

// markSettling sets (on) or clears this process's settling marker beside the pid marker at path.
func markSettling(path string, on bool) {
	marker := SettlingMarker(path)
	if on {
		unlessStopping(func() { writeJSON(marker, jsonvalue.NewObject("pid", os.Getpid())) })
		return
	}
	if record := readJSON(marker); record != nil {
		if pid, ok := jsonvalue.Int(record.Value("pid")); ok && pid == int64(os.Getpid()) {
			removeMarker(marker)
		}
	}
}

// removeMarker is os.Remove for a wait's or watch's markers (a seam: a test reads the order they go in).
var removeMarker = os.Remove

// releaseMarker removes this process's pid marker at path, then its settling mark: a settling mark read unset beside a
// pid marker that still holds the same record was unset (RunningWait, RunningWatch: #444).
func releaseMarker(path string) {
	if record := readJSON(path); record != nil {
		if pid, ok := jsonvalue.Int(record.Value("pid")); ok && pid == int64(os.Getpid()) {
			if _, isBool := record.Value("pid").(bool); !isBool {
				removeMarker(path)
			}
		}
	}
	markSettling(path, false)
}

// markSettlingFor sets (on) or clears, for pid, the settling marker beside another process's pid marker at path: a
// local watch child's of its parent's (#444). It never overwrites a mark already naming pid, and clears only its own.
func markSettlingFor(path string, pid int64, on bool) {
	marker := SettlingMarker(path)
	if on {
		if !settlingPid(path, pid) {
			unlessStopping(func() { writeJSON(marker, jsonvalue.NewObject("pid", pid, "by", os.Getpid())) })
		}
		return
	}
	if by, ok := jsonvalue.Int(readJSON(marker).Value("by")); ok && by == int64(os.Getpid()) {
		os.Remove(marker)
	}
}

// settlingPid is whether the settling marker beside the pid marker at path names pid.
func settlingPid(path string, pid int64) bool {
	found, ok := jsonvalue.Int(readJSON(SettlingMarker(path)).Value("pid"))
	return ok && found == pid
}

// signalName is signal.Signals(signum).name.
func signalName(sig os.Signal) string {
	switch sig {
	case syscall.SIGTERM:
		return "SIGTERM"
	case syscall.SIGHUP:
		return "SIGHUP"
	case syscall.SIGINT:
		return "SIGINT"
	}
	return sig.String()
}
