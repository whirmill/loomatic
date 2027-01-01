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
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// A --mine watch looks for lanes started, forwarded or closed (a stat of each lane's records, read only when one moved)
// when the file watch of minePaths reports a change (#549), and every MineBackstopS (config, 30 s) as the backstop of
// a watcher that missed one; with no native file watch (none could be opened, it broke, or the watch polls) every
// WatchTickS, the tick at which a watch already sees its own lanes' records change with no file event.

// mineEvery is how long a --mine watch goes without looking when its file watch reports nothing: wake is the native
// one it holds (nil or broken: the watch's tick).
func mineEvery(wake *fileWake) float64 {
	if wake.native() {
		return MineBackstopS
	}
	return min(MineBackstopS, WatchTickS)
}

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

// mineHere is whether a start record of this machine is an open lane of panes': its coordinator is one of them on this
// machine (not a start forwarded from another one, whose pane ids repeat: w1:p1 on every Herdr server), and its harness
// is up (a start still `starting` has a bare pane: its agent missing, or a startup dialog `start` answers, is no
// outcome). The start's last write, which drops `starting`, moves mineStamp: the watch joins it then. An owner-facing
// coordinator lane is nobody's to watch (#470; local only, so no pointer names one).
func mineHere(record *jsonvalue.Object, panes []string) bool {
	return !record.Truthy("machine") && !record.Truthy("coordinator_machine") && !record.Truthy("starting") &&
		!OwnerFacing(record) && mineOf(record, panes)
}

// MineLanes are the open lanes whose coordinator is one of panes, as `lane status` counts its own (no orphan, no
// lane of a coordinator lane below it): this machine's start records (mineHere) and the pointers to lanes on other
// machines, sorted.
func MineLanes(panes []string) []string {
	found := map[string]bool{}
	for _, pair := range LaneRecords(".lane") {
		if mineHere(pair.Record, panes) {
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

// minePaths are the files whose change starts, forwards or closes a lane here, for a --mine watch's file watch: the
// state directory (a lane directory made, or moved to the archive) and each lane directory's start record and pointer
// (its metadata directory while there is none yet: the records' directory once it is made).
func minePaths() []string {
	paths := []string{StateDir()}
	entries, err := os.ReadDir(StateDir())
	if err != nil {
		return paths
	}
	for _, entry := range entries {
		if name := entry.Name(); shared.LaneDirName.MatchString(name) {
			start := StatePath(name, ".lane")
			if isDir(filepath.Dir(start)) {
				paths = append(paths, start, StatePath(name, pointerKind))
			} else {
				paths = append(paths, filepath.Dir(start))
			}
		}
	}
	return paths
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
// else its live listener when that does (listenerOn; also beside a settling watch), nil otherwise: a send --no-wait
// before either saw the lane is covered too.
func MineCoverage(lane, who string) *RunningWatchInfo {
	watch := mineWatchOn(lane, who)
	if watch == nil || watch.Settling {
		if found := listenerOn(lane, who); found != nil {
			return &RunningWatchInfo{PID: found.listener.pid, Lane: lane, Lanes: []string{lane}, By: who, Listener: true}
		}
	}
	return watch
}

// mineWatchOn is who's live --mine watch when it follows lane.
func mineWatchOn(lane, who string) *RunningWatchInfo {
	marker, err := MineMarker(who)
	if err != nil {
		return nil
	}
	running := RunningWatch(marker, "")
	if running == nil {
		return nil
	}
	panes := jsonvalue.Strings(readJSON(marker).Value("panes"))
	if record := watchPointer(lane); record != nil {
		if mineOf(record, panes) {
			return running
		}
		return nil
	}
	if exists(StatePath(lane, ".lane")) && mineHere(LaneRecord(lane), panes) {
		return running
	}
	return nil
}

// forwardedSendName is the file, in a lane of another machine's directory here, that holds the last send this machine
// forwarded it.
const forwardedSendName = "forwarded-send.json"

// NoteForwardedSend records sendID as the last send this machine forwarded to lane, before the send reads the
// caller's watch markers: a --mine watch over machines that delivers the lane's settled outcome then re-arms it
// (watchClosing.sentWhileSettling).
func NoteForwardedSend(lane, sendID string) {
	meta, err := LaneMeta(lane)
	if err != nil || sendID == "" {
		return
	}
	writeJSON(filepath.Join(meta, forwardedSendName), jsonvalue.NewObject("send_id", sendID))
}

// ForwardedSend is the last send this machine forwarded to lane ("" for none recorded).
func ForwardedSend(lane string) string {
	meta, err := LaneMeta(lane)
	if err != nil {
		return ""
	}
	id, _ := readJSON(filepath.Join(meta, forwardedSendName)).Value("send_id").(string)
	return id
}

// sendIDOf is the send id a SendKey holds ("" for none).
func sendIDOf(key string) string {
	id, _ := jsonvalue.DecodeObject(key).Value("send_id").(string)
	return id
}

// mineFollow is what a --mine watch keeps across the rounds of its watch on this machine.
type mineFollow struct {
	panes    []string
	stamp    string
	paths    []string  // minePaths as the round's file watch watches them
	checked  time.Time // its last look
	wake     *fileWake // the file wake its last look saw, and its count then
	wakes    uint64
	adopted  map[string]bool      // lanes found while it runs: their first tracker holds a send's resume guard
	switched bool                 // a lane of another machine is the caller's now: the fan-out follows from here
	onSet    func(lanes []string) // the lanes followed now (their pid markers)
	given    func() []string      // the lanes followed, when not those of panes (a forwarded listener's, #552)
	changed  func() bool          // whether they are others than at the last look, asked at each one
	rebound  func() bool          // whether a lane is another one of its name now, asked when a record moved
}

// lanes are the lanes to follow now.
func (m *mineFollow) lanes() []string {
	if m.given != nil {
		return m.given()
	}
	return MineLanes(m.panes)
}

// refreshMine follows the caller's lanes as they are now: those started since join, those closed (or no longer the
// caller's) are dropped with a note.
func (w *Watch) refreshMine() {
	m := w.mine
	m.wake, m.wakes = w.held.wake, w.held.wake.count() // taken before the look: a change during it is looked at again
	m.paths, m.stamp, m.checked = minePaths(), mineStamp(), laneNow()
	fresh := m.lanes()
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

// mineMoved is whether the caller's lanes are not the ones this round follows, or a lane directory came or went (the
// next round watches its records): looked at when the round's file wake reported a change since the last look (or is
// another wake), else every mineEvery.
func (w *Watch) mineMoved() bool {
	m := w.mine
	if m.changed != nil && m.changed() {
		return true
	}
	wake := w.held.wake
	count := wake.count()
	if wake == m.wake && count == m.wakes && laneNow().Sub(m.checked) < seconds(mineEvery(wake)) {
		return false
	}
	m.wake, m.wakes, m.checked = wake, count, laneNow()
	if !equalStrings(minePaths(), m.paths) {
		return true
	}
	stamp := mineStamp()
	if stamp == m.stamp {
		return false
	}
	m.stamp = stamp
	return !sameSet(m.lanes(), w.Lanes) || m.rebound != nil && m.rebound()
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

// watchFailed is whether a machine's watch failed there rather than ended: not reached, refused, or an exit with
// no outcome (its trailer names no re-arm: a lane error there). A watch that ends with no outcome and exit 0 has
// no lane left there.
func watchFailed(item groupDone) bool {
	answer := item.answer
	return item.err != "" || answer == nil || answer.Refused() != "" || (answer.Code != 0 && !outcomeOf(answer))
}

// watchMine is the file wake of minePaths for waker, opened again (a few times at most) while a lane directory came or
// went as it opened, so the one returned watches the records of every lane directory there after its snapshot: the
// wake (nil without a native watcher) and the paths it watches.
func watchMine(waker *provider.Waker) (*fileWake, []string) {
	paths := minePaths()
	for range 3 {
		wake := openFileWake(paths, waker)
		now := minePaths()
		if equalStrings(now, paths) {
			return wake, paths
		}
		wake.Close()
		paths = now
	}
	return openFileWake(paths, waker), paths
}

// fanOutMine is a --mine watch over machines: one `watch --foreground` per machine (this machine's lanes in a local
// child), each started again with its new lanes when they change (a lane started there, or closed); the first outcome
// ends the others. A stopped watch's outcome was never delivered: its cursors stay, the next watch reports it. It looks
// for those changes when the file wake of minePaths reports one (#549), and every mineEvery as its backstop.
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
		command.HoldSends = true // started again whenever its lanes change: its first looks hold a send in flight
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
	waker := provider.NewWaker()
	wake, paths := watchMine(waker) // before its first look: a lane started after it is reported
	defer func() { wake.Close() }()
	stamp, looked := "", false // mineStamp's last look (none yet: "" is also no lane directory's)
	backstop := time.NewTimer(seconds(mineEvery(wake)))
	defer backstop.Stop()
	timeout := time.NewTimer(max(0, deadline.Sub(laneNow())))
	defer timeout.Stop()
	var finished []groupDone
	told := map[string]bool{} // the machines whose outcome it reports: one each (a watch stopped as it answered, and the
	// one started after it, may both answer with the same undelivered outcome)
	ending := "" // why it ends without an outcome: "timeout" or "empty"
	// look follows the caller's lanes as they are now: those started or closed since (or none left: it ends)
	look := func(backstopped bool) {
		if now := minePaths(); !equalStrings(now, paths) || (backstopped && !wake.native()) {
			wake.Close() // a lane directory came or went (its records watched now), or the watch broke
			wake, paths = watchMine(waker)
		}
		backstop.Reset(seconds(mineEvery(wake)))
		now := mineStamp()
		if looked && now == stamp {
			return
		}
		stamp, looked = now, true
		if fresh := follow(); !sameSet(fresh, current) {
			drop(fresh)
			if len(current) == 0 {
				ending = "empty"
				return
			}
			apply(current)
		}
	}
	look(false) // its first look, before its machines' watches start: a lane started or closed since it was armed
	if ending == "" {
		apply(current)
	}
	for finished == nil && ending == "" {
		select {
		case item := <-done:
			received++
			group := groups[item.done.label]
			running := group != nil && group.gen == item.gen && !group.ended
			if outcomeOf(item.done.answer) || (running && watchFailed(item.done)) {
				finished = []groupDone{item.done}
				told[item.done.label] = true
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
		case <-timeout.C:
			if left := deadline.Sub(laneNow()); left > 0 {
				timeout.Reset(left)
				break
			}
			ending = "timeout"
		case <-waker.C():
			look(false)
		case <-backstop.C:
			look(true)
		}
	}
	if finished != nil && watchSettling != nil { // it delivers that outcome from now on, as FanOutWatch (#444)
		watchSettling(true)
	}
	if ending != "" && watchRelease != nil { // no outcome: it covers no send while its machines' watches end (#444)
		watchRelease()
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
			if finished != nil && outcomeOf(item.done.answer) && !told[item.done.label] {
				finished = append(finished, item.done)
				told[item.done.label] = true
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
		LeftWorking = true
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
	settled := map[string]string{} // the settled outcomes it delivers: lane: the send its machine's watch judged
	for _, item := range finished {
		where := orDefault(item.label, "this machine")
		if item.err != "" {
			messages = append(messages, fmt.Sprintf("%s watch on %s: %s", Tool, where, item.err))
			code = 1
			continue
		}
		answer := item.answer
		if answer == nil {
			messages = append(messages, fmt.Sprintf("%s watch on %s: no answer; its lanes (%s) are not watched", Tool,
				where, strings.Join(item.group, ", ")))
			code = 1
			continue
		}
		if answer.Refused() != "" {
			for _, lane := range item.group {
				delete(rearm, lane)
			}
			messages = append(messages, fmt.Sprintf("%s watch on %s: %s", Tool, where, LastError(answer)))
			code = 1
			continue
		}
		if !outcomeOf(answer) { // it failed there (watchFailed): its lanes are still to watch
			messages = append(messages, fmt.Sprintf("%s watch on %s: %s; its lanes (%s) are not watched", Tool, where,
				LastError(answer), strings.Join(item.group, ", ")))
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
		if delivered, ok := answer.Trailer.Value("settled").(*jsonvalue.Object); ok {
			// the markers here a send reads (#444); a lane of another machine's: the send its machine judged
			for _, lane := range delivered.Keys() {
				if key, ok := delivered.Value(lane).(string); ok && contains(item.group, lane) {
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
	closing = &watchClosing{rearm: names, line: true, settled: settled, minutes: minutes, gone: gone}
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
