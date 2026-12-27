package lane

// `lane stop-guard --claude` (#556): Claude Code's Stop hook, hidden (the installer's managed settings run it,
// hconfig.StopGuardCommand). At turn end it answers one question from local files and pids: does this pane own an open
// lane whose outcome is still to come and that nothing armed here follows? If so it blocks the stop once, naming the
// lanes and the command that arms a wait. It waits for nothing (a hook that held the turn open and waited itself was
// rejected: the owner's messages queued behind it), calls no multiplexer and no other machine, and lets the stop
// through on any error: it must never trap a session.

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
// stopGuardBudget (a seam) is how long after its first one another may still start.
const stopGuardPS = 2 * time.Second

var stopGuardBudget = 4 * time.Second

// stopGuardIn is the hook's stdin (a seam).
var stopGuardIn io.Reader = os.Stdin

// stopPayload is what the guard reads of Claude Code's Stop input: whether a stop hook already continued this turn, and
// the session's background tasks (documented as those in flight, each with its status).
type stopPayload struct {
	Active bool `json:"stop_hook_active"`
	Tasks  []struct {
		Command string `json:"command"`
		Status  string `json:"status"`
	} `json:"background_tasks"`
}

// StopGuardMain is the hook: Claude Code's block answer on stdout, or nothing. Always exit 0.
func StopGuardMain(argv []string) (code int) {
	defer func() { recover() }() // fails open: any panic lets the stop through
	if len(argv) != 1 || argv[0] != "--claude" || loadConfig() != nil {
		return 0
	}
	data, err := io.ReadAll(io.LimitReader(stopGuardIn, stopGuardMax+1))
	var payload *stopPayload
	if err != nil || len(data) > stopGuardMax || json.Unmarshal(data, &payload) != nil || payload == nil {
		return 0
	}
	defer stopGuardProcesses()()
	reason := stopReason(payload)
	if reason == "" {
		return 0
	}
	encoder := json.NewEncoder(stdout)
	encoder.SetEscapeHTML(false)
	encoder.Encode(struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}{"block", reason})
	return 0
}

// stopGuardProcesses makes a process check that cannot tell end the guard, the stop let through: a ps that fails or
// times out reads as "not running" to every other caller (RunningWait), which here would block a covered session. It
// panics to StopGuardMain's recover; the function it returns undoes it.
func stopGuardProcesses() func() {
	command, rows, timeout := psCommand, processRows, psTimeout
	until := time.Now().Add(stopGuardBudget)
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
func stopReason(payload *stopPayload) string {
	if os.Getenv("REX_BLOCK") == "" && (os.Getenv("HERDR_ENV") != "1" || os.Getenv("HERDR_PANE_ID") == "") {
		return ""
	}
	if lane, inside := shared.LaneCaller(nil); inside {
		if sub, _ := CoordinatorLane(lane); sub == nil { // a worker or an advisor lane
			return ""
		}
	}
	who, err := CallerName(nil, nil)
	if err != nil {
		return ""
	}
	lanes := uncoveredLanes(who, payload)
	stamp := stopGuardStamp(who)
	if len(lanes) == 0 {
		os.Remove(stamp) // the spell is over: the same lanes uncovered again later are told again
		return ""
	}
	if payload.Active || stopGuardTold(stamp, lanes) {
		return ""
	}
	// Written before the block: a stamp that cannot be kept would block again and again.
	if shared.WritePrivate(stamp, []byte(jsonvalue.Dump(jsonvalue.NewObject("time", now(), "lanes",
		stringsAny(lanes)))), false) != nil {
		return ""
	}
	return stopGuardReason(lanes)
}

// uncoveredLanes are who's open lanes (MineLanes) with an outcome still to come that nothing armed here follows.
func uncoveredLanes(who string, payload *stopPayload) []string {
	panes := []string{who}
	if pane := CoordinatorPane(); pane != "" && pane != who {
		panes = append(panes, pane)
	}
	var lanes []string
	for _, lane := range MineLanes(panes) {
		if !outcomeDelivered(lane, who) && !stopCovered(lane, who, payload) {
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
// really alive and only for a lane on this machine (MineCoverage), its wait or watch on the lane (for a lane of another machine, the local process that forwards it: that machine is never asked), or a
// background task of the session still running one (its pid marker may not be written yet when the turn ends at once). One
// that is settling counts: it is about to end, which wakes the session.
func stopCovered(lane, who string, payload *stopPayload) bool {
	for _, task := range payload.Tasks {
		if (task.Status == "running" || task.Status == "") && task.Command != "" && WaitsOn(task.Command, lane) {
			return true
		}
	}
	if MineCoverage(lane, who) != nil {
		return true
	}
	if meta, err := LaneMeta(lane); err == nil {
		if RunningWait(filepath.Join(meta, WaitPrefix+who+".pid"), lane) != nil ||
			RunningWait(filepath.Join(meta, WatchPrefix+who+".pid"), lane) != nil {
			return true
		}
	}
	// the markers that name no caller in their file name: a watch's says who armed it, when it knows
	if watch := RunningWatch(StatePath(lane, ".watch"), lane); watch != nil && (watch.By == "" || watch.By == who) {
		return true
	}
	return RunningWait(StatePath(lane, ".pid"), lane) != nil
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

// stopGuardReason is what the session reads: the lanes, and the command that covers them.
func stopGuardReason(lanes []string) string {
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
		"ends. Run `%s watch --mine --timeout-min %d` as its own background command (run_in_background), then end your "+
		"turn; close a lane you no longer need (%s close <lane>).", strings.Join(names, ", "), Tool, stopGuardMinutes,
		Tool)
}
