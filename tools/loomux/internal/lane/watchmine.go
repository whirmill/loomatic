package lane

// `lane watch --mine` (#444 PR 2): one watch per coordinator. It follows every open lane whose coordinator is the
// caller's pane (here and on other machines), joins the lanes started while it runs, drops those closed meanwhile,
// and ends as `lane watch` does: at the first wake with an outcome, its re-arm the same `lane watch --mine`. Sends to
// its lanes run in the foreground with --no-wait, so a coordinator keeps one background wait, never replaced.

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// MinePollS is how often a --mine watch looks for lanes started or closed (a stat of each lane's records; it reads
// them only when one moved).
const MinePollS = 1.0

// mineSlackMin is what a --mine watch's per-machine watches get beyond its own bound: it ends them at its deadline,
// so their own timeout is never mistaken for their lanes being gone.
const mineSlackMin = 0.5

// MineMarker is where who's --mine watch keeps its pid: watch-<who>.pid beside the lane directories (a dot name,
// never a lane's).
func MineMarker(who string) (string, error) {
	return WatchMarker(filepath.Join(StateDir(), ".watch-mine"), who)
}

// MinePanes are the caller's pane as its lanes' records name it: its multiplexer's own pane (what `lane status`
// matches) and its pane variable (what a start forwarded to another machine records), once each.
func MinePanes() []string {
	var panes []string
	if LauncherBackend != "" {
		if own := NewLocalPanes(nil).Own(LauncherBackend); own != nil && own.Truthy("pane_id") {
			panes = append(panes, jsonvalue.Str(own.Value("pane_id")))
		}
	}
	if pane := CoordinatorPane(); pane != "" && !contains(panes, pane) {
		panes = append(panes, pane)
	}
	return panes
}

// mineOf is whether a start record or pointer names one of panes as its coordinator.
func mineOf(record *jsonvalue.Object, panes []string) bool {
	coordinator, ok := record.Value("coordinator").(string)
	return ok && coordinator != "" && contains(panes, coordinator)
}

// MineLanes are the open lanes whose coordinator is one of panes, as `lane status` counts its own (no orphan, no
// lane of a sub-coordinator below it): this machine's start records and the pointers to lanes on other machines,
// sorted.
func MineLanes(panes []string) []string {
	found := map[string]bool{}
	for _, pair := range LaneRecords(".lane") {
		if !pair.Record.Truthy("machine") && mineOf(pair.Record, panes) {
			found[pair.Lane] = true
		}
	}
	for _, pair := range Pointers() {
		if mineOf(pair.Record, panes) {
			found[pair.Lane] = true
		}
	}
	return sortedKeys(found)
}

// mineStamp is what moves when a lane is started, forwarded or closed here: each lane directory's start record and
// pointer stats (nothing is read).
func mineStamp() string {
	entries, err := os.ReadDir(StateDir())
	if err != nil {
		return ""
	}
	var rows strings.Builder
	for _, entry := range entries {
		if name := entry.Name(); shared.LaneDirName.MatchString(name) {
			fmt.Fprintf(&rows, "%s:%v:%v;", name, statOf(StatePath(name, ".lane")), statOf(StatePath(name, pointerKind)))
		}
	}
	return rows.String()
}

// sameSet is whether a and b hold the same names.
func sameSet(a, b []string) bool {
	x, y := append([]string{}, a...), append([]string{}, b...)
	sort.Strings(x)
	sort.Strings(y)
	return equalStrings(x, y)
}

// MineCoverage is the caller's live --mine watch when it follows lane (a lane whose coordinator is the watch's pane),
// nil otherwise: a send --no-wait before the watch saw the lane is covered too.
func MineCoverage(lane, who string) *RunningWatchInfo {
	marker, err := MineMarker(who)
	if err != nil {
		return nil
	}
	running := RunningWatch(marker, "")
	if running == nil {
		return nil
	}
	panes := jsonvalue.Strings(readJSON(marker).Value("panes"))
	record := watchPointer(lane)
	if record == nil && exists(StatePath(lane, ".lane")) {
		record = LaneRecord(lane)
	}
	if record == nil || !mineOf(record, panes) {
		return nil
	}
	return running
}

// mineFollow is what a --mine watch keeps across the rounds of its watch on this machine.
type mineFollow struct {
	panes    []string
	stamp    string
	checked  time.Time
	adopted  map[string]bool      // lanes found while it runs: their first tracker holds a send's resume guard
	switched bool                 // a lane of another machine is the caller's now: the fan-out follows from here
	onSet    func(lanes []string) // the lanes followed now (their pid markers)
}

// refreshMine follows the caller's lanes as they are now: those started since join, those closed (or no longer the
// caller's) are dropped with a note.
func (w *Watch) refreshMine() {
	m := w.mine
	m.stamp, m.checked = mineStamp(), laneNow()
	fresh := MineLanes(m.panes)
	now := map[string]bool{}
	changed := false
	for _, lane := range fresh {
		now[lane] = true
		if watchPointer(lane) != nil {
			m.switched = true
		}
		if !contains(w.Lanes, lane) {
			w.Lanes = append(w.Lanes, lane)
			m.adopted[lane], changed = true, true
			delete(w.dropped, lane)
			delete(w.trackers, lane)
			delete(w.keys, lane)
		}
	}
	var kept []string
	for _, lane := range w.Lanes {
		if now[lane] {
			kept = append(kept, lane)
			continue
		}
		changed = true
		delete(w.trackers, lane)
		delete(w.keys, lane)
		if !w.dropped[lane] { // a round's groups noted it already when its record went
			w.dropped[lane] = true
			why := "closed"
			if exists(StatePath(lane, ".lane")) {
				why = "no longer yours"
			}
			w.notes = append(w.notes, lane+": "+why+": dropped")
		}
	}
	w.Lanes = kept
	if changed && m.onSet != nil {
		m.onSet(append([]string{}, w.Lanes...))
	}
}

// mineMoved is whether the caller's lanes are not the ones this round follows (looked at once per MinePollS).
func (w *Watch) mineMoved() bool {
	m := w.mine
	if laneNow().Sub(m.checked) < seconds(MinePollS) {
		return false
	}
	m.checked = laneNow()
	stamp := mineStamp()
	if stamp == m.stamp {
		return false
	}
	m.stamp = stamp
	return !sameSet(MineLanes(m.panes), w.Lanes)
}

// mineEmptyText is a --mine watch's end once none of the caller's lanes is open.
func mineEmptyText(notes []string) string {
	tail := ""
	if len(notes) > 0 {
		tail = " (" + strings.Join(notes, "; ") + ")"
	}
	return fmt.Sprintf("%s: none of your lanes is open any more%s: nothing left to watch. Start or send one, then "+
		"%s watch --mine.", WatchName(), tail, Tool)
}

// mineRearm is a --mine watch's closing line: the same watch again while a lane of the caller's still works (named:
// those without an outcome that ends their work, and those sent to while it delivered).
func mineRearm(names []string, minutes float64) string {
	if len(names) > 0 {
		return fmt.Sprintf("Re-arm: %s watch --mine --timeout-min %s (it follows every open lane of yours, the ones you "+
			"start next included; still to report: %s)", Tool, jsonvalue.FormatG(minutes), strings.Join(names, ", "))
	}
	return fmt.Sprintf("Re-arm: nothing left to watch (every lane settled or is gone): read the results, then close "+
		"the accepted lanes (%s close <lane>); after your next start or send, %s watch --mine.", Tool, Tool)
}

// WatchMine is `lane watch --mine`'s follow from lanes (the caller's when it was armed) until deadline: this
// machine's lanes in this process while every lane is here, else one watch per machine (fanOutMine). onSet is told
// the lanes followed whenever they change.
func WatchMine(lanes []string, minutes float64, panes []string, onSet func([]string)) (string, int, []*Pending,
	error) {
	deadline := laneNow().Add(seconds(minutes * 60))
	if !anyForwarded(lanes) {
		running := NewWatch(lanes, minutes, Caller)
		running.deadline = deadline
		running.mine = &mineFollow{panes: panes, adopted: map[string]bool{}, onSet: onSet}
		WatchLines = running.Lines
		message, code, err := running.Run()
		watchLineOrder = running.order
		if err != nil || !running.mine.switched {
			return message, code, nil, err
		}
		lanes = append([]string{}, running.Lanes...)
		WatchLines, watchLineOrder = map[string]string{}, nil
	}
	message, code, pending := fanOutMine(lanes, deadline, minutes, panes, onSet)
	return message, code, pending, nil
}

// mineGroup is one machine's watch of a --mine watch: its lanes, and its child once started.
type mineGroup struct {
	gen     int
	lanes   []string
	process *exec.Cmd
	stdin   io.WriteCloser
	ended   bool // ended by this watch: what it answers after is no outcome unless it carries one
}

// mineDone is a machine's watch that answered: its generation tells a stopped one from the one running.
type mineDone struct {
	gen  int
	done groupDone
}

// outcomeOf is whether a machine's watch answered with outcomes (its trailer's re-arm list, as ended writes it).
func outcomeOf(answer *Answer) bool {
	if answer == nil || answer.Trailer == nil || answer.Refused() != "" {
		return false
	}
	_, ok := answer.Trailer.Value("rearm").([]any)
	return ok
}

// fanOutMine is a --mine watch over machines: one `watch --foreground` per machine (this machine's lanes in a local
// child), each started again with its new lanes when they change (a lane started there, or closed); the first outcome
// ends the others. A stopped watch's outcome was never delivered: its cursors stay, the next watch reports it.
func fanOutMine(lanes []string, deadline time.Time, minutes float64, panes []string,
	onSet func([]string)) (string, int, []*Pending) {
	var lock sync.Mutex
	groups := map[string]*mineGroup{}
	done := make(chan mineDone, 256)
	launched, received, generation := 0, 0, 0
	end := func(group *mineGroup) {
		lock.Lock()
		defer lock.Unlock()
		group.ended = true
		if group.stdin != nil {
			group.stdin.Close()
		}
		if group.process != nil && group.process.Process != nil {
			group.process.Process.Signal(sigterm)
		}
	}
	start := func(label string, names []string) {
		generation++
		group := &mineGroup{gen: generation, lanes: names}
		groups[label] = group
		target := Target{Label: "this machine", Backend: LauncherBackend, Local: true}
		expect := jsonvalue.NewObject()
		for _, lane := range names {
			if record := fanOutPointer(lane); record != nil {
				target = TargetOf(record)
				expect.Set(lane, Expected(record))
			}
		}
		left := max(deadline.Sub(laneNow()).Minutes(), 0) + mineSlackMin
		argv := append(append([]string{"watch"}, names...), "--foreground", "--timeout-min", jsonvalue.FormatG(left))
		command := NewCommand(append(argv, asCaller(Caller)...)...)
		command.Lanes, command.Expect, command.Held, command.Who = names, expect, true, Caller
		launched++
		go func() {
			started := func(process *exec.Cmd, stdin io.WriteCloser) {
				lock.Lock()
				group.process, group.stdin = process, stdin
				late := group.ended
				lock.Unlock()
				if late {
					end(group)
				}
			}
			answer, err := fanOutCall(target, command, CallOptions{Timeout: left*60 + waitSlackS, Started: started})
			item := groupDone{label, names, answer, ""}
			if err != nil {
				item = groupDone{label, names, nil, fmt.Sprintf("%s; its lanes (%s) are not watched", errText(err),
					strings.Join(names, ", "))}
			}
			done <- mineDone{group.gen, item}
		}()
	}
	apply := func(current []string) {
		wanted := map[string][]string{}
		var labels []string
		for _, lane := range current {
			label := ""
			if record := fanOutPointer(lane); record != nil {
				label = jsonvalue.Str(record.Value("machine"))
			}
			if _, ok := wanted[label]; !ok {
				labels = append(labels, label)
			}
			wanted[label] = append(wanted[label], lane)
		}
		for label, group := range groups {
			if names, ok := wanted[label]; !ok || !equalStrings(names, group.lanes) {
				end(group)
				delete(groups, label)
			}
		}
		for _, label := range labels {
			if groups[label] == nil {
				start(label, wanted[label])
			}
		}
	}
	current := append([]string{}, lanes...)
	gone := map[string]bool{} // lanes their machine no longer records: not followed again
	var notes []string
	follow := func() []string {
		var kept []string
		for _, lane := range MineLanes(panes) {
			if !gone[lane] {
				kept = append(kept, lane)
			}
		}
		return kept
	}
	drop := func(fresh []string) {
		for _, lane := range current {
			if !contains(fresh, lane) && !gone[lane] {
				notes = append(notes, lane+": closed: dropped")
			}
		}
		current = fresh
		onSet(append([]string{}, current...))
	}
	apply(current)
	stamp := mineStamp()
	ticker := time.NewTicker(seconds(MinePollS))
	defer ticker.Stop()
	var finished []groupDone
	ending := "" // why it ends without an outcome: "timeout" or "empty"
	for finished == nil && ending == "" {
		select {
		case item := <-done:
			received++
			group := groups[item.done.label]
			running := group != nil && group.gen == item.gen && !group.ended
			failed := item.done.err != "" || (item.done.answer != nil && item.done.answer.Refused() != "")
			if outcomeOf(item.done.answer) || (running && failed) {
				finished = []groupDone{item.done}
				if running {
					delete(groups, item.done.label)
				}
				break
			}
			if !running {
				continue // a watch this one stopped: its lanes are followed by the one started after it
			}
			// it ended without an outcome before the deadline: its lanes are not recorded there any more
			delete(groups, item.done.label)
			for _, lane := range item.done.group {
				gone[lane] = true
			}
			if answer := item.done.answer; answer != nil && strings.TrimSpace(answer.Stdout) != "" {
				notes = append(notes, fmt.Sprintf("on %s: %s", orDefault(item.done.label, "this machine"),
					cut(strings.TrimSpace(answer.Stdout), 300)))
			}
			var kept []string
			for _, lane := range current {
				if !gone[lane] {
					kept = append(kept, lane)
				}
			}
			current = kept
			onSet(append([]string{}, current...))
			if len(current) == 0 {
				ending = "empty"
				break
			}
			apply(current)
		case <-ticker.C:
			if !laneNow().Before(deadline) {
				ending = "timeout"
				break
			}
			if now := mineStamp(); now != stamp {
				stamp = now
				if fresh := follow(); !sameSet(fresh, current) {
					drop(fresh)
					if len(current) == 0 {
						ending = "empty"
						break
					}
					apply(current)
				}
			}
		}
	}
	if finished != nil && watchSettling != nil { // it delivers that outcome from now on, as FanOutWatch (#444)
		watchSettling(true)
	}
	for _, group := range groups {
		end(group)
	}
	collect := time.After(10 * time.Second)
gather:
	for received < launched {
		select {
		case item := <-done:
			received++
			if finished != nil && outcomeOf(item.done.answer) {
				finished = append(finished, item.done)
			}
		case <-collect:
			break gather
		}
	}
	tail := ""
	if len(notes) > 0 {
		tail = " (" + strings.Join(notes, "; ") + ")"
	}
	switch ending {
	case "empty":
		return mineEmptyText(notes), 0, nil
	case "timeout":
		return fmt.Sprintf("%s: no event from %s in %s min%s. Inspect them (%s status), then re-arm or report.",
			WatchName(), strings.Join(current, ", "), jsonvalue.FormatG(minutes), tail, Tool), 0, nil
	}
	var messages []string
	var pending []*Pending
	code := -1
	rearm := map[string]bool{}
	for _, lane := range current {
		rearm[lane] = true
	}
	settled := map[string]string{} // the local child's settled outcomes: lane: the send it judged (FanOutWatch's)
	for _, item := range finished {
		where := orDefault(item.label, "this machine")
		if item.err != "" {
			messages = append(messages, fmt.Sprintf("%s watch on %s: %s", Tool, where, item.err))
			code = 1
			continue
		}
		answer := item.answer
		if answer.Refused() != "" {
			for _, lane := range item.group {
				delete(rearm, lane)
			}
			messages = append(messages, fmt.Sprintf("%s watch on %s: %s", Tool, where, LastError(answer)))
			code = 1
			continue
		}
		keep := map[string]bool{}
		for _, lane := range answer.Trailer.Value("rearm").([]any) {
			keep[jsonvalue.Str(lane)] = true
		}
		for _, lane := range item.group {
			if !keep[lane] {
				delete(rearm, lane)
			}
		}
		if delivered, ok := answer.Trailer.Value("settled").(*jsonvalue.Object); ok && item.label == "" {
			for _, lane := range delivered.Keys() { // this machine's lanes: the markers here a send reads (#444)
				if key, ok := delivered.Value(lane).(string); ok {
					settled[lane] = key
				}
			}
		}
		var kept []string
		for _, line := range splitLines(answer.Stdout) {
			if !strings.HasPrefix(line, "Re-arm:") {
				kept = append(kept, line)
			}
		}
		messages = append(messages, strings.Join(kept, "\n"))
		pending = append(pending, &Pending{answer, item.group, nil, item.label == "", Caller})
		if code == -1 || code == 0 {
			code = answer.Code
		}
	}
	var names []string
	for _, lane := range current {
		if rearm[lane] {
			names = append(names, lane)
		}
	}
	if tail != "" {
		messages = append(messages, strings.TrimSpace(tail))
	}
	closing = &watchClosing{rearm: names, line: true, settled: settled, minutes: minutes}
	messages = append(messages, mineRearm(names, minutes))
	var shown []string
	for _, message := range messages {
		if message != "" {
			shown = append(shown, message)
		}
	}
	if code == -1 {
		code = 0
	}
	return strings.Join(shown, "\n"), code, pending
}
