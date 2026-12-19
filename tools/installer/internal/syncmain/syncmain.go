// Package syncmain is Loomatic's installer command line (run by installer/sync): install, preview, doctor
// and list (the bootstrap package), render-contracts, verify, and check NAME (one Go runtime probe).
package syncmain

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"

	"github.com/whirmill/loomatic/tools/installer/internal/app"
	"github.com/whirmill/loomatic/tools/installer/internal/bootstrap"
	"github.com/whirmill/loomatic/tools/installer/internal/checks"
	"github.com/whirmill/loomatic/tools/installer/internal/contracts"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/runner"
	"github.com/whirmill/loomatic/tools/installer/internal/setupnvim"
	"github.com/whirmill/loomatic/tools/installer/internal/verify"
)

const (
	RenderContracts = "render-contracts"
	Verify          = "verify"
	Check           = "check"
	SetupNvim       = "setup-nvim"
	// ProgVariable and RootVariable are what installer/sync hands the binary: its program name and the checkout.
	ProgVariable = "LOOMATIC_SYNC_PROG"
	RootVariable = "LOOMATIC_SYNC_ROOT"
	// LockFDVariable is the descriptor of installer/sync's shared lock on its build cache, held while this runs.
	LockFDVariable = "LOOMATIC_SYNC_LOCK_FD"
)

// KeepLock keeps installer/sync's cache lock (the descriptor value names, inherited) for this process alone: what it
// runs does not inherit it, so a service an install starts never holds the cache's entries for its whole life.
func KeepLock(value string) {
	fd, err := strconv.Atoi(value)
	if err != nil || fd < 3 {
		return
	}
	syscall.CloseOnExec(fd)
}

// Deps is what a run reads from its process.
type Deps struct {
	Bootstrap bootstrap.Deps // its App's Environ, Stdout and Stderr are the run's
	Self      string         // this binary ("": os.Executable())
}

// FindRoot is the checkout: the first directory holding go.mod and installer/manifest.toml, walking up from each
// start (the binary's directory, then the working directory).
func FindRoot(starts ...string) string {
	for _, start := range starts {
		for directory := start; directory != ""; directory = filepath.Dir(directory) {
			if isFile(filepath.Join(directory, "go.mod")) && isFile(filepath.Join(directory, "installer/manifest.toml")) {
				return directory
			}
			if directory == filepath.Dir(directory) {
				break
			}
		}
	}
	return ""
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// Main is the command line; prog: the program name its usage shows.
func Main(argv []string, prog string, deps Deps) (code int) {
	stdout, stderr := deps.Bootstrap.App.Stdout, deps.Bootstrap.App.Stderr
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	deps.Bootstrap.App.Stdout, deps.Bootstrap.App.Stderr = stdout, stderr
	if prog == "" {
		prog = "sync"
	}
	deps.Bootstrap.Prog = prog
	root := deps.Bootstrap.Root
	if root == "" {
		fmt.Fprintln(stderr, "sync: cannot find the Loomatic checkout (a directory with go.mod and "+
			"installer/manifest.toml) from this binary or the working directory")
		return 1
	}
	environ := deps.Bootstrap.App.Environ
	if environ == nil {
		environ = os.Environ()
	}
	self := deps.Self
	if self == "" {
		self, _ = os.Executable()
	}
	// A crash on malformed data, as Python's uncaught exception: its type and message, exit 1.
	defer func() {
		if recovered := recover(); recovered != nil {
			var failure *py.Error
			if err, ok := recovered.(error); ok && errors.As(err, &failure) {
				fmt.Fprintf(stderr, "Traceback (most recent call last):\n%s: %s\n", failure.Kind, failure.Message)
				code = 1
				return
			}
			fmt.Fprintf(stderr, "panic: %v\n%s", recovered, debug.Stack())
			code = 1
		}
	}()
	if len(argv) > 0 {
		switch argv[0] {
		case RenderContracts:
			home := lookup(environ, "HOME")
			if home == "" {
				home = app.PasswdHome()
			}
			return contracts.Main(argv[1:], prog+" "+RenderContracts, root, home, stdout, stderr)
		case Verify:
			return verify.Main(argv[1:], prog+" "+Verify, verify.Deps{Root: root, Self: self, Environ: environ,
				Stdout: stdout, Stderr: stderr})
		case Check:
			return check(argv[1:], root, environ, stdout, stderr)
		case RenderCodexConfig, CodexSourceInventory:
			home := lookup(environ, "HOME")
			if home == "" {
				home = app.PasswdHome()
			}
			if argv[0] == RenderCodexConfig {
				return renderCodexConfig(argv[1:], prog+" "+RenderCodexConfig, root, home, stdout, stderr)
			}
			return codexSourceInventory(argv[1:], prog+" "+CodexSourceInventory, root, stdout, stderr)
		case SetupNvim:
			home := lookup(environ, "HOME")
			if home == "" {
				home = app.PasswdHome()
			}
			return setupnvim.Main(argv[1:], prog+" "+SetupNvim, root, home, environ, stdout, stderr)
		}
		if argv[0] == "-h" || argv[0] == "--help" {
			fmt.Fprintf(stdout, "%s %s [--write|--print HARNESS|--installed]: the root contracts; %s %s [--changed "+
				"[REF]] [--live]: the installed-runtime probes. The engine's commands:\n\n", prog, RenderContracts, prog,
				Verify)
		}
	}
	args, exit, ok := bootstrap.Parse(argv, deps.Bootstrap)
	if !ok {
		return exit
	}
	exit, err := bootstrap.Run(args, deps.Bootstrap)
	if err == nil {
		return exit
	}
	return report(err, stderr)
}

// report prints a run's error as the former Python installer did; its exit status.
func report(err error, stderr io.Writer) int {
	var aborted *bootstrap.SelectionAborted
	var failure *runner.BootstrapError
	var stopped *app.Terminated
	var value *app.ValueError
	var unavailable *app.Unavailable
	switch {
	case errors.As(err, &stopped):
		return stopped.ExitCode()
	case errors.As(err, &unavailable):
		fmt.Fprintf(stderr, "bootstrap error: %s\n", unavailable.Message)
		return unavailable.ExitCode()
	case errors.As(err, &aborted):
		fmt.Fprintln(stderr, aborted.Message)
	case errors.As(err, &failure):
		fmt.Fprintf(stderr, "bootstrap error: %s\n", failure.Message)
	case errors.As(err, &value):
		fmt.Fprintf(stderr, "Traceback (most recent call last):\nValueError: %s\n", value.Message)
	default:
		fmt.Fprintf(stderr, "Traceback (most recent call last):\n%s\n", osError(err))
	}
	return 1
}

// osError is an error as Python's traceback names it (an OSError's class and text).
func osError(err error) string {
	text := py.OSErrorText(err)
	switch {
	case strings.Contains(text, "[Errno 2]"):
		return "FileNotFoundError: " + text
	case strings.Contains(text, "[Errno 13]"):
		return "PermissionError: " + text
	case strings.HasPrefix(text, "[Errno"):
		return "OSError: " + text
	}
	return text
}

func lookup(environ []string, name string) string {
	for index := len(environ) - 1; index >= 0; index-- {
		if value, ok := strings.CutPrefix(environ[index], name+"="); ok {
			return value
		}
	}
	return ""
}

// check runs one Go probe: `check NAME|PATH [ARGS...]` (a path's file name names it).
func check(argv []string, root string, environ []string, stdout, stderr io.Writer) int {
	if len(argv) == 0 {
		fmt.Fprintf(stderr, "usage: check NAME [ARGS...] (one of %s)\n", strings.Join(checks.Names(), ", "))
		return 2
	}
	probe, ok := checks.Probes[filepath.Base(argv[0])]
	if !ok {
		fmt.Fprintf(stderr, "check: unknown probe %s (one of %s)\n", py.ReprString(argv[0]),
			strings.Join(checks.Names(), ", "))
		return 2
	}
	return probe(argv[1:], checks.Deps{Root: root, Stdout: stdout, Stderr: stderr, Environ: environ})
}
