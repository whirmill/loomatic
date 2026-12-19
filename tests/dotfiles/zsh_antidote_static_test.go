package dotfiles

// The port of test_zsh_antidote_static.py (#312): antidote's static bundle refresh during the zsh component's install
// (#49, antidote since #256). `antidote load` rebuilds ~/.zsh_plugins.zsh only when ~/.zsh_plugins.txt is newer, and
// the sync copies the list with its checkout's mtime. So when the zsh component's sync changes (or creates)
// ~/.zsh_plugins.txt, the install moves ~/.zsh_plugins.zsh and ~/.zsh_plugins.zsh.zwc into the run's backup directory
// and antidote rebuilds the bundle at the next shell. An unchanged list leaves it, a dry run touches nothing, and
// another component leaves it. The install is the Go installer's.

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

const (
	staticBundle = "source \"$HOME/.cache/antidote/github.com/ohmyzsh/ohmyzsh/plugins/tmux/tmux.plugin.zsh\"\n"
	fakeZwc      = "\x07\x06\x05\x04fake-antidote-zwc"
	oldPlugins   = "ohmyzsh/ohmyzsh path:plugins/tmux\n"
)

// zshRoots is the zsh component's sync roots (source, target) from installer/manifest.toml.
func zshRoots(t *testing.T) [][2]string {
	var manifest struct {
		Components map[string]struct {
			SyncRoots []map[string]any `toml:"sync_roots"`
		} `toml:"components"`
	}
	if _, err := toml.DecodeFile(repoPath(t, "installer/manifest.toml"), &manifest); err != nil {
		t.Fatal(err)
	}
	var roots [][2]string
	for _, root := range manifest.Components["zsh"].SyncRoots {
		roots = append(roots, [2]string{root["source"].(string), root["target"].(string)})
	}
	return roots
}

// seedZshHome populates home with the managed zsh files, optionally a former or no plugin list and another .zshrc.
func seedZshHome(t *testing.T, home, plugins string, includePlugins bool, zshrc string) {
	roots := zshRoots(t)
	if !slices.ContainsFunc(roots, func(root [2]string) bool { return root[0] == "dotfiles/zsh/.zsh_plugins.txt" }) {
		t.Fatalf("the zsh component does not sync .zsh_plugins.txt: %v", roots)
	}
	for _, root := range roots {
		target := strings.Replace(root[1], "~", home, 1)
		if target == filepath.Join(home, ".zsh_plugins.txt") && !includePlugins {
			continue
		}
		writeFile(t, target, readFile(t, repoPath(t, root[0])), 0o644)
	}
	if plugins != "" {
		writeFile(t, filepath.Join(home, ".zsh_plugins.txt"), plugins, 0o644)
	}
	if zshrc != "" {
		writeFile(t, filepath.Join(home, ".zshrc"), zshrc, 0o644)
	}
}

func writeStatic(t *testing.T, home string, withZwc bool) (string, string) {
	static, zwc := filepath.Join(home, ".zsh_plugins.zsh"), filepath.Join(home, ".zsh_plugins.zsh.zwc")
	writeFile(t, static, staticBundle, 0o644)
	if withZwc {
		writeFile(t, zwc, fakeZwc, 0o644)
	}
	return static, zwc
}

// installZsh installs components (configuration only) into home: the output and the run's backup directory ("" when
// none was made).
func installZsh(t *testing.T, home string, dryRun bool, components ...string) (string, string) {
	if len(components) == 0 {
		components = []string{"zsh"}
	}
	args := []string{"install", "--yes", "--skip-dependency-install", "--components", strings.Join(components, ","), "--home", home}
	if dryRun {
		args = append(args, "--dry-run")
	}
	done := runSyncUmask(t, home, "", args...)
	if done.code != 0 {
		t.Fatalf("install: exit %d: %s%s", done.code, done.stdout, done.stderr)
	}
	runs := backupRuns(t, home)
	if len(runs) > 1 {
		t.Fatalf("several backup runs: %v", runs)
	}
	if len(runs) == 0 {
		return done.stdout + done.stderr, ""
	}
	return done.stdout + done.stderr, runs[0]
}

func TestPluginsChangeMovesStaticBundleToBackup(t *testing.T) {
	for _, withZwc := range []bool{true, false} {
		home := tempRoot(t)
		seedZshHome(t, home, oldPlugins, true, "")
		static, zwc := writeStatic(t, home, withZwc)
		output, backup := installZsh(t, home, false)
		if readFile(t, filepath.Join(home, ".zsh_plugins.txt")) != readFile(t, repoPath(t, "dotfiles/zsh/.zsh_plugins.txt")) {
			t.Error("the plugin list is not the managed one")
		}
		if backup == "" || readFile(t, filepath.Join(backup, ".zsh_plugins.txt")) != oldPlugins {
			t.Fatalf("no backup of the former list (%q)", backup)
		}
		if exists(static) || exists(zwc) {
			t.Error("a changed ~/.zsh_plugins.txt must move ~/.zsh_plugins.zsh aside")
		}
		if readFile(t, filepath.Join(backup, ".zsh_plugins.zsh")) != staticBundle || exists(filepath.Join(backup, ".zsh_plugins.zsh.zwc")) != withZwc {
			t.Error("the static bundle is not in the backup")
		}
		if withZwc && readFile(t, filepath.Join(backup, ".zsh_plugins.zsh.zwc")) != fakeZwc {
			t.Error("the .zwc in the backup differs")
		}
		if !strings.Contains(output, "Refreshing antidote's static bundle") {
			t.Errorf("output: %s", output)
		}
	}
}

func TestPluginsCreationMovesExistingStaticBundleToBackup(t *testing.T) {
	home := tempRoot(t)
	seedZshHome(t, home, "", false, "")
	static, zwc := writeStatic(t, home, true)
	_, backup := installZsh(t, home, false)
	if readFile(t, filepath.Join(home, ".zsh_plugins.txt")) != readFile(t, repoPath(t, "dotfiles/zsh/.zsh_plugins.txt")) {
		t.Error("the plugin list is not installed")
	}
	if exists(static) || exists(zwc) || backup == "" || readFile(t, filepath.Join(backup, ".zsh_plugins.zsh")) != staticBundle ||
		readFile(t, filepath.Join(backup, ".zsh_plugins.zsh.zwc")) != fakeZwc {
		t.Error("installing ~/.zsh_plugins.txt must move an existing static bundle aside")
	}
}

func TestStaticBundleIsLeftAloneWhenPluginsAreUnchanged(t *testing.T) {
	// Even when ~/.zshrc changes: only the plugin list decides what the static bundle holds.
	home := tempRoot(t)
	seedZshHome(t, home, "", true, "# previous managed zshrc\n")
	static, zwc := writeStatic(t, home, true)
	_, backup := installZsh(t, home, false)
	if readFile(t, filepath.Join(home, ".zshrc")) != readFile(t, repoPath(t, "dotfiles/zsh/.zshrc")) {
		t.Error(".zshrc is not the managed one")
	}
	if !exists(static) || readFile(t, static) != staticBundle || readFile(t, zwc) != fakeZwc || (backup != "" && exists(filepath.Join(backup, ".zsh_plugins.zsh"))) {
		t.Error("an unchanged list must leave the static bundle")
	}
	home = tempRoot(t)
	seedZshHome(t, home, "", true, "")
	static, zwc = writeStatic(t, home, true)
	_, backup = installZsh(t, home, false)
	if !exists(static) || readFile(t, static) != staticBundle || readFile(t, zwc) != fakeZwc {
		t.Error("an unchanged list must leave the static bundle")
	}
	if backup != "" || exists(filepath.Join(home, backupRoot)) {
		t.Error("no backup directory should be created when nothing is moved")
	}
}

func TestDryRunTouchesNothingBeforeARealRunMovesIt(t *testing.T) {
	home := tempRoot(t)
	seedZshHome(t, home, oldPlugins, true, "")
	static, zwc := writeStatic(t, home, true)
	_, backup := installZsh(t, home, true)
	if readFile(t, static) != staticBundle || readFile(t, zwc) != fakeZwc || readFile(t, filepath.Join(home, ".zsh_plugins.txt")) != oldPlugins {
		t.Error("the dry run changed the home")
	}
	if backup != "" || exists(filepath.Join(home, backupRoot)) {
		t.Error("the dry run made a backup")
	}
	_, backup = installZsh(t, home, false)
	if exists(static) || exists(zwc) || backup == "" || readFile(t, filepath.Join(backup, ".zsh_plugins.zsh")) != staticBundle ||
		readFile(t, filepath.Join(backup, ".zsh_plugins.zsh.zwc")) != fakeZwc {
		t.Error("the real install after the dry run must move the static bundle")
	}
}

func TestUnrelatedComponentLeavesStaticBundleAlone(t *testing.T) {
	home := tempRoot(t)
	writeFile(t, filepath.Join(home, ".zsh_plugins.txt"), oldPlugins, 0o644)
	static, zwc := writeStatic(t, home, true)
	_, backup := installZsh(t, home, false, "posting")
	if !exists(static) || readFile(t, static) != staticBundle || readFile(t, zwc) != fakeZwc || backup != "" {
		t.Error("another component must leave the static bundle")
	}
}
