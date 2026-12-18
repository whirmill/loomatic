package app

// The go sync roots (the Go port, #303): a component's command built from the repository with the pinned Go (the
// Python's bootstrap_app/gobuild.py). Every install builds it with installer/mise.toml's go by its resolved path,
// never the go on PATH, then places the binary as a managed real file.

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"

	"github.com/whirmill/loomatic/installer/internal/gobuild"
	"github.com/whirmill/loomatic/installer/internal/manifest"
	"github.com/whirmill/loomatic/installer/internal/pkglists"
	"github.com/whirmill/loomatic/installer/internal/py"
	"github.com/whirmill/loomatic/installer/internal/runner"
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
}

func (a *App) goState() *goState { return &a.goModules }

// PrefetchGoModules is the explicit install's package step for the go key: go mod download into the module cache.
func (a *App) PrefetchGoModules() error {
	if !isFile(filepath.Join(a.RepoRoot, "go.mod")) {
		return nil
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

// GoUnready is those of components with a go sync root that the home does not have and whose Go commands this run
// cannot build (GoReady, decided now): they bring the home nothing, not even their optional skills (OptionalSkills,
// SkillDependents). One the home has keeps its skill, as it keeps its former command. Ask once readiness is known: at
// any point of a configuration-only run, after the package step of an explicit one.
func (a *App) GoUnready(components []string) (map[string]bool, error) {
	unready := map[string]bool{}
	for _, name := range components {
		config, ok := a.Components().Value(name).(*py.Object)
		if !ok || len(a.GoSyncRoots(config)) == 0 || a.HasComponent(name) {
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

// GoReady reports component name's Go commands can be built now, decided once per run per component.
func (a *App) GoReady(name string) (bool, error) {
	if ready, ok := a.GoReadyDecided[name]; ok {
		return ready, nil
	}
	ready, err := a.goReadyNow(name)
	if err != nil {
		return false, err
	}
	a.GoReadyDecided[name] = ready
	if !ready {
		a.StoppedComponents[name] = true
	}
	return ready, nil
}

func (a *App) goReadyNow(name string) (bool, error) {
	if a.Runner.DryRun {
		return true, nil
	}
	goPath, err := a.MiseGo()
	if err != nil {
		return false, err
	}
	if executable(goPath) {
		return a.GoModulesReady(name, goPath), nil
	}
	version := filepath.Base(filepath.Dir(filepath.Dir(goPath)))
	if a.SkipDependencyInstall {
		a.Runner.Logf("%s %s not synced: its Go commands build with the pinned Go %s (installer/mise.toml), which is "+
			"not at %s; an explicit install puts it there: %s --components %s", ConfigurationOnly, name, version, goPath,
			ExplicitInstall, name)
		return false, nil
	}
	for _, pending := range a.PendingComponents {
		if pending == name {
			a.Runner.Logf("Not syncing %s now: its Go commands wait on the pending packages above", name)
			return false, nil
		}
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
		prefix := "Not syncing " + name
		if a.SkipDependencyInstall {
			prefix = ConfigurationOnly + " " + name + " not synced"
		}
		a.Runner.Logf("%s: the Go modules go.sum pins are not all in the module cache, and this sync downloads nothing; "+
			"an explicit install downloads them: %s --components %s", prefix, ExplicitInstall, name)
	}
	return *state.cached
}

// SyncGoRoot builds and installs a go sync root of component name.
func (a *App) SyncGoRoot(name, source, target string) error {
	_, err := a.InstallGoBinary(name, source, target)
	return err
}

// InstallGoBinary builds the command package of component with the pinned Go and places it at target as a managed
// real file; false when the component is stopped (nothing built).
func (a *App) InstallGoBinary(component, pkg, target string) (bool, error) {
	ready, err := a.GoReady(component)
	if err != nil || !ready {
		return false, err
	}
	goPath, err := a.MiseGo()
	if err != nil {
		return false, err
	}
	if a.Runner.DryRun {
		a.Runner.Logf("Would build %s from ./%s with the pinned Go %s (go build %s)", target, pkg, goPath,
			strings.Join(gobuild.BuildFlags, " "))
		return true, nil
	}
	if err := a.MaterializeRepoBackedTargetPath(target); err != nil {
		return false, err
	}
	if err := a.EnsureDirectory(filepath.Dir(target)); err != nil {
		return false, err
	}
	staging, err := os.MkdirTemp("", "bootstrap-go-")
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(staging)
	built, err := gobuild.BuildBinary(goPath, a.RepoRoot, pkg, filepath.Join(staging, filepath.Base(target)),
		a.env(), a.Runner.Run)
	if err != nil {
		var buildError *gobuild.Error
		if as(err, &buildError) {
			return false, runner.Errorf("%s", buildError.Message)
		}
		return false, err
	}
	builtData, err := os.ReadFile(built)
	if err != nil {
		return false, err
	}
	if current, err := os.ReadFile(target); err == nil && isFile(target) && !isLink(target) &&
		bytes.Equal(current, builtData) && executableAccess(target) {
		a.Runner.Logf("%s is current (built from ./%s)", target, pkg)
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
	a.Runner.Logf("Installing %s built from ./%s", target, pkg)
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
