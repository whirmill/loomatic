package app

// The Pi component (the Python's bootstrap_app/pi.py).

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"

	"github.com/whirmill/loomatic/tools/installer/internal/bsync"
	"github.com/whirmill/loomatic/tools/installer/internal/contracts"
	"github.com/whirmill/loomatic/tools/installer/internal/harness"
	"github.com/whirmill/loomatic/tools/installer/internal/paths"
	"github.com/whirmill/loomatic/tools/installer/internal/picfg"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/runner"
)

type piMerge struct {
	baseline, relative string
	merge              func(current, baseline *py.Object) (*py.Object, error)
}

var piMerges = []piMerge{
	{harness.Pi.SettingsSource, harness.Pi.Settings, picfg.MergeSettings},
	{"dotfiles/pi/.pi/agent/models.json", ".pi/agent/models.json", picfg.MergeModels},
	{"dotfiles/pi/.pi/agent/web-search.json", ".pi/agent/web-search.json",
		func(current, baseline *py.Object) (*py.Object, error) {
			return picfg.MergeWebAccess(current, baseline), nil
		}},
	{picfg.AskUserSource, picfg.AskUserConfig,
		func(current, baseline *py.Object) (*py.Object, error) {
			return picfg.MergeAskUserQuestion(current, baseline), nil
		}},
}

// PiAPIKeys is the Pi API keys of this home, loaded once.
func (a *App) PiAPIKeys() ([]picfg.Secret, error) {
	if a.piAPIKeys == nil {
		keys, err := picfg.LoadAPIKeys(a.Home, a.env())
		if err != nil {
			return nil, err
		}
		a.piAPIKeys = &keys
	}
	return *a.piAPIKeys, nil
}

// PiAuthTarget is ~/.pi/agent/auth.json, refused through a link.
func (a *App) PiAuthTarget() (string, error) {
	target := filepath.Join(a.Home, ".pi/agent/auth.json")
	for _, path := range []string{target, filepath.Dir(target), filepath.Dir(filepath.Dir(target))} {
		if isLink(path) {
			return "", runner.Errorf("Preserving symlinked Pi auth path; use a local regular file before key sync")
		}
	}
	return target, nil
}

// ValidatePiTarget refuses an unmanaged link on the way to target.
func (a *App) ValidatePiTarget(target string) error {
	relative, err := filepath.Rel(a.Home, target)
	if err != nil || relative == ".." || strings.HasPrefix(relative, "../") {
		return &py.Error{Kind: "ValueError", Message: py.ReprString(target) + " is not in the subpath of " +
			py.ReprString(a.Home)}
	}
	current := a.Home
	for _, part := range strings.Split(relative, "/") {
		current = filepath.Join(current, part)
		if isLink(current) && !a.PathResolvesWithinRepo(current) {
			return runner.Errorf("Preserving unmanaged Pi symlink; replace it before sync: %s", current)
		}
	}
	return nil
}

func rglobFiles(root string) []string {
	var files []string
	_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err == nil && path != root && isFile(path) {
			files = append(files, path)
		}
		return nil
	})
	return files
}

// FormerGPUKits is the GPU kits this home still runs on their Python-era helpers (#309): a kit's code directory with
// its receipt and its former lib/gpu.py, while ~/.local/bin/gpu-provider (the Go command the pi-gpu extension now
// runs) is missing. Their pi-gpu package stays (KeepFormerGPUPackage).
func (a *App) FormerGPUKits() []string {
	if isFile(filepath.Join(a.Home, ".local/bin/gpu-provider")) {
		return nil
	}
	var kits []string
	for _, name := range a.Components().Keys() {
		code := filepath.Join(a.Home, ".local/share", name)
		if py.Equal(a.Component(name).Value("kind"), "sync_gpu_kit") && isFile(filepath.Join(code, paths.ReceiptName)) &&
			isFile(filepath.Join(code, "lib/gpu.py")) {
			kits = append(kits, name)
		}
	}
	return kits
}

// KeepFormerGPUPackage is the installed pi-gpu package directory when this Pi sync keeps it as it is ("" otherwise):
// its index.ts is installed and a GPU kit still runs on its Python-era helpers (FormerGPUKits). The new index.ts runs
// ~/.local/bin/gpu-provider, which only the kit's component builds (after Pi, or never without the pinned Go):
// replacing it now would leave /gpu without a kit (stop and down included) on a working kit. The kit's component
// replaces it, with its receipt, once it builds the kit's Go commands; any later Pi sync then syncs it again.
func (a *App) KeepFormerGPUPackage() string {
	pkg := filepath.Join(a.Home, ".pi/agent/packages", filepath.Base(picfg.GPUPackage))
	if !isFile(filepath.Join(pkg, "index.ts")) {
		return ""
	}
	kits := a.FormerGPUKits()
	if len(kits) == 0 {
		return ""
	}
	a.Runner.Log("Keeping the installed Pi package " + pkg + ": a GPU kit still runs on its Python-era helpers (" +
		strings.Join(kits, ", ") + "); " + ExplicitInstall + " --components " + kits[0] +
		" builds its Go commands and replaces the package")
	return pkg
}

// SyncPiComponent syncs Pi's files, merges its settings and synchronizes its API keys.
func (a *App) SyncPiComponent() error {
	kept := a.KeepFormerGPUPackage()
	optional, err := a.OptionalSkills()
	if err != nil {
		return err
	}
	roots, err := picfg.SourceRoots(a.RepoRoot, a.Home, optional)
	if err != nil {
		return err
	}
	for _, root := range roots {
		if kept != "" && (root.Target == kept || strings.HasPrefix(root.Target, kept+string(filepath.Separator))) {
			continue
		}
		switch {
		case root.Directory:
			if isDir(root.Target) && !a.PathResolvesWithinRepo(root.Target) {
				collides := false
				for _, item := range rglobFiles(root.Source) {
					relative, _ := filepath.Rel(root.Source, item)
					target := filepath.Join(root.Target, relative)
					if exists(target) && !a.FilesMatch(item, target) {
						collides = true
						break
					}
				}
				if collides {
					if err := a.BackupDirectoryCopy(root.Target); err != nil {
						return err
					}
				}
			}
			err = a.SyncDirectory(root.Source, root.Target, false, nil)
		case root.Target == filepath.Join(a.Home, harness.Pi.InstalledContract):
			var contract []byte
			if contract, err = contracts.Installed(a.RepoRoot, a.Home, "pi"); err == nil {
				err = a.SyncRendered(contract, root.Target, root.Source, true)
			}
		default:
			err = a.SyncFile(root.Source, root.Target, true)
		}
		if err != nil {
			return err
		}
	}
	for _, merge := range piMerges {
		target := filepath.Join(a.Home, merge.relative)
		if err := a.MaterializeRepoBackedTargetPath(target); err != nil {
			return err
		}
		current, err := picfg.LoadSettings(target)
		if err != nil {
			return err
		}
		baseline, err := picfg.LoadSettings(filepath.Join(a.RepoRoot, merge.baseline))
		if err != nil {
			return err
		}
		value, err := merge.merge(current, baseline)
		if err != nil {
			return err
		}
		if exists(target) && py.Equal(current, value) {
			continue
		}
		a.Runner.Logf("Merging managed Pi defaults into %s", target)
		if a.Runner.DryRun {
			continue
		}
		if exists(target) {
			if err := a.BackupBeforeReplace(target); err != nil {
				return err
			}
		}
		if err := bsync.AtomicWriteBytes(target, []byte(py.MustDumps(value, py.DumpOptions{Indent: 2})+"\n"),
			bsync.Mode(0o600)); err != nil {
			return err
		}
	}
	keys, err := a.PiAPIKeys()
	if err != nil || len(keys) == 0 {
		return err
	}
	target, err := a.PiAuthTarget()
	if err != nil {
		return err
	}
	current, err := picfg.LoadSettings(target)
	if err != nil {
		return err
	}
	value := picfg.MergeAPIKeys(current, keys)
	info, statErr := os.Stat(target)
	if !py.Equal(current, value) || statErr != nil || info.Mode().Perm() != 0o600 {
		if statErr != nil && py.Equal(current, value) {
			return statErr // the Python's target.stat() on a missing file
		}
		a.Runner.Logf("Synchronizing local Pi API credentials into %s", target)
		if !a.Runner.DryRun {
			// One atomic rename; no backup of a secret file.
			return bsync.AtomicWriteBytes(target, []byte(py.MustDumps(value, py.DumpOptions{Indent: 2})+"\n"),
				bsync.Mode(0o600))
		}
	}
	return nil
}

// PiNode is mise's Node, which runs the managed Pi; a real run stops when it is missing.
func (a *App) PiNode() (string, error) {
	node, err := a.MiseNode(nil)
	if err != nil {
		return "", err
	}
	if !isFile(node) && !a.Runner.DryRun {
		return "", runner.Errorf("Pi's Node is missing at %s: %s --components pi installs it (mise install --locked)",
			node, ExplicitInstall)
	}
	return node, nil
}

func (a *App) piBaselinePackages() ([]any, error) {
	settings, err := picfg.LoadSettings(filepath.Join(a.RepoRoot, harness.Pi.SettingsSource))
	if err != nil {
		return nil, err
	}
	if !settings.Has("packages") {
		return nil, &py.Error{Kind: "KeyError", Message: "'packages'"}
	}
	return py.Iter(settings.Value("packages")), nil
}

// InstallPiExtensions installs Pi's pinned npm extensions, then its local packages' dependencies.
func (a *App) InstallPiExtensions() error {
	for _, name := range a.PendingComponents {
		if name == "pi" {
			a.Runner.Log("Not installing Pi's extensions or its local packages' dependencies now: Pi waits on the " +
				"pending packages above")
			return nil
		}
	}
	pi := filepath.Join(a.Home, ".local/bin/pi")
	if !isFile(pi) && !a.Runner.DryRun {
		return runner.Errorf("The managed ~/.local/bin/pi is required to install Pi's pinned extensions")
	}
	node, err := a.PiNode()
	if err != nil {
		return err
	}
	env := []string{"env", "PATH=" + a.NodePathEnv(node), "PI_CODING_AGENT_DIR=" + filepath.Join(a.Home, ".pi/agent")}
	packages, err := a.piBaselinePackages()
	if err != nil {
		return err
	}
	cwd := ""
	if exists(a.Home) {
		cwd = a.Home
	}
	for _, item := range packages {
		source, ok := item.(string)
		if !ok {
			source = py.Str(py.Dict(item).Value("source"))
		}
		if strings.HasPrefix(source, "npm:") {
			if _, err := a.Runner.Run(append(env, pi, "install", source), runner.Options{Cwd: cwd,
				Env: a.env()}); err != nil {
				return err
			}
		}
	}
	return a.InstallLocalPiDependencies()
}

// LocalPiLockfile is a local package of the Pi baseline that ships a package-lock.json.
type LocalPiLockfile struct{ Name, Lockfile string }

// LocalPiLockfiles is the local packages of the Pi baseline with their lockfile.
func (a *App) LocalPiLockfiles() ([]LocalPiLockfile, error) {
	packages, err := a.piBaselinePackages()
	if err != nil {
		return nil, err
	}
	var found []LocalPiLockfile
	for _, item := range packages {
		source, ok := item.(string)
		if !ok {
			source = py.Str(py.Dict(item).Value("source"))
		}
		name := strings.TrimPrefix(source, "./packages/")
		if name == source || name == "" || strings.Contains(name, "/") || name == "." || name == ".." {
			continue
		}
		lockfile := filepath.Join(a.RepoRoot, picfg.PackagesSource, name, "package-lock.json")
		if isFile(lockfile) {
			found = append(found, LocalPiLockfile{name, lockfile})
		}
	}
	return found, nil
}

// InstallLocalPiDependencies runs npm ci for each local package's lockfile with Pi's Node and the npm_before cutoff;
// a stamp of the lockfile and cutoff skips it until either changes.
func (a *App) InstallLocalPiDependencies() error {
	packages, err := a.LocalPiLockfiles()
	if err != nil || len(packages) == 0 {
		return err
	}
	cutoff := a.Component("pi").Value("npm_before")
	if !py.Truthy(cutoff) {
		return runner.Errorf("components.pi.npm_before is required for the lockfiles of local Pi packages")
	}
	node, err := a.PiNode()
	if err != nil {
		return err
	}
	npm, path := filepath.Join(filepath.Dir(node), "npm"), a.NodePathEnv(node)
	for _, item := range packages {
		target := filepath.Join(a.Home, ".pi/agent/packages", item.Name)
		if err := a.ValidatePiTarget(filepath.Join(target, "node_modules")); err != nil {
			return err
		}
		lock, err := os.ReadFile(item.Lockfile)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(append(append(lock, 0), []byte(py.Str(cutoff))...))
		digest := hex.EncodeToString(sum[:])
		stamp := filepath.Join(target, "node_modules", paths.LockStampName)
		if data, err := os.ReadFile(stamp); err == nil && isFile(stamp) && strings.TrimSpace(string(data)) == digest {
			a.Runner.Logf("Pi package %s: dependencies match its lockfile", item.Name)
			continue
		}
		cwd := ""
		if isDir(target) {
			cwd = target
		}
		if _, err := a.Runner.Run([]string{"env", "PATH=" + path, npm, "ci", "--omit=dev", "--omit=peer",
			"--ignore-scripts", "--no-audit", "--no-fund", "--before", py.Str(cutoff)},
			runner.Options{Cwd: cwd, Env: a.env()}); err != nil {
			return err
		}
		if !a.Runner.DryRun {
			if err := bsync.AtomicWriteBytes(stamp, []byte(digest+"\n"), bsync.Mode(0o644)); err != nil {
				return err
			}
		}
	}
	return nil
}

// ReportSkippedLocalPiDependencies is the configuration-only line for the skipped npm ci.
func (a *App) ReportSkippedLocalPiDependencies() error {
	packages, err := a.LocalPiLockfiles()
	if err != nil || len(packages) == 0 {
		return err
	}
	var names []string
	for _, item := range packages {
		names = append(names, item.Name)
	}
	a.Runner.Logf("%s skipped npm ci for local Pi packages (%s); pi-render draws plain text until it runs: %s "+
		"--components pi", ConfigurationOnly, strings.Join(names, ", "), ExplicitInstall)
	return nil
}
