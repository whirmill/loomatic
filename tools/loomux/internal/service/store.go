// Package service is loomux-service's provider-neutral core (mux_service/core.py and runner.py): the command lifecycle,
// records and locks, the state texts, exits and respawn backoff, readiness scanning, the lane a service runs for, the
// command line and the `list` output, and the runner in the service's pane (docs/loomux.md, loomux-service).
//
// A Core runs over a provider (internal/provider: Rex or Herdr), the one interface to the multiplexer: the service's
// pane is the provider's OpenPane (or OpenWorkspace for a new `services` workspace) labeled svc-<name>, running the
// runner, followed with Locate, checked with PaneBusy, interrupted with SendKeys, read with Capture and closed with
// ClosePane. The entries (loomux-service on Rex, herdr-service) build one Core over their provider and Entry and run its
// Main: an Entry says only the command's name, help and record directory.
package service

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
	"golang.org/x/sys/unix"
)

// DefaultWorkspace is the dedicated workspace (Herdr) or session (Rex) services open in.
const DefaultWorkspace = "services"

// Name is a service name: lowercase kebab, at most 28 characters.
var Name = regexp.MustCompile(`^[a-z][a-z0-9-]{0,27}$`)

// knobs are LOOMUX_SERVICE_<name>'s defaults, in the Python's order.
var knobs = []struct {
	name  string
	value float64
}{{"STOP_S", 15}, {"FAST_S", 60}, {"BACKOFF_MAX_S", 300}, {"POLL_S", 1}}

// ReadyLines is how many output lines each --ready poll reads.
const ReadyLines = 200

// debugLine is a debug line (`ssh -v`), which the last output line skips when another one is there.
var debugLine = regexp.MustCompile(`(?i)^\s*(?:debug\d*:|\[?debug\]?[\s:]|DEBUG\b|\[DEBUG\])`)

// Record is a service's record.
type Record = *jsonvalue.Object

// Error is shown to the user as `<prog> <action>: <message>`.
type Error struct{ Message string }

func (e *Error) Error() string { return e.Message }

func fail(format string, args ...any) error { return &Error{fmt.Sprintf(format, args...)} }

// Clock is a time as the records' texts say it.
func Clock(at float64) string { return unixTime(at).Format("2006-01-02 15:04:05") }

// HHMMSS is a time of day (now when at is NaN).
func HHMMSS(at float64) string {
	if math.IsNaN(at) {
		return time.Now().Format("15:04:05")
	}
	return unixTime(at).Format("15:04:05")
}

func unixTime(at float64) time.Time {
	seconds := math.Floor(at)
	return time.Unix(int64(seconds), int64((at-seconds)*1e9))
}

// Now is time.time().
func Now() float64 { return float64(time.Now().UnixNano()) / 1e9 }

// number is a JSON number of a record (never a boolean).
func number(value any) (float64, bool) { return jsonvalue.Float(value) }

// Records and locks ---------------------------------------------------------------------------------------------

// fileLock is an exclusive flock on one file of the record directory, and of the former record directory where it
// exists (#310: the one a service started before the switch locks), exclusive across the process's goroutines too
// (a runner's readiness watcher writes the record). Not re-entrant: a caller holding it never takes it again.
type fileLock struct {
	mu       sync.Mutex
	dirs     func() []string
	filename string
}

func (l *fileLock) with(fn func() error) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	directories, err := lockDirs(l.dirs())
	if err != nil {
		return err
	}
	for _, directory := range directories {
		fd, err := unix.Open(filepath.Join(directory, l.filename),
			unix.O_WRONLY|unix.O_CREAT|unix.O_APPEND|unix.O_CLOEXEC, 0o666)
		if err != nil {
			return err
		}
		defer unix.Close(fd)
		for {
			if err := unix.Flock(fd, unix.LOCK_EX); !errors.Is(err, unix.EINTR) {
				if err != nil {
					return err
				}
				break
			}
		}
	}
	return fn()
}

// lockDirs are the directories a lock is taken in, in order: the record directory (made), then each former one that
// exists.
func lockDirs(dirs []string) ([]string, error) {
	if err := os.MkdirAll(dirs[0], 0o777); err != nil {
		return nil, err
	}
	out := []string{dirs[0]}
	for _, former := range dirs[1:] {
		if info, err := os.Stat(former); err == nil && info.IsDir() {
			out = append(out, former)
		}
	}
	return out, nil
}

// Store is a backend's service records: ${XDG_STATE_HOME:-~/.local/state}/<parts...>/<name>.json, written as
// json.dumps renders them (indented and sorted, or on one line in insertion order), atomically. Under loomux-service,
// the former mux-service directory is read beside it for one release (#310): a service started before the switch
// stays listed and stoppable, its record updated where it is; a new start writes its record under loomux-service.
type Store struct {
	Parts  []string
	Pretty bool
	record *fileLock
	mu     sync.Mutex
	locks  map[string]*fileLock
	onLock func() // a test's count of the record lock's uses
}

// NewStore is the store under parts.
func NewStore(pretty bool, parts ...string) *Store {
	s := &Store{Parts: parts, Pretty: pretty, locks: map[string]*fileLock{}}
	s.record = &fileLock{dirs: s.Dirs, filename: ".lock"}
	return s
}

// Dirs are the record directories: the one a new record is written in first, then the former one.
func (s *Store) Dirs() []string { return shared.StateDirs(shared.StateHome(nil), s.Parts...) }

// Dir is the record directory a new record is written in.
func (s *Store) Dir() string { return s.Dirs()[0] }

// Path is name's record: where it is (the loomux one winning), else in Dir.
func (s *Store) Path(name string) string { return shared.StateFile(s.Dirs(), name+".json") }

// Read is name's record (nil when there is none, or it is not a JSON object).
func (s *Store) Read(name string) Record { return shared.ReadJSON(s.Path(name)) }

// Dumps renders a record as the store writes it.
func (s *Store) Dumps(data Record) string {
	if s.Pretty {
		return jsonvalue.DumpIndent(data, 2, true) + "\n"
	}
	return jsonvalue.Dump(data)
}

// Write replaces name's record where it is.
func (s *Store) Write(name string, data Record) error {
	path := s.Path(name)
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return err
	}
	return shared.ReplaceFile(path, []byte(s.Dumps(data)), true, 0o644)
}

// WriteNew writes a new start's record in Dir, removing a former directory's record of the name it replaces (under
// the record lock).
func (s *Store) WriteNew(name string, data Record) error {
	if err := os.MkdirAll(s.Dir(), 0o777); err != nil {
		return err
	}
	if err := shared.ReplaceFile(filepath.Join(s.Dir(), name+".json"), []byte(s.Dumps(data)), true, 0o644); err != nil {
		return err
	}
	for _, former := range s.Dirs()[1:] {
		os.Remove(filepath.Join(former, name+".json"))
	}
	return nil
}

// Names are the recorded services of both record directories, once each, sorted.
func (s *Store) Names() []string {
	var names []string
	for _, path := range shared.StateGlob(s.Dirs(), "*.json") {
		names = append(names, strings.TrimSuffix(filepath.Base(path), ".json"))
	}
	sort.Strings(names)
	return names
}

// Locked runs fn under the record lock.
func (s *Store) Locked(fn func() error) error {
	if s.onLock != nil {
		s.onLock()
	}
	return s.record.with(fn)
}

// Lock is another lock beside the records (a workspace or session lock).
func (s *Store) Lock(filename string) func(fn func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	lock, ok := s.locks[filename]
	if !ok {
		lock = &fileLock{dirs: s.Dirs, filename: filename}
		s.locks[filename] = lock
	}
	return lock.with
}

// Operation runs fn serialized with every start, stop and restart of name, without blocking hooks or other
// services: another one under way is refused.
func (s *Store) Operation(name string, fn func() error) error {
	directories, err := lockDirs(s.Dirs())
	if err != nil {
		return err
	}
	for _, directory := range directories {
		fd, err := unix.Open(filepath.Join(directory, "."+name+".operation.lock"),
			unix.O_WRONLY|unix.O_CREAT|unix.O_APPEND|unix.O_CLOEXEC, 0o666)
		if err != nil {
			return err
		}
		defer unix.Close(fd)
		if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
			if errors.Is(err, unix.EWOULDBLOCK) {
				return fail("%s: another start, stop or restart is in progress", name)
			}
			return err
		}
	}
	return fn()
}

// apply sets each key to its value; a nil value removes the key.
func apply(data Record, changes ...any) {
	for index := 0; index+1 < len(changes); index += 2 {
		key := changes[index].(string)
		if changes[index+1] == nil {
			data.Pop(key)
		} else {
			data.Set(key, changes[index+1])
		}
	}
}

// update applies changes to this token's record (in the lock's holder); nil when it is not this token's.
func (s *Store) update(name, token string, changes ...any) (Record, error) {
	data := s.Read(name)
	if data == nil || !jsonvalue.Eq(data.Value("token"), token) {
		return nil, nil
	}
	apply(data, changes...)
	return data, s.Write(name, data)
}

// Update applies changes (nil removes a key) to this token's record; nil when it is not this token's.
func (s *Store) Update(name, token string, changes ...any) (Record, error) {
	var data Record
	err := s.Locked(func() (err error) {
		data, err = s.update(name, token, changes...)
		return err
	})
	return data, err
}

// Texts -----------------------------------------------------------------------------------------------------------

// ExitText is `code N`, naming the signal when N is 128 + a signal (how a shell reports a command a signal ended).
func ExitText(code int) string {
	if code > 128 {
		if name := unix.SignalName(syscall.Signal(code - 128)); name != "" {
			return fmt.Sprintf("code %d (%s)", code, name)
		}
	}
	return fmt.Sprintf("code %d", code)
}

// LastLine is the service's last output line in text, preferring one that is not a debug line, without the lines
// that carry the token; cut at 160 characters.
func LastLine(text, token string) string {
	var lines, real []string
	for _, line := range shared.SplitLines(text) {
		stripped := pyStrip(line)
		if stripped == "" || strings.Contains(line, token) {
			continue
		}
		lines = append(lines, stripped)
		if !debugLine.MatchString(stripped) {
			real = append(real, stripped)
		}
	}
	line := ""
	switch {
	case len(real) > 0:
		line = real[len(real)-1]
	case len(lines) > 0:
		line = lines[len(lines)-1]
	}
	if runes := []rune(line); len(runes) > 160 {
		return string(runes[:157]) + "..."
	}
	return line
}

func pyStrip(text string) string {
	return strings.TrimFunc(text, isPySpace)
}

// isPySpace is str.isspace() of one character.
func isPySpace(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\v', '\f', '\r', 0x1c, 0x1d, 0x1e, 0x1f, 0x85:
		return true
	}
	return r > 0x7f && (r == 0xa0 || r == 0x1680 || (r >= 0x2000 && r <= 0x200a) || r == 0x2028 || r == 0x2029 ||
		r == 0x202f || r == 0x205f || r == 0x3000)
}

// ReadyAfter scans a run's output for its --ready line: only lines after the run's marker count. (whether the marker
// was seen by now, whether the pattern matched).
func ReadyAfter(lines []string, marker string, seen bool, pattern *regexp.Regexp, token string) (bool, bool) {
	at := -1
	for index, line := range lines {
		if strings.Contains(line, marker) {
			at = index
		}
	}
	if at >= 0 {
		seen, lines = true, lines[at+1:]
	} else if !seen {
		return false, false
	}
	for _, line := range lines {
		if !strings.Contains(line, token) && pattern.MatchString(line) {
			return seen, true
		}
	}
	return seen, false
}

// GoneState is a gone record's state.
func GoneState(data Record) string {
	if at, ok := number(data.Value("gone_at")); ok {
		return fmt.Sprintf("gone (closed by hand at %s)", Clock(at))
	}
	return "gone"
}

func lastExitOf(data Record) (code any, at float64, ok bool) {
	last := data.Object("exit")
	if last == nil || last.Len() == 0 {
		return nil, 0, false
	}
	at, _ = number(last.Value("at"))
	return last.Value("code"), at, true
}

// LastExit is "last exit code N at TIME", "" without one.
func LastExit(data Record) string {
	code, at, ok := lastExitOf(data)
	if !ok {
		return ""
	}
	return fmt.Sprintf("last exit code %s at %s", jsonvalue.Str(code), Clock(at))
}

// BusyState is a service whose command (or its respawn wait) holds the pane: down and waiting, or running.
func BusyState(data Record, startingNote bool) string {
	code := LastExit(data)
	if next, ok := number(data.Value("next_run_at")); ok && next > Now() {
		delay := data.Value("delay")
		if delay == nil {
			delay = int64(0)
		}
		value, _ := number(delay)
		return fmt.Sprintf("down, respawn in %s s (backoff %s s; %s)", jsonvalue.FormatF(next-Now(), 0),
			jsonvalue.FormatG(value), code)
	}
	state := "running"
	if data.Value("health") == "down" {
		state += ", not ready again yet"
	} else if startingNote && data.Value("health") == "starting" {
		state += ", not ready yet"
	}
	if data.Truthy("respawn") {
		respawn, _ := number(data.Value("respawn"))
		state += fmt.Sprintf(" (respawn after %s s", jsonvalue.FormatG(respawn))
		if code != "" {
			state += "; " + code
		}
		state += ")"
	}
	return state
}

// IdleState is a service whose pane is back at its shell.
func IdleState(data Record) string {
	detail := "shell idle"
	if code, at, ok := lastExitOf(data); ok {
		detail = fmt.Sprintf("code %s at %s, shell idle", jsonvalue.Str(code), Clock(at))
	}
	if data.Value("health") == "interrupted" {
		detail += ", interrupted by hand (Ctrl-C)"
	}
	return fmt.Sprintf("exited (%s)", detail)
}

// MachineOption is whether an option word is --machine as argparse reads it: by any unique prefix of at least three
// characters, its value after `=` or as the next word.
func MachineOption(word string) bool {
	name, _, _ := strings.Cut(word, "=")
	return len(name) >= 3 && strings.HasPrefix("--machine", name)
}

// RemoteArgs is the command line to run on the machine --machine names: every --machine dropped and, from a lane
// (lane: its name, ok), the hidden --lane-guard on start and restart.
func RemoteArgs(argv []string, lane string, inLane bool) []string {
	split := len(argv)
	for index, word := range argv {
		if word == "--" {
			split = index
			break
		}
	}
	options, command := argv[:split], argv[split:]
	var stripped []string
	for index := 0; index < len(options); {
		if MachineOption(options[index]) {
			if strings.Contains(options[index], "=") {
				index++
			} else {
				index += 2
			}
			continue
		}
		stripped = append(stripped, options[index])
		index++
	}
	if inLane && len(stripped) > 0 && (stripped[0] == "start" || stripped[0] == "restart") {
		if lane == "" {
			lane = shared.UnnamedLane
		}
		stripped = append(stripped, "--lane-guard="+lane)
	}
	return append(stripped, command...)
}

// Exit is what one recorded exit means: the health before it, whether it runs again and after how long.
type Exit struct {
	Was   string
	Again bool
	Delay float64
	Fast  bool
}

// launchSpec is what a stopped record keeps: the launch specification `restart` starts again, and the run's token.
var launchSpec = []string{"backend", "cwd", "command", "ready", "timeout_s", "respawn", "session_id", "workspace_id",
	"session_label", "workspace_override", "lane", "machine", "token"}

// StartS is how long `start` waits for the runner to begin, without --ready (a variable for the tests).
var StartS = 30.0

// LstartToleranceS is the clock drift a runner's recorded start time may show.
const LstartToleranceS = 2

// Detached begins the state of a service whose pane is gone while its runner lives.
const Detached = "running, detached"

// hostHints is how a saved machine is added, in --machine's refusal.
var hostHints = map[string]string{
	"rex":   "no Rex host %s (rex hosts); adding one is the user's: rex hosts add %s ssh://USER@HOST",
	"herdr": "no saved Herdr machine %s (herdr machine list); saving one is the user's: herdr machine add <ssh-target> --label %s",
}

func recordTimestamp(data Record) (float64, bool) {
	for _, key := range []string{"run_started_at", "started_at"} {
		if value, ok := number(data.Value(key)); ok {
			return value, true
		}
	}
	return 0, false
}

// pidIdentity is shared.PidIdentity (a test's stand-in).
var pidIdentity = shared.PidIdentity

// RunnerAlive is whether the recorded runner is still alive with the same identity (PID and start time): a reused
// PID started at another time (outside the tolerance) is not; for a record without `runner_started`, a live process
// started more than the tolerance after the run is a reused PID. False once `shell_pid` is recorded.
func RunnerAlive(data Record) bool {
	if data.Truthy("shell_pid") {
		return false
	}
	pid, ok := jsonvalue.Int(data.Value("runner_pid"))
	if !ok || pid <= 0 {
		return false
	}
	alive, current := pidIdentity(pid)
	if !alive {
		return false
	}
	recorded := data.Value("runner_started")
	currentAt, currentOK := shared.ParseLstart(current)
	if jsonvalue.Truthy(recorded) && current != "" {
		recordedAt, recordedOK := shared.ParseLstart(recorded)
		if currentOK && recordedOK {
			drift := currentAt - recordedAt
			if drift < 0 {
				drift = -drift
			}
			return drift <= LstartToleranceS
		}
		return jsonvalue.Eq(recorded, current)
	}
	if !jsonvalue.Truthy(recorded) && currentOK {
		if at, ok := recordTimestamp(data); ok && float64(currentAt) > at+LstartToleranceS {
			return false
		}
	}
	return true
}

// LaunchSpecOf is what a record starts again from: its own fields, or its retry_spec while it keeps one.
func LaunchSpecOf(data Record) Record {
	if spec := data.Object("retry_spec"); spec != nil {
		return spec
	}
	return data
}

// StoppedRecord is a stopped record: the launch specification of data, its token, the stop time.
func StoppedRecord(data Record) Record {
	spec := LaunchSpecOf(data)
	kept := jsonvalue.NewObject()
	for _, key := range launchSpec {
		if spec.Has(key) {
			kept.Set(key, spec.Value(key))
		}
	}
	if data.Has("token") {
		kept.Set("token", data.Value("token"))
	}
	kept.Set("stopped_at", Now())
	return kept
}
