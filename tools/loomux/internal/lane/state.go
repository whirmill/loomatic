package lane

// Lane state files: records, send markers, logs and result bookkeeping (state.py).

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// lockTimeout is the bounded wait (seconds) for the state directory lock, read at each call.
func lockTimeout() float64 {
	return shared.ConstantFloat("mux_lane.config.LOCK_TIMEOUT_S", LockTimeoutS)
}

// StateDir is this machine's lane state directory.
func StateDir() string { return shared.LaneStateDir(nil) }

// overlaySuffixes are the wait markers a forwarded command keeps in its scratch directory.
var overlaySuffixes = map[string]bool{".pid": true, ".replaced": true, ".watch": true, ".watch.replaced": true}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9_.-]`)

// safeName is text as one path component.
func safeName(text string) string { return unsafeName.ReplaceAllString(text, "_") }

// StatePath is the lane's file of this kind here (state.state_path).
func StatePath(lane, suffix string) string {
	if Overlay != "" && overlaySuffixes[suffix] {
		return filepath.Join(Overlay, safeName(lane)+suffix)
	}
	return shared.LaneFile(lane, suffix, nil)
}

// LaneDir is the lane's own directory in this machine's state directory.
func LaneDir(lane string) string { return filepath.Join(StateDir(), safeName(lane)) }

// The process's hold on the state directory lock: its holder goroutine and depth (re-entrant within a goroutine, as
// the Python's was within a thread; another goroutine waits, as another thread's flock on a new descriptor did).
var (
	lockMu     sync.Mutex
	lockHolder int64
	lockDepth  int
	lockGate   = make(chan struct{}, 1)
)

// goroutineID is this goroutine's number (runtime.Stack's first line).
func goroutineID() int64 {
	buffer := make([]byte, 64)
	buffer = buffer[:runtime.Stack(buffer, false)]
	fields := bytes.Fields(buffer)
	if len(fields) < 2 {
		return 0
	}
	id, _ := strconv.ParseInt(string(fields[1]), 10, 64)
	return id
}

// reenter is whether this goroutine already holds the lock (then its depth grows).
func reenter() bool {
	lockMu.Lock()
	defer lockMu.Unlock()
	if lockDepth > 0 && lockHolder == goroutineID() {
		lockDepth++
		return true
	}
	return false
}

func leave() {
	lockMu.Lock()
	lockDepth--
	lockMu.Unlock()
}

// gate takes the process's own gate (another goroutine's hold), until deadline (zero: forever); false past it.
func gate(deadline time.Time, poll bool) bool {
	if deadline.IsZero() && !poll {
		lockGate <- struct{}{}
		return true
	}
	for {
		select {
		case lockGate <- struct{}{}:
			return true
		default:
		}
		if poll || !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func held() {
	lockMu.Lock()
	lockHolder, lockDepth = goroutineID(), 1
	lockMu.Unlock()
}

func release() {
	lockMu.Lock()
	lockDepth, lockHolder = 0, 0
	lockMu.Unlock()
	<-lockGate
}

// errNotFound is FileNotFoundError(directory) of a lock asked with create false.
type errNotFound struct{ Path string }

func (e *errNotFound) Error() string {
	return fmt.Sprintf("[Errno 2] No such file or directory: %s", e.Path)
}

// RecordsLocked holds this machine's lock on the lane state directory around body (records_locked): timeout nil
// blocks, else a StateLockBusy past it; create false never creates a missing state directory (errNotFound). With the
// test constant LOCK_TRACE=<path>, each hold and each timed-out wait writes a trace row (traceLock).
func RecordsLocked(timeout *float64, create bool, body func() error) error {
	if reenter() {
		defer leave()
		return body()
	}
	directory := StateDir()
	if create {
		if err := os.MkdirAll(directory, 0o777); err != nil {
			return err
		}
	} else if !isDir(directory) {
		return &errNotFound{directory}
	}
	trace := shared.ConstantString("mux_lane.state.LOCK_TRACE", "")
	asked := time.Now()
	where := callerFrame()
	var deadline time.Time
	if timeout != nil {
		deadline = time.Now().Add(seconds(max(0, *timeout)))
	}
	if !gate(deadline, false) {
		if trace != "" {
			traceLocked(trace, time.Since(asked).Seconds(), 0, where, true)
		}
		return LockBusy(fmt.Sprintf("state lock busy after %s s (not a lane result)", jsonvalue.FormatG(*timeout)))
	}
	fd, err := syscall.Open(directory, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		<-lockGate
		return &os.PathError{Op: "open", Path: directory, Err: err}
	}
	defer syscall.Close(fd)
	if timeout == nil {
		for {
			err = flock(fd, syscall.LOCK_EX)
			if err != syscall.EINTR {
				break
			}
		}
		if err != nil {
			<-lockGate
			return err
		}
	} else {
		step := 0.005
		for {
			if err := flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
				break
			}
			if !create && !isDir(directory) {
				<-lockGate
				return &errNotFound{directory}
			}
			left := time.Until(deadline).Seconds()
			if left <= 0 {
				<-lockGate
				if trace != "" {
					traceLocked(trace, time.Since(asked).Seconds(), 0, where, true)
				}
				return LockBusy(fmt.Sprintf("state lock busy after %s s (not a lane result)", jsonvalue.FormatG(*timeout)))
			}
			time.Sleep(seconds(min(step, left)))
			step = min(step*1.5, 0.05)
		}
	}
	if !create && !sameDirectory(directory, fd) {
		<-lockGate
		return &errNotFound{directory}
	}
	start := time.Now()
	held()
	defer func() {
		if trace != "" { // still held: the rows of acquired holds follow the lock's order
			traceLocked(trace, start.Sub(asked).Seconds(), time.Since(start).Seconds(), where, false)
		}
		release()
	}()
	return body()
}

// TryLocked is try_locked: body(true) with the lock held, body(false) when it is busy (never waiting). With the test
// constant LOCK_TRACE=<path>, each hold writes a trace row (traceLock).
func TryLocked(create bool, body func(locked bool) error) error {
	if reenter() {
		defer leave()
		return body(true)
	}
	directory := StateDir()
	if create {
		if err := os.MkdirAll(directory, 0o777); err != nil {
			return err
		}
	} else if !isDir(directory) {
		return body(false)
	}
	trace := shared.ConstantString("mux_lane.state.LOCK_TRACE", "")
	where := callerFrame()
	if !gate(time.Time{}, true) {
		return body(false)
	}
	fd, err := syscall.Open(directory, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		<-lockGate
		return body(false)
	}
	defer syscall.Close(fd)
	if flock(fd, syscall.LOCK_EX|syscall.LOCK_NB) != nil || (!create && !sameDirectory(directory, fd)) {
		<-lockGate
		return body(false)
	}
	start := time.Now()
	held()
	defer func() {
		if trace != "" {
			traceLocked(trace, 0, time.Since(start).Seconds(), where, false)
		}
		release()
	}()
	return body(true)
}

func sameDirectory(directory string, fd int) bool {
	var path, open syscall.Stat_t
	if syscall.Stat(directory, &path) != nil || syscall.Fstat(fd, &open) != nil {
		return false
	}
	return path.Dev == open.Dev && path.Ino == open.Ino
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func seconds(value float64) time.Duration { return time.Duration(value * float64(time.Second)) }

// callerFrame is the frame that asked for the lock: "<file stem>.<function>:<line>" outside this file's lock helpers.
func callerFrame() string {
	for skip := 2; skip < 12; skip++ {
		pc, file, line, ok := runtime.Caller(skip)
		if !ok {
			break
		}
		name := runtime.FuncForPC(pc).Name()
		short := name[strings.LastIndex(name, ".")+1:]
		if strings.HasSuffix(file, "/state.go") && (short == "RecordsLocked" || short == "TryLocked" ||
			strings.HasPrefix(short, "func")) {
			continue
		}
		if strings.Contains(short, "func") { // a closure: name its function
			parts := strings.Split(name, ".")
			for index := len(parts) - 1; index >= 0; index-- {
				if !strings.HasPrefix(parts[index], "func") {
					short = parts[index]
					break
				}
			}
		}
		stem := strings.TrimSuffix(filepath.Base(file), ".go")
		return fmt.Sprintf("%s.%s:%d", stem, short, line)
	}
	return "?"
}

// flock and traceLocked are syscall.Flock and traceLock on the state lock's path (seams: the Python tests patch
// fcntl.flock and state._trace_lock).
var flock, traceLocked = syscall.Flock, traceLock

// traceLock writes one LOCK_TRACE=<path> row (only the program's name and subcommand, never its arguments): the
// command line `lane` was given (commandWords), else this process's (sys.argv).
func traceLock(path string, waited, heldS float64, where string, timedOut bool) {
	args := commandWords
	if len(args) == 0 && len(os.Args) > 0 && os.Args[0] != "" {
		args = append([]string{filepath.Base(os.Args[0])}, os.Args[1:]...)
	}
	words := []string{"lane"}
	if len(args) > 0 && args[0] != "" {
		words[0] = args[0]
	}
	if len(args) > 1 && regexp.MustCompile(`^[a-z][a-z-]{0,31}$`).MatchString(args[1]) {
		words = append(words, args[1])
	}
	row := jsonvalue.NewObject("at", jsonvalue.Round(float64(time.Now().UnixNano())/1e9, 3), "pid", os.Getpid(),
		"who", strings.Join(words, " "), "where", where, "thread", "MainThread",
		"wait_s", jsonvalue.Round(waited, 4), "hold_s", jsonvalue.Round(heldS, 4))
	if timedOut {
		row.Set("timeout", true)
	}
	fd, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return
	}
	defer fd.Close()
	fd.WriteString(jsonvalue.Dump(row) + "\n")
}

// commandWords is how this process was asked to run (the tool's name, then its arguments), for the lock trace: set by
// Main (the Python launcher's sys.argv).
var commandWords []string

// claim is a nonblocking flock of path (kept for the process's life of the returned close).
func claim(path string) (bool, func(), error) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		return false, nil, err
	}
	if syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		file.Close()
		return false, func() {}, nil
	}
	return true, func() { file.Close() }, nil
}

// LaneClaim is lane_claim: nonblocking per-name start/close ownership; release drops it.
func LaneClaim(lane string) (bool, func(), error) {
	directory := filepath.Join(StateDir(), ".claims")
	if err := os.MkdirAll(directory, 0o777); err != nil {
		return false, nil, err
	}
	return claim(filepath.Join(directory, filepath.Base(StatePath(lane, ".lock"))))
}

// CwdClaim is cwd_claim: nonblocking per-worktree start ownership (one lock per canonical path).
func CwdClaim(cwd string) (bool, func(), error) {
	directory := filepath.Join(StateDir(), ".claims")
	if err := os.MkdirAll(directory, 0o777); err != nil {
		return false, nil, err
	}
	sum := sha256.Sum256([]byte(realpath(cwd)))
	return claim(filepath.Join(directory, "cwd-"+hex.EncodeToString(sum[:])[:32]+".lock"))
}

// realpath is os.path.realpath (a missing tail kept as given).
func realpath(path string) string {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	if resolved, err := filepath.EvalSymlinks(absolute); err == nil {
		return resolved
	}
	// The longest existing prefix resolved, the rest appended (os.path.realpath with strict=False).
	parent, base := filepath.Dir(absolute), filepath.Base(absolute)
	if parent == absolute {
		return absolute
	}
	return filepath.Join(realpath(parent), base)
}

// StartRecord is start_record: nil means absent; an empty or unreadable start record still reserves the name ({}).
func StartRecord(lane string) *jsonvalue.Object {
	data, err := readFile(StatePath(lane, ".lane"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return jsonvalue.NewObject()
	}
	value, err := jsonvalue.DecodeString(string(data))
	if object, ok := value.(*jsonvalue.Object); ok && err == nil {
		return object
	}
	return jsonvalue.NewObject()
}

// IdentityFields is the optional identity metadata, beyond pane_id.
func IdentityFields(record *jsonvalue.Object) *jsonvalue.Object {
	out := jsonvalue.NewObject()
	for _, key := range []string{"generation", "started"} {
		if value, ok := record.Get(key); ok {
			out.Set(key, value)
		}
	}
	return out
}

// SameIdentity matches the pane plus the strongest available identity; never downgrading either side.
func SameIdentity(record, expected *jsonvalue.Object) bool {
	if record == nil {
		return false
	}
	pane, ok := record.Value("pane_id").(string)
	if !ok || pane == "" || !jsonvalue.Eq(pane, expected.Value("pane_id")) {
		return false
	}
	if record.Has("generation") || expected.Has("generation") {
		generation, ok := record.Value("generation").(string)
		return ok && generation != "" && jsonvalue.Eq(generation, expected.Value("generation"))
	}
	if record.Has("started") || expected.Has("started") {
		started, other := record.Value("started"), expected.Value("started")
		_, a := jsonvalue.Float(started)
		_, b := jsonvalue.Float(other)
		return a && b && jsonvalue.Eq(started, other)
	}
	return true // oldest mirrors had only a pane ID
}

// UpdateRecord is update_record: read, change (false leaves the file) and write one JSON record under the lock
// (TryLocked when bestEffort): the record written, or nil.
func UpdateRecord(path string, change func(*jsonvalue.Object) bool, bestEffort bool, timeout *float64) (*jsonvalue.Object,
	error) {
	var written *jsonvalue.Object
	apply := func() error {
		data := shared.ReadJSON(path)
		if data == nil || !change(data) {
			return nil
		}
		if err := writeJSON(path, data); err != nil {
			return err
		}
		written = data
		return nil
	}
	if bestEffort {
		err := TryLocked(true, func(locked bool) error {
			if !locked {
				return nil
			}
			return apply()
		})
		return written, err
	}
	err := RecordsLocked(timeout, true, apply)
	return written, err
}

// writeJSON is mux_shared.write_json (atomic, 0644, flushed to disk before the replace).
func writeJSON(path string, data any) error { return shared.WriteJSON(path, data, true) }

// readJSON is mux_shared.read_json.
func readJSON(path string) *jsonvalue.Object {
	noteRead(path)
	return shared.ReadJSON(path)
}

// readSeen sees every read of a lane file the watch judges by (nil: none; a test counts them, as the Python tests
// count Path.read_text, read_bytes and open).
var readSeen func(path string)

func noteRead(path string) {
	if readSeen != nil {
		readSeen(path)
	}
}

// readFile is os.ReadFile, seen by readSeen.
func readFile(path string) ([]byte, error) {
	noteRead(path)
	return os.ReadFile(path)
}

// Notify is state.notify: a notification on this machine's multiplexer; one that cannot be shown is no error.
func Notify(title, body string) {
	timeout := 30.0
	NotifyFailure(title, cut(body, 500), true, &timeout)
}

// LaneRecordPair is one lane and its record.
type LaneRecordPair struct {
	Lane   string
	Record *jsonvalue.Object
}

// LaneRecords is every start record here (or every record of another kind: ".forward").
func LaneRecords(suffix string) []LaneRecordPair {
	var out []LaneRecordPair
	for _, found := range shared.LaneRecords(suffix, nil) {
		if data := readJSON(found.Path); data != nil {
			out = append(out, LaneRecordPair{found.Lane, data})
		}
	}
	return out
}

// FlatRecordNote is what to do about the flat records of the previous layout here (of lane only, when given).
func FlatRecordNote(lane string) string {
	var found []string
	for _, name := range shared.FlatRecords(nil) {
		if lane == "" || name[:strings.LastIndex(name, ".")] == lane {
			found = append(found, name)
		}
	}
	if len(found) == 0 {
		return ""
	}
	return fmt.Sprintf("%s in %s: a lane record of the previous layout (before one directory per lane), never read "+
		"by this version: close that lane with the previous version, or remove the file", strings.Join(found, ", "),
		StateDir())
}

// UsageLog is this machine's usage log (usage.go).
const UsageLog = "events.jsonl"

// identity is a real directory's identity (device, inode); nil when none is there (a link is never followed).
func identity(path string) *fileID {
	var found syscall.Stat_t
	if syscall.Lstat(path, &found) != nil || found.Mode&syscall.S_IFMT != syscall.S_IFDIR {
		return nil
	}
	return &fileID{uint64(found.Dev), uint64(found.Ino)}
}

// ArmLive records the lane's directory as this call's wait or watch finds it once armed.
func ArmLive(lane string) { Live[LaneDir(lane)] = identity(LaneDir(lane)) }

// appendLive appends line to relative in directory only while it is the one the call armed in (same identity).
func appendLive(directory string, armed *fileID, relative, line string) {
	if armed == nil {
		return
	}
	handle, err := syscall.Open(directory, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return
	}
	defer syscall.Close(handle)
	var found syscall.Stat_t
	if syscall.Fstat(handle, &found) != nil || uint64(found.Dev) != armed.Dev || uint64(found.Ino) != armed.Ino {
		return
	}
	out, err := openat(handle, relative, syscall.O_WRONLY|syscall.O_APPEND|syscall.O_CREAT, 0o666)
	if err != nil {
		return
	}
	file := os.NewFile(uintptr(out), relative)
	defer file.Close()
	file.WriteString(line)
}

// logLine is message as a log's line.
func logLine(message string) string {
	return time.Now().Format("2006-01-02 15:04:05") + " " + message + "\n"
}

// Log appends to a lane log; a log that cannot be written never stops a wait (state.log).
func Log(path, message string) {
	line := logLine(message)
	for directory, armed := range Live {
		if relative, ok := relativeTo(path, directory); ok {
			appendLive(directory, armed, relative, line)
			return
		}
	}
	appendLog(path, line)
}

// appendLog appends line to a log outside every lane's directory. It reads none of this process's state, so any goroutine
// may call it; Log, which reads Live, is the main flow's.
func appendLog(path, line string) {
	if os.MkdirAll(filepath.Dir(path), 0o777) != nil {
		return
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o666)
	if err != nil {
		return
	}
	defer file.Close()
	file.WriteString(line)
}

// relativeTo is Path.relative_to: path below directory (lexically).
func relativeTo(path, directory string) (string, bool) {
	clean, base := filepath.Clean(path), filepath.Clean(directory)
	if clean == base {
		return ".", true
	}
	if strings.HasPrefix(clean, base+string(filepath.Separator)) {
		return clean[len(base)+1:], true
	}
	return "", false
}

// Digest is the sha256 of a file's bytes; "" when it cannot be read.
func Digest(path string) string {
	data, err := readFile(path)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// LaneRecord is the lane's start record here; {} without one.
func LaneRecord(lane string) *jsonvalue.Object {
	if record := readJSON(StatePath(lane, ".lane")); record != nil {
		return record
	}
	return jsonvalue.NewObject()
}

// UseLaneRecord works on the lane's multiplexer, as its start record names it; it returns the record.
func UseLaneRecord(lane string) *jsonvalue.Object {
	record := LaneRecord(lane)
	UseRecord(record)
	return record
}

// UseRecord works on the multiplexer a start record names; {} or nil for the launcher's.
func UseRecord(record *jsonvalue.Object) {
	if record.Len() == 0 {
		Backend = ""
		return
	}
	Backend = record.Str("backend")
	if Backend == "" {
		Backend = "herdr"
	}
}

// RearmCommand is the command that re-arms a wait on the lane.
func RearmCommand(lane string) string { return Tool + " wait " + lane }

// LastLine is the file's last non-blank line, stripped.
func LastLine(path string) string {
	data, err := readFile(path)
	if err != nil {
		return ""
	}
	lines := shared.SplitLines(strings.ToValidUTF8(string(data), "�"))
	for index := len(lines) - 1; index >= 0; index-- {
		if line := strings.TrimSpace(lines[index]); line != "" {
			return line
		}
	}
	return ""
}

// PutLocal writes data as <lane dir>/<name> on this machine (atomically): its path, and whether it replaced one.
func PutLocal(lane, name string, data []byte) (string, bool, error) {
	if !LaneName.MatchString(lane) {
		return "", false, Fail("put needs a lane name (%s), not %s", LaneNamePattern, jsonvalue.Quote(lane))
	}
	if !PutName.MatchString(name) {
		return "", false, Fail("put: the file name %s must match %s (no directories)", jsonvalue.Quote(name),
			PutNamePattern)
	}
	if len(data) > PutMax {
		return "", false, Fail("put: %d bytes is above the %d-byte bound", len(data), PutMax)
	}
	directory := LaneDir(lane)
	if err := os.MkdirAll(directory, 0o777); err != nil {
		return "", false, err
	}
	target := filepath.Join(directory, name)
	replaced := exists(target)
	if err := shared.ReplaceFile(target, data, true, 0o644); err != nil {
		return "", false, err
	}
	return target, replaced, nil
}

// exists is Path.exists (links followed).
func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// isFile is Path.is_file.
func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
