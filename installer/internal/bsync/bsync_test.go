package bsync

// test_bootstrap_sync.py (its bootstrap_sync cases): the directory sync plan (one traversal of each root, exclusions,
// Python caches) and its application, and the atomic write. Python's patches of os.walk, Path.rglob and os.replace
// are the readDir, walkDir and rename variables here.

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func exists(path string) bool { _, err := os.Lstat(path); return err == nil }

func trees(t *testing.T) (string, string) {
	root := t.TempDir()
	source, target := filepath.Join(root, "source"), filepath.Join(root, "target")
	for _, dir := range []string{source, target} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return source, target
}

func copyOnly(source, destination string) error { return Copy2(source, destination) }

func TestDirectoryPlanInventoriesEachRootOnce(t *testing.T) {
	source, target := trees(t)
	write(t, filepath.Join(source, "nested/new"), "new")
	write(t, filepath.Join(target, "stale"), "stale")
	reads := map[string]int{}
	inventories := 0
	savedRead, savedWalk := readDir, walkDir
	t.Cleanup(func() { readDir, walkDir = savedRead, savedWalk })
	readDir = func(name string) ([]os.DirEntry, error) { reads[name]++; return savedRead(name) }
	walkDir = func(root string, fn fs.WalkDirFunc) error {
		if root == target {
			inventories++
		}
		return savedWalk(root, fn)
	}
	plan := PlanDirectorySync(source, target, true, nil)
	// One os.walk of the source: each of its directories is read once.
	for name, count := range reads {
		if count != 1 {
			t.Errorf("source was traversed %d times (%s)", count, name)
		}
	}
	if len(reads) != 2 {
		t.Errorf("source directories read: %v", reads)
	}
	if inventories != 1 {
		t.Errorf("target was inventoried %d times", inventories)
	}
	if !slices.Equal(plan.Files, []string{"nested/new"}) {
		t.Errorf("plan lost source file: %v", plan.Files)
	}
	if !slices.Equal(plan.Removals, []string{"stale"}) {
		t.Errorf("plan lost stale target file: %v", plan.Removals)
	}
}

func TestApplyPlanPreservesExcludedLocalFiles(t *testing.T) {
	source, target := trees(t)
	write(t, filepath.Join(source, "managed"), "new")
	write(t, filepath.Join(target, "managed"), "old")
	write(t, filepath.Join(target, "local"), "keep")
	if err := ApplyPlan(PlanDirectorySync(source, target, true, []string{"local"}), copyOnly); err != nil {
		t.Fatal(err)
	}
	if read(t, filepath.Join(target, "managed")) != "new" {
		t.Error("managed file was not updated")
	}
	if read(t, filepath.Join(target, "local")) != "keep" {
		t.Error("excluded local file was removed")
	}
}

func listDir(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

// Moved from test_bootstrap_download_safety.py's downloaded-file case when the download-file method retired (#171,
// 8f): the component and Codex writes still go through AtomicWriteBytes.
func TestAtomicWriteLeavesNoPartialFileAndSetsTheMode(t *testing.T) {
	target := filepath.Join(t.TempDir(), "data/file.txt")
	saved := rename
	t.Cleanup(func() { rename = saved })
	rename = func(string, string) error { return errors.New("disk full") }
	if err := AtomicWriteBytes(target, []byte("data"), Mode(0o644)); err == nil {
		t.Fatal("a failed rename did not fail the write")
	}
	if names := listDir(t, filepath.Dir(target)); len(names) != 0 {
		t.Errorf("a failed write left a partial file: %v", names)
	}
	write(t, target, "old")
	if err := AtomicWriteBytes(target, []byte("new"), Mode(0o644)); err == nil {
		t.Fatal("a failed rename did not fail the write")
	}
	if read(t, target) != "old" || !slices.Equal(listDir(t, filepath.Dir(target)), []string{"file.txt"}) {
		t.Error("a failed write changed the old file or left a temporary one")
	}
	rename = saved
	if err := AtomicWriteBytes(target, []byte("data"), Mode(0o644)); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(target)
	if err != nil || read(t, target) != "data" || info.Mode().Perm() != 0o644 {
		t.Errorf("the file was not written with mode 0644: %v %v", info, err)
	}
}

func TestDirectoryPlanIgnoresAndRemovesPythonCache(t *testing.T) {
	source, target := trees(t)
	write(t, filepath.Join(source, "scripts/tool.py"), "print('managed')\n")
	write(t, filepath.Join(source, "scripts/__pycache__/tool.pyc"), "source-cache")
	write(t, filepath.Join(target, "scripts/__pycache__/tool.pyc"), "target-cache")
	plan := PlanDirectorySync(source, target, true, nil)
	if !slices.Contains(plan.Files, "scripts/tool.py") {
		t.Error("managed Python source was omitted")
	}
	if slices.Contains(plan.Files, "scripts/__pycache__/tool.pyc") {
		t.Error("Python bytecode was included in the sync plan")
	}
	if err := ApplyPlan(plan, copyOnly); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(target, "scripts/tool.py")) {
		t.Error("managed Python source was not synced")
	}
	if exists(filepath.Join(target, "scripts/__pycache__")) {
		t.Error("stale Python cache survived sync")
	}
}

func TestAuthoritativeDeletionStopsAtExclusionBoundary(t *testing.T) {
	source, target := trees(t)
	write(t, filepath.Join(source, "managed"), "desired")
	write(t, filepath.Join(target, "stale-managed"), "remove")
	write(t, filepath.Join(target, "runtime/state"), "keep")
	plan := PlanDirectorySync(source, target, true, []string{"runtime/***"})
	if !slices.Contains(plan.Removals, "stale-managed") {
		t.Error("managed stale path was not authoritatively removed")
	}
	if slices.Contains(plan.Removals, "runtime/state") {
		t.Error("excluded runtime state crossed deletion boundary")
	}
	if err := ApplyPlan(plan, copyOnly); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(target, "stale-managed")) {
		t.Error("managed stale file remained")
	}
	if read(t, filepath.Join(target, "runtime/state")) != "keep" {
		t.Error("runtime state was removed")
	}
}

// A .pyc file is Path.suffix's: the name's leading dots are no suffix (frozen from Python 3.15's Path(...).suffix).
func TestTransientPythonCacheFollowsPathSuffix(t *testing.T) {
	for relative, want := range map[string]bool{"a.pyc": true, ".pyc.pyc": true, ".pycx.pyc": true, "d/__pycache__/x": true,
		"x.pyc/": true, ".pyc": false, "..pyc": false, "...pyc": false, "a/.pyc": false, "a.pyc.": false, "pyc": false} {
		if got := IsTransientPythonCache(relative); got != want {
			t.Errorf("IsTransientPythonCache(%q) = %v, want %v", relative, got, want)
		}
	}
}
