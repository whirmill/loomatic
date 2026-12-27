package lane

// Whether a caller's listener (`lane subscribe --mine`) is really alive (#551), the one rule every armed check reads:
// WaitArmed, AnyWait (`lane checkpoint`, `lane status`), CallerWait, MineCoverage (the sends' coverage line, NoNetLine,
// the Stop guard). It is decided from the listener's marker and one ps call: no multiplexer, no other machine. The
// marker names four processes, each by pid and start time (a pid alone may be another process's by now): the listener,
// its consumer (the process that reads its lines or gets its pushes), the program its multiplexer started in the
// caller's pane (that pane's instance) and the harness running there. All four must be the same live processes. The
// listener ends once one of the last three does. A second listener of the same pane takes the first one's place. For a
// lane on another machine the listener's stream to that machine must serve it too (subscribe_far.go, #552).

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// subscribeReplaceS is how long a listener waits for the one it replaces to end (a variable for the tests).
var subscribeReplaceS = 10.0

const (
	// replaceLookS is how often it looks meanwhile.
	replaceLookS = 0.02
	// ConsumerPollS is how often a listener looks whether its processes still run where the OS reports no process's end.
	ConsumerPollS = 5.0
	// startToleranceS is how far a process's start time may move between two readings (boot-time corrections).
	startToleranceS = 2
)

// ListenerMarker is where who's listener says it runs: subscribe-<who>.pid, beside its lock (SubscribeLock).
func ListenerMarker(who string) (string, error) {
	lock, err := SubscribeLock(who)
	return strings.TrimSuffix(lock, ".lock") + ".pid", err
}

// processRow is one live process as ps lists it: its parent, its process group, its terminal's foreground process group
// (0 or less for none), its start time (epoch seconds) and its command line.
type processRow struct {
	parent, group, front, since int64
	command                     string
}

// processRows are the live processes pids names (every one for none), by pid; ok false when ps cannot tell. A seam.
var processRows = psRows

func psRows(pids ...int64) (map[int64]processRow, bool) {
	argv := []string{"ps", "-ww", "-o", "pid=,ppid=,pgid=,tpgid=,stat=,lstart=,command="}
	own := int64(os.Getpid())
	if len(pids) == 0 {
		argv = append(argv, "-A")
	} else {
		names := []string{strconv.FormatInt(own, 10)}
		for _, pid := range pids {
			names = append(names, strconv.FormatInt(pid, 10))
		}
		argv = append(argv, "-p", strings.Join(names, ","))
	}
	_, out, _, err := runText(argv, psTimeout, append(os.Environ(), "LC_ALL=C", "TZ=UTC"))
	if err != nil {
		return nil, false
	}
	rows := parseRows(out)
	_, answered := rows[own] // always asked for: a listing without it is no answer
	return rows, answered
}

// parseRows reads psRows' listing; a zombie is no live process.
func parseRows(listing string) map[int64]processRow {
	rows := map[int64]processRow{}
	for _, line := range splitLines(listing) {
		fields := strings.Fields(line) // pid, parent, group, foreground group, state, five of the start time, command
		if len(fields) < 10 || strings.HasPrefix(fields[4], "Z") {
			continue
		}
		pid, err := strconv.ParseInt(fields[0], 10, 64)
		started, ok := shared.ParseLstart(strings.Join(fields[5:10], " "))
		if err != nil || !ok {
			continue
		}
		row := processRow{since: started, command: strings.Join(fields[10:], " ")}
		row.parent, _ = strconv.ParseInt(fields[1], 10, 64)
		row.group, _ = strconv.ParseInt(fields[2], 10, 64)
		row.front, _ = strconv.ParseInt(fields[3], 10, 64)
		rows[pid] = row
	}
	return rows
}

// liveProcess is one process for its whole life: its pid and its start time.
type liveProcess struct{ pid, since int64 }

// in is whether rows hold that process, not another one that has its pid by now.
func (p liveProcess) in(rows map[int64]processRow) bool {
	row, ok := rows[p.pid]
	return ok && p.same(liveProcess{p.pid, row.since})
}

// same is whether other is that process, read at another time.
func (p liveProcess) same(other liveProcess) bool {
	return p.pid == other.pid && other.since-p.since <= startToleranceS && p.since-other.since <= startToleranceS
}

func (p liveProcess) record() *jsonvalue.Object {
	return jsonvalue.NewObject("pid", p.pid, "started", p.since)
}

// processIn is the process a marker's record names; ok false for none.
func processIn(record *jsonvalue.Object) (liveProcess, bool) {
	pid, ok := jsonvalue.Int(record.Value("pid"))
	started, known := jsonvalue.Int(record.Value("started"))
	return liveProcess{pid, started}, ok && known && pid > 1 && started > 0
}

// listenerMark is a listener's marker: who it listens for and the processes it lives by.
type listenerMark struct {
	who                               string
	listener, consumer, pane, harness liveProcess
}

func (m *listenerMark) write(path string) error {
	return writeJSON(path, m.listener.record().Set("consumer", m.consumer.record()).Set("pane", m.pane.record()).
		Set("harness", m.harness.record()).Set("panes", []any{m.who}))
}

// readListener is who's marker at path; nil for none, or one that does not name every process.
func readListener(path, who string) *listenerMark {
	record := readJSON(path)
	m := &listenerMark{who: who}
	for _, item := range []struct {
		into *liveProcess
		from *jsonvalue.Object
	}{{&m.listener, record}, {&m.consumer, record.Object("consumer")}, {&m.pane, record.Object("pane")},
		{&m.harness, record.Object("harness")}} {
		found, ok := processIn(item.from)
		if !ok {
			return nil
		}
		*item.into = found
	}
	return m
}

var listens = regexp.MustCompile(`\blane\b.*\s(?:subscribe|rewake)(?:\s|$)`)

// runs is whether the marker's listener itself still runs.
func (m *listenerMark) runs(rows map[int64]processRow) bool {
	return m.listener.in(rows) && listens.MatchString(rows[m.listener.pid].command)
}

// serves is whether what the listener tells reaches the caller: its consumer, the caller's pane and the harness there
// are the ones it started with.
func (m *listenerMark) serves(rows map[int64]processRow) bool {
	return m.consumer.in(rows) && m.pane.in(rows) && m.harness.in(rows)
}

// LiveListener is who's listener while it is really alive, nil otherwise (also when ps cannot tell).
func LiveListener(who string) *listenerMark {
	m, _ := liveListener(who)
	return m
}

// liveListener is LiveListener, with the rows of its processes and of also's, all from one ps call.
func liveListener(who string, also ...int64) (*listenerMark, map[int64]processRow) {
	if !callerName.MatchString(who) {
		return nil, nil
	}
	path, err := ListenerMarker(who)
	if err != nil {
		return nil, nil
	}
	m := readListener(path, who)
	if m == nil {
		return nil, nil
	}
	rows, ok := processRows(append([]int64{m.listener.pid, m.consumer.pid, m.pane.pid, m.harness.pid}, also...)...)
	if !ok || !m.runs(rows) || !m.serves(rows) {
		return nil, nil
	}
	return m, rows
}

// listenerOn is who's live listener when it follows lane: an open lane of who's on this machine, as `watch --mine`
// counts them, or one on another machine while the listener's stream to that machine serves it (streamOn, #552).
func listenerOn(lane, who string) *listenerMark {
	if !LaneName.MatchString(lane) {
		return nil
	}
	if pointer := Pointer(lane); pointer != nil {
		return streamOn(lane, who, pointer)
	}
	if record := StartRecord(lane); record == nil || !mineHere(record, []string{who}) {
		return nil
	}
	return LiveListener(who)
}

// listenerOf is the live listener of lane's own coordinator when it follows lane.
func listenerOf(lane string) *listenerMark {
	if !LaneName.MatchString(lane) {
		return nil
	}
	record := Pointer(lane)
	if record == nil {
		record = StartRecord(lane)
	}
	return listenerOn(lane, textOf(record.Value("coordinator")))
}

// newListenerMark is the marker of a listener starting now in who's pane, read by the process consumer. below: a consumer
// outside that pane is another pane's, never the shared server of the harness there (agy: who may be an inherited name).
func newListenerMark(who string, consumer int64, below bool) (*listenerMark, error) {
	refused := func(why string, args ...any) (*listenerMark, error) {
		return nil, Fail("refused: %s; nothing was started", fmt.Sprintf(why, args...))
	}
	program, err := Named(LauncherBackend).ShellPID(who, nil)
	if err != nil {
		return refused("%s does not say which program your pane (%s) runs (%s), so nothing could tell whether a "+
			"listener still serves it", LauncherLabel(), who, errText(err))
	}
	rows, ok := processRows()
	if !ok {
		return refused("ps does not answer, so nothing could tell whether a listener still runs")
	}
	pane := int64(program)
	harness, inside := startedBelow(rows, consumer, pane)
	if !inside && below {
		return refused("the process that gets its events (pid %d) does not run in the pane named as yours (%s): that is another "+
			"session's", consumer, who)
	}
	if !inside { // a consumer outside the pane (a shared app-server)
		found, ok := foregroundHarness(rows, pane)
		if !ok {
			return refused("its consumer (pid %d) runs outside your pane (%s) and no harness is in that pane's foreground, so "+
				"nothing could tell when the harness it serves ends; start it while the harness runs there, or name the "+
				"harness's process in the pane with --consumer-pid", consumer, who)
		}
		harness = found
	}
	m := &listenerMark{who: who}
	for _, item := range []struct {
		into *liveProcess
		pid  int64
		what string
	}{{&m.listener, int64(os.Getpid()), "this listener"}, {&m.consumer, consumer, "its consumer"},
		{&m.pane, pane, "the program of your pane " + who}, {&m.harness, harness, "your harness"}} {
		row, runs := rows[item.pid]
		if !runs || item.pid <= 1 { // 1: what a process whose parent ended is given to
			return refused("no process %d (%s) runs that a listener could live by (--consumer-pid names the process that "+
				"gets its events, by default its parent)", item.pid, item.what)
		}
		*item.into = liveProcess{item.pid, row.since}
	}
	return m, nil
}

// startedBelow is the process ancestor started that pid is or runs below (ancestor when pid is it): in a pane, the
// harness its shell runs, whatever shell of the harness's own the consumer is. ok false when pid runs elsewhere.
func startedBelow(rows map[int64]processRow, pid, ancestor int64) (int64, bool) {
	child := pid
	for range shared.AncestryMax {
		if pid == ancestor {
			return child, true
		}
		row, ok := rows[pid]
		if !ok || row.parent <= 0 {
			return 0, false
		}
		child, pid = pid, row.parent
	}
	return 0, false
}

// foregroundHarness is the harness in the foreground of the pane whose program is pane: its terminal's foreground group's
// leader, or the oldest live process of that group once the leader ended, or the pane's program itself when that is no
// host of others. ok false when only a host is there (hostsHarness: it stays when its harness ends and starts the next
// one, which would then look served) or this listener itself.
func foregroundHarness(rows map[int64]processRow, pane int64) (int64, bool) {
	program, runs := rows[pane]
	if !runs {
		return pane, true // the caller says it is not running
	}
	serves := func(pid int64) bool { return pid != int64(os.Getpid()) && !hostsHarness(rows[pid].command) }
	if front := program.front; front > 0 && front != pane {
		if _, runs := rows[front]; runs {
			return front, serves(front)
		}
		oldest := int64(0)
		for pid, row := range rows {
			if row.group == front && pid != pane && serves(pid) && (oldest == 0 || row.since < rows[oldest].since ||
				row.since == rows[oldest].since && pid < oldest) {
				oldest = pid
			}
		}
		if oldest != 0 {
			return oldest, true
		}
	}
	return pane, serves(pane)
}

// hostPrograms host a harness beside config.go's Shells.
var hostPrograms = map[string]bool{"login": true, "csh": true, "tcsh": true, "nu": true}

// hostsHarness is whether a command line is of a program that outlives the harness it runs: a shell, or the lane runner
// (it becomes the user's shell, under the same pid, once its harness ends).
func hostsHarness(command string) bool {
	words := strings.Fields(command)
	if len(words) == 0 {
		return true // not told what it is
	}
	name := strings.TrimLeft(filepath.Base(words[0]), "-")
	return Shells[name] || hostPrograms[name] || contains(words, "--as="+RunnerEntry) || name == RunnerEntry
}

// replaceListener takes who's listener lock at lock: an earlier listener of who's, named by marker, is told to stop
// and its end waited for. What it had not told yet is in the lanes' records, past the caller's cursor: this one tells
// it. Only a process that is that listener is signalled, and never its group (it may be the harness's). It returns the
// lock's release and the Codex thread the earlier one pushed to ("" for none, or no earlier one). yields (nil for never) is
// whether an earlier one that runs keeps its place: errNotOurs then.
func replaceListener(lock, marker, who string, yields func(*listenerMark) bool) (func(), string, error) {
	deadline := time.Now().Add(seconds(subscribeReplaceS))
	earlier, looked := liveProcess{}, listenerMark{} // the one told to stop; the marker looked at, once each
	lost := ""                                       // the Codex thread the one told to stop pushed to
	var again time.Time                              // when to ask a ps that did not answer again
	for {
		taken, release, err := claim(lock)
		if err != nil {
			return nil, "", Fail("%s", osErrorText(err))
		}
		if taken {
			os.Remove(ReplacedMarker(marker))
			return release, lost, nil
		}
		if !time.Now().Before(deadline) {
			name := "it names no running process"
			if earlier.pid != 0 {
				name = fmt.Sprintf("pid %d", earlier.pid)
			}
			return nil, "", Fail("refused: the earlier listener of your pane (%s; %s) did not end within %s s: one per "+
				"caller; nothing was started", who, name, jsonvalue.FormatG(subscribeReplaceS))
		}
		if m := readListener(marker, who); m != nil && *m != looked && !time.Now().Before(again) {
			rows, ok := processRows(m.listener.pid)
			if ok {
				looked = *m
			} else {
				again = time.Now().Add(time.Second)
			}
			if ok && m.runs(rows) {
				if yields != nil && yields(m) {
					return nil, "", errNotOurs
				}
				earlier, lost = m.listener, listeningThread(rows[m.listener.pid].command)
				writeJSON(ReplacedMarker(marker), jsonvalue.NewObject("pid", earlier.pid, "by", os.Getpid()))
				sysKill(int(earlier.pid), syscall.SIGTERM)
			}
		}
		time.Sleep(seconds(replaceLookS))
	}
}

// anyExited is a channel closed once one of processes ended (a seam). Each is watched, once, before this returns, so one
// read as running after it is reported when it ends, whatever process gets its pid.
var anyExited = watchExits

func watchExits(processes ...liveProcess) <-chan struct{} {
	gone := make(chan struct{})
	var once sync.Once
	watched := map[liveProcess]bool{}
	for _, p := range processes {
		if watched[p] {
			continue
		}
		watched[p] = true
		wait := exitWait(int(p.pid))
		go func() {
			if wait == nil || !wait() {
				pollExit(p)
			}
			once.Do(func() { close(gone) })
		}()
	}
	return gone
}

// exitWait starts watching process pid with the OS's own event (subscribe_linux.go, subscribe_darwin.go): what waits
// for its end (false when it could not tell after all), nil when the OS offers none for it. A seam.
var exitWait = nativeExit

// pidIdentity is shared.PidIdentity (a seam).
var pidIdentity = shared.PidIdentity

// pollExit waits for p's end by looking every ConsumerPollS, where the OS reports none.
func pollExit(p liveProcess) {
	for {
		alive, text := pidIdentity(p.pid)
		if !alive {
			return
		}
		if at, ok := shared.ParseLstart(text); ok && !p.in(map[int64]processRow{p.pid: {since: at}}) {
			return // another process has its pid
		}
		time.Sleep(seconds(ConsumerPollS))
	}
}

// statusListeners are the callers a status names and their listeners, each looked at once.
type statusListeners struct {
	order []string
	found map[string]*listenerMark
	kept  map[string]keeper // the supervisors of those that push into their caller's session (#554, #592)
}

// of is pane's live listener as a status row holds it: its pid and its consumer's; nil for none, or no pane here.
func (s *statusListeners) of(pane string) any {
	if pane == "" {
		return nil
	}
	m, known := s.found[pane]
	if !known {
		if s.found == nil {
			s.found = map[string]*listenerMark{}
		}
		m = LiveListener(pane)
		s.found[pane], s.order = m, append(s.order, pane)
		if kept := supervisorOf(m); kept.pid != 0 {
			if s.kept == nil {
				s.kept = map[string]keeper{}
			}
			s.kept[pane] = kept
		}
	}
	if m == nil {
		return nil
	}
	row := jsonvalue.NewObject("pid", m.listener.pid, "consumer_pid", m.consumer.pid)
	if kept := s.kept[pane]; kept.pid != 0 {
		row.Set("supervisor_pid", kept.pid)
	}
	return row
}

// keeper is a listener's supervisor (listener_keeper.go), and the harness it is of.
type keeper struct {
	pid int64
	of  *keptHarness
}

// supervisorOf is the process that keeps m's listener running; the zero one for none.
func supervisorOf(m *listenerMark) keeper {
	if m == nil {
		return keeper{}
	}
	rows, _ := processRows(m.listener.pid)
	parent := rows[m.listener.pid].parent
	of := keptBy(rows[m.listener.pid].command)
	if parent <= 1 || of == nil {
		return keeper{}
	}
	rows, _ = processRows(parent)
	if !listens.MatchString(rows[parent].command) || !contains(strings.Fields(rows[parent].command), "--supervise") {
		return keeper{}
	}
	return keeper{parent, of}
}

// follow is whether pane's live listener follows lane now (listenerOn): the row's `listener` only says that pane has one.
func (s *statusListeners) follow(lane, pane string) bool {
	return s.of(pane) != nil && listenerOn(lane, pane) != nil
}

// streamedLanes are pane's lanes on other machines that its live listener follows now.
func streamedLanes(pane string) []string {
	var found []string
	for _, row := range Pointers() {
		if streamOn(row.Lane, pane, row.Record) != nil {
			found = append(found, row.Lane)
		}
	}
	return found
}

// lines name each caller's live listener. None is said of a caller without one: a ps that does not answer looks the same
// (--json says null).
func (s *statusListeners) lines() []string {
	var lines []string
	for _, pane := range s.order {
		if m := s.found[pane]; m != nil {
			line := fmt.Sprintf("listener of %s: alive (pid %d, read by pid %d); it follows that pane's lanes on this machine",
				pane, m.listener.pid, m.consumer.pid)
			if away := streamedLanes(pane); len(away) > 0 {
				line += " and, on other machines, " + strings.Join(away, ", ")
			}
			if kept := s.kept[pane]; kept.pid != 0 {
				line += fmt.Sprintf("; it %s (`kill %d`, its supervisor, stops it)", kept.of.there, kept.pid)
			}
			lines = append(lines, line)
		}
	}
	return lines
}
