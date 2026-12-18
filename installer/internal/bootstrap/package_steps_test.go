package bootstrap

// test_package_lists.py (PackageStepTests): the steps of an explicit install that read the package lists, against
// fake brew, mise, uv, pacman, sudo and systemctl first on PATH, each recording its calls; homes and every MISE_*
// directory are temporary. The fakes' scripts and the expected tables are ../pkglists/testdata/package_lists.json, a
// frozen copy of the Python suite's literals. Adapted: no python on PATH (the Go installer runs none).

import (
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/installer/internal/app"
	"github.com/whirmill/loomatic/installer/internal/fixture"
	"github.com/whirmill/loomatic/installer/internal/platforms"
	"github.com/whirmill/loomatic/installer/internal/py"
)

// literals is the frozen literals of test_package_lists.py.
func literals(t *testing.T) *py.Object {
	t.Helper()
	data, err := os.ReadFile("../pkglists/testdata/package_lists.json")
	if err != nil {
		t.Fatal(err)
	}
	value, err := py.Loads(string(data))
	if err != nil {
		t.Fatal(err)
	}
	return py.Dict(value)
}

type stepMachine struct {
	t                                       *testing.T
	lit                                     *py.Object
	repo, root, home, bin, log, tools, inst string
	missing                                 string
}

var stepSystemTools = []string{"sh", "bash", "env", "cat", "mkdir", "chmod", "basename", "git", "ls", "tr"}

func newStepMachine(t *testing.T) *stepMachine {
	t.Helper()
	raw, err := os.MkdirTemp("", "package-lists-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(raw) })
	root, _ := filepath.EvalSymlinks(raw)
	repo, err := fixture.FixtureRepo()
	if err != nil {
		t.Fatal(err)
	}
	m := &stepMachine{t: t, lit: literals(t), repo: repo, root: root, home: filepath.Join(root, "home"),
		bin: filepath.Join(root, "bin"), log: filepath.Join(root, "calls.log"), tools: filepath.Join(root, "tools"),
		inst: filepath.Join(root, "mise/mise_data_dir/installs")}
	for _, dir := range []string{m.home, m.bin, m.tools, filepath.Join(root, "fake-uv")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeText(t, m.log, "")
	for _, tool := range stepSystemTools {
		found, err := exec.LookPath(tool)
		if err != nil {
			t.Fatalf("%s is not on PATH: these tests need it", tool)
		}
		if err := os.Symlink(found, filepath.Join(m.tools, tool)); err != nil {
			t.Fatal(err)
		}
	}
	for name, key := range map[string]string{"mise": "FAKE_MISE", "pacman": "FAKE_PACMAN", "brew": "FAKE_BREW", "sudo": "FAKE",
		"systemctl": "FAKE"} {
		m.executable(filepath.Join(m.bin, name), m.text(key))
	}
	m.executable(filepath.Join(root, "fake-uv/uv"), m.text("FAKE_UV"))
	return m
}

func (m *stepMachine) text(name string) string { return py.Str(m.lit.Value(name)) }

func (m *stepMachine) list(name string) []string {
	names, _ := py.StringList(m.lit.Value(name))
	return names
}

func (m *stepMachine) executable(path, text string) string {
	m.t.Helper()
	writeText(m.t, path, text)
	if err := os.Chmod(path, 0o755); err != nil {
		m.t.Fatal(err)
	}
	return path
}

// systemUV is a uv on PATH outside the home, as Homebrew's or the distro's was before #249.
func (m *stepMachine) systemUV() string {
	return m.executable(filepath.Join(m.bin, "uv"), m.text("FAKE_UV"))
}

func (m *stepMachine) path() string { return m.bin + ":" + m.tools }

func (m *stepMachine) env(home string) []string {
	if home == "" {
		home = m.home
	}
	env := []string{"PATH=" + m.path(), "HOME=" + home, "FAKE_LOG=" + m.log, "FAKE_MISSING=" + m.missing}
	for _, name := range miseDirs {
		env = append(env, name+"="+filepath.Join(m.root, "mise", strings.ToLower(name)))
	}
	return append(env, "http_proxy=http://127.0.0.1:9", "https_proxy=http://127.0.0.1:9", "HTTP_PROXY=http://127.0.0.1:9",
		"HTTPS_PROXY=http://127.0.0.1:9", "all_proxy=http://127.0.0.1:9", "ALL_PROXY=http://127.0.0.1:9")
}

// run runs argv as the installer's main on platform with the environment of home ("": the machine's) and extra
// entries; a failed install is exit 1 with its line, as installer/sync.py reports it.
func (m *stepMachine) run(platform platforms.Platform, argv []string, home string, extra ...string) (int, string) {
	m.t.Helper()
	var out bytes.Buffer
	deps := Deps{Root: m.repo, App: app.Deps{Environ: append(m.env(home), extra...), Stdout: &out, Stderr: &out, Platform: &platform}}
	args, code, ok := Parse(argv, deps)
	if !ok {
		return code, out.String()
	}
	code, err := Run(args, deps)
	if err != nil {
		code = 1
		out.WriteString("bootstrap error: " + err.Error() + "\n")
	}
	return code, out.String()
}

// install is `install --yes --home H --components C --dependencies none EXTRA...`.
func (m *stepMachine) install(platform platforms.Platform, components string, extra ...string) (int, string) {
	m.t.Helper()
	return m.run(platform, append([]string{"install", "--yes", "--home", m.home, "--components", components,
		"--dependencies", "none"}, extra...), "")
}

func (m *stepMachine) ok(code int, output string) string {
	m.t.Helper()
	if code != 0 {
		m.t.Fatalf("exit %d: %s", code, tail(output))
	}
	return output
}

func (m *stepMachine) calls(prefix string) []string {
	var out []string
	for _, line := range strings.Split(readText(m.t, m.log), "\n") {
		if line != "" && strings.HasPrefix(line, prefix) {
			out = append(out, line)
		}
	}
	return out
}

func (m *stepMachine) clearLog() { writeText(m.t, m.log, "") }

func (m *stepMachine) record() *py.Object {
	m.t.Helper()
	value, err := py.Loads(readText(m.t, filepath.Join(m.home, ".local/state/loomatic/installed.json")))
	if err != nil {
		m.t.Fatal(err)
	}
	return py.Dict(value)
}

func (m *stepMachine) recorded() []string {
	names, _ := py.StringList(m.record().Value("components"))
	return names
}

func (m *stepMachine) mise(key string) any { return py.Dict(m.lit.Value("MISE")).Value(key) }

func (m *stepMachine) pin(key string) string {
	value := m.mise(key)
	if object, ok := value.(*py.Object); ok {
		return py.Str(object.Value("version"))
	}
	return py.Str(value)
}

func (m *stepMachine) executableName(key string) string { return py.Str(py.Dict(m.lit.Value("EXECUTABLES")).Value(key)) }

// installed is where the fake mise installs key's executable.
func (m *stepMachine) installed(key string) string {
	name := m.executableName(key)
	return filepath.Join(m.inst, name, m.pin(key), name)
}

func readlink(t *testing.T, path string) string {
	t.Helper()
	target, err := os.Readlink(path)
	if err != nil {
		t.Fatalf("%s is no link: %v", path, err)
	}
	return target
}

func (m *stepMachine) expectLinked(keys ...string) {
	m.t.Helper()
	for _, key := range keys {
		if got := readlink(m.t, filepath.Join(m.home, ".local/bin", m.executableName(key))); got != m.installed(key) {
			m.t.Errorf("%s linked to %s", key, got)
		}
	}
}

func (m *stepMachine) uvInstalls() []string {
	var out []string
	for _, call := range m.calls("uv ") {
		if strings.Contains(call, " tool install ") {
			out = append(out, call)
		}
	}
	return out
}

func binPaths(keys []string) []string {
	var out []string
	for _, key := range keys {
		out = append(out, "mise bin-paths "+key)
	}
	return out
}

func joined(lists ...[]string) []string {
	var out []string
	for _, list := range lists {
		out = append(out, list...)
	}
	return out
}

func macOS() platforms.Platform { return platforms.Platform{Key: "darwin", InstallerPriority: []string{"brew"}} }

// bundled is the Brewfile lines the (one) brew bundle got.
func (m *stepMachine) bundled() []string {
	m.t.Helper()
	bundle := m.calls("brew bundle")
	if len(bundle) != 1 {
		m.t.Fatalf("brew bundles %v", bundle)
	}
	log := strings.Split(readText(m.t, m.log), "\n")
	start := slices.Index(log, bundle[0]) + 1
	var lines []string
	for _, line := range log[start:] {
		if !strings.HasPrefix(line, "brew ") && !strings.HasPrefix(line, "cask ") {
			break
		}
		lines = append(lines, line)
	}
	return lines
}


func TestAnExplicitInstallRunsMiseLockedAndUvToolsForTheSelectionOnly(t *testing.T) {
	m := newStepMachine(t)
	output := m.ok(m.install(linuxPacman(), "lazydocker,posting,harlequin"))
	_ = output
	// mise on PATH satisfies the distro mise entry: no package query, no sudo, no Homebrew. uv comes from mise (F12,
	// #249), before the uv tool installs that run on it.
	if got := joined(m.calls("pacman"), m.calls("sudo"), m.calls("brew")); len(got) != 0 {
		t.Errorf("package tools ran: %v", got)
	}
	if got := m.calls("mise "); !slices.Equal(got, []string{"mise install --locked aqua:astral-sh/uv aqua:jesseduffield/lazydocker",
		"mise bin-paths aqua:astral-sh/uv", "mise bin-paths aqua:jesseduffield/lazydocker"}) {
		t.Errorf("mise %v", got)
	}
	seen := m.calls("mise-env ")
	if len(seen) == 0 {
		t.Fatal("mise did not run")
	}
	fields := strings.Fields(seen[0])[1:]
	if fields[0] != filepath.Join(m.repo, "installer/mise.toml") || fields[1] != "1" ||
		fields[2] != filepath.Join(m.root, "mise/mise_data_dir") { // this user's home: the caller's MISE_* directories
		t.Errorf("mise env %v", fields)
	}
	if resolved, _ := filepath.EvalSymlinks(fields[3]); strings.HasPrefix(resolved+"/", m.repo+"/") {
		t.Error("mise ran where a project config could join")
	}
	cutoff := m.text("CUTOFF")
	if got := m.uvInstalls(); !slices.Equal(got, []string{
		"uv tool install --no-progress --python 3.13 --exclude-newer " + cutoff + " --with harlequin-postgres==1.6.0 harlequin==2.18.0",
		"uv tool install --no-progress --python 3.13 --exclude-newer " + cutoff + " posting==2.11.1"}) {
		t.Errorf("uv %v", got)
	}
	// uv's tool environments and their links are the home's.
	for _, call := range m.calls("uv-env ") {
		if call != "uv-env "+m.home+"/.local/share/uv/tools "+m.home+"/.local/bin" {
			t.Errorf("uv env %s", call)
		}
	}
	if got := readlink(t, filepath.Join(m.home, ".local/bin/lazydocker")); got != filepath.Join(m.inst, "lazydocker/0.25.2/lazydocker") {
		t.Errorf("lazydocker %s", got)
	}
	if exists(filepath.Join(m.home, ".local/bin/LICENSE")) || !exists(filepath.Join(m.home, ".local/state/loomatic/lazydocker.installed")) ||
		!exists(filepath.Join(m.home, ".config/posting/config.yaml")) {
		t.Error("a LICENSE was linked, or a marker or configuration missing")
	}
}

func TestKubernetesAzureInstallsItsToolchainFromMiseAndUvTools(t *testing.T) {
	m := newStepMachine(t)
	keys, _ := py.StringList(py.Get(py.Get(m.lit.Value("PACKAGES"), "kubernetes-azure"), "mise"))
	for _, run := range []string{"first", "repeat"} {
		m.clearLog()
		output := m.ok(m.install(linuxPacman(), "kubernetes-azure"))
		if got := joined(m.calls("pacman"), m.calls("sudo"), m.calls("brew")); len(got) != 0 {
			t.Errorf("%s: package tools ran: %v", run, got)
		}
		if got := m.calls("mise "); !slices.Equal(got, append([]string{"mise install --locked " + strings.Join(keys, " ")}, binPaths(keys)...)) {
			t.Errorf("%s: mise %v", run, got)
		}
		if got := m.uvInstalls(); !slices.Equal(got, []string{"uv tool install --no-progress --python 3.13 --exclude-newer " +
			"2026-12-09T00:00:00Z --with pip==26.3 azure-cli==2.94.1"}) {
			t.Errorf("%s: uv %v", run, got)
		}
		m.expectLinked(keys...)
		if exists(filepath.Join(m.home, ".local/bin/LICENSE")) || !exists(filepath.Join(m.home, ".local/state/loomatic/kubernetes-azure.installed")) ||
			!slices.Contains(m.recorded(), "kubernetes-azure") || strings.Contains(output, "Backing up") {
			t.Errorf("%s: markers, record or backups", run)
		}
	}
}

// backups is the paths named name under the backups.
func (m *stepMachine) backups(name string) []string {
	var out []string
	_ = filepath.WalkDir(filepath.Join(m.home, ".local/state/loomatic/backups"), func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Name() == name {
			out = append(out, path)
		}
		return nil
	})
	return out
}

// Rows 1, 4, 5 and 64: the claude, codex and antigravity components' CLIs, with the agent-shell component they imply
// and Worktrunk, all from the package lists. The former archive installs' links move to the backup.
func TestTheHarnessClisInstallFromMiseAndReplaceTheirFormerArchiveLinks(t *testing.T) {
	m := newStepMachine(t)
	keys := joined(m.list("TOOLBELT_MISE"), []string{"http:antigravity-cli", m.text("WORKTRUNK"), "aqua:anthropics/claude-code", "aqua:openai/codex"})
	formers := map[string]string{"claude": ".local/share/claude-code/2.1.341/claude", "codex": ".local/share/codex/0.177.1/bin/codex",
		"agy": ".local/share/antigravity/1.5.28/antigravity", "wt": ".local/share/worktrunk/0.84.0/worktrunk-x86_64-unknown-linux-musl/wt"}
	for name, former := range formers {
		target := m.executable(filepath.Join(m.home, former), "#!/bin/sh\n")
		if err := os.MkdirAll(filepath.Join(m.home, ".local/bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(m.home, ".local/bin", name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, run := range []string{"first", "repeat"} {
		m.clearLog()
		output := m.ok(m.install(linuxPacman(), "antigravity,claude,codex"))
		if got := m.calls("pacman"); !slices.Equal(got, []string{m.text("TOOLBELT_PACMAN")}) {
			t.Errorf("%s: pacman %v", run, got)
		}
		if got := joined(m.calls("sudo"), m.calls("brew")); len(got) != 0 {
			t.Errorf("%s: %v", run, got)
		}
		if got := m.calls("mise "); !slices.Equal(got, append([]string{"mise install --locked go " + strings.Join(keys, " ")}, binPaths(keys)...)) {
			t.Errorf("%s: mise %v", run, got)
		}
		m.expectLinked(keys...)
		if run == "repeat" {
			if strings.Contains(output, "Backing up") {
				t.Error("the repeat run replaced something")
			}
			continue
		}
		// The former archive installs' links move to the run's backup; their directories stay.
		var saved, want []string
		for name, former := range formers {
			if !strings.Contains(output, "Backing up "+filepath.Join(m.home, ".local/bin", name)+" to ") {
				t.Errorf("%s was not backed up", name)
			}
			for _, path := range m.backups(name) {
				saved = append(saved, readlink(t, path))
			}
			want = append(want, filepath.Join(m.home, former))
		}
		sort.Strings(saved)
		sort.Strings(want)
		if !slices.Equal(saved, want) {
			t.Errorf("backups %v", saved)
		}
	}
	for _, name := range []string{"agent-shell", "antigravity", "claude", "codex"} {
		if !slices.Contains(m.recorded(), name) {
			t.Errorf("%s is not recorded", name)
		}
	}
}

// Rows 29, 30, 32-34, 39, 65-70, 73 and 74: the agent-shell component every harness implies (claude here), its tools
// from mise and coreutils from the distro check, yamllint through the uv mise just linked (not the system uv on PATH),
// Worktrunk from mise too; a repeat run replaces nothing.
func TestEveryHarnessBringsTheAgentToolbeltFromThePackageLists(t *testing.T) {
	m := newStepMachine(t)
	toolbelt := m.list("TOOLBELT_MISE")
	keys := joined(toolbelt, []string{"aqua:anthropics/claude-code", m.text("WORKTRUNK")})
	systemUV := m.systemUV()
	for _, run := range []string{"first", "repeat"} {
		m.clearLog()
		output := m.ok(m.install(linuxPacman(), "claude"))
		if !strings.Contains(output, "Implied components: also installing agent-shell") {
			t.Errorf("%s: the implied component was not named", run)
		}
		// The system uv stays; pacman is asked only which package owns it.
		if got := m.calls("pacman"); !slices.Equal(got, []string{m.text("TOOLBELT_PACMAN"), "pacman -Qqo " + systemUV}) {
			t.Errorf("%s: pacman %v", run, got)
		}
		if got := m.calls("mise "); !slices.Equal(got, append([]string{"mise install --locked go " + strings.Join(keys, " ")}, binPaths(keys)...)) {
			t.Errorf("%s: mise %v", run, got)
		}
		m.expectLinked(toolbelt...)
		if got := m.uvInstalls(); !slices.Equal(got, []string{m.text("YAMLLINT")}) || !strings.Contains(output, m.home+"/.local/bin/uv tool install") {
			t.Errorf("%s: uv %v", run, got)
		}
		if !lexists(filepath.Join(m.home, ".local/state/loomatic/agent-shell.installed")) || !superset(m.recorded(), "agent-shell", "claude") ||
			(run == "repeat" && strings.Contains(output, "Backing up")) {
			t.Errorf("%s: marker, record or backups", run)
		}
	}
	// pi, codex and antigravity imply it alike.
	a, err := app.New(m.repo, t.TempDir(), loadPackageManifest(t, m.repo), true, app.Deps{Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}})
	if err != nil {
		t.Fatal(err)
	}
	for _, harness := range py.Dict(m.lit.Value("IMPLIES")).Keys() {
		if got := a.ImpliedComponents([]string{harness}); !slices.Equal(got, []string{harness, "agent-shell"}) {
			t.Errorf("%s implies %v", harness, got)
		}
	}
}

func loadPackageManifest(t *testing.T, repo string) *py.Object {
	t.Helper()
	data, err := app.LoadManifest(filepath.Join(repo, "installer/manifest.toml"))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// #249: a Homebrew or distro copy of a tool that moved to mise is never removed; the install log names it, with the
// command that would remove it. A copy of the user's own under the home is no package's.
func TestASystemCopyStaysBehindMisesLinkAndTheLogNamesItsRemoval(t *testing.T) {
	m := newStepMachine(t)
	script := "#!/bin/sh\n"
	system := filepath.Join(m.root, "usr/bin")
	for _, name := range []string{"rg", "jq"} {
		m.executable(filepath.Join(system, name), script)
	}
	own := m.executable(filepath.Join(m.home, ".cargo/bin/fd"), script)
	// Run by another user's home (HOME) for this one (--home): that user's own copies are no package's either.
	caller := filepath.Join(m.root, "caller")
	callers := m.executable(filepath.Join(caller, ".local/bin/fzf"), script)
	// A link of the user's in a home reached through a symlink, to a file outside the homes: no package's either.
	outside := m.executable(filepath.Join(m.root, "opt/yq"), script)
	if err := os.MkdirAll(filepath.Join(m.home, "tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(m.home, "tools/yq")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(m.home, filepath.Join(m.root, "home-link")); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(m.root, "home-link/tools")
	path := strings.Join([]string{m.path(), system, filepath.Dir(own), filepath.Dir(callers), linked}, ":")
	output := m.ok(m.run(linuxPacman(), []string{"install", "--yes", "--home", m.home, "--components", "agent-shell",
		"--dependencies", "none"}, caller, "PATH="+path))
	if got := m.calls("pacman -Qqo"); !slices.Equal(got, []string{"pacman -Qqo " + system + "/rg", "pacman -Qqo " + system + "/jq"}) {
		t.Errorf("owners %v", got)
	}
	if !strings.Contains(output, "rg: a system copy stays at "+system+"/rg (the installer never removes it; the zsh configuration "+
		"puts mise's ~/.local/bin/rg ahead of it on PATH); if nothing else of yours needs it, remove it with: sudo pacman -Rs pkg-rg") ||
		!strings.Contains(output, "jq: a system copy stays at") {
		t.Errorf("output %s", tail(output))
	}
	for _, path := range []string{own, callers, linked + "/yq"} {
		if strings.Contains(output, path) {
			t.Errorf("a home's own copy was named: %s", path)
		}
	}
	if len(m.calls("sudo")) != 0 || !lexists(filepath.Join(system, "rg")) || !lexists(filepath.Join(system, "jq")) {
		t.Error("a system copy was removed")
	}
	// macOS: the brew on PATH is <prefix>/bin/brew, so this root is the prefix.
	m.clearLog()
	cellar := m.executable(filepath.Join(m.root, "Cellar/ripgrep/15.2.0/bin/rg"), script)
	if err := os.MkdirAll(filepath.Join(m.root, "homebrew-bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(cellar, filepath.Join(m.root, "homebrew-bin/rg")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(m.root, "Caskroom/1password-cli"), 0o755); err != nil {
		t.Fatal(err)
	}
	op := m.executable(filepath.Join(m.root, "usr/local/bin/op"), script)
	output = m.ok(m.run(macOS(), []string{"install", "--yes", "--home", m.home, "--components", "agent-shell,1password-cli",
		"--dependencies", "none"}, "", "PATH="+m.path()+":"+filepath.Join(m.root, "homebrew-bin")+":"+filepath.Dir(op)))
	for _, line := range []string{"rg: a system copy stays at " + m.root + "/homebrew-bin/rg (the installer never removes it; the zsh " +
		"configuration puts mise's ~/.local/bin/rg ahead of it on PATH); if nothing else of yours needs it, remove it with: brew uninstall ripgrep",
		"op: a system copy stays at " + op + " (the installer never removes it; the zsh configuration puts mise's ~/.local/bin/op " +
			"ahead of it on PATH); if nothing else of yours needs it, remove it with: brew uninstall --cask 1password-cli"} {
		if !strings.Contains(output, line) {
			t.Errorf("output lacks %q", line)
		}
	}
	if len(joined(m.calls("pacman"), m.calls("brew uninstall"))) != 0 || !lexists(op) || !lexists(cellar) {
		t.Error("a Homebrew copy was removed")
	}
}

// On macOS the toolbelt is mise's too (#249): the Brewfile brings only mise and coreutils, and mise installs every
// toolbelt key with the harness CLI, at the same pins as on Linux.
func TestMacosInstallsTheAgentToolbeltFromMise(t *testing.T) {
	m := newStepMachine(t)
	m.ok(m.install(macOS(), "claude"))
	if got := m.bundled(); len(got) < 2 || !slices.Equal(got[:2], []string{`brew "mise"`, `brew "coreutils"`}) {
		t.Errorf("bundle %v", got)
	}
	toolbelt := m.list("TOOLBELT_MISE")
	if got := m.calls("mise install"); !slices.Equal(got, []string{"mise install --locked go " + strings.Join(toolbelt, " ") +
		" aqua:anthropics/claude-code " + m.text("WORKTRUNK")}) {
		t.Errorf("mise %v", got)
	}
	// The pinned Go is the installer's build toolchain: not linked into ~/.local/bin (the go on PATH is yours).
	if lexists(filepath.Join(m.home, ".local/bin/go")) {
		t.Error("go was linked")
	}
	for _, key := range toolbelt {
		if info, err := os.Lstat(filepath.Join(m.home, ".local/bin", m.executableName(key))); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Errorf("%s is not linked", key)
		}
	}
	if got := m.uvInstalls(); !slices.Equal(got, []string{m.text("YAMLLINT")}) || len(joined(m.calls("pacman"), m.calls("sudo"))) != 0 ||
		!lexists(filepath.Join(m.home, ".local/state/loomatic/agent-shell.installed")) {
		t.Errorf("uv %v", got)
	}
}

// An upgraded home: herdr's former archive link and the rex that `rex server install` wrote, with its systemd unit.
// Both binaries come from mise --locked; the former copies move to the backup; the unit is untouched and systemctl
// never runs; a repeat run replaces nothing.
func TestTheHerdrTuiAndTheRexServerInstallFromMiseOnLinux(t *testing.T) {
	m := newStepMachine(t)
	bin := filepath.Join(m.home, ".local/bin")
	former := m.executable(filepath.Join(m.home, ".local/share/herdr/0.9.5/herdr"), "#!/bin/sh\necho 'herdr 0.9.5'\n")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(former, filepath.Join(bin, "herdr")); err != nil {
		t.Fatal(err)
	}
	m.executable(filepath.Join(bin, "rex"), "#!/bin/sh\necho 'rex 1.0.1'\n")
	unit := filepath.Join(m.home, ".config/systemd/user/rex.service")
	writeText(t, unit, "[Service]\nExecStart=%h/.local/bin/rex server run\n")
	before := readText(t, unit)
	keys := []string{"github:herdrdev/herdr", "http:rex"}
	for _, run := range []string{"first", "repeat"} {
		m.clearLog()
		output := m.ok(m.install(linuxPacman(), "herdr,rex"))
		if got := joined(m.calls("pacman"), m.calls("sudo"), m.calls("brew"), m.calls("systemctl")); len(got) != 0 {
			t.Errorf("%s: %v", run, got)
		}
		if got := m.calls("mise "); !slices.Equal(got, append([]string{"mise install --locked " + strings.Join(keys, " ")}, binPaths(keys)...)) {
			t.Errorf("%s: mise %v", run, got)
		}
		if readlink(t, filepath.Join(bin, "herdr")) != filepath.Join(m.inst, "herdr/github_herdrdev_herdr/herdr") ||
			readlink(t, filepath.Join(bin, "rex")) != filepath.Join(m.inst, "rex/http_rex/rex") {
			t.Errorf("%s: links", run)
		}
		if readText(t, unit) != before || !lexists(filepath.Join(m.home, ".config/herdr/config.toml")) ||
			!superset(m.recorded(), "herdr", "rex") || m.record().Has("dependencies") || (run == "repeat" && strings.Contains(output, "Backing up")) {
			t.Errorf("%s: unit, configuration, record or backups", run)
		}
	}
	var saved []string
	for _, name := range []string{"herdr", "rex"} {
		for _, path := range m.backups(name) {
			if filepath.Base(filepath.Dir(path)) == "bin" {
				saved = append(saved, name)
				if name == "rex" && readText(t, path) != "#!/bin/sh\necho 'rex 1.0.1'\n" {
					t.Error("the saved rex differs")
				}
			}
		}
	}
	if !slices.Equal(saved, []string{"herdr", "rex"}) || !lexists(former) {
		t.Errorf("backups %v", saved)
	}
}

func TestMacosInstallsHerdrAndTheHerdrAppCask(t *testing.T) {
	m := newStepMachine(t)
	m.ok(m.install(macOS(), "herdr,herdr-app"))
	if got := m.bundled(); !slices.Equal(got[:2], []string{`brew "mise"`, `cask "herdr-app"`}) {
		t.Errorf("bundle %v", got)
	}
	if got := m.calls("mise install"); !slices.Equal(got, []string{"mise install --locked github:herdrdev/herdr"}) ||
		!lexists(filepath.Join(m.home, ".local/state/loomatic/herdr-app.installed")) {
		t.Errorf("mise %v", got)
	}
}

func TestHerdrAppInstallsNothingOnLinuxWhereHerdrCoreIsAManualStep(t *testing.T) {
	m := newStepMachine(t)
	m.ok(m.install(linuxPacman(), "herdr-app"))
	if got := joined(m.calls("mise"), m.calls("pacman"), m.calls("brew"), m.calls("sudo")); len(got) != 0 || strings.Contains(readText(t, m.log), "herdr") {
		t.Errorf("ran %v", got)
	}
	for _, name := range []string{"herdr-core", "hc"} {
		if lexists(filepath.Join(m.home, ".local/bin", name)) {
			t.Errorf("%s was installed", name)
		}
	}
	if !lexists(filepath.Join(m.home, ".local/state/loomatic/herdr-app.installed")) {
		t.Error("no marker")
	}
}
