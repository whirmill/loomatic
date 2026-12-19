// Package memory is loomem (formerly agent-memory), the shared Engram memory CLI for Pi, Codex and Claude Code (the
// port of tools/engram/lib/engram_memory.py and its engram_app package): one isolated Engram store per repository (keyed by
// its origin remote) and a personal store, recall at session start, curated saves, checkpoints, sync through a
// private Git repository, backups, rekey and a read-only doctor. The Engram core is the pinned, hash-checked binary
// it runs; nothing here talks to a server, a cloud or a model.
package memory

import (
	"database/sql"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/whirmill/loomatic/internal/jsonout"
)

// Deps are one run's seams; the zero value is the real process.
type Deps struct {
	Environ         []string                                      // the environment (os.Environ())
	Cwd             string                                        // the working directory (os.Getwd())
	Stdin           io.Reader                                     // os.Stdin
	StdinIsTerminal *bool                                         // whether stdin is a terminal (checked on os.Stdin)
	Stdout, Stderr  io.Writer                                     // os.Stdout, os.Stderr
	Now             func() time.Time                              // time.Now
	Executable      string                                        // what a background sync starts (os.Executable())
	ExecutableArgs  []string                                      // its first arguments, before `sync --background`
	Download        func(url string, limit int64) ([]byte, error) // the release archive (HTTPS, 60 s)
	Hostname        func() string                                 // os.Hostname
	Prog            string                                        // the name in usage messages ("loomem")

	seams *seams // in-package tests only
}

// seams replace internals the Python tests patch; nil fields are the real ones.
type seams struct {
	git               func(cwd string, optional bool, args ...string) (string, bool, error)
	archiveSpec       func() (string, string)
	runCore           func(root string, store *Store, args []string, lock *os.File, cwd string, unknownOK bool) (string, bool, error)
	records           func(root string, store *Store, lock *os.File) ([]object, error)
	metadataSupported func(db *sql.Conn) (bool, error)
	readTimeout       time.Duration
	coreTimeout       time.Duration
	content           func(row object)
	locked            func() error
	orphan            string
	relevanceTimeout  *time.Duration
	readMarker        func(path string) ([]byte, error)
	syncGit           func(clone string, args ...string) (result, error)
	sync              func(root string, repo *Repo, project *Store) (object, error)
	syncLockWait      time.Duration
	rename            func(source, target string) error
	spawn             func(command *exec.Cmd)
	execute           func(args *arguments) (any, error)
}

// app is one run.
type app struct {
	environ        []string
	cwd            string
	stdin          io.Reader
	stdinTTY       bool
	stdout, stderr io.Writer
	now            func() time.Time
	executable     string
	executableArgs []string
	download       func(url string, limit int64) ([]byte, error)
	hostname       func() string
	prog           string
	seams          *seams
}

// normalizeEnviron is os.environ of entries: one per key, its last value at its first place.
func normalizeEnviron(environ []string) []string {
	index := map[string]int{}
	var out []string
	for _, entry := range environ {
		key, _, _ := strings.Cut(entry, "=")
		if at, seen := index[key]; seen {
			out[at] = entry
			continue
		}
		index[key] = len(out)
		out = append(out, entry)
	}
	return out
}

func newApp(deps Deps) *app {
	a := &app{environ: deps.Environ, cwd: deps.Cwd, stdin: deps.Stdin, stdout: deps.Stdout, stderr: deps.Stderr,
		now: deps.Now, executable: deps.Executable, executableArgs: deps.ExecutableArgs, download: deps.Download,
		hostname: deps.Hostname, prog: deps.Prog, seams: deps.seams}
	if a.environ == nil {
		a.environ = os.Environ()
	}
	a.environ = normalizeEnviron(a.environ)
	if a.cwd == "" {
		a.cwd, _ = os.Getwd()
	}
	if a.stdin == nil {
		a.stdin = os.Stdin
		a.stdinTTY = term.IsTerminal(int(os.Stdin.Fd()))
	}
	if deps.StdinIsTerminal != nil {
		a.stdinTTY = *deps.StdinIsTerminal
	}
	if a.stdout == nil {
		a.stdout = os.Stdout
	}
	if a.stderr == nil {
		a.stderr = os.Stderr
	}
	if a.now == nil {
		a.now = time.Now
	}
	if a.executable == "" {
		a.executable, _ = os.Executable()
	}
	if a.download == nil {
		a.download = download
	}
	if a.hostname == nil {
		a.hostname = func() string {
			name, _ := os.Hostname()
			return name
		}
	}
	if a.prog == "" {
		a.prog = "loomem"
	}
	if a.seams == nil {
		a.seams = &seams{}
	}
	return a
}

// lookup is environ's value of key, else fallback; lookupSet whether it is set.
func lookup(environ []string, key, fallback string) string {
	if value, ok := lookupSet(environ, key); ok {
		return value
	}
	return fallback
}

func lookupSet(environ []string, key string) (string, bool) {
	value, found := "", false
	for _, entry := range environ {
		if k, v, _ := strings.Cut(entry, "="); k == key {
			value, found = v, true
		}
	}
	return value, found
}

// home is Path.home(): HOME, else the account's home directory.
func (a *app) home() string {
	if home, ok := lookupSet(a.environ, "HOME"); ok {
		return home
	}
	home, _ := os.UserHomeDir()
	return home
}

// Main runs loomem with argv (without the program name): 0 on success, 2 for a usage error or an incomplete
// outcome (a rekey whose copy did not sync), 1 for an error ({"error": ...} on stderr; details of anything but the
// CLI's own validation suppressed).
func Main(argv []string, deps Deps) (code int) {
	a := newApp(deps)
	args, code, ok := a.parse(argv)
	if !ok {
		return code
	}
	syscall.Umask(0o077)
	defer func() {
		if recovered := recover(); recovered != nil {
			py, isPy := recovered.(*PyError)
			if !isPy {
				panic(recovered)
			}
			// An exception the Python's main() does not catch: its traceback's last line, exit 1.
			fmt.Fprintf(a.stderr, "Traceback (most recent call last):\n%s: %s\n", py.Kind, py.Err)
			code = 1
		}
	}()
	execute := a.execute
	if a.seams.execute != nil {
		execute = a.seams.execute
	}
	result, err := execute(args)
	if err != nil {
		if !suppressed(err) {
			fmt.Fprintf(a.stderr, "Traceback (most recent call last):\n%s: %s\n", kindOf(err), err)
			return 1
		}
		message := SuppressedMessage
		if isValueError(err) {
			message = err.Error()
		}
		jsonout.Write(a.stderr, jsonout.Object{{Key: "error", Value: message}}, jsonout.Options{})
		return 1
	}
	if text, isText := result.(string); isText {
		fmt.Fprintln(a.stdout, text)
		return 0
	}
	fmt.Fprintln(a.stdout, dumpsIndent(result))
	if o, isObject := result.(object); isObject && truthy(get(o, "incomplete")) {
		return 2
	}
	return 0
}

// absolute is a path argument made absolute against the run's working directory.
func (a *app) absolute(path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(a.cwd, path)
}
