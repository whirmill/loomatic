package app

// kubernetes-azure's kdash theme (#610): seeded where kdash has no config.yaml, never over the user's own; k9s left the
// component.

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/platforms"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

// kdashConfigs is kdash's config.yaml under home on the platform, and on the other one.
func kdashConfigs(home string, platform platforms.Platform) (string, string) {
	other := "linux"
	if platform.Key == "linux" {
		other = "darwin"
	}
	return filepath.Join(home, KdashConfig[platform.Key]), filepath.Join(home, KdashConfig[other])
}

func TestKubernetesAzureSeedsKdashsThemeWhereKdashHasNoConfig(t *testing.T) {
	want := []string{
		"Library/Application Support/kdash/config.yaml", // dirs::config_dir() on macOS
		".config/kdash/config.yaml",
	}
	if got := []string{KdashConfig["darwin"], KdashConfig["linux"]}; !slices.Equal(got, want) {
		t.Fatalf("kdash's config paths %v", got)
	}
	repo := fixtureRepo(t)
	theme := readFile(t, filepath.Join(repo, KdashTheme))
	for _, platform := range []platforms.Platform{platforms.MacOS, platforms.Linux} {
		t.Run(platform.Key, func(t *testing.T) {
			home := tempHome(t)
			a := newTestApp(t, repo, home, false, &platform)
			if err := a.SyncComponent("kubernetes-azure"); err != nil {
				t.Fatal(err)
			}
			target, other := kdashConfigs(home, platform)
			info, err := os.Stat(target)
			if err != nil || !bytes.Equal(readFile(t, target), theme) || info.Mode().Perm() != 0o644 {
				t.Fatalf("%s: not the managed theme: %v", target, err)
			}
			if fileExists(other) {
				t.Fatalf("%s: the other platform's path was written", other)
			}
			if !bytes.Contains(a.out.Bytes(), []byte("Seeding "+target+": kdash's theme")) {
				t.Fatalf("no seeding line:\n%s", a.out)
			}
			// A later sync finds its own copy and says nothing.
			again := newTestApp(t, repo, home, false, &platform)
			if err := again.SyncComponent("kubernetes-azure"); err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(again.out.Bytes(), []byte("kdash")) {
				t.Fatalf("a second sync spoke of kdash:\n%s", again.out)
			}
		})
	}
}

// userKinds is what a user may have where kdash reads its config: each is theirs, whatever it holds.
var userKinds = []string{"file", "edited seed", "dangling link", "live link", "matching live link", "directory", "fifo"}

// placeUsers puts kind at target (a link's file in outside) and returns the content to find there again.
func placeUsers(t *testing.T, kind, target, outside string, theme []byte) []byte {
	t.Helper()
	mine := []byte("default_theme: gruvbox-dark\nkeybindings:\n  help: h\n")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	var err error
	switch kind {
	case "file":
		writeFile(t, target, mine, 0o600)
	case "edited seed":
		mine = append(slices.Clone(theme), []byte("log_tail_lines: 250\n")...)
		writeFile(t, target, mine, 0o600)
	case "dangling link":
		err = os.Symlink(filepath.Join(outside, "config.yaml"), target)
	case "live link", "matching live link":
		if kind == "matching live link" {
			mine = theme
		}
		writeFile(t, filepath.Join(outside, "config.yaml"), mine, 0o600)
		err = os.Symlink(filepath.Join(outside, "config.yaml"), target)
	case "directory":
		err = os.Mkdir(target, 0o755)
	case "fifo": // a sync that read it would block
		err = syscall.Mkfifo(target, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	return mine
}

// expectUsers checks that kind is still at target as placeUsers left it, outside unchanged, and the one line said so.
func expectUsers(t *testing.T, kind, target, outside string, mine []byte, out *bytes.Buffer) {
	t.Helper()
	info, err := os.Lstat(target)
	if err != nil {
		t.Fatal(err)
	}
	outsideFiles := 0
	switch kind {
	case "dangling link", "live link", "matching live link":
		if info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("%s: the link was replaced", target)
		}
		if kind != "dangling link" {
			outsideFiles = 1
			linked := filepath.Join(outside, "config.yaml")
			if got, err := os.Stat(linked); err != nil || !bytes.Equal(readFile(t, linked), mine) || got.Mode().Perm() != 0o600 {
				t.Fatalf("%s: the file it points to changed: %v", linked, err)
			}
		}
	case "directory":
		if entries, err := os.ReadDir(target); !info.IsDir() || err != nil || len(entries) != 0 {
			t.Fatalf("%s: the directory was replaced or written into: %v %v", target, entries, err)
		}
	case "fifo":
		if info.Mode()&os.ModeNamedPipe == 0 {
			t.Fatalf("%s: the FIFO was replaced", target)
		}
	default:
		if !info.Mode().IsRegular() || !bytes.Equal(readFile(t, target), mine) || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s: the user's file changed", target)
		}
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != outsideFiles {
		t.Fatalf("written through the link: %v %v", entries, err)
	}
	if entries, _ := filepath.Glob(filepath.Join(filepath.Dir(target), ".config.yaml.loomatic-*")); len(entries) != 0 {
		t.Fatalf("a temporary copy is left: %v", entries)
	}
	want := "Leaving " + target + " untouched: kdash's config there is yours; the managed theme (sofka's " +
		"palette) is " + KdashTheme
	if strings.Count(out.String(), want) != 1 || strings.Contains(out.String(), "Seeding") {
		t.Fatalf("want %q once:\n%s", want, out)
	}
}

// A file, a link (to nothing, to the user's file or to a copy of the theme, outside the home), a directory or a FIFO
// where kdash reads its config is the user's: left as it is, never read through, written through or into, with one
// line naming the managed copy.
func TestKdashConfigOfTheUsersOwnIsLeftUntouchedAndReported(t *testing.T) {
	repo := fixtureRepo(t)
	theme := readFile(t, filepath.Join(repo, KdashTheme))
	for _, platform := range []platforms.Platform{platforms.MacOS, platforms.Linux} {
		for _, kind := range userKinds {
			t.Run(platform.Key+"/"+kind, func(t *testing.T) {
				home, outside := tempHome(t), tempHome(t)
				target, _ := kdashConfigs(home, platform)
				mine := placeUsers(t, kind, target, outside, theme)
				a := newTestApp(t, repo, home, false, &platform)
				if err := a.SyncComponent("kubernetes-azure"); err != nil {
					t.Fatal(err)
				}
				expectUsers(t, kind, target, outside, mine, a.out)
			})
		}
	}
}

// What appears at the target after the check and before the copy is published (the user, or kdash writing its own) is
// left untouched too: the copy goes in with link(2), which never replaces or follows anything (#610 review).
func TestWhatRacesInBeforeTheThemeIsPublishedIsLeftUntouched(t *testing.T) {
	repo := fixtureRepo(t)
	theme := readFile(t, filepath.Join(repo, KdashTheme))
	platform := platforms.Linux
	for _, kind := range userKinds {
		t.Run(kind, func(t *testing.T) {
			home, outside := tempHome(t), tempHome(t)
			target, _ := kdashConfigs(home, platform)
			var mine []byte
			published := false
			publishKdashTheme = func(temp, at string) error {
				if got := readFile(t, temp); !bytes.Equal(got, theme) || at != target {
					t.Errorf("publishing %q to %s", got, at)
				}
				if info, err := os.Stat(temp); err != nil || info.Mode().Perm() != 0o644 {
					t.Errorf("the temporary copy's mode: %v", err)
				}
				mine, published = placeUsers(t, kind, target, outside, theme), true
				return os.Link(temp, at)
			}
			t.Cleanup(func() { publishKdashTheme = os.Link })
			a := newTestApp(t, repo, home, false, &platform)
			if err := a.SyncComponent("kubernetes-azure"); err != nil {
				t.Fatal(err)
			}
			if !published {
				t.Fatal("the copy was not published through link(2)")
			}
			expectUsers(t, kind, target, outside, mine, a.out)
		})
	}
}

// A publish that fails leaves no target and no temporary copy, and fails the sync; so does a target the installer
// cannot inspect (here a regular file where ~/.config should be a directory), before any write.
func TestAFailedSeedLeavesNothingBehind(t *testing.T) {
	repo := fixtureRepo(t)
	platform := platforms.Linux
	home := tempHome(t)
	target, _ := kdashConfigs(home, platform)
	publishKdashTheme = func(string, string) error { return errors.New("no space left") }
	t.Cleanup(func() { publishKdashTheme = os.Link })
	a := newTestApp(t, repo, home, false, &platform)
	if err := a.SyncComponent("kubernetes-azure"); err == nil || !strings.Contains(err.Error(), "no space left") {
		t.Fatalf("error %v", err)
	}
	if entries, err := os.ReadDir(filepath.Dir(target)); err != nil || len(entries) != 0 || strings.Contains(a.out.String(), "Seeding") {
		t.Fatalf("left behind: %v %v\n%s", entries, err, a.out)
	}
	publishKdashTheme = os.Link

	blocked := tempHome(t)
	writeFile(t, filepath.Join(blocked, ".config"), []byte("not a directory\n"), 0o644)
	b := newTestApp(t, repo, blocked, false, &platform)
	if err := b.SyncComponent("kubernetes-azure"); !errors.Is(err, syscall.ENOTDIR) {
		t.Fatalf("error %v", err)
	}
	// A dry run says so too, never that it would seed.
	dry := newTestApp(t, repo, blocked, true, &platform)
	if err := dry.SyncComponent("kubernetes-azure"); !errors.Is(err, syscall.ENOTDIR) || strings.Contains(dry.out.String(), "Seeding") {
		t.Fatalf("dry run: %v\n%s", err, dry.out)
	}
	if got := string(readFile(t, filepath.Join(blocked, ".config"))); got != "not a directory\n" ||
		strings.Contains(b.out.String(), "Seeding") || strings.Contains(b.out.String(), "Leaving") {
		t.Fatalf("~/.config %q\n%s", got, b.out)
	}
}

// An explicit install whose package step is pending on a home without the component (Linux, mise missing: exit 75)
// neither marks the component nor seeds the theme; the install that runs its packages does.
func TestAWithheldKubernetesAzureSeedsNoTheme(t *testing.T) {
	repo := fixtureRepo(t)
	platform := platforms.Linux
	home := tempHome(t)
	target, _ := kdashConfigs(home, platform)
	a := newTestApp(t, repo, home, false, &platform)
	a.WithheldComponents = []string{"kubernetes-azure"}
	if err := a.SyncComponent("kubernetes-azure"); err != nil {
		t.Fatal(err)
	}
	if fileExists(target) || fileExists(filepath.Join(home, ".local/state/loomatic/kubernetes-azure.installed")) ||
		!strings.Contains(a.out.String(), "kubernetes-azure: kdash's theme not seeded, its package step is pending") {
		t.Fatalf("withheld: %s\n%s", target, a.out)
	}
}

// The configuration-only sync (the post-merge) seeds the theme on a home that has the component, and nothing on one
// that does not; a dry run says what it would seed and writes nothing.
func TestTheConfigurationOnlySyncSeedsKdashsThemeOnlyWhereTheComponentIs(t *testing.T) {
	repo := fixtureRepo(t)
	platform := platforms.Linux
	without := tempHome(t)
	a := newTestApp(t, repo, without, false, &platform)
	a.SkipDependencyInstall = true
	if err := a.SyncComponent("kubernetes-azure"); err != nil {
		t.Fatal(err)
	}
	if target, _ := kdashConfigs(without, platform); fileExists(target) || fileExists(filepath.Dir(target)) {
		t.Fatalf("%s: seeded on a home without the component", target)
	}
	if !strings.Contains(a.out.String(), "kubernetes-azure syncs no files; its packages are skipped") {
		t.Fatalf("output:\n%s", a.out)
	}

	with := tempHome(t)
	writeFile(t, filepath.Join(with, ".local/state/loomatic/kubernetes-azure.installed"),
		[]byte("kubernetes-azure installed by loomatic bootstrap\n"), 0o644)
	target, _ := kdashConfigs(with, platform)
	dry := newTestApp(t, repo, with, true, &platform)
	dry.SkipDependencyInstall = true
	if err := dry.SyncComponent("kubernetes-azure"); err != nil {
		t.Fatal(err)
	}
	if fileExists(target) || !strings.Contains(dry.out.String(), "Seeding "+target) {
		t.Fatalf("dry run: %s\n%s", target, dry.out)
	}
	b := newTestApp(t, repo, with, false, &platform)
	b.SkipDependencyInstall = true
	if err := b.SyncComponent("kubernetes-azure"); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(readFile(t, target), readFile(t, filepath.Join(repo, KdashTheme))) {
		t.Fatalf("%s: not seeded", target)
	}
	if want := "kubernetes-azure syncs only kdash's theme where kdash has no config; its packages are skipped"; !strings.Contains(b.out.String(), want) {
		t.Fatalf("want %q:\n%s", want, b.out)
	}
}

// k9s left kubernetes-azure (#610): sofka and kdash are its cluster TUIs; its former dependency name selects nothing.
func TestKubernetesAzureShipsSofkaAndKdashAndNoK9s(t *testing.T) {
	repo := fixtureRepo(t)
	data := realManifest(t)
	mise, _ := py.StringList(py.Get(py.Get(manifestComponent(data, "kubernetes-azure"), "packages"), "mise"))
	if !slices.Contains(mise, "aqua:nklmilojevic/sofka") || !slices.Contains(mise, "http:kdash") ||
		slices.ContainsFunc(mise, func(key string) bool { return strings.Contains(key, "k9s") }) {
		t.Fatalf("kubernetes-azure's mise keys %v", mise)
	}
	if got := py.Get(py.Get(data.Value("retired"), "dependencies"), "k9s"); !py.Equal(got, []any{}) {
		t.Fatalf("the retired name k9s selects %v", got)
	}
	for _, file := range []string{"installer/mise.toml", "installer/mise.lock"} {
		if text := string(readFile(t, filepath.Join(repo, file))); strings.Contains(text, "derailed/k9s") {
			t.Fatalf("%s still pins k9s", file)
		}
	}
}

func manifestComponent(data *py.Object, name string) *py.Object {
	return py.Dict(py.Dict(data.Value("components")).Value(name))
}
