package app

// Files in the home: backups, repository-backed links, file and directory sync (the Python's bootstrap_app/files.py).

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/whirmill/loomatic/tools/installer/internal/bsync"
	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
	"github.com/whirmill/loomatic/tools/installer/internal/picfg"
	"github.com/whirmill/loomatic/tools/installer/internal/runner"
	"github.com/whirmill/loomatic/tools/installer/internal/skills"
)

// BackupPath moves path into this run's backup; with keep, copies it there and leaves it in place (a copy keeps
// permissions and copies a symlink as a link).
func (a *App) BackupPath(path string, keep bool) error {
	if !lexists(path) {
		return nil
	}
	if a.PathResolvesWithinRepo(path) {
		return runner.Errorf("Refusing to move %s because it resolves inside %s. Bootstrap would mutate tracked "+
			"dotfiles.", path, a.RepoRoot)
	}
	destination := UniqueBackupDestination(filepath.Join(a.BackupDir, PathRelativeToHome(path, a.Home)))
	if err := a.EnsureDirectory(filepath.Dir(destination)); err != nil {
		return err
	}
	a.Runner.Logf("Backing up %s to %s", path, destination)
	if a.Runner.DryRun {
		return nil
	}
	if keep {
		if isDir(path) && !isLink(path) {
			return bsync.CopyTree(path, destination)
		}
		return bsync.CopyLink(path, destination)
	}
	return bsync.Move(path, destination)
}

// BackupBeforeReplace backs up a file the caller then replaces with a rename, so the path is never absent; a real
// directory is still moved away.
func (a *App) BackupBeforeReplace(path string) error {
	return a.BackupPath(path, !(isDir(path) && !isLink(path)))
}

// BackupDirectoryCopy records a directory/file collision without changing the live root (a copy).
func (a *App) BackupDirectoryCopy(path string) error {
	if a.PathResolvesWithinRepo(path) {
		return runner.Errorf("Refusing to back up %s because it resolves inside %s. Bootstrap would mutate tracked "+
			"dotfiles.", path, a.RepoRoot)
	}
	return a.CopyIntoBackup(path, "Backing up {path} to {destination}")
}

// CopyIntoBackup copies path into this run's backup, laid out like the home, logging message ({path},
// {destination}); links are copied as links; a dry run only logs.
func (a *App) CopyIntoBackup(path, message string) error {
	destination := UniqueBackupDestination(filepath.Join(a.BackupDir, PathRelativeToHome(path, a.Home)))
	if err := a.EnsureDirectory(filepath.Dir(destination)); err != nil {
		return err
	}
	a.Runner.Log(strings.ReplaceAll(strings.ReplaceAll(message, "{path}", path), "{destination}", destination))
	if a.Runner.DryRun {
		return nil
	}
	if isDir(path) && !isLink(path) {
		return bsync.CopyTree(path, destination)
	}
	return bsync.CopyLink(path, destination)
}

// BackupDirectoryRemovals copies the unmanaged paths a directory plan removes into this run's backup (the topmost
// only; a transient Python cache is dropped unsaved).
func (a *App) BackupDirectoryRemovals(target string, removals []string) error {
	removed := map[string]bool{}
	for _, item := range removals {
		removed[item] = true
	}
	ordered := slices.Clone(removals)
	sort.Slice(ordered, func(i, j int) bool {
		di, dj := strings.Count(ordered[i], "/"), strings.Count(ordered[j], "/")
		if di != dj {
			return di < dj
		}
		return ordered[i] < ordered[j]
	})
	for _, relative := range ordered {
		covered := false
		for parent := filepath.Dir(relative); parent != "."; parent = filepath.Dir(parent) {
			if removed[parent] {
				covered = true
			}
		}
		if covered || bsync.IsTransientPythonCache(relative) {
			continue
		}
		if err := a.CopyIntoBackup(filepath.Join(target, relative),
			"Moving unmanaged path {path} to the backup {destination}"); err != nil {
			return err
		}
	}
	return nil
}

// PathResolvesWithinRepo reports a path that resolves inside the checkout.
func (a *App) PathResolvesWithinRepo(path string) bool {
	if !lexists(path) {
		return false
	}
	resolved := skills.Resolve(path)
	return resolved == a.RepoRoot || strings.HasPrefix(resolved, strings.TrimSuffix(a.RepoRoot, "/")+"/")
}

// MaterializeRepoBackedSymlink replaces a link into the checkout by a real copy.
func (a *App) MaterializeRepoBackedSymlink(path string) error {
	if !isLink(path) || !a.PathResolvesWithinRepo(path) {
		return nil
	}
	if isDir(path) {
		a.Runner.Logf("Replaced repo-backed directory symlink %s with a real directory", path)
		if a.Runner.DryRun {
			return nil
		}
		temp, err := os.MkdirTemp("", "bootstrap-dir-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(temp)
		packageRoot := filepath.Join(a.Home, ".pi/agent/packages")
		if path == packageRoot || IsRelativeTo(packageRoot, path) || IsRelativeTo(path, packageRoot) {
			// Legacy Pi directory links must not bypass the package file allowlist.
			roots, err := picfg.SourceRoots(a.RepoRoot, a.Home, nil)
			if err != nil {
				return err
			}
			allowed := map[string]bool{}
			managed := map[string]bool{}
			for _, root := range roots {
				if IsRelativeTo(root.Target, packageRoot) && root.Target != packageRoot {
					allowed[root.Target] = true
					relative, _ := filepath.Rel(packageRoot, root.Target)
					managed[filepath.Join(packageRoot, strings.Split(relative, "/")[0])] = true
				}
			}
			ignore := func(directory string, names []string) map[string]bool {
				ignored := map[string]bool{}
				for _, name := range names {
					// The candidate as the copy names it: under path, read as the home's path.
					relative, _ := filepath.Rel(path, filepath.Join(directory, name))
					candidate := filepath.Join(path, relative)
					underManaged := false
					for root := range managed {
						if IsRelativeTo(candidate, root) {
							underManaged = true
						}
					}
					ancestor := false
					for target := range allowed {
						if target != candidate && IsRelativeTo(target, candidate) {
							ancestor = true
						}
					}
					if underManaged && !allowed[candidate] && !ancestor {
						ignored[name] = true
					}
				}
				return ignored
			}
			if err := bsync.CopyTreeFollow(path, temp, ignore); err != nil {
				return err
			}
		} else if err := a.CopyDirectoryContents(path, temp); err != nil {
			return err
		}
		if err := os.Remove(path); err != nil {
			return err
		}
		if err := a.EnsureDirectory(path); err != nil {
			return err
		}
		return a.CopyDirectoryContents(temp, path)
	}
	a.Runner.Logf("Replaced repo-backed file symlink %s with a real file", path)
	if a.Runner.DryRun {
		return nil
	}
	resolved := skills.Resolve(path)
	if !exists(resolved) {
		return os.Remove(path)
	}
	handle, err := os.CreateTemp("", "tmp")
	if err != nil {
		return err
	}
	temp := handle.Name()
	handle.Close()
	defer os.Remove(temp)
	if err := bsync.Copy2(resolved, temp); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	if err := a.EnsureDirectory(filepath.Dir(path)); err != nil {
		return err
	}
	return bsync.Move(temp, path)
}

// MaterializeRepoBackedTargetPath materializes every repository-backed link on the way to path.
func (a *App) MaterializeRepoBackedTargetPath(path string) error {
	if path == a.Home {
		return nil
	}
	relative, err := filepath.Rel(a.Home, path)
	if err != nil || relative == ".." || strings.HasPrefix(relative, "../") {
		return nil
	}
	current := a.Home
	for _, segment := range strings.Split(relative, "/") {
		current = filepath.Join(current, segment)
		if err := a.MaterializeRepoBackedSymlink(current); err != nil {
			return err
		}
	}
	return nil
}

// walkTree is filepath.WalkDir (a variable: the suites count the inventories of a target root).
var walkTree = filepath.WalkDir

// MaterializeRepoBackedPathsUnder materializes every repository-backed link under root, once per run.
func (a *App) MaterializeRepoBackedPathsUnder(root string) error {
	if !exists(root) || a.Runner.DryRun {
		return nil
	}
	root = skills.Resolve(root)
	if a.materializedRoots[root] {
		return nil
	}
	var candidates []string
	_ = walkTree(root, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && path != root {
			candidates = append(candidates, path)
		}
		return nil
	})
	sort.Slice(candidates, func(i, j int) bool {
		di, dj := strings.Count(candidates[i], "/"), strings.Count(candidates[j], "/")
		if di != dj {
			return di < dj
		}
		return candidates[i] < candidates[j]
	})
	for _, path := range candidates {
		if isLink(path) && a.PathResolvesWithinRepo(path) {
			if err := a.MaterializeRepoBackedSymlink(path); err != nil {
				return err
			}
		}
	}
	a.materializedRoots[root] = true
	return nil
}

// CopyDirectoryContents copies source's entries into destination (links followed).
func (a *App) CopyDirectoryContents(source, destination string) error {
	if err := a.EnsureDirectory(destination); err != nil {
		return err
	}
	entries, err := os.ReadDir(source)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		from, to := filepath.Join(source, entry.Name()), filepath.Join(destination, entry.Name())
		if isDir(from) {
			if err := bsync.CopyTreeFollow(from, to, nil); err != nil {
				return err
			}
		} else if err := bsync.Copy2(from, to); err != nil {
			return err
		}
	}
	return nil
}

// InstalledContent is the bytes SyncFile writes at target when they are not the source's own: a Python launcher
// installed into ~/.local/bin starts on the hooks' interpreter link; nil for a copy.
func (a *App) InstalledContent(source, target string) []byte {
	if filepath.Dir(target) != filepath.Join(a.Home, ".local/bin") || !isFile(source) {
		return nil
	}
	content, err := os.ReadFile(source)
	if err != nil {
		return nil
	}
	installed := hconfig.InstalledLauncher(content, a.Home)
	if bytes.Equal(installed, content) {
		return nil
	}
	return installed
}

// FilesMatch reports target already holds what SyncFile installs from source.
func (a *App) FilesMatch(source, target string) bool {
	if !exists(target) || isLink(target) || isDir(target) {
		return false
	}
	current, err := os.ReadFile(target)
	if err != nil {
		return false
	}
	if installed := a.InstalledContent(source, target); installed != nil {
		return bytes.Equal(current, installed)
	}
	data, err := os.ReadFile(source)
	return err == nil && bytes.Equal(current, data)
}

// SyncFile installs source at target in one rename (a backup first when asked and the content differs).
func (a *App) SyncFile(source, target string, backup bool) error {
	if err := a.MaterializeRepoBackedTargetPath(target); err != nil {
		return err
	}
	if err := a.EnsureDirectory(filepath.Dir(target)); err != nil {
		return err
	}
	if isLink(target) && a.PathResolvesWithinRepo(target) {
		if err := a.MaterializeRepoBackedSymlink(target); err != nil {
			return err
		}
	}
	if backup && lexists(target) && !a.FilesMatch(source, target) {
		if err := a.BackupBeforeReplace(target); err != nil {
			return err
		}
	} else if isDir(target) {
		if err := a.BackupPath(target, false); err != nil {
			return err
		}
	}
	a.Runner.Logf("Syncing file %s from %s", target, source)
	if a.Runner.DryRun {
		return nil
	}
	installed := a.InstalledContent(source, target)
	handle, err := os.CreateTemp(filepath.Dir(target), "tmp")
	if err != nil {
		return err
	}
	temp := handle.Name()
	handle.Close()
	defer os.Remove(temp)
	if installed == nil {
		if err := bsync.Copy2(source, temp); err != nil {
			return err
		}
	} else {
		if err := os.WriteFile(temp, installed, 0o600); err != nil {
			return err
		}
		if err := bsync.CopyStat(source, temp); err != nil {
			return err
		}
	}
	// One rename: the old file (or link) stays at target until the new one replaces it.
	return os.Rename(temp, target)
}

// SyncRendered is SyncFile for a file rendered at install time (a root contract with this home's profile).
func (a *App) SyncRendered(content []byte, target, source string, backup bool) error {
	if err := a.MaterializeRepoBackedTargetPath(target); err != nil {
		return err
	}
	if err := a.EnsureDirectory(filepath.Dir(target)); err != nil {
		return err
	}
	if isLink(target) && a.PathResolvesWithinRepo(target) {
		if err := a.MaterializeRepoBackedSymlink(target); err != nil {
			return err
		}
	}
	current, hasCurrent := CurrentBytes(target)
	if backup && lexists(target) && (!hasCurrent || !bytes.Equal(current, content)) {
		if err := a.BackupBeforeReplace(target); err != nil {
			return err
		}
	} else if isDir(target) {
		if err := a.BackupPath(target, false); err != nil {
			return err
		}
	}
	a.Runner.Logf("Syncing file %s rendered from %s", target, source)
	if a.Runner.DryRun {
		return nil
	}
	return bsync.AtomicWriteBytes(target, content, bsync.Mode(0o644))
}

// SyncDirectory synchronizes a directory from a precomputed plan in one root swap.
func (a *App) SyncDirectory(source, target string, deleteStale bool, exclude []string) error {
	if err := a.MaterializeRepoBackedTargetPath(target); err != nil {
		return err
	}
	if exists(target) && !isDir(target) {
		if err := a.BackupPath(target, false); err != nil {
			return err
		}
	}
	if err := a.MaterializeRepoBackedPathsUnder(target); err != nil {
		return err
	}
	plan := bsync.PlanDirectorySync(source, target, deleteStale, exclude)
	for _, relative := range plan.Files {
		collision := filepath.Join(target, relative)
		if isDir(collision) && !isLink(collision) {
			if err := a.BackupDirectoryCopy(collision); err != nil {
				return err
			}
		}
	}
	for _, relative := range plan.Files {
		a.Runner.Logf("Syncing file %s from %s", filepath.Join(target, relative), filepath.Join(source, relative))
	}
	if err := a.BackupDirectoryRemovals(target, plan.Removals); err != nil {
		return err
	}
	if !a.Runner.DryRun {
		// A stop by SIGTERM or SIGHUP ends the sync between two files: ApplyPlan then removes its staging and leaves
		// the live directory as it was (Python's signal handler raises inside the copy).
		return bsync.ApplyPlan(plan, func(source, destination string) error {
			if err := a.checkTerminated(); err != nil {
				return err
			}
			if err := directoryCopy(a, source, destination); err != nil {
				return err
			}
			return a.checkTerminated()
		})
	}
	return nil
}

// directoryCopy copies one file of a directory sync (a variable: the suites pause a run inside it).
var directoryCopy = func(_ *App, source, destination string) error { return bsync.Copy2(source, destination) }
