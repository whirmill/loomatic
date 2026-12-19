// Package shared is what the lane tooling shares, whatever the multiplexer (the Python's mux_shared): the state
// library (atomic and private state files, the state home, a pid's and an flock's liveness), the IO helpers, the SSH
// runner to a saved machine, a remote's host/owner/repo key, the lane variables and records a caller is told by, the
// Rex notices (OSC 9 on the caller's terminal), a wait's asynchronous-list check and detach, the file watcher, the
// exit-69 refusals of a missing capability, each tool's seams and the machine registry's records.
package shared

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"golang.org/x/sys/unix"
)

// Env is an environment to read settings from; nil reads the process's (os.Getenv).
type Env map[string]string

// Get is env.get(key, "").
func (e Env) Get(key string) string {
	if e == nil {
		return os.Getenv(key)
	}
	return e[key]
}

// Lookup is key in env.
func (e Env) Lookup(key string) (string, bool) {
	if e == nil {
		return os.LookupEnv(key)
	}
	value, ok := e[key]
	return value, ok
}

// ProcessEnv is dict(os.environ).
func ProcessEnv() Env {
	env := Env{}
	for _, entry := range os.Environ() {
		key, value, _ := strings.Cut(entry, "=")
		env[key] = value
	}
	return env
}

// Entries is the environment as a process takes it ("K=V"), in key order.
func (e Env) Entries() []string {
	if e == nil {
		return os.Environ()
	}
	out := make([]string, 0, len(e))
	for key, value := range e {
		out = append(out, key+"="+value)
	}
	return out
}

// Home is Path.home(): HOME, else the user database's.
func Home() string {
	if home := os.Getenv("HOME"); home != "" {
		return home
	}
	if home, err := os.UserHomeDir(); err == nil {
		return home
	}
	return "/"
}

// StateHome is ${XDG_STATE_HOME:-$HOME/.local/state}: where every mux tool keeps its state.
func StateHome(env Env) string {
	if value := env.Get("XDG_STATE_HOME"); value != "" {
		return value
	}
	home := env.Get("HOME")
	if home == "" {
		home = Home()
	}
	return filepath.Join(home, ".local/state")
}

// ReplaceFile replaces path with data atomically: a temporary file (".<name>.*.tmp") in the same directory, then a
// rename; mode is the file's (0644 for records, 0600 for private files). A failed write leaves the old content and
// no temporary file.
func ReplaceFile(path string, data []byte, fsync bool, mode os.FileMode) error {
	scratch, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	name := scratch.Name()
	fail := func(err error) error {
		scratch.Close()
		os.Remove(name)
		return err
	}
	if _, err := scratch.Write(data); err != nil {
		return fail(err)
	}
	if fsync {
		if err := Fsync(scratch); err != nil {
			return fail(err)
		}
	}
	if err := scratch.Chmod(mode); err != nil {
		return fail(err)
	}
	if err := scratch.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := Rename(name, path); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

// Fsync and Rename are ReplaceFile's flush and replace (seams: a test makes one fail, as the Python tests patch
// os.fsync and os.replace).
var (
	Fsync  = func(file *os.File) error { return file.Sync() }
	Rename = os.Rename
)

// WriteJSON writes a JSON state record atomically, as json.dumps(data) prints it.
func WriteJSON(path string, data any, fsync bool) error {
	return ReplaceFile(path, []byte(jsonvalue.Dump(data)), fsync, 0o644)
}

// WritePrivate replaces path with data atomically, readable by this user only (0600) from its first byte.
func WritePrivate(path string, data []byte, fsync bool) error {
	return ReplaceFile(path, data, fsync, 0o600)
}

// ReadJSON is a JSON state record, nil when it is missing, unreadable or not a JSON object.
func ReadJSON(path string) *jsonvalue.Object { return jsonvalue.ReadObject(path) }

// PidAlive is whether a process with this pid exists (one of another user's counts; a reused pid counts too).
// Anything but a positive int (a bool, a string, a pid beyond the C int range) is no process.
func PidAlive(pid any) bool {
	number, ok := jsonvalue.Int(pid)
	if !ok || number <= 0 || number > 1<<31-1 {
		return false
	}
	err := syscall.Kill(int(number), 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// LstartFormat is `ps -o lstart=` in the C locale (Python's "%a %b %d %H:%M:%S %Y").
const LstartFormat = "Mon Jan _2 15:04:05 2006"

// psEnv is the environment of a ps call: the C locale and UTC (tz), else only the C locale.
func psEnv(tz bool) []string {
	env := append([]string{}, os.Environ()...)
	env = append(env, "LC_ALL=C")
	if tz {
		env = append(env, "TZ=UTC")
	}
	return env
}

// runBounded runs argv with stdin closed, its stdout and stderr captured, killed past timeout: (stdout, stderr, exit
// status, error: the start's, or a timeout's).
func runBounded(argv []string, env []string, timeout time.Duration) (string, string, int, error) {
	command := Command(argv, env)
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Start(); err != nil {
		return "", "", -1, err
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	select {
	case err := <-done:
		code := 0
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code = exit.ExitCode()
		} else if err != nil {
			return stdout.String(), stderr.String(), -1, err
		}
		return stdout.String(), stderr.String(), code, nil
	case <-time.After(timeout):
		command.Process.Kill()
		<-done
		return stdout.String(), stderr.String(), -1, ErrTimeout
	}
}

// psTimeout bounds a ps call (a variable for the tests).
var psTimeout = 10 * time.Second

// ErrTimeout is a bounded call that outlived its bound.
var ErrTimeout = errors.New("timed out")

// PidIdentity is (alive and not a zombie, its start time as `ps -o lstart=` prints it in the C locale and UTC). A ps
// that cannot run counts as alive with no start time (never call a live runner dead).
func PidIdentity(pid any) (bool, string) {
	if !PidAlive(pid) {
		return false, ""
	}
	number, _ := jsonvalue.Int(pid)
	stdout, _, code, err := runBounded([]string{"ps", "-o", "stat=,lstart=", "-p", strconv.FormatInt(number, 10)},
		psEnv(true), psTimeout)
	if err != nil {
		return true, ""
	}
	line := strings.TrimSpace(stdout)
	if code != 0 || line == "" {
		return false, ""
	}
	fields := strings.Fields(line)
	if strings.HasPrefix(fields[0], "Z") {
		return false, ""
	}
	return true, strings.TrimSpace(line[len(fields[0]):])
}

// PidStarted is the process's start time in UTC (`ps -o lstart=`), "" when it is gone.
func PidStarted(pid any) string {
	alive, started := PidIdentity(pid)
	if !alive {
		return ""
	}
	return started
}

// ParseLstart is a UTC `ps -o lstart=` time as epoch seconds; false when it does not parse.
func ParseLstart(value any) (int64, bool) {
	text, ok := value.(string)
	text = strings.TrimSpace(text)
	if !ok || text == "" {
		return 0, false
	}
	at, err := time.ParseInLocation(LstartFormat, strings.Join(strings.Fields(text), " "), time.UTC)
	if err != nil {
		// strptime's %d takes "5" and "05" alike
		at, err = time.ParseInLocation("Mon Jan 2 15:04:05 2006", strings.Join(strings.Fields(text), " "), time.UTC)
		if err != nil {
			return 0, false
		}
	}
	return at.Unix(), true
}

// LockHeld is whether a live process holds an flock on path (a missing or unopenable file is held by nobody).
func LockHeld(path string) bool {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return false
	}
	defer unix.Close(fd)
	err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
	return errors.Is(err, unix.EWOULDBLOCK)
}

// TailLines is the last count lines of a file (all of them with count 0), read from the end; nil when it cannot be
// read. Lines are split as str.splitlines() splits them, invalid UTF-8 replaced.
func TailLines(path string, count int) []string {
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()
	var data []byte
	if count <= 0 {
		if data, err = io.ReadAll(file); err != nil {
			return nil
		}
		return SplitLines(strings.ToValidUTF8(string(data), "�"))
	}
	position, err := file.Seek(0, io.SeekEnd)
	if err != nil {
		return nil
	}
	for position > 0 && bytes.Count(data, []byte("\n")) <= count {
		step := min(int64(65536), position)
		position -= step
		chunk := make([]byte, step)
		if _, err := file.ReadAt(chunk, position); err != nil && !errors.Is(err, io.EOF) {
			return nil
		}
		data = append(chunk, data...)
	}
	lines := SplitLines(strings.ToValidUTF8(string(data), "�"))
	if len(lines) > count {
		lines = lines[len(lines)-count:]
	}
	return lines
}

// SplitLines is Python's str.splitlines(): \n, \r\n, \r and the other line boundaries end a line; no trailing empty
// line.
func SplitLines(text string) []string {
	var lines []string
	runes := []rune(text)
	var current []rune
	for index := 0; index < len(runes); index++ {
		r := runes[index]
		switch r {
		case '\n', '\v', '\f', '\x1c', '\x1d', '\x1e', '\x85', ' ', ' ':
			lines = append(lines, string(current))
			current = current[:0]
		case '\r':
			lines = append(lines, string(current))
			current = current[:0]
			if index+1 < len(runes) && runes[index+1] == '\n' {
				index++
			}
		default:
			current = append(current, r)
		}
	}
	if len(current) > 0 {
		lines = append(lines, string(current))
	}
	return lines
}

// WriteFully writes all of data to a blocking file.
func WriteFully(file *os.File, data []byte) error {
	_, err := file.Write(data)
	return err
}

// MkdirPrivate is Path.mkdir(parents=True, exist_ok=True, mode=0o700) (the parents with the default mode).
func MkdirPrivate(directory string) error {
	if err := os.MkdirAll(filepath.Dir(directory), 0o777); err != nil {
		return err
	}
	if err := os.Mkdir(directory, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Stat(directory)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("[Errno 17] File exists: %s", Quote(directory))
	}
	return nil
}
