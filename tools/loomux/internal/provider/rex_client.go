package provider

// The one Rex CLI client of the mux tools (the Python's mux_rex.client): which rex to run, its arguments, its
// environment, its errors. Every call runs `rex --autostart=false ...` (a mux tool never starts a Rex server); a
// call that names its block explicitly runs without REX_BLOCK and REX_SESSION, so a block in another session still
// resolves; a call about the caller itself (whoami) keeps them.

import (
	"bytes"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// Rex's exit statuses and the client's defaults.
const (
	RexNotFound       = 3 // a target that does not exist
	RexUnreachable    = 4 // a server it could not reach
	NoAutostart       = "--autostart=false"
	DefaultTimeoutS   = 30.0
	RexShimWithoutApp = 127
)

var scopeEnv = []string{"REX_BLOCK", "REX_SESSION"}

// AppBin is the CLI inside Rex.app under this home (HOME from env).
func AppBin(env shared.Env) string {
	home := env.Get("HOME")
	if home == "" {
		home = shared.Home()
	}
	return filepath.Join(home, shared.RexAppBin)
}

// FindRex is the first of the names variables that is set, else rex on PATH, else the one inside Rex.app (unless
// !app; executable: only when it is executable); "" for none. env nil: the process's.
func FindRex(names []string, env shared.Env, app, executable bool) string {
	for _, name := range names {
		if value := env.Get(name); value != "" {
			return value
		}
	}
	var found string
	if env == nil {
		found = shared.LookPath("rex")
	} else {
		path, ok := env.Lookup("PATH")
		if !ok {
			path = shared.DefaultPath
		}
		found = shared.LookPathIn("rex", path)
	}
	if found != "" {
		return found
	}
	bundled := AppBin(env)
	if info, err := os.Stat(bundled); app && err == nil && info.Mode().IsRegular() &&
		(!executable || shared.Executable(bundled)) {
		return bundled
	}
	return ""
}

// RexCommand is the argv of one rex call: never starts a server; route before the command.
func RexCommand(binary string, args []string, route []string) []string {
	return append(append([]string{binary, NoAutostart}, route...), args...)
}

// SSHTarget is user@host for ssh://user@host (the URI itself when it has a port); "" otherwise.
func SSHTarget(endpoint string) string {
	if !strings.HasPrefix(strings.ToLower(endpoint), "ssh://") {
		return ""
	}
	for _, r := range endpoint {
		if r < 32 || r == 127 || isSpace(r) {
			return ""
		}
	}
	parts, err := url.Parse(endpoint)
	if err != nil || parts.Host == "" {
		return ""
	}
	port := parts.Port()
	if port != "" {
		if !isDigitsText(port) {
			return ""
		}
	} else if strings.HasSuffix(parts.Host, ":") {
		return ""
	}
	netloc := parts.Host
	if parts.User != nil {
		netloc = parts.User.String() + "@" + parts.Host
	}
	if parts.Hostname() == "" || strings.HasPrefix(netloc, "-") {
		return ""
	}
	if port != "" {
		return "ssh://" + netloc
	}
	return netloc
}

func isSpace(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\v', '\f', '\r', 0x1c, 0x1d, 0x1e, 0x1f, 0x85, 0xa0, 0x1680, 0x2028, 0x2029, 0x202f,
		0x205f, 0x3000:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}

func isDigitsText(text string) bool {
	for _, r := range text {
		if r < '0' || r > '9' {
			return false
		}
	}
	return text != ""
}

// FindHost is the host of `rex hosts --json`'s hosts labeled label (labels ignore case) and its first usable
// ssh:// endpoint's target ("" without one); nil when none.
func FindHost(rows any, label string) (*jsonvalue.Object, string) {
	items, _ := jsonvalue.List(rows)
	for _, item := range items {
		row, ok := item.(*jsonvalue.Object)
		if !ok {
			continue
		}
		host := row
		if nested := row.Object("host"); nested != nil {
			host = nested
		}
		if strings.ToLower(host.Str("label")) != strings.ToLower(label) {
			continue
		}
		endpoints, _ := jsonvalue.List(host.Value("endpoints"))
		for _, endpoint := range endpoints {
			if text, ok := endpoint.(string); ok {
				if target := SSHTarget(text); target != "" {
					return host, target
				}
			}
		}
		return host, ""
	}
	return nil, ""
}

// HasExplicitBlock is whether args names an explicit block target rather than relying on REX_BLOCK/REX_SESSION.
func HasExplicitBlock(args []string) bool {
	if len(args) >= 2 && args[0] == "block" && (args[1] == "inspect" || args[1] == "close" || args[1] == "rename") {
		for index := 2; index < len(args); index++ {
			token := args[index]
			if token == "-s" || token == "--session" || token == "-w" || token == "--window" {
				index++
				continue
			}
			if !strings.HasPrefix(token, "-") {
				return true
			}
		}
		return false
	}
	if (len(args) >= 2 && args[0] == "block" && args[1] == "call") || (len(args) >= 1 &&
		(args[0] == "capture" || args[0] == "send-key")) {
		for _, token := range args {
			if token == "-b" || token == "--block" || strings.HasPrefix(token, "-b=") ||
				strings.HasPrefix(token, "--block=") {
				return true
			}
		}
		return false
	}
	return len(args) >= 3 && args[0] == "api" && args[1] == "call" && args[2] == "block.event"
}

// Unscoped is the process environment without REX_BLOCK and REX_SESSION.
func Unscoped() []string {
	var out []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if key != scopeEnv[0] && key != scopeEnv[1] {
			out = append(out, entry)
		}
	}
	return out
}

// ScopeEnv is the environment of a rex call: unscoped on an explicit block target unless keepScope; nil (inherit)
// otherwise.
func ScopeEnv(args []string, keepScope bool) []string {
	if keepScope || !HasExplicitBlock(args) {
		return nil
	}
	return Unscoped()
}

// CallName is the first two words of a call, as its error messages name it.
func CallName(args []string) string { return strings.Join(args[:min(2, len(args))], " ") }

// FirstLine is the first line of stderr, else "exit N".
func FirstLine(stderr string, code int) string {
	lines := shared.SplitLines(strings.TrimSpace(stderr))
	if len(lines) == 0 {
		return fmt.Sprintf("exit %d", code)
	}
	return lines[0]
}

// Finished is a finished call: its exit status (negative: the signal that ended it), stdout and stderr.
type Finished struct {
	Code   int
	Stdout string
	Stderr string
}

// ErrCallTimeout is a bounded call that outlived its bound (killed and reaped): subprocess.TimeoutExpired.
type ErrCallTimeout struct {
	Argv    []string
	Seconds float64
}

func (e *ErrCallTimeout) Error() string {
	return fmt.Sprintf("Command '%s' timed out after %s seconds", jsonvalue.Repr(e.Argv),
		jsonvalue.FloatRepr(e.Seconds))
}

// Running holds the calls a stop signal must end with their caller (the lane's ctx.CURRENT); nil for none.
type Running interface {
	Add(*exec.Cmd)
	Remove(*exec.Cmd)
}

// BoundedCall runs argv (stdin closed, env nil: inherited) bounded by timeout seconds: the finished call whatever its
// exit; *ErrCallTimeout past the bound (killed and reaped); the start's error when it cannot start.
func BoundedCall(argv, env []string, timeout float64, running Running) (Finished, error) {
	command := shared.Command(argv, env)
	// Its own pipes, not exec's copiers: Wait then reaps the process alone, and past the bound the reads end when
	// the pipes close (client.bounded_call's kill()+wait(), not communicate(): a child of it may still hold them).
	outRead, outWrite, err := os.Pipe()
	if err != nil {
		return Finished{}, err
	}
	errRead, errWrite, err := os.Pipe()
	if err != nil {
		outRead.Close()
		outWrite.Close()
		return Finished{}, err
	}
	defer outRead.Close()
	defer errRead.Close()
	command.Stdout, command.Stderr = outWrite, errWrite
	err = command.Start()
	outWrite.Close()
	errWrite.Close()
	if err != nil {
		return Finished{}, err
	}
	if running != nil {
		running.Add(command)
		defer running.Remove(command)
	}
	var stdout, stderr bytes.Buffer
	read := make(chan struct{}, 2)
	go func() { stdout.ReadFrom(outRead); read <- struct{}{} }()
	go func() { stderr.ReadFrom(errRead); read <- struct{}{} }()
	exited := make(chan struct{})
	go func() { command.Wait(); close(exited) }()
	var timer <-chan time.Time
	if timeout > 0 {
		timer = time.After(time.Duration(timeout * float64(time.Second)))
	}
	reads := 2
	for exited != nil || reads > 0 { // its exit and the end of both pipes, within the bound
		select {
		case <-exited:
			exited = nil
		case <-read:
			reads--
		case <-timer:
			command.Process.Kill()
			if exited != nil {
				<-exited // reaped: it cannot hold the pipes, only a child of it can
			}
			outRead.Close() // ends the reads a child of it would keep open
			errRead.Close()
			for ; reads > 0; reads-- {
				<-read
			}
			return Finished{}, &ErrCallTimeout{argv, timeout}
		}
	}
	return Finished{ExitCode(command.ProcessState), stdout.String(), stderr.String()}, nil
}

// ExitCode is a finished process's status as Python's returncode: negative for the signal that ended it.
func ExitCode(state *os.ProcessState) int {
	if status, ok := waitStatus(state); ok && status.Signaled() {
		return -int(status.Signal())
	}
	return state.ExitCode()
}

// ParseObject is a rex call's JSON output as an object (an empty one for empty output or a non-object); fail for
// output that is not JSON.
func ParseObject(text string, fail func() error) (*jsonvalue.Object, error) {
	if text == "" {
		text = "{}"
	}
	value, err := jsonvalue.DecodeString(text)
	if err != nil {
		return nil, fail()
	}
	if object, ok := value.(*jsonvalue.Object); ok {
		return object, nil
	}
	return jsonvalue.NewObject(), nil
}

// RexClient is a tool's rex CLI: the variables that name it (the first set wins) and the hint when none is found.
type RexClient struct {
	Names   []string
	Missing string
}

// Binary is the rex to run, or the client's error.
func (c *RexClient) Binary() (string, error) {
	found := FindRex(c.Names, nil, true, false)
	if found == "" {
		return "", Fail("%s", c.Missing)
	}
	return found, nil
}

// RexError is a failed rex call as the client reports it: its message and rex's status (-1 when it did not run).
func RexError(message string, status int) *Error {
	if status < 0 {
		return &Error{Message: message, Status: -1}
	}
	return &Error{Message: message, Code: fmt.Sprint(status), HasCode: true, Status: status}
}

// Run runs a rex command (stdin closed) and returns its stdout; a failure is the client's error with rex's status.
func (c *RexClient) Run(args []string, timeout float64, keepScope bool, route []string) (string, error) {
	binary, err := c.Binary()
	if err != nil {
		return "", err
	}
	done, err := BoundedCall(RexCommand(binary, args, route), ScopeEnv(args, keepScope), timeout, nil)
	if err != nil {
		var timedOut *ErrCallTimeout
		if errors.As(err, &timedOut) {
			return "", RexError(fmt.Sprintf("rex %s: %v", CallName(args), err), -1)
		}
		return "", RexError(fmt.Sprintf("rex %s: %s", CallName(args), shared.OSErrorText(err)), -1)
	}
	if done.Code != 0 {
		return "", RexError(fmt.Sprintf("rex %s failed: %s", CallName(args), FirstLine(done.Stderr, done.Code)),
			done.Code)
	}
	return done.Stdout, nil
}
