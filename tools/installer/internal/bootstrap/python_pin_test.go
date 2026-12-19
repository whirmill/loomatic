package bootstrap

// test_bootstrap_python_pin.py: pinning the hooks' and launchers' CPython with uv (issue #96), against the Python
// suite's own fake uv and fake CPython (testdata/python_pin.json, a frozen copy of its scripts: they are Python, so
// these tests need a Python 3.11+ on the host and skip without one, as the installer itself needs one to pin). The
// install runs in process (the Python suite started installer/sync.py); sys.executable, the Python installer's own
// interpreter, is the host Python here: hconfig.BootstrapPython, the Go installer's fallback, is pointed at it.
// PinContractTests reads the checkout's .python-version and pyproject.toml (TestPythonVersionFileMatchesPyprojectAndMinPython).

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/app"
	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

// pinLiterals is the frozen fake tools and fixture literals of test_bootstrap_python_pin.py.
func pinLiterals(t *testing.T) *py.Object {
	t.Helper()
	data, err := os.ReadFile("testdata/python_pin.json")
	if err != nil {
		t.Fatal(err)
	}
	value, err := py.Loads(string(data))
	if err != nil {
		t.Fatal(err)
	}
	return py.Dict(value)
}

// checkoutRoot is the repository the tests run in (the module root).
func checkoutRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for ; dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if lexists(filepath.Join(dir, "go.mod")) && lexists(filepath.Join(dir, ".python-version")) {
			return dir
		}
	}
	t.Fatal("no checkout root above the test directory")
	return ""
}

var pythonSearch = []string{"/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin"}

// hostPython is a Python 3.11+ of the host, resolved; the test skips without one.
func hostPython(t *testing.T) string {
	t.Helper()
	dirs := append(filepath.SplitList(os.Getenv("PATH")), pythonSearch...)
	for _, name := range []string{"python3", "python3.14", "python3.13", "python3.12", "python3.11"} {
		for _, dir := range dirs {
			candidate := filepath.Join(dir, name)
			if resolved, err := filepath.EvalSymlinks(candidate); err == nil && filepath.IsAbs(dir) && hconfig.PythonAtLeast(resolved, [2]int{3, 11}) {
				return resolved
			}
		}
	}
	t.Skip("no Python 3.11+ on this host: the fake uv and CPython are Python")
	return ""
}

// realPinned is a real CPython binary (no #! script) of the pin, resolved, or "".
func realPinned(pin string) string {
	dirs := append(filepath.SplitList(os.Getenv("PATH")), pythonSearch...)
	for _, dir := range dirs {
		resolved, err := filepath.EvalSymlinks(filepath.Join(dir, "python"+pin))
		if err != nil || !filepath.IsAbs(resolved) {
			continue
		}
		head := make([]byte, 2)
		file, err := os.Open(resolved)
		if err != nil {
			continue
		}
		_, _ = file.Read(head)
		file.Close()
		if string(head) == "#!" {
			continue
		}
		out, err := exec.Command(resolved, "-I", "-c", "import sys; print(f'{sys.version_info[0]}.{sys.version_info[1]}')").Output()
		if err == nil && strings.TrimSpace(string(out)) == pin {
			return resolved
		}
	}
	return ""
}

type pinMachine struct {
	t                                                         *testing.T
	lit                                                       *py.Object
	base, home, fakeBin, emptyBin, uvLog, uvGlobal, repo, pin string
	loomaticPython, python                                    string
}

func newPinMachine(t *testing.T) *pinMachine {
	t.Helper()
	python := hostPython(t)
	raw, err := os.MkdirTemp("", "py-pin-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(raw) })
	base, _ := filepath.EvalSymlinks(raw)
	m := &pinMachine{t: t, lit: pinLiterals(t), base: base, home: filepath.Join(base, "home"), fakeBin: filepath.Join(base, "fake-bin"),
		emptyBin: filepath.Join(base, "empty-bin"), uvLog: filepath.Join(base, "uv-calls.jsonl"), uvGlobal: filepath.Join(base, "uv-global"),
		repo: filepath.Join(base, "repo"), python: python}
	for _, dir := range []string{m.home, m.fakeBin, m.emptyBin} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	pinText := readText(t, filepath.Join(checkoutRoot(t), ".python-version"))
	m.pin = strings.TrimSpace(pinText)
	m.loomaticPython = filepath.Join(m.home, py.Str(m.lit.Value("LOOMATIC_PYTHON_DIR")))
	m.buildFixtureRepo(pinText)
	writeText(t, filepath.Join(m.fakeBin, "uv"), py.Str(m.lit.Value("FAKE_UV")))
	if err := os.Chmod(filepath.Join(m.fakeBin, "uv"), 0o755); err != nil {
		t.Fatal(err)
	}
	saved := hconfig.BootstrapPython
	t.Cleanup(func() { hconfig.BootstrapPython = saved })
	hconfig.BootstrapPython = func(string) string { return python }
	return m
}

// buildFixtureRepo: one component whose launchers go into ~/.local/bin, the checkout's pin file and an empty skill
// selection.
func (m *pinMachine) buildFixtureRepo(pinText string) {
	writeText(m.t, filepath.Join(m.repo, ".python-version"), pinText)
	writeText(m.t, filepath.Join(m.repo, "skills/selection.toml"), "[skills]\n")
	writeText(m.t, filepath.Join(m.repo, "installer/manifest.toml"), py.Str(m.lit.Value("FIXTURE_MANIFEST")))
	launchers := py.Dict(m.lit.Value("FIXTURE_LAUNCHERS"))
	for _, name := range launchers.Keys() {
		path := filepath.Join(m.repo, py.Str(m.lit.Value("FIXTURE_SOURCE_DIR")), name)
		writeText(m.t, path, py.Str(launchers.Value(name)))
		if err := os.Chmod(path, 0o755); err != nil {
			m.t.Fatal(err)
		}
	}
}

func (m *pinMachine) component() string { return py.Str(m.lit.Value("FIXTURE_COMPONENT")) }

func (m *pinMachine) hookPython() string { return filepath.Join(m.home, hconfig.HookPython) }

type pythonRun struct {
	home, homeArg, uvMode, reportVersion string
	withoutUV, uvInstallFail, dryRun     bool
	configurationOnly                    bool
	extra                                []string
}

type pinResult struct {
	code   int
	output string // stdout and stderr
}

// pathWithoutUV is the system PATH behind empty-bin, any directory with a uv mirrored without it.
func (m *pinMachine) pathWithoutUV() string {
	var entries []string
	for _, entry := range filepath.SplitList(gokit.SystemPath(m.emptyBin)) {
		if !lexists(filepath.Join(entry, "uv")) {
			entries = append(entries, entry)
			continue
		}
		mirror := filepath.Join(m.base, "no-uv"+strings.ReplaceAll(entry, "/", "-"))
		items, _ := os.ReadDir(entry)
		for _, item := range items {
			if item.Name() != "uv" {
				_ = os.MkdirAll(mirror, 0o755)
				_ = os.Symlink(filepath.Join(entry, item.Name()), filepath.Join(mirror, item.Name()))
			}
		}
		entries = append(entries, mirror)
	}
	return strings.Join(entries, ":")
}

func (m *pinMachine) env(run pythonRun) []string {
	home := run.home
	if home == "" {
		home = m.home
	}
	path := gokit.SystemPath(m.fakeBin)
	if run.withoutUV {
		path = m.pathWithoutUV()
		if hconfig.LookPath("uv", path) != "" {
			m.t.Fatalf("the filtered PATH still has a uv")
		}
	}
	mode := run.uvMode
	if mode == "" {
		mode = "real"
	}
	fail := "0"
	if run.uvInstallFail {
		fail = "1"
	}
	env := []string{"HOME=" + home, "PATH=" + path, "PYTHONDONTWRITEBYTECODE=1", "LOOMATIC_REX_AGENT_SETUP=0", "LOOMATIC_HERDR_AGENT_SETUP=0",
		"FAKE_UV_LOG=" + m.uvLog, "FAKE_UV_GLOBAL_DIR=" + m.uvGlobal, "FAKE_UV_MODE=" + mode, "FAKE_UV_INSTALL_FAIL=" + fail,
		"FAKE_UV_DEFAULT_PIN=" + m.pin, "FAKE_UV_HOST_PYTHON=" + m.python, "FAKE_UV_REAL_PYTHON=" + realPinned(m.pin)}
	if run.reportVersion != "" {
		env = append(env, "FAKE_UV_REPORT_VERSION="+run.reportVersion)
	}
	return append(env, run.extra...)
}

// install is the bootstrap's install of the fixture component (an explicit one, which installs the pinned CPython,
// unless configurationOnly).
func (m *pinMachine) install(run pythonRun) pinResult {
	m.t.Helper()
	home := run.home
	if home == "" {
		home = m.home
	}
	homeArg := run.homeArg
	if homeArg == "" {
		homeArg = home
	}
	argv := []string{"install", "--yes"}
	if run.configurationOnly {
		argv = append(argv, "--skip-dependency-install")
	}
	argv = append(argv, "--home", homeArg, "--components", m.component())
	if run.dryRun {
		argv = append(argv, "--dry-run")
	}
	var out bytes.Buffer
	deps := Deps{Root: m.repo, App: appDeps(m.env(run), &out)}
	args, code, ok := Parse(argv, deps)
	if !ok {
		return pinResult{code, out.String()}
	}
	code, err := Run(args, deps)
	if err != nil {
		code = 1
		out.WriteString("bootstrap error: " + err.Error() + "\n")
	}
	return pinResult{code, out.String()}
}

func (m *pinMachine) ok(result pinResult) pinResult {
	m.t.Helper()
	if result.code != 0 {
		m.t.Fatalf("exit %d: %s", result.code, tail(result.output))
	}
	return result
}

type uvCall struct {
	Argv []string          `json:"argv"`
	Env  map[string]string `json:"env"`
	Cwd  string            `json:"cwd"`
}

func (m *pinMachine) uvCalls() []uvCall {
	m.t.Helper()
	data, err := os.ReadFile(m.uvLog)
	if err != nil {
		return nil
	}
	var calls []uvCall
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var call uvCall
		if err := json.Unmarshal([]byte(line), &call); err != nil {
			m.t.Fatal(err)
		}
		calls = append(calls, call)
	}
	return calls
}

func (m *pinMachine) clearUVLog() { _ = os.Remove(m.uvLog) }

// uvSubcommand is argv from the subcommand on, past any leading global uv flags.
func uvSubcommand(argv []string) []string {
	valueFlags := map[string]bool{"--cache-dir": true, "--color": true, "--directory": true, "--project": true, "--config-file": true}
	for index := 0; index < len(argv); index++ {
		if !strings.HasPrefix(argv[index], "-") {
			return argv[index:]
		}
		if valueFlags[argv[index]] && index+1 < len(argv) {
			index++
		}
	}
	return nil
}

func (m *pinMachine) pythonInstalls() []uvCall {
	var out []uvCall
	for _, call := range m.uvCalls() {
		if sub := uvSubcommand(call.Argv); len(sub) >= 2 && sub[0] == "python" && sub[1] == "install" {
			out = append(out, call)
		}
	}
	return out
}

func installDirOf(call uvCall) string {
	for index, arg := range call.Argv {
		switch {
		case (arg == "-i" || arg == "--install-dir") && index+1 < len(call.Argv):
			return filepath.Clean(call.Argv[index+1])
		case strings.HasPrefix(arg, "--install-dir="):
			return filepath.Clean(strings.TrimPrefix(arg, "--install-dir="))
		case strings.HasPrefix(arg, "-i") && len(arg) > 2:
			return filepath.Clean(arg[2:])
		}
	}
	if dir := call.Env["UV_PYTHON_INSTALL_DIR"]; dir != "" {
		return filepath.Clean(dir)
	}
	return ""
}

var warningWord = regexp.MustCompile(`(?i)\bwarning\b`)

func (m *pinMachine) warned(result pinResult, context string) {
	m.t.Helper()
	if !warningWord.MatchString(result.output) {
		m.t.Errorf("expected a WARNING for %s; output was:\n%s", context, tail(result.output))
	}
}

// notDangling checks HOOK_PYTHON is a link to an executable file.
func (m *pinMachine) notDangling(home string) string {
	m.t.Helper()
	if home == "" {
		home = m.home
	}
	link := filepath.Join(home, hconfig.HookPython)
	info, err := os.Stat(link)
	if !isLink(link) || err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		target, _ := os.Readlink(link)
		m.t.Fatalf("HOOK_PYTHON at %s (-> %s) is missing, dangling or not executable", link, target)
	}
	return link
}

// preseeded is a distinct valid executable link at HOOK_PYTHON pointing at the host's interpreter.
func (m *pinMachine) preseeded(name string) string {
	m.t.Helper()
	if name == "" {
		name = "preseeded-python"
	}
	target := filepath.Join(m.base, name)
	if err := os.Symlink(m.python, target); err != nil {
		m.t.Fatal(err)
	}
	link := m.hookPython()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		m.t.Fatal(err)
	}
	_ = os.Remove(link)
	if err := os.Symlink(target, link); err != nil {
		m.t.Fatal(err)
	}
	return target
}

func samefile(a, b string) bool {
	first, err1 := os.Stat(a)
	second, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(first, second)
}

func inside(path, root string) bool { return path == root || strings.HasPrefix(path, root+"/") }

func appDeps(environ []string, out *bytes.Buffer) app.Deps {
	return app.Deps{Environ: environ, Stdout: out, Stderr: out}
}

func TestBootstrapPinsPythonWithUvIntoLoomaticDir(t *testing.T) {
	m := newPinMachine(t)
	m.ok(m.install(pythonRun{}))
	installs := m.pythonInstalls()
	if len(installs) == 0 {
		t.Fatalf("expected `uv python install`; calls were %v", m.uvCalls())
	}
	for _, call := range m.uvCalls() {
		if slices.Contains(call.Argv, "--default") {
			t.Errorf("--default passed to uv: %v", call.Argv)
		}
	}
	install := installs[0]
	if !slices.Contains(install.Argv, "--no-bin") {
		t.Errorf("no --no-bin: %v", install.Argv)
	}
	if !slices.Contains(install.Argv, m.pin) && !slices.Contains(install.Argv, "cpython-"+m.pin) && install.Env["UV_PYTHON"] != m.pin &&
		install.Env["UV_PYTHON"] != "cpython-"+m.pin {
		t.Errorf("the pin %s was not passed: %v", m.pin, install.Argv)
	}
	if got := installDirOf(install); got != m.loomaticPython {
		t.Errorf("install dir %s", got)
	}
	// Never touches uv's global install dir or drops python* executables into ~/.local/bin.
	if lexists(m.uvGlobal) || lexists(filepath.Join(m.home, ".local/share/uv")) {
		t.Error("uv's global Python directory was written")
	}
	entries, _ := os.ReadDir(filepath.Join(m.home, ".local/bin"))
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "python") {
			t.Errorf("a Python binary in ~/.local/bin: %s", entry.Name())
		}
	}
	link := m.notDangling("")
	target := readlink(t, link)
	if !filepath.IsAbs(target) || !inside(target, m.loomaticPython) {
		t.Errorf("HOOK_PYTHON -> %s", target)
	}
	out, err := exec.Command(link, "-I", "-c", "import sys; print(f'{sys.version_info[0]}.{sys.version_info[1]}')").Output()
	if err != nil || strings.TrimSpace(string(out)) != m.pin {
		t.Errorf("the pinned Python runs %q %v", out, err)
	}
}

func TestRerunWithPinAlreadyInstalledIsIdempotent(t *testing.T) {
	m := newPinMachine(t)
	m.ok(m.install(pythonRun{}))
	link := m.notDangling("")
	first := readlink(t, link)
	if !inside(first, m.loomaticPython) {
		t.Fatalf("first install -> %s", first)
	}
	// A rerun with the pin already installed needs no reinstall (uv would fail) and keeps HOOK_PYTHON, unwarned.
	m.clearUVLog()
	second := m.ok(m.install(pythonRun{uvInstallFail: true}))
	if got := m.pythonInstalls(); len(got) != 0 || readlink(t, link) != first || warningWord.MatchString(second.output) {
		t.Errorf("reinstalls %v, target %s: %s", got, readlink(t, link), tail(second.output))
	}
}

// A configuration-only install (--skip-dependency-install) never runs `uv python install`: it uses a verified pinned
// CPython already there, else keeps the link's working target, naming the explicit install.
func TestConfigurationOnlyInstallKeepsTheLinkAndNeverInstallsThePin(t *testing.T) {
	m := newPinMachine(t)
	preseeded := m.preseeded("")
	result := m.ok(m.install(pythonRun{configurationOnly: true}))
	if len(m.pythonInstalls()) != 0 || lexists(m.loomaticPython) || readlink(t, m.notDangling("")) != preseeded {
		t.Errorf("a configuration-only install installed the pin or moved the link")
	}
	var named []string
	for _, line := range strings.Split(result.output, "\n") {
		if strings.HasPrefix(line, "[bootstrap] Configuration only: CPython "+m.pin+" ") {
			named = append(named, line)
		}
	}
	if len(named) != 1 || !strings.Contains(named[0], "an explicit install puts it there: installer/sync.py install --yes") || warningWord.MatchString(result.output) {
		t.Errorf("named %q: %s", named, tail(result.output))
	}
}

func TestConfigurationOnlyInstallUsesAVerifiedPinAlreadyInstalled(t *testing.T) {
	m := newPinMachine(t)
	m.ok(m.install(pythonRun{}))
	link := m.notDangling("")
	pinned := readlink(t, link)
	if !inside(pinned, m.loomaticPython) {
		t.Fatalf("-> %s", pinned)
	}
	os.Remove(link)
	if err := os.Symlink(m.python, link); err != nil {
		t.Fatal(err)
	}
	m.clearUVLog()
	again := m.ok(m.install(pythonRun{configurationOnly: true}))
	if len(m.pythonInstalls()) != 0 || readlink(t, link) != pinned || strings.Contains(again.output, "Configuration only: CPython") {
		t.Errorf("the verified pinned CPython was not used: %s", tail(again.output))
	}
}

// Failure modes warn, exit 0, preserve a valid previous link or fall back to the bootstrap's own, never dangle.
func TestMissingUvWarnsAndPreservesPreseededHookPython(t *testing.T) {
	m := newPinMachine(t)
	preseeded := m.preseeded("")
	result := m.ok(m.install(pythonRun{withoutUV: true}))
	m.warned(result, "missing uv with pre-seeded HOOK_PYTHON")
	if readlink(t, m.notDangling("")) != preseeded {
		t.Error("missing uv must preserve an existing valid HOOK_PYTHON link")
	}
}

func TestMissingUvOnFirstInstallWarnsAndFallsBackToBootstrapPython(t *testing.T) {
	m := newPinMachine(t)
	result := m.ok(m.install(pythonRun{withoutUV: true}))
	m.warned(result, "missing uv on first install")
	if link := m.notDangling(""); !samefile(link, m.python) {
		t.Errorf("fell back to %s", readlink(t, link))
	}
}

func TestMissingUvReplacesDanglingHookPythonNeverLeavesDangling(t *testing.T) {
	m := newPinMachine(t)
	if err := os.MkdirAll(filepath.Dir(m.hookPython()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(m.base, "deleted-python"), m.hookPython()); err != nil {
		t.Fatal(err)
	}
	result := m.ok(m.install(pythonRun{withoutUV: true}))
	m.warned(result, "missing uv with dangling HOOK_PYTHON")
	if link := m.notDangling(""); !samefile(link, m.python) {
		t.Errorf("fell back to %s", readlink(t, link))
	}
}

func TestUvInstallFailureWarnsAndKeepsPreviousOrFallback(t *testing.T) {
	m := newPinMachine(t)
	// Case A: pre-seeded valid link is kept unchanged.
	preseeded := m.preseeded("")
	result := m.ok(m.install(pythonRun{uvInstallFail: true}))
	m.warned(result, "uv install failure with pre-seeded HOOK_PYTHON")
	link := m.notDangling("")
	if len(m.uvCalls()) == 0 || readlink(t, link) != preseeded {
		t.Error("a failed `uv python install` must preserve the pre-seeded HOOK_PYTHON")
	}
	// Case B: first install falls back to bootstrap's own interpreter.
	os.Remove(link)
	m.clearUVLog()
	first := m.ok(m.install(pythonRun{uvInstallFail: true}))
	m.warned(first, "uv install failure on first install")
	if len(m.uvCalls()) == 0 || !samefile(m.notDangling(""), m.python) {
		t.Error("a failed first install must fall back to the bootstrap Python")
	}
}

func TestVerificationRejectsWrongMinorBelowMinAndBrokenInterpreter(t *testing.T) {
	m := newPinMachine(t)
	wrongMinor := "3.12"
	if m.pin == "3.12" {
		wrongMinor = "3.13"
	}
	// Case A: a wrong minor (>= MIN_PYTHON, != pin) -> rejected, pre-seeded kept.
	preseeded := m.preseeded("")
	result := m.ok(m.install(pythonRun{uvMode: "wrong-version", reportVersion: wrongMinor}))
	m.warned(result, "wrong minor version")
	link := m.notDangling("")
	if len(m.uvCalls()) == 0 || readlink(t, link) != preseeded {
		t.Error("a wrong-minor candidate replaced the pre-seeded HOOK_PYTHON")
	}
	// Case B: below MIN_PYTHON (3.9) on first install -> rejected, falls back to bootstrap.
	os.Remove(link)
	os.RemoveAll(m.loomaticPython)
	m.clearUVLog()
	old := m.ok(m.install(pythonRun{uvMode: "wrong-version", reportVersion: "3.9"}))
	m.warned(old, "candidate below MIN_PYTHON (3.9)")
	fallback := m.notDangling("")
	if len(m.uvCalls()) == 0 || inside(readlink(t, fallback), m.loomaticPython) || !samefile(fallback, m.python) {
		t.Errorf("-> %s", readlink(t, fallback))
	}
	// Case C: an interpreter that fails to run -> rejected, pre-seeded kept.
	os.RemoveAll(m.loomaticPython)
	preseeded = m.preseeded("preseeded-python-broken")
	m.clearUVLog()
	broken := m.ok(m.install(pythonRun{uvMode: "broken"}))
	m.warned(broken, "broken candidate interpreter")
	if len(m.uvCalls()) == 0 || readlink(t, m.notDangling("")) != preseeded {
		t.Error("a broken candidate replaced the pre-seeded HOOK_PYTHON")
	}
}

func (m *pinMachine) launchers() *py.Object { return py.Dict(m.lit.Value("FIXTURE_LAUNCHERS")) }

func (m *pinMachine) pythonLauncher() string { return py.Str(m.lit.Value("FIXTURE_PYTHON_LAUNCHER")) }

// Installed Python launchers pin `#!<home>/.local/lib/loomatic/python3`; repo copies keep env python3.
func TestInstalledPythonLaunchersUseHookPythonLinkShebangAndRepoUnchanged(t *testing.T) {
	m := newPinMachine(t)
	m.ok(m.install(pythonRun{}))
	link := m.notDangling("")
	expected, resolved := "#!"+link, "#!"+readlink(t, link)
	launchers := m.launchers()
	for _, name := range launchers.Keys() {
		source := filepath.Join(m.repo, py.Str(m.lit.Value("FIXTURE_SOURCE_DIR")), name)
		repoText := readText(t, source)
		if repoText != py.Str(launchers.Value(name)) {
			t.Errorf("the install changed the repository copy of %s", name)
		}
		installed := filepath.Join(m.home, ".local/bin", name)
		info, err := os.Lstat(installed)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
			t.Fatalf("%s is no executable regular file", installed)
		}
		repoLines, installedLines := strings.Split(repoText, "\n"), strings.Split(readText(t, installed), "\n")
		if repoLines[0] != "#!/usr/bin/env python3" {
			// Non-Python shell launchers keep their shell shebangs (and every other byte).
			if readText(t, installed) != repoText {
				t.Errorf("installed shell launcher %s differs", name)
			}
			continue
		}
		if installedLines[0] != expected || installedLines[0] == resolved || !slices.Equal(installedLines[1:], repoLines[1:]) {
			t.Errorf("%s: shebang %q, want %q (the link, not its target)", name, installedLines[0], expected)
		}
	}
	// The repository copy still runs directly from the checkout.
	command := exec.Command(filepath.Join(m.repo, "bin", m.pythonLauncher()), "--help")
	command.Env = m.env(pythonRun{withoutUV: true})
	command.Env = append(command.Env, "PATH="+filepath.Dir(m.python)+":"+gokit.SystemPath())
	out, err := command.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "usage: "+m.pythonLauncher()) {
		t.Errorf("the repository copy: %v %s", err, out)
	}
}

func TestInstalledLauncherHelpRunsDirectlyOnPinnedPythonWithoutPathPython3(t *testing.T) {
	m := newPinMachine(t)
	if realPinned(m.pin) == "" {
		t.Skipf("no real Python %s binary on this host to execute the `#!` line directly", m.pin)
	}
	m.ok(m.install(pythonRun{}))
	link := m.notDangling("")
	if !inside(readlink(t, link), m.loomaticPython) {
		t.Fatalf("HOOK_PYTHON -> %s", readlink(t, link))
	}
	// A failing decoy python3 first on PATH: the installed launcher runs on its `#!` line, never PATH's python3.
	decoy := filepath.Join(m.base, "decoy-bin/python3")
	writeText(t, decoy, "#!/bin/sh\necho 'decoy python3 must not run' >&2\nexit 99\n")
	if err := os.Chmod(decoy, 0o755); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(filepath.Join(m.home, ".local/bin", m.pythonLauncher()), "--help")
	command.Env = append(m.env(pythonRun{withoutUV: true}), "PATH="+gokit.SystemPath(filepath.Dir(decoy)))
	command.Dir = m.base
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil || !strings.Contains(stdout.String(), "usage: "+m.pythonLauncher()) ||
		!strings.Contains(stdout.String(), "python "+m.pin) || stderr.String() != "" {
		t.Errorf("%v: %s %s", err, stdout.String(), stderr.String())
	}
}

// `--dry-run` plans the pin without calling `uv python install` or mutating the home.
func TestDryRunChangesNothingInFreshOrSeededHome(t *testing.T) {
	m := newPinMachine(t)
	planned := func(output string) bool {
		return strings.Contains(output, py.Str(m.lit.Value("LOOMATIC_PYTHON_DIR"))) ||
			(regexp.MustCompile(`\buv\b`).MatchString(output) && strings.Contains(output, m.pin))
	}
	fresh := m.ok(m.install(pythonRun{dryRun: true}))
	if entries, _ := os.ReadDir(m.home); len(entries) != 0 {
		t.Errorf("the dry run mutated the empty home: %v", entries)
	}
	if len(m.pythonInstalls()) != 0 || !planned(fresh.output) {
		t.Errorf("installs %v: %s", m.pythonInstalls(), tail(fresh.output))
	}
	// Seeded home: pre-seeded HOOK_PYTHON and existing launcher bytes stay untouched.
	preseeded := m.preseeded("")
	launcher := filepath.Join(m.home, ".local/bin", m.pythonLauncher())
	sentinel := "#!/usr/bin/env python3\n# sentinel unchanged by dry-run\n"
	writeText(t, launcher, sentinel)
	m.clearUVLog()
	seeded := m.ok(m.install(pythonRun{dryRun: true}))
	if len(m.pythonInstalls()) != 0 || lexists(m.loomaticPython) || readlink(t, m.hookPython()) != preseeded ||
		readText(t, launcher) != sentinel || !planned(seeded.output) {
		t.Errorf("the dry run changed the seeded home: %s", tail(seeded.output))
	}
}

// fakePython writes the fake CPython wrapper reporting version (the pin when "") at path, with preamble at the top of
// its main.
func (m *pinMachine) fakePython(path, version, preamble string) string {
	m.t.Helper()
	if version == "" {
		version = m.pin
	}
	major, minor, _ := strings.Cut(version, ".")
	body := py.Str(m.lit.Value("FAKE_PYTHON_WRAPPER_TEMPLATE"))
	body = strings.NewReplacer("{real_python}", m.python, "{major}", major, "{minor}", minor, "{{", "{", "}}", "}").Replace(body)
	if preamble != "" {
		body = strings.Replace(body, "def main() -> None:\n", "def main() -> None:\n"+preamble, 1)
	}
	writeText(m.t, path, body)
	if err := os.Chmod(path, 0o755); err != nil {
		m.t.Fatal(err)
	}
	return path
}

func (m *pinMachine) executable(path, text string) string {
	m.t.Helper()
	writeText(m.t, path, text)
	if err := os.Chmod(path, 0o755); err != nil {
		m.t.Fatal(err)
	}
	return path
}

func (m *pinMachine) newHome(name string) string {
	m.t.Helper()
	home := filepath.Join(m.base, name)
	if err := os.MkdirAll(home, 0o755); err != nil {
		m.t.Fatal(err)
	}
	return home
}

func linkAt(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func TestUvSubprocessStripsUvEnvAndHonorsDownloadsNever(t *testing.T) {
	m := newPinMachine(t)
	poisoned := []string{"UV_CONFIG_FILE=" + filepath.Join(m.base, "poison-uv.toml"), "UV_PYTHON_DOWNLOADS_JSON_URL=file:///nonexistent/downloads.json",
		"UV_INSECURE_HOST=example.invalid", "UV_PYTHON_INSTALL_MIRROR=https://mirror.invalid/python",
		"UV_PYTHON_INSTALL_DIR=" + filepath.Join(m.base, "wrong-install-dir"), "UV_OFFLINE=1"}
	m.ok(m.install(pythonRun{extra: poisoned}))
	installs := m.pythonInstalls()
	if len(installs) == 0 {
		t.Fatalf("no `uv python install`: %v", m.uvCalls())
	}
	install := installs[0]
	hasInstallDir := slices.ContainsFunc(install.Argv, func(arg string) bool { return arg == "--install-dir" || strings.HasPrefix(arg, "--install-dir=") })
	if len(install.Env) != 0 || !slices.Contains(install.Argv, "--no-config") || !slices.Contains(install.Argv, "--no-bin") || !hasInstallDir ||
		installDirOf(install) != m.loomaticPython {
		t.Errorf("uv ran with %v: %v", install.Env, install.Argv)
	}
	// UV_PYTHON_DOWNLOADS=never must still skip calling uv altogether.
	never := m.newHome("home-downloads-never")
	m.clearUVLog()
	m.ok(m.install(pythonRun{home: never, extra: append(slices.Clone(poisoned), "UV_PYTHON_DOWNLOADS=never")}))
	if len(m.uvCalls()) != 0 || !samefile(m.notDangling(never), m.python) {
		t.Errorf("UV_PYTHON_DOWNLOADS=never ran uv: %v", m.uvCalls())
	}
}

func TestFallbackVerifiesExistingHookPythonTarget(t *testing.T) {
	m := newPinMachine(t)
	broken := func(home string) string {
		return m.executable(filepath.Join(home, py.Str(m.lit.Value("LOOMATIC_PYTHON_DIR")), "cpython-"+m.pin+"-test/bin/python"+m.pin),
			"#!/bin/sh\necho 'broken pin' >&2\nexit 1\n")
	}
	for _, item := range []struct {
		name   string
		target func(home string) string
	}{
		// Case A: a /usr/bin/true-like non-Python executable.
		{"home-fallback-nonpy", func(string) string { return m.executable(filepath.Join(m.base, "fake-true"), "#!/bin/sh\nexit 0\n") }},
		// Case B: a Python < 3.11 wrapper.
		{"home-fallback-oldpy", func(string) string { return m.fakePython(filepath.Join(m.base, "python3.9"), "3.9", "") }},
		// Case C: the just-rejected broken pinned interpreter.
		{"home-fallback-broken-pin", broken},
	} {
		home := m.newHome(item.name)
		target := item.target(home)
		linkAt(t, target, filepath.Join(home, hconfig.HookPython))
		result := m.ok(m.install(pythonRun{home: home, withoutUV: true}))
		m.warned(result, item.name)
		fixed := m.notDangling(home)
		if readlink(t, fixed) == target || !samefile(fixed, m.python) {
			t.Errorf("%s: the fallback kept or chose %s", item.name, readlink(t, fixed))
		}
	}
}

func TestSymlinkedInstallDirOrAncestorSkipsUvWarnsAndFallsBack(t *testing.T) {
	m := newPinMachine(t)
	// Case A: a symlinked ~/.local/share/loomatic/python.
	outside := m.newHome("outside-python")
	linkAt(t, outside, m.loomaticPython)
	result := m.ok(m.install(pythonRun{}))
	if entries, _ := os.ReadDir(outside); len(m.uvCalls()) != 0 || len(entries) != 0 {
		t.Errorf("uv ran (%v) or wrote through the symlinked install dir", m.uvCalls())
	}
	m.warned(result, "symlinked install dir")
	if !samefile(m.notDangling(""), m.python) {
		t.Error("no bootstrap Python fallback")
	}
	// Case B: a symlinked ancestor ~/.local/share/loomatic.
	home := m.newHome("home-symlinked-ancestor")
	outsideAncestor := m.newHome("outside-loomatic")
	linkAt(t, outsideAncestor, filepath.Join(home, ".local/share/loomatic"))
	m.clearUVLog()
	result = m.ok(m.install(pythonRun{home: home}))
	if entries, _ := os.ReadDir(outsideAncestor); len(m.uvCalls()) != 0 || len(entries) != 0 {
		t.Errorf("uv ran (%v) or wrote through the symlinked ancestor", m.uvCalls())
	}
	m.warned(result, "symlinked ~/.local/share/loomatic ancestor")
	if !samefile(m.notDangling(home), m.python) {
		t.Error("no bootstrap Python fallback")
	}
}

func TestCandidateSymlinkEscapeRejectedWhileInternalUvLinkAllowed(t *testing.T) {
	m := newPinMachine(t)
	// Case A: a candidate entry symlinking outside install_dir is never executed nor recorded.
	outside := filepath.Join(m.base, "outside-candidate")
	marker := filepath.Join(m.base, "escape-executed.marker")
	m.fakePython(filepath.Join(outside, "bin/python"+m.pin), "", "    open("+py.ReprString(marker)+", 'w', encoding='utf-8').write('executed')\n")
	linkAt(t, outside, filepath.Join(m.loomaticPython, "cpython-"+m.pin+"-escape"))
	result := m.ok(m.install(pythonRun{withoutUV: true}))
	if lexists(marker) {
		t.Error("a candidate link resolving outside install_dir was executed")
	}
	m.warned(result, "escaping candidate symlink with no other candidate")
	fallback := m.notDangling("")
	if inside(readlink(t, fallback), m.loomaticPython) || !samefile(fallback, m.python) {
		t.Errorf("the escaping candidate was recorded: %s", readlink(t, fallback))
	}
	// Case B: uv's own internal `cpython-<pin>-<plat> -> cpython-<pin>.<patch>-<plat>` link is allowed.
	home := m.newHome("home-internal-uv-link")
	pyDir := filepath.Join(home, py.Str(m.lit.Value("LOOMATIC_PYTHON_DIR")))
	patch := filepath.Join(pyDir, "cpython-"+m.pin+".9-test")
	m.fakePython(filepath.Join(patch, "bin/python"+m.pin), "", "")
	minor := filepath.Join(pyDir, "cpython-"+m.pin+"-test")
	linkAt(t, filepath.Base(patch), minor)
	m.clearUVLog()
	result = m.ok(m.install(pythonRun{home: home, uvInstallFail: true}))
	if len(m.uvCalls()) != 0 || warningWord.MatchString(result.output) {
		t.Errorf("the valid internal uv link was not reused quietly: %v %s", m.uvCalls(), tail(result.output))
	}
	if got := readlink(t, m.notDangling(home)); got != filepath.Join(minor, "bin/python"+m.pin) {
		t.Errorf("HOOK_PYTHON -> %s", got)
	}
}

func TestUvZeroExitUnverifiedCandidateRemovesCreatedDir(t *testing.T) {
	m := newPinMachine(t)
	result := m.ok(m.install(pythonRun{uvMode: "broken"}))
	if len(m.uvCalls()) == 0 {
		t.Error("uv did not run on a fresh home")
	}
	m.warned(result, "uv exit 0 with unverified interpreter")
	if lexists(m.loomaticPython) || lexists(filepath.Join(m.home, ".local/share/loomatic")) {
		t.Error("the directories this run created were not removed after the verification failure")
	}
	if !samefile(m.notDangling(""), m.python) {
		t.Error("no bootstrap Python fallback")
	}
}

func TestPostInstallSelectsWorkingCandidateWhenBrokenSortsFirst(t *testing.T) {
	m := newPinMachine(t)
	result := m.ok(m.install(pythonRun{uvMode: "broken-and-good"}))
	expected := filepath.Join(m.loomaticPython, "cpython-"+m.pin+".9-good/bin/python"+m.pin)
	if len(m.pythonInstalls()) == 0 || readlink(t, m.notDangling("")) != expected || warningWord.MatchString(result.output) {
		t.Errorf("HOOK_PYTHON -> %s, want %s: %s", readlink(t, m.hookPython()), expected, tail(result.output))
	}
}

func TestUnreadableInstallDirWarnsAndFallsBack(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses 0o000 directory permissions")
	}
	m := newPinMachine(t)
	if err := os.MkdirAll(m.loomaticPython, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(m.loomaticPython, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(m.loomaticPython, 0o700) })
	result := m.ok(m.install(pythonRun{}))
	m.warned(result, "unreadable install dir")
	if !samefile(m.notDangling(""), m.python) {
		t.Error("no bootstrap Python fallback")
	}
}

func firstLine(t *testing.T, path string) string {
	t.Helper()
	line, _, _ := strings.Cut(readText(t, path), "\n")
	return line
}

func TestRelativeHomeAndControlWhitespaceInHomeShebangs(t *testing.T) {
	m := newPinMachine(t)
	// Case A: `--home <relative path>` never writes a relative shebang.
	relative := m.newHome("relhome")
	t.Chdir(m.base)
	m.ok(m.install(pythonRun{home: relative, homeArg: "relhome", extra: []string{"UV_PYTHON_DOWNLOADS=never"}}))
	if line := firstLine(t, filepath.Join(relative, ".local/bin", m.pythonLauncher())); line != "#!/usr/bin/env python3" &&
		line != "#!"+filepath.Join(relative, hconfig.HookPython) {
		t.Errorf("a relative shebang: %q", line)
	}
	// Case B: a home path with a vertical tab or form feed keeps `#!/usr/bin/env python3`.
	for label, char := range map[string]string{"vertical-tab": "\x0b", "form-feed": "\x0c"} {
		home := m.newHome("h" + char + "d")
		if length := len("#!" + filepath.Join(home, hconfig.HookPython)); length > 127 {
			t.Fatalf("test path too long (%d > 127) to isolate the %s check", length, label)
		}
		m.ok(m.install(pythonRun{home: home, extra: []string{"UV_PYTHON_DOWNLOADS=never"}}))
		if line := firstLine(t, filepath.Join(home, ".local/bin", m.pythonLauncher())); line != "#!/usr/bin/env python3" {
			t.Errorf("%s: %q", label, line)
		}
	}
}

// The agent-shell component installs uv with mise on Linux and links it from ~/.local/bin, often before ~/.local/bin
// is on PATH: that uv installs the pinned CPython, not the PATH one.
func TestThePackageListsUvIsPreferredOverPathUv(t *testing.T) {
	m := newPinMachine(t)
	marker := filepath.Join(m.base, "mise-uv.marker")
	data := filepath.Join(m.home, ".local/share/mise")
	miseUV := m.executable(filepath.Join(data, "installs/uv/0.13.9/uv"), "#!/bin/sh\nprintf called > '"+marker+"'\nexec '"+
		filepath.Join(m.fakeBin, "uv")+"' \"$@\"\n")
	linkAt(t, miseUV, filepath.Join(m.home, ".local/bin/uv"))
	m.ok(m.install(pythonRun{extra: []string{"MISE_DATA_DIR=" + data}}))
	if !lexists(marker) || len(m.pythonInstalls()) == 0 || !inside(readlink(t, m.notDangling("")), m.loomaticPython) {
		t.Errorf("the uv mise linked into ~/.local/bin was not used: %v", m.uvCalls())
	}
}

func TestUnmanagedLocalBinUvIsNotPreferredOverPathUv(t *testing.T) {
	m := newPinMachine(t)
	// Case A: an unmanaged regular executable at ~/.local/bin/uv.
	markerFile := filepath.Join(m.base, "unmanaged-uv-file.marker")
	m.executable(filepath.Join(m.home, ".local/bin/uv"), "#!/bin/sh\nprintf called > '"+markerFile+"'\nexit 1\n")
	m.ok(m.install(pythonRun{}))
	if lexists(markerFile) || len(m.pythonInstalls()) == 0 || !inside(readlink(t, m.notDangling("")), m.loomaticPython) {
		t.Error("an unmanaged ~/.local/bin/uv file was preferred over PATH's uv")
	}
	// Case B: an unmanaged link at ~/.local/bin/uv pointing outside mise's installs.
	home := m.newHome("home-unmanaged-uv-link")
	markerLink := filepath.Join(m.base, "unmanaged-uv-link.marker")
	outside := m.executable(filepath.Join(m.base, "outside-uv"), "#!/bin/sh\nprintf called > '"+markerLink+"'\nexit 1\n")
	linkAt(t, outside, filepath.Join(home, ".local/bin/uv"))
	m.clearUVLog()
	m.ok(m.install(pythonRun{home: home}))
	if lexists(markerLink) || len(m.pythonInstalls()) == 0 ||
		!inside(readlink(t, m.notDangling(home)), filepath.Join(home, py.Str(m.lit.Value("LOOMATIC_PYTHON_DIR")))) {
		t.Error("an unmanaged ~/.local/bin/uv link was preferred over PATH's uv")
	}
}

// pythonFlagsBeforeC is whether argv runs -c, and the single-letter flags before it.
func pythonFlagsBeforeC(argv []string) (bool, map[rune]bool) {
	flags := map[rune]bool{}
	for index := 0; index < len(argv); index++ {
		arg := argv[index]
		if arg == "-c" || (strings.HasPrefix(arg, "-c") && len(arg) > 2) {
			return true, flags
		}
		if (arg == "-X" || arg == "-W") && index+1 < len(argv) {
			index++
			continue
		}
		if arg == "--" || !strings.HasPrefix(arg, "-") {
			break
		}
		if !strings.HasPrefix(arg, "--") {
			for _, char := range arg[1:] {
				if char == 'c' {
					return true, flags
				}
				flags[char] = true
			}
		}
	}
	return false, flags
}

func TestVerificationRejectsSpoofedOrNoisyOutputAndPassesIsolatedNoBytecode(t *testing.T) {
	m := newPinMachine(t)
	// Case A: a shell script merely echoing `<pin>` is rejected; Case B: an interpreter printing extra stdout lines.
	for _, item := range []struct{ home, mode string }{{"", "echo-only"}, {"home-noisy-python", "noisy"}} {
		home := m.home
		if item.home != "" {
			home = m.newHome(item.home)
		}
		result := m.ok(m.install(pythonRun{home: home, uvMode: item.mode}))
		m.warned(result, item.mode)
		fallback := m.notDangling(home)
		if inside(readlink(t, fallback), filepath.Join(home, py.Str(m.lit.Value("LOOMATIC_PYTHON_DIR")))) || !samefile(fallback, m.python) {
			t.Errorf("%s: verification accepted %s", item.mode, readlink(t, fallback))
		}
	}
	// Case C: verification invokes the candidate with `-I` and `-B`.
	home := m.newHome("home-verify-flags")
	argvLog := filepath.Join(m.base, "verify-argv.jsonl")
	m.fakePython(filepath.Join(home, py.Str(m.lit.Value("LOOMATIC_PYTHON_DIR")), "cpython-"+m.pin+"-test/bin/python"+m.pin), "",
		"    import json\n    with open("+py.ReprString(argvLog)+", 'a', encoding='utf-8') as _h:\n        _h.write(json.dumps(sys.argv[1:]) + '\\n')\n")
	m.ok(m.install(pythonRun{home: home, uvInstallFail: true}))
	text, err := os.ReadFile(argvLog)
	if err != nil {
		t.Fatal("verification did not run the candidate")
	}
	var first []string
	if err := json.Unmarshal([]byte(strings.SplitN(string(text), "\n", 2)[0]), &first); err != nil {
		t.Fatal(err)
	}
	if sawC, flags := pythonFlagsBeforeC(first); !sawC || !flags['I'] || !flags['B'] {
		t.Errorf("verification ran %q, want -I and -B before -c", first)
	}
}

// cleanedUp checks a failed pin install removed ~/PINNED_PYTHON_DIR and the empty ~/.local/share/loomatic it created,
// kept the sibling file other wrote, and fell back to the bootstrap Python.
func (m *pinMachine) cleanedUp(home, other, context string, result pinResult) {
	m.t.Helper()
	if len(m.uvCalls()) == 0 {
		m.t.Errorf("%s: uv did not run", context)
	}
	m.warned(result, context)
	if lexists(filepath.Join(home, py.Str(m.lit.Value("LOOMATIC_PYTHON_DIR")))) || lexists(filepath.Join(home, ".local/share/loomatic")) {
		m.t.Errorf("%s: the directories this run created were left", context)
	}
	if other != "" {
		if data, err := os.ReadFile(other); err != nil || string(data) != "other-app-data\n" {
			m.t.Errorf("%s: the cleanup deleted the unrelated sibling file %s", context, other)
		}
	}
	if !samefile(m.notDangling(home), m.python) {
		m.t.Errorf("%s: no bootstrap Python fallback", context)
	}
}

func isDirectory(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir()
}

func TestFailedPinInstallCleanupPreservesSiblingFilesAndPreexistingAncestors(t *testing.T) {
	m := newPinMachine(t)
	// Case A: uv fails (non-zero exit) on a fresh home while another process writes ~/.local/share/other-app/data.db.
	home := m.newHome("home-cleanup-fail")
	other := filepath.Join(home, ".local/share/other-app/data.db")
	m.clearUVLog()
	result := m.ok(m.install(pythonRun{home: home, uvInstallFail: true, extra: []string{"FAKE_UV_PARTIAL_DIR=1", "FAKE_UV_TOUCH_FILE=" + other}}))
	m.cleanedUp(home, other, "failed uv install on fresh home with sibling file", result)
	// Case B: uv exits 0 with a broken interpreter (verification fails).
	home = m.newHome("home-cleanup-verify-fail")
	other = filepath.Join(home, ".local/share/other-app/data.db")
	m.clearUVLog()
	result = m.ok(m.install(pythonRun{home: home, uvMode: "broken", extra: []string{"FAKE_UV_TOUCH_FILE=" + other}}))
	m.cleanedUp(home, other, "verification failure on fresh home with sibling file", result)
	// Case C: uv times out (the bound shortened to 1.5s, as Python's driver patched it).
	home = m.newHome("home-cleanup-timeout")
	other = filepath.Join(home, ".local/share/other-app/data.db")
	m.clearUVLog()
	saved := app.UVInstallTimeout
	app.UVInstallTimeout = 1500 * time.Millisecond
	result = m.ok(m.install(pythonRun{home: home, extra: []string{"FAKE_UV_PARTIAL_DIR=1", "FAKE_UV_TOUCH_FILE=" + other, "FAKE_UV_SLEEP_S=10"}}))
	app.UVInstallTimeout = saved
	m.cleanedUp(home, other, "uv timeout on fresh home with sibling file", result)
	// Case D: pre-existing empty ancestors (~/.local/share or ~/.local/share/loomatic) are not removed.
	for _, item := range []struct{ name, existing string }{{"home-cleanup-preexisting-share", ".local/share"},
		{"home-cleanup-preexisting-loomatic", ".local/share/loomatic"}} {
		home := m.newHome(item.name)
		if err := os.MkdirAll(filepath.Join(home, item.existing), 0o755); err != nil {
			t.Fatal(err)
		}
		m.clearUVLog()
		m.ok(m.install(pythonRun{home: home, uvInstallFail: true, extra: []string{"FAKE_UV_PARTIAL_DIR=1"}}))
		if lexists(filepath.Join(home, py.Str(m.lit.Value("LOOMATIC_PYTHON_DIR")))) || !isDirectory(filepath.Join(home, item.existing)) {
			t.Errorf("%s: the pin directory was left or the pre-existing %s removed", item.name, item.existing)
		}
		if item.existing == ".local/share" && lexists(filepath.Join(home, ".local/share/loomatic")) {
			t.Errorf("%s: the created ~/.local/share/loomatic was left", item.name)
		}
	}
}

func TestFailedPinInstallCleanupNeverDeletesOutsideHomeThroughSwappedAncestorSymlink(t *testing.T) {
	m := newPinMachine(t)
	// Case A: ~/.local/share/loomatic exists before uv, is swapped for a link to an outside directory during uv, and uv
	// exits non-zero: the cleanup removes nothing outside $HOME.
	home := m.newHome("home-swap-fail")
	if err := os.MkdirAll(filepath.Join(home, ".local/share/loomatic"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(m.base, "outside-swap-fail")
	precious := filepath.Join(outside, "python/precious.txt")
	writeText(t, precious, "do-not-delete\n")
	writeText(t, filepath.Join(outside, "keep.txt"), "keep\n")
	m.clearUVLog()
	result := m.ok(m.install(pythonRun{home: home, uvInstallFail: true, extra: []string{"FAKE_UV_SWAP_PATH=" + filepath.Join(home, ".local/share/loomatic"),
		"FAKE_UV_SWAP_TARGET=" + outside}}))
	m.warned(result, "failed uv install after ancestor symlink swap")
	if len(m.uvCalls()) == 0 || readText(t, precious) != "do-not-delete\n" || !lexists(filepath.Join(outside, "keep.txt")) ||
		!samefile(m.notDangling(home), m.python) {
		t.Error("the cleanup followed the swapped ancestor link outside $HOME, or no fallback")
	}
	// Case B: the swapped link holds a working interpreter and uv exits 0: post-install rejects it, never runs it.
	home = m.newHome("home-swap-zero")
	if err := os.MkdirAll(filepath.Join(home, ".local/share/loomatic"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside = filepath.Join(m.base, "outside-swap-zero")
	precious = filepath.Join(outside, "python/precious.txt")
	writeText(t, precious, "do-not-delete\n")
	marker := filepath.Join(m.base, "swapped-outside-executed.marker")
	m.fakePython(filepath.Join(outside, "python/cpython-"+m.pin+"-test/bin/python"+m.pin), "",
		"    open("+py.ReprString(marker)+", 'w', encoding='utf-8').write('executed')\n")
	m.clearUVLog()
	result = m.ok(m.install(pythonRun{home: home, uvMode: "noop", extra: []string{"FAKE_UV_SWAP_PATH=" + filepath.Join(home, ".local/share/loomatic"),
		"FAKE_UV_SWAP_TARGET=" + outside}}))
	m.warned(result, "uv exit 0 after ancestor symlink swap")
	if len(m.uvCalls()) == 0 || lexists(marker) || readText(t, precious) != "do-not-delete\n" || !samefile(m.notDangling(home), m.python) {
		t.Error("the swapped outside interpreter ran, or the cleanup deleted outside $HOME, or no fallback")
	}
}

// unsafeFallback runs an install for home whose HOOK_PYTHON points through an unsafe pin path to a fake Python that
// writes marker when run: never run, never kept, the bootstrap Python instead.
func (m *pinMachine) unsafeFallback(label, home, marker, pyDir string, run pythonRun, warns, noUV bool) {
	m.t.Helper()
	m.clearUVLog()
	run.home = home
	result := m.ok(m.install(run))
	if noUV && len(m.uvCalls()) != 0 {
		m.t.Errorf("%s: uv ran: %v", label, m.uvCalls())
	}
	if warns {
		m.warned(result, label)
	}
	fixed := m.notDangling(home)
	if lexists(marker) {
		m.t.Errorf("%s: the unsafe HOOK_PYTHON ran", label)
	}
	if inside(readlink(m.t, fixed), pyDir) || !samefile(fixed, m.python) {
		m.t.Errorf("%s: the unsafe HOOK_PYTHON was kept: %s", label, readlink(m.t, fixed))
	}
}

func (m *pinMachine) markerPreamble(marker string) string {
	return "    open(" + py.ReprString(marker) + ", 'w', encoding='utf-8').write('executed')\n"
}

func TestFallbackRefusesAndDoesNotExecuteHookPythonThroughUnsafePinPath(t *testing.T) {
	m := newPinMachine(t)
	pinDir := py.Str(m.lit.Value("LOOMATIC_PYTHON_DIR"))
	binary := "python" + m.pin
	// Case A: through a symlinked ~/.local/share/loomatic/python.
	home := m.newHome("home-fallback-symlink-dir")
	outside, marker := filepath.Join(m.base, "outside-fallback-dir"), filepath.Join(m.base, "fallback-symlink-dir.marker")
	m.fakePython(filepath.Join(outside, "cpython-"+m.pin+"-moved/bin", binary), "", m.markerPreamble(marker))
	pyDir := filepath.Join(home, pinDir)
	linkAt(t, outside, pyDir)
	linkAt(t, filepath.Join(pyDir, "cpython-"+m.pin+"-moved/bin", binary), filepath.Join(home, hconfig.HookPython))
	m.unsafeFallback("HOOK_PYTHON through symlinked install dir", home, marker, pyDir, pythonRun{}, true, true)
	// Case B: through a symlinked ancestor (~/.local/share/loomatic).
	home = m.newHome("home-fallback-symlink-ancestor")
	outside, marker = filepath.Join(m.base, "outside-fallback-ancestor"), filepath.Join(m.base, "fallback-symlink-ancestor.marker")
	m.fakePython(filepath.Join(outside, "python/cpython-"+m.pin+"-moved/bin", binary), "", m.markerPreamble(marker))
	linkAt(t, outside, filepath.Join(home, ".local/share/loomatic"))
	pyDir = filepath.Join(home, pinDir)
	linkAt(t, filepath.Join(pyDir, "cpython-"+m.pin+"-moved/bin", binary), filepath.Join(home, hconfig.HookPython))
	m.unsafeFallback("HOOK_PYTHON through symlinked ancestor", home, marker, pyDir, pythonRun{}, true, true)
	// Case C: through an escaping candidate directory link inside install_dir.
	home = m.newHome("home-fallback-escape-cand")
	pyDir = filepath.Join(home, pinDir)
	outside, marker = filepath.Join(m.base, "outside-fallback-escape-cand"), filepath.Join(m.base, "fallback-escape-cand.marker")
	m.fakePython(filepath.Join(outside, "bin", binary), "", m.markerPreamble(marker))
	escape := filepath.Join(pyDir, "cpython-"+m.pin+"-escape")
	linkAt(t, outside, escape)
	linkAt(t, filepath.Join(escape, "bin", binary), filepath.Join(home, hconfig.HookPython))
	m.unsafeFallback("HOOK_PYTHON through escaping candidate dir symlink", home, marker, pyDir, pythonRun{uvInstallFail: true}, true, false)
	// Case D: an escaping binary link inside a real candidate directory (downloads=never).
	home = m.newHome("home-fallback-escape-bin")
	pyDir = filepath.Join(home, pinDir)
	outside, marker = filepath.Join(m.base, "outside-fallback-escape-bin"), filepath.Join(m.base, "fallback-escape-bin.marker")
	outsidePython := m.fakePython(filepath.Join(outside, binary), "", m.markerPreamble(marker))
	escapeBinary := filepath.Join(pyDir, "cpython-"+m.pin+"-real/bin", binary)
	linkAt(t, outsidePython, escapeBinary)
	linkAt(t, escapeBinary, filepath.Join(home, hconfig.HookPython))
	m.unsafeFallback("escaping candidate binary symlink", home, marker, pyDir, pythonRun{extra: []string{"UV_PYTHON_DOWNLOADS=never"}}, false, true)
}

// pinApp is an installer of the checkout for home (Python's BootstrapApp(repo_root=REPO, home=..., manifest={})).
func (m *pinMachine) pinApp(home string) *app.App {
	m.t.Helper()
	a, err := app.New(checkoutRoot(m.t), home, py.NewObject(), false, app.Deps{Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{},
		Environ: []string{"HOME=" + home, "PATH=" + gokit.SystemPath()}})
	if err != nil {
		m.t.Fatal(err)
	}
	return a
}

func (m *pinMachine) refused(a *app.App, target string, want bool) {
	m.t.Helper()
	if got := a.PinPathRefused(target); got != want {
		m.t.Errorf("PinPathRefused(%s) = %v, want %v", target, got, want)
	}
}

func (m *pinMachine) mkdirs(paths ...string) {
	m.t.Helper()
	for _, path := range paths {
		if err := os.MkdirAll(path, 0o755); err != nil {
			m.t.Fatal(err)
		}
	}
}

// Issue #119: PinPathRefused normalizes the target and also checks it against the resolved home's spelling, so a `..`
// segment or another spelling of the home cannot bypass the containment check.
func TestPinPathRefusedNormalizesDotdotAndChecksResolvedHomeSpelling(t *testing.T) {
	m := newPinMachine(t)
	pinDir, binary := py.Str(m.lit.Value("LOOMATIC_PYTHON_DIR")), "python"+m.pin
	// Case A: a `..` segment reaching a symlinked install_dir.
	home := filepath.Join(m.base, "home-pin-refused-dotdot-dir")
	m.mkdirs(filepath.Join(home, ".local/share/other"))
	outside, marker := filepath.Join(m.base, "outside-pin-refused-dotdot-dir"), filepath.Join(m.base, "pin-refused-dotdot-dir.marker")
	m.fakePython(filepath.Join(outside, "cpython-"+m.pin+"-moved/bin", binary), "", m.markerPreamble(marker))
	linkAt(t, outside, filepath.Join(home, pinDir))
	target := home + "/.local/share/other/../loomatic/python/cpython-" + m.pin + "-moved/bin/" + binary
	m.refused(m.pinApp(home), target, true)
	linkAt(t, target, filepath.Join(home, hconfig.HookPython))
	m.unsafeFallback("dotdot HOOK_PYTHON through symlinked install dir", home, marker, filepath.Join(home, pinDir), pythonRun{}, true, true)
	// Case B: a `..` segment reaching an escaping candidate link inside a real install_dir.
	home = filepath.Join(m.base, "home-pin-refused-dotdot-cand")
	m.mkdirs(filepath.Join(home, pinDir), filepath.Join(home, "other"))
	outside, marker = filepath.Join(m.base, "outside-pin-refused-dotdot-cand"), filepath.Join(m.base, "pin-refused-dotdot-cand.marker")
	m.fakePython(filepath.Join(outside, "bin", binary), "", m.markerPreamble(marker))
	linkAt(t, outside, filepath.Join(home, pinDir, "cpython-"+m.pin+"-escape"))
	target = home + "/other/../" + pinDir + "/cpython-" + m.pin + "-escape/bin/" + binary
	m.refused(m.pinApp(home), target, true)
	linkAt(t, target, filepath.Join(home, hconfig.HookPython))
	m.unsafeFallback("dotdot HOOK_PYTHON through escaping candidate", home, marker, filepath.Join(home, pinDir),
		pythonRun{extra: []string{"UV_PYTHON_DOWNLOADS=never"}}, false, true)
	// Case C: another spelling of the home (a linked alias; the target spelled through the real home) reaching a
	// symlinked install_dir.
	realC := filepath.Join(m.base, "home-pin-refused-real-dir")
	m.mkdirs(filepath.Join(realC, ".local/share/loomatic"))
	aliasC := filepath.Join(m.base, "home-pin-refused-alias-dir")
	linkAt(t, realC, aliasC)
	outside, marker = filepath.Join(m.base, "outside-pin-refused-alias-dir"), filepath.Join(m.base, "pin-refused-alias-dir.marker")
	m.fakePython(filepath.Join(outside, "cpython-"+m.pin+"-moved/bin", binary), "", m.markerPreamble(marker))
	linkAt(t, outside, filepath.Join(realC, pinDir))
	target = filepath.Join(realC, pinDir, "cpython-"+m.pin+"-moved/bin", binary)
	appC := m.pinApp(aliasC)
	m.refused(appC, target, true)
	linkAt(t, target, filepath.Join(aliasC, hconfig.HookPython))
	m.unsafeFallback("resolved home spelling through symlinked install dir", aliasC, marker, filepath.Join(realC, pinDir), pythonRun{}, true, true)
	// Case D: the resolved home spelling with `..` reaching an escaping candidate link.
	realD := filepath.Join(m.base, "home-pin-refused-real-cand")
	m.mkdirs(filepath.Join(realD, pinDir), filepath.Join(realD, "other"))
	aliasD := filepath.Join(m.base, "home-pin-refused-alias-cand")
	linkAt(t, realD, aliasD)
	outside, marker = filepath.Join(m.base, "outside-pin-refused-alias-cand"), filepath.Join(m.base, "pin-refused-alias-cand.marker")
	m.fakePython(filepath.Join(outside, "bin", binary), "", m.markerPreamble(marker))
	linkAt(t, outside, filepath.Join(realD, pinDir, "cpython-"+m.pin+"-escape"))
	target = realD + "/other/../" + pinDir + "/cpython-" + m.pin + "-escape/bin/" + binary
	appD := m.pinApp(aliasD)
	m.refused(appD, target, true)
	linkAt(t, target, filepath.Join(aliasD, hconfig.HookPython))
	m.unsafeFallback("resolved home spelling with dotdot through escaping candidate", aliasD, marker, filepath.Join(realD, pinDir),
		pythonRun{extra: []string{"UV_PYTHON_DOWNLOADS=never"}}, false, true)
	// Case E: safe controls: a valid target inside the real install_dir (any spelling) and one outside the pin dir.
	realPython := m.fakePython(filepath.Join(realD, pinDir, "cpython-"+m.pin+"-ok/bin", binary), "", "")
	external := m.fakePython(filepath.Join(m.base, "external-system-python"), "", "")
	m.refused(appD, filepath.Join(aliasD, pinDir, "cpython-"+m.pin+"-ok/bin", binary), false)
	m.refused(appD, realPython, false)
	m.refused(appD, realD+"/other/../"+pinDir+"/cpython-"+m.pin+"-ok/bin/"+binary, false)
	m.refused(appD, external, false)
	m.refused(appC, external, false)
}

func (m *pinMachine) isExecutableFile(path string) {
	m.t.Helper()
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		m.t.Fatalf("%s is no executable file", path)
	}
}

// A trailing `..` after a link (or a leading and a trailing one) must not slip past PinPathRefused and run an outside
// wrapper during the fallback.
func TestPinPathRefusedBlocksDotdotEscapingThroughLinks(t *testing.T) {
	m := newPinMachine(t)
	pinDir, binary := py.Str(m.lit.Value("LOOMATIC_PYTHON_DIR")), "python"+m.pin
	// Case A: a trailing `..` after a symlinked PINNED_PYTHON_DIR.
	home := filepath.Join(m.base, "home-dotdot-after-link-dir")
	outside, marker := filepath.Join(m.base, "outside-dotdot-after-link-dir"), filepath.Join(m.base, "dotdot-after-link-dir.marker")
	m.mkdirs(filepath.Join(outside, "a"))
	m.fakePython(filepath.Join(outside, "wrapper"), "", m.markerPreamble(marker))
	linkAt(t, filepath.Join(outside, "a"), filepath.Join(home, pinDir))
	target := home + "/" + pinDir + "/../wrapper"
	m.isExecutableFile(target)
	m.refused(m.pinApp(home), target, true)
	linkAt(t, target, filepath.Join(home, hconfig.HookPython))
	m.unsafeFallback("trailing-dotdot HOOK_PYTHON through symlinked install dir", home, marker, filepath.Join(home, pinDir), pythonRun{}, true, true)
	// Case B: a trailing `..` after an escaping candidate link inside a real PINNED_PYTHON_DIR.
	home = filepath.Join(m.base, "home-dotdot-after-link-cand")
	m.mkdirs(filepath.Join(home, pinDir))
	outside, marker = filepath.Join(m.base, "outside-dotdot-after-link-cand"), filepath.Join(m.base, "dotdot-after-link-cand.marker")
	m.mkdirs(filepath.Join(outside, "a/b"))
	m.fakePython(filepath.Join(outside, "wrapper"), "", m.markerPreamble(marker))
	linkAt(t, filepath.Join(outside, "a/b"), filepath.Join(home, pinDir, "cpython-"+m.pin+"-esc"))
	target = home + "/" + pinDir + "/cpython-" + m.pin + "-esc/../../wrapper"
	m.isExecutableFile(target)
	m.refused(m.pinApp(home), target, true)
	linkAt(t, target, filepath.Join(home, hconfig.HookPython))
	m.unsafeFallback("trailing-dotdot HOOK_PYTHON through escaping candidate", home, marker, filepath.Join(home, pinDir),
		pythonRun{extra: []string{"UV_PYTHON_DOWNLOADS=never"}}, false, true)
	// Case C: a trailing `..` through a symlinked ancestor of PINNED_PYTHON_DIR.
	home = filepath.Join(m.base, "home-dotdot-after-link-anc")
	outside, marker = filepath.Join(m.base, "outside-dotdot-after-link-anc"), filepath.Join(m.base, "dotdot-after-link-anc.marker")
	m.mkdirs(filepath.Join(outside, "a/python"))
	m.fakePython(filepath.Join(outside, "a/wrapper"), "", m.markerPreamble(marker))
	linkAt(t, filepath.Join(outside, "a"), filepath.Join(home, ".local/share/loomatic"))
	target = home + "/" + pinDir + "/../wrapper"
	m.isExecutableFile(target)
	m.refused(m.pinApp(home), target, true)
	linkAt(t, target, filepath.Join(home, hconfig.HookPython))
	m.unsafeFallback("trailing-dotdot HOOK_PYTHON through symlinked ancestor dir", home, marker, filepath.Join(home, ".local/share/loomatic"),
		pythonRun{}, true, true)
	// Case D: a leading and a trailing `..` (the direct home, its linked alias, and an escaping candidate link).
	realHome := filepath.Join(m.base, "home-dotdot-both-real")
	m.mkdirs(filepath.Join(realHome, "other"), filepath.Join(realHome, ".local/share/loomatic"))
	alias := filepath.Join(m.base, "home-dotdot-both-alias")
	linkAt(t, realHome, alias)
	outside, marker = filepath.Join(m.base, "outside-dotdot-both"), filepath.Join(m.base, "dotdot-both.marker")
	m.mkdirs(filepath.Join(outside, "a"))
	m.fakePython(filepath.Join(outside, "wrapper"), "", m.markerPreamble(marker))
	linkAt(t, filepath.Join(outside, "a"), filepath.Join(realHome, pinDir))
	target = realHome + "/other/../" + pinDir + "/../wrapper"
	m.isExecutableFile(target)
	m.refused(m.pinApp(realHome), target, true)
	m.refused(m.pinApp(alias), target, true)
	candidateHome := filepath.Join(m.base, "home-dotdot-both-cand")
	m.mkdirs(filepath.Join(candidateHome, "other"), filepath.Join(candidateHome, pinDir), filepath.Join(outside, "a/b"))
	linkAt(t, filepath.Join(outside, "a/b"), filepath.Join(candidateHome, pinDir, "cpython-"+m.pin+"-esc"))
	candidateTarget := candidateHome + "/other/../" + pinDir + "/cpython-" + m.pin + "-esc/../../wrapper"
	m.isExecutableFile(candidateTarget)
	m.refused(m.pinApp(candidateHome), candidateTarget, true)
	linkAt(t, target, filepath.Join(alias, hconfig.HookPython))
	m.unsafeFallback("leading+trailing-dotdot HOOK_PYTHON through symlinked install dir", alias, marker, filepath.Join(realHome, pinDir),
		pythonRun{}, true, true)
	// Case E: safe controls: uv's internal minor->patch candidate link, an internal `..` staying inside a real
	// install_dir, and an external interpreter with `..` outside install_dir.
	home = filepath.Join(m.base, "home-dotdot-safe")
	realCandidate := filepath.Join(home, pinDir, "cpython-"+m.pin+".10-real")
	m.mkdirs(filepath.Join(realCandidate, "lib"), filepath.Join(m.base, "safe-other"))
	m.fakePython(filepath.Join(realCandidate, "bin", binary), "", "")
	uvAlias := filepath.Join(home, pinDir, "cpython-"+m.pin+"-alias")
	linkAt(t, realCandidate, uvAlias)
	m.fakePython(filepath.Join(m.base, "safe-external-python"), "", "")
	safe := m.pinApp(home)
	m.refused(safe, filepath.Join(uvAlias, "bin", binary), false)
	m.refused(safe, realCandidate+"/lib/../bin/"+binary, false)
	m.refused(safe, m.base+"/safe-other/../safe-external-python", false)
}

func doubleSlash(path string) string { return "//" + strings.TrimLeft(path, "/") }

// A POSIX `//` spelling must be refused like its single-slash spelling and never run during the fallback (the samefile
// check of unsafeFallback rules out keeping the `//` target, an outside wrapper).
func TestPinPathRefusedTreatsPosixDoubleSlashLikeSingleSlash(t *testing.T) {
	m := newPinMachine(t)
	pinDir, binary := py.Str(m.lit.Value("LOOMATIC_PYTHON_DIR")), "python"+m.pin
	// Case A: `//` through a symlinked PINNED_PYTHON_DIR.
	home := filepath.Join(m.base, "home-dblslash-dir")
	outside, marker := filepath.Join(m.base, "outside-dblslash-dir"), filepath.Join(m.base, "dblslash-dir.marker")
	m.fakePython(filepath.Join(outside, "cpython-"+m.pin+"-moved/bin", binary), "", m.markerPreamble(marker))
	linkAt(t, outside, filepath.Join(home, pinDir))
	target := doubleSlash(filepath.Join(home, pinDir, "cpython-"+m.pin+"-moved/bin", binary))
	m.isExecutableFile(target)
	m.refused(m.pinApp(home), target, true)
	linkAt(t, target, filepath.Join(home, hconfig.HookPython))
	m.unsafeFallback("double-slash HOOK_PYTHON through symlinked install dir", home, marker, filepath.Join(home, pinDir), pythonRun{}, true, true)
	// Case B: `//` through an escaping candidate link inside a real PINNED_PYTHON_DIR.
	home = filepath.Join(m.base, "home-dblslash-cand")
	m.mkdirs(filepath.Join(home, pinDir))
	outside, marker = filepath.Join(m.base, "outside-dblslash-cand"), filepath.Join(m.base, "dblslash-cand.marker")
	m.fakePython(filepath.Join(outside, "bin", binary), "", m.markerPreamble(marker))
	linkAt(t, outside, filepath.Join(home, pinDir, "cpython-"+m.pin+"-esc"))
	target = doubleSlash(filepath.Join(home, pinDir, "cpython-"+m.pin+"-esc/bin", binary))
	m.isExecutableFile(target)
	m.refused(m.pinApp(home), target, true)
	linkAt(t, target, filepath.Join(home, hconfig.HookPython))
	m.unsafeFallback("double-slash HOOK_PYTHON through escaping candidate", home, marker, filepath.Join(home, pinDir),
		pythonRun{extra: []string{"UV_PYTHON_DOWNLOADS=never"}}, false, true)
	// Case C: `//` with the resolved home spelling and a leading and a trailing `..`.
	realHome := filepath.Join(m.base, "home-dblslash-combo-real")
	m.mkdirs(filepath.Join(realHome, "other"), filepath.Join(realHome, ".local/share/loomatic"))
	alias := filepath.Join(m.base, "home-dblslash-combo-alias")
	linkAt(t, realHome, alias)
	outside, marker = filepath.Join(m.base, "outside-dblslash-combo"), filepath.Join(m.base, "dblslash-combo.marker")
	m.mkdirs(filepath.Join(outside, "a"))
	m.fakePython(filepath.Join(outside, "wrapper"), "", m.markerPreamble(marker))
	linkAt(t, filepath.Join(outside, "a"), filepath.Join(realHome, pinDir))
	target = doubleSlash(realHome + "/other/../" + pinDir + "/../wrapper")
	m.isExecutableFile(target)
	m.refused(m.pinApp(alias), target, true)
	linkAt(t, target, filepath.Join(alias, hconfig.HookPython))
	m.unsafeFallback("double-slash + dotdot HOOK_PYTHON through symlinked install dir", alias, marker, filepath.Join(realHome, pinDir),
		pythonRun{}, true, true)
	// Case D: safe controls: `//` to a legitimate interpreter inside the real install_dir or outside it.
	home = filepath.Join(m.base, "home-dblslash-safe")
	realPython := m.fakePython(filepath.Join(home, pinDir, "cpython-"+m.pin+"-ok/bin", binary), "", "")
	external := m.fakePython(filepath.Join(m.base, "dblslash-external-python"), "", "")
	safe := m.pinApp(home)
	m.refused(safe, doubleSlash(realPython), false)
	m.refused(safe, doubleSlash(external), false)
}

// satisfiesRequiresPython evaluates a comma-separated PEP 440 requires-python specifier (the comparison operators;
// `.*` wildcards) against major.minor.
func satisfiesRequiresPython(t *testing.T, version [2]int, specifier string) bool {
	t.Helper()
	clause := regexp.MustCompile(`^(==|!=|<=|>=|~=|===|<|>)\s*(\d+(?:\.\d+)*)(\.\*)?$`)
	compare := func(a, b []int) int {
		for index := range 3 {
			if a[index] != b[index] {
				return a[index] - b[index]
			}
		}
		return 0
	}
	have := []int{version[0], version[1], 0}
	any := false
	for _, raw := range strings.Split(specifier, ",") {
		text := strings.TrimSpace(raw)
		if text == "" {
			continue
		}
		any = true
		match := clause.FindStringSubmatch(text)
		if match == nil {
			t.Fatalf("unsupported requires-python clause %q", text)
		}
		var target []int
		for _, part := range strings.Split(match[2], ".") {
			number, _ := strconv.Atoi(part)
			target = append(target, number)
		}
		padded := append(slices.Clone(target), 0, 0)[:3]
		prefix := slices.Equal(have[:min(len(target), 3)], target[:min(len(target), 3)])
		if match[3] != "" {
			if (match[1] == "==" && !prefix) || (match[1] == "!=" && prefix) {
				return false
			}
			continue
		}
		order := compare(have, padded)
		switch match[1] {
		case ">=":
			if order < 0 {
				return false
			}
		case "<=":
			if order > 0 {
				return false
			}
		case ">":
			if order <= 0 {
				return false
			}
		case "<":
			if order >= 0 {
				return false
			}
		case "==", "===":
			if !prefix {
				return false
			}
		case "!=":
			if prefix {
				return false
			}
		case "~=":
			upper := []int{target[0] + 1, 0, 0}
			if len(target) >= 2 {
				upper = append(append(slices.Clone(target[:len(target)-1]), target[len(target)-1]+1), 0)[:3]
			}
			if compare(have, padded) < 0 || compare(have, upper) >= 0 {
				return false
			}
		}
	}
	return any
}

// PinContractTests: `.python-version` holds one `3.<minor>` line, at least hconfig.MinPython and within
// pyproject.toml's requires-python.
func TestPythonVersionFileMatchesPyprojectAndMinPython(t *testing.T) {
	root := checkoutRoot(t)
	path := filepath.Join(root, ".python-version")
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("missing regular pin file %s", path)
	}
	lines := strings.Split(strings.TrimRight(readText(t, path), "\n"), "\n")
	if len(lines) != 1 || !regexp.MustCompile(`^3\.\d+$`).MatchString(strings.TrimSpace(lines[0])) {
		t.Fatalf(".python-version must hold a single `3.<minor>` line, got %q", lines)
	}
	major, minor, _ := strings.Cut(strings.TrimSpace(lines[0]), ".")
	pin := [2]int{pyAtoiPin(major), pyAtoiPin(minor)}
	if pin[0] < hconfig.MinPython[0] || (pin[0] == hconfig.MinPython[0] && pin[1] < hconfig.MinPython[1]) {
		t.Errorf(".python-version %v is older than MinPython %v", pin, hconfig.MinPython)
	}
	project, err := py.LoadsTOML(readText(t, filepath.Join(root, "pyproject.toml")))
	if err != nil {
		t.Fatal(err)
	}
	requires := py.Str(py.Get(project.Value("project"), "requires-python"))
	if !satisfiesRequiresPython(t, pin, requires) {
		t.Errorf(".python-version %d.%d does not satisfy requires-python=%q", pin[0], pin[1], requires)
	}
}

func pyAtoiPin(text string) int {
	number, _ := strconv.Atoi(text)
	return number
}

// InstallEnvTests (#304 N2, #320): the environment the installs run in (HOME the test home) resolves the pinned Go under
// the test home's mise data, not under a caller's MISE_DATA_DIR.
func TestAnInheritedMiseDataDirDoesNotMoveTheTestHomesPinnedGo(t *testing.T) {
	m := newPinMachine(t)
	inherited := filepath.Join(m.base, "inherited-mise")
	t.Setenv("MISE_DATA_DIR", inherited)
	t.Setenv("MISE_CACHE_DIR", inherited)
	env := m.env(pythonRun{})
	for _, entry := range env {
		if strings.HasPrefix(entry, "MISE_") {
			t.Errorf("the install environment carries %s", entry)
		}
	}
	repo, err := fixture.FixtureRepo() // its installer/mise.toml pins the go (this suite's own fixture has no mise.toml)
	if err != nil {
		t.Fatal(err)
	}
	data, err := app.LoadManifest(filepath.Join(repo, "installer/manifest.toml"))
	if err != nil {
		t.Fatal(err)
	}
	a, err := app.New(repo, m.home, data, true, app.Deps{Environ: env, Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}})
	if err != nil {
		t.Fatal(err)
	}
	goPath, err := a.MiseGo()
	if err != nil || !inside(goPath, filepath.Join(m.home, ".local/share/mise/installs/go")) {
		t.Errorf("the pinned Go resolves to %s (%v)", goPath, err)
	}
}
