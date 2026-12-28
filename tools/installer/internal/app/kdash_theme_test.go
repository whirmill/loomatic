package app

// kubernetes-azure's kdash theme (#610): seeded where kdash has no config.yaml, never over the user's own; k9s left the
// component.

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

// A file, a link (to nothing, outside the home) or a directory where kdash reads its config is the user's: left as it
// is, never written through, with one line naming the managed copy.
func TestKdashConfigOfTheUsersOwnIsLeftUntouchedAndReported(t *testing.T) {
	repo := fixtureRepo(t)
	for _, platform := range []platforms.Platform{platforms.MacOS, platforms.Linux} {
		for _, kind := range []string{"file", "edited seed", "link", "directory"} {
			t.Run(platform.Key+"/"+kind, func(t *testing.T) {
				home, outside := tempHome(t), tempHome(t)
				target, _ := kdashConfigs(home, platform)
				mine := []byte("default_theme: gruvbox-dark\nkeybindings:\n  help: h\n")
				switch kind {
				case "file":
					writeFile(t, target, mine, 0o600)
				case "edited seed":
					mine = append(readFile(t, filepath.Join(repo, KdashTheme)), []byte("log_tail_lines: 250\n")...)
					writeFile(t, target, mine, 0o600)
				case "link":
					if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(filepath.Join(outside, "config.yaml"), target); err != nil {
						t.Fatal(err)
					}
				case "directory":
					if err := os.MkdirAll(target, 0o755); err != nil {
						t.Fatal(err)
					}
				}
				a := newTestApp(t, repo, home, false, &platform)
				if err := a.SyncComponent("kubernetes-azure"); err != nil {
					t.Fatal(err)
				}
				info, err := os.Lstat(target)
				if err != nil {
					t.Fatal(err)
				}
				switch kind {
				case "link":
					if info.Mode()&os.ModeSymlink == 0 {
						t.Fatalf("%s: the link was replaced", target)
					}
				case "directory":
					if !info.IsDir() {
						t.Fatalf("%s: the directory was replaced", target)
					}
				default:
					if !bytes.Equal(readFile(t, target), mine) || info.Mode().Perm() != 0o600 {
						t.Fatalf("%s: the user's file changed", target)
					}
				}
				if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
					t.Fatalf("written through the link: %v %v", entries, err)
				}
				want := "Leaving " + target + " untouched: kdash's config there is yours; the managed theme (sofka's " +
					"palette) is " + KdashTheme
				if !bytes.Contains(a.out.Bytes(), []byte(want)) || bytes.Contains(a.out.Bytes(), []byte("Seeding")) {
					t.Fatalf("want %q:\n%s", want, a.out)
				}
			})
		}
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
