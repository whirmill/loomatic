package bootstrap

// test_minimal_defaults_bootstrap.py: minimal bootstrap defaults (issue #25, phase B): the default components, the
// agent-shell component every harness implies, the opt-in nvim and ssh markers and packages, the former full alias and
// the toolkit component its former alias and tools select ([retired.dependencies]), existing-install preservation
// (install --yes, configuration only), the fresh-home dry-run selection and an overlay's [selection].

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/app"
	"github.com/whirmill/loomatic/tools/installer/internal/manifest"
	"github.com/whirmill/loomatic/tools/installer/internal/platforms"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

// Every platform's: no multiplexer backend (#239, one backend per machine, no built-in one).
var defaultComponents = []string{"zsh", "mux", "codex", "pi", "claude", "antigravity", "engram-memory", "worktrunk",
	"orchestration", "git"}

// git and zsh from the Brewfile (macOS) or the distro check (Linux), with the default git and zsh components (#171).
var defaultSystemPackages = []string{"git", "zsh"}

const toolbeltComponent = "agent-shell"
const worktrunkKey = "aqua:max-sixty/worktrunk"

// Each harness brings its CLI and Worktrunk from installer/mise.toml (#171): Pi's on mise's node, installed first.
var harnessCLIPackages = map[string][]string{
	"pi":          {"node", "npm:@earendil-works/pi-coding-agent", worktrunkKey},
	"claude":      {"aqua:anthropics/claude-code", worktrunkKey},
	"codex":       {"aqua:openai/codex", worktrunkKey},
	"antigravity": {"http:antigravity-cli", worktrunkKey},
}

// A few of nvim's package-list entries: an install that does not select nvim names none of them.
var nvimPackageEntries = []string{"npm:basedpyright", "github:JohnnyMorganz/StyLua", "aqua:artempyanykh/marksman",
	"aqua:LuaLS/lua-language-server", "aqua:neovim/neovim", "base-devel"}

// nvim's package lists (#171, 8a; #249): the editor toolchain, lazygit, the default language servers, StyLua and ruff.
var nvimPackages = py.NewObject(
	"brew", []any{"make", "unzip", "gnu-tar", "curl", "mise"},
	"distro", []any{"base-devel", "make", "unzip", "tar", "curl", "mise"},
	"mise", []any{"node", "aqua:neovim/neovim", "aqua:tree-sitter/tree-sitter", "aqua:jesseduffield/lazygit",
		"aqua:LuaLS/lua-language-server", "aqua:artempyanykh/marksman", "aqua:BurntSushi/ripgrep", "aqua:sharkdp/fd",
		"npm:vscode-langservers-extracted", "npm:typescript", "npm:typescript-language-server",
		"npm:basedpyright", "npm:bash-language-server", "npm:dockerfile-language-server-nodejs",
		"npm:@microsoft/compose-language-service", "npm:yaml-language-server", "github:tamasfe/taplo",
		"github:JohnnyMorganz/StyLua", "aqua:astral-sh/uv"},
	"uv", []any{"ruff"})

// The former toolkit alias's tools: the toolkit component carries them now, and each former name selects it.
var toolkitFormer = []string{"bat", "btop", "watch", "direnv", "tree", "pv", "gitleaks", "lazygit"}

var (
	fullCarriers = []string{"agent-shell", "browser-debug", "git", "herdr", "nvim", "toolkit", "zsh"}
	baseCarriers = []string{"agent-shell", "git", "herdr", "nvim", "toolkit", "zsh"}
	// Former dependency names that select the nvim component now (and base and full, which also select the toolkit).
	editorFormer = []string{"nvim", "neovim", "tree-sitter", "c-compiler", "make", "unzip", "tar", "ruff"}
)

func platformFor(key string) platforms.Platform {
	if key == "darwin" {
		return platforms.Platform{Key: "darwin", InstallerPriority: []string{"brew"}}
	}
	return platforms.Platform{Key: key, InstallerPriority: []string{"apt-get", "dnf", "yay", "pacman", "brew"}}
}

// exactMembers checks actual has expected's members, once each.
func exactMembers(t *testing.T, actual, expected []string, label string) {
	t.Helper()
	if len(slices.Compact(slices.Sorted(slices.Values(actual)))) != len(actual) {
		t.Errorf("%s contains duplicates: %v", label, actual)
	}
	if !reflect.DeepEqual(slices.Sorted(slices.Values(actual)), slices.Sorted(slices.Values(expected))) {
		t.Errorf("%s: got %v, expected %v", label, actual, expected)
	}
}

// dryApp is an installer of h's repository for home (a dry run unless real), its output captured.
func (h *backendHome) dryApp(t *testing.T, home string, dryRun bool) (*app.App, *bytes.Buffer) {
	t.Helper()
	var out bytes.Buffer
	a, err := app.New(h.repo, home, h.manifest, dryRun, app.Deps{Environ: cleanEnv(home), Stdout: &out, Stderr: &out})
	if err != nil {
		t.Fatal(err)
	}
	return a, &out
}

func strings_(value any) []string {
	names, _ := py.StringList(value)
	return names
}

func retiredDependency(manifestData *py.Object, name string) []string {
	return strings_(py.GetOr(py.Dict(py.GetOr(py.Dict(py.GetOr(manifestData, "retired", nil)), "dependencies", nil)), name, nil))
}

func component(manifestData *py.Object, name string) *py.Object {
	return py.Dict(py.Get(py.Get(manifestData, "components"), name))
}

// Criterion 1
func TestDefaultComponentsExcludeNvimAndSsh(t *testing.T) {
	h := newBackendHome(t)
	if problems := manifest.Validate(h.manifest); len(problems) != 0 {
		t.Fatalf("manifest: %v", problems)
	}
	defaults := py.Dict(py.Get(py.Get(h.manifest, "defaults"), "components"))
	for _, key := range []string{"darwin", "linux", "default"} {
		exactMembers(t, strings_(defaults.Value(key)), defaultComponents, "defaults.components."+key)
	}
	for _, platform := range defaults.Keys() {
		names := strings_(defaults.Value(platform))
		if slices.Contains(names, "nvim") || slices.Contains(names, "ssh") {
			t.Errorf("nvim or ssh is a default on %s", platform)
		}
	}
	if !py.Dict(py.Get(h.manifest, "components")).Has("nvim") || !py.Dict(py.Get(h.manifest, "components")).Has("ssh") {
		t.Error("nvim and ssh are components")
	}
	a, _ := h.dryApp(t, h.home, true)
	for _, key := range []string{"darwin", "linux", "other"} {
		a.Platform = platformFor(key)
		exactMembers(t, a.DefaultComponents(nil), defaultComponents, "DefaultComponents("+key+")")
	}
}

// Criterion 3: every harness implies the agent-shell component, its toolbelt (test_package_lists.py holds its
// packages and installs them).
func TestHarnessesImplyTheAgentShellComponent(t *testing.T) {
	h := newBackendHome(t)
	for _, name := range []string{"agent-shell", "agent-search", "agent-checks"} { // the former toolbelt aliases
		if got := retiredDependency(h.manifest, name); !slices.Equal(got, []string{toolbeltComponent}) {
			t.Errorf("%s: %v", name, got)
		}
	}
	a, _ := h.dryApp(t, h.home, true)
	for harness, keys := range harnessCLIPackages {
		if got := a.ImpliedComponents([]string{harness}); !slices.Equal(got, []string{harness, toolbeltComponent}) {
			t.Errorf("%s implies %v", harness, got)
		}
		if got := a.PackageSelection([]string{harness})["mise"]; !slices.Equal(got, keys) {
			t.Errorf("%s mise %v", harness, got)
		}
	}
}

// markerComponent checks name's installed marker: a dry run writes none, a real sync writes it.
func markerComponent(t *testing.T, name string) {
	h := newBackendHome(t)
	marker := "~/.local/state/loomatic/" + name + ".installed"
	if got := component(h.manifest, name).Value("installed_marker"); got != marker {
		t.Errorf("%s installed_marker: %v", name, got)
	}
	for _, dryRun := range []bool{true, false} {
		home := filepath.Join(h.root, map[bool]string{true: "dry-home", false: "real-home"}[dryRun])
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatal(err)
		}
		a, out := h.dryApp(t, home, dryRun)
		if err := a.ApplyInstall([]string{name}, true); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		_, err := os.Stat(filepath.Join(home, ".local/state/loomatic", name+".installed"))
		if dryRun == (err == nil) {
			t.Errorf("%s marker after a dry run %v: %v", name, dryRun, err)
		}
	}
}

// Criterion 4
func TestNvimComponentMarkerAndPackages(t *testing.T) {
	h := newBackendHome(t)
	if got := component(h.manifest, "nvim").Value("packages"); !py.Equal(got, nvimPackages) {
		t.Errorf("nvim packages %s", py.MustDumps(got, py.DumpOptions{}))
	}
	markerComponent(t, "nvim")
}

// Criterion 5
func TestSshComponentInstalledMarker(t *testing.T) { markerComponent(t, "ssh") }

// resolveRetired is the components the retired names of raw select, and the deprecation lines.
func (h *backendHome) resolveRetired(t *testing.T, raw string) ([]string, string) {
	t.Helper()
	a, out := h.dryApp(t, h.home, true)
	if err := a.ResolveDependencies(&raw, ""); err != nil {
		t.Fatal(err)
	}
	return a.RetiredDependencyComponents, out.String()
}

// Criterion 6
func TestTheFormerToolkitAliasAndToolsSelectTheToolkitComponent(t *testing.T) {
	h := newBackendHome(t)
	toolkit := component(h.manifest, "toolkit")
	if toolkit.Value("kind") != "dependencies" || !slices.Equal(strings_(toolkit.Value("adopts_dependencies")), toolkitFormer) {
		t.Errorf("toolkit %s", py.MustDumps(toolkit, py.DumpOptions{}))
	}
	defaults := py.Dict(py.Get(py.Get(h.manifest, "defaults"), "components"))
	for _, platform := range defaults.Keys() {
		if slices.Contains(strings_(defaults.Value(platform)), "toolkit") {
			t.Errorf("toolkit is a default component on %s", platform)
		}
	}
	for _, name := range append([]string{"toolkit"}, toolkitFormer...) {
		if got := retiredDependency(h.manifest, name); !slices.Equal(got, []string{"toolkit"}) {
			t.Errorf("%s: %v", name, got)
		}
	}
	// base and full also named herdr, the editor toolchain, the agent toolbelt, git and zsh; full playwright-cli too.
	for name, carriers := range map[string][]string{"base": baseCarriers, "full": fullCarriers} {
		if got := retiredDependency(h.manifest, name); !slices.Equal(got, carriers) {
			t.Errorf("%s: %v", name, got)
		}
	}
	selected, errors := h.resolveRetired(t, "toolkit,bat")
	if !slices.Equal(selected, []string{"toolkit"}) || !strings.Contains(errors, "--dependencies: 'toolkit' is no longer "+
		"a dependency: the package lists install it with the component toolkit") {
		t.Errorf("selected %v: %s", selected, errors)
	}
}

// The editor toolchain and ruff moved to nvim's package lists (#171, 8a): the former nvim alias and each former
// dependency name select the nvim component, with one deprecation line each; none is a dependency any more.
func TestTheFormerEditorNamesSelectTheNvimComponent(t *testing.T) {
	h := newBackendHome(t)
	for _, name := range editorFormer {
		if got := retiredDependency(h.manifest, name); !slices.Equal(got, []string{"nvim"}) {
			t.Errorf("%s: %v", name, got)
		}
	}
	selected, errors := h.resolveRetired(t, strings.Join(editorFormer, ","))
	if !slices.Equal(selected, []string{"nvim"}) {
		t.Errorf("selected %v", selected)
	}
	var named []string
	for _, line := range strings.Split(strings.TrimSpace(errors), "\n") {
		named = append(named, strings.Split(line, "'")[1])
	}
	if !slices.Equal(named, editorFormer) || !strings.Contains(errors, "--dependencies: 'neovim' is no longer a "+
		"dependency: the package lists install it with the component nvim") {
		t.Errorf("notices %q", errors)
	}
}

// Criterion 7: its last members, git and zsh, moved to the git and zsh components (#171): full is a retired name now;
// playwright-cli, full's one addition to the former defaults, is the browser-debug component's now.
func TestFullKeepsSelectingThePrePhaseBContentsThroughTheirComponents(t *testing.T) {
	h := newBackendHome(t)
	if !slices.Contains(retiredDependency(h.manifest, "full"), "browser-debug") {
		t.Error("full lost browser-debug")
	}
	if selected, _ := h.resolveRetired(t, "full"); !slices.Equal(selected, fullCarriers) {
		t.Errorf("selected %v", selected)
	}
	if !slices.Contains(strings_(py.Get(component(h.manifest, "nvim").Value("packages"), "mise")), "node") {
		t.Error("nvim lost node")
	}
}

func repoHead(t *testing.T, repo string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", repo, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

func writeInstallRecord(t *testing.T, home, commit string, components ...string) {
	t.Helper()
	list := []any{}
	for _, name := range components {
		list = append(list, name)
	}
	record := py.NewObject("format", int64(1), "commit", commit, "components", list, "dependencies", []any{"git"})
	writeText(t, filepath.Join(home, ".local/state/loomatic/installed.json"), py.MustDumps(record, py.DumpOptions{}))
}

// installSkipDeps is `install --yes --skip-dependency-install --home home EXTRA...` (antidote's checkout in place).
func (h *backendHome) installSkipDeps(t *testing.T, home string, extra ...string) string {
	t.Helper()
	antidote := filepath.Join(home, ".antidote/antidote.zsh")
	if _, err := os.Stat(antidote); err != nil {
		writeText(t, antidote, "# fixture\n")
	}
	var out bytes.Buffer
	deps := Deps{Root: h.repo, App: app.Deps{Environ: cleanEnv(home), Stdout: &out, Stderr: &out}}
	args, code, ok := Parse(append([]string{"install", "--yes", "--skip-dependency-install", "--home", home}, extra...), deps)
	if !ok {
		t.Fatalf("parse exit %d: %s", code, out.String())
	}
	if code, err := Run(args, deps); err != nil || code != 0 {
		output := out.String()
		t.Fatalf("exit %d %v: %s", code, err, output[max(0, len(output)-2000):])
	}
	return out.String()
}

func readRecord(t *testing.T, home string) *py.Object {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(home, ".local/state/loomatic/installed.json"))
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := py.Loads(string(data))
	if err != nil {
		t.Fatal(err)
	}
	return py.Dict(loaded)
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func lexists(path string) bool { _, err := os.Lstat(path); return err == nil }

// expectRecorded checks the record lists every name of has, none of hasNot, and no overlay.
func expectRecorded(t *testing.T, home string, has, hasNot []string) {
	t.Helper()
	record := readRecord(t, home)
	recorded := strings_(record.Value("components"))
	for _, name := range has {
		if !slices.Contains(recorded, name) {
			t.Errorf("%s is not recorded: %v", name, recorded)
		}
	}
	for _, name := range hasNot {
		if slices.Contains(recorded, name) {
			t.Errorf("%s is recorded: %v", name, recorded)
		}
	}
	if record.Has("overlay") {
		t.Error("an overlay was recorded")
	}
}

// Criterion 8 (install --yes)
func TestExistingInstallKeepsRecordedNvimOnlyOnInstallYes(t *testing.T) {
	h := newBackendHome(t)
	writeInstallRecord(t, h.home, repoHead(t, h.repo), "zsh", "nvim")
	synced, _ := h.selectComponents(t, platforms.Detect(""), nil)
	if !slices.Contains(synced, "nvim") || slices.Contains(synced, "ssh") {
		t.Errorf("synced %v", synced)
	}
	h.installSkipDeps(t, h.home)
	if !isFile(filepath.Join(h.home, ".config/nvim/init.lua")) || !isFile(filepath.Join(h.home, ".local/state/loomatic/nvim.installed")) {
		t.Error("nvim was not synced or its marker not written")
	}
	if lexists(filepath.Join(h.home, ".ssh/config")) || lexists(filepath.Join(h.home, ".local/state/loomatic/ssh.installed")) {
		t.Error("unrecorded ssh was synced")
	}
	expectRecorded(t, h.home, []string{"nvim"}, []string{"ssh"})
}

func TestExistingInstallKeepsRecordedSshOnlyOnInstallYes(t *testing.T) {
	h := newBackendHome(t)
	writeInstallRecord(t, h.home, repoHead(t, h.repo), "zsh", "ssh")
	synced, output := h.selectComponents(t, platforms.Detect(""), nil)
	if !slices.Contains(synced, "ssh") || slices.Contains(synced, "nvim") {
		t.Errorf("synced %v", synced)
	}
	for _, entry := range nvimPackageEntries {
		if strings.Contains(output, entry) {
			t.Errorf("nvim's %s selected without nvim", entry)
		}
	}
	h.installSkipDeps(t, h.home)
	if !isFile(filepath.Join(h.home, ".ssh/config")) || !isFile(filepath.Join(h.home, ".local/state/loomatic/ssh.installed")) {
		t.Error("ssh was not synced or its marker not written")
	}
	if lexists(filepath.Join(h.home, ".config/nvim")) || lexists(filepath.Join(h.home, ".local/state/loomatic/nvim.installed")) {
		t.Error("unrecorded nvim was synced")
	}
	expectRecorded(t, h.home, []string{"ssh"}, []string{"nvim"})
}

func TestExistingInstallKeepsRecordedNvimAndSshTogetherOnInstallYes(t *testing.T) {
	h := newBackendHome(t)
	writeInstallRecord(t, h.home, repoHead(t, h.repo), "zsh", "nvim", "ssh")
	h.installSkipDeps(t, h.home)
	for _, relative := range []string{".config/nvim/init.lua", ".ssh/config", ".local/state/loomatic/nvim.installed",
		".local/state/loomatic/ssh.installed"} {
		if !isFile(filepath.Join(h.home, relative)) {
			t.Errorf("~/%s is missing", relative)
		}
	}
	expectRecorded(t, h.home, []string{"nvim", "ssh"}, nil)
}

// Criterion 9: the toolbelt's mise keys, on both platforms (#249): the agent-shell component the harnesses imply.
func TestFreshHomeInstallDryRunSelectsMinimalDefaultsAndToolbelts(t *testing.T) {
	toolbelt := []string{"aqua:astral-sh/uv", "aqua:mikefarah/yq", "github:ast-grep/ast-grep", "aqua:gitlab.com/gitlab-org/cli",
		"aqua:koalaman/shellcheck", "aqua:mvdan/sh", "aqua:rhysd/actionlint", "aqua:BurntSushi/ripgrep",
		"aqua:sharkdp/fd", "aqua:junegunn/fzf", "aqua:jqlang/jq", "aqua:cli/cli"}
	for _, key := range []string{"darwin", "linux"} {
		t.Run(key, func(t *testing.T) {
			h := newBackendHome(t)
			synced, output := h.selectComponents(t, platformFor(key), nil)
			if entries, _ := os.ReadDir(h.home); len(entries) != 0 {
				t.Errorf("the dry run wrote into the fresh home: %v", entries)
			}
			exactMembers(t, synced, append(slices.Clone(defaultComponents), toolbeltComponent), "fresh home components")
			if !strings.Contains(output, "Implied components: also installing "+toolbeltComponent) {
				t.Error("the implied component was not named")
			}
			var defaultsLine string
			for _, line := range strings.Split(output, "\n") {
				if strings.Contains(line, "mise install --locked") {
					defaultsLine = line
					break
				}
			}
			// No backend's package step (#239): neither the Herdr TUI nor the Rex server without a choice.
			for _, entry := range []string{"github:herdrdev/herdr", "http:rex"} {
				if strings.Contains(defaultsLine, entry) {
					t.Errorf("a backend's %s: %s", entry, defaultsLine)
				}
			}
			for _, entry := range nvimPackageEntries {
				if strings.Contains(output, entry) {
					t.Errorf("a language server %s", entry)
				}
			}
			// git and zsh: the distro check on Linux (a dry run names it), the Brewfile's bundle on macOS.
			if key == "linux" {
				var check string
				for _, line := range strings.Split(output, "\n") {
					if strings.Contains(line, "Would check the distro packages") {
						check = line
						break
					}
				}
				for _, name := range defaultSystemPackages {
					if !slices.Contains(strings.Fields(check), name) {
						t.Errorf("the distro check lacks %s: %q", name, check)
					}
				}
			} else if !strings.Contains(output, "brew bundle install --no-upgrade") {
				t.Error("no brew bundle")
			}
			for _, entry := range toolbelt {
				if !strings.Contains(defaultsLine, entry) {
					t.Errorf("toolbelt %s missing: %s", entry, defaultsLine)
				}
			}
			for _, keys := range harnessCLIPackages {
				for _, entry := range keys {
					if !strings.Contains(defaultsLine, entry) {
						t.Errorf("harness CLI %s missing", entry)
					}
				}
			}
		})
	}
}

func (h *backendHome) selectionOverlay(t *testing.T, dependencies string) string {
	t.Helper()
	overlay := filepath.Join(h.root, "overlay")
	writeText(t, filepath.Join(overlay, app.OverlayManifest),
		"format = 1\n[selection]\ncomponents = [\"nvim\", \"ssh\"]\ndependencies = [\""+dependencies+"\"]\n")
	return overlay
}

// Criterion 10 (overlay with nvim, ssh, toolkit)
func TestOverlaySelectionInstallsNvimSshAndTheFormerToolkitAlias(t *testing.T) {
	h := newBackendHome(t)
	overlay := h.selectionOverlay(t, "toolkit")
	plan, err := app.LoadOverlay(overlay, h.home, "", func(string) (string, bool) { return "", false }, app.CatalogOf(h.manifest))
	if err != nil {
		t.Fatalf("overlay [selection] naming nvim, ssh and toolkit was rejected: %v", err)
	}
	// The former alias selects the toolkit component, kept apart from the components the overlay lists.
	if !slices.Equal(plan.Selection.Components, []string{"nvim", "ssh"}) || !slices.Equal(plan.Selection.RetiredComponents, []string{"toolkit"}) ||
		len(plan.Selection.Deprecations()) != 1 {
		t.Errorf("selection %+v", plan.Selection)
	}
	synced, _ := h.selectComponents(t, platforms.Detect(""), nil, "--overlay", overlay)
	if !superset(synced, "nvim", "ssh", "toolkit") || slices.Contains(synced, "browser-debug") {
		t.Errorf("synced %v", synced)
	}
	real := filepath.Join(h.root, "real-home")
	h.installSkipDeps(t, real, "--overlay", overlay)
	for _, relative := range []string{".config/nvim/init.lua", ".ssh/config", ".local/state/loomatic/nvim.installed",
		".local/state/loomatic/ssh.installed"} {
		if !isFile(filepath.Join(real, relative)) {
			t.Errorf("~/%s is missing", relative)
		}
	}
	record := readRecord(t, real)
	if !superset(strings_(record.Value("components")), "nvim", "ssh") || !py.Equal(record.Value("overlay"), py.NewObject("path", overlay)) {
		t.Errorf("record %s", py.MustDumps(record, py.DumpOptions{}))
	}
}

func superset(got []string, want ...string) bool {
	for _, name := range want {
		if !slices.Contains(got, name) {
			return false
		}
	}
	return true
}

// Criterion 10 (overlay with nvim, ssh, full)
func TestOverlaySelectionInstallsNvimSshAndFullAlias(t *testing.T) {
	h := newBackendHome(t)
	overlay := h.selectionOverlay(t, "full")
	plan, err := app.LoadOverlay(overlay, h.home, "", func(string) (string, bool) { return "", false }, app.CatalogOf(h.manifest))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(plan.Selection.Components, []string{"nvim", "ssh"}) || !slices.Equal(plan.Selection.RetiredComponents,
		[]string{"agent-shell", "browser-debug", "git", "herdr", "nvim", "toolkit", "zsh"}) {
		t.Errorf("selection %+v", plan.Selection)
	}
	// The overlay adds nvim, ssh and the non-default full tools over the minimal defaults.
	a, out := h.dryApp(t, h.home, true)
	if _, err := a.SetOverlay(overlay, ""); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	base, err := a.ResolveComponents(nil)
	if err != nil {
		t.Fatal(err)
	}
	added := a.AddOverlaySelection(base, false, false)
	if slices.Contains(base, "nvim") || slices.Contains(base, "ssh") || !superset(added, "nvim", "ssh", "toolkit", "browser-debug") {
		t.Errorf("base %v added %v", base, added)
	}
	synced, _ := h.selectComponents(t, platforms.Detect(""), nil, "--overlay", overlay)
	if !superset(synced, "nvim", "ssh") {
		t.Errorf("synced %v", synced)
	}
}
