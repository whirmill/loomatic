package app

import (
	"context"
	"github.com/whirmill/loomatic/tools/installer/internal/picfg"
	"io"
	"os"
	"os/user"
	"strconv"
	"time"

	"github.com/whirmill/loomatic/tools/installer/internal/backups"
	"github.com/whirmill/loomatic/tools/installer/internal/codexinv"
	"github.com/whirmill/loomatic/tools/installer/internal/paths"
	"github.com/whirmill/loomatic/tools/installer/internal/pkglists"
	"github.com/whirmill/loomatic/tools/installer/internal/platforms"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/runner"
)

// Deps are a run's seams: the environment, the output, the clock, the platform. The zero value is the process's.
type Deps struct {
	Environ  []string // KEY=VALUE entries (nil: os.Environ())
	Stdout   io.Writer
	Stderr   io.Writer
	Now      func() time.Time
	Platform *platforms.Platform
	Context  context.Context
	// UserHome is the account's own home (Path.home() and the password database's; "": os.UserHomeDir()).
	UserHome string
	// Stubs replace install steps (nil: every real one): the suites' stand-ins for Python's patches of BootstrapApp
	// methods.
	Stubs *Stubs
}

// App is one install, doctor or listing run for a home.
type App struct {
	RepoRoot string
	Home     string
	Manifest *py.Object
	Runner   *runner.Runner
	Platform platforms.Platform
	// BackupDir is this run's backups (~/.local/state/loomatic/backups/<YYYYmmdd-HHMMSS>), created on first use.
	BackupDir string

	environ  []string
	stdout   io.Writer
	stderr   io.Writer
	now      func() time.Time
	ctx      context.Context
	userHome string
	stubs    *Stubs

	materializedRoots map[string]bool
	codexSources      *codexinv.Inventory
	runComponents     []string
	packageLists      *pkglists.Lists
	goModules         goState
	// goUnready is the run's components whose Go commands it cannot build and that the home did not have (GoUnready,
	// set by the install before any harness syncs): no optional skill of theirs, whatever marker they get mid-run.
	goUnready map[string]bool
	// Preview is a metadata-only run: no home, overlay or machine backend is read.
	Preview              bool
	configurationStarted bool
	terminating          *termination
	cancel               context.CancelFunc

	SkipDependencyInstall bool
	piAPIKeys             *[]picfg.Secret
	// OverlayRecord is the overlay the install record remembers after this run: unchanged (nil), a new
	// {path, machine}, or forgotten (empty, --overlay none).
	OverlayRecord *py.Object
	// PinnedRecord is the pinned selection the record holds after this run: unchanged (nil), a new list, or
	// forgotten (empty).
	PinnedRecord *[]string
	// PendingPackages are the linux-packages.txt entries an explicit install found missing (exit 75).
	PendingPackages    []string
	DeferredMiseKeys   []string
	DeferredUVTools    []string
	PendingComponents  []string
	WithheldComponents []string
	StoppedComponents  map[string]bool
	GoReadyDecided     map[string]bool
	// ExplicitDependencies is the --dependencies selector the run was given (nil: none).
	ExplicitDependencies        *string
	RetiredDependencyComponents []string
	Profile                     *Profile
	RetiredNodeMoved            []string
	ToldMuxBackend              string
	// ToldBinarySource is --binary-source ("": the install record's, else source); release the run's decision.
	ToldBinarySource string
	release          releaseState
	cohort           cohortState

	Overlay        *OverlayPlan
	MuxBackendFile *OverlayFile
}

// PasswdHome is this account's home in the password database (never $HOME: checks point HOME at temporary homes).
func PasswdHome() string {
	if account, err := user.LookupId(strconv.Itoa(os.Getuid())); err == nil {
		return account.HomeDir
	}
	return ""
}

// New returns a run for home.
func New(repoRoot, home string, manifestData *py.Object, dryRun bool, deps Deps) (*App, error) {
	a := &App{RepoRoot: repoRoot, Home: home, Manifest: manifestData, environ: deps.Environ, stdout: deps.Stdout,
		stderr: deps.Stderr, now: deps.Now, ctx: deps.Context, userHome: deps.UserHome, stubs: deps.Stubs,
		materializedRoots: map[string]bool{}, StoppedComponents: map[string]bool{}, GoReadyDecided: map[string]bool{}}
	if a.stdout == nil {
		a.stdout = os.Stdout
	}
	if a.stderr == nil {
		a.stderr = os.Stderr
	}
	if a.now == nil {
		a.now = time.Now
	}
	if a.ctx == nil {
		a.ctx = context.Background()
	}
	a.ctx, a.cancel = context.WithCancel(a.ctx)
	if a.userHome == "" {
		a.userHome = PasswdHome()
	}
	a.Runner = &runner.Runner{DryRun: dryRun, Out: a.stdout, Err: a.stderr, Context: a.ctx, Environ: a.Lookup}
	if deps.Platform != nil {
		a.Platform = *deps.Platform
	} else {
		a.Platform = platforms.Detect("")
	}
	dir, err := backups.RunBackupDir(home, a.now(), "")
	if err != nil {
		return nil, err
	}
	a.BackupDir = dir
	a.codexSources = &codexinv.Inventory{RepoRoot: repoRoot}
	return a, nil
}

// env is the run's environment: Deps.Environ, else the process's read at each call (as Python's os.environ).
func (a *App) env() []string {
	if a.environ == nil {
		return os.Environ()
	}
	return a.environ
}

// Lookup reads a variable of the run's environment.
func (a *App) Lookup(key string) (string, bool) {
	environ := a.env()
	for index := len(environ) - 1; index >= 0; index-- {
		if name, value, ok := cut(environ[index]); ok && name == key {
			return value, true
		}
	}
	return "", false
}

// Getenv is os.environ.get(key, "").
func (a *App) Getenv(key string) string {
	value, _ := a.Lookup(key)
	return value
}

// Environ is the run's environment (KEY=VALUE entries).
func (a *App) Environ() []string { return append([]string(nil), a.env()...) }

// Environment is the run's environment as an ordered object (os.environ as a dict).
func (a *App) Environment() *py.Object {
	out := py.NewObject()
	for _, entry := range a.env() {
		if name, value, ok := cut(entry); ok {
			out.Set(name, value)
		}
	}
	return out
}

func cut(entry string) (string, string, bool) {
	for index := 0; index < len(entry); index++ {
		if entry[index] == '=' {
			return entry[:index], entry[index+1:], true
		}
	}
	return "", "", false
}

// entries turns an environment object into KEY=VALUE entries.
func entries(env *py.Object) []string {
	var out []string
	for _, key := range env.Keys() {
		out = append(out, key+"="+py.Str(env.Value(key)))
	}
	return out
}

// Stderr is the run's error output.
func (a *App) Stderr() io.Writer { return a.stderr }

// Stdout is the run's output.
func (a *App) Stdout() io.Writer { return a.stdout }

// knobs is the run's environment as the knobs' lookup.
func (a *App) knobs() paths.Environ { return a.Lookup }

// UserHome is the account's own home.
func (a *App) UserHome() string { return a.userHome }
