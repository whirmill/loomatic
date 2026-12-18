// Package runner is the installer's error type and its command runner (the Python's runner.py): commands logged and
// run (dry-run aware), presence and version probes bounded by a timeout.
package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/whirmill/loomatic/installer/internal/paths"
)

// Presence and version probes run with this bound (seconds; LOOMATIC_PROBE_TIMEOUT overrides it), so a tool that
// waits on a terminal, stdin or the network cannot hang a doctor or an install. Installers (package managers, mise,
// npm, uv, rustup) are not probes and run unbounded.
const (
	ProbeTimeout     = 60.0
	ProbeTimeoutKnob = "PROBE_TIMEOUT"
	ProbeTimedOut    = 124 // the return code a timed-out probe reports, as timeout(1) does
)

// ProbeTimeoutEnv is the probe timeout's variable.
var ProbeTimeoutEnv = paths.KnobName(ProbeTimeoutKnob)

// BootstrapError is the installer's one error ("bootstrap error: <message>", exit 1).
type BootstrapError struct{ Message string }

func (e *BootstrapError) Error() string { return e.Message }

// Errorf returns a BootstrapError.
func Errorf(format string, args ...any) error { return &BootstrapError{fmt.Sprintf(format, args...)} }

// ProbeTimeoutSeconds is the probes' bound: LOOMATIC_PROBE_TIMEOUT (at least 0.1) or ProbeTimeout.
func ProbeTimeoutSeconds(environ paths.Environ) (float64, error) {
	variable, raw, ok := paths.Knob(ProbeTimeoutKnob, environ)
	if !ok {
		return ProbeTimeout, nil
	}
	value, err := ParseFloat(raw)
	if err != nil {
		return 0, Errorf("%s must be a number of seconds, not %s", variable, reprString(raw))
	}
	if math.IsNaN(value) || value < 0.1 {
		return 0.1, nil
	}
	return value, nil
}

// ParseFloat is Python's float() of a string: surrounding whitespace ignored, underscores between digits allowed.
func ParseFloat(raw string) (float64, error) {
	text := strings.TrimSpace(raw)
	if strings.Contains(text, "__") || strings.HasPrefix(text, "_") || strings.HasSuffix(text, "_") {
		return 0, errors.New("invalid float")
	}
	lower := strings.ToLower(strings.TrimLeft(text, "+-"))
	if strings.HasPrefix(lower, "0x") || strings.HasPrefix(lower, "0b") || strings.HasPrefix(lower, "0o") ||
		strings.Contains(lower, "p") {
		return 0, errors.New("invalid float")
	}
	value, err := strconv.ParseFloat(strings.ReplaceAll(text, "_", ""), 64)
	var numError *strconv.NumError
	if errors.As(err, &numError) && errors.Is(numError.Err, strconv.ErrRange) {
		return value, nil
	}
	return value, err
}

// FormatG is Python's format(value, "g").
func FormatG(value float64) string {
	switch {
	case math.IsInf(value, 1):
		return "inf"
	case math.IsInf(value, -1):
		return "-inf"
	case math.IsNaN(value):
		return "nan"
	}
	text := strconv.FormatFloat(value, 'g', 6, 64)
	if mantissa, exponent, ok := strings.Cut(text, "e"); ok {
		if strings.Contains(mantissa, ".") {
			mantissa = strings.TrimRight(strings.TrimRight(mantissa, "0"), ".")
		}
		sign := exponent[:1]
		digits := strings.TrimLeft(exponent[1:], "0")
		if len(digits) < 2 {
			digits = strings.Repeat("0", 2-len(digits)) + digits
		}
		return mantissa + "e" + sign + digits
	}
	return text
}

func reprString(text string) string {
	quote := "'"
	if strings.Contains(text, "'") && !strings.Contains(text, `"`) {
		quote = `"`
	}
	var out strings.Builder
	out.WriteString(quote)
	for _, r := range text {
		switch {
		case string(r) == quote || r == '\\':
			out.WriteRune('\\')
			out.WriteRune(r)
		case r == '\n':
			out.WriteString(`\n`)
		case r == '\t':
			out.WriteString(`\t`)
		case r == '\r':
			out.WriteString(`\r`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&out, `\x%02x`, r)
		default:
			out.WriteRune(r)
		}
	}
	out.WriteString(quote)
	return out.String()
}

// Quote is the installer's shell quoting of a word (the Python's shlex_quote): ” for an empty word, the word as it
// is when it holds only letters, digits and @%_-+=:,./, else single-quoted.
func Quote(value string) string {
	if value == "" {
		return "''"
	}
	plain := true
	for _, r := range value {
		if !(unicode.IsLetter(r) || unicode.IsNumber(r) || strings.ContainsRune("@%_-+=:,./", r)) {
			plain = false
			break
		}
	}
	if plain {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}

// QuoteAll joins the quoted words with spaces.
func QuoteAll(command []string) string {
	parts := make([]string, len(command))
	for index, part := range command {
		parts[index] = Quote(part)
	}
	return strings.Join(parts, " ")
}

// Result is a finished command: its return code and, when captured, its output.
type Result struct {
	Command    []string
	ReturnCode int
	Stdout     string
	Stderr     string
}

// Options are a run's keyword arguments.
type Options struct {
	Cwd     string
	NoCheck bool  // check=False: a failure is returned, not raised
	Capture bool  // capture_output=True
	DryRun  *bool // overrides the runner's dry run
	Probe   bool  // a presence or version probe: stdin /dev/null, its own session, bounded
	Env     []string
}

// Runner logs and runs commands.
type Runner struct {
	DryRun  bool
	Out     io.Writer // the log and the inherited output of commands (default os.Stdout)
	Err     io.Writer // the inherited error output of commands (default os.Stderr)
	Context context.Context
	Environ paths.Environ // the knobs (nil: the process environment)
	// Fake replaces Run whole (logging included) when set: the suites' stand-in for patching runner.run.
	Fake func(command []string, options Options) (Result, error)
}

func (r *Runner) out() io.Writer {
	if r.Out == nil {
		return os.Stdout
	}
	return r.Out
}

func (r *Runner) err() io.Writer {
	if r.Err == nil {
		return os.Stderr
	}
	return r.Err
}

func (r *Runner) ctx() context.Context {
	if r.Context == nil {
		return context.Background()
	}
	return r.Context
}

// Log prints "[bootstrap] <message>".
func (r *Runner) Log(message string) { fmt.Fprintf(r.out(), "[bootstrap] %s\n", message) }

// Logf is Log with a format.
func (r *Runner) Logf(format string, args ...any) { r.Log(fmt.Sprintf(format, args...)) }

// UnattendedEnv is the environment for command: brew gets HOMEBREW_NO_ASK=1, since Homebrew 7 asks before
// installing by default and the installer has already had its plan confirmed (an older Homebrew ignores it).
func UnattendedEnv(command []string, env []string) []string {
	if len(command) == 0 || filepath.Base(command[0]) != "brew" {
		return env
	}
	if env == nil {
		env = os.Environ()
	}
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if !strings.HasPrefix(entry, "HOMEBREW_NO_ASK=") {
			out = append(out, entry)
		}
	}
	return append(out, "HOMEBREW_NO_ASK=1")
}

// Run logs and runs command (in options.Env when given, else the inherited environment). A probe reads /dev/null,
// runs in its own session and is stopped after the probe timeout; it then fails with ProbeTimedOut and a log line.
// A failure (check) is a BootstrapError naming the return code and the command.
func (r *Runner) Run(command []string, options Options) (Result, error) {
	if r.Fake != nil {
		return r.Fake(command, options)
	}
	dryRun := r.DryRun
	if options.DryRun != nil {
		dryRun = *options.DryRun
	}
	r.Log("$ " + QuoteAll(command))
	if dryRun {
		return Result{Command: command}, nil
	}
	env := UnattendedEnv(command, options.Env)
	var result Result
	var err error
	if options.Probe {
		result, err = r.probe(command, options.Cwd, env)
	} else {
		result, err = r.run(command, options, env)
	}
	if err != nil {
		return result, err
	}
	if !options.NoCheck && result.ReturnCode != 0 {
		return result, Errorf("Command failed (%d): %s", result.ReturnCode, QuoteAll(command))
	}
	return result, nil
}

// Program is the error of a command that could not start (Python's FileNotFoundError or PermissionError).
type Program struct {
	Command []string
	Err     error
}

func (e *Program) Error() string {
	var pathError *os.PathError
	name := ""
	if len(e.Command) > 0 {
		name = e.Command[0]
	}
	if errors.As(e.Err, &pathError) && errors.Is(pathError.Err, syscall.EACCES) {
		return fmt.Sprintf("[Errno 13] Permission denied: %s", reprString(name))
	}
	return fmt.Sprintf("[Errno 2] No such file or directory: %s", reprString(name))
}

func (e *Program) Unwrap() error { return e.Err }

func command(ctx context.Context, argv []string, cwd string, env []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	if !strings.Contains(argv[0], "/") {
		// exec.Command looks the name up in this process's PATH; subprocess looks it up in the child's (env's).
		if path, ok := lookupIn(argv[0], env); ok {
			cmd.Path = path
			cmd.Err = nil
		}
	}
	cmd.Dir = cwd
	cmd.Env = env
	return cmd
}

// lookupIn is shutil.which(name, path=env's PATH): env nil is this process's environment.
func lookupIn(name string, env []string) (string, bool) {
	path := os.Getenv("PATH")
	if env != nil {
		path = ""
		for _, entry := range env {
			if value, ok := strings.CutPrefix(entry, "PATH="); ok {
				path = value
			}
		}
	}
	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			continue
		}
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate, true
		}
	}
	return "", false
}

func (r *Runner) run(argv []string, options Options, env []string) (Result, error) {
	// The run's context: its cancellation (SIGTERM, SIGHUP: app.ApplyInstall) kills the command, as subprocess.run
	// kills its child when the Python's signal handler raises.
	cmd := command(r.ctx(), argv, options.Cwd, env)
	var stdout, stderr bytes.Buffer
	if options.Capture {
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
	} else {
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, r.out(), r.err()
	}
	err := cmd.Run()
	result := Result{Command: argv, Stdout: stdout.String(), Stderr: stderr.String()}
	var exitError *exec.ExitError
	switch {
	case err == nil:
	case r.ctx().Err() != nil:
		return result, r.ctx().Err()
	case errors.As(err, &exitError):
		result.ReturnCode = exitCode(exitError)
	default:
		return result, &Program{argv, err}
	}
	return result, nil
}

// exitCode is subprocess's returncode: the exit status, or -N for a signal N.
func exitCode(err *exec.ExitError) int {
	if status, ok := err.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return -int(status.Signal())
	}
	return err.ExitCode()
}

func (r *Runner) probe(argv []string, cwd string, env []string) (Result, error) {
	timeout, err := ProbeTimeoutSeconds(r.Environ)
	if err != nil {
		return Result{}, err
	}
	cmd := command(context.Background(), argv, cwd, env)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	// Its own session: no controlling terminal to prompt on, and the whole group (a wrapper script and what it
	// started) is killed together.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return Result{Command: argv}, &Program{argv, err}
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var timer <-chan time.Time
	if !math.IsInf(timeout, 1) {
		timer = time.After(time.Duration(timeout * float64(time.Second)))
	}
	kill := func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-done
	}
	select {
	case err := <-done:
		result := Result{Command: argv, Stdout: stdout.String(), Stderr: stderr.String()}
		var exitError *exec.ExitError
		if errors.As(err, &exitError) {
			result.ReturnCode = exitCode(exitError)
		} else if err != nil {
			return result, &Program{argv, err}
		}
		return result, nil
	case <-timer:
		kill()
		r.Log("Probe timed out after " + FormatG(timeout) + "s and counts as not present: " + QuoteAll(argv))
		return Result{Command: argv, ReturnCode: ProbeTimedOut}, nil
	case <-r.ctx().Done():
		kill()
		return Result{Command: argv}, r.ctx().Err()
	}
}
