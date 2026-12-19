package backups

// test_bootstrap_backups.py's BackupDirectoryTests: one run directory under ~/.local/state/loomatic/backups, named
// and created only when needed, and retention of the 10 most recent runs that never reaches outside the root.

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

func temp(t *testing.T) string {
	raw, _ := os.MkdirTemp("", "b")
	t.Cleanup(func() { os.RemoveAll(raw) })
	resolved, _ := filepath.EvalSymlinks(raw)
	return resolved
}

// makeRuns is count run directories, oldest first, each holding a file.
func makeRuns(t *testing.T, home string, count int) []string {
	var out []string
	for index := range count {
		run := filepath.Join(home, Root, fmt.Sprintf("202611%02d-120000", index+1))
		os.MkdirAll(filepath.Join(run, ".config"), 0o777)
		os.WriteFile(filepath.Join(run, ".config/old.toml"), []byte(fmt.Sprintf("%d\n", index)), 0o644)
		out = append(out, run)
	}
	return out
}

func isDir(path string) bool { info, err := os.Lstat(path); return err == nil && info.IsDir() }

func TestRunDirectoryIsTimestampedUnderTheStateRoot(t *testing.T) {
	home := temp(t)
	now := time.Date(2026, 11, 27, 9, 5, 7, 0, time.Local)
	first, err := RunBackupDir(home, now, "")
	if err != nil || first != filepath.Join(home, ".local/state/loomatic/backups/20261127-090507") || lexists(first) {
		t.Fatalf("%s %v", first, err)
	}
	if labeled, _ := RunBackupDir(home, now, "codex"); filepath.Base(labeled) != "20261127-090507-codex" {
		t.Fatal(labeled)
	}
	os.MkdirAll(first, 0o777)
	if second, _ := RunBackupDir(home, now, ""); filepath.Base(second) != "20261127-090507-2" {
		t.Fatal(second)
	}
	if _, err := RunBackupDir(home, now, "../escape"); err == nil {
		t.Fatal("an escaping label was accepted")
	}
}

func TestElevenRunsKeepTheTenMostRecentAndNothingOutside(t *testing.T) {
	base := temp(t)
	home, outside := filepath.Join(base, "home"), filepath.Join(base, "outside")
	os.MkdirAll(filepath.Join(outside, "keep"), 0o777)
	os.WriteFile(filepath.Join(outside, "keep/file"), []byte("precious\n"), 0o644)
	paths := makeRuns(t, home, KeepRuns+1)
	// The oldest run links out of the root: removing the run must leave the target alone.
	os.Symlink(filepath.Join(outside, "keep"), filepath.Join(paths[0], "link"))
	root := filepath.Join(home, Root)
	// Entries that are not run directories stay, even when older by name.
	os.Symlink(outside, filepath.Join(root, "20200101-000000-alias"))
	os.WriteFile(filepath.Join(root, "notes.txt"), []byte("mine\n"), 0o644)
	os.Mkdir(filepath.Join(root, "manual"), 0o777)
	os.Mkdir(filepath.Join(home, ".dotfiles-prestow-20261101"), 0o777)
	var lines []string
	logf := func(line string) { lines = append(lines, line) }
	if removed := Prune(home, KeepRuns, "", false, logf); !reflect.DeepEqual(removed, []string{filepath.Base(paths[0])}) {
		t.Fatalf("removed %v", removed)
	}
	entries, _ := os.ReadDir(root)
	var dirs []string
	for _, entry := range entries {
		if entry.IsDir() {
			dirs = append(dirs, entry.Name())
		}
	}
	var want []string
	for _, path := range paths[1:] {
		want = append(want, filepath.Base(path))
	}
	want = append(want, "manual")
	slices.Sort(want)
	if !reflect.DeepEqual(dirs, want) {
		t.Fatalf("dirs %v", dirs)
	}
	if data, _ := os.ReadFile(filepath.Join(outside, "keep/file")); string(data) != "precious\n" {
		t.Fatal("the link's target was removed")
	}
	if info, err := os.Lstat(filepath.Join(root, "20200101-000000-alias")); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the alias link")
	}
	if !lexists(filepath.Join(root, "notes.txt")) || !isDir(filepath.Join(home, ".dotfiles-prestow-20261101")) {
		t.Fatal("an entry that is no run was removed")
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "Removed 1 old backup run(s) from "+root+", keeping the 10 most "+
		"recent: "+filepath.Base(paths[0])) {
		t.Fatalf("lines %q", lines)
	}
	lines = nil
	if removed := Prune(home, KeepRuns, "", false, logf); len(removed) > 0 || len(lines) > 0 {
		t.Fatalf("%v %q", removed, lines)
	}
}

func TestDryRunNamesWithoutRemovingAndTheCurrentRunIsKept(t *testing.T) {
	home := temp(t)
	paths := makeRuns(t, home, KeepRuns+2)
	var lines []string
	logf := func(line string) { lines = append(lines, line) }
	if removed := Prune(home, KeepRuns, "", true, logf); !reflect.DeepEqual(removed, []string{filepath.Base(paths[0]),
		filepath.Base(paths[1])}) {
		t.Fatalf("removed %v", removed)
	}
	for _, path := range paths {
		if !isDir(path) {
			t.Fatal("a dry run removed a run")
		}
	}
	if !strings.HasPrefix(lines[0], "Would remove 2 old backup run(s)") {
		t.Fatalf("lines %q", lines)
	}
	if removed := Prune(home, KeepRuns, paths[0], false, logf); !reflect.DeepEqual(removed, []string{filepath.Base(paths[1])}) ||
		!isDir(paths[0]) {
		t.Fatalf("removed %v", removed)
	}
}

func TestASymlinkedRootIsNeverPruned(t *testing.T) {
	base := temp(t)
	elsewhere := filepath.Join(base, "elsewhere")
	makeRuns(t, elsewhere, KeepRuns+3)
	home := filepath.Join(base, "home")
	os.MkdirAll(filepath.Dir(filepath.Join(home, Root)), 0o777)
	os.Symlink(filepath.Join(elsewhere, Root), filepath.Join(home, Root))
	var lines []string
	logf := func(line string) { lines = append(lines, line) }
	if removed := Prune(home, KeepRuns, "", false, logf); len(removed) > 0 {
		t.Fatalf("removed %v", removed)
	}
	if entries, _ := os.ReadDir(filepath.Join(elsewhere, Root)); len(entries) != KeepRuns+3 {
		t.Fatal("runs behind the link were removed")
	}
	if !strings.Contains(lines[0], "not a real directory") {
		t.Fatalf("lines %q", lines)
	}
	if removed := Prune(filepath.Join(base, "absent"), KeepRuns, "", false, logf); len(removed) > 0 || len(lines) != 1 {
		t.Fatal("no root: silent")
	}
}
