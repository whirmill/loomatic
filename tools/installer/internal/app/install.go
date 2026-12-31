package app

// The install run and its reports (the Python's bootstrap_app/install.py).

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/tools/installer/internal/backups"
	"github.com/whirmill/loomatic/tools/installer/internal/codexcfg"
	"github.com/whirmill/loomatic/tools/installer/internal/gpukit"
	"github.com/whirmill/loomatic/tools/installer/internal/paths"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/runner"
)

const (
	LockTimeoutKnob    = "INSTALL_LOCK_TIMEOUT"
	DefaultLockTimeout = 300.0
)

// InstallLock is the home's install lock, relative to the home.
var InstallLock = paths.State + "/" + paths.InstallLockName

var (
	RetiredElixir  = []string{"elixir", "lsp-elixir"}
	PackageRemoval = map[string]string{"apt-get": "sudo apt-get remove {}", "dnf": "sudo dnf remove {}",
		"yay": "yay -Rs {}", "pacman": "sudo pacman -Rs {}", "brew": "brew uninstall {}"}
	RetiredPackages = map[string]map[string]string{
		"chafa": {"apt-get": "chafa", "dnf": "chafa", "yay": "chafa", "pacman": "chafa", "brew": "chafa"},
		"yaml-tools": {"apt-get": "yamllint python3-yaml", "dnf": "yamllint python3-pyyaml",
			"yay": "yamllint python-yaml", "pacman": "yamllint python-yaml"},
	}
	RetiredNode = []string{"nvm", "pi-coding-agent", "playwright-cli"}
)

// LockTimeout is the seconds a second install waits for the lock (LOOMATIC_INSTALL_LOCK_TIMEOUT; default 300).
func LockTimeout(environ paths.Environ) (float64, error) {
	variable, raw, found := paths.Knob(LockTimeoutKnob, environ)
	if !found {
		return DefaultLockTimeout, nil
	}
	value, err := runner.ParseFloat(raw)
	if err != nil {
		return 0, runner.Errorf("%s must be a number of seconds, not %s", variable, py.ReprString(raw))
	}
	return max(0, value), nil
}

// HeldLock is the home's held install lock.
type HeldLock struct {
	path    string
	fd      int
	created []string
}

// lockRetryPause is the pause before a lock attempt is retried after a directory on its path vanished or its holder
// unlinked the inode just locked: brief, never a spin.
const lockRetryPause = 25 * time.Millisecond

// lockMkdir, lockOpen and lockStillAtPath are the creation of a directory on the lock's path, the lock's open and its
// check that the locked inode is still the one at the path (seams for the bounded-retry and race tests).
var (
	lockMkdir       = os.Mkdir
	lockOpen        = syscall.Open
	lockStillAtPath = func(fd int, path string) bool {
		var held, current syscall.Stat_t
		return syscall.Fstat(fd, &held) == nil && syscall.Lstat(path, &current) == nil && held.Dev == current.Dev &&
			held.Ino == current.Ino
	}
)

// lockFlags open the lock file: never through a link, and never blocking, even on a FIFO that won a race to the path.
const lockFlags = syscall.O_RDWR | syscall.O_CREAT | syscall.O_NOFOLLOW | syscall.O_CLOEXEC | syscall.O_NONBLOCK

// refuseLinkedLock and refuseIrregularLock refuse a lock path that is no regular file, as the access-only shell path
// does: a symbolic link (to anything) or a directory, a FIFO, a socket, a device is no lock a run holds, so it is
// never opened, locked or removed.
func refuseLinkedLock(path string) error {
	return runner.Errorf("%s is a symbolic link: the install lock is never taken through one; remove it", path)
}

func refuseIrregularLock(path string) error {
	return runner.Errorf("%s is not a regular file: remove it", path)
}

// refuseLockFile refuses an existing lock path that is a symbolic link or no regular file; an absent one is created.
func refuseLockFile(path string) error {
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		return err
	case info.Mode()&os.ModeSymlink != 0:
		return refuseLinkedLock(path)
	case !info.Mode().IsRegular():
		return refuseIrregularLock(path)
	}
	return nil
}

// AcquireInstallLock is AcquireInstallLockUntil with no termination check.
func AcquireInstallLock(home string, log func(string), timeout float64) (*HeldLock, error) {
	return AcquireInstallLockUntil(home, log, timeout, nil)
}

// refuseLockAncestors refuses a directory between the home and the lock (~/.local, ~/.local/state,
// ~/.local/state/loomatic) that exists but is no real directory: a symbolic link (to nothing, to a file or to a
// directory, as the access-only shell path's refuse_links), a regular file, a FIFO. An absent one is created.
func refuseLockAncestors(home, path string) error {
	home = filepath.Clean(home)
	var ancestors []string
	for directory := filepath.Dir(path); directory != home && directory != filepath.Dir(directory); directory =
		filepath.Dir(directory) {
		ancestors = append(ancestors, directory)
	}
	for index := len(ancestors) - 1; index >= 0; index-- {
		directory := ancestors[index]
		info, err := os.Lstat(directory)
		switch {
		case errors.Is(err, os.ErrNotExist):
			return nil // it and those below it are created
		case err != nil:
			return err
		case info.Mode()&os.ModeSymlink != 0:
			return runner.Errorf("%s is a symbolic link: the install lock %s is never taken through one; replace it "+
				"with a real directory", directory, path)
		case !info.IsDir():
			return runner.Errorf("%s is not a directory: the install lock %s needs one there; remove it", directory,
				path)
		}
	}
	return nil
}

// AcquireInstallLockUntil holds the home's advisory install lock (flock on ~/.local/state/loomatic/install.lock). A
// second install waits up to timeout seconds, saying so, then fails. The holder unlinks the file before releasing it,
// and a waiter keeps only a lock on the inode still at the path, so no two runs ever hold it at once. Every retry is
// bounded by the timeout and paused, a directory between the home and the lock that is no real directory is refused
// before anything is created or opened, a lock path that is no regular file is refused before it is opened (and after,
// should one win a race to the path: never locked nor removed), and a non-nil error from stopped (a received SIGTERM
// or SIGHUP) ends the wait.
func AcquireInstallLockUntil(home string, log func(string), timeout float64, stopped func() error) (*HeldLock, error) {
	path := filepath.Join(home, InstallLock)
	deadline := time.Now().Add(time.Duration(timeout * float64(time.Second)))
	var created []string
	announced := false
	// retry pauses before the next attempt, or fails with reason once the deadline has passed.
	retry := func(pause time.Duration, reason string) error {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return runner.Errorf("%s in %s (lock %s); gave up after %ss. Retry when it has finished.", reason, home,
				path, runner.FormatG(timeout))
		}
		time.Sleep(min(pause, remaining))
		return nil
	}
attempt:
	for {
		if stopped != nil {
			if err := stopped(); err != nil {
				return nil, err
			}
		}
		if err := refuseLockAncestors(home, path); err != nil {
			return nil, err
		}
		var missing []string
		for directory := filepath.Dir(path); ; directory = filepath.Dir(directory) {
			missing = append(missing, directory)
			if directory == filepath.Dir(directory) {
				break
			}
		}
		for index := len(missing) - 1; index >= 0; index-- {
			directory := missing[index]
			if exists(directory) {
				continue
			}
			if err := lockMkdir(directory, 0o777); err != nil {
				if errors.Is(err, os.ErrExist) && exists(directory) {
					continue // created meanwhile
				}
				if errors.Is(err, os.ErrExist) && isLink(directory) {
					// The home or a directory above it is a link to nothing (those below it were refused).
					return nil, runner.Errorf("%s is a symbolic link to nothing: the install lock %s cannot be created "+
						"under it; create what it points to", directory, path)
				}
				if errors.Is(err, os.ErrExist) {
					// Created and removed meanwhile (a concurrent holder released the lock): take the path again.
					if err := retry(lockRetryPause, "A directory of the install lock kept disappearing"); err != nil {
						return nil, err
					}
					continue attempt
				}
				return nil, err
			}
			// Recreated after a retry, it is listed once: Release removes the empty directories up to the first
			// it cannot remove.
			if !slices.Contains(created, directory) {
				created = append(created, directory)
			}
		}
		if err := refuseLockFile(path); err != nil {
			return nil, err
		}
		fd, err := lockOpen(path, lockFlags, 0o600)
		if errors.Is(err, syscall.ENOENT) {
			// A releasing holder removed a directory it had created: recreate it.
			if err := retry(lockRetryPause, "A directory of the install lock kept disappearing"); err != nil {
				return nil, err
			}
			continue
		}
		switch {
		case errors.Is(err, syscall.ELOOP): // a link won a race to the path
			return nil, refuseLinkedLock(path)
		case errors.Is(err, syscall.EISDIR): // a directory did
			return nil, refuseIrregularLock(path)
		case err != nil:
			return nil, &os.PathError{Op: "open", Path: path, Err: err}
		}
		var opened syscall.Stat_t
		if err := syscall.Fstat(fd, &opened); err != nil {
			syscall.Close(fd)
			return nil, &os.PathError{Op: "fstat", Path: path, Err: err}
		}
		if uint32(opened.Mode)&syscall.S_IFMT != syscall.S_IFREG {
			syscall.Close(fd) // a FIFO, socket or device won a race to the path: never locked nor removed
			return nil, refuseIrregularLock(path)
		}
		if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			syscall.Close(fd)
			if !errors.Is(err, syscall.EWOULDBLOCK) {
				return nil, err
			}
			if !announced && time.Until(deadline) > 0 {
				log(fmt.Sprintf("Another bootstrap install is running in %s; waiting up to %ss for %s", home,
					runner.FormatG(timeout), path))
				announced = true
			}
			if err := retry(200*time.Millisecond, "Another bootstrap install is running"); err != nil {
				return nil, err
			}
			continue
		}
		if lockStillAtPath(fd, path) {
			return &HeldLock{path, fd, created}, nil
		}
		syscall.Close(fd) // locked an inode its holder had just unlinked: take the one at the path
		if err := retry(lockRetryPause, "Another bootstrap install kept replacing the install lock"); err != nil {
			return nil, err
		}
	}
}

// Release unlinks the lock file (still held: a waiter on this inode retries on a new one), closes it and removes
// the directories it created while they are empty.
func (l *HeldLock) Release() {
	_ = os.Remove(l.path)
	syscall.Close(l.fd)
	for index := len(l.created) - 1; index >= 0; index-- {
		if os.Remove(l.created[index]) != nil {
			break
		}
	}
}

// Terminated is SIGTERM or SIGHUP during an install: the run exits 128 + the signal after its cleanups.
type Terminated struct{ Signal syscall.Signal }

func (t *Terminated) Error() string { return "Install stopped by " + signalName(t.Signal) }

// ExitCode is 128 + the signal.
func (t *Terminated) ExitCode() int { return 128 + int(t.Signal) }

func signalName(signal syscall.Signal) string {
	switch signal {
	case syscall.SIGTERM:
		return "SIGTERM"
	case syscall.SIGHUP:
		return "SIGHUP"
	}
	return "signal " + strconv.Itoa(int(signal))
}

// termination watches SIGTERM and SIGHUP for one install: the first one cancels the run's context (a running command
// is stopped) and is reported at the next step; both are ignored until the install has unwound.
type termination struct {
	mu       sync.Mutex
	received syscall.Signal
	channel  chan os.Signal
	stop     func()
}

func (a *App) watchSignals() *termination {
	watch := &termination{channel: make(chan os.Signal, 2)}
	signal.Notify(watch.channel, syscall.SIGTERM, syscall.SIGHUP)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case received := <-watch.channel:
				watch.mu.Lock()
				if watch.received == 0 {
					watch.received = received.(syscall.Signal)
					if a.cancel != nil {
						a.cancel()
					}
				}
				watch.mu.Unlock()
			case <-done:
				return
			}
		}
	}()
	watch.stop = func() {
		signal.Stop(watch.channel)
		close(done)
	}
	return watch
}

func (t *termination) signal() syscall.Signal {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.received
}

// checkTerminated is the step boundary where a received signal stops the run.
func (a *App) checkTerminated() error {
	if a.terminating != nil {
		if received := a.terminating.signal(); received != 0 {
			return &Terminated{received}
		}
	}
	return nil
}

// KitComponents is the kit components (colab-llm, vast-llm, azure-llm) among components.
func (a *App) KitComponents(components []string) []string {
	var out []string
	for _, name := range components {
		if custom := CustomKinds[py.Text(a.Component(name).Value("kind"))]; custom != nil && custom.Style == "kit" {
			out = append(out, name)
		}
	}
	return out
}

func (a *App) recordedDependencies() []string {
	names, _ := py.StringList(py.GetOr(a.ReadInstallRecord(), "dependencies", []any{}))
	if !py.Truthy(a.ReadInstallRecord().Value("dependencies")) {
		return nil
	}
	return names
}

func intersects(left, right []string) bool {
	return slices.ContainsFunc(left, func(item string) bool { return slices.Contains(right, item) })
}

// ReportRetiredElixir names the commands that remove the Elixir copies Loomatic no longer manages, once.
func (a *App) ReportRetiredElixir() {
	if !intersects(RetiredElixir, a.recordedDependencies()) {
		return
	}
	var commands []string
	if brew := a.Which("brew"); brew != "" {
		opt := filepath.Join(filepath.Dir(filepath.Dir(brew)), "opt")
		var formulae []string
		for _, name := range []string{"elixir-ls", "elixir"} {
			if exists(filepath.Join(opt, name)) {
				formulae = append(formulae, name)
			}
		}
		if len(formulae) > 0 {
			commands = append(commands, strings.ReplaceAll(PackageRemoval["brew"], "{}", strings.Join(formulae, " ")))
			if exists(filepath.Join(opt, "erlang")) {
				commands = append(commands, "brew uninstall erlang (Homebrew refuses while another formula needs it)")
			}
		}
	}
	var managers []string
	for _, name := range availableInstallers(a.Platform) {
		if name != "brew" {
			managers = append(managers, name)
		}
	}
	if len(managers) > 0 {
		var packages []string
		for _, name := range []string{"elixir-ls", "elixir"} {
			if found := a.Which(name); found != "" && !IsRelativeTo(found, a.Home) &&
				(name == "elixir" || managers[0] == "yay") {
				packages = append(packages, name)
			}
		}
		if len(packages) > 0 {
			commands = append(commands, strings.ReplaceAll(PackageRemoval[managers[0]], "{}",
				strings.Join(packages, " ")))
		}
	}
	if isDir(filepath.Join(a.Home, ".local/share/nvim/mason/packages/elixir-ls")) {
		commands = append(commands, `nvim --headless "+MasonUninstall elixir-ls" +qa`)
	}
	for _, command := range commands {
		a.Runner.Logf("Loomatic no longer installs Elixir or ElixirLS and never uninstalls them; if nothing else of "+
			"yours uses them, remove them with: %s", command)
	}
}

// userSitePackages is the home's pip --user site directory holding yamllint, and the python3.X that owns it ("" without
// one): ~/.local/lib/python3.X/site-packages (Linux, a non-framework Python) or ~/Library/Python/3.X/lib/python/
// site-packages (macOS's framework Pythons), the newest first. Found by name: Loomatic runs no Python (#311).
var userSitePackages = func(home string) (string, string) {
	patterns := []string{filepath.Join(home, ".local/lib/python3.*/site-packages"),
		filepath.Join(home, "Library/Python/3.*/lib/python/site-packages")}
	version := regexp.MustCompile(`(?:python|Python/)(3\.[0-9]+)`)
	type found struct {
		site, python string
		minor        int
	}
	var all []found
	for _, pattern := range patterns {
		matches, _ := filepath.Glob(pattern)
		for _, site := range matches {
			match := version.FindStringSubmatch(strings.TrimPrefix(site, home))
			if match == nil || !isDir(filepath.Join(site, "yamllint")) {
				continue
			}
			minor, _ := strconv.Atoi(strings.TrimPrefix(match[1], "3."))
			all = append(all, found{site, "python" + match[1], minor})
		}
	}
	if len(all) == 0 {
		return "", ""
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].minor > all[j].minor })
	return all[0].site, all[0].python
}

// ReportRetiredPackages names how to remove chafa's and yaml-tools' packages, once.
func (a *App) ReportRetiredPackages() {
	var recorded []string
	for name := range RetiredPackages {
		if slices.Contains(a.recordedDependencies(), name) {
			recorded = append(recorded, name)
		}
	}
	if len(recorded) == 0 {
		return
	}
	sort.Strings(recorded)
	managers := availableInstallers(a.Platform)
	var commands []string
	for _, name := range recorded {
		command := "yamllint"
		if name == "chafa" {
			command = "chafa"
		}
		var system []string
		for _, copy := range a.CommandCopies(command) {
			if !IsRelativeTo(copy, a.Home) {
				system = append(system, copy)
			}
		}
		if len(system) > 0 && len(managers) > 0 {
			if packages := RetiredPackages[name][managers[0]]; packages != "" {
				commands = append(commands, strings.ReplaceAll(PackageRemoval[managers[0]], "{}", packages))
			}
		}
		if name == "yaml-tools" {
			if site, executableName := userSitePackages(a.Home); site != "" && isDir(filepath.Join(site, "yamllint")) {
				commands = append(commands, executableName+" -m pip uninstall --break-system-packages yamllint PyYAML "+
					"(keep PyYAML if your own scripts import yaml)")
			}
		}
	}
	for _, command := range commands {
		a.Runner.Logf("Loomatic no longer installs chafa or yaml-tools and never uninstalls them; if nothing else of "+
			"yours uses them, remove them with: %s", command)
	}
}

// ReportRetiredNode names the former nvm and npm copies under the home that nothing of Loomatic's uses any more, once.
func (a *App) ReportRetiredNode(skipDependencyInstall bool) {
	if !intersects(RetiredNode, a.recordedDependencies()) && len(a.RetiredNodeMoved) == 0 {
		return
	}
	var found []string
	for _, relative := range RetiredNodePaths {
		if exists(filepath.Join(a.Home, relative)) {
			found = append(found, "~/"+relative)
		}
	}
	if len(found) == 0 {
		return
	}
	users := a.RetiredNodeUsers()
	notice := "Loomatic no longer uses nvm or npm's ~/.local prefix (Node, Pi and the Playwright CLI come from mise) " +
		"and never deletes them"
	removal := "if nothing else of yours uses them, remove them with: rm -rf " + strings.Join(found, " ")
	switch {
	case len(users) > 0:
		var components []string
		for _, name := range users {
			for _, pair := range RetiredNodeCommands {
				if pair[0] == name {
					components = append(components, pair[1])
				}
			}
		}
		install := ExplicitInstall + " --components " + strings.Join(components, ",")
		verb, moved := "run", "them"
		if len(users) == 1 {
			verb, moved = "runs", "it"
		}
		a.Runner.Logf("%s, but ~/.local/bin/%s still %s on %s: keep them until an explicit install moves %s onto mise's "+
			"Node (%s); that install names how to remove them", notice, strings.Join(users, " and ~/.local/bin/"), verb,
			strings.Join(found, ", "), moved, install)
	case skipDependencyInstall:
		a.Runner.Logf("%s; first install mise's Node with %s, then %s", notice, ExplicitInstall, removal)
	default:
		a.Runner.Logf("%s; %s", notice, removal)
	}
}

// BuildSelectionItems is the selector's items: one per component.
func (a *App) BuildSelectionItems() []*py.Object {
	var items []*py.Object
	for _, name := range a.Components().Keys() {
		config := a.Component(name)
		meta := []any{}
		if sections := py.Iter(config.Value("managed_sections")); len(sections) > 0 {
			var names []string
			for _, item := range sections {
				names = append(names, py.Str(item))
			}
			meta = append(meta, "Managed sections: "+strings.Join(names, ", "))
		}
		if targets := py.Iter(config.Value("backup_targets")); len(targets) > 0 {
			meta = append(meta, fmt.Sprintf("Backup targets: %d", len(targets)))
		}
		list := func(key string) []any { return append([]any{}, py.Iter(py.GetOr(config, key, []any{}))...) }
		item := py.NewObject().Set("name", name).Set("section", "component")
		item.Set("group", py.GetOr(config, "group", "core")).Set("display_name", name)
		item.Set("description", py.GetOr(config, "description", "")).Set("consequences", list("consequences"))
		item.Set("targets", list("targets")).Set("backup_targets", list("backup_targets")).Set("status", "")
		item.Set("strategy", py.GetOr(config, "kind", "sync")).Set("meta", meta)
		item.Set("managed_sections", list("managed_sections"))
		items = append(items, item)
	}
	return items
}

// ReportManualSteps is one line per manual prerequisite of the profile this home lacks.
func (a *App) ReportManualSteps() {
	if a.Profile == nil {
		return
	}
	for _, step := range MissingManualSteps(a.Profile, a.Home, a.Getenv("PATH")) {
		a.Runner.Logf("Manual step: %s is not installed (%s in ~/.local/bin or on PATH); see %s", step.Name,
			strings.Join(step.Commands, ", "), step.Step)
	}
}

// PrintNextSteps prints the completion and the user's next steps.
func (a *App) PrintNextSteps(selected []string) {
	has := func(name string) bool { return slices.Contains(selected, name) }
	var steps []string
	if has("zsh") {
		steps = append(steps, "Fill in ~/.config/zsh/secrets.zsh")
	}
	if has("git") {
		steps = append(steps, "Fill in ~/.gitconfig.local")
	}
	if has("ssh") {
		steps = append(steps, "Fill in ~/.ssh/config.local")
	}
	if has("colab-llm") {
		steps = append(steps, "Colab files only: see docs/colab-llm.md for explicit CLI install, SSH key and login; no "+
			"GPU was started")
	}
	if has("vast-llm") {
		steps = append(steps, "vast-llm files only: see docs/vast-llm.md for the API key and `vast-llm init-key`; "+
			"nothing was rented")
	}
	if has("azure-llm") {
		steps = append(steps, "azure-llm files only: pin the subscription in ~/.config/azure-llm/config.toml, then "+
			"`az login` and `azure-llm init-key` (docs/azure-llm.md); nothing was rented")
	}
	if has("mux") && !a.Runner.DryRun && ConfiguredMuxBackend(a.Home, a.Lookup) == "" {
		steps = append(steps, fmt.Sprintf("Choose %s: %s; %s. There is no built-in one: until then, outside a "+
			"session, lane start, loomux-job run and loomux-service start stop with this hint", MuxBackendMeaning,
			MuxBackendChoice, MuxBackendLinux))
	}
	if has("bash-login") {
		steps = append(steps, "Log in again: ~/.bash_profile starts zsh for interactive login shells")
	} else if has("zsh") {
		steps = append(steps, `If your login shell is not zsh yet, run: chsh -s "$(command -v zsh)"`,
			"Open a new zsh session or run: exec zsh")
	}
	if len(steps) == 0 {
		fmt.Fprint(a.stdout, "\nBootstrap completed.\n\n")
		return
	}
	var lines []string
	for index, step := range steps {
		lines = append(lines, fmt.Sprintf("  %d. %s", index+1, step))
	}
	fmt.Fprintf(a.stdout, "\nBootstrap completed.\n\nNext steps:\n%s\n\n", strings.Join(lines, "\n"))
}

// ApplyInstall runs one install. A real run holds the home's install lock throughout, and SIGTERM/SIGHUP stop it
// with 128 + the signal once its cleanups have run (at the next step: a running command is stopped); a dry run takes
// no lock. A real run that fails or stops once it began writing the configuration says how to recover.
func (a *App) ApplyInstall(components []string, skipDependencyInstall bool) error {
	return a.applyInstallRun(components, skipDependencyInstall, false)
}

// InstallSelection is ApplyInstall for the install command's selection: inside the install lock first, the installed
// harnesses an optional skill newly enabled by the selection must reach join it (SkillDependents; its Go readiness
// decided after the doctor preflight of the selection).
func (a *App) InstallSelection(components []string, skipDependencyInstall bool) error {
	return a.applyInstallRun(components, skipDependencyInstall, true)
}

func (a *App) applyInstallRun(components []string, skipDependencyInstall, withSkillDependents bool) error {
	a.resetRunState()
	if a.Runner.DryRun {
		return a.lockedApplyInstall(components, skipDependencyInstall, withSkillDependents)
	}
	a.configurationStarted = false
	a.terminating = a.watchSignals()
	defer func() {
		a.terminating.stop()
	}()
	timeout, err := LockTimeout(a.Lookup)
	if err == nil {
		var lock *HeldLock
		if lock, err = AcquireInstallLockUntil(a.Home, a.Runner.Log, timeout, a.checkTerminated); err == nil {
			err = a.lockedApplyInstall(components, skipDependencyInstall, withSkillDependents)
			lock.Release()
		}
	}
	if err == nil {
		err = a.checkTerminated()
	}
	if err != nil {
		var stopped *Terminated
		if errors.As(err, &stopped) {
			a.Runner.Logf("Install stopped by %s", signalName(stopped.Signal))
		} else if received := a.terminating.signal(); received != 0 {
			// A command the signal stopped failed first: the signal is why.
			a.Runner.Logf("Install stopped by %s", signalName(received))
			err = &Terminated{received}
		}
		a.RecoveryNote()
		return err
	}
	return nil
}

// RecoveryNote is the one line a real install that failed or stopped after it began writing the configuration logs.
func (a *App) RecoveryNote() {
	if !a.configurationStarted {
		return
	}
	backups := ""
	if isDir(a.BackupDir) {
		backups = "; the replaced files are backed up in " + a.BackupDir
	}
	a.Runner.Logf("The install did not finish: the files it already synced were not rolled back%s; fix the error and "+
		"rerun installer/sync install", backups)
}

// resetRunState scopes the decisions and outcomes of one install to it: a reused App carries none into the next run.
func (a *App) resetRunState() {
	a.GoReadyDecided, a.StoppedComponents, a.goModules = map[string]bool{}, map[string]bool{}, goState{}
	a.PendingPackages, a.PendingComponents, a.WithheldComponents = nil, nil, nil
	a.DeferredMiseKeys, a.DeferredUVTools, a.RetiredNodeMoved, a.runComponents = nil, nil, nil, nil
	a.goUnready = nil
	a.release, a.cohort = releaseState{}, cohortState{}
}

func (a *App) lockedApplyInstall(components []string, skipDependencyInstall, withSkillDependents bool) error {
	// The run's mode before any preflight: a configuration-only run never validates the package lists.
	a.SkipDependencyInstall = skipDependencyInstall
	defer a.cleanCohort()
	if withSkillDependents {
		dependents, err := a.skillDependents(components, skipDependencyInstall, a.selectionPreflight(components))
		if err != nil {
			return err
		}
		if len(dependents) > 0 {
			a.Runner.Logf("A selected component carries an optional skill: also syncing %s", strings.Join(dependents, ", "))
			components = append(slices.Clone(components), dependents...)
		}
	}
	implied := a.ImpliedComponents(components)
	var added []string
	for _, name := range implied {
		if !slices.Contains(components, name) {
			added = append(added, name)
		}
	}
	kept := a.EffectiveComponents(added, skipDependencyInstall)
	switch {
	case len(kept) > 0 && !skipDependencyInstall:
		a.Runner.Logf("Implied components: also installing %s", strings.Join(kept, ", "))
	case len(kept) > 0:
		a.Runner.Logf("Implied components: also keeping %s (the home has them)", strings.Join(kept, ", "))
	}
	var missing []string
	for _, name := range added {
		if !slices.Contains(kept, name) {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		a.Runner.Logf("%s implied components not installed: %s; an explicit install adds them: %s", ConfigurationOnly,
			strings.Join(missing, ", "), ExplicitInstall)
	}
	components = implied
	if len(a.KitComponents(components)) > 0 && !a.Runner.DryRun {
		// Every kit takes the lock colab-llm pi-sync takes: Pi's agent directory may be shared beyond this home.
		agent, err := gpukit.AgentDir(a.Home, a.Lookup)
		if err != nil {
			return valueToBootstrap(err)
		}
		lock, err := gpukit.ConfigurationLock([]string{a.Home, agent})
		if err != nil {
			return valueToBootstrap(err)
		}
		err = a.applyInstall(components, skipDependencyInstall)
		lock.Release()
		if err != nil {
			return valueToBootstrap(err)
		}
	} else if err := a.applyInstall(components, skipDependencyInstall); err != nil {
		return valueToBootstrap(err)
	}
	if err := a.checkTerminated(); err != nil {
		return err
	}
	a.ReportRetiredElixir()
	a.ReportRetiredPackages()
	a.ReportRetiredNode(skipDependencyInstall)
	var recorded []string
	for _, name := range a.EffectiveComponents(components, skipDependencyInstall) {
		if slices.Contains(a.WithheldComponents, name) || (a.StoppedComponents[name] && !a.HasComponent(name)) {
			continue
		}
		recorded = append(recorded, name)
	}
	if err := a.WriteInstallRecord(recorded); err != nil {
		return err
	}
	// Only a successful run prunes: a failed one keeps every backup it may need.
	backups.Prune(a.Home, backups.KeepRuns, a.BackupDir, a.Runner.DryRun, a.Runner.Log)
	a.ReportManualSteps()
	if err := a.reportCohort(components); err != nil {
		return err
	}
	return a.ReportPendingPackages() // last, so it is the line a summary shows
}

// selectionPreflight is the selection's own preflight before Go readiness: its implied components but its kits
// (theirs after their migration, in applyInstall). A selection of kits only checks no component, never every one.
func (a *App) selectionPreflight(components []string) func() error {
	return func() error {
		checked := []string{}
		for _, name := range a.ImpliedComponents(components) {
			if !slices.Contains(a.KitComponents([]string{name}), name) {
				checked = append(checked, name)
			}
		}
		return a.preflight(checked)
	}
}

// preflight is the doctor's check of components before anything is installed or written.
func (a *App) preflight(components []string) error {
	doctor := (*App).Doctor
	if a.stubs != nil && a.stubs.Doctor != nil {
		doctor = a.stubs.Doctor
	}
	report := doctor(a, components, false)
	if issues := DoctorIssues(report); len(issues) > 0 {
		return runner.Errorf("Bootstrap preflight failed: %s", strings.Join(issues, "; "))
	}
	return nil
}

func (a *App) applyInstall(components []string, skipDependencyInstall bool) error {
	a.SkipDependencyInstall = skipDependencyInstall
	a.runComponents = a.EffectiveComponents(components, skipDependencyInstall)
	// Before the kits' migration, the package step and the configuration: a refusal changes none of them.
	if err := a.gateCohort(components); err != nil {
		return err
	}
	if err := a.checkTerminated(); err != nil {
		return err
	}
	spec := (*gpukit.Spec)(nil)
	for _, name := range a.KitComponents(components) {
		// A configuration-only sync that cannot build the kit's Go commands leaves the kit as it is (GoOnly).
		if skipDependencyInstall && a.GoOnly(name) {
			ready, err := a.GoReady(name)
			if err != nil {
				return err
			}
			if !ready {
				continue
			}
		}
		if spec == nil {
			var err error
			if spec, err = a.gpuSpec(); err != nil {
				return err
			}
		}
		if _, err := spec.Migrate(a.Home, name, a.Runner.DryRun, a.Runner.Log); err != nil {
			return err
		}
	}
	// A kit stopped above (StoppedComponents) is left as it is: the preflight neither plans nor refuses it. Never nil
	// (Doctor's nil is every component).
	planned := []string{}
	for _, name := range components {
		if !a.StoppedComponents[name] {
			planned = append(planned, name)
		}
	}
	if err := a.preflight(planned); err != nil {
		return err
	}
	if slices.Contains(components, "codex") && !a.skipped("render_codex_config") {
		if _, err := codexcfg.Render(a.RepoRoot, a.Home, true, true); err != nil {
			return err
		}
	}
	switch {
	case !skipDependencyInstall:
		packageLists := (*App).InstallPackageLists
		if a.stubs != nil && a.stubs.PackageLists != nil {
			packageLists = a.stubs.PackageLists
		}
		if err := packageLists(a, components); err != nil {
			return err
		}
		var kept []string
		for _, name := range a.runComponents {
			if !slices.Contains(a.WithheldComponents, name) {
				kept = append(kept, name)
			}
		}
		a.runComponents = kept
	case a.Profile != nil && !a.Profile.PackageSteps:
		a.Runner.Logf("Profile %s: no package step runs (no package list, fetch or root command); a missing manual "+
			"prerequisite is named with its step", a.Profile.Name)
	default:
		a.Runner.Logf("%s dependency installation skipped; an explicit install runs it: %s", ConfigurationOnly,
			ExplicitInstall)
		a.ReportSkippedPackageLists(components)
	}
	if !skipDependencyInstall {
		// Every selected component's Go readiness, before any configuration is written: a pinned Go missing and not
		// pending fails here (GoReady), also for a component the home already has.
		ordered := slices.Clone(components)
		sort.Strings(ordered)
		for _, name := range ordered {
			if config, ok := a.Components().Value(name).(*py.Object); ok && len(a.GoSyncRoots(config)) > 0 {
				if _, err := a.GoReady(name); err != nil {
					return err
				}
			}
		}
	}
	// Known now (after the package step), before the harnesses compute their skills: a component whose Go commands
	// cannot be built and that the home did not have brings none of its optional skills either (GoUnready), even once
	// its sync has marked it (OptionalSkills).
	unready, err := a.GoUnready(a.runComponents)
	if err != nil {
		return err
	}
	a.goUnready = unready
	a.runComponents = withoutUnready(a.runComponents, unready)
	if err := a.checkTerminated(); err != nil {
		return err
	}
	a.configurationStarted = true
	if err := a.unlessSkipped("apply_overlay", a.ApplyOverlay); err != nil {
		return err
	}
	for _, component := range a.cohortOrder(SyncOrder(components, a.KitComponents(components))) {
		if err := a.checkTerminated(); err != nil {
			return err
		}
		sync := (*App).SyncComponent
		if a.stubs != nil && a.stubs.Sync != nil {
			sync = a.stubs.Sync
		}
		if err := sync(a, component); err != nil {
			return err
		}
	}
	if slices.Contains(components, "pi") {
		var err error
		if !skipDependencyInstall {
			piExtensions := (*App).InstallPiExtensions
			if a.stubs != nil && a.stubs.PiExtensions != nil {
				piExtensions = a.stubs.PiExtensions
			}
			err = piExtensions(a)
		} else {
			err = a.unlessSkipped("report_skipped_local_pi_dependencies", a.ReportSkippedLocalPiDependencies)
		}
		if err != nil {
			return err
		}
	}
	if err := a.unlessSkipped("apply_overlay", a.ApplyRouting); err != nil {
		return err
	}
	if slices.Contains(components, "zsh") {
		if err := a.unlessSkipped("check_antidote", a.CheckAntidote); err != nil {
			return err
		}
		if err := a.unlessSkipped("clear_zsh_runtime_artifacts", a.ClearZshRuntimeArtifacts); err != nil {
			return err
		}
	}
	if err := a.unlessSkipped("ensure_local_templates", func() error { return a.EnsureLocalTemplates(components) }); err != nil {
		return err
	}
	if !a.skipped("print_next_steps") {
		a.PrintNextSteps(components)
	}
	return nil
}

// Stubs replace install steps for the suites (Python's patches of BootstrapApp methods); a nil field runs the real
// step.
type Stubs struct {
	Sync         func(a *App, name string) error
	Doctor       func(a *App, components []string, probeInstallers bool) *py.Object
	PackageLists func(a *App, components []string) error
	PiExtensions func(a *App) error
	// Skip names the steps that do nothing (the Python's method names): render_codex_config, record_hook_python,
	// apply_overlay, report_skipped_local_pi_dependencies, check_antidote, clear_zsh_runtime_artifacts,
	// ensure_local_templates, print_next_steps.
	Skip map[string]bool
	// Fail makes the named steps (the same names) fail with their error.
	Fail map[string]error
}

func (a *App) skipped(step string) bool { return a.stubs != nil && a.stubs.Skip[step] }

// unlessSkipped runs step unless the stubs skip it.
func (a *App) unlessSkipped(name string, step func() error) error {
	if a.stubs != nil && a.stubs.Fail[name] != nil {
		return a.stubs.Fail[name]
	}
	if a.skipped(name) {
		return nil
	}
	return step()
}

// osErrorText is an error's text as Python's str(OSError) shows it.
func osErrorText(err error) string {
	var pathError *os.PathError
	var linkError *os.LinkError
	if errors.As(err, &pathError) || errors.As(err, &linkError) {
		return py.OSErrorText(err)
	}
	return err.Error()
}

// valueToBootstrap is _locked_apply_install's `except ValueError as error: raise BootstrapError(str(error))`: a
// refusal a planner raised becomes the installer's error; an OSError, a stop by signal and an Unavailable (exit 69) stay
// what they are.
func valueToBootstrap(err error) error {
	var bootstrap *runner.BootstrapError
	var stopped *Terminated
	var pathError *os.PathError
	var linkError *os.LinkError
	var syscallError *os.SyscallError
	var program *runner.Program
	var unavailable *Unavailable
	if errors.As(err, &bootstrap) || errors.As(err, &stopped) || errors.As(err, &pathError) ||
		errors.As(err, &linkError) || errors.As(err, &syscallError) || errors.As(err, &program) ||
		errors.As(err, &unavailable) {
		return err
	}
	return &runner.BootstrapError{Message: err.Error()}
}
