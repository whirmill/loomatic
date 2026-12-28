package lane

// The wait process: pid files, replacement, detaching and waking the coordinator (processes.py).

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// What a Codex wake came to.
const (
	Queued   = "queued"
	Notified = "notified"
	Missed   = "missed"
)

// Wake queues the message on the Codex thread (`codex queue`), else falls back to a multiplexer notification.
func Wake(lane, thread, message, path, title string) string {
	if title == "" {
		title = " needs its coordinator"
	}
	done, err := boundedRun([]string{"codex", "queue", "--thread", thread, "--message", message}, nil,
		CodexQueueTimeoutS, false)
	switch {
	case errors.Is(err, errCallTimedOut):
		Log(path, fmt.Sprintf("codex queue timed out after %s s", jsonvalue.FormatG(CodexQueueTimeoutS)))
	case err != nil:
		Log(path, "codex queue failed: "+startErrorText(err, "codex"))
	default:
		Log(path, fmt.Sprintf("codex queue exit %d: %s", done.Code, strings.TrimSpace(done.Stdout+done.Stderr)))
		if done.Code == 0 {
			return Queued
		}
	}
	timeout := 30.0
	failed, err := noticeOrError("Lane "+lane+title, message, true, &timeout)
	if err != nil { // the notice could not run (Python's OSError or SubprocessError out of notify_failure)
		Log(path, MuxLabel()+" notification failed: "+errText(err))
		return Missed
	}
	if failed == "" {
		Log(path, "fell back to a "+MuxLabel()+" notification")
		return Notified
	}
	Log(path, MuxLabel()+" notification not shown: "+failed)
	return Missed
}

// watchesMine is a `lane watch --mine` command line.
var watchesMine = regexp.MustCompile(`\blane\b.*\swatch\s(?:.*\s)?--mine(?:\s|$)`)

// WaitsOn is whether a process command line is a `lane` wait on this lane: a `lane watch --mine` names none, it
// follows every lane of its caller's (#444).
func WaitsOn(command, lane string) bool {
	quoted := regexp.QuoteMeta(lane)
	return regexp.MustCompile(`\blane\b.*\s(?:send|wait)\s+`+quoted+`(?:\s|$)`).MatchString(command) ||
		regexp.MustCompile(`\blane\b.*\swatch\s(?:.*\s)?`+quoted+`(?:\s|$)`).MatchString(command) ||
		watchesMine.MatchString(command) ||
		regexp.MustCompile(`\blane\b.*\sforwarded\s+--interface\b`).MatchString(command)
}

// psCommand is psCommandOf (a seam: a test releases a wait's markers while ps runs).
var psCommand = psCommandOf

// psTimeout bounds one ps call (the Stop guard lowers it: its hook has a timeout of its own).
var psTimeout = 10 * time.Second

// psCommandOf is `ps -ww -o command= -p PID`'s output (ok false when ps cannot run).
func psCommandOf(pid int64) (string, bool) {
	code, out, _, err := runText([]string{"ps", "-ww", "-o", "command=", "-p", fmt.Sprint(pid)}, psTimeout, nil)
	_ = code
	if err != nil {
		return "", false
	}
	return out, true
}

// runningRecord is a pid marker's record: {"pid": int, ...}; nil when it is none.
func runningRecord(raw string) *jsonvalue.Object {
	value, err := jsonvalue.DecodeString(raw)
	if err != nil {
		return nil
	}
	if number, ok := jsonvalue.Int(value); ok {
		if _, isBool := value.(bool); !isBool {
			return jsonvalue.NewObject("pid", number)
		}
	}
	record, ok := value.(*jsonvalue.Object)
	if !ok {
		return nil
	}
	if _, ok := jsonvalue.Int(record.Value("pid")); !ok {
		return nil
	}
	if _, isBool := record.Value("pid").(bool); isBool {
		return nil
	}
	return record
}

// Running is a live wait: its pid, the --until-file a wait from before #234 B9 recorded, and whether it is settling
// (delivering an outcome of the send it judged: it follows no later send, #444).
type Running struct {
	PID       int64
	UntilFile any
	Settling  bool
}

// stemOf is pid_path.name.rsplit(".", 1)[0].
func stemOf(path string) string {
	name := filepath.Base(path)
	if index := strings.LastIndex(name, "."); index >= 0 {
		return name[:index]
	}
	return name
}

// RunningWait is the wait armed on this lane, if it still runs; a stale pid file is removed.
func RunningWait(pidPath, lane string) *Running {
	if lane == "" {
		lane = stemOf(pidPath)
	}
	for range markerReads {
		data, err := os.ReadFile(pidPath)
		if err != nil {
			return nil
		}
		raw := string(data)
		record := runningRecord(raw)
		if record == nil {
			return nil
		}
		pid, _ := jsonvalue.Int(record.Value("pid"))
		command, ok := psCommand(pid)
		if !ok {
			return nil
		}
		target := lane
		if record.Truthy("lane") {
			target = jsonvalue.Str(record.Value("lane"))
		}
		if WaitsOn(command, target) {
			settling := settlingPid(pidPath, pid)
			if !settling && !markerHolds(pidPath, raw) {
				continue // released (or replaced) while ps ran: its settling mark went with it (#444)
			}
			return &Running{pid, record.Value("until_file"), settling}
		}
		removeStale(pidPath, raw, pid)
		return nil
	}
	return nil
}

// markerReads is how many times a running wait or watch's pid marker is read when it changes under the check.
const markerReads = 3

// markerHolds is whether the pid marker at path still holds raw: a wait or watch removes its marker before its
// settling mark (releasePid, release), so a settling mark read unset beside a marker that still holds raw was unset.
func markerHolds(path, raw string) bool {
	again, err := os.ReadFile(path)
	return err == nil && string(again) == raw
}

// removeStale removes the pid marker at path when it still holds raw, the marker of pid, a process gone or no longer
// a wait: its settling mark too, when it names pid (#444).
func removeStale(path, raw string, pid int64) {
	if !markerHolds(path, raw) {
		return
	}
	os.Remove(path)
	if settlingPid(path, pid) {
		os.Remove(SettlingMarker(path))
	}
}

// AnyWait is a live wait armed on this lane here by any caller, its coordinator's live listener included.
func AnyWait(lane string) *Running {
	paths := []string{StatePath(lane, ".pid")}
	if LaneName.MatchString(lane) {
		meta, _ := LaneMeta(lane)
		paths = append(paths, WaitMarkers(meta, WaitPrefix)...)
		paths = append(paths, WaitMarkers(meta, WatchPrefix)...)
		paths = append(paths, WaitMarkers(meta, StreamPrefix)...) // a listener on another machine (#552)
	}
	paths = append(paths, StatePath(lane, ".watch"), StatePath(lane, ".remote-pid"))
	for _, path := range paths {
		if found := RunningWait(path, lane); found != nil {
			return found
		}
	}
	if found := listenerOf(lane); found != nil {
		return &Running{PID: found.listener.pid}
	}
	return nil
}

// RunningWatchInfo is a live watch: {pid, lane, lanes, by}, and whether it is settling (delivering what it found), or a
// live listener (MineCoverage).
type RunningWatchInfo struct {
	PID      int64
	Lane     string
	Lanes    []string
	By       string
	Settling bool
	Listener bool
}

// kind is how a message names it.
func (r *RunningWatchInfo) kind() string {
	if r.Listener {
		return "listener"
	}
	return "watch"
}

// RunningWatch is the live watch armed on this lane, if it still runs; a stale pid file is removed.
func RunningWatch(pidPath, lane string) *RunningWatchInfo {
	if lane == "" {
		lane = stemOf(pidPath)
	}
	for range markerReads {
		data, err := os.ReadFile(pidPath)
		if err != nil {
			return nil
		}
		raw := string(data)
		value, err := jsonvalue.DecodeString(raw)
		record, ok := value.(*jsonvalue.Object)
		if err != nil || !ok {
			return nil
		}
		pid, ok := jsonvalue.Int(record.Value("pid"))
		if _, isBool := record.Value("pid").(bool); !ok || isBool {
			return nil
		}
		target := lane
		if record.Truthy("lane") {
			target = jsonvalue.Str(record.Value("lane"))
		}
		command, ok := psCommand(pid)
		if !ok {
			return nil
		}
		if WaitsOn(command, target) {
			settling := settlingPid(pidPath, pid)
			if !settling && !markerHolds(pidPath, raw) {
				continue // released (or replaced) while ps ran: its settling mark went with it (#444)
			}
			var lanes []string
			items, _ := jsonvalue.List(record.Value("lanes"))
			for _, item := range items {
				if text, ok := item.(string); ok && text != "" {
					lanes = append(lanes, text)
				}
			}
			if len(lanes) == 0 {
				lanes = []string{target}
			}
			by, _ := record.Value("by").(string)
			return &RunningWatchInfo{PID: pid, Lane: target, Lanes: lanes, By: by, Settling: settling}
		}
		removeStale(pidPath, raw, pid)
		return nil
	}
	return nil
}

// pidExited is whether pid is gone or a zombie waiting to be reaped.
func pidExited(pid int) bool {
	if err := syscall.Kill(pid, 0); err == syscall.ESRCH {
		return true
	} else if err == syscall.EPERM {
		return false
	}
	_, out, _, err := runText([]string{"ps", "-o", "stat=", "-p", fmt.Sprint(pid)}, 5*time.Second, nil)
	if err != nil {
		return false
	}
	out = strings.TrimSpace(out)
	return out == "" || strings.HasPrefix(out, "Z")
}

// ReplacedMarker is where the wait or watch whose pid marker holds is told what replaced it.
func ReplacedMarker(marker string) string {
	if filepath.Ext(marker) == ".pid" {
		return strings.TrimSuffix(marker, ".pid") + ".replaced"
	}
	return marker + ".replaced"
}

// sysKill and sysGetpgid are the replacements' kill and getpgid (seams: the Python tests patch os.kill, os.killpg
// and os.getpgid; a negative pid is killpg).
var sysKill, sysGetpgid = syscall.Kill, syscall.Getpgid

// ReplaceWatch stops an earlier watch by the same coordinator, marking it replaced.
func ReplaceWatch(oldPID int, oldLanes []string, by string, waitS float64, markers []string) *int {
	if markers == nil {
		for _, lane := range oldLanes {
			markers = append(markers, StatePath(lane, ".watch.replaced"))
		}
	}
	for _, marker := range markers {
		if os.MkdirAll(filepath.Dir(marker), 0o777) == nil {
			writeJSON(marker, jsonvalue.NewObject("pid", oldPID, "by", by))
		}
	}
	pgid, err := sysGetpgid(oldPID)
	if err == nil {
		err = sysKill(oldPID, syscall.SIGTERM)
	}
	if err != nil {
		for _, marker := range markers {
			os.Remove(marker)
		}
		return nil
	}
	if own, _ := sysGetpgid(0); pgid != own {
		sysKill(-pgid, syscall.SIGTERM)
	}
	deadline := time.Now().Add(seconds(max(0, waitS)))
	for time.Now().Before(deadline) && !pidExited(oldPID) {
		time.Sleep(20 * time.Millisecond)
	}
	return &oldPID
}

// WatchReplacedBy is what replaced this watch process ("" when none did); it cleans its markers.
func WatchReplacedBy(lanes []string, markers []string) string {
	if markers == nil {
		for _, lane := range lanes {
			markers = append(markers, StatePath(lane, ".watch.replaced"))
		}
	}
	found := ""
	for _, marker := range markers {
		record := readJSON(marker)
		if record == nil {
			continue
		}
		if pid, ok := jsonvalue.Int(record.Value("pid")); ok && pid == int64(os.Getpid()) {
			os.Remove(marker)
			if found == "" && record.Truthy("by") {
				found = jsonvalue.Str(record.Value("by"))
			}
		}
	}
	return found
}

// ReplaceRunning stops the earlier wait on this lane (its whole process group), telling it what replaced it.
func ReplaceRunning(pidPath string, running *Running, by string) (*int64, error) {
	if running == nil {
		return nil, nil
	}
	pid := running.PID
	replaced := ReplacedMarker(pidPath)
	if err := os.MkdirAll(filepath.Dir(replaced), 0o777); err != nil {
		return nil, err
	}
	if err := writeJSON(replaced, jsonvalue.NewObject("pid", pid, "by", by)); err != nil {
		return nil, err
	}
	pgid, err := sysGetpgid(int(pid))
	if err == nil {
		err = sysKill(int(pid), syscall.SIGTERM)
	}
	if err != nil {
		os.Remove(replaced)
		return nil, nil
	}
	sysKill(-pgid, syscall.SIGTERM)
	return &pid, nil
}

// StoppedMessage is what a stopped foreground wait prints: never a lane result.
func StoppedMessage(lane, pidPath string) string {
	replaced := ReplacedMarker(pidPath)
	record := readJSON(replaced)
	if pid, ok := jsonvalue.Int(record.Value("pid")); record != nil && ok && pid == int64(os.Getpid()) {
		os.Remove(replaced)
		return fmt.Sprintf("%s lane %s: replaced by a newer `%s`, which carries on (exit %d: not an event, ignore it).",
			MuxLabel(), lane, jsonvalue.Str(record.Value("by")), ReplacedExit)
	}
	return fmt.Sprintf("%s lane %s: this wait was stopped. Not a lane result: re-arm with %s if the lane still works.",
		MuxLabel(), lane, RearmCommand(lane))
}

// AsyncList is whether this runs as `... &` inside a compound command (shared.AsyncList).
var AsyncList = shared.AsyncList

// OwnGroup gives a foreground wait its own process group.
func OwnGroup() { syscall.Setpgid(0, 0) }

// detachedEnv carries what the detached copy of a send or wait needs to go on at its wait (Go cannot fork: see
// Detach).
const detachedEnv = "LOOMATIC_LANE_DETACHED"

// Detach is true in the detached copy, false in the original. The copy is this program run again in a session of
// its own (shared.Detach) with state: the JSON the original hands over (what its submission left: the note, the
// result file), so the copy resumes at the wait and never sends again. On Rex the caller's terminal is remembered
// first.
func Detach(state *jsonvalue.Object) (bool, *jsonvalue.Object, error) {
	if os.Getenv(shared.DetachedEnv) == "1" {
		raw := os.Getenv(detachedEnv)
		os.Unsetenv(detachedEnv)
		detached, err := sharedDetach(false)
		return detached, jsonvalue.DecodeObject(raw), err
	}
	os.Setenv(detachedEnv, jsonvalue.Dump(state))
	defer os.Unsetenv(detachedEnv)
	name, _ := CurrentName()
	detached, err := sharedDetach(name == "rex")
	return detached, nil, err
}

// sharedDetach is shared.Detach (a seam: the Python tests watch processes.detach remember the terminal first).
var sharedDetach = shared.Detach

// DetachedState is the state the original handed this detached copy (nil in any other process): read before any
// side effect, so the copy skips the submission.
func DetachedState() *jsonvalue.Object {
	if os.Getenv(shared.DetachedEnv) != "1" {
		return nil
	}
	raw, ok := os.LookupEnv(detachedEnv)
	if !ok {
		return nil
	}
	return jsonvalue.DecodeObject(raw)
}
