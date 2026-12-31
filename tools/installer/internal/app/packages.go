package app

// The package-list steps of an explicit install (#171): brew bundle, the distro-package check, mise install --locked
// and uv tool install, for the entries the selected components name. The configuration-only sync runs none of them,
// and the installer never runs sudo: a missing distro package is reported with the exact command and the run ends
// pending (exit 75). The Python's bootstrap_app/packages.py.

import (
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/whirmill/loomatic/tools/installer/internal/bsync"
	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
	"github.com/whirmill/loomatic/tools/installer/internal/pkglists"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/runner"
	"github.com/whirmill/loomatic/tools/installer/internal/skills"
)

const (
	// PendingExit is EX_TEMPFAIL: distro packages left for the user (forge-task reports a pending post-merge).
	PendingExit  = 75
	MiseUV       = "aqua:astral-sh/uv"
	MiseAntidote = "http:antidote"
	Steps        = "brew bundle, the distro-package check, mise install --locked, uv tool install"
)

var (
	CaskAlternatives   = map[string][]string{"rex-app": {"rex-app@snapshot"}}
	SatisfiedByCommand = map[string]string{"mise": "mise"}
	FormerSystemKeys   = []string{"aqua:astral-sh/uv", "aqua:mikefarah/yq", "github:ast-grep/ast-grep",
		"aqua:gitlab.com/gitlab-org/cli", "aqua:koalaman/shellcheck", "aqua:mvdan/sh", "aqua:rhysd/actionlint",
		"aqua:BurntSushi/ripgrep", "aqua:sharkdp/fd", "aqua:junegunn/fzf", "aqua:jqlang/jq", "aqua:cli/cli",
		"aqua:neovim/neovim", "aqua:tree-sitter/tree-sitter", "aqua:jesseduffield/lazygit",
		"aqua:LuaLS/lua-language-server", "aqua:artempyanykh/marksman", "aqua:sharkdp/bat", "aqua:direnv/direnv",
		"github:jgm/pandoc", "http:1password-cli"}
	CaskExecutables = map[string]string{"op": "1password-cli"}
	MiseInherited   = []string{"MISE_CONFIG_FILE", "MISE_ENV", "MISE_OVERRIDE_CONFIG_FILENAMES",
		"MISE_OVERRIDE_TOOL_VERSIONS_FILENAMES", "MISE_SETTINGS"}
)

// LiesUnder reports link's target lies under directory, both sides with their symlinked parents resolved and ..
// folded (the target itself is not followed).
func LiesUnder(link, directory string) bool {
	target, err := os.Readlink(link)
	if err != nil {
		return false
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(link), target)
	}
	return pathLiesUnder(target, directory)
}

// pathLiesUnder reports an absolute path lies under directory, both with their symlinked parents resolved and ..
// folded (the path itself is not followed).
func pathLiesUnder(path, directory string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	resolved := filepath.Join(skills.Resolve(filepath.Dir(path)), filepath.Base(path))
	return IsRelativeTo(resolved, skills.Resolve(directory))
}

// PackageLists is the package lists, read once per run.
func (a *App) PackageLists() *pkglists.Lists {
	if a.packageLists == nil {
		a.packageLists = pkglists.Load(a.RepoRoot)
	}
	return a.packageLists
}

// miseOptions is a mise.toml key's options ({} when absent).
func (a *App) miseOptions(key string) *py.Object {
	return py.Dict(py.GetOr(a.PackageLists().Mise, key, py.NewObject()))
}

func (a *App) declaresPackages(name string) bool {
	config := a.Component(name)
	return py.Truthy(config.Value("packages")) || len(a.GoSyncRoots(config)) > 0
}

// PackageSelection is the package-list entries the components need on this platform, per list.
func (a *App) PackageSelection(components []string) map[string][]string {
	var names []string
	for _, name := range components {
		if a.Components().Has(name) {
			names = append(names, name)
		}
	}
	if !slices.ContainsFunc(names, a.declaresPackages) {
		empty := map[string][]string{}
		for _, source := range pkglists.Order {
			empty[source] = []string{}
		}
		return empty
	}
	return pkglists.Selection(a.PackageLists(), a.Manifest, names, a.Platform.Key)
}

// PackageListProblems is the preflight's package-list issues: none unless a selected component names entries.
func (a *App) PackageListProblems(components []string) []string {
	if !slices.ContainsFunc(components, func(name string) bool {
		return a.Components().Has(name) && a.declaresPackages(name) || !a.Components().Has(name) && false
	}) {
		return nil
	}
	return pkglists.Problems(a.PackageLists(), a.Manifest)
}

func joinSelected(selected map[string][]string) string {
	var entries []string
	for _, source := range pkglists.Order {
		entries = append(entries, selected[source]...)
	}
	return strings.Join(entries, ", ")
}

func anySelected(selected map[string][]string) bool {
	for _, entries := range selected {
		if len(entries) > 0 {
			return true
		}
	}
	return false
}

// ReportSkippedPackageLists is the configuration-only sync's one line for the package-list steps it skips.
func (a *App) ReportSkippedPackageLists(components []string) {
	selected := a.PackageSelection(components)
	if anySelected(selected) {
		a.Runner.Logf("%s package lists skipped (%s: %s); an explicit install runs them: %s", ConfigurationOnly, Steps,
			joinSelected(selected), ExplicitInstall)
	}
}

// InstallPackageLists runs the package-list steps for the components' entries, in order.
func (a *App) InstallPackageLists(components []string) error {
	selected := a.PackageSelection(components)
	if !anySelected(selected) {
		return nil
	}
	release := a.usesRelease(components)
	if release && !a.namesGoKey(components) {
		// The release source never installs the Go a go sync root implies (release.go): the release provides the
		// commands, or a Go already there builds them, or the install stops.
		selected["mise"] = slices.DeleteFunc(slices.Clone(selected["mise"]), func(key string) bool {
			return key == pkglists.Go
		})
	}
	if err := a.BrewBundle(selected["brew"]); err != nil {
		return err
	}
	if err := a.CheckDistroPackages(selected["distro"]); err != nil {
		return err
	}
	if err := a.MiseInstall(selected["mise"]); err != nil {
		return err
	}
	if release && !slices.Contains(a.PendingPackages, "mise") {
		if err := a.PrepareRelease(components); err != nil {
			return err
		}
		if err := a.RecordRelease(); err != nil {
			return err
		}
	}
	if slices.Contains(selected["mise"], pkglists.Go) || (release && a.ReleaseBin() == "") {
		// The Go modules too, before any configuration is written (with the release source, only for a local build
		// with a Go already there).
		if err := a.PrefetchGoModules(); err != nil {
			return err
		}
	}
	if err := a.UVToolsInstall(selected["uv"]); err != nil {
		return err
	}
	a.PendingComponents = a.DeferredComponents(components)
	a.WithheldComponents = nil
	for _, name := range a.PendingComponents {
		if !a.HasComponent(name) {
			a.WithheldComponents = append(a.WithheldComponents, name)
		}
	}
	return nil
}

// DeferredComponents is the components whose package step this run left pending.
func (a *App) DeferredComponents(components []string) []string {
	names := Dedupe(components)
	sort.Strings(names)
	var deferred []string
	intersects := func(left, right []string) bool {
		return slices.ContainsFunc(left, func(item string) bool {
			return slices.Contains(right, item)
		})
	}
	for _, name := range names {
		selected := a.PackageSelection([]string{name})
		if intersects(a.PendingPackages, selected["distro"]) || intersects(a.DeferredMiseKeys, selected["mise"]) ||
			intersects(a.DeferredUVTools, selected["uv"]) {
			deferred = append(deferred, name)
		}
	}
	return deferred
}

// Which is shutil.which in the run's PATH.
func (a *App) Which(name string) string { return hconfig.LookPath(name, a.Getenv("PATH")) }

// LocalCommand is name from ~/.local/bin, else from PATH.
func (a *App) LocalCommand(name string) string {
	local := filepath.Join(a.Home, ".local/bin", name)
	if executable(local) {
		return local
	}
	return a.Which(name)
}

// BrewBundle runs brew bundle --no-upgrade with the selected Brewfile entries.
func (a *App) BrewBundle(names []string) error {
	if len(names) == 0 {
		return nil
	}
	brew := a.Which("brew")
	if brew == "" && !a.Runner.DryRun {
		return runner.Errorf("Homebrew is missing and the selection needs %s from the installer's Brewfile: install "+
			"Homebrew (https://brew.sh, docs/package-sources.md \"Bootstrap order\") and rerun %s",
			strings.Join(names, ", "), ExplicitInstall)
	}
	if brew != "" {
		var kept []string
		for _, name := range names {
			if !a.CaskAlternativeInstalled(name, brew) {
				kept = append(kept, name)
			}
		}
		if names = kept; len(names) == 0 {
			return nil
		}
	}
	directory, err := os.MkdirTemp("", "bootstrap-brewfile-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(directory)
	brewfile := filepath.Join(directory, "Brewfile")
	var text strings.Builder
	for _, name := range names {
		text.WriteString(py.Str(a.PackageLists().Brew.Value(name)) + "\n")
	}
	if err := os.WriteFile(brewfile, []byte(text.String()), 0o644); err != nil {
		return err
	}
	_, err = a.Runner.Run([]string{"brew", "bundle", "install", "--no-upgrade", "--file=" + brewfile},
		runner.Options{Env: a.env()})
	return err
}

// CaskAlternativeInstalled reports Homebrew already has a cask standing in for a Brewfile entry.
func (a *App) CaskAlternativeInstalled(name, brew string) bool {
	for _, alternative := range CaskAlternatives[name] {
		if isDir(filepath.Join(filepath.Dir(filepath.Dir(brew)), "Caskroom", alternative)) {
			a.Runner.Logf("Not installing the %s cask: Homebrew has %s, which conflicts with it", name, alternative)
			return true
		}
	}
	return false
}

// CheckDistroPackages checks the selected linux-packages.txt entries with pacman -T; never installs them.
func (a *App) CheckDistroPackages(names []string) error {
	var wanted []string
	for _, name := range names {
		if command, ok := SatisfiedByCommand[name]; ok && a.LocalCommand(command) != "" {
			continue
		}
		wanted = append(wanted, name)
	}
	if len(wanted) == 0 {
		return nil
	}
	if a.Runner.DryRun {
		a.Runner.Logf("Would check the distro packages %s (pacman -T); never installs them", strings.Join(wanted, " "))
		return nil
	}
	pacman := a.Which("pacman")
	if pacman == "" {
		for _, name := range wanted {
			if !slices.Contains(a.PendingPackages, name) {
				a.PendingPackages = append(a.PendingPackages, name)
			}
		}
		return nil
	}
	result, err := a.Runner.Run(append([]string{pacman, "-T"}, wanted...),
		runner.Options{Capture: true, NoCheck: true, Probe: true, Env: a.env()})
	if err != nil {
		return err
	}
	if result.ReturnCode == 0 {
		return nil
	}
	if result.ReturnCode != 127 {
		detail := result.Stderr
		if detail == "" {
			detail = result.Stdout
		}
		return runner.Errorf("pacman -T %s failed (%d): %s", strings.Join(wanted, " "), result.ReturnCode,
			strings.TrimSpace(detail))
	}
	for _, name := range strings.Fields(result.Stdout) {
		if !slices.Contains(a.PendingPackages, name) {
			a.PendingPackages = append(a.PendingPackages, name)
		}
	}
	return nil
}

// ReportPendingPackages is the one line naming the missing distro packages, their command and the rerun.
func (a *App) ReportPendingPackages() error {
	if len(a.PendingPackages) == 0 {
		return nil
	}
	packages := strings.Join(a.PendingPackages, " ")
	command := "install " + packages + " with your distribution's package manager (installer/linux-packages.txt " +
		"names Arch packages; docs/package-sources.md, \"apt and dnf hosts\")"
	if a.Which("pacman") != "" {
		command = "sudo pacman -S --needed " + packages
	}
	home := ""
	if !a.IsOwnHome() {
		home = " --home " + runner.Quote(a.Home)
	}
	rerun := "cd " + runner.Quote(a.RepoRoot) + " && installer/sync install --yes" + home
	base, err := a.BaseComponents(nil)
	if err != nil {
		return err
	}
	if !subset(a.PendingComponents, base) {
		rerun += " --components " + runner.Quote(strings.Join(a.PendingComponents, ","))
		if a.ExplicitDependencies != nil {
			rerun += " --dependencies " + runner.Quote(*a.ExplicitDependencies)
		}
	}
	a.Runner.Logf("PENDING (distro packages the installer never installs, it runs no sudo): %s; everything else is "+
		"synced. Then rerun: %s", command, rerun)
	return nil
}

func subset(items, of []string) bool {
	for _, item := range items {
		if !slices.Contains(of, item) {
			return false
		}
	}
	return true
}

// MiseDataEnv is this environment without the inherited variables adding mise configuration; for a --home other
// than this user's, mise's data, cache and state under that home.
func (a *App) MiseDataEnv() *py.Object {
	env := py.NewObject()
	for _, entry := range a.env() {
		if name, value, ok := cut(entry); ok && !slices.Contains(MiseInherited, name) {
			env.Set(name, value)
		}
	}
	if !a.IsOwnHome() {
		env.Set("MISE_DATA_DIR", filepath.Join(a.Home, ".local/share/mise"))
		env.Set("MISE_CACHE_DIR", filepath.Join(a.Home, ".cache/mise"))
		env.Set("MISE_STATE_DIR", filepath.Join(a.Home, ".local/state/mise"))
	}
	return env
}

// MiseEnvironment is mise reading only installer/mise.toml: an empty configuration directory in scratch, no config
// search above it, inherited configuration variables dropped.
func (a *App) MiseEnvironment(scratch string) (*py.Object, error) {
	configDir := filepath.Join(scratch, "config")
	if err := os.Mkdir(configDir, 0o777); err != nil {
		return nil, err
	}
	env := a.MiseDataEnv()
	env.Set("MISE_GLOBAL_CONFIG_FILE", filepath.Join(a.RepoRoot, pkglists.MiseConfig))
	env.Set("MISE_LOCKED", "1")
	env.Set("MISE_YES", "1")
	env.Set("MISE_CONFIG_DIR", configDir)
	env.Set("MISE_SYSTEM_CONFIG_FILE", filepath.Join(configDir, "system.toml"))
	env.Set("MISE_CEILING_PATHS", scratch)
	return env, nil
}

// MiseInstall runs mise install --locked with the selected keys, then links their executables into ~/.local/bin.
func (a *App) MiseInstall(keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	return a.installMiseKeys(keys, func(mise string, keys []string, env *py.Object, cwd string) error {
		for _, key := range keys {
			linked, err := a.LinkMiseTool(mise, key, env, cwd)
			if err != nil {
				return err
			}
			if slices.Contains(FormerSystemKeys, key) {
				if err := a.ReportSystemCopies(linked, env); err != nil {
					return err
				}
			}
		}
		return a.PruneMiseLinks(env)
	})
}

// installMiseKeys runs mise install --locked with keys, then link (nil: nothing outside mise's own directories changes)
// with mise, the keys in install order and the environment and directory mise ran in.
func (a *App) installMiseKeys(keys []string, link func(string, []string, *py.Object, string) error) error {
	// Node and Go first: the npm: keys run on node, the go: keys build with go.
	rank := func(key string) int {
		switch key {
		case pkglists.Node:
			return 0
		case pkglists.Go:
			return 1
		}
		return 2
	}
	keys = slices.Clone(keys)
	sort.SliceStable(keys, func(i, j int) bool { return rank(keys[i]) < rank(keys[j]) })
	mise := a.LocalCommand("mise")
	if mise == "" {
		switch {
		case a.Runner.DryRun:
			mise = "mise"
		case slices.Contains(a.PendingPackages, "mise"):
			a.Runner.Logf("Not installing %s now: mise is missing (pending above)", strings.Join(keys, ", "))
			a.DeferredMiseKeys = append(a.DeferredMiseKeys, keys...)
			return nil
		default:
			return runner.Errorf("mise is missing and the selection needs %s from installer/mise.toml: install mise "+
				"(docs/package-sources.md, \"Bootstrap order\") and rerun %s", strings.Join(keys, ", "), ExplicitInstall)
		}
	}
	directory, err := os.MkdirTemp("", "bootstrap-mise-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(directory)
	scratch := skills.Resolve(directory) // macOS: /var is a symlink; MISE_CEILING_PATHS compares resolved paths
	env, err := a.MiseEnvironment(scratch)
	if err != nil {
		return err
	}
	cwd := filepath.Join(scratch, "work")
	if err := os.Mkdir(cwd, 0o777); err != nil {
		return err
	}
	if _, err := a.Runner.Run(append([]string{mise, "install", "--locked"}, keys...),
		runner.Options{Cwd: cwd, Env: entries(env)}); err != nil || link == nil {
		return err
	}
	return link(mise, keys, env, cwd)
}

// MiseInstalls is where mise installs tool versions in env (MISE_DATA_DIR/installs).
func (a *App) MiseInstalls(env *py.Object) string {
	data := py.Text(env.Value("MISE_DATA_DIR"))
	if data == "" {
		base := py.Text(env.Value("XDG_DATA_HOME"))
		if base == "" {
			base = filepath.Join(a.Home, ".local/share")
		}
		data = filepath.Join(base, "mise")
	}
	return filepath.Join(data, "installs")
}

// ExecWrappers are the mise tools whose executable finds its own files beside the path it was started by (argv[0],
// not resolved): lua-language-server looks for main.lua there, so a ~/.local/bin symlink makes it exit before it
// serves (Neovim's lua_ls never attaches). ~/.local/bin gets a script that execs the installed path instead.
var ExecWrappers = map[string]bool{"aqua:LuaLS/lua-language-server": true}

// execWrapperMarker is the second line of a managed exec wrapper: the installer replaces or prunes only those.
const execWrapperMarker = "# Managed by Loomatic: runs mise's "

// ExecWrapper is the script ~/.local/bin gets for key's executable at path.
func ExecWrapper(key, path string) string {
	return "#!/bin/sh\n" + execWrapperMarker + key + "\nexec " + hconfig.ShlexQuote(path) + " \"$@\"\n"
}

// execWrapperTarget is the installed path a managed exec wrapper runs, false for any other file: a regular file
// byte for byte what ExecWrapper writes for its key and path (an edited wrapper is the user's own).
func execWrapperTarget(path string) (string, bool) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	lines := strings.Split(string(data), "\n")
	if len(lines) != 4 {
		return "", false
	}
	key, marked := strings.CutPrefix(lines[1], execWrapperMarker)
	quoted, execs := strings.CutPrefix(lines[2], "exec ")
	quoted, forwards := strings.CutSuffix(quoted, ` "$@"`)
	if !marked || !execs || !forwards || key == "" || quoted == "" {
		return "", false
	}
	target := quoted
	if len(quoted) >= 2 && strings.HasPrefix(quoted, "'") && strings.HasSuffix(quoted, "'") {
		target = strings.ReplaceAll(quoted[1:len(quoted)-1], `'"'"'`, "'")
	}
	if target == "" || string(data) != ExecWrapper(key, target) {
		return "", false
	}
	return target, true
}

// PruneMiseLinks removes the ~/.local/bin links (and managed exec wrappers) left dangling into mise's installs.
func (a *App) PruneMiseLinks(env *py.Object) error {
	bin := filepath.Join(a.Home, ".local/bin")
	if a.Runner.DryRun || !isDir(bin) {
		return nil
	}
	installs := a.MiseInstalls(env)
	entries, err := os.ReadDir(bin)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		link := filepath.Join(bin, entry.Name())
		if isLink(link) && !exists(link) && LiesUnder(link, installs) {
			a.Runner.Logf("Removing %s: it points to a version mise no longer has", link)
			if err := os.Remove(link); err != nil {
				return err
			}
		} else if target, ok := execWrapperTarget(link); ok && !exists(target) && pathLiesUnder(target, installs) {
			a.Runner.Logf("Removing %s: it runs a version mise no longer has", link)
			if err := os.Remove(link); err != nil {
				return err
			}
		}
	}
	return nil
}

// LinkMiseTool links each executable of key's installed version into ~/.local/bin; the names linked.
func (a *App) LinkMiseTool(mise, key string, env *py.Object, cwd string) ([]string, error) {
	if _, ok := NodeShims[key]; ok {
		return nil, a.WriteNodeShims(mise, key, env, cwd)
	}
	if key == MiseAntidote {
		return nil, a.LinkMiseAntidote(mise, env, cwd)
	}
	if key == pkglists.Go {
		a.Runner.Logf("%s: the pinned Go builds the selected Go commands; not linked into %s", key,
			filepath.Join(a.Home, ".local/bin"))
		return nil, nil
	}
	if a.Runner.DryRun {
		a.Runner.Logf("Would link the executables of %s into %s", key, filepath.Join(a.Home, ".local/bin"))
		return nil, nil
	}
	result, err := a.Runner.Run([]string{mise, "bin-paths", key}, runner.Options{Cwd: cwd, Env: entries(env),
		Capture: true})
	if err != nil {
		return nil, err
	}
	bin := filepath.Join(a.Home, ".local/bin")
	installs := a.MiseInstalls(env)
	var linked []string
	for _, line := range strings.Split(strings.ReplaceAll(result.Stdout, "\r\n", "\n"), "\n") {
		directory := strings.TrimSpace(line)
		if directory == "" || !isDir(directory) {
			continue
		}
		items, err := os.ReadDir(directory)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			path := filepath.Join(directory, item.Name())
			if strings.HasPrefix(item.Name(), ".") || !executable(path) {
				continue
			}
			link := filepath.Join(bin, item.Name())
			if ExecWrappers[key] {
				if err := a.writeExecWrapper(key, path, link, installs); err != nil {
					return nil, err
				}
				linked = append(linked, item.Name())
				continue
			}
			if current, err := os.Readlink(link); err == nil && current == path {
				linked = append(linked, item.Name())
				continue
			}
			if err := a.EnsureDirectory(bin); err != nil {
				return nil, err
			}
			if isLink(link) && LiesUnder(link, installs) {
				if err := os.Remove(link); err != nil {
					return nil, err
				}
			} else if err := a.BackupPath(link, false); err != nil {
				return nil, err
			}
			if err := os.Symlink(path, link); err != nil {
				return nil, err
			}
			linked = append(linked, item.Name())
		}
	}
	if len(linked) == 0 {
		return nil, runner.Errorf("mise installed %s but `mise bin-paths %s` shows no executable to link", key, key)
	}
	a.Runner.Logf("%s: linked %s into %s", key, strings.Join(linked, ", "), bin)
	return linked, nil
}

// writeExecWrapper puts key's exec wrapper for path at link, replacing a link into mise's installs or a former
// wrapper as is and backing up anything else.
func (a *App) writeExecWrapper(key, path, link, installs string) error {
	body := ExecWrapper(key, path)
	if info, err := os.Lstat(link); err == nil && info.Mode().IsRegular() && info.Mode().Perm() == 0o755 {
		if data, err := os.ReadFile(link); err == nil && string(data) == body {
			return nil
		}
	}
	if err := a.EnsureDirectory(filepath.Dir(link)); err != nil {
		return err
	}
	if isLink(link) && LiesUnder(link, installs) {
		if err := os.Remove(link); err != nil {
			return err
		}
	} else if _, ours := execWrapperTarget(link); !ours {
		if err := a.BackupPath(link, false); err != nil {
			return err
		}
	}
	return bsync.AtomicWriteBytes(link, []byte(body), bsync.Mode(0o755))
}

// CommandCopies is every executable named command on PATH (plus ~/.local/bin), in lookup order.
func (a *App) CommandCopies(command string) []string {
	directories := []string{filepath.Join(a.Home, ".local/bin")}
	for _, part := range filepath.SplitList(a.Getenv("PATH")) {
		if part != "" {
			directories = append(directories, part)
		}
	}
	var copies []string
	seen := map[string]bool{}
	for _, directory := range directories {
		candidate := filepath.Join(directory, command)
		real := skills.Resolve(directory)
		if executable(candidate) && !seen[real] {
			seen[real] = true
			copies = append(copies, candidate)
		}
	}
	return copies
}

// ResolvedCommand is the executable command runs as: ~/.local/bin first, as on PATH.
func (a *App) ResolvedCommand(command string) string {
	local := filepath.Join(a.Home, ".local/bin", command)
	if isFile(local) {
		return local
	}
	return a.Which(command)
}

// ReportSystemCopies names each copy of a linked executable that a package manager installed, outside the home.
func (a *App) ReportSystemCopies(names []string, env *py.Object) error {
	localBin := skills.Resolve(filepath.Join(a.Home, ".local/bin"))
	homes := []string{skills.Resolve(a.Home), skills.Resolve(a.PathHome())}
	installs := skills.Resolve(a.MiseInstalls(env))
	for _, name := range names {
		for _, copy := range a.CommandCopies(name) {
			real, directory := skills.Resolve(copy), skills.Resolve(filepath.Dir(copy))
			skip := directory == localBin || IsRelativeTo(real, installs)
			for _, home := range homes {
				if IsRelativeTo(directory, home) || IsRelativeTo(real, home) {
					skip = true
				}
			}
			if skip {
				continue
			}
			removal, err := a.SystemCopyRemoval(name, copy)
			if err != nil {
				return err
			}
			advice := "remove it with the package manager that installed it if nothing else needs it"
			if removal != "" {
				advice = "if nothing else of yours needs it, remove it with: " + removal
			}
			a.Runner.Logf("%s: a system copy stays at %s (the installer never removes it; the zsh configuration puts "+
				"mise's ~/.local/bin/%s ahead of it on PATH); %s", name, copy, name, advice)
		}
	}
	return nil
}

// SystemCopyRemoval is the command that removes the package owning copy, or "" when unknown.
func (a *App) SystemCopyRemoval(name, copy string) (string, error) {
	parts := strings.Split(skills.Resolve(copy), "/")
	for _, pair := range [][2]string{{"Cellar", "brew uninstall "}, {"Caskroom", "brew uninstall --cask "}} {
		if len(parts) > 2 {
			if index := slices.Index(parts[:len(parts)-2], pair[0]); index >= 0 {
				return pair[1] + parts[index+1], nil
			}
		}
	}
	brew := a.Which("brew")
	if cask, ok := CaskExecutables[name]; ok && brew != "" &&
		isDir(filepath.Join(filepath.Dir(filepath.Dir(brew)), "Caskroom", cask)) {
		return "brew uninstall --cask " + cask, nil
	}
	if a.Platform.Key != "linux" {
		return "", nil
	}
	pacman := a.Which("pacman")
	if pacman == "" {
		return "", nil
	}
	result, err := a.Runner.Run([]string{pacman, "-Qqo", copy}, runner.Options{Capture: true, NoCheck: true,
		Probe: true, Env: a.env()})
	if err != nil {
		return "", err
	}
	fields := strings.Fields(result.Stdout)
	if a.Runner.DryRun || result.ReturnCode != 0 || len(fields) == 0 {
		return "", nil
	}
	return "sudo pacman -Rs " + fields[0], nil
}

// UVToolsInstall runs uv tool install for each selected uv-tools.toml entry, at its pin.
func (a *App) UVToolsInstall(names []string) error {
	if len(names) == 0 {
		return nil
	}
	uv := a.LocalCommand("uv")
	if uv == "" {
		if !a.Runner.DryRun && slices.Contains(a.DeferredMiseKeys, MiseUV) {
			a.Runner.Logf("Not installing %s now: uv is missing (pending above with mise)", strings.Join(names, ", "))
			a.DeferredUVTools = append(a.DeferredUVTools, names...)
			return nil
		}
		if !a.Runner.DryRun {
			return runner.Errorf("uv is missing and the selection needs %s from installer/uv-tools.toml: install uv "+
				"and rerun %s", strings.Join(names, ", "), ExplicitInstall)
		}
		uv = "uv"
	}
	if err := a.EnsureDirectory(filepath.Join(a.Home, ".local/bin")); err != nil {
		return err
	}
	for _, name := range names {
		tool := py.Dict(a.PackageLists().UV.Value(name))
		command := []string{"env", "UV_TOOL_BIN_DIR=" + filepath.Join(a.Home, ".local/bin"),
			"UV_TOOL_DIR=" + filepath.Join(a.Home, ".local/share/uv/tools"), uv, "tool", "install", "--no-progress",
			"--python", py.Str(tool.Value("python")), "--exclude-newer", py.Str(tool.Value("exclude-newer"))}
		for _, extra := range py.Iter(py.GetOr(tool, "with", []any{})) {
			command = append(command, "--with", py.Str(extra))
		}
		command = append(command, py.Str(tool.Value("package")))
		if _, err := a.Runner.Run(command, runner.Options{Env: a.env()}); err != nil {
			return err
		}
	}
	return nil
}
