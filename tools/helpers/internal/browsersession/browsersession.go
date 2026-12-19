// Package browsersession runs one explicitly named Playwright CLI session with finite idle expiry, the port of
// the browser-debug skill's former scripts/browser_session.py: only the owned-session commands, never a session, expiry,
// profile or attachment override, an isolated configuration and the pinned playwright-cli.
package browsersession

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/internal/cli"
	"github.com/whirmill/loomatic/tools/helpers/internal/py"
)

// Description is the command's help description.
const Description = "Run one explicitly named Playwright CLI session with finite idle expiry."

// Pin is the playwright-cli version this isolated-config adapter is verified with (installer/mise.toml pins it).
const Pin = "0.1.25"

// DefaultIdleTimeoutMS is the session's idle expiry unless --idle-timeout-ms says otherwise.
const DefaultIdleTimeoutMS = 600000

// OwnedBrowserConfig is the session's configuration (owned-browser.json beside this file; the runtime probe,
// `installer/sync check check_browser_runtime.py`, tools/installer/internal/checks/browser.go, checks the same file).
//
//go:embed owned-browser.json
var OwnedBrowserConfig []byte

// ConfigPath is where the configuration is written for playwright-cli's --config, under home: the Python's lay beside
// the script, which an installed binary has not.
func ConfigPath(home string) string {
	return filepath.Join(home, ".local/state/loomatic/browser-session/owned-browser.json")
}

var sessionName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{2,95}$`)

var allowed = map[string]bool{}

func init() {
	for _, name := range strings.Fields(`open close goto type click dblclick fill drag hover select upload check uncheck
		snapshot find eval dialog-accept dialog-dismiss resize go-back go-forward reload
		set-reduced-motion clear-reduced-motion
		press keydown keyup mousemove mousedown mouseup mousewheel screenshot pdf
		tab-list tab-new tab-close tab-select state-load state-save console run-code
		requests request request-headers request-body response-headers response-body route route-list unroute
		tracing-start tracing-stop recording-start recording-stop video-start video-stop
		cookie-list cookie-get cookie-set cookie-delete cookie-clear
		localstorage-list localstorage-get localstorage-set localstorage-delete localstorage-clear
		sessionstorage-list sessionstorage-get sessionstorage-set sessionstorage-delete sessionstorage-clear`) {
		allowed[name] = true
	}
}

var forbiddenPrefixes = []string{"-s=", "--session=", "--idle-timeout", "--profile", "--persistent", "--cdp",
	"--endpoint", "--extension", "--config"}

// Command is the playwright-cli command line of one owned-session command, or the policy's refusal.
func Command(session string, args []string, idleTimeoutMS int, configPath string) ([]string, error) {
	if !sessionName.MatchString(session) {
		return nil, errors.New("Use a unique task-owned session name (3-96 safe characters)")
	}
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return nil, errors.New("A session command is required")
	}
	if !allowed[args[0]] {
		return nil, errors.New("Only supported owned-session commands are allowed; no global/dashboard/install/attachment commands")
	}
	for _, arg := range args {
		if arg == "-s" || arg == "--session" || slices.ContainsFunc(forbiddenPrefixes, func(prefix string) bool {
			return strings.HasPrefix(arg, prefix)
		}) {
			return nil, errors.New("Session, expiry, profile and attachment overrides are forbidden")
		}
	}
	if idleTimeoutMS < 1000 || idleTimeoutMS > 3600000 {
		return nil, errors.New("Idle timeout must be finite, between 1000 and 3600000 ms")
	}
	result := append([]string{"playwright-cli", "-s=" + session}, args...)
	if args[0] == "open" {
		if !slices.ContainsFunc(args, func(arg string) bool { return arg == "--browser" || strings.HasPrefix(arg, "--browser=") }) {
			result = append(result, "--browser=chrome")
		}
		result = append(result, "--idle-timeout="+strconv.Itoa(idleTimeoutMS), "--config="+configPath)
	}
	return result, nil
}

// OwnedEnvironment is environ without the Playwright MCP and test variables and the shared session name, its global
// configuration root pointed at globalRoot: the pinned resolver merges a global configuration even with an explicit
// --config, and its config-root override keeps the user's global settings out.
func OwnedEnvironment(environ []string, globalRoot string) []string {
	var env []string
	for _, entry := range environ {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "PLAYWRIGHT_MCP_") || strings.HasPrefix(key, "PWTEST_") || key == "PLAYWRIGHT_CLI_SESSION" {
			continue
		}
		env = append(env, entry)
	}
	return append(env, "PWTEST_CLI_GLOBAL_CONFIG="+globalRoot)
}

// Deps are the command's seams; the zero value is the real process.
type Deps struct {
	// Context ends the run when it is done (Ctrl-C, as the Python's KeyboardInterrupt): playwright-cli is given a
	// quarter of a second (subprocess.run's) and then killed, the global configuration root removed, exit 130.
	Context        context.Context
	Prog           string // argparse's prog: the name the command was run by
	Environ        []string
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	TempDir, Home  string
	// UserHome is the user database's home directory, where HOME is unset, empty or relative.
	UserHome func() (string, error)
}

func (d *Deps) fill() {
	if d.Context == nil {
		d.Context = context.Background()
	}
	if d.Prog == "" {
		d.Prog = filepath.Base(os.Args[0])
	}
	if d.Environ == nil {
		d.Environ = os.Environ()
	}
	if d.Stdin == nil {
		d.Stdin = os.Stdin
	}
	if d.Stdout == nil {
		d.Stdout = os.Stdout
	}
	if d.Stderr == nil {
		d.Stderr = os.Stderr
	}
	if d.TempDir == "" {
		d.TempDir = os.TempDir()
	}
	if d.UserHome == nil {
		d.UserHome = func() (string, error) {
			current, err := user.Current()
			if err != nil {
				return "", err
			}
			return current.HomeDir, nil
		}
	}
	if d.Home == "" {
		d.Home, _ = py.Getenv(d.Environ, "HOME")
	}
	if !filepath.IsAbs(d.Home) { // never a configuration under the working directory
		d.Home, _ = d.UserHome()
	}
}

// writeConfig writes the configuration at path unless it is already there as it is.
func writeConfig(path string) error {
	if current, err := os.ReadFile(path); err == nil && bytes.Equal(current, OwnedBrowserConfig) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".owned-browser-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	if _, err := temporary.Write(OwnedBrowserConfig); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Chmod(0o644); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporary.Name(), path)
}

// Main runs browser-session with argv (without the program name).
func Main(argv []string, deps Deps) (code int) {
	deps.fill()
	defer func() {
		if recovered := recover(); recovered != nil {
			unexpected, ok := recovered.(*py.Unexpected)
			if !ok {
				panic(recovered)
			}
			fmt.Fprintf(deps.Stderr, "%s: unexpected %s\n", deps.Prog, unexpected)
			code = 1
		}
	}()
	parser := cli.New(deps.Prog, Description)
	parser.Stdout, parser.Stderr = deps.Stdout, deps.Stderr
	var session string
	idle := DefaultIdleTimeoutMS
	var args []string
	parser.String(&session, "", "--session").Required()
	parser.Int(&idle, "", "--idle-timeout-ms")
	parser.Args(&args, "args", cli.Remainder, "")
	if status, ok := parser.Run(argv); !ok {
		return status
	}
	configPath := ConfigPath(deps.Home)
	command, err := Command(session, args, idle, configPath)
	if err != nil {
		parser.PrintError(err.Error())
		return cli.ExitUsage
	}
	if args[0] == "open" && !filepath.IsAbs(deps.Home) {
		fmt.Fprintf(deps.Stderr, "%s: error: no absolute home directory (HOME, else the user database's) for the configuration\n",
			deps.Prog)
		return 1
	}
	globalRoot, err := os.MkdirTemp(deps.TempDir, "owned-browser-global-")
	if err != nil {
		py.Raise("OSError", "%s", py.Strerror(err))
	}
	defer os.RemoveAll(globalRoot)
	env := OwnedEnvironment(deps.Environ, globalRoot)
	if args[0] == "open" {
		var stdout bytes.Buffer
		code, err := run(deps.Context, []string{"playwright-cli", "--version"}, env, nil, &stdout, io.Discard)
		if deps.Context.Err() != nil {
			return ExitInterrupted
		}
		if err != nil {
			py.Raise("FileNotFoundError", "%s", err)
		}
		if code != 0 || py.Strip(py.DecodeReplace(stdout.Bytes())) != Pin {
			parser.PrintError("This isolated-config adapter requires playwright-cli " + Pin +
				"; bootstrap/verify compatibility before opening")
			return cli.ExitUsage
		}
		if err := writeConfig(configPath); err != nil {
			py.Raise("OSError", "%s", py.OSError(err, configPath))
		}
	}
	code, err = run(deps.Context, command, env, deps.Stdin, deps.Stdout, deps.Stderr)
	if deps.Context.Err() != nil {
		return ExitInterrupted
	}
	if err != nil {
		py.Raise("FileNotFoundError", "%s", err)
	}
	return code
}

// ExitInterrupted is the exit status of a run its Context ended (Ctrl-C).
const ExitInterrupted = 130

// run runs argv (argv[0] on env's PATH) and returns its returncode (-N for a signal N). When ctx is done the command
// has a quarter of a second to exit (a Ctrl-C reaches it too) before it is killed, as subprocess.run's.
func run(ctx context.Context, argv, env []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	found := py.Which(argv[0], env)
	if found == "" {
		return 0, fmt.Errorf("[Errno 2] No such file or directory: %s", py.Repr(argv[0]))
	}
	command := exec.CommandContext(ctx, found, argv[1:]...)
	command.Cancel = func() error { return nil } // WaitDelay's kill, not an immediate one
	command.WaitDelay = 250 * time.Millisecond
	command.Args[0] = argv[0]
	command.Env = env
	command.Stdin, command.Stdout, command.Stderr = stdin, stdout, stderr
	err := command.Run()
	if errors.Is(err, exec.ErrWaitDelay) {
		// It exited 0, and a background process it started (playwright-cli's daemon) kept the pipes of a non-file
		// stdio open: WaitDelay closed them. Its status stands; nothing failed to start.
		err = nil
	}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return 0, errors.New(py.Strerror(err))
	}
	if status, ok := command.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return -int(status.Signal()), nil
	}
	return command.ProcessState.ExitCode(), nil
}
