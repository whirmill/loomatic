package lane

// `lane stop-guard --claude|--agy` (#556, #557): Claude Code's and agy's Stop hook, hidden (the installer's managed hooks
// run it, hconfig.StopGuardCommand and AgyStopGuardCommand). At turn end it answers one question from local files and pids: does this pane own an open
// lane whose outcome is still to come and that nothing armed here follows? If so it blocks the stop once, naming the
// lanes and the command that arms a wait. It waits for nothing (a hook that held the turn open and waited itself was
// rejected: the owner's messages queued behind it), calls no multiplexer (but for a session that a shared Codex app-server
// runs, whose pane its variables do not tell: callerPane) and no other machine, and lets the stop through on any error:
// it must never trap a session.

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// StopGuardCommand is the hidden command's name.
const StopGuardCommand = "stop-guard"

// stopGuardQuietS is how long the guard stays silent after a block while the same lanes stay uncovered: a session that
// cannot arm a wait is told once, not at every turn. A stop with nothing uncovered ends that spell at once.
const stopGuardQuietS = 600.0

// stopGuardMinutes is the re-arm command's bound.
const stopGuardMinutes = 240

// stopGuardMax bounds the payload read; stopGuardNames the lanes the reason names.
const (
	stopGuardMax   = 4 << 20
	stopGuardNames = 8
)

// The guard's process checks stay well under the hook's timeout (10 s, hconfig): stopGuardPS bounds one ps call,
// stopGuardBudget (a seam) is how long after the first one another may still start; a look for the caller's pane ends by it.
const stopGuardPS = 2 * time.Second

var stopGuardBudget = 4 * time.Second

// stopGuardIn is the hook's stdin (a seam).
var stopGuardIn io.Reader = os.Stdin

// stopHarness is one harness's side of the guard: its Stop input (nil lets the stop through), the decision that blocks a
// stop, and what the session is told to run.
type stopHarness struct {
	read     func(data []byte) *stopPayload
	decision string
	command  func(who string) string
}

var stopHarnesses = map[string]stopHarness{
	"--claude": {readClaudeStop, "block", claudeStopCommand},
	"--agy":    {readAgyStop, "continue", agyStopCommand},
}

// stopPayload is what the guard reads of a Stop input, in Claude Code's names: whether a stop hook already continued this
// turn, and the session's background tasks (documented as those in flight, each with its status; agy names none).
type stopPayload struct {
	Active bool `json:"stop_hook_active"`
	Tasks  []struct {
		Command string `json:"command"`
		Status  string `json:"status"`
	} `json:"background_tasks"`
}

func readClaudeStop(data []byte) *stopPayload {
	var payload *stopPayload
	if json.Unmarshal(data, &payload) != nil {
		return nil
	}
	return payload
}

// agyTurnOver is agy's terminationReason for a turn the model ended itself. Any other (USER_CANCELED, the owner's
// interrupt; ERROR; a limit) is no stop to hold.
const agyTurnOver = "NO_TOOL_CALL"

// readAgyStop reads agy's Stop input (its bundled hooks.md, 1.6.1). Its fullyIdle says only that some background task
// runs, not which: it covers no lane.
func readAgyStop(data []byte) *stopPayload {
	var payload struct {
		Active bool   `json:"continuationActive"`
		Reason string `json:"terminationReason"`
	}
	if json.Unmarshal(data, &payload) != nil || payload.Reason != agyTurnOver {
		return nil
	}
	return &stopPayload{Active: payload.Active}
}

// StopGuardMain is the hook: the harness's block answer on stdout, or nothing. Always exit 0.
func StopGuardMain(argv []string) (code int) {
	defer func() { recover() }() // fails open: any panic lets the stop through
	if len(argv) != 1 {
		return 0
	}
	harness, known := stopHarnesses[argv[0]]
	if !known || loadConfig() != nil {
		return 0
	}
	data, err := io.ReadAll(io.LimitReader(stopGuardIn, stopGuardMax+1))
	if err != nil || len(data) > stopGuardMax {
		return 0
	}
	payload := harness.read(data)
	if payload == nil {
		return 0
	}
	until := time.Now().Add(stopGuardBudget)
	defer stopGuardProcesses(until)()
	if callerPane(StopGuardCommand, false, time.Until(until)); codexOwn.why != "" {
		return 0
	}
	reason := stopReason(payload, harness.command)
	if reason == "" {
		return 0
	}
	encoder := json.NewEncoder(stdout)
	encoder.SetEscapeHTML(false)
	encoder.Encode(struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}{harness.decision, reason})
	return 0
}

// stopGuardProcesses makes a process check that cannot tell end the guard, the stop let through: a ps that fails or
// times out reads as "not running" to every other caller (RunningWait), which here would block a covered session. It
// panics to StopGuardMain's recover; the function it returns undoes it.
func stopGuardProcesses(until time.Time) func() {
	command, rows, timeout := psCommand, processRows, psTimeout
	psTimeout = stopGuardPS
	psCommand = func(pid int64) (string, bool) {
		if !time.Now().Before(until) {
			panic("stop-guard: out of time")
		}
		out, ok := command(pid)
		if !ok {
			panic("stop-guard: ps gave no answer")
		}
		return out, true
	}
	processRows = func(pids ...int64) (map[int64]processRow, bool) { // a listener's
		if !time.Now().Before(until) {
			panic("stop-guard: out of time")
		}
		out, ok := rows(pids...)
		if !ok {
			panic("stop-guard: ps gave no answer")
		}
		return out, true
	}
	return func() { psCommand, processRows, psTimeout = command, rows, timeout }
}

// stopReason is why this stop is blocked, "" to let it through.
func stopReason(payload *stopPayload, command func(who string) string) string {
	who := hookCaller()
	if who == "" {
		return ""
	}
	lanes := uncoveredLanes(who, payload, func(int64) bool { return true })
	stamp := stopGuardStamp(who)
	if len(lanes) == 0 {
		os.Remove(stamp) // the spell is over: the same lanes uncovered again later are told again
		return ""
	}
	if payload.Active || stopGuardTold(stamp, lanes) {
		return ""
	}
	reason := stopGuardReason(lanes, command(who)) // it may run ps: before the stamp, so that a failure leaves none
	// Written before the block: a stamp that cannot be kept would block again and again.
	if shared.WritePrivate(stamp, []byte(jsonvalue.Dump(jsonvalue.NewObject("time", now(), "lanes",
		stringsAny(lanes)))), false) != nil {
		return ""
	}
	return reason
}

// hookCaller is the pane a harness's hook runs for, by its variables; "" outside Rex and Herdr and in a lane that has no
// lanes of its own (a worker's or an advisor's).
func hookCaller() string {
	if os.Getenv("REX_BLOCK") == "" && (os.Getenv("HERDR_ENV") != "1" || os.Getenv("HERDR_PANE_ID") == "") {
		return ""
	}
	if lane, inside := shared.LaneCaller(nil); inside {
		if sub, _ := CoordinatorLane(lane); sub == nil {
			return ""
		}
	}
	who, err := CallerName(nil, nil)
	if err != nil {
		return ""
	}
	return who
}

// uncoveredLanes are who's open lanes (MineLanes) with an outcome still to come that nothing armed here follows.
func uncoveredLanes(who string, payload *stopPayload, wakes func(pid int64) bool) []string {
	panes := []string{who}
	if pane := CoordinatorPane(); pane != "" && pane != who {
		panes = append(panes, pane)
	}
	var lanes []string
	for _, lane := range MineLanes(panes) {
		if !outcomeDelivered(lane, who) && !stopCovered(lane, who, payload, wakes) {
			lanes = append(lanes, lane)
		}
	}
	return lanes
}

// outcomeDelivered is whether who has the current send's result, so that nothing is left to wait for (an ended wait
// prints no NoNetLine then either). By who's own cursor, never the record's delivered, which another caller's read sets
// too (CallerDelivered); a new send starts it over. A lane of another machine: the cursor kept here. An advisor lane is never finished: its checkpoints come at any time.
func outcomeDelivered(lane, who string) bool {
	if pointer := Pointer(lane); pointer != nil {
		return !AdviseRecord(pointer) && deliveredHere(lane, who)
	}
	if AdviseLane(lane) {
		return false
	}
	view := ViewOf(lane, who, nil, false)
	path := view.ResultPath()
	if path == "" {
		return false
	}
	line, sha := ReadResult(expandUser(path))
	return line != "" && CallerDelivered(view.Marker(), sha)
}

// stopCovered is whether something armed here wakes who about lane: its --mine watch, or its listener while that is
// really alive (MineCoverage), its wait or watch on the lane (for a lane of another machine, the local process that
// forwards it, the listener's stream included: that machine is never asked), or a
// background task of the session still running one (its pid marker may not be written yet when the turn ends at once). One
// that is settling counts: it is about to end, which wakes the session. wakes is whether a process's end reaches the session
// asked about.
func stopCovered(lane, who string, payload *stopPayload, wakes func(pid int64) bool) bool {
	for _, task := range payload.Tasks {
		if (task.Status == "running" || task.Status == "") && task.Command != "" && WaitsOn(task.Command, lane) {
			return true
		}
	}
	if mine := MineCoverage(lane, who); mine != nil && wakes(mine.PID) {
		return true
	}
	waits := func(marker string) bool {
		wait := RunningWait(marker, lane)
		return wait != nil && wakes(wait.PID)
	}
	if meta, err := LaneMeta(lane); err == nil {
		if waits(filepath.Join(meta, WaitPrefix+who+".pid")) || waits(filepath.Join(meta, WatchPrefix+who+".pid")) {
			return true
		}
	}
	// the markers that name no caller in their file name: a watch's says who armed it, when it knows
	if watch := RunningWatch(StatePath(lane, ".watch"), lane); watch != nil && (watch.By == "" || watch.By == who) && wakes(watch.PID) {
		return true
	}
	return waits(StatePath(lane, ".pid"))
}

// stopGuardStamp is where the guard keeps the last block of who's pane (a dot name, never a lane's).
func stopGuardStamp(who string) string {
	return filepath.Join(StateDir(), ".stop-guard-"+guardSafe(who))
}

// stopGuardTold is whether the stamp's block named the same lanes less than stopGuardQuietS ago.
func stopGuardTold(stamp string, lanes []string) bool {
	record := readJSON(stamp)
	if record == nil {
		return false
	}
	at, ok := jsonvalue.Float(record.Value("time"))
	age := now() - at
	return ok && age >= 0 && age < stopGuardQuietS && equalStrings(jsonvalue.Strings(record.Value("lanes")), lanes)
}

// stopGuardReason is what the session reads: the lanes, and what covers them.
func stopGuardReason(lanes []string, command string) string {
	var names []string
	for _, lane := range lanes[:min(len(lanes), stopGuardNames)] {
		if pointer := Pointer(lane); pointer != nil {
			lane += " (on " + jsonvalue.Str(pointer.Value("machine")) + ")"
		}
		names = append(names, lane)
	}
	if more := len(lanes) - len(names); more > 0 {
		names = append(names, fmt.Sprintf("%d more", more))
	}
	return fmt.Sprintf("No live wait or watch covers your open lane(s) %s: nothing wakes you when one reports, asks or "+
		"ends. %s, then end your turn; close a lane you no longer need (%s close <lane>).", strings.Join(names, ", "),
		command, Tool)
}

func claudeStopCommand(string) string {
	return fmt.Sprintf("Run `%s watch --mine --timeout-min %d` as its own background command (run_in_background)", Tool,
		stopGuardMinutes)
}

// agyStopCommand is agy's: the wait, for the lanes its listener does not tell it of. `lane start` ensures that one (#592);
// a live one covers every lane it can serve (listenerOn): what is left is on a machine its stream does not serve now.
func agyStopCommand(who string) string {
	why := fmt.Sprintf("Your listener does not run (your next %s start ensures it)", Tool)
	if running := LiveListener(who); running != nil {
		why = fmt.Sprintf("Your listener (pid %d) runs, but its stream to that machine does not serve them now",
			running.listener.pid)
	}
	return why + ": " + agyWait()
}
