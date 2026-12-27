package lane

// What an advisor lane's caller was told (#470). The owner talks to an advisor directly, so its decisions are often
// recorded before any send to it: a send's checkpoint baseline (the checkpoints there at the send) and its cursor
// (one per assignment) would hide them or never keep them. An advisor lane's checkpoints are counted instead by one
// cursor per caller of their own, <lane>/.meta/told-<caller>: how many of its checkpoints that caller was told. A wait
// or watch of an advisor lane takes it as its baseline (nothing is baselined away), every outcome a caller is given
// moves it on, and `lane status` counts what is left.

import (
	"fmt"
	"path/filepath"
	"slices"
	"sort"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// ToldPrefix names an advisor lane's per-caller told cursor in its .meta directory.
const ToldPrefix = "told-"

// toldPath is who's told cursor of lane; "" for a name either cannot have.
func toldPath(lane, who string) string {
	if !callerName.MatchString(who) {
		return ""
	}
	meta, err := LaneMeta(lane)
	if err != nil {
		return ""
	}
	return filepath.Join(meta, ToldPrefix+who)
}

// AdviseTold is how many of lane's checkpoints who was told (0 before any).
func AdviseTold(lane, who string) int {
	if ForwardedHere() { // the caller's machine keeps it, with its pointer
		return shippedTold(lane)
	}
	path := toldPath(lane, who)
	if path == "" {
		return 0
	}
	number, ok := jsonvalue.Int(readJSON(path).Value("log"))
	if !ok || number < 0 {
		return 0
	}
	return int(number)
}

// TellAdvisor moves who's told cursor of lane on to log checkpoints (never back); never in a command forwarded from
// another machine (its caller keeps it).
func TellAdvisor(lane, who string, log int) {
	path := toldPath(lane, who)
	if path == "" || ForwardedHere() || log <= AdviseTold(lane, who) {
		return
	}
	data := jsonvalue.NewObject("caller", who, "log", log, "updated", now())
	_ = shared.WritePrivate(path, []byte(jsonvalue.Dump(jsonvalue.SortKeys(data))), true)
}

// AdviseSpec is the checkpoint spec a wait or watch of advisor lane follows for who: every checkpoint after the ones
// who was told.
func AdviseSpec(lane, who string) *jsonvalue.Object {
	return jsonvalue.NewObject("lane", lane, "file", nil, "pattern", CheckpointPat, "log", AdviseTold(lane, who),
		"lines", 0)
}

// adviseLog is what an outcome of an advisor lane tells its caller: the checkpoints its spec counted; nil for another
// lane's or one that counts none.
func adviseLog(item *staged) *int {
	if !AdviseLane(item.View.Target) {
		return nil
	}
	spec, ok := item.Fields.Value("checkpoints").(*jsonvalue.Object)
	if !ok {
		return nil
	}
	log, ok := jsonvalue.Int(spec.Value("log"))
	if !ok {
		return nil
	}
	number := int(log)
	return &number
}

// tellAdvisorOf moves the told cursor of an outcome of an advisor lane printed to its caller in this process (Commit:
// not in a forwarded one, whose caller takes its rows: Apply, KeepCursors).
func tellAdvisorOf(item *staged) {
	if log := adviseLog(item); log != nil {
		TellAdvisor(item.View.Target, item.View.Who, *log)
	}
}

// shippedTold is the told count the forwarded command's envelope carries for lane (its caller keeps the cursor of a
// lane on another machine with its pointer, cursorOf), 0 without one.
func shippedTold(lane string) int {
	entry, ok := Forwarded.Cursors.Value(lane).(*jsonvalue.Object)
	if !ok {
		return 0
	}
	number, ok := jsonvalue.Int(entry.Value("told"))
	if !ok || number < 0 {
		return 0
	}
	return int(number)
}

// Untold is what an advisor lane's caller was not told yet: its checkpoints by kind, and their total; Log is how many
// checkpoints the lane's log held when they were counted (the same read).
type Untold struct {
	Kinds map[string]int
	Total int
	Log   int
}

// UntoldAdvice is what of advisor lane who was not told yet: every checkpoint after its told cursor.
func UntoldAdvice(lane, who string) Untold {
	untold := Untold{Kinds: map[string]int{}}
	func() {
		defer recoverLane()
		news := CheckpointNews(AdviseSpec(lane, who))
		kinds, _ := jsonvalue.List(news.Value("kinds"))
		for _, kind := range kinds {
			untold.Kinds[jsonvalue.Str(kind)]++
			untold.Total++
		}
		if log, ok := jsonvalue.Int(news.Value("log")); ok {
			untold.Log = int(log)
		}
	}()
	return untold
}

// Counted is untold counted by kind ("2 decision(s)"): AdviseKinds' order, then any other kind, so that it names every
// one Total counts.
func (untold Untold) Counted() []string {
	counted := []string{}
	for _, kind := range append(append([]string{}, AdviseKinds...), untold.otherKinds()...) {
		if count := untold.Kinds[kind]; count > 0 {
			counted = append(counted, fmt.Sprintf("%d %s(s)", count, kind))
		}
	}
	return counted
}

// CallerWait is a live wait or watch armed on advisor lane here that tells who the checkpoint recorded next (#509
// review): one of who's own markers, or one naming no caller (a forwarded wait's or watch's .remote-pid or .watch, a
// legacy .pid), and not settling (a settling one delivers an outcome it already judged, not a later checkpoint), or
// who's live listener; nil when none. Another caller's wait tells that caller, not who. A who on another machine (a forwarded command, or a
// coordinator the lane's record puts there) arms only the markers naming no caller: a wait-<who> or watch-<who> here
// is a local pane's, whose ID may repeat across machines (Herdr's w1:p1).
func CallerWait(lane, who string) *Running {
	var paths []string
	remote := ForwardedHere() || StartRecord(lane).Truthy("coordinator_machine")
	if meta, err := LaneMeta(lane); err == nil && callerName.MatchString(who) && !remote {
		paths = append(paths, filepath.Join(meta, WaitPrefix+who+".pid"), filepath.Join(meta, WatchPrefix+who+".pid"))
	}
	paths = append(paths, StatePath(lane, ".pid"), StatePath(lane, ".watch"), StatePath(lane, ".remote-pid"))
	for _, path := range paths {
		if found := RunningWait(path, lane); found != nil && !found.Settling {
			return found
		}
	}
	if remote { // the stream of who's listener on its machine
		machine := StartRecord(lane).Str("coordinator_machine")
		if ForwardedHere() {
			machine = Forwarded.Machine()
		}
		if meta, err := LaneMeta(lane); err == nil {
			for _, path := range WaitMarkers(meta, StreamPrefix) {
				if marker := readJSON(path); jsonvalue.Eq(marker.Value("who"), who) && marker.Str("machine") == machine {
					if found := RunningWait(path, lane); found != nil {
						return found
					}
				}
			}
		}
	} else {
		if found := listenerOn(lane, who); found != nil {
			return &Running{PID: found.listener.pid}
		}
	}
	return nil
}

// PendingConsultation is whether advisor lane owes the result of a consultation in its result file path (#533): path
// is new, a result file other than its brief's (start record brief_result: the brief opens the lane, the owner talks
// to it after), and has no RESULT: line yet. Only then does an idle advisor lane count as stuck: a wait or watch
// ends on its quiet, failure or own job, and `lane status` marks it [IDLE, NO RESULT]; otherwise it waits for the
// owner. A RESULT: line in any of its files still ends a wait or watch.
func PendingConsultation(lane, path string) bool {
	if path == "" {
		return false
	}
	if brief := StartRecord(lane).Str("brief_result"); brief != "" &&
		filepath.Clean(expandUser(brief)) == filepath.Clean(expandUser(path)) {
		return false
	}
	line, _ := ReadResult(path)
	return line == ""
}

// otherKinds are the kinds of untold that are none of AdviseKinds (a line no kind names counts as a summary), sorted.
func (untold Untold) otherKinds() []string {
	var kinds []string
	for kind := range untold.Kinds {
		if !slices.Contains(AdviseKinds, kind) {
			kinds = append(kinds, kind)
		}
	}
	sort.Strings(kinds)
	return kinds
}
