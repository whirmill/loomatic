package app

// test_zsh_bootstrap.py (the zsh component's macOS-only ~/.hushlogin, #275) and test_ssh_bootstrap.py (the ssh
// component installs the SSH baseline and seeds config.local, and no ~/.ssh/config.macos).

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/platforms"
)

// syncZsh is the temporary home after the zsh component's file sync on platform; existing seeds ~/.hushlogin first.
func syncZsh(t *testing.T, platform platforms.Platform, existing []byte) (string, string) {
	home := tempHome(t)
	if existing != nil {
		writeFile(t, filepath.Join(home, ".hushlogin"), existing, 0o644)
	}
	a := newTestApp(t, fixtureRepo(t), home, false, &platform)
	if err := a.SyncComponentFiles("zsh"); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(home, ".zshrc")); err != nil || !info.Mode().IsRegular() {
		t.Fatal("the zsh component's other files synced")
	}
	return home, a.BackupDir
}

func TestMacosSyncPlacesAnEmptyHushlogin(t *testing.T) {
	home, _ := syncZsh(t, platforms.MacOS, nil)
	hushlogin := filepath.Join(home, ".hushlogin")
	if info, err := os.Lstat(hushlogin); err != nil || !info.Mode().IsRegular() {
		t.Fatal("macOS sync placed no ~/.hushlogin")
	}
	if data := readFile(t, hushlogin); len(data) != 0 {
		t.Fatalf("~/.hushlogin holds %q", data)
	}
}

func TestLinuxSyncPlacesNoHushlogin(t *testing.T) {
	home, _ := syncZsh(t, platforms.Linux, nil)
	if fileExists(filepath.Join(home, ".hushlogin")) {
		t.Fatal("a Linux sync placed ~/.hushlogin")
	}
}

func TestMacosSyncBacksUpANonEmptyHushlogin(t *testing.T) {
	home, backups := syncZsh(t, platforms.MacOS, []byte("user text\n"))
	if data := readFile(t, filepath.Join(home, ".hushlogin")); len(data) != 0 {
		t.Fatalf("~/.hushlogin holds %q", data)
	}
	if data := readFile(t, filepath.Join(backups, ".hushlogin")); string(data) != "user text\n" {
		t.Fatalf("no backup of the user's file: %q", data)
	}
}

func TestLinuxSyncLeavesAUserHushloginAlone(t *testing.T) {
	home, _ := syncZsh(t, platforms.Linux, []byte("mine\n"))
	if data := readFile(t, filepath.Join(home, ".hushlogin")); string(data) != "mine\n" {
		t.Fatalf("got %q", data)
	}
}

func TestFreshInstallSeedsNoPlatformSshConfig(t *testing.T) {
	repo := fixtureRepo(t)
	for _, platform := range []platforms.Platform{platforms.MacOS, platforms.Linux} {
		t.Run(platform.Key, func(t *testing.T) {
			home := filepath.Join(tempHome(t), "home")
			if err := os.Mkdir(home, 0o777); err != nil {
				t.Fatal(err)
			}
			a := newTestApp(t, repo, home, false, &platform)
			if err := a.ApplyInstall([]string{"ssh"}, true); err != nil {
				t.Fatalf("%v\n%s%s", err, a.out, a.err)
			}
			if !bytes.Equal(readFile(t, filepath.Join(home, ".ssh/config")), readFile(t,
				filepath.Join(repo, "dotfiles/ssh/.ssh/config"))) {
				t.Fatal("~/.ssh/config is not the baseline")
			}
			if !fileExists(filepath.Join(home, ".ssh/config.local")) {
				t.Fatal("no ~/.ssh/config.local seeded")
			}
			if fileExists(filepath.Join(home, ".ssh/config.macos")) {
				t.Fatal("~/.ssh/config.macos seeded")
			}
		})
	}
}

// A local template is created only where nothing is: a link to nothing there (~/.config/zsh/secrets.zsh pointing
// outside the home) is left alone with a line, never written through (#331 review: the shell path refuses it).
func TestALocalTemplateIsNeverCreatedThroughALinkToNothing(t *testing.T) {
	home := tempHome(t)
	outside := tempHome(t) // exists: a write through a link would succeed
	for _, target := range []string{".config/zsh/secrets.zsh", ".gitconfig.local", ".ssh/config.local"} {
		link := filepath.Join(home, target)
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(outside, filepath.Base(target)), link); err != nil {
			t.Fatal(err)
		}
	}
	a := newTestApp(t, fixtureRepo(t), home, false, nil)
	if err := a.EnsureLocalTemplates([]string{"zsh", "git", "ssh"}); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Fatalf("a template was written through a link: %v %v", entries, err)
	}
	for _, target := range []string{".config/zsh/secrets.zsh", ".gitconfig.local", ".ssh/config.local"} {
		link := filepath.Join(home, target)
		if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("%s: not left alone: %v", link, err)
		}
		if !bytes.Contains(a.out.Bytes(), []byte("Not creating local template "+link+": it is a symbolic link")) {
			t.Fatalf("no line for %s:\n%s", link, a.out)
		}
	}
}

// ~/.gitconfig.local is seeded from an existing ~/.gitconfig only where nothing is: a link to nothing there (pointing
// outside the home) is left alone with a line, never written through, and the git component's sync goes on (#331
// re-review N1).
func TestGitconfigLocalIsNeverSeededThroughALinkToNothing(t *testing.T) {
	home := tempHome(t)
	outside := tempHome(t) // exists: a write through a link would succeed
	writeFile(t, filepath.Join(home, ".gitconfig"), []byte("[user]\n\tname = me\n"), 0o644)
	local := filepath.Join(home, ".gitconfig.local")
	if err := os.Symlink(filepath.Join(outside, "gitconfig.local"), local); err != nil {
		t.Fatal(err)
	}
	a := newTestApp(t, fixtureRepo(t), home, false, nil)
	if err := a.SeedGitconfigLocalFromExisting(); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Fatalf("~/.gitconfig was copied through the link: %v %v", entries, err)
	}
	if info, err := os.Lstat(local); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("%s: not left alone: %v", local, err)
	}
	if want := "Not seeding " + local + ": it is a symbolic link to nothing"; !bytes.Contains(a.out.Bytes(),
		[]byte(want)) || bytes.Contains(a.out.Bytes(), []byte("Seeding "+local)) {
		t.Fatalf("want %q:\n%s", want, a.out)
	}
}
