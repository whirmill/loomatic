package app

// test_bootstrap_sync.py (its BootstrapApp cases): a dry-run directory sync logs the real plan's actions, a target
// root is inventoried once per run and never for a single-file sync, and the retired Elixir's manual removal is
// printed while the install record names it. Python's patches of Path.rglob and of
// materialize_repo_backed_paths_under are the walkTree variable here; its patches of shutil.which and
// available_installers a PATH of stubs and the availableInstallers variable.

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/bsync"
	"github.com/whirmill/loomatic/tools/installer/internal/platforms"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/runner"
)

func emptyManifestApp(t *testing.T, repo, home string, dryRun bool, environ []string) *testApp {
	t.Helper()
	var out, errs bytes.Buffer
	a, err := New(repo, home, py.NewObject(), dryRun, Deps{Stdout: &out, Stderr: &errs, Environ: environ})
	if err != nil {
		t.Fatal(err)
	}
	return &testApp{a, &out, &errs}
}

func TestDryRunDirectoryPlanMatchesRealActions(t *testing.T) {
	root := tempHome(t)
	source, target := filepath.Join(root, "source"), filepath.Join(root, "target")
	writeFile(t, filepath.Join(source, "managed"), []byte("new"), 0o644)
	writeFile(t, filepath.Join(target, "managed"), []byte("old"), 0o644)
	writeFile(t, filepath.Join(target, "stale"), []byte("old"), 0o644)
	plan := bsync.PlanDirectorySync(source, target, true, nil)
	dry := emptyManifestApp(t, root, filepath.Join(root, "home"), true, nil)
	if err := dry.SyncDirectory(source, target, true, nil); err != nil {
		t.Fatal(err)
	}
	logged := strings.Split(dry.out.String(), "\n")
	for _, relative := range plan.Files {
		line := "Syncing file " + filepath.Join(target, relative) + " from " + filepath.Join(source, relative)
		if !slices.ContainsFunc(logged, func(item string) bool { return strings.Contains(item, line) }) {
			t.Errorf("dry-run output omitted planned file sync for %s: %q", relative, logged)
		}
	}
	for _, relative := range plan.Removals {
		removed := filepath.Join(target, relative)
		if !slices.ContainsFunc(logged, func(line string) bool {
			lower := strings.ToLower(line)
			return strings.Contains(line, removed) && strings.Contains(lower, "mov") &&
				(strings.Contains(lower, "backup") || strings.Contains(line, dry.BackupDir))
		}) {
			t.Errorf("dry-run output did not report moving unmanaged path %s to backup: %q", removed, logged)
		}
	}
	if fileExists(dry.BackupDir) {
		t.Error("dry-run created a backup directory")
	}
	if string(readFile(t, filepath.Join(target, "stale"))) != "old" {
		t.Error("dry-run modified the target directory")
	}
	if err := bsync.ApplyPlan(plan, bsync.Copy2); err != nil {
		t.Fatal(err)
	}
	if string(readFile(t, filepath.Join(target, "managed"))) != "new" {
		t.Error("real plan did not apply dry-run update")
	}
	if fileExists(filepath.Join(target, "stale")) {
		t.Error("real plan did not apply dry-run deletion")
	}
}

// countWalks counts walkTree's inventories of root for the test's duration.
func countWalks(t *testing.T, root string) *int {
	t.Helper()
	calls := 0
	saved := walkTree
	t.Cleanup(func() { walkTree = saved })
	resolved, _ := filepath.EvalSymlinks(root)
	walkTree = func(path string, fn fs.WalkDirFunc) error {
		if got, _ := filepath.EvalSymlinks(path); got == resolved {
			calls++
		}
		return saved(path, fn)
	}
	return &calls
}

func TestRepoBackedRootIsInventoriedOncePerRun(t *testing.T) {
	root := tempHome(t)
	inventory := filepath.Join(root, "inventory")
	if err := os.MkdirAll(inventory, 0o755); err != nil {
		t.Fatal(err)
	}
	a := emptyManifestApp(t, filepath.Join(root, "repo"), filepath.Join(root, "home"), false, nil)
	calls := countWalks(t, inventory)
	for range 2 {
		if err := a.MaterializeRepoBackedPathsUnder(inventory); err != nil {
			t.Fatal(err)
		}
	}
	if *calls != 1 {
		t.Errorf("clean target root was inventoried %d times", *calls)
	}
}

func TestSingleFileSyncDoesNotInventoryUnrelatedSiblings(t *testing.T) {
	root := tempHome(t)
	repo, home := filepath.Join(root, "repo"), filepath.Join(root, "home")
	source, target := filepath.Join(repo, "managed"), filepath.Join(home, ".codex/AGENTS.md")
	writeFile(t, source, []byte("managed\n"), 0o644)
	if err := os.MkdirAll(filepath.Join(filepath.Dir(target), "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	a := emptyManifestApp(t, repo, home, false, nil)
	calls := 0
	saved := walkTree
	t.Cleanup(func() { walkTree = saved })
	walkTree = func(path string, fn fs.WalkDirFunc) error { calls++; return saved(path, fn) }
	if err := a.SyncFile(source, target, false); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Errorf("single-file sync inventoried its parent tree (%d walks)", calls)
	}
	if string(readFile(t, target)) != "managed\n" {
		t.Error("single-file sync failed")
	}
}

// Elixir is no longer a dependency: a package manager's or Mason's copy stays, and the first install after the change
// (the record still names it) prints the command that removes it, running nothing (Loomatic's own ElixirLS release
// is removed by hand: docs/cleanup.md).
func TestRetiredElixirPrintsItsManualRemovalOnce(t *testing.T) {
	repo := fixtureRepo(t)
	root := tempHome(t)
	home, prefix, system := filepath.Join(root, "home"), filepath.Join(root, "homebrew"), filepath.Join(root, "usr/bin")
	for _, formula := range []string{"elixir", "elixir-ls", "erlang"} {
		if err := os.MkdirAll(filepath.Join(prefix, "opt", formula), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(home, ".local/share/nvim/mason/packages/elixir-ls"), 0o755); err != nil {
		t.Fatal(err)
	}
	stub := []byte("#!/bin/sh\nexit 99\n")
	writeFile(t, filepath.Join(prefix, "bin/brew"), stub, 0o755)
	writeFile(t, filepath.Join(system, "elixir"), stub, 0o755)
	writeFile(t, filepath.Join(home, ".local/bin/elixir-ls"), stub, 0o755)
	a := newTestApp(t, repo, home, false, nil)
	writeFile(t, a.InstallRecordPath(), []byte(`{"format": 1, "components": ["nvim"], "dependencies": ["git", "elixir", "lsp-elixir"]}`), 0o644)
	a.Runner.Fake = func(command []string, _ runner.Options) (runner.Result, error) {
		t.Fatalf("a process ran: %v", command)
		return runner.Result{}, nil
	}
	saved := availableInstallers
	t.Cleanup(func() { availableInstallers = saved })
	notices := func(installers []string) []string {
		availableInstallers = func(platforms.Platform) []string { return installers }
		path := []string{system, filepath.Join(home, ".local/bin")}
		if slices.Contains(installers, "brew") {
			path = append([]string{filepath.Join(prefix, "bin")}, path...)
		}
		a.environ = []string{"PATH=" + strings.Join(path, ":"), "HOME=" + home}
		a.out.Reset()
		a.ReportRetiredElixir()
		var found []string
		for _, line := range strings.Split(a.out.String(), "\n") {
			if _, after, ok := strings.Cut(line, "remove them with: "); ok {
				found = append(found, after)
			}
		}
		return found
	}
	mason := `nvim --headless "+MasonUninstall elixir-ls" +qa`
	if got := notices([]string{"brew"}); !slices.Equal(got, []string{"brew uninstall elixir-ls elixir",
		"brew uninstall erlang (Homebrew refuses while another formula needs it)", mason}) {
		t.Errorf("macOS: %q", got)
	}
	// Linux: the system elixir; Loomatic's own ~/.local/bin/elixir-ls link is no package.
	if got := notices([]string{"apt-get"}); !slices.Equal(got, []string{"sudo apt-get remove elixir", mason}) {
		t.Errorf("apt: %q", got)
	}
	writeFile(t, filepath.Join(system, "elixir-ls"), stub, 0o755)
	if got := notices([]string{"yay", "pacman"}); !slices.Equal(got, []string{"yay -Rs elixir-ls elixir", mason}) {
		t.Errorf("yay: %q", got)
	}
	// Once the record no longer names Elixir, nothing more is printed.
	if err := a.WriteInstallRecord([]string{"nvim"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(readFile(t, a.InstallRecordPath())), "elixir") {
		t.Error("the install record kept Elixir")
	}
	if got := notices([]string{"brew"}); len(got) != 0 {
		t.Errorf("the notice repeats after the record dropped Elixir: %q", got)
	}
}
