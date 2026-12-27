package shared

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// Notices on the caller's terminal (Rex: no notification call): LOOMUX_NOTICE_TTY names the terminal ("none": no
// notice), LOOMUX_NOTICE_TTY_ANCHOR "<pid> <start time>" the process a remembered one is bound to.
const (
	NoticeTTY    = "LOOMUX_NOTICE_TTY"
	NoticeAnchor = "LOOMUX_NOTICE_TTY_ANCHOR"
	NoticeMax    = 400
	NoticeWriteS = 1.0
	RexProcessS  = 3.0
	RexAppBin    = "Library/Application Support/com.superlogical.rex/RexServer/Versions/Current/Rex Server.app" +
		"/Contents/MacOS/rex"
	AncestryMax = 32
)

var (
	noticeControl = regexp.MustCompile("[\x00-\x1f\u007f-\u009f]")
	noTerminal    = map[string]bool{"": true, "?": true, "??": true, "-": true}
	nestedEnv     = []string{"TMUX", "STY", "ZELLIJ", "HERDR_PANE_ID"}
	sshEnv        = []string{"SSH_TTY", "SSH_CONNECTION"}
)

// OSC9 is an OSC 9 terminal notification: one line, control characters removed, at most NoticeMax bytes of text.
func OSC9(text string) string {
	line := noticeControl.ReplaceAllString(strings.Join(strings.Fields(text), " "), " ")
	if len(line) > NoticeMax {
		cut := line[:NoticeMax-3]
		for !utf8.ValidString(cut) {
			cut = cut[:len(cut)-1]
		}
		line = cut + "..."
	}
	return "\x1b]9;" + line + "\x07"
}

// RexTerminalCaller is whether the caller sits on a Rex terminal, not in a multiplexer or another terminal program
// nested in it.
func RexTerminalCaller() bool {
	if os.Getenv("REX_BLOCK") == "" || os.Getenv("HERDR_ENV") == "1" {
		return false
	}
	for _, key := range nestedEnv {
		if os.Getenv(key) != "" {
			return false
		}
	}
	program, ok := os.LookupEnv("TERM_PROGRAM")
	return !ok || program == "" || program == "rex"
}

// LookPath is shutil.which(name) on the process's PATH ("" for none).
func LookPath(name string) string {
	found, err := exec.LookPath(name)
	if err != nil {
		return ""
	}
	if !filepath.IsAbs(found) {
		if absolute, err := filepath.Abs(found); err == nil {
			found = absolute
		}
	}
	return found
}

// LookPathIn is shutil.which(name, path=path).
func LookPathIn(name, path string) string {
	if strings.Contains(name, "/") {
		if executable(name) {
			return name
		}
		return ""
	}
	for _, directory := range filepath.SplitList(path) {
		if directory == "" {
			directory = "."
		}
		candidate := filepath.Join(directory, name)
		if executable(candidate) {
			return candidate
		}
	}
	return ""
}

func executable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && unix.Access(path, unix.X_OK) == nil
}

// Executable is os.access(path, X_OK) on a regular file.
func Executable(path string) bool { return executable(path) }

// RexBlockProgram is the pid of the program Rex started in block; 0 when Rex cannot say.
func RexBlockProgram(block string) int {
	found := LookPath("rex")
	bundled := filepath.Join(Home(), RexAppBin)
	if found == "" && executable(bundled) {
		found = bundled
	}
	if found == "" {
		return 0
	}
	stdout, _, code, err := runBounded([]string{found, "--autostart=false", "block", "call", "-b", block, "process"},
		os.Environ(), seconds(RexProcessS))
	if err != nil || code != 0 {
		return 0
	}
	var answer struct {
		Child json.RawMessage `json:"child"`
	}
	if json.Unmarshal([]byte(stdout), &answer) != nil {
		return 0
	}
	var child struct {
		PID json.RawMessage `json:"pid"`
	}
	if json.Unmarshal(answer.Child, &child) != nil {
		return 0
	}
	pid, err := strconv.Atoi(string(child.PID))
	if err != nil || pid <= 1 {
		return 0
	}
	return pid
}

// Process is one row of the process table: its parent, terminal and start time.
type Process struct {
	Parent  int
	TTY     string
	Started string
}

// ProcessTable is pid -> (parent, terminal name as ps prints it, start time), from one ps call; empty when ps fails.
func ProcessTable() map[int]Process {
	stdout, _, _, err := runBounded([]string{"ps", "-A", "-o", "pid=,ppid=,tty=,lstart="}, psEnv(false),
		5*time.Second)
	table := map[int]Process{}
	if err != nil {
		return table
	}
	for _, line := range strings.Split(stdout, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		pid, err1 := strconv.Atoi(fields[0])
		parent, err2 := strconv.Atoi(fields[1])
		if err1 != nil || err2 != nil || !isDigits(fields[0]) || !isDigits(fields[1]) {
			continue
		}
		started := ""
		if len(fields) > 3 {
			started = strings.Join(fields[3:], " ")
		}
		table[pid] = Process{parent, fields[2], started}
	}
	return table
}

func isDigits(text string) bool {
	for _, r := range text {
		if r < '0' || r > '9' {
			return false
		}
	}
	return text != ""
}

// Ancestry is pid, its parent, ... as far as the table knows them (at most AncestryMax, a loop ends it).
func Ancestry(pid int, table map[int]Process) []int {
	var chain []int
	for {
		row, ok := table[pid]
		if !ok || contains(chain, pid) || len(chain) >= AncestryMax {
			return chain
		}
		chain = append(chain, pid)
		if row.Parent == 0 || row.Parent == pid {
			return chain
		}
		pid = row.Parent
	}
}

func contains(list []int, value int) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

func device(tty string) string {
	if strings.HasPrefix(tty, "/") {
		return tty
	}
	return "/dev/" + tty
}

// TerminalAnchor is the Rex block's terminal for process pid and its anchor; ok false for none. With root (the
// block's program): its terminal when it is pid or an ancestor. Without (root 0): the outermost process of the
// contiguous run of terminals up the chain.
func TerminalAnchor(pid int, table map[int]Process, root int) (string, int, bool) {
	chain := Ancestry(pid, table)
	if root != 0 {
		if contains(chain, root) && !noTerminal[table[root].TTY] {
			return device(table[root].TTY), root, true
		}
		return "", 0, false
	}
	outer := 0
	for _, step := range chain {
		if !noTerminal[table[step].TTY] {
			outer = step
		} else if outer != 0 {
			break
		}
	}
	if outer == 0 {
		return "", 0, false
	}
	return device(table[outer].TTY), outer, true
}

// BlockTerminal is the caller's Rex block terminal and its anchor.
func BlockTerminal(table map[int]Process) (string, int, bool) {
	if len(table) == 0 {
		return "", 0, false
	}
	root := RexBlockProgram(os.Getenv("REX_BLOCK"))
	if root == 0 {
		for _, key := range sshEnv {
			if os.Getenv(key) != "" {
				return "", 0, false
			}
		}
	}
	return TerminalAnchor(os.Getpid(), table, root)
}

// NoticeTerminal is where a notice goes: LOOMUX_NOTICE_TTY, else on a Rex terminal the block's terminal; "" for none.
func NoticeTerminal() string {
	if chosen := os.Getenv(NoticeTTY); chosen != "" {
		if chosen == "none" {
			return ""
		}
		return chosen
	}
	if !RexTerminalCaller() {
		return ""
	}
	path, _, _ := BlockTerminal(ProcessTable())
	return path
}

// RememberTerminal keeps the caller's terminal, and its anchor, for the notices a detached wait sends.
func RememberTerminal() {
	if os.Getenv(NoticeTTY) != "" {
		return
	}
	os.Unsetenv(NoticeAnchor)
	table := map[int]Process{}
	if RexTerminalCaller() {
		table = ProcessTable()
	}
	path, anchor, ok := BlockTerminal(table)
	if !ok || table[anchor].Started == "" {
		os.Setenv(NoticeTTY, "none")
		return
	}
	os.Setenv(NoticeTTY, path)
	os.Setenv(NoticeAnchor, fmt.Sprintf("%d %s", anchor, table[anchor].Started))
}

// AsyncList is whether this runs as `... &` inside a compound command of a non-interactive shell: SIGINT and SIGQUIT
// both ignored when it started. LANE_ASYNC_OK=1 skips it.
func AsyncList() bool {
	if LaneEnv("ASYNC_OK", "", nil) == "1" {
		return false
	}
	// The Python checks SIGQUIT too; Go's runtime installs its own SIGQUIT handler at start, so an inherited ignore
	// of SIGQUIT cannot be seen here. A shell's asynchronous list ignores both: SIGINT alone tells it.
	return signal.Ignored(syscall.SIGINT)
}

// DetachedEnv marks the detached copy of a wait (Detach's re-exec).
const DetachedEnv = "LOOMATIC_MUX_DETACHED"

// Detach detaches a wait: true in the detached copy (its own session, stdio on /dev/null), false in the original once
// the copy started. Go cannot fork: the copy is this program run again with the same arguments and environment (plus
// DetachedEnv, removed again in the copy), so a caller detaches before any side effect it must not repeat.
// remember: keep the caller's terminal first (RememberTerminal), for the copy's notices.
func Detach(remember bool) (bool, error) {
	if os.Getenv(DetachedEnv) == "1" {
		os.Unsetenv(DetachedEnv)
		return true, nil
	}
	if remember {
		RememberTerminal()
	}
	process, err := StartDetached(os.Args[1:], append(os.Environ(), DetachedEnv+"=1"), "")
	if err != nil {
		return false, err
	}
	process.Release()
	return false, nil
}

// StartDetached runs this program with args in a session of its own, stdio on /dev/null, in directory dir ("": this
// one's).
func StartDetached(args, env []string, dir string) (*os.Process, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	defer null.Close()
	command := exec.Command(self)
	command.Args = append([]string{os.Args[0]}, args...)
	command.Env, command.Dir = env, dir
	command.Stdin, command.Stdout, command.Stderr = null, null, null
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := command.Start(); err != nil {
		return nil, err
	}
	return command.Process, nil
}

// AnchorHolds is whether the anchor ("<pid> <start time>") still runs, the same process, on terminal path.
func AnchorHolds(anchor, path string) bool {
	pid, started, _ := strings.Cut(anchor, " ")
	if !isDigits(pid) || started == "" {
		return false
	}
	stdout, _, _, err := runBounded([]string{"ps", "-o", "tty=,lstart=", "-p", pid}, psEnv(false), 5*time.Second)
	if err != nil {
		return false
	}
	fields := strings.Fields(stdout)
	if len(fields) < 2 {
		return false
	}
	return !noTerminal[fields[0]] && device(fields[0]) == path &&
		strings.Join(fields[1:], " ") == strings.Join(strings.Fields(started), " ")
}

// WriteAll writes all of data to a non-blocking fd, waiting at most NoticeWriteS for room; false when it could not.
func WriteAll(fd int, data []byte) bool {
	written := 0
	deadline := time.Now().Add(seconds(NoticeWriteS))
	for written < len(data) {
		took, err := unix.Write(fd, data[written:])
		if err != nil && !errors.Is(err, unix.EAGAIN) && !errors.Is(err, unix.EINTR) {
			return false
		}
		if err == nil && took == 0 {
			return false
		}
		if took > 0 {
			written += took
		}
		left := time.Until(deadline)
		if written < len(data) {
			if left <= 0 {
				return false
			}
			if fd < unix.FD_SETSIZE {
				var set unix.FdSet
				set.Set(fd)
				timeout := unix.NsecToTimeval(left.Nanoseconds())
				unix.Select(fd+1, nil, &set, nil, &timeout)
			} else {
				time.Sleep(min(left, 10*time.Millisecond))
			}
		}
	}
	return true
}

// OpenTerminal opens path (a /dev character device this user owns, a terminal) for a non-blocking write: the fd, or
// -1.
func OpenTerminal(path string) int {
	if !strings.HasPrefix(path, "/dev/") {
		return -1
	}
	var seen unix.Stat_t
	if unix.Lstat(path, &seen) != nil || seen.Mode&unix.S_IFMT != unix.S_IFCHR {
		return -1
	}
	fd, err := unix.Open(path, unix.O_WRONLY|unix.O_NOCTTY|unix.O_NONBLOCK, 0)
	if err != nil {
		return -1
	}
	var opened unix.Stat_t
	if unix.Fstat(fd, &opened) != nil || !term.IsTerminal(fd) || int(opened.Uid) != os.Getuid() ||
		opened.Rdev != seen.Rdev {
		unix.Close(fd)
		return -1
	}
	return fd
}

// TerminalNotice shows text as an OSC 9 notification on NoticeTerminal(): a remembered terminal only while its
// anchor still runs on it. True when it was written.
func TerminalNotice(text string) bool {
	path := NoticeTerminal()
	if path == "" || !strings.HasPrefix(path, "/dev/") {
		return false
	}
	anchor := ""
	if os.Getenv(NoticeTTY) != "" {
		anchor = os.Getenv(NoticeAnchor)
	}
	fd := OpenTerminal(path)
	if fd < 0 {
		return false
	}
	defer unix.Close(fd)
	if anchor != "" && !AnchorHolds(anchor, path) {
		return false
	}
	return WriteAll(fd, []byte(OSC9(text)))
}
