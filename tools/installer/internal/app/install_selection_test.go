package app

// test_install_selection.py: the machine's selection: the install record (installed components and opt-ins, the
// pinned selection, the remembered overlay), the opt-in components a home has, and the component registry the
// manifest is read through. The retired --changed-since refusal is in the bootstrap package (Parse).

import (
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/manifest"
	"github.com/whirmill/loomatic/tools/installer/internal/platforms"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

type recordFixture struct {
	root, home, record string
}

func newRecordFixture(t *testing.T) *recordFixture {
	root := tempHome(t)
	home := filepath.Join(root, "home")
	return &recordFixture{root, home, filepath.Join(home, InstallRecord)}
}

func (f *recordFixture) app(t *testing.T, dryRun bool) *testApp {
	return newTestApp(t, fixtureRepo(t), f.home, dryRun, nil)
}

func (f *recordFixture) write(t *testing.T, record *py.Object) {
	writeFile(t, f.record, dumps(record), 0o644)
}

func (f *recordFixture) read(t *testing.T) *py.Object { return py.Dict(readJSON(t, f.record)) }

func (f *recordFixture) components(t *testing.T) []string {
	names, _ := py.StringList(f.read(t).Value("components"))
	return names
}

func (f *recordFixture) optIn(t *testing.T) []string {
	names, err := f.app(t, false).InstalledOptInComponents(nil)
	if err != nil {
		t.Fatal(err)
	}
	return names
}

func writeRecordOf(t *testing.T, a *App, components []string) {
	t.Helper()
	if err := a.WriteInstallRecord(components); err != nil {
		t.Fatal(err)
	}
}

func TestTheRecordAddsWhatAnInstallBroughtAndADryRunWritesNothing(t *testing.T) {
	f := newRecordFixture(t)
	writeRecordOf(t, f.app(t, false).App, []string{"zsh"})
	if !reflect.DeepEqual(f.components(t), []string{"zsh"}) || f.read(t).Has("dependencies") {
		t.Fatal(py.Repr(f.read(t)))
	}
	// A partial or files-only install adds what it installed.
	writeRecordOf(t, f.app(t, false).App, []string{"herdr"})
	if !reflect.DeepEqual(f.components(t), []string{"herdr", "zsh"}) {
		t.Fatal(f.components(t))
	}
	writeRecordOf(t, f.app(t, true).App, []string{"git"})
	if slices.Contains(f.components(t), "git") {
		t.Fatal("a dry run wrote the record")
	}
}

func TestTheRecordDropsNamesTheManifestNoLongerHas(t *testing.T) {
	f := newRecordFixture(t)
	f.write(t, py.NewObject("format", int64(1), "components", []any{"ghostty", "tmux", "vast-llm", "zsh"},
		"dependencies", []any{"antigen", "ghostty-font", "tmux", "tool", "worktrunk"}))
	writeRecordOf(t, f.app(t, false).App, []string{"herdr"})
	if !reflect.DeepEqual(f.components(t), []string{"herdr", "vast-llm", "zsh"}) || f.read(t).Has("dependencies") {
		t.Fatal(py.Repr(f.read(t)))
	}
}

func TestAComponentAdoptedFromRetiredDependenciesStaysRecorded(t *testing.T) {
	f := newRecordFixture(t)
	toolkit := py.Iter(py.Dict(py.Dict(loadManifest(t, fixtureRepo(t)).Value("components")).Value("toolkit")).Value("adopts_dependencies"))
	f.write(t, py.NewObject("format", int64(1), "components", []any{"zsh"}, "dependencies",
		append([]any{"dive", "worktrunk"}, toolkit...)))
	writeRecordOf(t, f.app(t, false).App, []string{"git"})
	if !reflect.DeepEqual(f.components(t), []string{"dive", "git", "toolkit", "zsh"}) || f.read(t).Has("dependencies") {
		t.Fatal(py.Repr(f.read(t)))
	}
	if optIn := f.optIn(t); !slices.Contains(optIn, "dive") || !slices.Contains(optIn, "toolkit") {
		t.Fatalf("opt-in %v", optIn)
	}
}

func TestAHomeThatRecordedNvmAndTheNpmCLIsKeepsBrowserDebugAndDropsTheNames(t *testing.T) {
	f := newRecordFixture(t)
	f.write(t, py.NewObject("format", int64(1), "components", []any{"pi", "zsh"}, "dependencies",
		[]any{"git", "zsh", "curl", "nvm", "pi-coding-agent", "playwright-cli"}))
	if !slices.Contains(f.optIn(t), "browser-debug") {
		t.Fatal("browser-debug is not installed")
	}
	writeRecordOf(t, f.app(t, false).App, []string{"pi"})
	if !reflect.DeepEqual(f.components(t), []string{"browser-debug", "pi", "zsh"}) || f.read(t).Has("dependencies") {
		t.Fatal(py.Repr(f.read(t)))
	}
	if !slices.Contains(f.optIn(t), "browser-debug") {
		t.Fatal("browser-debug is not installed after the write")
	}
}

func TestARecordAnEarlierLoomaticWroteIsMigratedInPlace(t *testing.T) {
	f := newRecordFixture(t)
	repo := filepath.Join(f.root, "repo")
	writeFile(t, filepath.Join(repo, "source"), []byte("managed\n"), 0o644)
	overlay := py.NewObject("path", filepath.Join(f.root, "overlay"), "machine", "box2")
	earlier := py.NewObject("format", int64(1), "commit", "0123456789abcdef0123456789abcdef01234567", "time",
		"2026-01-01T00:00:00+00:00", "repo", repo, "components", []any{"single"}, "dependencies", []any{"git"},
		manifest.PinnedKey, []any{"single"}, "overlay", overlay)
	f.write(t, earlier)
	app := func() *testApp { return manifestApp(t, repo, f.home, singleManifest()) }
	if pinned, err := app().PinnedSelection(); err != nil || !reflect.DeepEqual(pinned, []string{"single"}) {
		t.Fatalf("pinned %v %v", pinned, err)
	}
	if err := app().ApplyInstall([]string{"single"}, true); err != nil {
		t.Fatal(err)
	}
	migrated := f.read(t)
	if migrated.Has("commit") || migrated.Has("dependencies") {
		t.Fatal(py.Repr(migrated))
	}
	for _, key := range []string{"format", "repo", "components", manifest.PinnedKey, "overlay"} {
		if !py.Equal(migrated.Value(key), earlier.Value(key)) {
			t.Fatalf("%s: %s", key, py.Repr(migrated.Value(key)))
		}
	}
	if pinned, _ := app().PinnedSelection(); !reflect.DeepEqual(pinned, []string{"single"}) {
		t.Fatalf("pinned %v", pinned)
	}
	// Migrated once: a repeat run leaves it byte-identical.
	before := readFile(t, f.record)
	if err := app().ApplyInstall([]string{"single"}, true); err != nil {
		t.Fatal(err)
	}
	if string(readFile(t, f.record)) != string(before) {
		t.Fatal("a repeat run rewrote the record")
	}
}

func TestOptInComponentsOnlyWhereInstalled(t *testing.T) {
	f := newRecordFixture(t)
	names := []string{"vast-llm", "colab-llm", "posting", "lazydocker"}
	none := func() {
		t.Helper()
		for _, name := range names {
			if slices.Contains(f.optIn(t), name) {
				t.Fatalf("%s is installed", name)
			}
		}
	}
	none()
	// Files the tools (or another installer) write themselves opt no home in.
	for _, path := range []string{".config/posting/config.yaml", ".local/share/vast-llm/x", ".local/share/colab-llm/x"} {
		writeFile(t, filepath.Join(f.home, path), []byte("x\n"), 0o644)
	}
	none()
	// Only the state file a bootstrap install writes does, or the install record naming the component.
	components := py.Dict(loadManifest(t, fixtureRepo(t)).Value("components"))
	for _, name := range names[:3] {
		marker := py.Str(py.Dict(components.Value(name)).Value("installed_marker"))[2:]
		writeFile(t, filepath.Join(f.home, marker), []byte(name+" installed by loomatic bootstrap\n"), 0o644)
	}
	installed := f.optIn(t)
	for _, name := range names[:3] {
		if !slices.Contains(installed, name) {
			t.Fatalf("%s missing from %v", name, installed)
		}
	}
	if slices.Contains(installed, "lazydocker") || slices.Contains(installed, "kubernetes-azure") {
		t.Fatalf("installed %v", installed)
	}
	f.write(t, py.NewObject("format", int64(1), "components", []any{"lazydocker"}, "dependencies", []any{}))
	if !slices.Contains(f.optIn(t), "lazydocker") {
		t.Fatal("the record does not install lazydocker")
	}
}

var (
	postingConfig    = [2]string{"dotfiles/posting/.config/posting/config.yaml", "~/.config/posting/config.yaml"}
	postingTheme     = [2]string{"dotfiles/posting/themes/merino-dark.yaml", "~/.local/share/posting/themes/merino-dark.yaml"}
	harlequinSource  = "dotfiles/harlequin/.config/harlequin/config.toml"
	harlequinTargets = map[string]string{"darwin": "~/Library/Application Support/harlequin/config.toml", "linux": "~/.config/harlequin/config.toml"}
)

func TestTheComponentsSyncTheirConfigsAndMarkThemselves(t *testing.T) {
	components := py.Dict(loadManifest(t, fixtureRepo(t)).Value("components"))
	for _, name := range []string{"posting", "harlequin", "lazydocker"} {
		if !py.Equal(py.Dict(components.Value(name)).Value("installed_marker"), "~/.local/state/loomatic/"+name+".installed") {
			t.Fatalf("%s's marker", name)
		}
	}
	posting := py.Dict(components.Value("posting"))
	roots := py.Iter(posting.Value("sync_roots"))
	if !py.Equal(posting.Value("kind"), "sync") || !py.Equal(posting.Value("targets"), []any{postingConfig[1], postingTheme[1]}) ||
		len(roots) != 2 {
		t.Fatal(py.Repr(posting))
	}
	// The config and the merino-dark theme it selects (Rex's Merino Dark), each a backed-up file.
	for index, want := range [][2]string{postingConfig, postingTheme} {
		root := py.Dict(roots[index])
		if !py.Equal(root.Value("source"), want[0]) || !py.Equal(root.Value("target"), want[1]) ||
			!py.Equal(root.Value("type"), "file") || !py.Truthy(root.Value("backup")) || root.Has("platform") {
			t.Fatal(py.Repr(root))
		}
	}
	harlequin := py.Dict(components.Value("harlequin"))
	targets, _ := py.StringList(harlequin.Value("targets"))
	slices.Sort(targets)
	if !py.Equal(harlequin.Value("kind"), "sync") || !reflect.DeepEqual(targets, []string{harlequinTargets["linux"],
		harlequinTargets["darwin"]}) && !reflect.DeepEqual(targets, []string{harlequinTargets["darwin"], harlequinTargets["linux"]}) {
		t.Fatal(py.Repr(harlequin))
	}
	byPlatform := map[string]*py.Object{}
	for _, item := range py.Iter(harlequin.Value("sync_roots")) {
		byPlatform[py.Str(py.Dict(item).Value("platform"))] = py.Dict(item)
	}
	if len(py.Iter(harlequin.Value("sync_roots"))) != 2 || len(byPlatform) != 2 {
		t.Fatal(py.Repr(harlequin))
	}
	for platform, root := range byPlatform {
		if !py.Equal(root.Value("source"), harlequinSource) || !py.Equal(root.Value("target"), harlequinTargets[platform]) ||
			!py.Equal(root.Value("type"), "file") || !py.Truthy(root.Value("backup")) {
			t.Fatal(py.Repr(root))
		}
	}
	lazydocker := py.Dict(components.Value("lazydocker"))
	if !py.Equal(lazydocker.Value("kind"), "dependencies") || !py.Equal(lazydocker.Value("targets"),
		[]any{lazydocker.Value("installed_marker")}) {
		t.Fatal(py.Repr(lazydocker))
	}
}

func TestTheConfigsSyncToThePlatformPathWithABackup(t *testing.T) {
	repo := fixtureRepo(t)
	for _, platform := range []platforms.Platform{platforms.MacOS, platforms.Linux} {
		for _, item := range [][3]string{{"posting", postingConfig[0], postingConfig[1]},
			{"posting", postingTheme[0], postingTheme[1]}, {"harlequin", harlequinSource, harlequinTargets[platform.Key]}} {
			name, source, target := item[0], item[1], item[2]
			home := tempHome(t)
			a := newTestApp(t, repo, home, false, &platform)
			if optIn, _ := a.InstalledOptInComponents(nil); slices.Contains(optIn, name) {
				t.Fatalf("%s on a fresh home", name)
			}
			local := filepath.Join(home, target[2:])
			writeFile(t, local, []byte("local\n"), 0o644)
			if err := a.SyncComponent(name); err != nil {
				t.Fatal(err)
			}
			if string(readFile(t, local)) != string(readFile(t, filepath.Join(repo, source))) || isLink(local) {
				t.Fatalf("%s %s: not the managed config", platform.Key, name)
			}
			if name == "harlequin" {
				for key, other := range harlequinTargets {
					if key != platform.Key && fileExists(filepath.Join(home, other[2:])) {
						t.Fatal("the other platform's path was written")
					}
				}
			}
			var backups []string
			_ = filepath.WalkDir(a.BackupDir, func(path string, entry fs.DirEntry, err error) error {
				if err == nil && entry.Type().IsRegular() && entry.Name() == filepath.Base(local) {
					backups = append(backups, string(readFile(t, path)))
				}
				return nil
			})
			if !reflect.DeepEqual(backups, []string{"local\n"}) {
				t.Fatalf("backups %q", backups)
			}
			if optIn, _ := a.InstalledOptInComponents(nil); !reflect.DeepEqual(optIn, []string{name}) {
				t.Fatalf("opt-in %v", optIn)
			}
		}
	}
}

func TestChafaAndYamlToolsAreRetiredWithAOnceOnlyNotice(t *testing.T) {
	repo := fixtureRepo(t)
	root := tempHome(t)
	home, system := filepath.Join(root, "home"), filepath.Join(root, "usr/bin")
	for _, command := range []string{"chafa", "yamllint"} {
		writeFile(t, filepath.Join(system, command), []byte("#!/bin/sh\n"), 0o755)
	}
	// pip --user's yamllint under two Pythons' user sites: the newer one is named, found without running a Python.
	for _, site := range []string{".local/lib/python3.9/site-packages", "Library/Python/3.12/lib/python/site-packages"} {
		os.MkdirAll(filepath.Join(home, site, "yamllint"), 0o777)
	}
	a := newTestApp(t, repo, home, false, nil)
	writeFile(t, a.InstallRecordPath(), []byte(`{"format": 1, "components": ["zsh"], "dependencies": ["git", "chafa", "yaml-tools"]}`), 0o644)
	t.Setenv("PATH", system)
	savedInstallers := availableInstallers
	t.Cleanup(func() { availableInstallers = savedInstallers })
	notices := func(installers ...string) []string {
		availableInstallers = func(platforms.Platform) []string { return installers }
		a.out.Reset()
		a.ReportRetiredPackages()
		var out []string
		for _, line := range strings.Split(a.out.String(), "\n") {
			if _, after, ok := strings.Cut(line, "remove them with: "); ok {
				out = append(out, after)
			}
		}
		return out
	}
	brew := notices("brew")
	if len(brew) < 2 || brew[0] != "brew uninstall chafa" || !strings.Contains(brew[len(brew)-1],
		"python3.12 -m pip uninstall --break-system-packages yamllint PyYAML") {
		t.Fatalf("macOS: %q", brew)
	}
	if got := notices("apt-get"); !reflect.DeepEqual(got[:2], []string{"sudo apt-get remove chafa", "sudo apt-get remove yamllint python3-yaml"}) {
		t.Fatalf("apt: %q", got)
	}
	if got := notices("pacman"); !reflect.DeepEqual(got[:2], []string{"sudo pacman -Rs chafa", "sudo pacman -Rs yamllint python-yaml"}) {
		t.Fatalf("pacman: %q", got)
	}
	writeRecordOf(t, a.App, []string{"zsh"})
	if got := notices("brew"); len(got) > 0 {
		t.Fatalf("the notice repeats after the record dropped chafa and yaml-tools: %q", got)
	}
	// No script imports PyYAML, which no default installs (Python's `git grep` over the fixture's *.py).
	imports := regexp.MustCompile(`(?m)^[[:space:]]*(import yaml|from yaml import)`)
	_ = filepath.WalkDir(repo, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Type().IsRegular() && strings.HasSuffix(path, ".py") && imports.Match(readFile(t, path)) {
			t.Fatalf("%s imports PyYAML", path)
		}
		return nil
	})
}

func TestTheFormerNvmAndNpmCopiesGetAOnceOnlyNotice(t *testing.T) {
	home := filepath.Join(tempHome(t), "home")
	for _, relative := range []string{".nvm/nvm.sh", ".local/lib/node_modules/@earendil-works/pi-coding-agent/package.json"} {
		writeFile(t, filepath.Join(home, relative), []byte("{}\n"), 0o644)
	}
	a := newTestApp(t, fixtureRepo(t), home, false, nil)
	writeFile(t, a.InstallRecordPath(), []byte(`{"format": 1, "components": ["pi"], "dependencies": ["git", "nvm", "pi-coding-agent", "playwright-cli"]}`), 0o644)
	notices := func() []string {
		a.out.Reset()
		a.ReportRetiredNode(false)
		var out []string
		for _, line := range strings.Split(a.out.String(), "\n") {
			if strings.Contains(line, "no longer uses nvm") {
				out = append(out, line)
			}
		}
		return out
	}
	found := notices()
	if len(found) != 1 || !strings.HasSuffix(found[0], "remove them with: rm -rf ~/.nvm ~/.local/lib/node_modules/@earendil-works/pi-coding-agent") {
		t.Fatalf("%q", found)
	}
	if !fileExists(filepath.Join(home, ".nvm/nvm.sh")) {
		t.Fatal("the notice deleted ~/.nvm")
	}
	writeRecordOf(t, a.App, []string{"pi"})
	if got := notices(); len(got) > 0 {
		t.Fatalf("the notice repeats after the record dropped nvm and the npm CLIs: %q", got)
	}
}

func TestTheCustomKindRegistryCoversTheManifest(t *testing.T) {
	repo := fixtureRepo(t)
	components := py.Dict(loadManifest(t, repo).Value("components"))
	kinds := map[string]bool{}
	for _, name := range components.Keys() {
		if kind := py.Str(py.Dict(components.Value(name)).Value("kind")); kind != "sync" && kind != "dependencies" {
			kinds[kind] = true
		}
	}
	registered := map[string]bool{}
	for kind := range CustomKinds {
		registered[kind] = true
	}
	if !reflect.DeepEqual(kinds, registered) {
		t.Fatalf("kinds %v, registry %v", kinds, registered)
	}
	for kind, custom := range CustomKinds {
		// The renderer is an installer package of the checkout (the fixture repository has no Go installer).
		if info, err := os.Stat(gokit.RepoPath(t, custom.Installer)); err != nil || !info.IsDir() {
			t.Fatalf("%s: no package %s", kind, custom.Installer)
		}
		if !slices.Contains([]string{"codex", "pi", "managed", "kit"}, custom.Style) {
			t.Fatalf("%s: style %s", kind, custom.Style)
		}
		// The Python's module: a managed or kit kind has a planner and a label; codex and pi have neither.
		managed := custom.Style == "managed" || custom.Style == "kit"
		if (custom.plan != nil) != (custom.Style == "managed") || managed && custom.Label == "" {
			t.Fatalf("%s: plan %v label %q", kind, custom.plan != nil, custom.Label)
		}
	}
}

func TestNothingBringsTmuxAnyMore(t *testing.T) {
	manifestData := loadManifest(t, fixtureRepo(t))
	components := py.Dict(manifestData.Value("components"))
	for _, retired := range []string{"tmux", "ghostty", "ghostty-font"} {
		if components.Has(retired) {
			t.Fatalf("component %s", retired)
		}
	}
	defaults := py.Dict(py.Dict(manifestData.Value("defaults")).Value("components"))
	for _, platform := range defaults.Keys() {
		names, _ := py.StringList(defaults.Value(platform))
		for _, retired := range []string{"tmux", "ghostty", "ghostty-font"} {
			if slices.Contains(names, retired) {
				t.Fatalf("%s defaults %s", platform, retired)
			}
		}
	}
	for _, kit := range []string{"colab-llm", "vast-llm", "azure-llm"} {
		config := py.Dict(components.Value(kit))
		if config.Has("dependencies") || strings.Contains(py.MustDumps(py.GetOr(config, "packages", py.NewObject()),
			py.DumpOptions{}), "tmux") {
			t.Fatalf("%s brings tmux", kit)
		}
	}
}
