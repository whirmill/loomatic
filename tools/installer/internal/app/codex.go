package app

// The Codex component: runtime skills, config and the app-server daemon (the Python's bootstrap_app/codex.py).

import (
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/whirmill/loomatic/tools/installer/internal/bsync"
	"github.com/whirmill/loomatic/tools/installer/internal/codexcfg"
	"github.com/whirmill/loomatic/tools/installer/internal/contracts"
	"github.com/whirmill/loomatic/tools/installer/internal/paths"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/runner"
	"github.com/whirmill/loomatic/tools/installer/internal/skills"
)

// CodexMiseKey is the Codex CLI's installer/mise.toml key: its version is the Codex pin.
const CodexMiseKey = "aqua:openai/codex"

// ValidReceiptName reports a single non-empty direct-child name.
func ValidReceiptName(value any) bool {
	text, ok := value.(string)
	return ok && text != "" && text != "." && text != ".." && text != paths.ReceiptName &&
		!strings.ContainsAny(text, "/\\\x00")
}

// ManagedReceiptNames is the names a managed-skill receipt claims; malformed shapes and entries are ignored.
func ManagedReceiptNames(payload any) map[string]bool {
	names := map[string]bool{}
	object, ok := payload.(*py.Object)
	if !ok {
		return names
	}
	list, ok := py.GetOr(object, "managed_skill_dirs", []any{}).([]any)
	if !ok {
		return names
	}
	for _, name := range list {
		if ValidReceiptName(name) {
			names[name.(string)] = true
		}
	}
	return names
}

// LoadManagedCodexSkills is the names the receipt at statePath claims (none when unreadable).
func (a *App) LoadManagedCodexSkills(statePath string) map[string]bool {
	if !isFile(statePath) {
		return map[string]bool{}
	}
	data, err := os.ReadFile(statePath)
	if err != nil {
		return map[string]bool{}
	}
	payload, err := py.Loads(string(data))
	if err != nil {
		return map[string]bool{}
	}
	object, ok := payload.(*py.Object)
	if !ok {
		return map[string]bool{}
	}
	if _, ok := py.GetOr(object, "managed_skill_dirs", []any{}).([]any); !ok {
		return map[string]bool{}
	}
	return ManagedReceiptNames(payload)
}

// WriteJSONFile writes payload (indent 2, sorted keys) atomically; nothing on a dry run.
func (a *App) WriteJSONFile(path string, payload *py.Object) error {
	if a.Runner.DryRun {
		return nil
	}
	return bsync.AtomicWriteBytes(path, []byte(py.MustDumps(payload, py.DumpOptions{Indent: 2, SortKeys: true})+"\n"),
		nil)
}

// SyncCodexSkills mirrors the selected shared skills into ~/.codex/skills.
func (a *App) SyncCodexSkills() error {
	optional, err := a.OptionalSkills()
	if err != nil {
		return err
	}
	sources, err := a.codexSources.SelectedSkillDirs(optional)
	if err != nil {
		return err
	}
	return a.SyncManagedSkillDirs(filepath.Join(a.Home, ".codex/skills"), sources)
}

// SyncManagedSkillDirs mirrors skillSources into targetBase and records them in its receipt.
func (a *App) SyncManagedSkillDirs(targetBase string, skillSources []string) error {
	if err := a.EnsureDirectory(targetBase); err != nil {
		return err
	}
	statePath := filepath.Join(targetBase, paths.ReceiptName)
	desired := map[string]bool{}
	for _, source := range skillSources {
		desired[filepath.Base(source)] = true
	}
	previous := a.LoadManagedCodexSkills(statePath)
	selection, err := skills.Load(a.RepoRoot)
	if err != nil {
		return err
	}
	kept := map[string]bool{}
	var stale []string
	for name := range previous {
		if !desired[name] {
			stale = append(stale, name)
		}
	}
	sort.Strings(stale)
	for _, name := range stale {
		stalePath := filepath.Join(targetBase, name)
		if !lexists(stalePath) {
			continue
		}
		source := filepath.Join(a.RepoRoot, "skills", name)
		if slices.ContainsFunc(selection.Optional, func(skill skills.Skill) bool { return skill.Name == name }) && isDir(source) {
			assembled, err := skills.Assembled(a.RepoRoot, name)
			if err != nil {
				return err
			}
			files := map[string]string{}
			for _, pair := range assembled {
				files[pair[0]] = pair[1]
			}
			if skills.ExactCopy(a.Home, stalePath, files) {
				a.Runner.Logf("Retiring optional skill %s (its component is not installed) into bootstrap backup",
					stalePath)
				if err := a.BackupPath(stalePath, false); err != nil {
					return err
				}
			} else {
				a.Runner.Logf("Preserving modified optional skill %s; its component is not installed", stalePath)
				kept[name] = true
			}
			continue
		}
		a.Runner.Logf("Removing stale managed Codex skill %s", stalePath)
		if a.Runner.DryRun {
			continue
		}
		if isDir(stalePath) && !isLink(stalePath) {
			err = os.RemoveAll(stalePath)
		} else {
			err = os.Remove(stalePath)
		}
		if err != nil {
			return err
		}
	}
	if len(skillSources) == 0 {
		return nil
	}
	staging, err := os.MkdirTemp("", "loomatic-codex-skills-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	for _, source := range skillSources {
		if err := a.mirrorSkillDir(targetBase, source, selection, staging); err != nil {
			return err
		}
	}
	var names []any
	var sorted []string
	for name := range desired {
		sorted = append(sorted, name)
	}
	for name := range kept {
		if !desired[name] {
			sorted = append(sorted, name)
		}
	}
	sort.Strings(sorted)
	for _, name := range sorted {
		names = append(names, name)
	}
	if names == nil {
		names = []any{}
	}
	return a.WriteJSONFile(statePath, py.NewObject().Set("managed_skill_dirs", names))
}

func (a *App) mirrorSkillDir(targetBase, sourceDir string, selection *skills.Selection, staging string) error {
	targetDir := filepath.Join(targetBase, filepath.Base(sourceDir))
	if isLink(targetDir) {
		resolved, err := filepath.EvalSymlinks(targetDir)
		if err != nil {
			a.Runner.Logf("Keeping broken skill symlink %s", targetDir)
			return nil
		}
		if resolved != skills.Resolve(sourceDir) {
			a.Runner.Logf("Keeping unmanaged skill symlink %s", targetDir)
			return nil
		}
		a.Runner.Logf("Expanding repo-backed skill symlink %s", targetDir)
		if !a.Runner.DryRun {
			if err := os.Remove(targetDir); err != nil {
				return err
			}
		}
	}
	tree := sourceDir
	if len(selection.Sources[filepath.Base(sourceDir)]) > 0 {
		tree = filepath.Join(staging, filepath.Base(sourceDir))
		assembled, err := skills.Assembled(a.RepoRoot, filepath.Base(sourceDir))
		if err != nil {
			return err
		}
		for _, pair := range assembled {
			destination := filepath.Join(tree, pair[0])
			if err := os.MkdirAll(filepath.Dir(destination), 0o777); err != nil {
				return err
			}
			if err := bsync.CopyLink(pair[1], destination); err != nil {
				return err
			}
		}
	}
	if err := a.EnsureDirectory(targetDir); err != nil {
		return err
	}
	return a.SyncDirectory(tree, targetDir, true, nil)
}

// SyncCodexComponent syncs Codex: the rendered contract, the local example, the skills, the config, the rules, the
// daemon settings and pin.
func (a *App) SyncCodexComponent() error {
	sourceRoot := filepath.Join(a.RepoRoot, "dotfiles/codex/.codex")
	targetRoot := filepath.Join(a.Home, ".codex")
	if err := a.EnsureDirectory(targetRoot); err != nil {
		return err
	}
	contract, err := contracts.Installed(a.RepoRoot, a.Home, "codex")
	if err != nil {
		return err
	}
	if err := a.SyncRendered(contract, filepath.Join(targetRoot, "AGENTS.md"), filepath.Join(sourceRoot, "AGENTS.md"),
		false); err != nil {
		return err
	}
	if err := a.SyncFile(filepath.Join(sourceRoot, "config.local.example.toml"),
		filepath.Join(targetRoot, "config.local.example.toml"), false); err != nil {
		return err
	}
	if err := a.SyncCodexSkills(); err != nil {
		return err
	}
	message, err := codexcfg.Render(a.RepoRoot, a.Home, true, a.Runner.DryRun)
	if err != nil {
		return err
	}
	a.Runner.Log(message)
	notes, err := codexcfg.BillingNotes(a.RepoRoot, a.Home)
	if err != nil {
		return err
	}
	for _, note := range notes {
		a.Runner.Log(note)
	}
	if err := a.SeedCodexDefaultRules(); err != nil {
		return err
	}
	if err := a.DisableCodexDaemonUpdater(); err != nil {
		return err
	}
	return a.PinCodexDaemon()
}

// DisableCodexDaemonUpdater owns one leaf of the app-server daemon settings: updater.autoUpdateEnabled = false.
func (a *App) DisableCodexDaemonUpdater() error {
	target := filepath.Join(a.Home, ".codex/app-server-daemon/settings.json")
	if isLink(target) {
		return runner.Errorf("Refusing to write symlinked %s", target)
	}
	current := py.NewObject()
	if exists(target) {
		data, err := os.ReadFile(target)
		if err != nil {
			return err
		}
		value, err := py.Loads(string(data))
		if err != nil {
			return runner.Errorf("Invalid Codex daemon settings JSON; contents suppressed: %s", target)
		}
		object, ok := value.(*py.Object)
		if ok {
			_, ok = py.GetOr(object, "updater", py.NewObject()).(*py.Object)
		}
		if !ok {
			return runner.Errorf("Codex daemon settings must be an object with an updater object: %s", target)
		}
		current = object
	}
	updater := py.GetOr(current, "updater", py.NewObject()).(*py.Object)
	if value := updater.Value("autoUpdateEnabled"); value == false && updater.Has("autoUpdateEnabled") {
		return nil
	}
	value := current.Copy()
	updated := updater.Copy()
	updated.Set("autoUpdateEnabled", false)
	value.Set("updater", updated)
	a.Runner.Logf("Disabling the Codex app-server daemon auto-updater in %s", target)
	if a.Runner.DryRun {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	return bsync.AtomicWriteBytes(target, []byte(py.MustDumps(value, py.DumpOptions{Indent: 2})+"\n"),
		bsync.Mode(0o600))
}

// DaemonState is the app-server daemon's selected package.
type DaemonState struct {
	Package       string
	Release       string // "" for None
	Version       string // "" for None
	FollowsLatest bool
	Exact         bool
}

// CodexDaemonState is the daemon's selected package, or nil when no daemon was ever set up.
func (a *App) CodexDaemonState() (*DaemonState, error) {
	codex := filepath.Join(a.Home, ".codex")
	dedicated, state := filepath.Join(codex, "packages/app-server-daemon"), filepath.Join(codex, "app-server-daemon")
	anyPresent := func(root string, names ...string) bool {
		for _, name := range names {
			if lexists(filepath.Join(root, name)) {
				return true
			}
		}
		return false
	}
	var root string
	switch {
	case lexists(filepath.Join(dedicated, "current")) || anyPresent(state, "daemon.pid", "daemon.stderr.log",
		"daemon-updater.pid", "daemon-updater.stderr.log"):
		root = dedicated
	case anyPresent(state, "app-server.pid", "app-server.stderr.log", "app-server-updater.pid",
		"app-server-updater.stderr.log"):
		root = filepath.Join(codex, "packages/standalone")
	default:
		return nil, nil
	}
	version := ""
	if data, err := os.ReadFile(filepath.Join(root, "current/codex-package.json")); err == nil {
		if value, err := py.Loads(string(data)); err == nil {
			if object, ok := value.(*py.Object); ok && py.Truthy(object.Value("version")) {
				version = py.Str(object.Value("version"))
			}
		}
	}
	followsLatest := lexists(filepath.Join(root, "auto-update-version"))
	pinned, err := a.CodexPin()
	if err != nil {
		return nil, err
	}
	release := ""
	if lexists(filepath.Join(root, "current")) {
		release = realpath(filepath.Join(root, "current"))
	}
	return &DaemonState{root, release, version, followsLatest,
		version != "" && version == pinned && !followsLatest && root == dedicated}, nil
}

// realpath is os.path.realpath.
func realpath(path string) string { return skills.Resolve(path) }

// CodexPin is the Codex CLI pin: its installer/mise.toml version.
func (a *App) CodexPin() (string, error) {
	options, ok := py.AsDict(a.PackageLists().Mise.Value(CodexMiseKey))
	if !ok || !options.Has("version") {
		return "", &py.Error{Kind: "KeyError", Message: py.ReprString(CodexMiseKey)}
	}
	return py.Str(options.Value("version")), nil
}

// PinnedCodexPackage is a complete codex-package at the pin, the one ~/.local/bin/codex (else PATH's) runs from.
func (a *App) PinnedCodexPackage() (string, error) {
	pinned, err := a.CodexPin()
	if err != nil {
		return "", err
	}
	resolved := a.ResolvedCommand("codex")
	if resolved == "" {
		return "", nil
	}
	candidate := filepath.Dir(filepath.Dir(realpath(resolved)))
	data, err := os.ReadFile(filepath.Join(candidate, "codex-package.json"))
	if err != nil {
		return "", nil
	}
	value, err := py.Loads(string(data))
	if err != nil {
		return "", nil
	}
	if object, ok := value.(*py.Object); ok && py.Str(object.Value("version")) == pinned &&
		isFile(filepath.Join(candidate, "bin/codex")) {
		return candidate, nil
	}
	return "", nil
}

// PinCodexDaemon selects the pinned Codex package for the app-server daemon (codex app-server daemon update
// --from-cli --yes); never starts a daemon that does not exist, and only for the account's real home.
func (a *App) PinCodexDaemon() error {
	state, err := a.CodexDaemonState()
	if err != nil || state == nil || state.Exact {
		return err
	}
	pinned, err := a.CodexPin()
	if err != nil {
		return err
	}
	selected := state.Version
	if selected == "" {
		selected = "an unreadable version"
	}
	if state.FollowsLatest {
		selected += " on the latest channel"
	}
	update := []string{"app-server", "daemon", "update", "--from-cli", "--yes"}
	if a.Runner.DryRun {
		a.Runner.Logf("Would pin the Codex app-server daemon package (%s) to %s with codex %s", selected, pinned,
			strings.Join(update, " "))
		return nil
	}
	if a.SkipDependencyInstall {
		a.Runner.Logf("The Codex app-server daemon package is %s, not pinned %s; a run that installs dependencies pins "+
			"it (files-only syncs leave the daemon alone)", selected, pinned)
		return nil
	}
	if !a.IsAccountHome() {
		a.Runner.Logf("The Codex app-server daemon package in %s is %s, not pinned %s; only the real home's daemon is "+
			"changed. There, with Codex %s in ~/.local/bin: ~/.local/bin/codex %s", a.Home, selected, pinned, pinned,
			strings.Join(update, " "))
		return nil
	}
	source, err := a.PinnedCodexPackage()
	if err != nil {
		return err
	}
	if source == "" {
		a.Runner.Logf("WARNING: no complete Codex %s package to pin the app-server daemon from (it is %s); install the "+
			"codex component's CLI (an explicit install, installer/mise.toml), then rerun", pinned, selected)
		return nil
	}
	dedicated := filepath.Join(a.Home, ".codex/packages/app-server-daemon")
	backup := ""
	if isDir(dedicated) && !isLink(dedicated) {
		backup = UniqueBackupDestination(filepath.Join(a.BackupDir, PathRelativeToHome(dedicated, a.Home)))
		if err := a.EnsureDirectory(filepath.Dir(backup)); err != nil {
			return err
		}
		a.Runner.Logf("Backing up %s to %s", dedicated, backup)
		if err := bsync.CopyTree(dedicated, backup); err != nil {
			return err
		}
	}
	a.Runner.Logf("Pinning the Codex app-server daemon package (%s) to %s from %s; a running daemon restarts (queued "+
		"work may be interrupted), a stopped one stays stopped", selected, pinned, source)
	command := append([]string{"env", "CODEX_HOME=" + filepath.Join(a.Home, ".codex"),
		filepath.Join(source, "bin/codex")}, update...)
	result, err := a.Runner.Run(command, runner.Options{NoCheck: true, Capture: true, Env: a.env()})
	if err != nil {
		return err
	}
	after, err := a.CodexDaemonState()
	if err != nil {
		return err
	}
	if result.ReturnCode == 0 && after != nil && after.Exact {
		a.Runner.Logf("Codex app-server daemon package pinned: %s at %s", after.Version, after.Release)
		return nil
	}
	output := result.Stderr
	if output == "" {
		output = result.Stdout
	}
	lines := contracts.SplitLines(strings.TrimSpace(output))
	if len(lines) > 3 {
		lines = lines[len(lines)-3:]
	}
	detail := strings.Join(lines, " / ")
	if detail == "" {
		detail = "no output"
	}
	restore := ""
	if backup != "" {
		restore = " To restore the previous package: codex app-server daemon stop; move " + dedicated + " aside; cp -a " +
			backup + " " + dedicated + "; codex app-server daemon start."
	}
	now := "absent"
	if after != nil {
		now = after.Version
		if now == "" {
			now = "None"
		}
	}
	a.Runner.Logf("WARNING: pinning the Codex app-server daemon package failed (exit %d; now %s): %s.%s",
		result.ReturnCode, now, detail, restore)
	return nil
}

// SeedCodexDefaultRules seeds ~/.codex/rules/default.rules from the template once.
func (a *App) SeedCodexDefaultRules() error {
	source := filepath.Join(a.RepoRoot, "dotfiles/codex/.codex/rules/default.rules")
	target := filepath.Join(a.Home, ".codex/rules/default.rules")
	if err := a.EnsureDirectory(filepath.Dir(target)); err != nil {
		return err
	}
	if isLink(target) {
		a.Runner.Logf("Replacing symlinked %s with a machine-local copy", target)
		if a.Runner.DryRun {
			return nil
		}
		if err := os.Remove(target); err != nil {
			return err
		}
	} else if exists(target) {
		return nil
	} else {
		a.Runner.Logf("Seeding %s from template", target)
		if a.Runner.DryRun {
			return nil
		}
	}
	if err := bsync.Copy2(source, target); err != nil {
		return err
	}
	return os.Chmod(target, 0o644)
}
