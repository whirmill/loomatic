package app

// Component sync, custom kinds, Herdr plugins and Rex agent setup (the Python's bootstrap_app/components.py).

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/whirmill/loomatic/tools/installer/internal/antigravitycfg"
	"github.com/whirmill/loomatic/tools/installer/internal/bsync"
	"github.com/whirmill/loomatic/tools/installer/internal/claudecfg"
	"github.com/whirmill/loomatic/tools/installer/internal/contracts"
	"github.com/whirmill/loomatic/tools/installer/internal/engramcfg"
	"github.com/whirmill/loomatic/tools/installer/internal/gpukit"
	"github.com/whirmill/loomatic/tools/installer/internal/harness"
	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
	"github.com/whirmill/loomatic/tools/installer/internal/herdragents"
	"github.com/whirmill/loomatic/tools/installer/internal/manifest"
	"github.com/whirmill/loomatic/tools/installer/internal/orchestrationcfg"
	"github.com/whirmill/loomatic/tools/installer/internal/picfg"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/rexagents"
	"github.com/whirmill/loomatic/tools/installer/internal/runner"
	"github.com/whirmill/loomatic/tools/installer/internal/skills"
	"github.com/whirmill/loomatic/tools/installer/internal/worktrunkcfg"
)

// CustomKind is a component kind that syncs more than its sync_roots.
type CustomKind struct {
	Installer string // the package that renders its files
	Style     string // codex, pi, managed or kit
	Label     string
	Preflight bool
	Skills    bool
	Contract  bool // renders a root contract: doctor checks the profile first
	// GoFirst builds the component's go sync roots before its own files, once its preflight plan passed: files that run
	// a Go command are written only once the command is built (a failed build leaves them as they were).
	GoFirst bool
	// plan is a managed kind's planner.
	plan func(a *App, preflight bool) ([]hconfig.Write, error)
	// notes is a managed kind's billing notes.
	notes func(repo, home string) ([]string, error)
}

// CustomKinds is the custom kinds by manifest kind.
var CustomKinds = map[string]*CustomKind{
	"sync_codex": {Installer: "tools/installer/internal/codexcfg", Style: "codex"},
	"sync_pi":    {Installer: "tools/installer/internal/picfg", Style: "pi"},
	"sync_claude": {Installer: "tools/installer/internal/claudecfg", Style: "managed", Label: "Claude", Preflight: true,
		Skills: true, plan: func(a *App, preflight bool) ([]hconfig.Write, error) {
			optional, err := a.OptionalSkills()
			if err != nil {
				return nil, err
			}
			return claudecfg.Plan(a.RepoRoot, a.Home, optional, a.Lookup, a.claudeProbe(preflight),
				!preflight && !a.Runner.DryRun)
		}, notes: claudecfg.BillingNotes},
	"sync_antigravity": {Installer: "tools/installer/internal/antigravitycfg", Style: "managed", Label: "Antigravity", Preflight: true,
		Skills: true, Contract: true, plan: func(a *App, preflight bool) ([]hconfig.Write, error) {
			optional, err := a.OptionalSkills()
			if err != nil {
				return nil, err
			}
			return antigravitycfg.Plan(a.RepoRoot, a.Home, preflight, optional)
		}, notes: antigravitycfg.BillingNotes},
	// Engram builds loomem before writing its hook lines (GoFirst), which then run it.
	"sync_engram": {Installer: "tools/installer/internal/engramcfg", Style: "managed", Label: "Engram", Preflight: true,
		GoFirst: true, plan: func(a *App, preflight bool) ([]hconfig.Write, error) {
			return engramcfg.Plan(a.RepoRoot, a.Home, preflight)
		}},
	"sync_worktrunk": {Installer: "tools/installer/internal/worktrunkcfg", Style: "managed", Label: "Worktrunk", Preflight: true,
		plan: func(a *App, preflight bool) ([]hconfig.Write, error) {
			return worktrunkcfg.Plan(a.RepoRoot, a.Home, preflight)
		}},
	"sync_orchestration": {Installer: "tools/installer/internal/orchestrationcfg", Style: "managed", Label: "Orchestration",
		Preflight: true, plan: func(a *App, preflight bool) ([]hconfig.Write, error) {
			return orchestrationcfg.Plan(a.RepoRoot, a.Home, preflight)
		}},
	"sync_gpu_kit": {Installer: "tools/installer/internal/gpukit", Style: "kit", Label: "GPU kit"},
}

// RetireUnselectedSkills retires the harness's exact managed copy of an optional skill whose component is not
// installed; an edited copy stays and is reported.
func (a *App) RetireUnselectedSkills(component string) error {
	optional, err := a.OptionalSkills()
	if err != nil {
		return err
	}
	exact, modified, err := skills.UnselectedCopies(a.RepoRoot, a.Home, component, optional)
	if err != nil {
		return err
	}
	for _, path := range modified {
		a.Runner.Logf("Preserving modified optional skill %s; its component is not installed", path)
	}
	for _, path := range exact {
		a.Runner.Logf("Retiring optional skill %s (its component is not installed) into bootstrap backup", path)
		if err := a.BackupPath(path, false); err != nil {
			return err
		}
	}
	return nil
}

// claudeProbe is whether the Claude plan may run installed programs: only a sync that writes the account's own home does.
func (a *App) claudeProbe(preflight bool) claudecfg.Probe {
	switch {
	case !a.IsAccountHome():
		return claudecfg.ProbeNever
	case preflight || a.Runner.DryRun:
		return claudecfg.ProbeHeld
	}
	return claudecfg.ProbeRun
}

// IsAccountHome reports the home is this account's own (the password database's), which a live server belongs to.
func (a *App) IsAccountHome() bool {
	return a.userHome != "" && skills.Resolve(a.Home) == skills.Resolve(a.userHome)
}

// LinkHerdrPlugins registers the synced Herdr plugins; only Herdr's running server can, and setup never starts one.
func (a *App) LinkHerdrPlugins() error {
	for _, relative := range HerdrPlugins {
		link := []string{"herdr", "plugin", "link", filepath.Join(a.Home, relative)}
		later := strings.Join(link, " ")
		if !a.IsAccountHome() || a.Which("herdr") == "" {
			a.Runner.Logf("Link the Herdr plugin from that home's Herdr: %s", later)
			continue
		}
		result, err := a.Runner.Run(link, runner.Options{NoCheck: true, Capture: true, Probe: true, Env: a.env()})
		if err != nil {
			return err
		}
		if result.ReturnCode != 0 {
			a.Runner.Logf("Herdr server not reachable; link the plugin later: %s", later)
		}
	}
	return nil
}

// osErrorDetail is an OSError's strerror (a command that could not start), else the error's text.
func osErrorDetail(err error) string {
	var program *runner.Program
	if errors.As(err, &program) {
		text := program.Error()
		if _, detail, ok := strings.Cut(text, "] "); ok {
			text, _, _ = strings.Cut(detail, ": '")
		}
		return text
	}
	var pathError *os.PathError
	if errors.As(err, &pathError) {
		var errno syscall.Errno
		if errors.As(pathError.Err, &errno) {
			return py.Strerror(errno)
		}
		return pathError.Err.Error()
	}
	return err.Error()
}

var dryRunOff = false

// SetupHerdrAgents installs Herdr's integration for each harness set up in the home that lacks a current one.
func (a *App) SetupHerdrAgents() error {
	if switched := herdragents.Disabled(a.Lookup); switched != "" {
		a.Runner.Logf("Herdr agent setup skipped: %s", switched)
		return nil
	}
	herdr := herdragents.CLI(a.Lookup)
	if herdr == "" {
		a.Runner.Log("Herdr agent setup skipped: herdr is not on PATH")
		return nil
	}
	env := herdragents.Environment(a.Home, a.env())
	status, err := a.Runner.Run(herdragents.Command(herdr, "status"), runner.Options{NoCheck: true, Capture: true,
		DryRun: &dryRunOff, Probe: true, Env: env})
	if err != nil {
		a.Runner.Logf("Warning: herdr integration status could not start (%s); check it by hand: herdr integration "+
			"status", osErrorDetail(err))
		return nil
	}
	if status.ReturnCode != 0 {
		a.Runner.Logf("Warning: herdr integration status failed (exit %d); check it by hand: herdr integration status",
			status.ReturnCode)
		return nil
	}
	targets := herdragents.Wanted(a.Home, status.Stdout)
	if len(targets) == 0 {
		a.Runner.Log("Herdr agent setup: nothing to do (each harness here has Herdr's current integration)")
		return nil
	}
	var reruns []string
	for _, target := range targets {
		reruns = append(reruns, "herdr integration install "+target)
	}
	rerun := strings.Join(reruns, "; ")
	if err := herdragents.CheckTargets(a.Home, targets); err != nil {
		a.Runner.Logf("Warning: herdr integration install not run: %v; then run it by hand: %s", err, rerun)
		return nil
	}
	if a.Runner.DryRun {
		a.Runner.Logf("Herdr agent setup (dry run): would install %s", strings.Join(targets, ", "))
		return nil
	}
	var installed, failed []string
	for _, target := range targets {
		result, err := a.Runner.Run(herdragents.Command(herdr, "install", target), runner.Options{NoCheck: true,
			Capture: true, Probe: true, Env: env})
		if err != nil || result.ReturnCode != 0 {
			failed = append(failed, target)
		} else {
			installed = append(installed, target)
		}
	}
	if len(installed) > 0 {
		extra := ""
		if slices.Contains(installed, "codex") {
			extra = "; Codex asks once to review the new hook, and approving it is yours"
		}
		a.Runner.Logf("Herdr agent setup: installed %s%s", strings.Join(installed, ", "), extra)
	}
	if len(failed) > 0 {
		var commands []string
		for _, target := range failed {
			commands = append(commands, "herdr integration install "+target)
		}
		a.Runner.Logf("Warning: herdr integration install failed for %s; run it by hand: %s", strings.Join(failed, ", "),
			strings.Join(commands, "; "))
	}
	return nil
}

// SetupRexAgents installs Rex's skill and SessionStart hooks for Claude Code, Codex and Pi with rex skill setup.
func (a *App) SetupRexAgents() error {
	if switched := rexagents.Disabled(a.Lookup); switched != "" {
		a.Runner.Logf("Rex agent setup skipped: %s", switched)
		return nil
	}
	rex := rexagents.CLI(a.Home, a.Lookup)
	if rex == "" {
		a.Runner.Logf("Rex agent setup skipped: no Rex CLI at %s or $REX_BIN_DIR/rex", filepath.Join(a.Home,
			rexagents.Shim))
		return nil
	}
	rerun := "rex skill setup --agent claude --agent codex --agent pi --session-naming=false"
	if err := rexagents.CheckTargets(a.Home); err != nil {
		a.Runner.Logf("Warning: rex skill setup not run: %v; then run it by hand: %s", err, rerun)
		return nil
	}
	result, err := a.Runner.Run(rexagents.Command(rex, a.Runner.DryRun), runner.Options{NoCheck: true, Capture: true,
		DryRun: &dryRunOff, Probe: true, Env: rexagents.Environment(a.Home, a.env())})
	if err != nil {
		a.Runner.Logf("Warning: rex skill setup could not start (%s); run it by hand: %s", osErrorDetail(err), rerun)
		return nil
	}
	reason := ""
	if lines := contracts.SplitLines(strings.TrimSpace(result.Stderr)); len(lines) > 0 {
		reason = ": " + lines[0]
	}
	switch {
	case result.ReturnCode == rexagents.Missing:
		a.Runner.Logf("Rex agent setup skipped: Rex is not installed%s", reason)
	case result.ReturnCode == runner.ProbeTimedOut:
		a.Runner.Logf("Warning: rex skill setup timed out; run it by hand: %s", rerun)
	case result.ReturnCode != 0:
		a.Runner.Logf("Warning: rex skill setup failed (exit %d)%s; run it by hand: %s", result.ReturnCode, reason, rerun)
	default:
		summary, err := rexagents.Summary(result.Stdout)
		if err != nil {
			a.Runner.Logf("Warning: %v; check with rex skill status", err)
		} else {
			a.Runner.Log(summary)
		}
	}
	return nil
}

// dependencySeeds is the file a dependencies-kind component seeds where the user has none, on every sync of a home that
// has the component (kubernetes-azure: kdash's theme, #610).
var dependencySeeds = map[string]struct {
	write      func(*App) error
	file, what string // the file; what the configuration-only line says it syncs
}{
	"kubernetes-azure": {(*App).SeedKdashTheme, "kdash's theme", "kdash's theme where kdash has no config"},
}

// SyncComponent syncs one component and writes its installed marker.
func (a *App) SyncComponent(name string) error {
	if err := a.SyncComponentFiles(name); err != nil {
		return err
	}
	config := a.Component(name)
	if a.StoppedComponents[name] { // nothing but Go commands, which could not be built (GoReady)
		return nil
	}
	if !py.Equal(config.Value("kind"), "dependencies") {
		return a.WriteInstalledMarker(name, config)
	}
	return nil
}

// WriteInstalledMarker writes the opt-in marker once the component is installed.
func (a *App) WriteInstalledMarker(name string, config *py.Object) error {
	marker := py.Text(config.Value("installed_marker"))
	if marker == "" || a.Runner.DryRun {
		return nil
	}
	if slices.Contains(a.WithheldComponents, name) {
		a.Runner.Logf("%s: not marked installed, its package step is pending (see the PENDING line)", name)
		return nil
	}
	target := ExpandUserPath(marker, a.Home)
	content := []byte(name + " installed by loomatic bootstrap\n")
	if current, err := os.ReadFile(target); err == nil && !isLink(target) && bytes.Equal(current, content) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o777); err != nil {
		return err
	}
	return bsync.AtomicWriteBytes(target, content, bsync.Mode(0o644))
}

// SyncComponentFiles syncs a component's files by its kind.
func (a *App) SyncComponentFiles(name string) error {
	config := a.Component(name)
	if skills.Target(name) != "" {
		if err := a.RetireUnselectedSkills(name); err != nil {
			return err
		}
	}
	if name == "git" {
		if err := a.SeedGitconfigLocalFromExisting(); err != nil {
			return err
		}
	}
	kind := py.Str(config.Value("kind"))
	if kind == "dependencies" && a.SkipDependencyInstall && !a.HasComponent(name) {
		// Configuration only, a dependencies component the home does not have installs nothing, its Go commands
		// included (EffectiveComponents): no readiness to decide.
		a.Runner.Logf("%s syncs no files; its packages are skipped on a configuration-only run", name)
		return nil
	}
	// A component that is nothing but its Go commands (GoOnly: discord) syncs nothing without the pinned Go to build
	// them. Any other component with go sync roots syncs its other files as usual and skips only its Go commands, each
	// keeping its former file (InstallGoBinary checks GoReady).
	if a.GoOnly(name) {
		ready, err := a.GoReady(name)
		if err != nil || !ready {
			return err
		}
	}
	switch kind {
	case "sync":
		pluginsChanged := name == "zsh" && !a.FilesMatch(filepath.Join(a.RepoRoot, "dotfiles/zsh/.zsh_plugins.txt"),
			filepath.Join(a.Home, ".zsh_plugins.txt"))
		for _, root := range a.SyncRootsForPlatform(config) {
			source := filepath.Join(a.RepoRoot, py.Str(root.Value("source")))
			target := strings.ReplaceAll(py.Str(root.Value("target")), "~", a.Home)
			var err error
			switch py.Str(root.Value("type")) {
			case "file":
				err = a.SyncFile(source, target, py.Truthy(root.Value("backup")))
			case manifest.GoSyncRoot:
				err = a.SyncGoRoot(name, py.Str(root.Value("source")), target, a.homePaths(manifest.GoLinks(root)))
			default:
				exclude, _ := py.StringList(py.GetOr(root, "exclude", []any{}))
				err = a.SyncDirectory(source, target, py.Truthy(root.Value("delete")), exclude)
			}
			if err != nil {
				return err
			}
		}
		switch name {
		case "zsh":
			return a.RefreshAntidoteStatic(pluginsChanged)
		case "herdr":
			if err := a.LinkHerdrPlugins(); err != nil {
				return err
			}
			return a.SetupHerdrAgents()
		case "rex":
			return a.SetupRexAgents()
		}
		return nil
	case "dependencies":
		// Its only files are its Go commands, built on every sync (code arrives with every merge).
		if err := a.SyncGoRoots(name, config); err != nil {
			return err
		}
		seed, seeds := dependencySeeds[name]
		if seeds && slices.Contains(a.WithheldComponents, name) {
			// Its package step is pending on a home that does not have it: neither marked nor seeded (the next
			// install that runs its packages seeds it).
			a.Runner.Logf("%s: %s not seeded, its package step is pending (see the PENDING line)", name, seed.file)
		} else if seeds {
			if err := seed.write(a); err != nil {
				return err
			}
		}
		if a.SkipDependencyInstall {
			files := "syncs no files"
			if len(a.GoSyncRoots(config)) > 0 {
				files = "builds only its Go commands"
			} else if seeds {
				files = "syncs only " + seed.what
			}
			a.Runner.Logf("%s %s; its packages are skipped on a configuration-only run", name, files)
			return nil
		}
		// Its marker is written once its packages are (skipped above without them).
		return a.WriteInstalledMarker(name, config)
	}
	if custom, ok := CustomKinds[kind]; ok {
		if custom.Style == "kit" {
			// A GPU kit's Go commands first: its plan renders the Pi models with the loomgpu they install.
			if err := a.SyncGoRoots(name, config); err != nil {
				return err
			}
			return a.SyncCustomComponent(custom, name)
		}
		if custom.GoFirst {
			if _, err := custom.plan(a, true); err != nil {
				return asBootstrap(err)
			}
			if err := a.SyncGoRoots(name, config); err != nil {
				return err
			}
			return a.SyncCustomComponent(custom, name)
		}
		if err := a.SyncCustomComponent(custom, name); err != nil {
			return err
		}
		// Then the Go commands it declares (go sync roots): its own files are synced before them.
		return a.SyncGoRoots(name, config)
	}
	return runner.Errorf("Unsupported component kind for %s: %s", name, kind)
}

// GPUModels renders a kit's Pi models on a sync with the loomgpu its go sync root installed (a variable for
// tests).
var GPUModels = func(a *App) gpukit.ModelsFunc {
	return gpukit.GoModels(filepath.Join(a.Home, ".local/bin/loomgpu"), a.env())
}

func (a *App) gpuSpec() (*gpukit.Spec, error) { return gpukit.LoadSpec(a.RepoRoot) }

// SyncCustomComponent syncs a custom kind.
func (a *App) SyncCustomComponent(custom *CustomKind, name string) error {
	switch custom.Style {
	case "codex":
		return a.SyncCodexComponent()
	case "pi":
		return a.SyncPiComponent()
	case "managed":
		writes, err := custom.plan(a, false)
		if err != nil {
			return asBootstrap(err)
		}
		for _, item := range writes {
			a.Runner.Logf("Syncing managed %s file %s", custom.Label, item.Path)
			if a.Runner.DryRun {
				continue
			}
			if exists(item.Path) {
				if err := a.BackupBeforeReplace(item.Path); err != nil {
					return err
				}
			}
			if err := bsync.AtomicWriteBytes(item.Path, item.Content, bsync.Mode(item.Mode)); err != nil {
				return err
			}
		}
		if custom.notes != nil {
			notes, err := custom.notes(a.RepoRoot, a.Home)
			if err != nil {
				return asBootstrap(err)
			}
			for _, note := range notes {
				a.Runner.Log(note)
			}
		}
		return nil
	}
	spec, err := a.gpuSpec()
	if err != nil {
		return err
	}
	var models gpukit.ModelsFunc
	if a.Runner.DryRun {
		// Nothing is built on a dry run: the plan leaves the Pi models out and says what the sync renders.
		entry, err := spec.Kit(name)
		if err != nil {
			return asBootstrap(err)
		}
		agent, err := gpukit.AgentDir(a.Home, a.Lookup)
		if err != nil {
			return asBootstrap(err)
		}
		a.Runner.Logf("Would render the %s provider's Pi models with %s provider pi-models and merge them into %s",
			py.Str(entry.Value("provider")), filepath.Join(a.Home, ".local/bin/loomgpu"),
			filepath.Join(agent, "models.json"))
	} else {
		models = GPUModels(a)
	}
	writes, err := spec.Plan(a.RepoRoot, a.Home, name, a.env(), models)
	if err != nil {
		return asBootstrap(err)
	}
	label, _ := spec.Label(name)
	for _, item := range writes {
		verb := "Syncing"
		if item.Remove {
			verb = "Removing"
		}
		a.Runner.Logf("%s %s file %s", verb, label, item.Path)
	}
	if !a.Runner.DryRun {
		return asBootstrap(spec.Apply(writes, name))
	}
	return nil
}

// asBootstrap is a refusal raised out of the install as the Python's unhandled ValueError would be: its text, as a
// BootstrapError the command line reports.
func asBootstrap(err error) error {
	if err == nil {
		return nil
	}
	var bootstrap *runner.BootstrapError
	if errors.As(err, &bootstrap) {
		return err
	}
	return &ValueError{err.Error()}
}

// ValueError is a planner's refusal (the Python's ValueError, which the doctor reports and an install stops on).
type ValueError struct{ Message string }

func (e *ValueError) Error() string { return e.Message }

// CustomComponentProblems is what doctor reports for a custom component.
func (a *App) CustomComponentProblems(custom *CustomKind, name string) []string {
	switch custom.Style {
	case "codex":
		required := []string{filepath.Join(a.RepoRoot, "skills"), filepath.Join(a.RepoRoot, harness.Codex.Contract),
			filepath.Join(a.RepoRoot, "skills/selection.toml"),
			filepath.Join(a.RepoRoot, "dotfiles/codex/.codex/config.local.example.toml"),
			filepath.Join(a.RepoRoot, "dotfiles/codex/.codex/rules/default.rules")}
		var missing []string
		for _, source := range required {
			if !exists(source) {
				missing = append(missing, source)
			}
		}
		if err := a.CheckContractProfile(); err != nil {
			missing = append(missing, err.Error())
		}
		return missing
	case "pi":
		if err := a.CheckPiComponent(); err != nil {
			return []string{err.Error()}
		}
		return nil
	}
	var err error
	if custom.Contract {
		err = a.CheckContractProfile()
	}
	if err == nil {
		if custom.Style == "kit" {
			var spec *gpukit.Spec
			if spec, err = a.gpuSpec(); err == nil {
				_, err = spec.Plan(a.RepoRoot, a.Home, name, a.env(), nil) // the Pi models: the sync's
			}
		} else {
			_, err = custom.plan(a, custom.Preflight)
		}
	}
	if err != nil {
		return []string{err.Error()}
	}
	return nil
}

// CheckContractProfile checks the profile the root contracts render with: the overlay's when it brings one, else the
// home's.
func (a *App) CheckContractProfile() error {
	if a.Overlay != nil {
		for _, item := range a.Overlay.Files {
			if item.Target == filepath.Join(a.Home, contracts.ProfilePath) {
				return nil
			}
		}
	}
	_, err := contracts.HomeProfile(a.Home)
	return err
}

// CheckPiComponent is the Pi component's preflight.
func (a *App) CheckPiComponent() error {
	if err := a.CheckContractProfile(); err != nil {
		return err
	}
	optional, err := a.OptionalSkills()
	if err != nil {
		return err
	}
	roots, err := picfg.SourceRoots(a.RepoRoot, a.Home, optional)
	if err != nil {
		return err
	}
	for _, root := range roots {
		if !exists(root.Source) {
			return runner.Errorf("Missing Pi source: %s", root.Source)
		}
		if err := a.ValidatePiTarget(root.Target); err != nil {
			return err
		}
	}
	for _, merge := range piMerges {
		target := filepath.Join(a.Home, merge.relative)
		if err := a.ValidatePiTarget(target); err != nil {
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
		if _, err := merge.merge(current, baseline); err != nil {
			return err
		}
	}
	keys, err := a.PiAPIKeys()
	if err != nil {
		return err
	}
	if len(keys) > 0 {
		target, err := a.PiAuthTarget()
		if err != nil {
			return err
		}
		if _, err := picfg.LoadSettings(target); err != nil {
			return err
		}
	}
	return nil
}
