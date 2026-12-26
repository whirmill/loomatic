package lane

// Whether a caller's listener (`lane subscribe --mine`) is really alive (#551), the one rule every armed check reads:
// WaitArmed, AnyWait (`lane checkpoint`, `lane status`), CallerWait, MineCoverage (the sends' coverage line, NoNetLine,
// the Stop guard). It is decided from the listener's marker and one ps call: no multiplexer, no other machine. The
// marker names four processes, each by pid and start time (a pid alone may be another process's by now): the listener,
// its consumer (the process that reads its lines or gets its pushes), the program its multiplexer started in the
// caller's pane (that pane's instance) and the harness running there. All four must be the same live processes. The
// listener ends once one of the last three does. A second listener of the same pane takes the first one's place.

import (
	"fmt"
	"os"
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

// processRow is one live process as ps lists it: its parent, its terminal's foreground process group (0 or less for
// none), its start time (epoch seconds) and its command line.
type processRow struct {
	parent, front, since int64
	command              string
}

// processRows are the live processes pids names (every one for none), by pid; ok false when ps cannot tell. A seam.
var processRows = psRows

func psRows(pids ...int64) (map[int64]processRow, bool) {
	argv := []string{"ps", "-ww", "-o", "pid=,ppid=,tpgid=,stat=,lstart=,command="}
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
		fields := strings.Fields(line) // pid, parent, foreground group, state, five of the start time, command
		if len(fields) < 9 || strings.HasPrefix(fields[3], "Z") {
			continue
		}
		pid, err := strconv.ParseInt(fields[0], 10, 64)
		started, ok := shared.ParseLstart(strings.Join(fields[4:9], " "))
		if err != nil || !ok {
			continue
		}
		row := processRow{since: started, command: strings.Join(fields[9:], " ")}
		row.parent, _ = strconv.ParseInt(fields[1], 10, 64)
		row.front, _ = strconv.ParseInt(fields[2], 10, 64)
		rows[pid] = row
	}
	return rows
}

// liveProcess is one process for its whole life: its pid and its start time.
type liveProcess struct{ pid, since int64 }

// in is whether rows hold that process, not another one that has its pid by now.
func (p liveProcess) in(rows map[int64]processRow) bool {
	row, ok := rows[p.pid]
	return ok && row.since-p.since <= startToleranceS && p.since-row.since <= startToleranceS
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

var listens = regexp.MustCompile(`\blane\b.*\ssubscribe(?:\s|$)`)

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
	if !callerName.MatchString(who) {
		return nil
	}
	path, err := ListenerMarker(who)
	if err != nil {
		return nil
	}
	m := readListener(path, who)
	if m == nil {
		return nil
	}
	rows, ok := processRows(m.listener.pid, m.consumer.pid, m.pane.pid, m.harness.pid)
	if !ok || !m.runs(rows) || !m.serves(rows) {
		return nil
	}
	return m
}

// listenerOn is who's live listener when it follows lane: an open lane of who's on this machine, as `watch --mine`
// counts them. Never one it only names, a lane on another machine (#552 will follow those).
func listenerOn(lane, who string) *listenerMark {
	if !LaneName.MatchString(lane) || Pointer(lane) != nil {
		return nil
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
	return listenerOn(lane, textOf(StartRecord(lane).Value("coordinator")))
}

// newListenerMark is the marker of a listener starting now in who's pane, read by the process consumer.
func newListenerMark(who string, consumer int64) (*listenerMark, error) {
	refused := func(why string, args ...any) (*listenerMark, error) {
		return nil, Fail("refused: %s; nothing was started", fmt.Sprintf(why, args...))
	}
	program, err := Named(LauncherBackend).ShellPID(who)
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
	if !inside { // a consumer outside the pane (a shared app-server): the pane's foreground program
		harness = pane
		if _, runs := rows[rows[pane].front]; runs {
			harness = rows[pane].front
		}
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

// replaceListener takes who's listener lock at lock: an earlier listener of who's, named by marker, is told to stop
// and its end waited for. What it had not told yet is in the lanes' records, past the caller's cursor: this one tells
// it. Only a process that is that listener is signalled, and never its group (it may be the harness's).
func replaceListener(lock, marker, who string) (func(), error) {
	deadline := time.Now().Add(seconds(subscribeReplaceS))
	earlier := liveProcess{}
	for {
		taken, release, err := claim(lock)
		if err != nil {
			return nil, Fail("%s", osErrorText(err))
		}
		if taken {
			os.Remove(ReplacedMarker(marker))
			return release, nil
		}
		if !time.Now().Before(deadline) {
			name := "it names no running process"
			if earlier.pid != 0 {
				name = fmt.Sprintf("pid %d", earlier.pid)
			}
			return nil, Fail("refused: the earlier listener of your pane (%s; %s) did not end within %s s: one per "+
				"caller; nothing was started", who, name, jsonvalue.FormatG(subscribeReplaceS))
		}
		if m := readListener(marker, who); m != nil && m.listener != earlier {
			if rows, ok := processRows(m.listener.pid); ok && m.runs(rows) {
				earlier = m.listener
				writeJSON(ReplacedMarker(marker), jsonvalue.NewObject("pid", earlier.pid, "by", os.Getpid()))
				sysKill(int(earlier.pid), syscall.SIGTERM)
			}
		}
		time.Sleep(seconds(replaceLookS))
	}
}

// anyExited is a channel closed once one of pids ended (a seam). Each is watched before this returns, so one read as
// running after it is reported when it ends, whatever process gets its pid.
var anyExited = watchExits

func watchExits(pids ...int64) <-chan struct{} {
	gone := make(chan struct{})
	var once sync.Once
	for _, pid := range pids {
		wait := exitWait(int(pid))
		go func() {
			if wait == nil || !wait() {
				pollExit(pid)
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

// pollExit waits for process pid's end by looking every ConsumerPollS, where the OS reports none.
func pollExit(pid int64) {
	alive, text := pidIdentity(pid)
	first, known := shared.ParseLstart(text)
	for alive {
		time.Sleep(seconds(ConsumerPollS))
		if alive, text = pidIdentity(pid); !alive {
			return
		}
		at, ok := shared.ParseLstart(text)
		if ok && !known {
			first, known = at, true
		} else if ok && !(liveProcess{pid, first}).in(map[int64]processRow{pid: {since: at}}) {
			return // another process has its pid
		}
	}
}

// statusListeners are the callers a status names and their listeners, each looked at once.
type statusListeners struct {
	order []string
	found map[string]*listenerMark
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
	}
	if m == nil {
		return nil
	}
	return jsonvalue.NewObject("pid", m.listener.pid, "consumer_pid", m.consumer.pid)
}

// lines say of each caller whether its listener is alive.
func (s *statusListeners) lines() []string {
	var lines []string
	for _, pane := range s.order {
		if m := s.found[pane]; m != nil {
			lines = append(lines, fmt.Sprintf("listener of %s: alive (pid %d, read by pid %d); it follows that pane's lanes "+
				"on this machine only", pane, m.listener.pid, m.consumer.pid))
		} else {
			lines = append(lines, fmt.Sprintf("listener of %s: none", pane))
		}
	}
	return lines
}
