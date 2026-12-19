package forgetask

// The remote post-merge watchdog (#307, owner decision option B): a hidden subcommand of the target's installed
// forge-task, never in the help. finish (machinePostMerge) sends over SSH only this command line with a bounded JSON
// payload, never a program:
//
//	forge-task __post-merge-watchdog --protocol 1 '[sha, paths, command, timeout, grace]'
//
// It is a port of the Python watchdog forge-task shipped before (remotePostMergeLauncher and remotePostMerge in
// texts.go, still the fallback for a target without this subcommand until stages 7+8), with the same behavior:
//
//   - The channel-side launcher (the role above) starts the watchdog in a session of its own (setsid: it survives an
//     SSH drop, which ends the launcher with SIGHUP), its stdin and stderr /dev/null, then waits for its one status
//     line and prints it after a newline (separating any login shell output). It never exits 2 or 127, which finish
//     reads as a forge-task without this subcommand (or none) and answers with the legacy Python payload.
//   - The watchdog (--daemon) validates the payload (a 40- or 64-hex merge commit, paths that are non-empty strings
//     without NUL, a non-blank command without NUL, 0 < timeout and grace <= 3600), takes the first of the paths whose
//     HEAD is the merge commit (`git rev-parse --verify HEAD`, 10 s in all), checks that `ps -A -o pid= -o pgid= -o
//     state=` gives a usable snapshot that sees the watchdog itself (else it launches nothing), opens
//     ~/.cache/forge-task/post-merge-<sha12>.log (mode 0600, truncated, appended to) and runs the command under
//     `zsh -f -c` in that checkout, its output only into the log. The command runs in the process group of an anchor
//     (this binary, --anchor) that is never waited for before the last signal, so the group's ID stays reserved even
//     when the command's leader exits first. At the monotonic deadline (or when the leader exited but descendants
//     live on) the group gets SIGTERM, a grace to drain (ps every 0.1 s), then SIGKILL and the same grace. The log
//     ends with `[forge-task] <status>`; it prints `forge-task-post-merge <status>`, one of exit N, timeout-term,
//     timeout-kill, timeout-unconfirmed, timeout-observation-lost, observation-lost, invalid, no-checkout,
//     checkout-probe, observation-unavailable, log, supervisor-error (a failed footer adds ` log-warning`).
//   - Another protocol than 1 prints `forge-task-post-merge protocol-unsupported` and exits 69; a malformed command line
//     exits 64.

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"regexp"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/tools/forge/internal/pyjson"
)

const (
	watchdogCommand  = "__post-merge-watchdog"
	watchdogProtocol = "1"
	// watchdogPayloadMax bounds the payload finish sends and the watchdog accepts (bytes of its JSON).
	watchdogPayloadMax = 65536
	watchdogStatus     = "forge-task-post-merge "
	exitUsage          = 64 // EX_USAGE: a malformed watchdog command line
	exitUnavailable    = 69 // EX_UNAVAILABLE: a protocol this forge-task does not speak
	exitSoftware       = 70 // EX_SOFTWARE: what the launcher exits instead of 2 or 127
	checkoutProbe      = 10.0
	psTimeout          = 1.0
	drainInterval      = 0.1
)

var psState = regexp.MustCompile(`^[DIKPRSTUWXZtx?][AELNSsVWXl<>+-]*$`)

// errTimedOut is a bounded wait or command that reached its timeout (Python's subprocess.TimeoutExpired).
var errTimedOut = errors.New("timed out")

// watchdogProc is a process the watchdog started: the anchor (never waited for before the last signal) or the
// command's leader.
type watchdogProc interface {
	Pid() int
	Wait(timeout float64) (int, error) // the exit code (-N: signal N); errTimedOut at the timeout
	Poll()                             // reaps it if it exited, without waiting
	Kill() error
	CloseStdin()
}

// logFile is the post-merge log: the command's stdout and stderr, then the status footer.
type logFile interface {
	io.Writer
	Close() error
}

// watchdog holds the seams of a run; newWatchdog gives the real ones.
type watchdog struct {
	now    func() float64 // monotonic seconds
	sleep  func(float64)
	run    func(argv []string, timeout float64) ([]byte, int, error) // git and ps, stdout captured, stderr discarded
	killpg func(pgid int, sig syscall.Signal) error                  // a missing group is not an error
	anchor func() (watchdogProc, error)
	child  func(path, command string, pgid int, out logFile) (watchdogProc, error)
	open   func(path string) (logFile, error)
	home   func() (string, error)
	pid    func() int
	pgrp   func() int
	// supervise runs the command; nil: w.superviseCommand.
	supervise func(path, command string, timeout, grace float64, out logFile) (string, error)
}

func newWatchdog() *watchdog {
	start := time.Now()
	return &watchdog{
		now:    func() float64 { return time.Since(start).Seconds() },
		sleep:  func(delay float64) { time.Sleep(seconds(delay)) },
		run:    runBounded,
		killpg: killGroup,
		anchor: startAnchor,
		child:  startCommand,
		open: func(path string) (logFile, error) {
			// Python's open(path, "wb") with O_APPEND added, created 0600.
			return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|os.O_APPEND, 0o600)
		},
		home: pathHome,
		pid:  os.Getpid,
		pgrp: syscall.Getpgrp,
	}
}

// postMergeWatchdog is `forge-task __post-merge-watchdog ARGS`: the launcher, the watchdog (--daemon) or the anchor.
func postMergeWatchdog(args []string, stdout, stderr io.Writer) (code int) {
	role := "launcher"
	if len(args) > 0 && (args[0] == "--daemon" || args[0] == "--anchor") {
		role, args = args[0][2:], args[1:]
	}
	if role == "anchor" {
		if len(args) != 0 {
			return watchdogUsage(stderr)
		}
		// Holds its process group's ID until the watchdog closes its stdin or kills it; never reaped before that.
		_, _ = os.Stdin.Read(make([]byte, 1))
		return 0
	}
	if len(args) < 2 || args[0] != "--protocol" {
		return watchdogUsage(stderr)
	}
	lead := "\n"
	if role == "daemon" {
		lead = ""
	}
	if args[1] != watchdogProtocol {
		fmt.Fprint(stdout, lead+watchdogStatus+"protocol-unsupported\n")
		return exitUnavailable
	}
	if len(args) != 3 {
		fmt.Fprint(stdout, lead+watchdogStatus+"invalid\n")
		return 0
	}
	if role == "launcher" {
		return launchWatchdog(args[2], stdout, stderr)
	}
	// A launcher gone with the SSH channel leaves a broken pipe: the status is in the log already. Caught (not
	// ignored), so the commands it starts get the default SIGPIPE.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
	status := "supervisor-error"
	func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				status = "supervisor-error"
			}
		}()
		status = newWatchdog().main(args[2])
	}()
	fmt.Fprint(stdout, watchdogStatus+status+"\n")
	return 0
}

func watchdogUsage(stderr io.Writer) int {
	fmt.Fprintf(stderr, "usage: forge-task %s --protocol %s PAYLOAD (finish's remote post-merge watchdog, not for "+
		"direct use)\n", watchdogCommand, watchdogProtocol)
	return exitUsage
}

// launchWatchdog starts the watchdog in a session of its own and prints its status line after a newline, exiting
// with its status (never 2 or 127).
func launchWatchdog(payload string, stdout, stderr io.Writer) (code int) {
	defer func() {
		if recovered := recover(); recovered != nil {
			fmt.Fprintf(stderr, "forge-task %s: %v\n", watchdogCommand, recovered)
			code = exitSoftware
		}
	}()
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintf(stderr, "forge-task %s: %s\n", watchdogCommand, pyOSError(err))
		return 1
	}
	command := exec.Command(self, watchdogCommand, "--daemon", "--protocol", watchdogProtocol, payload)
	command.Args[0] = os.Args[0]
	var out bytes.Buffer
	command.Stdout = &out // stdin and stderr: /dev/null
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	runErr := command.Run()
	if command.ProcessState == nil {
		fmt.Fprintf(stderr, "forge-task %s: %s\n", watchdogCommand, pyOSError(runErr))
		return 1
	}
	_, _ = stdout.Write(append([]byte("\n"), out.Bytes()...))
	return launcherCode(exitCode(command.ProcessState))
}

// launcherCode is the launcher's exit status for the watchdog's (-N: killed by signal N): the Python launcher's
// sys.exit(returncode) (-N exits 256-N), except 2 and 127, which finish reads as no watchdog there (exitSoftware
// instead).
func launcherCode(code int) int {
	code &= 0xff
	if code == 2 || code == 127 {
		return exitSoftware
	}
	return code
}

// pathHome is Python's Path.home(): $HOME when set, else the user's home from the password database.
func pathHome() (string, error) {
	if home, ok := os.LookupEnv("HOME"); ok {
		return home, nil
	}
	current, err := user.Current()
	if err != nil {
		return "", err
	}
	return current.HomeDir, nil
}

func killGroup(pgid int, sig syscall.Signal) error {
	if err := syscall.Kill(-pgid, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

// runBounded runs argv (stdin and stderr /dev/null) and returns its stdout and exit code; errTimedOut when it has
// not exited with its output closed within timeout (it is killed and reaped), another error when it cannot start.
func runBounded(argv []string, timeout float64) ([]byte, int, error) {
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, 0, err
	}
	command := exec.Command(argv[0], argv[1:]...)
	command.Stdout = writer
	if err := command.Start(); err != nil {
		reader.Close()
		writer.Close()
		return nil, 0, err
	}
	writer.Close()
	read := make(chan []byte, 1)
	go func() {
		data, _ := io.ReadAll(reader)
		reader.Close()
		read <- data
	}()
	exited := make(chan struct{})
	go func() { _ = command.Wait(); close(exited) }()
	timer := time.NewTimer(seconds(max(0, timeout)))
	defer timer.Stop()
	var data []byte
	for gotData, gotExit := false, false; !gotData || !gotExit; {
		select {
		case data = <-read:
			gotData = true
		case <-exited:
			gotExit = true
			exited = nil
		case <-timer.C:
			_ = command.Process.Kill()
			if !gotExit {
				<-exited
			}
			return nil, 0, errTimedOut
		}
	}
	return data, exitCode(command.ProcessState), nil
}

// anchorProc is the anchor: started in a new process group, never waited for until Wait (after the last signal).
type anchorProc struct {
	command *exec.Cmd
	stdin   io.WriteCloser
}

func (p *anchorProc) Pid() int    { return p.command.Process.Pid }
func (p *anchorProc) Poll()       {}
func (p *anchorProc) Kill() error { return p.command.Process.Kill() }
func (p *anchorProc) CloseStdin() { _ = p.stdin.Close() }
func (p *anchorProc) Wait(timeout float64) (int, error) {
	exited := make(chan struct{})
	go func() { _ = p.command.Wait(); close(exited) }()
	select {
	case <-exited:
		return exitCode(p.command.ProcessState), nil
	case <-time.After(seconds(timeout)):
		return 0, errTimedOut
	}
}

func startAnchor() (watchdogProc, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	command := exec.Command(self, watchdogCommand, "--anchor")
	command.Args[0] = os.Args[0]
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := command.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := command.Start(); err != nil {
		return nil, err
	}
	return &anchorProc{command, stdin}, nil
}

// commandProc is the command's leader, waited for (and reaped) as soon as it exits.
type commandProc struct {
	command *exec.Cmd
	exited  chan struct{}
}

func (p *commandProc) Pid() int    { return p.command.Process.Pid }
func (p *commandProc) Kill() error { return p.command.Process.Kill() }
func (p *commandProc) CloseStdin() {}
func (p *commandProc) Poll()       {}
func (p *commandProc) Wait(timeout float64) (int, error) {
	timer := time.NewTimer(seconds(max(0, timeout)))
	defer timer.Stop()
	select {
	case <-p.exited:
		return exitCode(p.command.ProcessState), nil
	case <-timer.C:
		return 0, errTimedOut
	}
}

func startCommand(path, command string, pgid int, out logFile) (watchdogProc, error) {
	// [post_merge] is the repository's own command string (.agents/forge.toml), a shell command by design.
	// nosemgrep: subprocess-shell-true-go
	shell := exec.Command("zsh", "-f", "-c", command)
	shell.Dir = path
	if file, ok := out.(*os.File); ok {
		shell.Stdout, shell.Stderr = file, file
	} else if out != nil {
		shell.Stdout, shell.Stderr = out, out
	}
	shell.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: pgid}
	if err := shell.Start(); err != nil {
		return nil, err
	}
	p := &commandProc{shell, make(chan struct{})}
	go func() { _ = shell.Wait(); close(p.exited) }()
	return p, nil
}

// snapshot is the processes ps lists as (pid, pgid, state), or nil when it is unusable: ps failed or timed out, a
// line is not three fields (two numbers and a Linux or BSD state), or it does not see this watchdog itself.
func (w *watchdog) snapshot() [][3]string {
	stdout, code, err := w.run([]string{"ps", "-A", "-o", "pid=", "-o", "pgid=", "-o", "state="}, psTimeout)
	if err != nil || code != 0 {
		return nil
	}
	var rows [][3]string
	for _, line := range bytesSplitLines(stdout) {
		fields := bytes.Fields(line)
		if len(fields) != 3 || !asciiDigits(fields[0]) || !asciiDigits(fields[1]) || !psState.Match(fields[2]) {
			return nil
		}
		rows = append(rows, [3]string{string(fields[0]), string(fields[1]), string(fields[2])})
	}
	own, group := fmt.Sprint(w.pid()), fmt.Sprint(w.pgrp())
	for _, row := range rows {
		if row[0] == own && row[1] == group {
			return rows
		}
	}
	return nil
}

// drained is whether group pgid has no live member but the anchor (zombies aside) by deadline: "yes", "no" (still
// live at the deadline) or "lost" (ps became unusable).
func (w *watchdog) drained(pgid int, deadline float64) string {
	group := fmt.Sprint(pgid)
	for {
		// A bounded snapshot gets a full chance even when the command used the last of the budget.
		rows := w.snapshot()
		if rows == nil {
			return "lost"
		}
		live := false
		for _, row := range rows {
			if row[1] == group && row[0] != group && row[2][0] != 'Z' {
				live = true
				break
			}
		}
		if !live {
			return "yes"
		}
		left := deadline - w.now()
		if left <= 0 {
			return "no"
		}
		w.sleep(min(drainInterval, left))
	}
}

// superviseCommand runs command in path within the anchor's process group, bounded by timeout, then stops what is
// left of the group (SIGTERM, grace, SIGKILL, grace): its status, or an error (supervisor-error).
func (w *watchdog) superviseCommand(path, command string, timeout, grace float64, out logFile) (status string,
	err error) {
	// A live or unreaped anchor reserves its PID, hence the group's ID, even if the shell exits first. Never poll or
	// wait for it before the last signal.
	anchor, err := w.anchor()
	if err != nil {
		return "", err
	}
	defer func() {
		anchor.CloseStdin()
		_ = anchor.Kill()
		if _, waitErr := anchor.Wait(1); waitErr != nil && err == nil {
			status, err = "", waitErr
		}
	}()
	pgid := anchor.Pid()
	deadline := w.now() + timeout
	child, err := w.child(path, command, pgid, out)
	if err != nil {
		return "", err
	}
	defer child.Poll() // reaps it if it exited, without extending a bounded wait
	drained := "no"
	if code, waitErr := child.Wait(max(0, deadline-w.now())); waitErr == nil {
		drained = w.drained(pgid, deadline)
		if drained == "yes" {
			return fmt.Sprintf("exit %d", code), nil
		}
	}
	if err := w.killpg(pgid, syscall.SIGTERM); err != nil {
		return "", err
	}
	termDeadline := w.now() + grace
	term := "lost"
	if drained != "lost" {
		term = w.drained(pgid, termDeadline)
	}
	if term == "yes" {
		return "timeout-term", nil
	}
	if term == "lost" {
		// Without visibility, neither spin nor skip the SIGTERM grace: the pinned group can still be signalled, but
		// its stop cannot be confirmed.
		w.sleep(max(0, termDeadline-w.now()))
	}
	if err := w.killpg(pgid, syscall.SIGKILL); err != nil {
		return "", err
	}
	killed := "lost"
	if term != "lost" {
		killed = w.drained(pgid, w.now()+grace)
	}
	switch {
	case killed == "lost" && drained == "lost":
		return "observation-lost", nil
	case killed == "lost":
		return "timeout-observation-lost", nil
	case killed == "yes":
		return "timeout-kill", nil
	}
	return "timeout-unconfirmed", nil
}

// main is the watchdog's run on payload: its status.
func (w *watchdog) main(payload string) string {
	sha, paths, command, timeout, grace, ok := watchdogInput(payload)
	if !ok {
		return "invalid"
	}
	deadline := w.now() + checkoutProbe
	path, found := "", false
	for _, candidate := range paths {
		left := deadline - w.now()
		if left <= 0 {
			return "checkout-probe"
		}
		head, code, err := w.run([]string{"git", "-C", candidate, "rev-parse", "--verify", "HEAD"}, left)
		if err != nil {
			return "checkout-probe"
		}
		if code == 0 && string(bytes.Trim(head, " \t\n\r\x0b\x0c")) == sha {
			path, found = candidate, true
			break
		}
	}
	if !found {
		return "no-checkout"
	}
	if w.snapshot() == nil {
		return "observation-unavailable"
	}
	home, err := w.home()
	if err != nil {
		return "supervisor-error"
	}
	name := filepath.Join(home, ".cache/forge-task", "post-merge-"+sha[:12]+".log")
	if err := os.MkdirAll(filepath.Dir(name), 0o777); err != nil {
		return "log"
	}
	out, err := w.open(name)
	if err != nil {
		return "log"
	}
	supervise := w.supervise
	if supervise == nil {
		supervise = w.superviseCommand
	}
	status := "supervisor-error"
	if done, err := supervise(path, command, timeout, grace, out); err == nil {
		status = done
	}
	_, writeErr := out.Write([]byte("\n[forge-task] " + status + "\n"))
	closeErr := out.Close()
	if writeErr != nil || closeErr != nil { // the optional footer: the status stands, with a fixed warning
		return status + " log-warning"
	}
	return status
}

// watchdogInput is the payload's [sha, paths, command, timeout, grace] when every one is valid (the Python's checks:
// a JSON array of five, the sha 40 or 64 lowercase hex, the paths non-empty strings without NUL, the command a
// non-blank string without NUL, timeout and grace numbers, not booleans, in (0, 3600]), within watchdogPayloadMax.
func watchdogInput(payload string) (string, []string, string, float64, float64, bool) {
	if len(payload) > watchdogPayloadMax {
		return "", nil, "", 0, 0, false
	}
	data, err := pyjson.Decode([]byte(payload))
	values, isList := data.([]any)
	if err != nil || !isList || len(values) != 5 {
		return "", nil, "", 0, 0, false
	}
	sha, isText := values[0].(string)
	if !isText || !shaPattern.MatchString(sha) {
		return "", nil, "", 0, 0, false
	}
	list, isList := values[1].([]any)
	if !isList {
		return "", nil, "", 0, 0, false
	}
	paths := make([]string, 0, len(list))
	for _, entry := range list {
		path, isText := entry.(string)
		if !isText || path == "" || bytes.IndexByte([]byte(path), 0) >= 0 {
			return "", nil, "", 0, 0, false
		}
		paths = append(paths, path)
	}
	command, isText := values[2].(string)
	if !isText || pyStrip(command) == "" || bytes.IndexByte([]byte(command), 0) >= 0 {
		return "", nil, "", 0, 0, false
	}
	bounded := func(value any) (float64, bool) {
		number, isNumber := value.(pyjson.Number)
		if !isNumber {
			return 0, false
		}
		seconds := number.Float64()
		return seconds, seconds > 0 && seconds <= 3600
	}
	timeout, okTimeout := bounded(values[3])
	grace, okGrace := bounded(values[4])
	return sha, paths, command, timeout, grace, okTimeout && okGrace
}

// bytesSplitLines is bytes.splitlines(): lines split at \n, \r or \r\n, without their ends.
func bytesSplitLines(data []byte) [][]byte {
	var lines [][]byte
	for len(data) > 0 {
		end := bytes.IndexAny(data, "\r\n")
		if end < 0 {
			lines = append(lines, data)
			break
		}
		lines = append(lines, data[:end])
		if data[end] == '\r' && end+1 < len(data) && data[end+1] == '\n' {
			end++
		}
		data = data[end+1:]
	}
	return lines
}

// asciiDigits is bytes.isdigit(): non-empty, ASCII digits only.
func asciiDigits(field []byte) bool {
	for _, char := range field {
		if char < '0' || char > '9' {
			return false
		}
	}
	return len(field) > 0
}
