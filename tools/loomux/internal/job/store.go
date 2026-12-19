// Package job is loomux-job's provider-neutral core (the Python's mux_job.core, docs/loomux.md, loomux-job): records, the
// runner, wait, status, log, stop, clean and prune over one provider. The job's window or tab is the provider's
// OpenPane (labeled job-<name>); everything else is the same on both providers: the state layout
// (${XDG_STATE_HOME:-~/.local/state}/loomux-job/<backend>/, 0700: <name>.json, <name>.log, <name>.result), the result
// file, the auto-close, the stop rules, the owner each record keeps, the lane-scoped clean and the expiry.
package job

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
	"golang.org/x/sys/unix"
)

// Prog is the command's name in messages; Source who reports a job's status (its former mux name kept: a runner of
// either release reports and clears the same status).
const (
	Prog   = "loomux-job"
	Source = "loomatic:mux-job"
)

// Name is a job's name.
var Name = regexp.MustCompile(`^[a-z][a-z0-9-]{0,27}$`)

// Knobs are the LOOMUX_JOB_* tuning values and their defaults.
var Knobs = map[string]float64{"STOP_S": 10.0, "KILL_S": 5.0, "STOP_RECORD_S": 3.0, "POLL_S": 1.0,
	"LOG_MAX_BYTES": 64.0 * 1024 * 1024, "CLOSE_DELAY_S": 0.5, "PRUNE_DONE_H": 24.0, "PRUNE_FAILED_D": 7.0,
	"PRUNE_MAX_JOBS": 100.0, "PRUNE_MAX_BYTES": 1024.0 * 1024 * 1024}

var knobOrder = []string{"STOP_S", "KILL_S", "STOP_RECORD_S", "POLL_S", "LOG_MAX_BYTES", "CLOSE_DELAY_S",
	"PRUNE_DONE_H", "PRUNE_FAILED_D", "PRUNE_MAX_JOBS", "PRUNE_MAX_BYTES"}

// The core's constants.
const (
	PruneEveryS     = 3600
	ResultLines     = 20
	CoalesceS       = 1.0
	EventBackstopS  = 5.0
	KnobPrefix      = "LOOMUX_JOB_"
	WaitStatPollEnv = "LOOMUX_JOB_WAIT_STAT_POLL"
)

// Final are the states a job ends in.
var Final = map[string]bool{"done": true, "failed": true, "stopped": true, "gone": true}

var control = regexp.MustCompile("[\x00-\x1f\u007f-\u009f]")

// AsyncRefusal is the wait's refusal inside `... &`.
const AsyncRefusal = "refused: this runs as `... &` inside a compound shell command (SIGINT and SIGQUIT are ignored, " +
	"as a shell starts an asynchronous list), so its outcome would wake nobody: the harness wakes on the exit of the " +
	"command it runs, not of a job inside it. Run one wait per command, never `a & b & wait`: in Claude Code one " +
	"run_in_background command. (LANE_ASYNC_OK=1 skips this check.)"

// Error is a loomux-job failure shown as `loomux-job <action>: <message>` (exit 1).
type Error struct{ Message string }

func (e *Error) Error() string { return e.Message }

func fail(format string, args ...any) error { return &Error{fmt.Sprintf(format, args...)} }

// Record is a job's record.
type Record = *jsonvalue.Object

// Knob is LOOMUX_JOB_<name> as a number, else its default.
func Knob(name string) (float64, error) {
	if value := os.Getenv(KnobPrefix + name); value != "" {
		number, err := shared.PyFloat(value)
		if err != nil {
			return 0, fail("%s%s=%s is not a number", KnobPrefix, name, jsonvalue.Quote(value))
		}
		return number, nil
	}
	return Knobs[name], nil
}

func knob(name string) float64 {
	value, err := Knob(name)
	if err != nil {
		panic(err)
	}
	return value
}

// Switch is a non-numeric setting (AUTO_PRUNE).
func Switch(name string) string { return os.Getenv(KnobPrefix + name) }

// KnobEnv is the knobs set here, for the runner's environment.
func KnobEnv() []kv {
	var out []kv
	for _, name := range knobOrder {
		if os.Getenv(KnobPrefix+name) != "" {
			out = append(out, kv{KnobPrefix + name, jsonvalue.FormatG(knob(name))})
		}
	}
	return out
}

type kv struct{ key, value string }

// RunnerEnv is what the runner's environment needs from here: the state directory and the knobs set.
func RunnerEnv() []kv {
	var out []kv
	if value := os.Getenv("XDG_STATE_HOME"); value != "" {
		out = append(out, kv{"XDG_STATE_HOME", value})
	}
	return append(out, KnobEnv()...)
}

// LabelOf is the job's window or tab (and pane) label.
func LabelOf(name any) string { return "job-" + jsonvalue.Str(name) }

// Now is time.time().
func Now() float64 { return float64(time.Now().UnixMicro()) / 1e6 }

func localTime(at float64) time.Time {
	return time.Unix(int64(at), int64((at-float64(int64(at)))*1e9)).Local()
}

// Clock is time.strftime("%Y-%m-%d %H:%M:%S", localtime(at)).
func Clock(at float64) string { return localTime(at).Format("2006-01-02 15:04:05") }

// HHMMSS is time.strftime("%H:%M:%S", localtime(at)).
func HHMMSS(at float64) string { return localTime(at).Format("15:04:05") }

// LstartToleranceS is how far a runner's start time may move (whole seconds, boot-time corrections).
const LstartToleranceS = 2

// StartedCacheS is how long a PID's start time is kept: the Python keeps it for its short process's life; the lane
// engine runs this core in a process that may live long, where a PID can die and be reused.
const StartedCacheS = 2

type startedEntry struct {
	started string
	at      time.Time
}

var (
	startedMu    sync.Mutex
	startedCache = map[int64]startedEntry{}
)

// PidStarted is when the live process pid started, as `ps -o lstart=` prints it in the C locale and UTC, or "". A
// start time read is kept StartedCacheS seconds (safe for concurrent callers); "" (ps could not tell) is not kept.
func PidStarted(pid any) string {
	number, _ := jsonvalue.Int(pid)
	if !shared.PidAlive(pid) {
		startedMu.Lock()
		delete(startedCache, number)
		startedMu.Unlock()
		return ""
	}
	startedMu.Lock()
	entry, ok := startedCache[number]
	startedMu.Unlock()
	if ok && time.Since(entry.at) < StartedCacheS*time.Second {
		return entry.started
	}
	started := shared.PidStarted(number)
	startedMu.Lock()
	if started == "" {
		delete(startedCache, number)
	} else {
		startedCache[number] = startedEntry{started, time.Now()}
	}
	startedMu.Unlock()
	return started
}

// RunnerAlive is whether the recorded runner still runs and is still the same process (identity: by its start time
// too; a record without one trusts the PID).
func RunnerAlive(data Record, identity bool) bool {
	runner := data.Value("runner_pid")
	if !shared.PidAlive(runner) {
		return false
	}
	if !identity {
		return true
	}
	recorded, ok := data.Value("runner_started").(string)
	if !ok || strings.TrimSpace(recorded) == "" {
		return true
	}
	now, ok := shared.ParseLstart(PidStarted(runner))
	if !ok {
		return true
	}
	then, ok := shared.ParseLstart(recorded)
	return ok && abs(now-then) <= LstartToleranceS
}

func abs(value int64) int64 {
	if value < 0 {
		return -value
	}
	return value
}

var (
	programName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,31}$`)
	subcommand  = regexp.MustCompile(`^[a-z][a-z0-9-]{0,23}$`)
	assignment  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
)

// SubcommandPrograms are programs whose first positional word is a subcommand (pi-loomatic-core/activity.ts keeps the
// same list).
var SubcommandPrograms = map[string]bool{}

func init() {
	for _, name := range strings.Fields(`agent-memory apk apt apt-get asdf aws az bazel brew bun cargo cmake colima conda deno direnv dnf docker doctl
dotnet dpkg engram flatpak fly flyctl forge-task gcloud gh git glab go gradle gsutil hatch hcloud helm herdr
herdr-job herdr-service hg jj journalctl just kubectl kustomize lane launchctl limactl loomem loomux loomux-job
loomux-service make mamba mise mux mux-job mux-service mvn nerdctl netlify next nix npm nx openssl orb orbctl
packer pacman pdm pi-memory pip pip3 pipx playwright pnpm podman poetry prisma pulumi railway rex ruff rustup
service snap supabase svn swift systemctl tailscale terraform tmux tofu turbo uv vagrant vastai vercel vite
wrangler wt yarn yum zellij zig`) {
		SubcommandPrograms[name] = true
	}
}

// Wrappers are looked through, with the options that take a value.
var Wrappers = map[string]map[string]bool{
	"env": set("-u", "--unset", "-C", "--chdir", "-S"), "lane-heavy": set("--wait-min"), "nice": set("-n"),
	"nohup": set(), "time": set(), "caffeinate": set("-w", "-t"), "unbuffer": set(), "stdbuf": set("-i", "-o", "-e"),
	"timeout": set("-s", "-k", "--signal", "--kill-after"), "gtimeout": set("-s", "-k", "--signal", "--kill-after"),
	"exec": set("-a"), "command": set(), "safe-run": set("--rw")}

func set(items ...string) map[string]bool {
	out := map[string]bool{}
	for _, item := range items {
		out[item] = true
	}
	return out
}

// Summarize is `program subcommand` (subcommand only for SubcommandPrograms), `program`, or `command`.
func Summarize(command []string) string {
	index := 0
	for index < len(command) {
		word := command[index]
		name := filepath.Base(word)
		if assignment.MatchString(word) {
			index++
			continue
		}
		options, wrapper := Wrappers[name]
		if !wrapper {
			break
		}
		rest := command[index+1:]
		if name == "safe-run" {
			if at := indexOf(rest, "--"); at >= 0 {
				index += at + 2
				continue
			}
		}
		index++
		for index < len(command) && (strings.HasPrefix(command[index], "-") || assignment.MatchString(command[index])) {
			if command[index] == "--" {
				index++
				break
			}
			if options[command[index]] {
				index += 2
			} else {
				index++
			}
		}
		if name == "timeout" || name == "gtimeout" {
			index++
		}
	}
	if index >= len(command) {
		return "command"
	}
	program := filepath.Base(command[index])
	if command[index] == "" {
		program = ""
	}
	if !programName.MatchString(program) || strings.Contains(command[index], "://") {
		return "command"
	}
	following := ""
	if index+1 < len(command) {
		following = command[index+1]
	}
	if SubcommandPrograms[program] && subcommand.MatchString(following) {
		return program + " " + following
	}
	return program
}

func indexOf(list []string, value string) int {
	for index, item := range list {
		if item == value {
			return index
		}
	}
	return -1
}

// Store is a provider's records and files: ${XDG_STATE_HOME:-~/.local/state}/loomux-job/<provider>/ (0700), and the
// former mux-job/<provider>/ read beside it for one release (#310): a job started before the switch stays listed,
// waitable and stoppable, its record updated where it is; a new job is always written under loomux-job. A name recorded
// under both is one job, loomux-job's; the former copy behind it is still checked, stopped and closed with it and its
// files go with the job's, so it never comes back as the job.
type Store struct {
	Backend string
	// pinned, when set, is the one directory of this view's records (a copy of Copies).
	pinned string
}

// Dirs are the record directories: the loomux one (written) first, then the former one.
func (s *Store) Dirs() []string {
	return shared.StateDirs(shared.StateHome(nil), "loomux-job", s.Backend)
}

// StateDir is the record directory a new job is written in.
func (s *Store) StateDir() string { return s.Dirs()[0] }

// DirOf is the directory of name's record: where its record is (the loomux one winning), else StateDir.
func (s *Store) DirOf(name string) string {
	if s.pinned != "" {
		return s.pinned
	}
	return filepath.Dir(shared.StateFile(s.Dirs(), name+".json"))
}

// Copies are views of name's records, one per record directory holding <name>.json, the loomux one (the job) first.
func (s *Store) Copies(name string) []*Store {
	var copies []*Store
	for _, directory := range s.Dirs() {
		if _, err := os.Lstat(filepath.Join(directory, name+".json")); err == nil {
			copies = append(copies, &Store{Backend: s.Backend, pinned: directory})
		}
	}
	return copies
}

// Shadowed are name's former records hidden behind the one that wins (#310), in directory order.
func (s *Store) Shadowed(name string) []Record {
	var records []Record
	copies := s.Copies(name)
	for index := 1; index < len(copies); index++ {
		if data := copies[index].ReadRecord(name); data != nil {
			records = append(records, data)
		}
	}
	return records
}

// NewPath is <name><suffix> where a new job is written: always under StateDir.
func (s *Store) NewPath(name, suffix string) string { return filepath.Join(s.StateDir(), name+suffix) }

// PrivateDir is the record directory, made 0700.
func (s *Store) PrivateDir() (string, error) {
	directory := s.StateDir()
	if err := os.MkdirAll(filepath.Dir(directory), 0o777); err != nil {
		return "", err
	}
	if err := os.Mkdir(directory, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	info, err := os.Stat(directory)
	if err != nil {
		return "", err
	}
	if info.Mode().Perm()&0o077 != 0 {
		os.Chmod(directory, 0o700)
	}
	return directory, nil
}

// PathOf is <name><suffix> in the record directory.
func (s *Store) PathOf(name, suffix string) string { return filepath.Join(s.DirOf(name), name+suffix) }

// ReadRecord is the job's record, nil for none.
func (s *Store) ReadRecord(name string) Record { return shared.ReadJSON(s.PathOf(name, ".json")) }

// WritePrivate writes a record or result, 0600, replaced atomically (no fsync).
func (s *Store) WritePrivate(path, text string) error {
	if _, err := s.PrivateDir(); err != nil {
		return err
	}
	return shared.WritePrivate(path, []byte(text), false)
}

// WriteRecord writes the record as json.dumps(data, indent=2, sort_keys=True) + "\n".
func (s *Store) WriteRecord(name string, data Record) error {
	return s.WritePrivate(s.PathOf(name, ".json"), jsonvalue.DumpIndent(data, 2, true)+"\n")
}

// WriteNewRecord writes a new job's record under StateDir, whatever directory an earlier run of the name used.
func (s *Store) WriteNewRecord(name string, data Record) error {
	return s.WritePrivate(s.NewPath(name, ".json"), jsonvalue.DumpIndent(data, 2, true)+"\n")
}

// Locked runs fn under the lock of every read-modify-write of the records: the record directory's, then the former
// directory's where it exists (the one a job started before the switch updates its record under).
func (s *Store) Locked(fn func() error) error {
	directory, err := s.PrivateDir()
	if err != nil {
		return err
	}
	directories := []string{directory}
	for _, former := range s.Dirs()[1:] {
		if info, err := os.Stat(former); err == nil && info.IsDir() {
			directories = append(directories, former)
		}
	}
	for _, each := range directories {
		fd, err := unix.Open(filepath.Join(each, ".lock"), unix.O_WRONLY|unix.O_CREAT|unix.O_APPEND|unix.O_CLOEXEC,
			0o600)
		if err != nil {
			return err
		}
		defer unix.Close(fd)
		for {
			err = unix.Flock(fd, unix.LOCK_EX)
			if !errors.Is(err, unix.EINTR) {
				break
			}
		}
		if err != nil {
			return err
		}
	}
	return fn()
}

// Changes are a record's changes, in order: a nil value removes the key.
type Changes []any

// Update applies changes (key, value pairs) to this token's record; nil when it is not this token's.
func (s *Store) Update(name, token string, changes ...any) (Record, error) {
	var data Record
	err := s.Locked(func() error {
		var err error
		data, err = s.UpdateHeld(name, token, changes...)
		return err
	})
	return data, err
}

// UpdateHeld is Update for a caller already inside Locked: a lock is never taken twice (flock is per open file, so
// a second one blocks this very process).
func (s *Store) UpdateHeld(name, token string, changes ...any) (Record, error) {
	data := s.ReadRecord(name)
	if data == nil || data.Value("token") != token {
		return nil, nil
	}
	apply(data, changes...)
	return data, s.WriteRecord(name, data)
}

func apply(data Record, changes ...any) {
	for index := 0; index+1 < len(changes); index += 2 {
		key := changes[index].(string)
		if changes[index+1] == nil {
			data.Delete(key)
		} else {
			data.Set(key, changes[index+1])
		}
	}
}

// RemoveFiles removes the job's files from every record directory (a former copy goes with the job, never coming back
// as it): the names removed, once each.
func (s *Store) RemoveFiles(name string) []string {
	var removed []string
	seen := map[string]bool{}
	directories := s.Dirs()
	if s.pinned != "" {
		directories = []string{s.pinned}
	}
	for _, directory := range directories {
		for _, suffix := range []string{".log", ".log.1", ".result", ".json"} {
			path := filepath.Join(directory, name+suffix)
			if _, err := os.Lstat(path); err == nil {
				if os.Remove(path) == nil && !seen[name+suffix] {
					seen[name+suffix] = true
					removed = append(removed, name+suffix)
				}
			}
		}
	}
	return removed
}

// AllNames is every recorded job of both record directories, once each, sorted.
func (s *Store) AllNames() []string {
	var names []string
	for _, path := range shared.StateGlob(s.Dirs(), "*.json") {
		names = append(names, strings.TrimSuffix(filepath.Base(path), ".json"))
	}
	sort.Strings(names)
	return names
}

// LogTail is the last count lines of the job's output (all with count 0), reaching into <name>.log.1.
func (s *Store) LogTail(name string, count int) []string {
	older := s.PathOf(name, ".log.1")
	lines := shared.TailLines(s.PathOf(name, ".log"), count)
	if _, err := os.Stat(older); err == nil && (count <= 0 || len(lines) < count) {
		want := 0
		if count > 0 {
			want = count - len(lines)
		}
		lines = append(shared.TailLines(older, want), lines...)
	}
	return lines
}

// JobBytes is the size of the job's files.
func (s *Store) JobBytes(name string) int64 {
	var total int64
	for _, suffix := range []string{".log", ".log.1", ".result", ".json"} {
		if info, err := os.Stat(s.PathOf(name, suffix)); err == nil {
			total += info.Size()
		}
	}
	return total
}

// StateOf is the recorded state, or gone when the runner died without recording an end.
func StateOf(data Record, identity bool) string {
	state := data.Str("state")
	if state == "" {
		state = "starting"
	}
	if Final[state] {
		return state
	}
	alive := RunnerAlive(data, identity)
	if data.Truthy("stopped_at") && !alive {
		return "stopped"
	}
	if data.Truthy("runner_pid") && !alive {
		return "gone"
	}
	return state
}

// Seconds is a duration as the job's messages say it (12.3 s, 4m05s, 2h07m).
func Seconds(value float64) string {
	if value < 60 {
		return jsonvalue.FormatF(value, 1) + " s"
	}
	minutes, rest := int(value)/60, int(value)%60
	if minutes < 60 {
		return fmt.Sprintf("%dm%02ds", minutes, rest)
	}
	return fmt.Sprintf("%dh%02dm", minutes/60, minutes%60)
}

// Log is the job's log, 0600: past half of LOG_MAX_BYTES the current part moves to <name>.log.1.
type Log struct {
	path   string
	part   int
	handle *os.File
	size   int
}

// OpenLog truncates and opens the job's log.
func OpenLog(path string, maxBytes float64) (*Log, error) {
	log := &Log{path: path, part: max(4096, int(maxBytes/2))}
	handle, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, err
	}
	log.handle = handle
	return log, nil
}

// Write appends data, rotating first when it would pass the part's size.
func (l *Log) Write(data []byte) {
	if l.size+len(data) > l.part && l.size > 0 {
		l.handle.Close()
		os.Rename(l.path, l.path+".1")
		handle, err := os.OpenFile(l.path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
		if err != nil {
			return
		}
		l.handle, l.size = handle, 0
		marker := []byte(fmt.Sprintf("[%s: earlier output is in %s.1; older output was dropped]\n", Prog,
			filepath.Base(l.path)))
		l.handle.Write(marker)
		l.size += len(marker)
	}
	if _, err := l.handle.Write(data); err == nil {
		l.size += len(data)
	}
}

// Close closes the log.
func (l *Log) Close() { l.handle.Close() }

var (
	escape      = regexp.MustCompile(`\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[PX^_][^\x1b]*\x1b\\|[ -/]*[0-~])`)
	escapeStart = regexp.MustCompile(`\x1b(?:\[[0-?]*[ -/]*|\][^\x07\x1b]*\x1b?|[PX^_][^\x1b]*\x1b?|[ -/]*)\z`)
	logControl  = regexp.MustCompile(`[\x00-\x08\x0b\x0c\x0e-\x1f\x7f]`)
	crlf        = regexp.MustCompile(`\r+\n`)
)

// LogText bounds.
const (
	HeldMax  = 4096
	LineMax  = 65536
	PartialS = 1.0
)

// LogText is the job's terminal output as the log's plain text: no escape sequences, LF line ends, a carriage return
// starting its line over; a line unfinished after PartialS goes to the log as far as it is.
type LogText struct {
	PartialS float64
	held     []byte
	line     []byte
	open     bool
	since    float64
	waiting  bool
}

// NewLogText is a LogText with PartialS.
func NewLogText() *LogText { return &LogText{PartialS: PartialS} }

// Monotonic is time.monotonic().
func Monotonic() float64 { return float64(time.Since(epoch)) / float64(time.Second) }

var epoch = time.Now()

// Feed takes a chunk of output and returns what the log gets now (now < 0: the clock's).
func (t *LogText) Feed(data []byte, now float64) []byte {
	data = append(append([]byte{}, t.held...), data...)
	t.held = nil
	if cut := escapeStart.FindIndex(data); cut != nil {
		rest := append([]byte{}, data[cut[0]:]...)
		data = data[:cut[0]]
		if len(rest) <= HeldMax {
			t.held = rest
		}
	}
	body := bytes.TrimRight(data, "\r")
	t.held = append(append([]byte{}, data[len(body):]...), t.held...)
	text := crlf.ReplaceAll(logControl.ReplaceAll(escape.ReplaceAll(body, nil), nil), []byte("\n"))
	lines := bytes.Split(text, []byte("\n"))
	last := lines[len(lines)-1]
	var out []byte
	for _, line := range lines[:len(lines)-1] {
		out = append(out, t.settle(append(append([]byte{}, t.line...), line...))...)
		out = append(out, '\n')
		t.line, t.waiting = nil, false
	}
	if now < 0 {
		now = Monotonic()
	}
	t.extend(last, now)
	return append(out, t.tick(now, len(t.line) > LineMax)...)
}

func (t *LogText) settle(line []byte) []byte {
	restarted := bytes.IndexByte(line, '\r') >= 0
	if at := bytes.LastIndexByte(line, '\r'); at >= 0 {
		line = line[at+1:]
	}
	var out []byte
	if t.open && restarted {
		out = append(out, '\n')
	}
	t.open = false
	return append(out, line...)
}

func (t *LogText) extend(text []byte, now float64) {
	if len(text) == 0 {
		return
	}
	line := append(append([]byte{}, t.line...), text...)
	if at := bytes.LastIndexByte(line, '\r'); at >= 0 {
		line = append([]byte{'\r'}, line[at+1:]...)
	}
	t.line = line
	if !t.waiting {
		t.since, t.waiting = now, true
	}
}

// Tick is the unfinished line, once it waited PartialS (or at once with force); now < 0: the clock's.
func (t *LogText) Tick(now float64, force bool) []byte {
	if now < 0 {
		now = Monotonic()
	}
	return t.tick(now, force)
}

func (t *LogText) tick(now float64, force bool) []byte {
	if len(bytes.Trim(t.line, "\r")) == 0 || !t.waiting {
		return nil
	}
	if !force && now-t.since < t.PartialS {
		return nil
	}
	out := t.settle(t.line)
	t.line, t.waiting, t.open = nil, false, true
	return out
}

// Close is the rest at the end of the output: the unfinished line as it is, no unfinished escape sequence.
func (t *LogText) Close() []byte {
	out := t.Tick(-1, true)
	t.held, t.line = nil, nil
	return out
}

// LaneLive is whether lane lane is open on this machine (its start record is in the lane state directory).
func LaneLive(lane string) bool {
	_, err := os.Stat(shared.LaneFile(lane, ".lane", nil))
	return err == nil
}

// OtherLiveLane is the live lane that owns this record when it is not the caller's ("" for none).
func OtherLiveLane(data Record) string {
	lane := data.Value("owner_lane")
	if !jsonvalue.Truthy(lane) || jsonvalue.Eq(lane, shared.LaneVarValue("", nil)) {
		return ""
	}
	if LaneLive(jsonvalue.Str(lane)) {
		return jsonvalue.Str(lane)
	}
	return ""
}

// GroupAlive is whether any process of the group is left.
func GroupAlive(pgid int) bool {
	err := unix.Kill(-pgid, 0)
	return err == nil || errors.Is(err, unix.EPERM)
}

// Ago is how long ago at was, as prune says it.
func Ago(at, now float64) string {
	value := max(0, now-at)
	if value >= 86400 {
		return jsonvalue.FormatF(value/86400, 1) + " d"
	}
	return Seconds(value)
}
