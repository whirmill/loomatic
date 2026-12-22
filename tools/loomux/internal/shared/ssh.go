package shared

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// SSH multiplexing: a short call shares one master connection per machine, kept SSHControlPersistS after its last
// session; a held stream gets a connection of its own.
const (
	SSHControlPersistS = 60
	SSHSocketMax       = 103
	SSHControlSuffix   = 1 + 40 + 1 + 16
)

// SSHControlTmp is where the socket directory goes when the state home's paths are too long.
var SSHControlTmp = "/tmp"

var socketDirPattern = regexp.MustCompile(`^/[A-Za-z0-9._/+-]+$`)

// SSHControlDir is the private directory of the lane tooling's SSH master sockets, or "" (no multiplexing).
func SSHControlDir() string {
	for _, directory := range []string{filepath.Join(StateHome(nil), "loomux-ssh"),
		filepath.Join(SSHControlTmp, fmt.Sprintf("loomux-ssh-%d", os.Getuid()))} {
		if len(directory)+SSHControlSuffix > SSHSocketMax || !socketDirPattern.MatchString(directory) {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(directory), 0o777); err != nil {
			continue
		}
		if err := os.Mkdir(directory, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			continue
		}
		var info syscall.Stat_t
		if err := syscall.Lstat(directory, &info); err != nil {
			continue
		}
		if info.Mode&syscall.S_IFMT == syscall.S_IFDIR && int(info.Uid) == os.Getuid() && info.Mode&0o077 == 0 {
			return directory
		}
	}
	return ""
}

// SSHControlOptions is the ssh options of the multiplexing policy.
func SSHControlOptions(held bool) []string {
	directory := ""
	if !held {
		directory = SSHControlDir()
	}
	if directory == "" {
		return []string{"-o", "ControlMaster=no", "-o", "ControlPath=none"}
	}
	return []string{"-o", "ControlMaster=auto", "-o", "ControlPath=" + directory + "/%C",
		"-o", "ControlPersist=" + strconv.Itoa(SSHControlPersistS)}
}

// SSHArgv is ssh to a saved machine running command there in a login zsh (login), or as it is.
func SSHArgv(target string, command []string, login, held bool) []string {
	argv := []string{"ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10", "-o", "ServerAliveInterval=15",
		"-o", "ServerAliveCountMax=4"}
	argv = append(argv, SSHControlOptions(held)...)
	remote := Join(command)
	if login {
		remote = "zsh -lc " + Quote(remote)
	}
	return append(argv, target, remote)
}

// ZshMissingFix is the fix for a saved machine without zsh.
const ZshMissingFix = "install zsh there; on umbrelOS after every OS update: sudo apt-get install -y zsh"

// ZshProbe is the probe of a missing zsh, and its longest wait.
var ZshProbe = []string{"sh", "-c", "command -v zsh"}

const ZshProbeS = 30.0

// ZshMissing is whether the login-zsh ssh call argv failed because zsh is not installed there (only exit 127, then
// one probe over the same options and target within timeout).
func ZshMissing(argv []string, code int, timeout float64, env []string) bool {
	if code != 127 {
		return false
	}
	probe := append(append([]string{}, argv[:len(argv)-1]...), Join(ZshProbe))
	stdout, _, status, err := runBounded(probe, env, seconds(timeout))
	if err != nil {
		return false
	}
	return status != 0 && status != 255 && strings.TrimSpace(stdout) == ""
}

// ZshMissingMessage is the error for a saved machine where SSH works but zsh is not installed.
func ZshMissingMessage(label, target string) string {
	return fmt.Sprintf("zsh is not installed on %s (%s), and every remote call runs in its login zsh "+
		"(SSH itself works). Remedy: %s", label, target, ZshMissingFix)
}

// SSHError is an SSH call that could not run or finish, or a saved machine without zsh.
type SSHError struct{ Message string }

func (e *SSHError) Error() string { return e.Message }

// SSHCall is one ssh_run: its options.
type SSHCall struct {
	Label   string
	Login   bool
	Held    bool
	Timeout float64 // seconds; 0: no bound
	Env     []string
	Stdin   io.Reader // nil: inherited
	Capture bool      // capture stdout and stderr (else inherited)
	Input   []byte
	Stdout  io.Writer // with Capture: stdout streamed there instead of captured (SSHResult.Stdout stays "")
}

// SSHResult is a finished ssh call.
type SSHResult struct {
	Code   int
	Stdout string
	Stderr string
}

func seconds(value float64) time.Duration { return time.Duration(value * float64(time.Second)) }

// SSHRun runs command on a saved machine and returns the finished call, whatever its exit (255 is SSH's own failure).
// SSHError naming the machine when ssh cannot start, when the call outlives its timeout, or when a login-zsh call
// failed because zsh is missing there.
func SSHRun(target string, command []string, call SSHCall) (SSHResult, error) {
	name := call.Label
	if name == "" {
		name = target
	}
	argv := SSHArgv(target, command, call.Login, call.Held)
	process := Command(argv, call.Env)
	var stdout, stderr bytes.Buffer
	if call.Capture {
		process.Stdout, process.Stderr = &stdout, &stderr
		if call.Stdout != nil {
			process.Stdout = call.Stdout
		}
	} else {
		process.Stdout, process.Stderr = os.Stdout, os.Stderr
	}
	switch {
	case call.Input != nil:
		process.Stdin = bytes.NewReader(call.Input)
	case call.Stdin != nil:
		process.Stdin = call.Stdin
	default:
		process.Stdin = os.Stdin
	}
	if err := process.Start(); err != nil {
		return SSHResult{}, &SSHError{fmt.Sprintf("ssh to %s failed: %s", name, OSErrorText(err))}
	}
	done := make(chan error, 1)
	go func() { done <- process.Wait() }()
	var timer <-chan time.Time
	if call.Timeout > 0 {
		timer = time.After(seconds(call.Timeout))
	}
	select {
	case <-done:
	case <-timer:
		process.Process.Kill()
		<-done
		return SSHResult{}, &SSHError{fmt.Sprintf("ssh to %s did not finish within %s s", name,
			formatG(call.Timeout))}
	}
	result := SSHResult{process.ProcessState.ExitCode(), stdout.String(), stderr.String()}
	if status, ok := process.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		result.Code = -int(status.Signal())
	}
	probe := ZshProbeS
	if call.Timeout > 0 {
		probe = min(call.Timeout, ZshProbeS)
	}
	if call.Login && ZshMissing(argv, result.Code, probe, call.Env) {
		return result, &SSHError{ZshMissingMessage(name, target)}
	}
	return result, nil
}

func formatG(value float64) string { return strconv.FormatFloat(value, 'g', 6, 64) }

// OSErrorText is str() of the OSError a failed start raises in Python: "[Errno N] <strerror>: '<path>'".
func OSErrorText(err error) string {
	var pathErr *os.PathError
	var execErr *exec.Error
	switch {
	case errors.As(err, &execErr):
		if errors.Is(execErr.Err, exec.ErrNotFound) {
			return fmt.Sprintf("[Errno 2] No such file or directory: %s", Quote1(execErr.Name))
		}
		return fmt.Sprintf("%v: %s", execErr.Err, Quote1(execErr.Name))
	case errors.As(err, &pathErr):
		var errno syscall.Errno
		if errors.As(pathErr.Err, &errno) {
			return fmt.Sprintf("[Errno %d] %s: %s", int(errno), Strerror(errno), Quote1(pathErr.Path))
		}
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return fmt.Sprintf("[Errno %d] %s", int(errno), Strerror(errno))
	}
	return err.Error()
}

// Quote1 is a path as Python's repr shows it in an OSError ('path').
func Quote1(text string) string {
	if strings.Contains(text, "'") && !strings.Contains(text, `"`) {
		return `"` + text + `"`
	}
	return "'" + strings.ReplaceAll(text, "'", `\'`) + "'"
}

// Strerror is the C library's message of an errno, as Python's OSError.strerror says it.
func Strerror(errno syscall.Errno) string {
	text := errno.Error()
	if text == "" {
		return "Unknown error"
	}
	return strings.ToUpper(text[:1]) + text[1:]
}
