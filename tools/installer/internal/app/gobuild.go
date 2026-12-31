package app

// The go sync roots (the Go port, #303): a component's command built from the repository with the pinned Go (the
// Python's bootstrap_app/gobuild.py). A go sync root may sit on a component of any kind: a sync one's beside its other
// sync roots, a dependencies one's as its only files, a custom kind's after its own files. Every install builds it with
// installer/mise.toml's go by its resolved path, never the go on PATH, then places the binary as a managed real file.
//
// On the configuration-only sync, a missing Go or a module missing from the cache skips that component's Go commands
// with one line naming the explicit install (the run goes on and exits 0): each keeps its former file, and the
// component's other files still sync, marked and recorded as otherwise (owner, #308). A component that is nothing but
// its Go commands (GoOnly: discord) is stopped whole instead and, where the home did not have it, not recorded. Either
// way, one the home did not have brings none of its optional skills (GoUnready), on every run until one builds its
// commands (the install record's go_skipped). An explicit install decides every selected component's readiness
// before any configuration is written, so a missing pinned Go that is not pending stops it there.

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/whirmill/loomatic/tools/installer/internal/gobuild"
	"github.com/whirmill/loomatic/tools/installer/internal/manifest"
	"github.com/whirmill/loomatic/tools/installer/internal/pkglists"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/runner"
	"github.com/whirmill/loomatic/tools/installer/internal/skills"
)

// GoSyncRoots is a component's go sync roots on this platform.
func (a *App) GoSyncRoots(config *py.Object) []*py.Object {
	var out []*py.Object
	for _, root := range a.SyncRootsForPlatform(config) {
		if py.Equal(root.Value("type"), manifest.GoSyncRoot) {
			out = append(out, root)
		}
	}
	return out
}

// MiseGo is the go installer/mise.toml pins, under this run's mise installs.
func (a *App) MiseGo() (string, error) {
	version := py.Str(py.GetOr(a.miseOptions(pkglists.Go), "version", ""))
	if version == "" {
		return "", runner.Errorf("%s pins no %s", pkglists.MiseConfig, pkglists.Go)
	}
	return filepath.Join(a.MiseInstalls(a.MiseDataEnv()), pkglists.Go, version, "bin/go"), nil
}

type goState struct {
	downloaded bool
	cached     *bool
	// installed is the go targets this run placed, each with its package (InstallGoBinary): a command several
	// components install (the GPU kits' loomgpu, #334) is built once per run.
	installed map[string]string
}

func (a *App) goState() *goState { return &a.goModules }

// PrefetchGoModules is the explicit install's package step for the go key: go mod download into the module cache.
func (a *App) PrefetchGoModules() error {
	if a.goState().downloaded || !isFile(filepath.Join(a.RepoRoot, "go.mod")) {
		return nil // downloaded: the gate did, to have the loomux that checks the routing table (fetchLoomux)
	}
	if a.Runner.DryRun {
		a.Runner.Log("Would download the Go modules go.sum pins into the module cache (go mod download)")
		return nil
	}
	goPath, err := a.MiseGo()
	if err != nil {
		return err
	}
	if !executable(goPath) {
		return nil
	}
	if err := gobuild.DownloadModules(goPath, a.RepoRoot, a.env(), a.Runner.Run); err != nil {
		return err
	}
	a.goState().downloaded = true
	return nil
}

// GoOnly reports component name cannot sync without its Go commands on this platform: a sync component whose every
// sync root is a go one (discord), or a GPU kit (sync_gpu_kit, #309: its plan renders the Pi models with its loomgpu
// provider and its launchers run its Go commands, so its files alone would replace a working kit of the Python era with
// one that cannot run). Without its Go it is stopped whole (GoReady): an existing install stays as it is.
func (a *App) GoOnly(name string) bool {
	config, ok := a.Components().Value(name).(*py.Object)
	if !ok {
		config = py.NewObject()
	}
	if py.Equal(config.Value("kind"), "sync_gpu_kit") {
		return len(a.GoSyncRoots(config)) > 0
	}
	roots := a.SyncRootsForPlatform(config)
	if !py.Equal(config.Value("kind"), "sync") || len(roots) == 0 {
		return false
	}
	for _, root := range roots {
		if !py.Equal(root.Value("type"), manifest.GoSyncRoot) {
			return false
		}
	}
	return true
}

// goCommands is the names of component name's Go commands on this platform (its go sync roots' targets), for a line.
func (a *App) goCommands(name string) string {
	config, ok := a.Components().Value(name).(*py.Object)
	if !ok {
		config = py.NewObject()
	}
	var names []string
	for _, root := range a.GoSyncRoots(config) {
		names = append(names, filepath.Base(py.Str(root.Value("target"))))
		for _, link := range manifest.GoLinks(root) {
			names = append(names, filepath.Base(link))
		}
	}
	return strings.Join(names, ", ")
}

// GoUnready is those of components with a go sync root that the home does not have and whose Go commands this run
// cannot build (GoReady, decided now): they bring none of their optional skills (OptionalSkills, SkillDependents), no
// skill without its command. A home has one only without its commands while the install record lists it under
// go_skipped (a run recorded it so, WriteInstallRecord; none has built them since): it still counts as not having it.
// One the home has keeps its skill, as it keeps its former command. Ask once readiness is known: at any point of a
// configuration-only run, after the package step of an explicit one.
func (a *App) GoUnready(components []string) (map[string]bool, error) {
	unready := map[string]bool{}
	skipped := skills.GoSkipped(a.Home)
	for _, name := range components {
		config, ok := a.Components().Value(name).(*py.Object)
		if !ok || len(a.GoSyncRoots(config)) == 0 || (a.HasComponent(name) && !skipped[name]) {
			continue
		}
		ready, err := a.GoReady(name)
		if err != nil {
			return nil, err
		}
		if !ready {
			unready[name] = true
		}
	}
	return unready, nil
}

// withoutUnready is components without those GoUnready names.
func withoutUnready(components []string, unready map[string]bool) []string {
	var kept []string
	for _, name := range components {
		if !unready[name] {
			kept = append(kept, name)
		}
	}
	return kept
}

// GoReady reports component name's Go commands can be built now, decided once per run per component. A dry run always
// can (it only logs). Otherwise, without the pinned Go (or a module go.sum pins), the configuration-only sync skips the
// component's Go commands with one line naming the explicit install, and an explicit install whose package step left
// the component pending skips them too; any other explicit install fails before configuration. A skipped command keeps
// its former file. The component's other files still sync, unless it is nothing but its Go commands (GoOnly): then it
// is stopped whole (StoppedComponents: nothing synced, not recorded where the home did not have it).
func (a *App) GoReady(name string) (bool, error) {
	if ready, ok := a.GoReadyDecided[name]; ok {
		return ready, nil
	}
	ready, err := a.goReadyNow(name)
	if err != nil {
		return false, err
	}
	a.GoReadyDecided[name] = ready
	if !ready && a.GoOnly(name) {
		a.StoppedComponents[name] = true
	}
	return ready, nil
}

func (a *App) goReadyNow(name string) (bool, error) {
	if a.Runner.DryRun {
		return true, nil
	}
	if a.ReleaseBin() != "" {
		return true, nil // the verified release of the checkout's commit provides them (release.go)
	}
	goPath, err := a.MiseGo()
	if err != nil {
		return false, err
	}
	if executable(goPath) {
		return a.GoModulesReady(name, goPath), nil
	}
	version := filepath.Base(filepath.Dir(filepath.Dir(goPath)))
	release := a.releaseWhy()
	if a.SkipDependencyInstall {
		builds := "they build"
		if a.GoOnly(name) {
			builds = "its Go commands build"
		}
		if release != "" {
			builds = "the binary source is release, but " + release + ", and " + builds
		}
		a.Runner.Log(a.goSkippedLine(name, fmt.Sprintf("%s with the pinned Go %s (installer/mise.toml), which is not "+
			"at %s; an explicit install puts it there: %s --components %s", builds, version, goPath, ExplicitInstall,
			name)))
		return false, nil
	}
	if slices.Contains(a.PendingComponents, name) {
		if a.GoOnly(name) {
			a.Runner.Logf("Not syncing %s now: its Go commands wait on the pending packages above", name)
		} else {
			a.Runner.Logf("%s: its Go commands %s not built now: they wait on the pending packages above", name,
				a.goCommands(name))
		}
		return false, nil
	}
	if release != "" {
		// The release source never installs the Go itself: a checkout that is no release's builds with a Go already
		// there, or stops here.
		return false, &Unavailable{fmt.Sprintf("binary source release: %s, and %s's Go commands then build from the "+
			"checkout with the pinned Go %s, which is not at %s: check out a release tag (git checkout vX.Y.Z), or "+
			"install with --binary-source source (the pinned Go is installed and builds them)", release, name, version,
			goPath)}
	}
	return false, runner.Errorf("%s's Go commands need the pinned Go %s at %s: %s --components %s installs it (mise "+
		"install --locked)", name, version, goPath, ExplicitInstall, name)
}

// GoModulesReady reports the modules go.sum pins are in the module cache (checked offline once per run).
func (a *App) GoModulesReady(name, goPath string) bool {
	state := a.goState()
	if state.downloaded {
		return true
	}
	if state.cached == nil {
		cached := gobuild.ModulesCached(goPath, a.RepoRoot, a.env())
		state.cached = &cached
	}
	if !*state.cached {
		a.Runner.Log(a.goSkippedLine(name, fmt.Sprintf("the Go modules go.sum pins are not all in the module cache, "+
			"and this sync downloads nothing; an explicit install downloads them: %s --components %s", ExplicitInstall,
			name)))
	}
	return *state.cached
}

// goSkippedLine is the line of component name whose Go commands are not built for reason (GoOnly: the whole component).
func (a *App) goSkippedLine(name, reason string) string {
	if a.GoOnly(name) {
		prefix := "Not syncing " + name
		if a.SkipDependencyInstall {
			prefix = ConfigurationOnly + " " + name + " not synced"
		}
		return prefix + ": " + reason
	}
	prefix := name
	if a.SkipDependencyInstall {
		prefix = ConfigurationOnly + " " + name
	}
	return prefix + ": its Go commands " + a.goCommands(name) + " not built: " + reason
}

// SyncGoRoots builds the go sync roots of a component whose kind syncs no other sync root (dependencies, a custom
// kind): each command built and installed at its target (SyncGoRoot).
func (a *App) SyncGoRoots(name string, config *py.Object) error {
	for _, root := range a.GoSyncRoots(config) {
		if err := a.SyncGoRoot(name, py.Str(root.Value("source")), a.homePath(py.Str(root.Value("target"))),
			a.homePaths(manifest.GoLinks(root))); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) homePath(path string) string { return strings.ReplaceAll(path, "~", a.Home) }

func (a *App) homePaths(paths []string) []string {
	out := make([]string, 0, len(paths))
	for _, path := range paths {
		out = append(out, a.homePath(path))
	}
	return out
}

// SyncGoRoot builds and installs a go sync root of component name (InstallGoBinary), then each of its links
// (SyncGoLink) once the binary is there; without the pinned Go nothing is built or linked, so a former command at a
// link path stays and no link ever dangles.
func (a *App) SyncGoRoot(name, source, target string, links []string) error {
	installed, err := a.InstallGoBinary(name, source, target)
	if err != nil || !installed {
		return err
	}
	for _, link := range links {
		if err := a.SyncGoLink(link, target); err != nil {
			return err
		}
	}
	return nil
}

// SyncGoLink places a managed symlink at link to target's file name (target is in link's directory): another command
// name of the same binary, which dispatches on its name. A correct link is left as it is; anything else there (a
// former launcher, a copy, another link) moves to the run's backup and the link is renamed over it, so the path is
// never absent; a dry run only says so.
func (a *App) SyncGoLink(link, target string) error {
	name := filepath.Base(target)
	if isLink(link) {
		if current, err := os.Readlink(link); err == nil && current == name {
			a.Runner.Logf("%s is current (a link to %s)", link, name)
			return nil
		}
	}
	if a.Runner.DryRun {
		a.Runner.Logf("Would link %s to %s", link, name)
		return nil
	}
	if lexists(link) {
		var err error
		if isDir(link) && !isLink(link) {
			err = a.BackupPath(link, false)
		} else {
			err = a.BackupBeforeReplace(link)
		}
		if err != nil {
			return err
		}
	}
	a.Runner.Logf("Linking %s to %s", link, name)
	staging, err := os.MkdirTemp(filepath.Dir(link), "."+filepath.Base(link)+".")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	placed := filepath.Join(staging, filepath.Base(link))
	if err := os.Symlink(name, placed); err != nil {
		return err
	}
	return os.Rename(placed, link)
}

// InstallGoBinary places the command package of component at target as a managed real file: the verified release's
// command with the release binary source (ReleaseBin), else one built with the pinned Go; false when the component is
// stopped (nothing built). A target this run already placed from the same package (another component's go sync root:
// the GPU kits share loomgpu) is current: built once per run.
func (a *App) InstallGoBinary(component, pkg, target string) (bool, error) {
	ready, err := a.GoReady(component)
	if err != nil || !ready {
		return false, err
	}
	if previous, ok := a.goState().installed[target]; ok && previous == pkg {
		if a.Runner.DryRun {
			a.Runner.Logf("Would leave %s as this run places it above", target)
		} else {
			a.Runner.Logf("%s is current (placed earlier in this run)", target)
		}
		return true, nil
	}
	installed, err := a.installGoBinary(pkg, target)
	if err == nil && installed {
		state := a.goState()
		if state.installed == nil {
			state.installed = map[string]string{}
		}
		state.installed[target] = pkg
	}
	return installed, err
}

func (a *App) installGoBinary(pkg, target string) (bool, error) {
	bin := a.ReleaseBin()
	goPath, err := a.MiseGo()
	if err != nil && bin == "" {
		return false, err
	}
	origin := "built from ./" + pkg
	if bin != "" {
		origin = "from the release " + a.release.tag + " (" + filepath.Base(pkg) + ")"
	}
	if a.Runner.DryRun {
		if bin != "" {
			a.Runner.Logf("Would install %s %s", target, origin)
		} else {
			a.Runner.Logf("Would build %s from ./%s with the pinned Go %s (go build %s)", target, pkg, goPath,
				strings.Join(gobuild.BuildFlags, " "))
		}
		return true, nil
	}
	if err := a.MaterializeRepoBackedTargetPath(target); err != nil {
		return false, err
	}
	if err := a.EnsureDirectory(filepath.Dir(target)); err != nil {
		return false, err
	}
	var built string
	if bin != "" {
		if built, err = a.releaseCommand(bin, pkg); err != nil {
			return false, err
		}
	} else if pkg == LoomuxPackage && a.cohort.loomux != "" {
		built = a.cohort.loomux // built, and its routing table checked, before anything was written (cohort.go)
	} else {
		staging, err := os.MkdirTemp("", "bootstrap-go-")
		if err != nil {
			return false, err
		}
		defer os.RemoveAll(staging)
		if built, err = a.buildGoBinary(pkg, filepath.Join(staging, filepath.Base(target))); err != nil {
			return false, err
		}
	}
	builtData, err := os.ReadFile(built)
	if err != nil {
		return false, err
	}
	if current, err := os.ReadFile(target); err == nil && isFile(target) && !isLink(target) &&
		bytes.Equal(current, builtData) && executableAccess(target) {
		a.Runner.Logf("%s is current (%s)", target, origin)
		return true, nil
	}
	if lexists(target) {
		if isDir(target) && !isLink(target) {
			err = a.BackupPath(target, false)
		} else {
			err = a.BackupBeforeReplace(target)
		}
		if err != nil {
			return false, err
		}
	}
	a.Runner.Logf("Installing %s %s", target, origin)
	handle, err := os.CreateTemp(filepath.Dir(target), "."+filepath.Base(target)+".")
	if err != nil {
		return false, err
	}
	placed := handle.Name()
	defer os.Remove(placed)
	if _, err := handle.Write(builtData); err != nil {
		handle.Close()
		return false, err
	}
	handle.Close()
	if err := os.Chmod(placed, 0o755); err != nil {
		return false, err
	}
	return true, os.Rename(placed, target)
}

func executableAccess(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode()&0o111 != 0
}
