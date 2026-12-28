package app

// Machine-local files: templates and zsh runtime artifacts (the Python's bootstrap_app/local.py).

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/whirmill/loomatic/tools/installer/internal/bsync"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/runner"
	"github.com/whirmill/loomatic/tools/installer/internal/skills"
)

const (
	AntidoteHomeDefault = ".cache/antidote"
	GroupOtherWrite     = 0o022
	Antidote            = ".antidote"
	AntidoteURL         = "https://github.com/mattmc3/antidote.git"
	AntidoteVersion     = "v2.4.0"
	AntidoteCommit      = "db7fc72fe4def06248893584f43857c0858a7a3e"
	AntidoteLink        = ".local/share/antidote"
	headMaxBytes        = 256
)

var (
	ZshAuditedTrees = []string{".antidote"}
	AntidoteHome    = map[string]string{"darwin": "Library/Caches/antidote"}
	ZshFpathEntries = []string{".docker/completions"}
	AntidoteStatic  = []string{".zsh_plugins.zsh", ".zsh_plugins.zsh.zwc"}
)

// AntidoteCommand is the documented command that checks antidote out at its pinned commit into ~/.antidote.
func AntidoteCommand() string {
	return "git init -q ~/" + Antidote + " && git -C ~/" + Antidote + " fetch -q --depth 1 " + AntidoteURL + " " +
		AntidoteCommit + " && git -C ~/" + Antidote + " -c advice.detachedHead=false checkout -q --detach " +
		AntidoteCommit
}

// AntidoteState is "" when root is antidote at its pinned commit, else what is wrong. HEAD is read up to a small
// bound without blocking: a FIFO is refused, never waited on.
func AntidoteState(root string) string {
	if !isFile(filepath.Join(root, "antidote.zsh")) {
		return "is missing"
	}
	fd, err := syscall.Open(filepath.Join(root, ".git/HEAD"), syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		return "is not a git checkout"
	}
	defer syscall.Close(fd)
	var stat syscall.Stat_t
	if err := syscall.Fstat(fd, &stat); err != nil || stat.Mode&syscall.S_IFMT != syscall.S_IFREG {
		return "is not a git checkout"
	}
	buffer := make([]byte, headMaxBytes+1)
	count, err := syscall.Read(fd, buffer)
	if err != nil {
		return "is not a git checkout"
	}
	if string(bytes.TrimSpace(buffer[:count])) != AntidoteCommit {
		return "is not checked out at " + AntidoteVersion + " (" + AntidoteCommit + ")"
	}
	return ""
}

// MiseAntidoteInstall is "" when path, resolved, is mise's install of antidote at version (exactly
// <installs>/<tool>/<version>), holding antidote.zsh as a regular file; else what is wrong.
func MiseAntidoteInstall(path, installs, version string) string {
	installsReal := skills.Resolve(installs)
	target := skills.Resolve(path)
	relative, err := filepath.Rel(installsReal, target)
	if version == "" || filepath.Base(target) != version || err != nil || !IsRelativeTo(target, installsReal) ||
		len(strings.Split(relative, "/")) != 2 || relative == "." {
		return "does not point to mise's antidote " + version + " (under " + installs + ")"
	}
	script := filepath.Join(target, "antidote.zsh")
	if isLink(script) || !isFile(script) {
		return "points to " + target + ", which holds no antidote.zsh"
	}
	return ""
}

// MiseAntidoteState is "" when link is a symlink to mise's install of antidote at version, else what is wrong.
func MiseAntidoteState(link, installs, version string) string {
	if !isLink(link) {
		if lexists(link) {
			return "is not a link to mise's install"
		}
		return "is missing"
	}
	return MiseAntidoteInstall(link, installs, version)
}

// SeedGitconfigLocalFromExisting seeds ~/.gitconfig.local from an existing ~/.gitconfig.
func (a *App) SeedGitconfigLocalFromExisting() error {
	gitconfig := filepath.Join(a.Home, ".gitconfig")
	local := filepath.Join(a.Home, ".gitconfig.local")
	if !exists(gitconfig) || isLink(gitconfig) || exists(local) {
		return nil
	}
	// A link to nothing: a copy would create its target, wherever it points (outside the home too).
	if isLink(local) {
		a.Runner.Logf("Not seeding %s: it is a symbolic link to nothing; remove it or create what it points to", local)
		return nil
	}
	a.Runner.Logf("Seeding %s from existing %s", local, gitconfig)
	if a.Runner.DryRun {
		return nil
	}
	if err := a.EnsureDirectory(filepath.Dir(local)); err != nil {
		return err
	}
	return bsync.Copy2(gitconfig, local)
}

func (a *App) antidotePin() string {
	return py.Str(py.GetOr(a.miseOptions(MiseAntidote), "version", ""))
}

// CheckAntidote checks antidote for the managed zsh files, then hardens the completion directories; never fetches.
func (a *App) CheckAntidote() error {
	if a.Profile == nil || a.Profile.PackageSteps {
		version := a.antidotePin()
		problem := MiseAntidoteState(filepath.Join(a.Home, AntidoteLink), a.MiseInstalls(a.MiseDataEnv()), version)
		if problem != "" {
			checkout := AntidoteState(filepath.Join(a.Home, Antidote))
			fallback := "the managed zsh loads no plugins until then"
			if checkout == "" {
				fallback = "~/.zshrc sources the pinned checkout ~/.antidote until then"
			} else if checkout != "is missing" {
				fallback = "~/.zshrc sources ~/" + Antidote + " until then, which " + checkout
			}
			a.Runner.Logf("antidote (~/%s) %s; an explicit install installs %s %s from mise and links it there (%s): %s",
				AntidoteLink, problem, MiseAntidote, version, fallback, ExplicitInstall)
		}
	} else if problem := AntidoteState(filepath.Join(a.Home, Antidote)); problem != "" {
		a.Runner.Logf("Manual step: antidote (~/%s) %s, so the managed zsh loads no plugins; install it "+
			"(docs/package-sources.md, antidote): %s", Antidote, problem, AntidoteCommand())
	}
	return a.HardenZshCompletionDirectories()
}

// LinkMiseAntidote links ~/.local/share/antidote to mise's install of antidote (`mise where`).
func (a *App) LinkMiseAntidote(mise string, env *py.Object, cwd string) error {
	link := filepath.Join(a.Home, AntidoteLink)
	if a.Runner.DryRun {
		a.Runner.Logf("Would link %s to mise's install of %s", link, MiseAntidote)
		return nil
	}
	version := a.antidotePin()
	installs := a.MiseInstalls(env)
	result, err := a.Runner.Run([]string{mise, "where", MiseAntidote}, runner.Options{Cwd: cwd, Env: entries(env),
		Capture: true})
	if err != nil {
		return err
	}
	where := strings.TrimSpace(result.Stdout)
	var problem string
	if where == "" || !filepath.IsAbs(where) || slices.Contains(strings.Split(where, "/"), "..") {
		problem = "is not an absolute path without `..`"
	} else {
		problem = MiseAntidoteInstall(where, installs, version)
	}
	if problem != "" {
		shown := "nothing"
		if where != "" {
			shown = py.ReprString(where)
		}
		a.Runner.Logf("%s is left as it is: `mise where %s` shows %s, which %s", link, MiseAntidote, shown, problem)
		return nil
	}
	install := filepath.Clean(where)
	if current, err := os.Readlink(link); err == nil && current == install {
		return nil
	}
	if err := a.EnsureDirectory(filepath.Dir(link)); err != nil {
		return err
	}
	if !(isLink(link) && LiesUnder(link, installs)) {
		if err := a.BackupBeforeReplace(link); err != nil {
			return err
		}
	}
	staged := filepath.Join(filepath.Dir(link), "."+filepath.Base(link)+"."+itoa(os.Getpid()))
	_ = os.Remove(staged)
	if err := os.Symlink(install, staged); err != nil {
		return err
	}
	if err := os.Rename(staged, link); err != nil {
		return err
	}
	a.Runner.Logf("%s: linked %s to %s", MiseAntidote, link, install)
	return nil
}

// ZshAuditedDirectories is the real directories compinit audits in the managed trees under the home.
func (a *App) ZshAuditedDirectories() []string {
	home := skills.Resolve(a.Home)
	antidoteHome, ok := AntidoteHome[a.Platform.Key]
	if !ok {
		antidoteHome = AntidoteHomeDefault
	}
	type tree struct {
		path       string
		withParent bool
	}
	var trees []tree
	for _, relative := range append(slices.Clone(ZshAuditedTrees), antidoteHome) {
		trees = append(trees, tree{relative, false})
	}
	for _, relative := range ZshFpathEntries {
		trees = append(trees, tree{relative, true})
	}
	link := filepath.Join(a.Home, AntidoteLink)
	if isLink(link) && MiseAntidoteState(link, a.MiseInstalls(a.MiseDataEnv()), a.antidotePin()) == "" {
		trees = append(trees, tree{skills.Resolve(link), false})
	}
	var found []string
	for _, entry := range trees {
		root := entry.path
		if !filepath.IsAbs(root) {
			root = filepath.Join(a.Home, root)
		}
		if isLink(root) || !isDir(root) {
			continue
		}
		resolved := skills.Resolve(root)
		if !IsRelativeTo(resolved, home) || resolved == home {
			continue
		}
		parent := filepath.Dir(resolved)
		if entry.withParent && parent != home && !slices.Contains(found, parent) {
			found = append(found, parent)
		}
		_ = filepath.WalkDir(resolved, func(path string, item fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if item.IsDir() && !slices.Contains(found, path) {
				found = append(found, path)
			}
			return nil
		})
	}
	return found
}

// HardenZshCompletionDirectories removes group and other write from the zsh trees compinit audits.
func (a *App) HardenZshCompletionDirectories() error {
	type entry struct {
		path string
		mode os.FileMode
	}
	var writable []entry
	for _, directory := range a.ZshAuditedDirectories() {
		info, err := os.Lstat(directory)
		if err == nil && info.IsDir() && info.Mode().Perm()&GroupOtherWrite != 0 {
			writable = append(writable, entry{directory, info.Mode().Perm() | info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky)})
		}
	}
	if len(writable) == 0 {
		return nil
	}
	verb := "Removing"
	if a.Runner.DryRun {
		verb = "Would remove"
	}
	a.Runner.Logf("%s group/other write from %d zsh completion directories so compinit trusts them", verb,
		len(writable))
	if a.Runner.DryRun {
		return nil
	}
	for _, item := range writable {
		if err := os.Chmod(item.path, item.mode&^GroupOtherWrite); err != nil {
			return err
		}
	}
	return nil
}

// EnsureLocalTemplates creates the machine-local templates of the selected components.
func (a *App) EnsureLocalTemplates(selected []string) error {
	for _, template := range []struct {
		component, source, target string
		mode                      os.FileMode
	}{
		{"zsh", "dotfiles/zsh/.config/zsh/secrets.zsh.example", ".config/zsh/secrets.zsh", 0o600},
		{"git", "dotfiles/git/.gitconfig.local.example", ".gitconfig.local", 0o644},
		{"ssh", "dotfiles/ssh/.ssh/config.local.example", ".ssh/config.local", 0o600},
	} {
		target := filepath.Join(a.Home, template.target)
		if !slices.Contains(selected, template.component) || exists(target) {
			continue
		}
		// A link to nothing: a copy would create its target, wherever it points (outside the home too).
		if isLink(target) {
			a.Runner.Logf("Not creating local template %s: it is a symbolic link to nothing; remove it or create "+
				"what it points to", target)
			continue
		}
		a.Runner.Logf("Creating local template %s", target)
		if a.Runner.DryRun {
			continue
		}
		if err := a.EnsureDirectory(filepath.Dir(target)); err != nil {
			return err
		}
		if err := bsync.Copy2(filepath.Join(a.RepoRoot, template.source), target); err != nil {
			return err
		}
		if err := os.Chmod(target, template.mode); err != nil {
			return err
		}
	}
	return nil
}

// KdashTheme is the kdash theme the kubernetes-azure component seeds (#610): sofka's palette on kdash's custom_theme.
const KdashTheme = "dotfiles/kdash/.config/kdash/config.yaml"

// KdashConfig is kdash's config.yaml under the home per platform: dirs::config_dir()/kdash/config.yaml (kdash 2.1.2,
// src/config.rs); KDASH_CONFIG and XDG_CONFIG_HOME, read by kdash at run time, are not followed.
var KdashConfig = map[string]string{
	"darwin": "Library/Application Support/kdash/config.yaml",
	"linux":  ".config/kdash/config.yaml",
}

// publishKdashTheme puts the prepared copy in place without replacing anything: link(2) fails with EEXIST on whatever
// is at the target (a file, a link, live or dangling, a directory) and never follows it. A variable for the race test.
var publishKdashTheme = os.Link

// SeedKdashTheme writes the managed kdash theme where kdash has no config.yaml (#610). Anything already there (a file
// of the user's or an earlier seed they edited, a link, even to a copy of the theme, a directory, a FIFO) is theirs:
// left untouched, with one line; a regular file equal to the managed one says nothing. The copy is written whole to a
// temporary file beside the target, then linked into place, so the target is the complete theme or nothing: what
// appeared there meanwhile is left untouched too. The installer never rewrites a seeded copy.
func (a *App) SeedKdashTheme() error {
	relative, ok := KdashConfig[a.Platform.Key]
	if !ok {
		return nil
	}
	source := filepath.Join(a.RepoRoot, KdashTheme)
	target := filepath.Join(a.Home, relative)
	leave := func() {
		a.Runner.Logf("Leaving %s untouched: kdash's config there is yours; the managed theme (sofka's palette) is "+
			"%s, seeded only where kdash has none (move yours away to have it seeded)", target, KdashTheme)
	}
	info, err := os.Lstat(target)
	if err == nil {
		if !info.Mode().IsRegular() || !a.FilesMatch(source, target) {
			leave()
		}
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	seeded := func() { a.Runner.Logf("Seeding %s: kdash's theme, sofka's palette (yours from now on)", target) }
	if a.Runner.DryRun {
		seeded()
		return nil
	}
	data, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	if err := a.EnsureDirectory(filepath.Dir(target)); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(target), ".config.yaml.loomatic-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	_, err = temp.Write(data)
	if err == nil {
		err = temp.Sync()
	}
	if closed := temp.Close(); err == nil {
		err = closed
	}
	if err == nil {
		err = os.Chmod(temp.Name(), 0o644)
	}
	if err != nil {
		return err
	}
	if err := publishKdashTheme(temp.Name(), target); errors.Is(err, fs.ErrExist) {
		leave()
		return nil
	} else if err != nil {
		return err
	}
	seeded()
	return nil
}

// RefreshAntidoteStatic moves antidote's static bundle into this run's backup when the sync changed
// ~/.zsh_plugins.txt.
func (a *App) RefreshAntidoteStatic(pluginsChanged bool) error {
	var present []string
	for _, relative := range AntidoteStatic {
		if isFile(filepath.Join(a.Home, relative)) {
			present = append(present, relative)
		}
	}
	if !pluginsChanged || len(present) == 0 {
		return nil
	}
	a.Runner.Logf("Refreshing antidote's static bundle ~/%s (~/.zsh_plugins.txt changed); antidote rebuilds it at the "+
		"next shell", AntidoteStatic[0])
	for _, relative := range present {
		if err := a.BackupPath(filepath.Join(a.Home, relative), false); err != nil {
			return err
		}
	}
	return nil
}

// ClearZshRuntimeArtifacts removes the stale compiled zsh files and completion dumps.
func (a *App) ClearZshRuntimeArtifacts() error {
	stale := []string{filepath.Join(a.Home, ".zshenv.zwc"), filepath.Join(a.Home, ".zprofile.zwc"),
		filepath.Join(a.Home, ".zshrc.zwc")}
	dumps, _ := filepath.Glob(filepath.Join(a.Home, ".zcompdump*"))
	sort.Strings(dumps)
	removed := false
	for _, path := range append(stale, dumps...) {
		if !exists(path) {
			continue
		}
		removed = true
		a.Runner.Logf("Removing stale zsh runtime artifact %s", path)
		if !a.Runner.DryRun {
			if err := os.Remove(path); err != nil {
				return err
			}
		}
	}
	if !removed {
		a.Runner.Log("No stale zsh runtime artifacts found")
	}
	return nil
}

func itoa(value int) string { return strconv.Itoa(value) }
