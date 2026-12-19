package app

// test_bootstrap_backups.py's install tests: a conflict is copied into this run's directory mirroring the home, a
// successful install prunes and a failed one does not, and a synced directory's unmanaged paths are backed up before
// they go. Python watches os.replace and shutil.move to show a copy, never a move; here the backup's inode differs
// from the original's (a copy) and the live file's too (replaced by one rename).

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/backups"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

const postingTarget = ".config/posting/config.yaml"

func inode(t *testing.T, path string) uint64 {
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Sys().(*syscall.Stat_t).Ino
}

func installPosting(t *testing.T, home string, dryRun bool) *testApp {
	t.Helper()
	a := newTestApp(t, fixtureRepo(t), home, dryRun, nil)
	installComponents(t, a, "posting")
	return a
}

func TestNothingBackedUpCreatesNoDirectory(t *testing.T) {
	home := tempHome(t)
	a := installPosting(t, home, false)
	if !fileExists(filepath.Join(home, postingTarget)) || fileExists(a.BackupDir) || fileExists(backups.BackupRoot(home)) {
		t.Fatal("a backup directory without a backup")
	}
	if entries, _ := os.ReadDir(home); len(entries) != 2 || entries[0].Name() != ".config" || entries[1].Name() != ".local" {
		t.Fatalf("home %v", entries)
	}
}

func TestAConflictIsCopiedIntoThisRunsDirectoryMirroringTheHome(t *testing.T) {
	repo := fixtureRepo(t)
	home := tempHome(t)
	live := filepath.Join(home, postingTarget)
	writeFile(t, live, []byte("# local\n"), 0o640)
	os.Chmod(live, 0o640)
	if preview := installPosting(t, home, true); !strings.Contains(preview.out.String(), "to "+backups.BackupRoot(home)+"/") ||
		fileExists(backups.BackupRoot(home)) {
		t.Fatal(preview.out.String())
	}
	original := inode(t, live)
	a := installPosting(t, home, false)
	if string(readFile(t, live)) != string(readFile(t, filepath.Join(repo, "dotfiles/posting/.config/posting/config.yaml"))) {
		t.Fatal("not the managed config")
	}
	backup := filepath.Join(a.BackupDir, postingTarget)
	if filepath.Dir(a.BackupDir) != backups.BackupRoot(home) || string(readFile(t, backup)) != "# local\n" || mode(t, backup) != 0o640 {
		t.Fatal("the backup")
	}
	// Copied, never moved: the backup is another inode, and the live file was replaced by a rename.
	if inode(t, backup) == original || inode(t, live) == original {
		t.Fatal("the live file was moved or rewritten in place")
	}
	if !strings.Contains(a.out.String(), "Backing up "+live+" to "+backup) {
		t.Fatal(a.out.String())
	}
	if found, _ := filepath.Glob(filepath.Join(home, ".dotfiles-*")); len(found) > 0 {
		t.Fatal(found)
	}
}

func makeRuns(t *testing.T, home string, count int) []string {
	var out []string
	for index := range count {
		run := filepath.Join(home, backups.Root, "202611"+string(rune('0'+(index+1)/10))+string(rune('0'+(index+1)%10))+"-120000")
		writeFile(t, filepath.Join(run, ".config/old.toml"), []byte("x\n"), 0o644)
		out = append(out, run)
	}
	return out
}

func TestASuccessfulInstallPrunesAndAFailedOneDoesNot(t *testing.T) {
	home := tempHome(t)
	paths := makeRuns(t, home, backups.KeepRuns+1)
	failing := newTestApp(t, fixtureRepo(t), home, false, nil)
	failing.stubs = &Stubs{Doctor: func(*App, []string, bool) *py.Object { return py.NewObject("issues", []any{"boom"}) }}
	if err := failing.ApplyInstall([]string{"posting"}, true); !asError(err, new(*bootstrapError)) {
		t.Fatalf("got %v", err)
	}
	for _, path := range paths {
		if !fileExists(path) {
			t.Fatal("a failed install pruned")
		}
	}
	writeFile(t, filepath.Join(home, postingTarget), []byte("# local\n"), 0o644)
	a := installPosting(t, home, false)
	// This run's directory is the newest and counts toward the ten.
	if fileExists(paths[0]) || fileExists(paths[1]) || !isDir(a.BackupDir) {
		t.Fatal("the two oldest runs were not pruned")
	}
	for _, path := range paths[2:] {
		if !fileExists(path) {
			t.Fatal("a recent run was pruned")
		}
	}
	if !strings.Contains(a.out.String(), "Removed 2 old backup run(s) from "+backups.BackupRoot(home)) {
		t.Fatal(a.out.String())
	}
}

type editorFixture struct {
	repo, home, target, outside string
	manifest                    *py.Object
}

func newEditorFixture(t *testing.T, root string, extra *py.Object) *editorFixture {
	f := &editorFixture{filepath.Join(root, "repo"), filepath.Join(root, "home"), filepath.Join(root, "home/.config/editor"),
		filepath.Join(root, "outside"), nil}
	source := filepath.Join(f.repo, "editor/.config/editor")
	for path, text := range map[string]string{filepath.Join(source, "init.lua"): "-- managed init\n",
		filepath.Join(source, "lua/managed/core.lua"):        "return { managed = true }\n",
		filepath.Join(f.target, "init.lua"):                  "-- previous init\n",
		filepath.Join(f.target, "unmanaged.lua"):             "-- user top-level config\n",
		filepath.Join(f.target, "plugins/oil.lua"):           "return { 'stevearc/oil.nvim' }\n",
		filepath.Join(f.target, "lua/custom/opencode.lua"):   "return { 'opencode' }\n",
		filepath.Join(f.target, "lua/custom/nested/fff.lua"): "return { 'fff' }\n",
		filepath.Join(f.target, "local/machine.lua"):         "-- excluded machine-local config\n",
		filepath.Join(f.outside, "secret.lua"):               "-- external target, must stay untouched\n",
		filepath.Join(f.home, ".config/other/untouched.txt"): "sibling config outside the plan\n",
		filepath.Join(f.home, ".unrelated.txt"):              "home root file outside the plan\n"} {
		writeFile(t, path, []byte(text), 0o644)
	}
	if err := os.Symlink(filepath.Join(f.outside, "secret.lua"), filepath.Join(f.target, "external-link.lua")); err != nil {
		t.Fatal(err)
	}
	components := py.NewObject("editor", py.NewObject("kind", "sync", "sync_roots", []any{py.NewObject("source",
		"editor/.config/editor", "target", "~/.config/editor", "type", "dir", "delete", true, "exclude", []any{"local/***"})}))
	if extra != nil {
		components.Update(extra)
	}
	f.manifest = py.NewObject("components", components)
	return f
}

type entry struct {
	kind, value string
	ino         uint64
}

func snapshotTree(t *testing.T, root string) map[string]entry {
	out := map[string]entry{}
	_ = filepath.WalkDir(root, func(path string, item fs.DirEntry, err error) error {
		if err != nil || path == root {
			return nil
		}
		relative, _ := filepath.Rel(root, path)
		info, _ := os.Lstat(path)
		ino := info.Sys().(*syscall.Stat_t).Ino
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			target, _ := os.Readlink(path)
			out[relative] = entry{"symlink", target, ino}
		case info.IsDir():
			out[relative] = entry{"dir", "", ino}
		default:
			out[relative] = entry{"file", string(readFile(t, path)), ino}
		}
		return nil
	})
	return out
}

func assertLoggedMovedToBackup(t *testing.T, output string, paths []string, backupDir string) {
	t.Helper()
	for _, path := range paths {
		var matching []string
		for _, line := range strings.Split(output, "\n") {
			if strings.Contains(line, path) {
				matching = append(matching, line)
			}
		}
		moved := false
		for _, line := range matching {
			lowered := strings.ToLower(line)
			moved = moved || strings.Contains(lowered, "mov") && (strings.Contains(lowered, "backup") || strings.Contains(line, backupDir))
			if strings.Contains(lowered, "removing unmanaged path") && !strings.Contains(lowered, "backup") &&
				!strings.Contains(line, backupDir) {
				t.Fatalf("plain deletion log line remained for %s: %q", path, line)
			}
		}
		if !moved {
			t.Fatalf("log lines for %s did not say it moved to the backup: %q\n%s", path, matching, output)
		}
	}
}

func (f *editorFixture) removed() []string {
	return []string{filepath.Join(f.target, "unmanaged.lua"), filepath.Join(f.target, "plugins"),
		filepath.Join(f.target, "lua/custom"), filepath.Join(f.target, "external-link.lua")}
}

func TestUnmanagedFileAndSubdirectoryAreBackedUpWithHomeRelativeLayout(t *testing.T) {
	f := newEditorFixture(t, tempHome(t), nil)
	before := snapshotTree(t, f.target)
	a := manifestApp(t, f.repo, f.home, f.manifest)
	installComponents(t, a, "editor")
	for path, text := range map[string]string{"init.lua": "-- managed init\n", "lua/managed/core.lua": "return { managed = true }\n",
		"local/machine.lua": "-- excluded machine-local config\n"} {
		if string(readFile(t, filepath.Join(f.target, path))) != text {
			t.Fatalf("%s", path)
		}
	}
	for _, removed := range f.removed() {
		if _, err := os.Lstat(removed); err == nil {
			t.Fatalf("unmanaged path survived sync: %s", removed)
		}
	}
	for path, text := range map[string]string{filepath.Join(f.home, ".config/other/untouched.txt"): "sibling config outside the plan\n",
		filepath.Join(f.home, ".unrelated.txt"): "home root file outside the plan\n",
		filepath.Join(f.outside, "secret.lua"):  "-- external target, must stay untouched\n"} {
		if string(readFile(t, path)) != text {
			t.Fatalf("%s changed", path)
		}
	}
	if filepath.Dir(a.BackupDir) != backups.BackupRoot(f.home) || !isDir(a.BackupDir) {
		t.Fatalf("run backup directory was not created: %s", a.BackupDir)
	}
	backedUp := filepath.Join(a.BackupDir, ".config/editor")
	for path, text := range map[string]string{"unmanaged.lua": "-- user top-level config\n", "plugins/oil.lua": "return { 'stevearc/oil.nvim' }\n",
		"lua/custom/opencode.lua": "return { 'opencode' }\n", "lua/custom/nested/fff.lua": "return { 'fff' }\n"} {
		if string(readFile(t, filepath.Join(backedUp, path))) != text {
			t.Fatalf("backup %s", path)
		}
		// Copied, not moved out of the live tree before the root swap.
		if inode(t, filepath.Join(backedUp, path)) == before[path].ino {
			t.Fatalf("%s was moved out of the live tree", path)
		}
	}
	if target, err := os.Readlink(filepath.Join(backedUp, "external-link.lua")); err != nil || target != filepath.Join(f.outside, "secret.lua") {
		t.Fatalf("link backup %q %v", target, err)
	}
	if fileExists(filepath.Join(backedUp, "local")) || fileExists(filepath.Join(a.BackupDir, ".config/other")) ||
		fileExists(filepath.Join(a.BackupDir, ".unrelated.txt")) {
		t.Fatal("an excluded or outside path was backed up")
	}
	_ = filepath.WalkDir(backedUp, func(path string, item fs.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(item.Name(), ".1") {
			t.Fatalf("unexpected duplicate collision backup: %s", path)
		}
		return nil
	})
	assertLoggedMovedToBackup(t, a.out.String(), f.removed(), a.BackupDir)
	// A repeat sync with no remaining unmanaged paths creates no new backup directory.
	repeat := manifestApp(t, f.repo, f.home, f.manifest)
	installComponents(t, repeat, "editor")
	if fileExists(repeat.BackupDir) {
		t.Fatal("clean repeat sync created an empty backup directory")
	}
}

func TestDryRunSyncedDirectoryRemovesAndCopiesNothing(t *testing.T) {
	f := newEditorFixture(t, tempHome(t), nil)
	beforeHome, beforeOutside := snapshotTree(t, f.home), snapshotTree(t, f.outside)
	var out strings.Builder
	a, err := New(f.repo, f.home, f.manifest, true, Deps{Stdout: &out, Stderr: &out})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.ApplyInstall([]string{"editor"}, true); err != nil {
		t.Fatal(err)
	}
	if fileExists(a.BackupDir) || fileExists(backups.BackupRoot(f.home)) {
		t.Fatal("dry run created a backup directory")
	}
	if !reflect.DeepEqual(snapshotTree(t, f.home), beforeHome) || !reflect.DeepEqual(snapshotTree(t, f.outside), beforeOutside) {
		t.Fatal("dry run modified the home or outside")
	}
	assertLoggedMovedToBackup(t, out.String(), f.removed(), a.BackupDir)
}

func TestAFailedInstallKeepsTheBackupsOfTheUnmanagedPathsItRemoved(t *testing.T) {
	root := tempHome(t)
	writeFile(t, filepath.Join(root, "repo/later.conf"), []byte("later=1\n"), 0o644)
	f := newEditorFixture(t, root, py.NewObject("later", py.NewObject("kind", "sync", "sync_roots",
		[]any{py.NewObject("source", "later.conf", "target", "~/.config/later.conf", "type", "file")})))
	a := manifestApp(t, f.repo, f.home, f.manifest)
	verified := false
	a.stubs = &Stubs{Sync: func(a *App, name string) error {
		if name != "later" {
			return a.SyncComponent(name)
		}
		for _, gone := range []string{"unmanaged.lua", "plugins", "lua/custom"} {
			if fileExists(filepath.Join(f.target, gone)) {
				t.Errorf("%s still in the live tree", gone)
			}
		}
		backedUp := filepath.Join(a.BackupDir, ".config/editor")
		for path, text := range map[string]string{"unmanaged.lua": "-- user top-level config\n",
			"plugins/oil.lua": "return { 'stevearc/oil.nvim' }\n", "lua/custom/opencode.lua": "return { 'opencode' }\n",
			"lua/custom/nested/fff.lua": "return { 'fff' }\n"} {
			if data, err := os.ReadFile(filepath.Join(backedUp, path)); err != nil || string(data) != text {
				t.Errorf("%s was not backed up before later failure", path)
			}
		}
		verified = true
		return &os.PathError{Op: "sync", Path: filepath.Join(f.home, ".config/later.conf"), Err: errors.New("injected later component failure")}
	}}
	if err := a.ApplyInstall([]string{"editor", "later"}, true); err == nil || !strings.Contains(err.Error(), "injected later component failure") {
		t.Fatalf("got %v", err)
	}
	if !verified {
		t.Fatal("the later component never ran")
	}
	if !strings.Contains(a.out.String(), "[bootstrap] The install did not finish: the files it already synced were not "+
		"rolled back; the replaced files are backed up in "+a.BackupDir+"; fix the error and rerun installer/sync.py install\n") {
		t.Fatal(a.out.String())
	}
	backedUp := filepath.Join(a.BackupDir, ".config/editor")
	for path, text := range map[string]string{"unmanaged.lua": "-- user top-level config\n", "plugins/oil.lua": "return { 'stevearc/oil.nvim' }\n",
		"lua/custom/opencode.lua": "return { 'opencode' }\n", "lua/custom/nested/fff.lua": "return { 'fff' }\n"} {
		if string(readFile(t, filepath.Join(backedUp, path))) != text {
			t.Fatalf("the failed install removed its backup of %s", path)
		}
	}
	if target, _ := os.Readlink(filepath.Join(backedUp, "external-link.lua")); target != filepath.Join(f.outside, "secret.lua") {
		t.Fatal("link backup")
	}
	if string(readFile(t, filepath.Join(f.target, "local/machine.lua"))) != "-- excluded machine-local config\n" ||
		fileExists(filepath.Join(f.home, ".config/later.conf")) ||
		string(readFile(t, filepath.Join(f.home, ".config/other/untouched.txt"))) != "sibling config outside the plan\n" ||
		string(readFile(t, filepath.Join(f.home, ".unrelated.txt"))) != "home root file outside the plan\n" ||
		string(readFile(t, filepath.Join(f.outside, "secret.lua"))) != "-- external target, must stay untouched\n" {
		t.Fatal("an excluded or outside path changed")
	}
}
