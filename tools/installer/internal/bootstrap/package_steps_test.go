package bootstrap

// test_package_lists.py (PackageStepTests): the steps of an explicit install that read the package lists, against
// fake brew, mise, uv, pacman, sudo and systemctl first on PATH, each recording its calls; homes and every MISE_*
// directory are temporary. The fakes' scripts and the expected tables are ../pkglists/testdata/package_lists.json, a
// frozen copy of the Python suite's literals. Adapted: no python on PATH (the Go installer runs none).

import (
	"bytes"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/app"
	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
	"github.com/whirmill/loomatic/tools/installer/internal/paths"
	"github.com/whirmill/loomatic/tools/installer/internal/pkglists"
	"github.com/whirmill/loomatic/tools/installer/internal/platforms"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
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
	errs                                    *bytes.Buffer // stderr apart from stdout, when set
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
// entries; a failed install is exit 1 with its line, as installer/sync reports it.
func (m *stepMachine) run(platform platforms.Platform, argv []string, home string, extra ...string) (int, string) {
	m.t.Helper()
	var out bytes.Buffer
	var stderr io.Writer = &out
	if m.errs != nil {
		stderr = m.errs
	}
	deps := Deps{Root: m.repo, App: app.Deps{Environ: append(m.env(home), extra...), Stdout: &out, Stderr: stderr, Platform: &platform}}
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

func (m *stepMachine) executableName(key string) string {
	return py.Str(py.Dict(m.lit.Value("EXECUTABLES")).Value(key))
}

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

func macOS() platforms.Platform {
	return platforms.Platform{Key: "darwin", InstallerPriority: []string{"brew"}}
}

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

// On macOS the toolbelt is mise's too (#249): the Brewfile brings only mise, coreutils and the gawk, GNU sed and flock
// macOS lacks (#638), and mise installs every toolbelt key with the harness CLI, at the same pins as on Linux.
func TestMacosInstallsTheAgentToolbeltFromMise(t *testing.T) {
	m := newStepMachine(t)
	m.ok(m.install(macOS(), "claude"))
	gnu := []string{`brew "mise"`, `brew "coreutils"`, `brew "gawk"`, `brew "gnu-sed"`, `brew "flock"`}
	if got := m.bundled(); len(got) < len(gnu) || !slices.Equal(got[:len(gnu)], gnu) {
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
		if got := m.calls("mise "); !slices.Equal(got, append([]string{"mise install --locked go " + strings.Join(keys, " ")}, binPaths(keys)...)) {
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
	// via-egress is a Go command (#308): the go key comes with the component.
	if got := m.calls("mise install"); !slices.Equal(got, []string{"mise install --locked go github:herdrdev/herdr"}) ||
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

// expectAntidoteLinked: the zsh component's antidote (#262): mise installed it and ~/.local/share/antidote points to
// that install, so the antidote check names nothing.
func (m *stepMachine) expectAntidoteLinked(output string) {
	m.t.Helper()
	link := filepath.Join(m.home, ".local/share/antidote")
	if target, err := os.Readlink(link); err != nil || target != filepath.Join(m.inst, "http-antidote/2.4.0") {
		m.t.Errorf("antidote link %q %v: %s", target, err, tail(output))
	}
	if strings.Contains(output, "antidote (~/") {
		m.t.Error("the antidote check named something")
	}
}

func (m *stepMachine) antidoteCalls() []string {
	return []string{"mise install --locked http:antidote", "mise where http:antidote"}
}

// antidote (#262) has no executable: the zsh component's explicit install links ~/.local/share/antidote to mise's
// install of it, never ~/.local/bin. A link to another mise version is replaced without a backup; anything else there
// moves into the run's backup.
func TestAntidoteFromMiseIsLinkedAtLocalShareReplacingAFormerMiseLinkAndBackingUpTheRest(t *testing.T) {
	m := newStepMachine(t)
	link := filepath.Join(m.home, ".local/share/antidote")
	mine := filepath.Join(m.root, "my-antidote")
	for _, dir := range []string{filepath.Dir(link), mine} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, item := range []struct {
		name, place string
		backedUp    bool
	}{{"none", "", false}, {"current", "current", false}, {"another mise version", filepath.Join(m.inst, "http-antidote/2.3.0"), false},
		{"a link of the user's", mine, true}, {"a directory", "directory", true}} {
		m.clearLog()
		if isLink(link) {
			os.Remove(link)
		}
		switch item.place {
		case "":
		case "directory":
			writeText(t, filepath.Join(link, "antidote.zsh"), "# mine\n")
		case "current":
			if err := os.Symlink(filepath.Join(m.inst, "http-antidote/2.4.0"), link); err != nil {
				t.Fatal(err)
			}
		default:
			if err := os.Symlink(item.place, link); err != nil {
				t.Fatal(err)
			}
		}
		output := m.ok(m.install(linuxPacman(), "zsh"))
		if got := m.calls("mise "); !slices.Equal(got, m.antidoteCalls()) {
			t.Errorf("%s: mise %v", item.name, got)
		}
		m.expectAntidoteLinked(output)
		if strings.Contains(output, "Backing up "+link+" to ") != item.backedUp ||
			strings.Contains(output, "http:antidote: linked "+link) != (item.name != "current") {
			t.Errorf("%s: %s", item.name, tail(output))
		}
	}
	var saved []string
	for _, path := range m.backups("antidote") {
		if isLink(path) {
			saved = append(saved, readlink(t, path))
		} else {
			saved = append(saved, readText(t, filepath.Join(path, "antidote.zsh")))
		}
	}
	sort.Strings(saved)
	if !slices.Equal(saved, []string{"# mine\n", mine}) || lexists(filepath.Join(m.home, ".local/bin/antidote")) || len(m.calls("mise bin-paths")) != 0 {
		t.Errorf("backups %v", saved)
	}
}

func isLink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

// #262 review: `mise where http:antidote` is trusted only when it shows an absolute path without `..` that resolves
// to exactly <installs>/<tool>/2.4.0 holding antidote.zsh as a regular file; anything else leaves the link as it is.
func TestAntidoteIsLinkedOnlyToMisesPinnedInstall(t *testing.T) {
	m := newStepMachine(t)
	link := filepath.Join(m.home, ".local/share/antidote")
	mine := filepath.Join(m.root, "my-antidote")
	for _, dir := range []string{filepath.Dir(link), mine} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	pinned, outside := filepath.Join(m.inst, "http-antidote/2.4.0"), filepath.Join(m.root, "outside")
	antidote := func(directory string) string {
		writeText(t, filepath.Join(directory, "antidote.zsh"), "# antidote\n")
		return directory
	}
	cases := map[string]func() string{
		"another version":         func() string { return antidote(filepath.Join(m.inst, "http-antidote/2.3.0")) },
		"outside mise's installs": func() string { return antidote(filepath.Join(outside, "2.4.0")) },
		"a path with ..": func() string {
			antidote(filepath.Join(m.inst, "http-antidote/2.3.0"))
			return m.inst + "/http-antidote/2.3.0/../2.4.0"
		},
		"a link escaping the installs": func() string {
			antidote(filepath.Join(outside, "2.4.0"))
			if err := os.MkdirAll(m.inst, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, filepath.Join(m.inst, "escape")); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(m.inst, "escape/2.4.0")
		},
		"the installs themselves": func() string { return antidote(m.inst) },
		"a tool's directory":      func() string { return antidote(filepath.Join(m.inst, "2.4.0")) },
		"deeper than a version":   func() string { return antidote(filepath.Join(pinned, "2.4.0")) },
		"a relative path":         func() string { return "http-antidote/2.4.0" },
		"nothing":                 func() string { return "" },
		"antidote.zsh a link": func() string {
			antidote(outside)
			if err := os.MkdirAll(pinned, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(outside, "antidote.zsh"), filepath.Join(pinned, "antidote.zsh")); err != nil {
				t.Fatal(err)
			}
			return pinned
		},
	}
	for name, prepare := range cases {
		m.clearLog()
		os.Remove(link)
		if err := os.Symlink(mine, link); err != nil {
			t.Fatal(err)
		}
		for _, dir := range []string{m.inst, outside} {
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
		}
		where := prepare()
		output := m.ok(m.run(linuxPacman(), []string{"install", "--yes", "--home", m.home, "--components", "zsh", "--dependencies", "none"},
			"", "FAKE_ANTIDOTE_WHERE="+where))
		if got := m.calls("mise "); !slices.Equal(got, m.antidoteCalls()) {
			t.Errorf("%s: mise %v", name, got)
		}
		if readlink(t, link) != mine || !strings.Contains(output, link+" is left as it is: `mise where http:antidote` shows ") ||
			strings.Contains(output, "http:antidote: linked") || strings.Contains(output, "Backing up "+link) ||
			!strings.Contains(output, "antidote (~/.local/share/antidote) does not point to mise's antidote 2.4.0") {
			t.Errorf("%s: %s", name, tail(output))
		}
	}
	if got := m.backups("antidote"); len(got) != 0 {
		t.Errorf("backups %v", got)
	}
}

// #262 review: the new link is staged beside ~/.local/share/antidote and renamed over it. Adapted: Python's spy on
// Path.symlink_to (the link present when the staged one is made) is the outcome here: the link replaced, its user's
// target backed up as a copy, no staged link left.
func TestReplacingTheAntidoteLinkNeverLeavesItAbsent(t *testing.T) {
	m := newStepMachine(t)
	link := filepath.Join(m.home, ".local/share/antidote")
	mine := filepath.Join(m.root, "my-antidote")
	for _, dir := range []string{filepath.Dir(link), mine} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, place := range []string{filepath.Join(m.inst, "http-antidote/2.3.0"), mine} {
		os.Remove(link)
		if err := os.Symlink(place, link); err != nil {
			t.Fatal(err)
		}
		output := m.ok(m.install(linuxPacman(), "zsh"))
		m.expectAntidoteLinked(output)
	}
	var saved []string
	for _, path := range m.backups("antidote") {
		saved = append(saved, readlink(t, path))
	}
	entries, _ := os.ReadDir(filepath.Dir(link))
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".antidote") {
			t.Errorf("a staged link was left: %s", entry.Name())
		}
	}
	if !slices.Equal(saved, []string{mine}) {
		t.Errorf("backups %v", saved)
	}
}

func TestADryRunLinksNoAntidote(t *testing.T) {
	m := newStepMachine(t)
	output := m.ok(m.install(linuxPacman(), "zsh", "--dry-run"))
	if readText(t, m.log) != "" || !strings.Contains(output, "Would link "+filepath.Join(m.home, ".local/share/antidote")+" to mise's install of http:antidote") ||
		lexists(filepath.Join(m.home, ".local/share/antidote")) {
		t.Errorf("%s", tail(output))
	}
}

func (m *stepMachine) lazydockerLink() string { return filepath.Join(m.home, ".local/bin/lazydocker") }

func (m *stepMachine) expectLazydocker(output string, backedUp bool) {
	m.t.Helper()
	if got := readlink(m.t, m.lazydockerLink()); got != filepath.Join(m.inst, "lazydocker/0.25.2/lazydocker") {
		m.t.Errorf("lazydocker %s", got)
	}
	if strings.Contains(output, "Backing up "+m.lazydockerLink()+" to ") != backedUp {
		m.t.Errorf("backup %v: %s", backedUp, tail(output))
	}
}

func TestAFormerArchiveLinkMovesToTheBackup(t *testing.T) {
	m := newStepMachine(t)
	former := m.executable(filepath.Join(m.home, ".local/share/lazydocker/0.25.2/lazydocker"), "#!/bin/sh\n")
	if err := os.MkdirAll(filepath.Dir(m.lazydockerLink()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(former, m.lazydockerLink()); err != nil {
		t.Fatal(err)
	}
	m.expectLazydocker(m.ok(m.install(linuxPacman(), "lazydocker")), true)
}

func TestAUsersOwnFileMovesToTheBackup(t *testing.T) {
	m := newStepMachine(t)
	writeText(t, m.lazydockerLink(), "#!/bin/sh\necho mine\n")
	m.expectLazydocker(m.ok(m.install(linuxPacman(), "lazydocker")), true)
	var saved []string
	for _, path := range m.backups("lazydocker") {
		saved = append(saved, readText(t, path))
	}
	if !slices.Equal(saved, []string{"#!/bin/sh\necho mine\n"}) {
		t.Errorf("backups %v", saved)
	}
}

func TestADanglingFormerArchiveLinkMovesToTheBackup(t *testing.T) {
	m := newStepMachine(t)
	target := filepath.Join(m.home, ".local/share/lazydocker/0.25.2/lazydocker") // its directory already deleted
	if err := os.MkdirAll(filepath.Dir(m.lazydockerLink()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, m.lazydockerLink()); err != nil {
		t.Fatal(err)
	}
	m.expectLazydocker(m.ok(m.install(linuxPacman(), "lazydocker")), true)
	var saved []string
	for _, path := range m.backups("lazydocker") {
		saved = append(saved, readlink(t, path))
	}
	if !slices.Equal(saved, []string{target}) {
		t.Errorf("backups %v", saved)
	}
}

// MISE_DATA_DIR reached through a symlinked parent too (macOS's /var and /private/var): still mise's.
func TestALinkToAnotherMiseVersionIsReplacedWithoutABackup(t *testing.T) {
	m := newStepMachine(t)
	alias := filepath.Join(m.root, "alias")
	if err := os.MkdirAll(m.inst, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(m.inst), alias); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(m.lazydockerLink()), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		installs string
		live     bool
	}{{m.inst, true}, {m.inst, false}, {filepath.Join(alias, "installs"), false}} {
		older := filepath.Join(item.installs, "lazydocker/0.25.1/lazydocker")
		if item.live {
			writeText(t, older, "#!/bin/sh\n")
		}
		os.Remove(m.lazydockerLink())
		if err := os.Symlink(older, m.lazydockerLink()); err != nil {
			t.Fatal(err)
		}
		m.expectLazydocker(m.ok(m.install(linuxPacman(), "lazydocker")), false)
		if item.live {
			os.RemoveAll(filepath.Dir(older))
		}
	}
	if got := m.backups("lazydocker"); len(got) != 0 {
		t.Errorf("backups %v", got)
	}
}

func TestDanglingLinksIntoMiseInstallsArePrunedAndNoOtherLink(t *testing.T) {
	m := newStepMachine(t)
	bin := filepath.Join(m.home, ".local/bin")
	alias := filepath.Join(m.root, "alias")
	live := m.executable(filepath.Join(m.inst, "other/1.0/other"), "#!/bin/sh\n")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(m.inst), alias); err != nil {
		t.Fatal(err)
	}
	relative, _ := filepath.Rel(bin, filepath.Join(m.inst, "gone/1.0/x"))
	links := []struct {
		name, target string
		kept         bool
	}{
		{"gone", filepath.Join(m.inst, "gone/1.0/gone"), false}, // a mise uninstall left it: pruned
		{"gone-relative", relative, false},
		{"gone-aliased", filepath.Join(alias, "installs/gone/1.0/y"), false},
		{"other", live, true},                                           // live: kept
		{"elsewhere", filepath.Join(m.root, "elsewhere/missing"), true}, // dangling, not mise's: kept
		{"near-miss", m.inst + "-old/gone/1.0/gone", true},              // beside installs, not under: kept
	}
	for _, item := range links {
		if err := os.Symlink(item.target, filepath.Join(bin, item.name)); err != nil {
			t.Fatal(err)
		}
	}
	output := m.ok(m.install(linuxPacman(), "lazydocker"))
	for _, item := range links {
		path := filepath.Join(bin, item.name)
		if isLink(path) != item.kept {
			t.Errorf("%s kept %v", item.name, isLink(path))
		}
		if item.kept && readlink(t, path) != item.target {
			t.Errorf("%s retargeted", item.name)
		}
		if !item.kept && !strings.Contains(output, "Removing "+path) {
			t.Errorf("%s removal not logged", item.name)
		}
	}
	if _, err := os.Stat(filepath.Join(bin, "lazydocker")); err != nil {
		t.Error("lazydocker is missing")
	}
	for _, name := range []string{"gone", "gone-relative", "gone-aliased", "other", "elsewhere"} {
		if got := m.backups(name); len(got) != 0 {
			t.Errorf("backups of %s: %v", name, got)
		}
	}
}

// miseEnv is the environment the fake mise saw (FAKE_LOG.env).
func (m *stepMachine) miseEnv() map[string]string {
	env := map[string]string{}
	for _, line := range strings.Split(readText(m.t, m.log+".env"), "\n") {
		if name, value, ok := strings.Cut(line, "="); ok {
			env[name] = value
		}
	}
	return env
}

func TestAnotherHomeKeepsMiseStateUnderIt(t *testing.T) {
	m := newStepMachine(t)
	other := filepath.Join(m.root, "user")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	m.ok(m.run(linuxPacman(), []string{"install", "--yes", "--home", m.home, "--components", "lazydocker", "--dependencies", "none"}, other))
	seen := m.calls("mise-env ")
	if len(seen) == 0 {
		t.Fatal("mise did not run")
	}
	env := m.miseEnv()
	if strings.Fields(seen[0])[3] != filepath.Join(m.home, ".local/share/mise") || env["MISE_CACHE_DIR"] != filepath.Join(m.home, ".cache/mise") ||
		env["MISE_STATE_DIR"] != filepath.Join(m.home, ".local/state/mise") {
		t.Errorf("mise data %s, env %v", seen[0], env)
	}
}

func TestTheSameHomeThroughASymlinkIsThisUsers(t *testing.T) {
	m := newStepMachine(t)
	alias := filepath.Join(m.root, "home-alias")
	if err := os.Symlink(m.home, alias); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(m.bin, "mise"))
	m.missing = "mise"
	argv := []string{"install", "--yes", "--home", alias, "--components", "lazydocker", "--dependencies", "none"}
	code, output := m.run(linuxPacman(), argv, "")
	lines := strings.Split(strings.TrimSpace(output), "\n")
	if code != app.PendingExit || strings.Contains(lines[len(lines)-1], "--home") {
		t.Fatalf("exit %d: %s", code, tail(output))
	}
	m.executable(filepath.Join(m.bin, "mise"), m.text("FAKE_MISE"))
	m.ok(m.run(linuxPacman(), argv, ""))
	if got := strings.Fields(m.calls("mise-env ")[0])[3]; got != filepath.Join(m.root, "mise/mise_data_dir") {
		t.Errorf("mise data %s", got)
	}
}

func under(path, root string) bool {
	return path == root || strings.HasPrefix(path, root+string(os.PathSeparator))
}

func TestMiseReadsNoConfigurationButInstallerMiseToml(t *testing.T) {
	m := newStepMachine(t)
	inherited := []string{"MISE_CONFIG_FILE=" + filepath.Join(m.root, "user-mise.toml"), "MISE_ENV=work",
		"MISE_OVERRIDE_CONFIG_FILENAMES=custom.toml", "MISE_OVERRIDE_TOOL_VERSIONS_FILENAMES=.custom-versions", "MISE_SETTINGS={}",
		"MISE_SYSTEM_CONFIG_FILE=" + filepath.Join(m.root, "etc-mise.toml"), "MISE_CEILING_PATHS=" + filepath.Join(m.root, "nowhere")}
	writeText(t, filepath.Join(m.root, "mise/mise_config_dir/conf.d/user.toml"), "[tools]\nnode = \"latest\"\n")
	writeText(t, filepath.Join(m.root, "etc-mise.toml"), "[tools]\nnode = \"latest\"\n")
	m.ok(m.run(linuxPacman(), []string{"install", "--yes", "--home", m.home, "--components", "lazydocker", "--dependencies", "none"}, "", inherited...))
	env := m.miseEnv()
	for _, name := range []string{"MISE_CONFIG_FILE", "MISE_ENV", "MISE_OVERRIDE_CONFIG_FILENAMES", "MISE_OVERRIDE_TOOL_VERSIONS_FILENAMES", "MISE_SETTINGS"} {
		if _, ok := env[name]; ok {
			t.Errorf("mise got %s", name)
		}
	}
	if env["MISE_GLOBAL_CONFIG_FILE"] != filepath.Join(m.repo, "installer/mise.toml") {
		t.Errorf("global config %s", env["MISE_GLOBAL_CONFIG_FILE"])
	}
	// An empty configuration directory, no system file, and no config search above the run's scratch directory.
	scratch := env["MISE_CEILING_PATHS"]
	if scratch == filepath.Join(m.root, "nowhere") || !under(env["PWD"], scratch) || !under(env["MISE_CONFIG_DIR"], scratch) ||
		!under(env["MISE_SYSTEM_CONFIG_FILE"], scratch) {
		t.Errorf("scratch %s: %v", scratch, env)
	}
	if readText(t, m.log+".config-dir") != "" || lexists(scratch) {
		t.Error("mise saw a configuration, or the scratch directory outlived the run")
	}
}

// mise's own installer (https://mise.run) puts it in ~/.local/bin, not on PATH before ~/.zshenv is synced.
func TestMiseInLocalBinOffPathSatisfiesTheDistroEntry(t *testing.T) {
	m := newStepMachine(t)
	local := filepath.Join(m.home, ".local/bin/mise")
	if err := os.MkdirAll(filepath.Dir(local), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(m.bin, "mise"), local); err != nil {
		t.Fatal(err)
	}
	m.missing = "mise"
	m.ok(m.install(linuxPacman(), "lazydocker"))
	if got := m.calls("mise "); len(m.calls("pacman")) != 0 || !slices.Equal(got, []string{"mise install --locked aqua:jesseduffield/lazydocker",
		"mise bin-paths aqua:jesseduffield/lazydocker"}) {
		t.Errorf("mise %v", got)
	}
	if !isLink(filepath.Join(m.home, ".local/bin/lazydocker")) || isLink(local) || !lexists(local) {
		t.Error("lazydocker not linked, or mise replaced")
	}
}

// rerun runs the command the PENDING line prints (`cd <repo> && installer/sync ...`) as printed.
func (m *stepMachine) rerun(platform platforms.Platform, output string) (int, string) {
	m.t.Helper()
	lines := strings.Split(strings.TrimSpace(output), "\n")
	line := lines[len(lines)-1]
	_, command, _ := strings.Cut(line, "Then rerun: ")
	directory, sync, _ := strings.Cut(command, " && ")
	argv := strings.Fields(sync)
	if directory != "cd "+m.repo || len(argv) < 1 || argv[0] != "installer/sync" {
		m.t.Fatalf("pending line %q", line)
	}
	return m.run(platform, argv[1:], "")
}

func (m *stepMachine) lastLine(output string) string {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	return lines[len(lines)-1]
}

func (m *stepMachine) pending(code int, output string) string {
	m.t.Helper()
	if code != app.PendingExit {
		m.t.Fatalf("exit %d, not pending: %s", code, tail(output))
	}
	return output
}

func TestAMissingDistroPackageIsNamedWithItsCommandAndTheRunIsPending(t *testing.T) {
	m := newStepMachine(t)
	m.systemUV()
	os.Remove(filepath.Join(m.bin, "mise"))
	m.missing = "mise"
	output := m.pending(m.install(linuxPacman(), "lazydocker,posting"))
	if got := m.calls("pacman"); !slices.Equal(got, []string{"pacman -T mise"}) || len(m.calls("sudo")) != 0 {
		t.Errorf("pacman %v, or the installer ran sudo", got)
	}
	// lazydocker and posting are no defaults: the rerun names them (and the run's own --dependencies). posting waits
	// too: its uv comes from mise on Linux (F12).
	if got := m.lastLine(output); got != "[bootstrap] PENDING (distro packages the installer never installs, it runs no sudo): "+
		"sudo pacman -S --needed mise; everything else is synced. Then rerun: cd "+m.repo+" && installer/sync install "+
		"--yes --components lazydocker,posting --dependencies none" {
		t.Errorf("pending line %q", got)
	}
	if !strings.Contains(output, "Not installing aqua:jesseduffield/lazydocker, aqua:astral-sh/uv now: mise is missing") {
		t.Errorf("%s", tail(output))
	}
	// The rest ran: posting's configuration (and its uv tool, through the uv already on PATH).
	marker := filepath.Join(m.home, ".local/state/loomatic/lazydocker.installed")
	if len(m.uvInstalls()) != 1 || !lexists(filepath.Join(m.home, ".config/posting/config.yaml")) {
		t.Error("posting's configuration or uv tool is missing")
	}
	// Their package step is pending: neither marked nor recorded as installed.
	if lexists(marker) || slices.Contains(m.recorded(), "lazydocker") || slices.Contains(m.recorded(), "posting") ||
		lexists(m.lazydockerLink()) {
		t.Error("a pending component is marked, recorded or linked")
	}
	// Once mise is there, the printed command installs, links, marks and records it.
	m.executable(filepath.Join(m.bin, "mise"), m.text("FAKE_MISE"))
	m.missing = ""
	m.ok(m.rerun(linuxPacman(), output))
	if !slices.Contains(m.calls("mise "), "mise install --locked aqua:jesseduffield/lazydocker aqua:astral-sh/uv") ||
		readlink(t, m.lazydockerLink()) != filepath.Join(m.inst, "lazydocker/0.25.2/lazydocker") || !lexists(marker) ||
		!superset(m.recorded(), "lazydocker", "posting") {
		t.Errorf("the rerun did not complete it: %v", m.calls("mise "))
	}
}

// A fresh Linux host: neither mise nor uv. uv comes from mise there (F12), so the uv tools wait on mise too.
func TestAFreshLinuxHomeWithoutMiseAndUvIsPendingNotFailed(t *testing.T) {
	m := newStepMachine(t)
	os.Remove(filepath.Join(m.bin, "mise"))
	m.missing = "mise"
	output := m.pending(m.install(linuxPacman(), "agent-shell,posting"))
	if strings.Contains(output, "bootstrap error") || len(joined(m.calls("sudo"), m.calls("uv"), m.calls("mise"))) != 0 {
		t.Errorf("%s", tail(output))
	}
	if got := m.lastLine(output); got != "[bootstrap] PENDING (distro packages the installer never installs, it runs no sudo): "+
		"sudo pacman -S --needed mise; everything else is synced. Then rerun: cd "+m.repo+" && installer/sync install "+
		"--yes --components agent-shell,posting --dependencies none" {
		t.Errorf("pending line %q", got)
	}
	if !strings.Contains(output, "Not installing yamllint, posting now: uv is missing (pending above with mise)") ||
		!lexists(filepath.Join(m.home, ".config/posting/config.yaml")) {
		t.Errorf("%s", tail(output))
	}
	for _, name := range []string{"agent-shell", "posting"} {
		if slices.Contains(m.recorded(), name) || lexists(filepath.Join(m.home, ".local/state/loomatic", name+".installed")) {
			t.Errorf("%s is marked or recorded", name)
		}
	}
}

func TestAPendingComponentTheHomeAlreadyHasStaysMarkedAndRecorded(t *testing.T) {
	m := newStepMachine(t)
	marker := filepath.Join(m.home, ".local/state/loomatic/lazydocker.installed")
	writeText(t, marker, "lazydocker installed by loomatic bootstrap\n")
	os.Remove(filepath.Join(m.bin, "mise"))
	m.missing = "mise"
	output := m.pending(m.install(linuxPacman(), "lazydocker"))
	// An explicit install without --components would still not run its package step: the rerun names it.
	if !lexists(marker) || !slices.Contains(m.recorded(), "lazydocker") ||
		!strings.HasSuffix(strings.TrimSpace(output), "install --yes --components lazydocker --dependencies none") {
		t.Errorf("%s", tail(output))
	}
}

func TestWithoutPacmanThePackagesAreNamedForTheUsersPackageManager(t *testing.T) {
	m := newStepMachine(t)
	os.Remove(filepath.Join(m.bin, "mise"))
	os.Remove(filepath.Join(m.bin, "pacman"))
	output := m.pending(m.install(linuxPacman(), "lazydocker"))
	if !strings.Contains(m.lastLine(output), "PENDING (distro packages the installer never installs, it runs no sudo): install mise "+
		"with your distribution's package manager") || len(m.calls("sudo")) != 0 {
		t.Errorf("%s", tail(output))
	}
}

func TestAFailingPacmanQueryStopsTheRun(t *testing.T) {
	m := newStepMachine(t)
	os.Remove(filepath.Join(m.bin, "mise"))
	m.executable(filepath.Join(m.bin, "pacman"), m.text("FAKE")+"echo 'error: database is locked' >&2\nexit 1\n")
	code, output := m.install(linuxPacman(), "lazydocker")
	if code != 1 || !strings.Contains(output, "pacman -T mise failed (1): error: database is locked") ||
		lexists(filepath.Join(m.home, ".local/state/loomatic/lazydocker.installed")) {
		t.Errorf("exit %d: %s", code, tail(output))
	}
}

func TestMacosBundlesOnlyTheSelectedBrewfileEntries(t *testing.T) {
	m := newStepMachine(t)
	m.ok(m.install(macOS(), "lazydocker"))
	bundle := m.calls("brew bundle")
	if len(bundle) != 1 || !regexp.MustCompile(`^brew bundle install --no-upgrade --file=\S+/Brewfile$`).MatchString(bundle[0]) {
		t.Fatalf("bundle %v", bundle)
	}
	if got := m.bundled(); !slices.Equal(got[:1], []string{`brew "mise"`}) || len(m.calls("pacman")) != 0 ||
		!slices.Contains(m.calls("mise "), "mise install --locked aqua:jesseduffield/lazydocker") {
		t.Errorf("bundle %v", got)
	}
}

// packageApp is an App on platform with the machine's environment, writing into output.
func (m *stepMachine) packageApp(repo string, data *py.Object, platform platforms.Platform, output io.Writer) *app.App {
	m.t.Helper()
	a, err := app.New(repo, m.home, data, false, app.Deps{Environ: m.env(""), Stdout: output, Stderr: output, Platform: &platform})
	if err != nil {
		m.t.Fatal(err)
	}
	return a
}

func copyFile(t *testing.T, source, target string) {
	t.Helper()
	writeText(t, target, readText(t, source))
}

// A fixture with entries in both Brewfiles, each claimed by its own component: one selected, one bundled.
func TestMacosBundlesOnlyTheSelectedEntriesOfBothBrewfiles(t *testing.T) {
	m := newStepMachine(t)
	repo := filepath.Join(m.root, "repo")
	for _, name := range []string{"linux-packages.txt", "mise.toml", "mise.lock", "uv-tools.toml"} {
		copyFile(t, filepath.Join(m.repo, "installer", name), filepath.Join(repo, "installer", name))
	}
	if out, err := exec.Command("cp", "-R", filepath.Join(m.repo, "installer/.mise"), filepath.Join(repo, "installer/.mise")).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	// The real lists plus one fixture entry each (the other entries stay claimed by their components).
	writeText(t, filepath.Join(repo, "installer/Brewfile"), readText(t, filepath.Join(m.repo, "installer/Brewfile"))+"brew \"fixture-core\"\n")
	writeText(t, filepath.Join(repo, "installer/Brewfile.optional"), readText(t, filepath.Join(m.repo, "installer/Brewfile.optional"))+
		"cask \"fixture-optional\"\n")
	data := loadPackageManifest(t, m.repo)
	components := py.Dict(data.Value("components"))
	for _, name := range []string{"fixture-core", "fixture-optional"} {
		config := py.Dict(components.Value("lazydocker")).Copy()
		config.Set("packages", py.NewObject("brew", []any{name}))
		components.Set(name, config)
	}
	if problems := pkglists.Problems(pkglists.Load(repo), data); len(problems) != 0 {
		t.Fatalf("problems %v", problems)
	}
	for selected, line := range map[string]string{"fixture-optional": `cask "fixture-optional"`, "fixture-core": `brew "fixture-core"`} {
		m.clearLog()
		if err := m.packageApp(repo, data, macOS(), &bytes.Buffer{}).InstallPackageLists([]string{selected, "ssh"}); err != nil {
			t.Fatal(err)
		}
		log := strings.Split(strings.TrimSpace(readText(t, m.log)), "\n")
		if !regexp.MustCompile(`^brew bundle install --no-upgrade --file=\S+/Brewfile$`).MatchString(log[0]) || !slices.Equal(log[1:], []string{line}) {
			t.Errorf("%s: %v", selected, log) // the bundle's whole Brewfile, then no other call
		}
	}
}

func TestTheLanguageServersComeFromTheListsForNvimAndLspExtraOnly(t *testing.T) {
	m := newStepMachine(t)
	data := loadPackageManifest(t, m.repo)
	// The editor toolchain comes with nvim too (TestTheEditorToolchainAndRuffComeFromTheListsWithNvim).
	keys := joined([]string{"node", "go"}, m.list("LSP_EXTRA_MISE"), m.list("EDITOR_MISE"), m.list("NVIM_MISE"), []string{"aqua:astral-sh/uv"})
	for _, item := range []struct {
		platform platforms.Platform
		distro   []string
	}{{linuxPacman(), []string{"pacman -T base-devel make unzip tar curl"}}, {macOS(), nil}} {
		m.clearLog()
		if err := m.packageApp(m.repo, data, item.platform, &bytes.Buffer{}).InstallPackageLists([]string{"ssh", "lsp-extra", "nvim"}); err != nil {
			t.Fatal(err)
		}
		if got := m.calls("pacman"); !slices.Equal(got, item.distro) {
			t.Errorf("%s: pacman %v", item.platform.Key, got)
		}
		if bundle := m.calls("brew bundle"); len(bundle) != map[string]int{"darwin": 1, "linux": 0}[item.platform.Key] {
			t.Errorf("%s: bundles %v", item.platform.Key, bundle)
		} else if len(bundle) == 1 {
			if got := m.bundled(); !slices.Equal(got[:5], []string{`brew "mise"`, `brew "make"`, `brew "unzip"`, `brew "gnu-tar"`, `brew "curl"`}) {
				t.Errorf("bundle %v", got)
			}
		}
		// One locked install of both components' keys (node first, then go; then lsp-extra's: components in name
		// order), the editor's tools and uv (ruff's) on both platforms (#249).
		if got := m.calls("mise install"); !slices.Equal(got, []string{"mise install --locked " + strings.Join(keys, " ")}) || len(m.calls("sudo")) != 0 {
			t.Errorf("%s: mise %v", item.platform.Key, got)
		}
		for _, name := range []string{"gopls", "terraform-ls", "postgres-language-server", "language-server", "taplo", "StyLua", "basedpyright",
			"compose-language-service"} {
			if !isLink(filepath.Join(m.home, ".local/bin", name)) {
				t.Errorf("%s: %s is not linked", item.platform.Key, name)
			}
		}
	}
	// lsp-rust is a manual step: nothing installs rust-analyzer.
	if lexists(filepath.Join(m.home, ".local/bin/rust-analyzer")) || strings.Contains(readText(t, m.log), "rust") {
		t.Error("rust-analyzer was installed")
	}
}

func TestTheEditorToolchainAndRuffComeFromTheListsWithNvim(t *testing.T) {
	m := newStepMachine(t)
	data := loadPackageManifest(t, m.repo)
	ruff := []string{"uv tool install --no-progress --python 3.13 --exclude-newer 2026-12-18T00:00:00Z ruff==0.17.8"}
	packageStep := func(platform platforms.Platform) (*app.App, string) {
		m.clearLog()
		var output bytes.Buffer
		a := m.packageApp(m.repo, data, platform, &output)
		if err := a.InstallPackageLists([]string{"ssh", "nvim"}); err != nil {
			t.Fatal(err)
		}
		if err := a.ReportPendingPackages(); err != nil {
			t.Fatal(err)
		}
		return a, output.String()
	}
	// Linux (rows 22-28): the distro check names make, unzip, tar, curl and base-devel; a missing one is pending with
	// its exact sudo command, never sudo. The editor's tools come from mise (#249); ruff (row 71) from uv-tools.toml.
	editor := "mise install --locked node " + strings.Join(m.list("EDITOR_MISE"), " ")
	m.missing = "curl"
	a, output := packageStep(linuxPacman())
	if got := m.calls("pacman"); !slices.Equal(got, []string{"pacman -T base-devel make unzip tar curl"}) || len(joined(m.calls("sudo"), m.calls("brew"))) != 0 {
		t.Errorf("pacman %v", got)
	}
	if !slices.Equal(a.PendingPackages, []string{"curl"}) || !slices.Equal(a.PendingComponents, []string{"nvim"}) ||
		!strings.Contains(output, "PENDING (distro packages the installer never installs, it runs no sudo): sudo pacman -S --needed curl;") {
		t.Errorf("pending %v %v: %s", a.PendingPackages, a.PendingComponents, tail(output))
	}
	if len(m.calls(editor)) == 0 {
		t.Errorf("mise %v", m.calls("mise install"))
	}
	for _, name := range []string{"nvim", "tree-sitter", "lazygit", "marksman", "rg", "fd"} {
		if !isLink(filepath.Join(m.home, ".local/bin", name)) {
			t.Errorf("%s is not linked", name)
		}
	}
	// lua-language-server finds main.lua beside the path it was started by: a script that execs the installed path,
	// never a symlink (lua_ls exits at once through one).
	luals := filepath.Join(m.home, ".local/bin/lua-language-server")
	if isLink(luals) {
		t.Fatal("lua-language-server is a symlink")
	}
	wrapper := strings.Split(readText(t, luals), "\n")
	target := ""
	if len(wrapper) > 2 {
		target = strings.Trim(strings.TrimSuffix(strings.TrimPrefix(wrapper[2], "exec "), ` "$@"`), "'")
	}
	if info, err := os.Stat(target); err != nil || info.Mode()&0o111 == 0 || filepath.Base(target) != "lua-language-server" ||
		!strings.HasPrefix(target, m.inst+"/") ||
		readText(t, luals) != app.ExecWrapper("aqua:LuaLS/lua-language-server", target) {
		t.Errorf("lua-language-server is no exec wrapper of mise's executable: %q", readText(t, luals))
	}
	if got := m.uvInstalls(); !slices.Equal(got, ruff) || lexists(filepath.Join(m.home, ".local/share/neovim")) ||
		lexists(filepath.Join(m.home, ".local/share/tree-sitter")) {
		t.Errorf("uv %v, or a leftover", got)
	}
	// macOS: one bundle from Brewfile.optional (make, unzip, tar, curl, mise) and the same mise keys.
	m.missing = ""
	a, _ = packageStep(macOS())
	lines := m.bundled()
	brew, _ := py.StringList(py.Get(py.Get(m.lit.Value("PACKAGES"), "nvim"), "brew"))
	var want []string
	for _, name := range brew {
		want = append(want, `brew "`+name+`"`)
	}
	if !slices.Equal(slices.Sorted(slices.Values(lines)), slices.Sorted(slices.Values(want))) || slices.Contains(lines, `brew "tree-sitter"`) {
		t.Errorf("bundle %v", lines)
	}
	if len(m.calls(editor)) == 0 || len(joined(m.calls("pacman"), m.calls("sudo"))) != 0 || len(a.PendingComponents) != 0 ||
		!slices.Equal(m.uvInstalls(), ruff) {
		t.Errorf("macOS: mise %v uv %v pending %v", m.calls("mise install"), m.uvInstalls(), a.PendingComponents)
	}
}

func TestTheToolkitInstallsFromTheDistroCheckAndMise(t *testing.T) {
	m := newStepMachine(t)
	m.missing = "procps-ng"
	output := m.pending(m.install(linuxPacman(), "toolkit"))
	// mise on PATH satisfies its entry: pacman checks the rest (no btop, #249), and the installer never runs sudo.
	if got := m.calls("pacman"); !slices.Equal(got, []string{"pacman -T procps-ng tree pv"}) || len(joined(m.calls("sudo"), m.calls("brew"))) != 0 ||
		!strings.Contains(m.lastLine(output), "sudo pacman -S --needed procps-ng;") {
		t.Errorf("pacman %v: %s", got, tail(output))
	}
	// Its mise keys do not wait on the distro packages.
	if !slices.Contains(m.calls("mise "), "mise install --locked aqua:gitleaks/gitleaks aqua:sharkdp/bat aqua:direnv/direnv "+
		"aqua:jesseduffield/lazygit aqua:astral-sh/uv") || lexists(filepath.Join(m.home, ".local/state/loomatic/toolkit.installed")) {
		t.Errorf("mise %v", m.calls("mise "))
	}
}

func TestMacosBundlesTheToolkitFromBothBrewfiles(t *testing.T) {
	m := newStepMachine(t)
	m.ok(m.install(macOS(), "toolkit"))
	// bat, direnv and lazygit moved to mise and btop left with no package (#249); glances is a uv tool.
	if got := m.bundled(); !slices.Equal(got[:4], []string{`brew "mise"`, `brew "watch"`, `brew "tree"`, `brew "pv"`}) {
		t.Errorf("bundle %v", got)
	}
	if !slices.Contains(m.calls("mise "), "mise install --locked aqua:gitleaks/gitleaks aqua:sharkdp/bat aqua:direnv/direnv "+
		"aqua:jesseduffield/lazygit aqua:astral-sh/uv") || !slices.Equal(m.uvInstalls(), []string{"uv tool install --no-progress --python 3.13 " +
		"--exclude-newer 2026-12-25T00:00:00Z glances==5.0.1"}) || !lexists(filepath.Join(m.home, ".local/state/loomatic/toolkit.installed")) {
		t.Errorf("mise %v uv %v", m.calls("mise "), m.uvInstalls())
	}
}

// Rows 20 and 21: the git and zsh components check their distro packages (never sudo); a missing zsh ends the run
// pending with its sudo command, the zsh component unrecorded until the rerun. antidote installs and links all the same.
func TestGitAndZshComeFromTheDistroCheckOnLinuxAndWaitPending(t *testing.T) {
	m := newStepMachine(t)
	m.missing = "zsh"
	output := m.pending(m.install(linuxPacman(), "git,zsh"))
	// With the pinned Go that git's forge-task builds with (#307).
	if got := m.calls("pacman"); !slices.Equal(got, []string{"pacman -T git zsh"}) || len(joined(m.calls("sudo"), m.calls("brew"))) != 0 ||
		!slices.Equal(m.calls("mise "), []string{"mise install --locked go http:antidote", "mise where http:antidote"}) {
		t.Errorf("pacman %v mise %v", got, m.calls("mise "))
	}
	m.expectAntidoteLinked(output)
	if !strings.Contains(output, "PENDING (distro packages the installer never installs, it runs no sudo): sudo pacman -S --needed zsh;") {
		t.Errorf("%s", tail(output))
	}
	// Both are defaults: the rerun (an install without --components) selects them again.
	var pending []string
	for _, line := range strings.Split(output, "\n") {
		if strings.Contains(line, "PENDING") {
			pending = append(pending, line)
		}
	}
	if len(pending) != 1 || !strings.HasSuffix(pending[0], "Then rerun: cd "+m.repo+" && installer/sync install --yes") {
		t.Errorf("pending %v", pending)
	}
	if !slices.Contains(m.recorded(), "git") || slices.Contains(m.recorded(), "zsh") || m.record().Has("dependencies") {
		t.Errorf("record %v", m.record())
	}
	m.missing = ""
	m.ok(m.install(linuxPacman(), "git,zsh"))
	if !superset(m.recorded(), "git", "zsh") {
		t.Errorf("record %v", m.recorded())
	}
}

// Rows 20, 21 and 41: git and zsh from the Brewfile, Rex.app from its cask; a Homebrew with rex-app@snapshot gets no
// rex-app line. mise (the zsh component's, for antidote: #262) from the Brewfile too.
func TestMacosBundlesGitZshAndTheRexAppCaskUnlessTheSnapshotCaskIsThere(t *testing.T) {
	m := newStepMachine(t)
	for _, run := range []string{"stable", "snapshot"} {
		m.clearLog()
		if run == "snapshot" {
			if err := os.MkdirAll(filepath.Join(m.root, "Caskroom/rex-app@snapshot"), 0o755); err != nil { // under the fake brew's prefix
				t.Fatal(err)
			}
		}
		output := m.ok(m.install(macOS(), "git,rex,zsh"))
		// mise comes with git and rex now too (the go key of forge-task and rex-app-settings, Go commands since #307
		// and #308), right after git's own line.
		lines := []string{`brew "git"`, `brew "mise"`, `brew "zsh"`}
		if run == "stable" {
			lines = []string{`brew "git"`, `brew "mise"`, `cask "rex-app"`, `brew "zsh"`}
		}
		if got := m.bundled(); !slices.Equal(got[:len(lines)], lines) {
			t.Errorf("%s: bundle %v", run, got)
		}
		count := strings.Count(readText(t, m.log), "\ncask \"rex-app\"\n")
		if (count == 1) != (run == "stable") || len(joined(m.calls("pacman"), m.calls("sudo"))) != 0 ||
			!slices.Equal(m.calls("mise "), []string{"mise install --locked go http:antidote", "mise where http:antidote"}) {
			t.Errorf("%s: rex-app lines %d, mise %v", run, count, m.calls("mise "))
		}
		m.expectAntidoteLinked(output)
		if strings.Contains(output, "Homebrew has rex-app@snapshot") != (run == "snapshot") || !superset(m.recorded(), "git", "rex", "zsh") {
			t.Errorf("%s: %s", run, tail(output))
		}
	}
}

// The rex component alone on a Mac whose Homebrew has rex-app@snapshot: the snapshot cask drops rex-app, and the brew
// bundle installs only mise (the go key's, for rex-app-settings, a Go command since #308).
func TestMacosRexAloneWithTheSnapshotCaskDropsRexAppFromTheBrewBundle(t *testing.T) {
	m := newStepMachine(t)
	if err := os.MkdirAll(filepath.Join(m.root, "Caskroom/rex-app@snapshot"), 0o755); err != nil {
		t.Fatal(err)
	}
	output := m.ok(m.install(macOS(), "rex"))
	if len(m.calls("brew bundle")) != 1 {
		t.Fatalf("brew %v: %s", m.calls("brew"), tail(output))
	}
	if got := m.bundled(); len(got) == 0 || got[0] != `brew "mise"` || strings.Contains(readText(t, m.log), `cask "rex-app"`) {
		t.Errorf("bundle %v", got)
	}
	if !strings.Contains(output, "Homebrew has rex-app@snapshot") || !slices.Contains(m.recorded(), "rex") {
		t.Errorf("%s", tail(output))
	}
}

// Rex.app's cask is a Brewfile line now (row 41): a Mac without Homebrew stops the explicit install, naming
// https://brew.sh, before any configuration is written.
func TestMacosWithoutHomebrewStopsBeforeTheRexAppCaskNamingBrewSh(t *testing.T) {
	m := newStepMachine(t)
	os.Remove(filepath.Join(m.bin, "brew"))
	code, output := m.install(macOS(), "rex")
	if code != 1 || !strings.Contains(output, "bootstrap error: Homebrew is missing and the selection needs rex-app, mise from the installer's "+
		"Brewfile: install Homebrew (https://brew.sh") || lexists(filepath.Join(m.home, ".config/rex/init.lua")) {
		t.Errorf("exit %d: %s", code, tail(output))
	}
}

func TestARetiredDependencyNameOnTheCommandLineSelectsItsComponent(t *testing.T) {
	m := newStepMachine(t)
	m.errs = &bytes.Buffer{}
	m.ok(m.run(linuxPacman(), []string{"install", "--yes", "--home", m.home, "--components", "git", "--dependencies", "dive,ty"}, ""))
	// go: git's forge-task (#307).
	if !slices.Contains(m.calls("mise "), "mise install --locked go aqua:wagoodman/dive aqua:astral-sh/uv") ||
		!slices.Equal(m.uvInstalls(), []string{"uv tool install --no-progress --python 3.13 --exclude-newer 2026-12-18T00:00:00Z ty==1.5.0"}) {
		t.Errorf("mise %v uv %v", m.calls("mise "), m.uvInstalls())
	}
	for _, name := range []string{"dive", "ty"} {
		if !strings.Contains(m.errs.String(), "[bootstrap] Deprecated: --dependencies: '"+name+"' is no longer a dependency: the package "+
			"lists install it with the component "+name) || !slices.Contains(m.recorded(), name) {
			t.Errorf("%s: %s", name, m.errs.String())
		}
	}
	// A name no dependency, alias or retired entry has still fails closed.
	code, output := m.run(linuxPacman(), []string{"install", "--yes", "--home", m.home, "--dependencies", "no-such-tool"}, "")
	if code != 1 || strings.TrimSpace(output) != "bootstrap error: Unknown selection item: no-such-tool" {
		t.Errorf("exit %d: %q", code, output)
	}
}

// base and full named only git and zsh at the end; both moved (rows 20 and 21), so neither is an alias any more.
func TestAFormerAliasOnTheCommandLineSelectsItsCarriersAndSaysToDropIt(t *testing.T) {
	m := newStepMachine(t)
	m.errs = &bytes.Buffer{}
	carriers := "agent-shell, git, herdr, nvim, toolkit, zsh"
	output := m.ok(m.run(linuxPacman(), []string{"install", "--yes", "--dry-run", "--home", m.home, "--components", "git", "--dependencies", "base"}, ""))
	if got := strings.Split(strings.TrimRight(m.errs.String(), "\n"), "\n"); !slices.Equal(got, []string{"[bootstrap] Deprecated: --dependencies: " +
		"'base' is no longer a dependency: the package lists install it with the components " + carriers + " (docs/package-sources.md, " +
		"\"Package sources\"), selected instead; name " + carriers + " in --components and drop 'base'"}) {
		t.Errorf("stderr %q", got)
	}
	if !strings.Contains(output, "Retired dependency names: also installing agent-shell, herdr, nvim, toolkit, zsh") {
		t.Errorf("%s", tail(output))
	}
}

// doctor selects no component for a retired dependency name: the deprecation line says so and names the install
// command, never "selected instead" or "also installing".
func TestModesThatAddNoComponentNameTheInstallCommandForRetiredNames(t *testing.T) {
	m := newStepMachine(t)
	phrase := "doctor checks no component for a --dependencies name"
	for _, item := range []struct {
		name     string
		carriers []string
	}{{"kubectl", []string{"kubernetes-azure"}}, {"base", []string{"agent-shell", "git", "herdr", "nvim", "toolkit", "zsh"}}} {
		m.clearLog()
		m.errs = &bytes.Buffer{}
		code, output := m.run(linuxPacman(), []string{"doctor", "--home", m.home, "--components", "git", "--dependencies", item.name}, "")
		if code != 0 {
			t.Fatalf("exit %d: %s%s", code, m.errs.String(), tail(output))
		}
		noun := "components"
		if len(item.carriers) == 1 {
			noun = "component"
		}
		want := "[bootstrap] Deprecated: --dependencies: '" + item.name + "' is no longer a dependency: the package lists install it with the " +
			noun + " " + strings.Join(item.carriers, ", ") + " (docs/package-sources.md, \"Package sources\"); " + phrase +
			", so nothing is selected for it; install it with installer/sync install --yes --components " + strings.Join(item.carriers, ",")
		if got := strings.Split(strings.TrimRight(m.errs.String(), "\n"), "\n"); !slices.Equal(got, []string{want}) || strings.Contains(output, "also installing") {
			t.Errorf("%s: %q", item.name, got)
		}
		for _, carrier := range item.carriers {
			if strings.Contains(output+" "+strings.Join(m.calls(""), " "), carrier) || lexists(filepath.Join(m.home, ".local/state/loomatic", carrier+".installed")) {
				t.Errorf("%s: %s was named or installed", item.name, carrier)
			}
		}
	}
}

func TestTheConfigurationOnlySyncRunsNoPackageStep(t *testing.T) {
	m := newStepMachine(t)
	output := m.ok(m.install(linuxPacman(), "lazydocker,posting,harlequin,kubernetes-azure,nvim,lsp-extra,herdr,rex,herdr-app", "--skip-dependency-install"))
	if readText(t, m.log) != "" {
		t.Errorf("calls %s", readText(t, m.log))
	}
	var skipped []string
	for _, line := range strings.Split(output, "\n") {
		if strings.Contains(line, "package lists skipped") {
			skipped = append(skipped, line)
		}
	}
	keys := strings.Join(joined([]string{"node"}, m.list("LSP_EXTRA_MISE"), m.list("EDITOR_MISE"), m.list("NVIM_MISE")), ", ")
	want := "[bootstrap] Configuration only: package lists skipped (brew bundle, the distro-package check, mise install --locked, uv tool " +
		"install: mise, base-devel, make, unzip, tar, curl, aqua:astral-sh/uv, github:herdrdev/herdr, go, aqua:kubernetes/kubernetes/kubectl, " +
		"aqua:helm/helm, aqua:Azure/kubelogin, aqua:nklmilojevic/sofka, http:kdash, aqua:stern/stern, aqua:argoproj/argo-cd, " +
		"aqua:jesseduffield/lazydocker, " +
		keys + ", http:rex, harlequin, azure-cli, ruff, posting); an explicit install runs them: installer/sync install --yes"
	if !slices.Equal(skipped, []string{want}) {
		t.Errorf("skipped %q", skipped)
	}
	// A dependencies-kind component the home does not have yet is neither marked nor recorded.
	for _, name := range []string{"kubernetes-azure", "herdr-app"} {
		if lexists(filepath.Join(m.home, ".local/state/loomatic", name+".installed")) || slices.Contains(m.recorded(), name) {
			t.Errorf("%s is marked or recorded", name)
		}
	}
	for _, name := range []string{"herdr", "rex"} {
		if lexists(filepath.Join(m.home, ".local/bin", name)) {
			t.Errorf("%s was installed", name)
		}
	}
	if !lexists(filepath.Join(m.home, ".config/nvim/init.lua")) { // nvim's configuration still syncs
		t.Error("nvim's configuration did not sync")
	}
}

// docs/bootstrap.md, "Implied components": the harness syncs; agent-shell, which the home does not have, installs
// nothing and is neither marked nor recorded, and the log says so.
func TestTheConfigurationOnlySyncAddsNoImpliedComponentTheHomeLacks(t *testing.T) {
	m := newStepMachine(t)
	marker := filepath.Join(m.home, ".local/state/loomatic/agent-shell.installed")
	output := m.ok(m.install(linuxPacman(), "claude", "--skip-dependency-install"))
	if readText(t, m.log) != "" || strings.Contains(output, "also installing") || !strings.Contains(output, "[bootstrap] Configuration only: "+
		"implied components not installed: agent-shell; an explicit install adds them: installer/sync install --yes") ||
		lexists(marker) || slices.Contains(m.recorded(), "agent-shell") || !slices.Contains(m.recorded(), "claude") {
		t.Errorf("%s", tail(output))
	}
	// A home that has it keeps it, still with no package step.
	writeText(t, marker, "agent-shell installed by loomatic bootstrap\n")
	output = m.ok(m.install(linuxPacman(), "claude", "--skip-dependency-install"))
	if readText(t, m.log) != "" || !strings.Contains(output, "[bootstrap] Implied components: also keeping agent-shell (the home has them)") ||
		strings.Contains(output, "implied components not installed") || !lexists(marker) || !slices.Contains(m.recorded(), "agent-shell") {
		t.Errorf("%s", tail(output))
	}
}

func TestASelectionWithoutPackageListsRunsNoPackageStep(t *testing.T) {
	m := newStepMachine(t)
	m.ok(m.install(linuxPacman(), "ssh"))
	if got := joined(m.calls("mise"), m.calls("pacman"), m.calls("brew"), m.uvInstalls()); len(got) != 0 {
		t.Errorf("ran %v", got)
	}
}

// nodeShim is the managed shim the install writes for npm: key: mise's node, by resolved path, running the package's bin.
func (m *stepMachine) nodeShim(kind, key, exports string) string {
	bin, _ := py.StringList(py.Dict(m.lit.Value("NPM_BINS")).Value(key))
	node := filepath.Join(m.inst, "node", m.pin("node"), "bin/node")
	cli := filepath.Join(m.inst, strings.ReplaceAll(strings.TrimLeft(key[4:], "@"), "/", "-"), m.pin(key), "node_modules", key[4:], bin[1])
	return paths.ShimHeader(kind) + exports + "exec " + node + " " + cli + " \"$@\"\n"
}

func inodeOf(t *testing.T, path string) uint64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Sys().(*syscall.Stat_t).Ino
}

// Rows 18, 19 and 37: Node from mise, installed first; Pi and the Playwright CLI from npm: keys, their ~/.local/bin
// commands managed shims onto that node; node, npm and npx linked into ~/.local/bin; Pi's extensions run with that
// node's npm first on PATH.
func TestPiAndThePlaywrightCliRunOnMisesNodeByResolvedPath(t *testing.T) {
	m := newStepMachine(t)
	piKey, playwright := m.text("PI_KEY"), m.text("PLAYWRIGHT_KEY")
	nodeDir := filepath.Join(m.inst, "node", m.pin("node"), "bin")
	piShim := m.nodeShim("Pi", piKey, "export PI_SKIP_VERSION_CHECK=1\n")
	browserShim := m.nodeShim("browser", playwright, "")
	bin := filepath.Join(m.home, ".local/bin")
	// A hand-placed pi and the former npm --prefix ~/.local link of the Playwright CLI: both move to the backup.
	writeText(t, filepath.Join(bin, "pi"), "#!/bin/sh\necho 1.9.1\n")
	writeText(t, filepath.Join(m.home, ".local/lib/node_modules/@playwright/cli/playwright-cli.js"), "// former\n")
	if err := os.Symlink("../lib/node_modules/@playwright/cli/playwright-cli.js", filepath.Join(bin, "playwright-cli")); err != nil {
		t.Fatal(err)
	}
	keys := joined([]string{"node", "go"}, m.list("TOOLBELT_MISE"), []string{playwright, piKey, m.text("WORKTRUNK")})
	var inodes map[string]uint64
	for _, run := range []string{"first", "former managed shim", "repeat"} {
		m.clearLog()
		if run == "former managed shim" { // an earlier install's shim onto nvm's Node: rewritten in place
			writeText(t, filepath.Join(bin, "pi"), paths.ShimHeader("Pi")+"export PI_SKIP_VERSION_CHECK=1\nexec "+m.home+
				"/.nvm/versions/node/v24.24.0/bin/node /old/cli.js \"$@\"\n")
		}
		output := m.ok(m.install(linuxPacman(), "pi,browser-debug"))
		if got := m.calls("mise install"); !slices.Equal(got, []string{"mise install --locked " + strings.Join(keys, " ")}) {
			t.Errorf("%s: mise %v", run, got)
		}
		if got := m.calls("mise where"); !slices.Equal(got, []string{"mise where " + playwright, "mise where " + piKey}) {
			t.Errorf("%s: where %v", run, got)
		}
		if readText(t, filepath.Join(bin, "pi")) != piShim || readText(t, filepath.Join(bin, "playwright-cli")) != browserShim ||
			isLink(filepath.Join(bin, "pi")) || isLink(filepath.Join(bin, "playwright-cli")) {
			t.Errorf("%s: shims differ", run)
		}
		for _, name := range []string{"node", "npm", "npx"} {
			if got := readlink(t, filepath.Join(bin, name)); got != filepath.Join(nodeDir, name) {
				t.Errorf("%s: %s -> %s", run, name, got)
			}
		}
		found := false
		for _, line := range strings.Split(output, "\n") {
			found = found || (strings.Contains(line, "$ env PATH="+nodeDir+":") && strings.Contains(line, bin+"/pi install npm:"))
		}
		if !found {
			t.Errorf("%s: Pi's extensions did not run on mise's npm: %s", run, tail(output))
		}
		if run == "first" {
			var saved, links []string
			for _, path := range m.backups("pi") {
				saved = append(saved, readText(t, path))
			}
			for _, path := range m.backups("playwright-cli") {
				links = append(links, readlink(t, path))
			}
			if !slices.Equal(saved, []string{"#!/bin/sh\necho 1.9.1\n"}) || !slices.Equal(links, []string{"../lib/node_modules/@playwright/cli/playwright-cli.js"}) {
				t.Errorf("backups %v %v", saved, links)
			}
		} else if len(m.backups("pi")) != 1 || strings.Contains(output, "Backing up") { // our own shim is rewritten, never backed up
			t.Errorf("%s: backups %v", run, m.backups("pi"))
		}
		if run == "repeat" { // an equal shim is left alone, not written again, and the log says so
			for name, inode := range inodes {
				if inodeOf(t, filepath.Join(bin, name)) != inode {
					t.Errorf("%s was written again", name)
				}
			}
			if strings.Contains(output, "wrote the managed shims") || !strings.Contains(output, piKey+": the managed shims pi are current in "+bin) {
				t.Errorf("repeat: %s", tail(output))
			}
		}
		inodes = map[string]uint64{"pi": inodeOf(t, filepath.Join(bin, "pi")), "playwright-cli": inodeOf(t, filepath.Join(bin, "playwright-cli"))}
		if !lexists(filepath.Join(m.home, ".local/state/loomatic/browser-debug.installed")) {
			t.Errorf("%s: no marker", run)
		}
	}
}

// An earlier link of a mise version of the Playwright CLI (into MISE_DATA_DIR/installs): replaced by the managed shim,
// not moved to the backup.
func TestALinkIntoMisesInstallsBecomesTheShimWithoutABackup(t *testing.T) {
	m := newStepMachine(t)
	earlier := filepath.Join(m.inst, "npm-playwright-cli/0.1.24/bin/playwright-cli")
	writeText(t, earlier, "#!/bin/sh\n")
	link := filepath.Join(m.home, ".local/bin/playwright-cli")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(earlier, link); err != nil {
		t.Fatal(err)
	}
	output := m.ok(m.install(linuxPacman(), "browser-debug"))
	if isLink(link) || readText(t, link) != m.nodeShim("browser", m.text("PLAYWRIGHT_KEY"), "") || len(m.backups("playwright-cli")) != 0 ||
		strings.Contains(output, "Backing up "+link) {
		t.Errorf("%s", tail(output))
	}
}

// upgradedNodeHome is a home an earlier Loomatic installed Pi and the Playwright CLI into: nvm's Node, npm's
// ~/.local copies, the managed pi shim and the npm --prefix link running on them, and a record listing nvm and both CLIs.
func (m *stepMachine) upgradedNodeHome() {
	nvmNode := filepath.Join(m.home, ".nvm/versions/node/v24.24.0/bin/node")
	piCLI := filepath.Join(m.home, ".local/lib/node_modules/@earendil-works/pi-coding-agent/dist/cli.js")
	browserCLI := filepath.Join(m.home, ".local/lib/node_modules/@playwright/cli/playwright-cli.js")
	for _, path := range []string{nvmNode, piCLI, browserCLI} {
		writeText(m.t, path, "// former\n")
	}
	bin := filepath.Join(m.home, ".local/bin")
	writeText(m.t, filepath.Join(bin, "pi"), paths.ShimHeader("Pi")+"export PI_SKIP_VERSION_CHECK=1\nexec "+nvmNode+" "+piCLI+" \"$@\"\n")
	if err := os.Symlink("../lib/node_modules/@playwright/cli/playwright-cli.js", filepath.Join(bin, "playwright-cli")); err != nil {
		m.t.Fatal(err)
	}
	writeText(m.t, filepath.Join(m.home, ".local/state/loomatic/installed.json"), `{"format": 1, "components": ["browser-debug", "pi"], `+
		`"dependencies": ["git", "nvm", "pi-coding-agent", "playwright-cli"]}`)
}

func nvmNotices(output string) []string {
	var out []string
	for _, line := range strings.Split(output, "\n") {
		if strings.Contains(line, "no longer uses nvm") {
			out = append(out, line)
		}
	}
	return out
}

// #171 review: the configuration-only sync leaves ~/.local/bin/pi and playwright-cli on nvm's Node and drops nvm from
// the record; its notice names the explicit install that moves them, never a bare rm -rf of what they run on. That
// explicit install names the removal once; later runs say nothing.
func TestTheNvmNoticeNamesNoRemovalTheShimsStillNeed(t *testing.T) {
	m := newStepMachine(t)
	m.upgradedNodeHome()
	copies := "~/.nvm ~/.local/lib/node_modules/@earendil-works/pi-coding-agent ~/.local/lib/node_modules/@playwright/cli"
	for _, run := range []string{"post-merge", "second post-merge"} {
		output := m.ok(m.install(linuxPacman(), "pi,browser-debug", "--skip-dependency-install"))
		notices := nvmNotices(output)
		if len(m.calls("mise install")) != 0 || strings.Contains(output, "rm -rf") || m.record().Has("dependencies") {
			t.Errorf("%s: %s", run, tail(output))
		}
		if run == "post-merge" {
			if len(notices) != 1 || !strings.Contains(notices[0], "~/.local/bin/pi and ~/.local/bin/playwright-cli still run on ~/.nvm, ") ||
				!strings.Contains(notices[0], "(installer/sync install --yes --components pi,browser-debug); that install names how to remove them") {
				t.Errorf("notices %q", notices)
			}
		} else if len(notices) != 0 {
			t.Errorf("second notices %q", notices)
		}
	}
	for _, run := range []string{"explicit install", "repeat"} {
		output := m.ok(m.install(linuxPacman(), "pi,browser-debug"))
		var want []string
		if run == "explicit install" {
			want = []string{"[bootstrap] Loomatic no longer uses nvm or npm's ~/.local prefix (Node, Pi and the Playwright CLI come from mise) " +
				"and never deletes them; if nothing else of yours uses them, remove them with: rm -rf " + copies}
		}
		if strings.Contains(readText(t, filepath.Join(m.home, ".local/bin/pi")), filepath.Join(m.home, ".nvm")) ||
			!slices.Equal(nvmNotices(output), want) || !lexists(filepath.Join(m.home, ".nvm/versions/node/v24.24.0/bin/node")) {
			t.Errorf("%s: notices %q", run, nvmNotices(output))
		}
	}
}

func TestAHomeWithoutTheFormerNodeCopiesGetsNoNvmNotice(t *testing.T) {
	m := newStepMachine(t)
	m.upgradedNodeHome()
	for _, relative := range []string{".nvm", ".local/lib/node_modules"} {
		if err := os.RemoveAll(filepath.Join(m.home, relative)); err != nil {
			t.Fatal(err)
		}
	}
	for _, extra := range [][]string{{"--skip-dependency-install"}, nil} {
		if output := m.ok(m.install(linuxPacman(), "pi,browser-debug", extra...)); strings.Contains(output, "no longer uses nvm") {
			t.Errorf("%v: %s", extra, tail(output))
		}
	}
}

// #200 re-review: only ~/.local/bin/pi runs on nvm's Node (no playwright-cli): "pi still runs on", not "run".
func TestOneCommandOnTheFormerCopiesGetsASingularVerb(t *testing.T) {
	m := newStepMachine(t)
	m.upgradedNodeHome()
	os.Remove(filepath.Join(m.home, ".local/bin/playwright-cli"))
	found := nvmNotices(m.ok(m.install(linuxPacman(), "pi", "--skip-dependency-install")))
	if len(found) != 1 || !strings.Contains(found[0], ", but ~/.local/bin/pi still runs on ~/.nvm, ") ||
		!strings.Contains(found[0], "keep them until an explicit install moves it onto mise's Node (installer/sync install --yes "+
			"--components pi); that install names how to remove them") {
		t.Errorf("notices %q", found)
	}
}

// #200 re-review: the home is reached through a link and the earlier pi shim names nvm's node by its resolved path: it
// still runs on the former copies, so the notice names the install that moves it and no removal.
func TestAShimNamingTheFormerCopiesByTheirResolvedPathStillRunsOnThem(t *testing.T) {
	m := newStepMachine(t)
	m.upgradedNodeHome()
	os.Remove(filepath.Join(m.home, ".local/bin/playwright-cli"))
	linked := filepath.Join(m.root, "linked-home")
	if err := os.Symlink(m.home, linked); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readText(t, filepath.Join(m.home, ".local/bin/pi")), "exec "+m.home+"/.nvm/") {
		t.Fatal("the shim does not name the resolved home")
	}
	output := m.ok(m.run(linuxPacman(), []string{"install", "--yes", "--home", linked, "--components", "pi", "--dependencies", "none",
		"--skip-dependency-install"}, ""))
	found := nvmNotices(output)
	if len(found) != 1 || !strings.Contains(found[0], ", but ~/.local/bin/pi still run") || strings.Contains(output, "rm -rf") {
		t.Errorf("notices %q", found)
	}
}

// #171 review: no command of ours runs on ~/.nvm here, but a configuration-only sync installs no mise Node: the notice
// names the explicit install first and the removal only after it.
func TestAConfigurationOnlySyncNamesTheInstallBeforeTheRemoval(t *testing.T) {
	m := newStepMachine(t)
	if err := os.MkdirAll(filepath.Join(m.home, ".nvm"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeText(t, filepath.Join(m.home, ".local/state/loomatic/installed.json"), `{"format": 1, "components": ["git"], "dependencies": ["nvm"]}`)
	found := nvmNotices(m.ok(m.install(linuxPacman(), "git", "--skip-dependency-install")))
	if len(found) != 1 {
		t.Fatalf("notices %q", found)
	}
	install, removal := strings.Index(found[0], "installer/sync install --yes"), strings.Index(found[0], "rm -rf ~/.nvm")
	if !(install >= 0 && install < removal) {
		t.Errorf("notice %q", found[0])
	}
}

func TestADryRunWritesNoNodeShim(t *testing.T) {
	m := newStepMachine(t)
	playwright := m.text("PLAYWRIGHT_KEY")
	output := m.ok(m.install(linuxPacman(), "browser-debug", "--dry-run"))
	// browser-session is a Go command (#308): the go key comes with the component.
	if readText(t, m.log) != "" || !strings.Contains(output, "/mise install --locked node go "+playwright+"\n") ||
		!strings.Contains(output, "Would write the managed browser shims of "+playwright) || lexists(filepath.Join(m.home, ".local/bin/playwright-cli")) {
		t.Errorf("%s", tail(output))
	}
}

func TestADryRunRunsNoPackageManager(t *testing.T) {
	m := newStepMachine(t)
	os.Remove(filepath.Join(m.bin, "mise"))
	m.missing = "mise"
	output := m.ok(m.install(linuxPacman(), "lazydocker,posting", "--dry-run"))
	if readText(t, m.log) != "" || !strings.Contains(output, "$ mise install --locked aqua:jesseduffield/lazydocker") ||
		!strings.Contains(output, "Would check the distro packages mise (pacman -T)") {
		t.Errorf("%s", tail(output))
	}
}
