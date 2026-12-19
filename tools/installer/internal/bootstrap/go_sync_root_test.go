package bootstrap

// test_go_sync_root.py: the go sync root (#303/#304), a component's Go command built with the pinned Go into the home.
// A fixture repository gains a tiny Go main package (tools/hello/cmd/hello, with a go.mod) and an opt-in component,
// gohello, whose go sync root builds it into ~/.local/bin/hello beside a plain file root. The installs run in process
// (Parse and Run) against a fake mise first on PATH (every MISE_* directory temporary): its `install --locked go`
// lays out a fake go that records its arguments, working directory and environment, or links the machine's real Go
// toolchain so the command is really built and run. A go on PATH that fails is never the one used.

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/app"
	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
	"github.com/whirmill/loomatic/tools/installer/internal/gobuild"
	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
	"github.com/whirmill/loomatic/tools/installer/internal/manifest"
	"github.com/whirmill/loomatic/tools/installer/internal/pkglists"
	"github.com/whirmill/loomatic/tools/installer/internal/platforms"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/skills"
)

const goHelloComponent = `
[components.gohello]
kind = "sync"
label = "Go hello (a test fixture)"
installed_marker = "~/.local/state/loomatic/gohello.installed"
description = "A fixture component with a Go command."
consequences = ["Builds ~/.local/bin/hello with the pinned Go."]
targets = ["~/.local/bin/hello", "~/.local/share/hello/README"]

[[components.gohello.sync_roots]]
type = "go"
source = "tools/hello/cmd/hello"
target = "~/.local/bin/hello"

[[components.gohello.sync_roots]]
type = "file"
source = "tools/hello/README"
target = "~/.local/share/hello/README"
`

const goKeyComponent = `
[components.gokey]
kind = "dependencies"
label = "The go key alone (a test fixture)"
installed_marker = "~/.local/state/loomatic/gokey.installed"
description = "A fixture component naming the go key, with no Go command of its own (as agent-shell)."
consequences = ["Installs the pinned Go."]
packages = { brew = ["mise"], distro = ["mise"], mise = ["go"] }
targets = ["~/.local/state/loomatic/gokey.installed"]
`

const helloMain = "package main\n\nimport \"fmt\"\n\nfunc main() { fmt.Println(\"hello from go\") }\n"

const fakeGo = `#!/bin/sh
if [ "$1" = mod ]; then
  printf 'go-mod %s proxy=%s flags=%s\n' "$*" "${GOPROXY-unset}" "${GOFLAGS-unset}" >> "$FAKE_LOG"
  if [ "${GOPROXY-}" = off ] && [ -n "$FAKE_MODULES_MISSING" ]; then exit 1; fi
  if [ "${GOPROXY-}" != off ] && [ -n "$FAKE_DOWNLOAD_FAILS" ]; then exit 1; fi
  exit 0
fi
printf 'go-args %s\n' "$*" >> "$FAKE_LOG"
printf 'go-cwd %s\n' "$PWD" >> "$FAKE_LOG"
printf 'go-env %s|%s|%s|%s|%s|%s|%s|%s|%s\n' "${GOTOOLCHAIN-unset}" "${GOFLAGS-unset}" "${GOWORK-unset}" \
  "${CGO_ENABLED-unset}" "${GOENV-unset}" "${GOPROXY-unset}" "${GOOS-unset}" "${GOROOT-unset}" "${CGO_CFLAGS-unset}" \
  >> "$FAKE_LOG"
printf 'go-cache %s %s\n' "${GOCACHE-unset}" "${GOMODCACHE-unset}" >> "$FAKE_LOG"
out=""
while [ $# -gt 0 ]; do
  if [ "$1" = "-o" ]; then out="$2"; shift; fi
  shift
done
[ -n "$out" ] || exit 2
printf '%s\n' "${FAKE_BUILD-fake binary}" > "$out"
`

const fakeMiseTemplate = `#!/bin/sh
printf 'mise %s\n' "$*" >> "$FAKE_LOG"
if [ "$1" = install ]; then
  for key in "$@"; do
    [ "$key" = go ] || continue
    dir="$MISE_DATA_DIR/installs/go/{pin}"
    mkdir -p "$MISE_DATA_DIR/installs/go"
    if [ -n "$FAKE_GOROOT" ]; then ln -s "$FAKE_GOROOT" "$dir"; continue; fi
    mkdir -p "$dir/bin" && cat "$FAKE_GO_SOURCE" > "$dir/bin/go" && chmod 755 "$dir/bin/go"
  done
fi
exit 0
`

const pathGo = "#!/bin/sh\nprintf 'path-go %s\\n' \"$*\" >> \"$FAKE_LOG\"\nexit 9\n"

var (
	systemTools = []string{"sh", "bash", "env", "cat", "mkdir", "chmod", "ln", "git", "ls", "tr", "basename"}
	miseDirs    = []string{"MISE_DATA_DIR", "MISE_CACHE_DIR", "MISE_STATE_DIR", "MISE_CONFIG_DIR"}
)

type goMachine struct {
	root, repo, home, bin, log, fakeGo, path, goroot, pin string
}

func newGoMachine(t *testing.T) *goMachine {
	raw, _ := os.MkdirTemp("", "go-sync-root-")
	t.Cleanup(func() { os.RemoveAll(raw) })
	root, _ := filepath.EvalSymlinks(raw)
	repo, err := fixture.CopyFixtureRepo(filepath.Join(root, "repo"))
	if err != nil {
		t.Fatal(err)
	}
	m := &goMachine{root: root, repo: repo, home: filepath.Join(root, "home"), bin: filepath.Join(root, "bin"),
		log: filepath.Join(root, "calls.log"), fakeGo: filepath.Join(root, "fake-go")}
	tools, _ := py.LoadsTOML(readText(t, filepath.Join(repo, "installer/mise.toml")))
	m.pin = py.Str(py.GetOr(py.Dict(py.GetOr(tools, "tools", py.NewObject())), "go", ""))
	m.addComponent(t, goHelloComponent)
	writeText(t, filepath.Join(repo, "go.mod"), "module github.com/whirmill/loomatic\n\ngo 1.21\n")
	writeText(t, filepath.Join(repo, "tools/hello/cmd/hello/main.go"), helloMain)
	writeText(t, filepath.Join(repo, "tools/hello/README"), "hello\n")
	os.MkdirAll(m.home, 0o777)
	os.MkdirAll(m.bin, 0o777)
	writeText(t, m.log, "")
	toolDir := filepath.Join(root, "tools")
	os.MkdirAll(toolDir, 0o777)
	for _, tool := range systemTools {
		found, err := exec.LookPath(tool)
		if err != nil {
			t.Fatalf("%s is not on PATH: these tests need it", tool)
		}
		os.Symlink(found, filepath.Join(toolDir, tool))
	}
	writeText(t, m.fakeGo, fakeGo)
	for name, body := range map[string]string{"mise": strings.ReplaceAll(fakeMiseTemplate, "{pin}", m.pin), "go": pathGo} {
		writeText(t, filepath.Join(m.bin, name), body)
		os.Chmod(filepath.Join(m.bin, name), 0o755)
	}
	m.path = m.bin + ":" + toolDir
	return m
}

func readText(t *testing.T, path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func (m *goMachine) target() string { return filepath.Join(m.home, ".local/bin/hello") }

func (m *goMachine) addComponent(t *testing.T, text string) {
	path := filepath.Join(m.repo, "installer/manifest.toml")
	writeText(t, path, readText(t, path)+text)
}

func (m *goMachine) env(extra ...string) []string {
	env := []string{"PATH=" + m.path, "HOME=" + m.home, "FAKE_LOG=" + m.log, "GOCACHE=" + filepath.Join(m.root, "go-build-cache"),
		"GOMODCACHE=" + filepath.Join(m.root, "go-mod-cache"), "FAKE_GO_SOURCE=" + m.fakeGo, "FAKE_GOROOT=" + m.goroot}
	for _, name := range miseDirs {
		env = append(env, name+"="+filepath.Join(m.root, "mise", strings.ToLower(name)))
	}
	return append(env, extra...)
}

func linuxPacman() platforms.Platform {
	return platforms.Platform{Key: "linux", InstallerPriority: []string{"pacman"}}
}

// install runs `install --yes --home H --components C --dependencies none ARGV...`; a refusal or an OS error is
// exit 1 with its line, as installer/sync.py reports it.
func (m *goMachine) install(t *testing.T, components string, argv []string, extra ...string) (int, string) {
	t.Helper()
	if components == "" {
		components = "gohello"
	}
	var out bytes.Buffer
	platform := linuxPacman()
	deps := Deps{Root: m.repo, App: app.Deps{Environ: m.env(extra...), Stdout: &out, Stderr: &out, Platform: &platform}}
	args, code, ok := Parse(append([]string{"install", "--yes", "--home", m.home, "--components", components,
		"--dependencies", "none"}, argv...), deps)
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

func (m *goMachine) calls(t *testing.T, prefix string) []string {
	var out []string
	for _, line := range strings.Split(readText(t, m.log), "\n") {
		if strings.HasPrefix(line, prefix) {
			out = append(out, line)
		}
	}
	return out
}

func (m *goMachine) recorded(t *testing.T) []string {
	data, err := os.ReadFile(filepath.Join(m.home, ".local/state/loomatic/installed.json"))
	if err != nil {
		return nil
	}
	value, _ := py.Loads(string(data))
	names, _ := py.StringList(py.GetOr(py.Dict(value), "components", []any{}))
	return names
}

func (m *goMachine) backups(t *testing.T) []string {
	var out []string
	_ = filepath.WalkDir(m.home, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Name() == "hello" && path != m.target() && entry.Type().IsRegular() && strings.Contains(path, "backups") {
			out = append(out, readText(t, path))
		}
		return nil
	})
	return out
}

func (m *goMachine) manifest(t *testing.T) *py.Object {
	data, err := app.LoadManifest(filepath.Join(m.repo, "installer/manifest.toml"))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func tail(text string) string { return text[max(0, len(text)-3000):] }

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

func isRegularFile(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

func TestAnExplicitInstallBuildsTheCommandWithThePinnedGoIntoTheHome(t *testing.T) {
	m := newGoMachine(t)
	// A caller's Go settings must not change what is built or fetched: they are dropped and the build's own set.
	code, output := m.install(t, "", nil, "GOOS=plan9", "GOROOT=/nonexistent", "GOFLAGS=-mod=mod", "CGO_CFLAGS=-O0",
		"GOPROXY=https://example.invalid", "GOSUMDB=off")
	if code != 0 {
		t.Fatal(tail(output))
	}
	if got := m.calls(t, "mise "); !reflect.DeepEqual(got, []string{"mise install --locked go"}) || exists(filepath.Join(m.home, ".local/bin/go")) ||
		!strings.Contains(output, "go: the pinned Go builds the selected Go commands; not linked into") {
		t.Fatalf("%v\n%s", got, tail(output))
	}
	if len(m.calls(t, "path-go")) > 0 || !reflect.DeepEqual(m.calls(t, "go-mod "), []string{"go-mod mod download proxy=unset flags=-mod=readonly"}) {
		t.Fatalf("%v %v", m.calls(t, "path-go"), m.calls(t, "go-mod "))
	}
	args := m.calls(t, "go-args ")
	if len(args) != 1 {
		t.Fatalf("%v", args)
	}
	words := strings.Fields(args[0])[1:]
	if !reflect.DeepEqual(words[:4], []string{"build", "-trimpath", "-buildvcs=false", "-o"}) ||
		!reflect.DeepEqual(words[5:], []string{"./tools/hello/cmd/hello"}) {
		t.Fatalf("%v", words)
	}
	staging := words[4]
	if filepath.Base(staging) != "hello" || strings.HasPrefix(staging, m.home+"/") || exists(staging) {
		t.Fatalf("staging %s", staging)
	}
	if !reflect.DeepEqual(m.calls(t, "go-cwd "), []string{"go-cwd " + m.repo}) ||
		!reflect.DeepEqual(m.calls(t, "go-env "), []string{"go-env local|-mod=readonly|off|0|off|off|unset|unset|unset"}) ||
		!reflect.DeepEqual(m.calls(t, "go-cache "), []string{"go-cache " + filepath.Join(m.root, "go-build-cache") + " " +
			filepath.Join(m.root, "go-mod-cache")}) {
		t.Fatalf("%v %v %v", m.calls(t, "go-cwd "), m.calls(t, "go-env "), m.calls(t, "go-cache "))
	}
	info, err := os.Lstat(m.target())
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o755 || readText(t, m.target()) != "fake binary\n" ||
		readText(t, filepath.Join(m.home, ".local/share/hello/README")) != "hello\n" ||
		!exists(filepath.Join(m.home, ".local/state/loomatic/gohello.installed")) {
		t.Fatal("the command, the README or the marker")
	}
}

func TestAnUnchangedCommandIsLeftAsItIsAndAnotherFileThereMovesToTheBackup(t *testing.T) {
	m := newGoMachine(t)
	if code, output := m.install(t, "", nil); code != 0 {
		t.Fatal(tail(output))
	}
	before, _ := os.Stat(m.target())
	// The configuration-only sync builds it too; the same bytes are not rewritten.
	code, output := m.install(t, "", []string{"--skip-dependency-install"})
	if code != 0 || len(m.calls(t, "go-args ")) != 2 ||
		!reflect.DeepEqual(m.calls(t, "go-mod ")[1:], []string{"go-mod mod download proxy=off flags=-mod=readonly"}) ||
		!strings.Contains(output, m.target()+" is current (built from ./tools/hello/cmd/hello)") {
		t.Fatalf("%v\n%s", m.calls(t, "go-mod "), tail(output))
	}
	after, _ := os.Stat(m.target())
	if after.Sys().(*syscall.Stat_t).Ino != before.Sys().(*syscall.Stat_t).Ino || !after.ModTime().Equal(before.ModTime()) ||
		len(m.backups(t)) > 0 {
		t.Fatal("rewritten")
	}
	writeText(t, m.target(), "the user's own hello\n")
	code, output = m.install(t, "", []string{"--skip-dependency-install"}, "FAKE_BUILD=rebuilt binary")
	if code != 0 || readText(t, m.target()) != "rebuilt binary\n" || !reflect.DeepEqual(m.backups(t), []string{"the user's own hello\n"}) {
		t.Fatalf("%v\n%s", m.backups(t), tail(output))
	}
}

// goLines is output's lines naming component and containing marker (the Python's [line for line in ... if ...]).
func goLines(output, component, marker string) []string {
	var lines []string
	for _, line := range strings.Split(output, "\n") {
		if strings.Contains(line, component) && strings.Contains(line, marker) {
			lines = append(lines, line)
		}
	}
	return lines
}

// Owner decision (#308): the component's other files sync, marked and recorded as otherwise; only its Go commands are
// skipped, one line naming the explicit install, and a former command stays in place.
func TestTheConfigurationOnlySyncWithoutThePinnedGoSkipsOnlyTheGoCommandsWithOneLine(t *testing.T) {
	m := newGoMachine(t)
	writeText(t, m.target(), "the former hello\n")
	code, output := m.install(t, "", []string{"--skip-dependency-install"})
	if code != 0 { // the other skipped package steps' convention: a line, and the run goes on
		t.Fatal(tail(output))
	}
	lines := goLines(output, "gohello", "Go")
	goPath := filepath.Join(m.root, "mise/mise_data_dir/installs/go", m.pin, "bin/go")
	if !reflect.DeepEqual(lines, []string{"[bootstrap] Configuration only: gohello: its Go commands hello not built: they " +
		"build with the pinned Go " + m.pin + " (installer/mise.toml), which is not at " + goPath + "; an explicit install " +
		"puts it there: installer/sync.py install --yes --components gohello"}) {
		t.Fatalf("%q\n%s", lines, tail(output))
	}
	if readText(t, filepath.Join(m.home, ".local/share/hello/README")) != "hello\n" ||
		!exists(filepath.Join(m.home, ".local/state/loomatic/gohello.installed")) || !slices.Contains(m.recorded(t), "gohello") {
		t.Fatal("the component's other files were not synced, marked and recorded")
	}
	if readText(t, m.target()) != "the former hello\n" || len(m.backups(t)) > 0 {
		t.Fatal("the former command was not left in place")
	}
	// No go ran (neither mise's nor the PATH's).
	if len(m.calls(t, "go-")) > 0 || len(m.calls(t, "path-go")) > 0 || len(m.calls(t, "mise ")) > 0 {
		t.Fatal("a go ran")
	}
}

func TestTheConfigurationOnlySyncWithoutTheModulesInTheCacheSkipsOnlyTheGoCommands(t *testing.T) {
	m := newGoMachine(t)
	if code, output := m.install(t, "", nil); code != 0 || !isRegularFile(m.target()) {
		t.Fatal(tail(output))
	}
	os.Remove(filepath.Join(m.home, ".local/share/hello/README"))
	code, output := m.install(t, "", []string{"--skip-dependency-install"}, "FAKE_MODULES_MISSING=1", "FAKE_BUILD=rebuilt")
	lines := goLines(output, "gohello", "Go")
	if code != 0 || !reflect.DeepEqual(lines, []string{"[bootstrap] Configuration only: gohello: its Go commands hello not " +
		"built: the Go modules go.sum pins are not all in the module cache, and this sync downloads nothing; an explicit " +
		"install downloads them: installer/sync.py install --yes --components gohello"}) {
		t.Fatalf("%q\n%s", lines, tail(output))
	}
	// The former build stays; the component's file syncs again.
	if !reflect.DeepEqual(m.calls(t, "go-mod ")[1:], []string{"go-mod mod download proxy=off flags=-mod=readonly"}) ||
		len(m.calls(t, "go-args ")) != 1 || readText(t, m.target()) != "fake binary\n" {
		t.Fatal("built without the modules, or the former build was not kept")
	}
	if readText(t, filepath.Join(m.home, ".local/share/hello/README")) != "hello\n" {
		t.Fatal("the component's file was not synced again")
	}
}

func TestAGoDryRunBuildsNothing(t *testing.T) {
	m := newGoMachine(t)
	code, output := m.install(t, "", []string{"--dry-run"})
	if code != 0 || !strings.Contains(output, "Would build "+m.target()+" from ./tools/hello/cmd/hello with the pinned Go") ||
		len(m.calls(t, "go-")) > 0 || exists(m.target()) {
		t.Fatal(tail(output))
	}
}

// goToolchain is the GOROOT of the machine's go when it builds the fixture's go 1.21 module, else "".
func goToolchain() string {
	goPath, err := exec.LookPath("go")
	if err != nil {
		return ""
	}
	command := exec.Command(goPath, "env", "GOROOT", "GOVERSION")
	command.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "GOTOOLCHAIN=local", "GOENV=off"}
	output, err := command.Output()
	lines := strings.Fields(string(output))
	if err != nil || len(lines) != 2 || !exists(filepath.Join(lines[0], "bin/go")) {
		return ""
	}
	parts := strings.Split(strings.TrimPrefix(lines[1], "go"), ".")
	if len(parts) < 2 || parts[0] != "1" {
		return ""
	}
	minor := 0
	for _, digit := range parts[1] {
		if digit < '0' || digit > '9' {
			return ""
		}
		minor = minor*10 + int(digit-'0')
	}
	if minor < 21 {
		return ""
	}
	return lines[0]
}

func TestTheCommandIsReallyBuiltAndRuns(t *testing.T) {
	goroot := goToolchain()
	if goroot == "" {
		t.Skip("no Go 1.21+ toolchain on this machine to stand in for the pinned one")
	}
	m := newGoMachine(t)
	m.goroot = goroot
	code, output := m.install(t, "", nil)
	if code != 0 || len(m.calls(t, "path-go")) > 0 || !isRegularFile(m.target()) {
		t.Fatal(tail(output))
	}
	run, err := exec.Command(m.target()).Output()
	if err != nil || string(run) != "hello from go\n" {
		t.Fatalf("%q %v", run, err)
	}
	// -trimpath and -buildvcs=false: the same build twice is the same file, left as it is.
	if code, output := m.install(t, "", []string{"--skip-dependency-install"}); code != 0 ||
		!strings.Contains(output, m.target()+" is current (built from ./tools/hello/cmd/hello)") {
		t.Fatal(tail(output))
	}
}

func TestTheManifestRefusesAGoSyncRootOfAnotherShape(t *testing.T) {
	m := newGoMachine(t)
	for _, item := range []struct {
		root *py.Object
		kind string
	}{
		{py.NewObject("type", "go", "source", "tools/hello/hello", "target", "~/.local/bin/hello"), "sync"},
		{py.NewObject("type", "go", "source", "tools/hello/cmd/hello", "target", "/usr/local/bin/hello"), "sync"},
		{py.NewObject("type", "go", "source", "tools/hello/cmd/hello", "target", "~/../hello"), "sync"},
		{py.NewObject("type", "go", "source", "tools/hello/cmd/hello", "target", "~/.local/bin/hello", "backup", true), "sync"},
		{py.NewObject("type", "go", "source", "tools/hello/hello", "target", "~/.local/bin/hello"), "dependencies"},
		{py.NewObject("type", "go", "source", "tools/hello/cmd/hello", "target", "/usr/local/bin/hello"), "sync_worktrunk"},
	} {
		manifestData := m.manifest(t)
		if issues := manifest.Validate(manifestData); len(issues) > 0 {
			t.Fatalf("%q", issues)
		}
		component := py.Dict(py.Dict(manifestData.Value("components")).Value("gohello"))
		component.Set("kind", item.kind)
		component.Set("sync_roots", []any{item.root})
		if item.kind == "dependencies" {
			component.Set("packages", py.NewObject("mise", []any{"node"}))
		}
		if !slices.ContainsFunc(manifest.Validate(manifestData), func(issue string) bool {
			return strings.Contains(issue, "a go sync root builds source tools/<unit>/cmd/<binary>")
		}) {
			t.Fatalf("%s accepted", py.Repr(item.root))
		}
	}
}

// The Go port's PR B (#308): a dependencies component's commands (agent-shell's focused-checks, browser-debug's
// browser-session) and a custom kind's (worktrunk's wt-hydrate) are go sync roots; any other sync root of theirs would
// be ignored by their sync, so the manifest refuses it.
func TestAComponentOfAnotherKindMayHaveGoSyncRootsAndOnlyThem(t *testing.T) {
	m := newGoMachine(t)
	for _, kind := range []string{"dependencies", "sync_worktrunk"} {
		manifestData := m.manifest(t)
		component := py.Dict(py.Dict(manifestData.Value("components")).Value("gohello"))
		component.Set("kind", kind)
		component.Set("packages", py.NewObject("mise", []any{"node"}))
		component.Set("sync_roots", slices.Clone(py.Iter(component.Value("sync_roots"))[:1]))
		if issues := manifest.Validate(manifestData); len(issues) > 0 {
			t.Fatalf("%s: %q", kind, issues)
		}
		component.Set("sync_roots", append(py.Iter(component.Value("sync_roots")),
			py.NewObject("type", "file", "source", "tools/hello/README", "target", "~/README")))
		if !slices.ContainsFunc(manifest.Validate(manifestData), func(issue string) bool {
			return strings.Contains(issue, "components.gohello.sync_roots: a "+kind+" component has only go sync roots")
		}) {
			t.Fatalf("%s: a file sync root accepted", kind)
		}
	}
}

func TestAGoSyncRootImpliesTheGoKeyOnlyWhereItApplies(t *testing.T) {
	m := newGoMachine(t)
	manifestData := m.manifest(t)
	lists := pkglists.Load(m.repo)
	if problems := pkglists.Problems(lists, manifestData); len(problems) > 0 {
		t.Fatalf("%q", problems)
	}
	mise := func(platform string) []string {
		return pkglists.Selection(lists, manifestData, []string{"gohello"}, platform)["mise"]
	}
	if !reflect.DeepEqual(mise("linux"), []string{"go"}) {
		t.Fatal(mise("linux"))
	}
	py.Dict(py.Iter(py.Dict(py.Dict(manifestData.Value("components")).Value("gohello")).Value("sync_roots"))[0]).Set("platform", "darwin")
	if len(mise("linux")) > 0 || !reflect.DeepEqual(mise("darwin"), []string{"go"}) {
		t.Fatal(mise("linux"), mise("darwin"))
	}
}

func TestGoIsClaimedByTheToolbeltAndByWhoeverNamesAGoKey(t *testing.T) {
	m := newGoMachine(t)
	manifestData := m.manifest(t)
	lists := pkglists.Load(m.repo)
	if !slices.Contains(pkglists.CoreTools, "go") {
		t.Fatal("go is no core tool")
	}
	miseOf := func(name string) *py.Object {
		return py.Dict(py.Dict(py.Dict(manifestData.Value("components")).Value(name)).Value("packages"))
	}
	for _, name := range []string{"agent-shell", "lsp-extra"} {
		keys, _ := py.StringList(miseOf(name).Value("mise"))
		if !slices.Contains(keys, "go") {
			t.Fatal(name)
		}
	}
	drop := func(name string) {
		keys, _ := py.StringList(miseOf(name).Value("mise"))
		miseOf(name).Set("mise", py.Strings(slices.DeleteFunc(keys, func(key string) bool { return key == "go" })))
	}
	drop("lsp-extra")
	if !slices.Contains(pkglists.Problems(lists, manifestData), "components.lsp-extra.packages.mise names go: keys without go, "+
		"which builds them and mise installs first") {
		t.Fatalf("%q", pkglists.Problems(lists, manifestData))
	}
	drop("agent-shell")
	if !slices.Contains(pkglists.Problems(lists, manifestData), "mise list entry go belongs to no component's packages") {
		t.Fatalf("%q", pkglists.Problems(lists, manifestData))
	}
}

func TestTheBuilderRefusesAPackageThatIsNoUnitsCommand(t *testing.T) {
	base := t.TempDir()
	for _, pkg := range []string{"tools/hello", "./tools/hello/cmd/hello", "tools/hello/cmd/hello/../x", "internal/cli"} {
		_, err := gobuild.BuildBinary(filepath.Join(base, "go"), base, pkg, filepath.Join(base, "out"), nil, nil)
		var refused *gobuild.Error
		if !errors.As(err, &refused) || !strings.Contains(err.Error(), "not a Go command package") {
			t.Fatalf("%s: %v", pkg, err)
		}
	}
}

func TestAnExplicitInstallNamingOnlyTheGoKeyDownloadsTheModules(t *testing.T) {
	m := newGoMachine(t)
	m.addComponent(t, goKeyComponent)
	if code, output := m.install(t, "gokey", nil); code != 0 {
		t.Fatal(tail(output))
	}
	var lines []string
	for _, line := range strings.Split(readText(t, m.log), "\n") {
		if strings.HasPrefix(line, "mise ") || strings.HasPrefix(line, "go-") {
			lines = append(lines, line)
		}
	}
	if !reflect.DeepEqual(lines, []string{"mise install --locked go", "go-mod mod download proxy=unset flags=-mod=readonly"}) {
		t.Fatalf("%q", lines)
	}
	if code, output := m.install(t, "gokey", []string{"--skip-dependency-install"}); code != 0 || len(m.calls(t, "go-mod ")) != 1 {
		t.Fatal(tail(output))
	}
}

func TestAFailedModuleDownloadStopsTheExplicitInstallBeforeAnyConfiguration(t *testing.T) {
	m := newGoMachine(t)
	code, output := m.install(t, "", nil, "FAKE_DOWNLOAD_FAILS=1")
	if code != 1 || !strings.Contains(output, "bootstrap error: Command failed (1):") || !strings.Contains(output, " mod download") ||
		strings.Contains(output, "The install did not finish") {
		t.Fatal(tail(output))
	}
	if info, err := os.Lstat(filepath.Join(m.home, ".local/lib/loomatic/python3")); err == nil && info.Mode()&os.ModeSymlink != 0 {
		t.Fatal("the hooks' Python was recorded")
	}
	if exists(m.target()) || exists(filepath.Join(m.home, ".local/share/hello")) || len(m.calls(t, "go-args ")) > 0 || len(m.recorded(t)) > 0 {
		t.Fatal("configuration written")
	}
}

// A component that is nothing but its Go commands (GoOnly, as discord) has nothing else to sync: without its Go it is
// stopped whole, and a home that did not have it does not record it (#320).
func TestAComponentThatIsOnlyGoCommandsIsStoppedAndNotRecordedWhereTheHomeDidNotHaveIt(t *testing.T) {
	m := newGoMachine(t)
	manifestPath := filepath.Join(m.repo, "installer/manifest.toml")
	readme := "\n[[components.gohello.sync_roots]]\ntype = \"file\"\nsource = \"tools/hello/README\"\n" +
		"target = \"~/.local/share/hello/README\"\n"
	if strings.Count(readText(t, manifestPath), readme) != 1 {
		t.Fatal("the README root is not in the fixture manifest once")
	}
	writeText(t, manifestPath, strings.Replace(readText(t, manifestPath), readme, "", 1))
	if code, output := m.install(t, "", []string{"--skip-dependency-install"}); code != 0 ||
		!strings.Contains(output, "Configuration only: gohello not synced: its Go commands build with the pinned Go") ||
		slices.Contains(m.recorded(t), "gohello") || exists(filepath.Join(m.home, ".local/state/loomatic/gohello.installed")) {
		t.Fatal(tail(output))
	}
	// One the home has stays recorded while a sync cannot build it (its last build stays in place).
	if code, output := m.install(t, "", nil); code != 0 || !slices.Contains(m.recorded(t), "gohello") {
		t.Fatal(tail(output))
	}
	os.RemoveAll(filepath.Join(m.root, "mise/mise_data_dir/installs/go"))
	if code, output := m.install(t, "", []string{"--skip-dependency-install"}); code != 0 || !strings.Contains(output, "gohello not synced") ||
		!slices.Contains(m.recorded(t), "gohello") || !isRegularFile(m.target()) {
		t.Fatal(tail(output))
	}
}

// InstallGoBinary checks GoReady itself: on the configuration-only sync, modules missing from the cache or no pinned Go
// skip the component's Go commands with its one line (once per run), build nothing and report false; the component
// itself is not stopped (it has other files: not GoOnly).
func TestACustomKindsGoCommandCannotSkipTheReadinessCheck(t *testing.T) {
	m := newGoMachine(t)
	if code, output := m.install(t, "", nil); code != 0 {
		t.Fatal(tail(output))
	}
	os.Remove(m.target())
	builds := len(m.calls(t, "go-args "))
	calls := func(extra ...string) ([]bool, map[string]bool, []string) {
		var out bytes.Buffer
		platform := linuxPacman()
		a, err := app.New(m.repo, m.home, m.manifest(t), false, app.Deps{Environ: m.env(extra...), Stdout: &out, Stderr: &out,
			Platform: &platform})
		if err != nil {
			t.Fatal(err)
		}
		a.SkipDependencyInstall = true
		var results []bool
		for range 2 {
			built, err := a.InstallGoBinary("gohello", "tools/hello/cmd/hello", m.target())
			if err != nil {
				t.Fatal(err)
			}
			results = append(results, built)
		}
		return results, a.StoppedComponents, goLines(out.String(), "gohello", "not built")
	}
	results, stopped, lines := calls("FAKE_MODULES_MISSING=1")
	if !reflect.DeepEqual(results, []bool{false, false}) || len(stopped) != 0 ||
		!reflect.DeepEqual(lines, []string{"[bootstrap] Configuration only: gohello: its Go commands hello not built: the Go " +
			"modules go.sum pins are not all in the module cache, and this sync downloads nothing; an explicit install " +
			"downloads them: installer/sync.py install --yes --components gohello"}) {
		t.Fatalf("%v %v %q", results, stopped, lines)
	}
	os.RemoveAll(filepath.Join(m.root, "mise/mise_data_dir/installs/go"))
	results, stopped, lines = calls()
	if !reflect.DeepEqual(results, []bool{false, false}) || len(stopped) != 0 ||
		!reflect.DeepEqual(lines, []string{"[bootstrap] Configuration only: gohello: its Go commands hello not built: they " +
			"build with the pinned Go " + m.pin + " (installer/mise.toml), which is not at " +
			filepath.Join(m.root, "mise/mise_data_dir/installs/go", m.pin, "bin/go") + "; an explicit install puts it there: " +
			"installer/sync.py install --yes --components gohello"}) {
		t.Fatalf("%v %v %q", results, stopped, lines)
	}
	if len(m.calls(t, "go-args ")) != builds || len(m.calls(t, "path-go")) > 0 || exists(m.target()) {
		t.Fatal("built without readiness")
	}
}

func TestASameBytesCommandThatIsNotExecutableIsReplaced(t *testing.T) {
	m := newGoMachine(t)
	if code, output := m.install(t, "", nil); code != 0 {
		t.Fatal(tail(output))
	}
	os.Chmod(m.target(), 0o644)
	code, output := m.install(t, "", []string{"--skip-dependency-install"})
	info, _ := os.Stat(m.target())
	if code != 0 || strings.Contains(output, m.target()+" is current") || info.Mode().Perm() != 0o755 || readText(t, m.target()) != "fake binary\n" {
		t.Fatal(tail(output))
	}
}

func TestAGoSyncRootImpliesMiseFromThePlatformsSystemList(t *testing.T) {
	m := newGoMachine(t)
	manifestData := m.manifest(t)
	lists := pkglists.Load(m.repo)
	check := func(platform string, want map[string][]string) {
		t.Helper()
		got := pkglists.Selection(lists, manifestData, []string{"gohello"}, platform)
		for key, value := range want {
			if !slices.Equal(got[key], value) && (len(got[key]) > 0 || len(value) > 0) {
				t.Fatalf("%s: %v", platform, got)
			}
		}
		if len(got) != len(want) {
			t.Fatalf("%s: %v", platform, got)
		}
	}
	check("linux", map[string][]string{"brew": {}, "distro": {"mise"}, "mise": {"go"}, "uv": {}})
	check("darwin", map[string][]string{"brew": {"mise"}, "distro": {}, "mise": {"go"}, "uv": {}})
	py.Dict(py.Iter(py.Dict(py.Dict(manifestData.Value("components")).Value("gohello")).Value("sync_roots"))[0]).Set("platform", "darwin")
	check("linux", map[string][]string{"brew": {}, "distro": {}, "mise": {}, "uv": {}})
}

// A dependencies component with a go sync root (as agent-shell's focused-checks and browser-debug's browser-session).
const goToolComponent = `
[components.gotool]
kind = "dependencies"
label = "A Go command of a dependencies component (a test fixture)"
installed_marker = "~/.local/state/loomatic/gotool.installed"
description = "A fixture dependencies component whose only file is a Go command."
consequences = ["Installs the pinned Go and builds ~/.local/bin/gotool."]
packages = { brew = ["mise"], distro = ["mise"], mise = ["go"] }
targets = ["~/.local/bin/gotool", "~/.local/state/loomatic/gotool.installed"]

[[components.gotool.sync_roots]]
type = "go"
source = "tools/hello/cmd/hello"
target = "~/.local/bin/gotool"
`

// #308: its packages install only on the explicit install, its Go command on every sync (code arrives with every
// merge); a home without the component gets nothing of it from a configuration-only sync, not even a line about Go.
func TestADependenciesComponentsGoCommandIsBuiltOnEverySyncWhereTheHomeHasIt(t *testing.T) {
	m := newGoMachine(t)
	m.addComponent(t, goToolComponent)
	target, marker := filepath.Join(m.home, ".local/bin/gotool"), filepath.Join(m.home, ".local/state/loomatic/gotool.installed")
	code, output := m.install(t, "gotool", []string{"--skip-dependency-install"})
	if code != 0 || !strings.Contains(output, "gotool syncs no files; its packages are skipped on a configuration-only run") ||
		strings.Contains(output, "gotool not synced") || len(m.calls(t, "go-")) > 0 {
		t.Fatal(tail(output))
	}
	if exists(target) || exists(marker) || slices.Contains(m.recorded(t), "gotool") {
		t.Fatal("a configuration-only sync gave a home without the component something of it")
	}
	if code, output := m.install(t, "gotool", nil); code != 0 || readText(t, target) != "fake binary\n" || !exists(marker) ||
		!slices.Contains(m.recorded(t), "gotool") {
		t.Fatal(tail(output))
	}
	code, output = m.install(t, "gotool", []string{"--skip-dependency-install"}, "FAKE_BUILD=rebuilt binary")
	if code != 0 || !strings.Contains(output, "gotool builds only its Go commands; its packages are skipped on a configuration-only run") ||
		readText(t, target) != "rebuilt binary\n" {
		t.Fatal(tail(output))
	}
	// Without the pinned Go, the home keeps its last build and the component stays marked and recorded.
	os.RemoveAll(filepath.Join(m.root, "mise/mise_data_dir/installs/go"))
	os.Remove(marker)
	code, output = m.install(t, "gotool", []string{"--skip-dependency-install"})
	if code != 0 || !strings.Contains(output, "Configuration only: gotool: its Go commands gotool not built: they build with the pinned Go") ||
		readText(t, target) != "rebuilt binary\n" || !slices.Contains(m.recorded(t), "gotool") {
		t.Fatal(tail(output))
	}
}

// A custom kind's go sync root (#308): the worktrunk component syncs its managed files, then builds wt-hydrate; the
// former Python launcher there moves to the run's backup. Without the pinned Go, its files still sync and it is
// recorded (owner decision): only wt-hydrate is skipped, the former launcher left in place.
func TestWorktrunksWtHydrateIsItsGoSyncRootsBuildAndTheFormerLauncherMovesToTheBackup(t *testing.T) {
	m := newGoMachine(t)
	hydrate, config := filepath.Join(m.home, ".local/bin/wt-hydrate"), filepath.Join(m.home, ".config/worktrunk/config.toml")
	// The fake mise links no wt: the component's own package (Worktrunk) is not under test here.
	manifestPath := filepath.Join(m.repo, "installer/manifest.toml")
	packages := `packages = { mise = ["aqua:max-sixty/worktrunk"], brew = ["mise"], distro = ["mise"] }`
	if strings.Count(readText(t, manifestPath), packages) != 1 {
		t.Fatal("worktrunk's packages are not in the fixture manifest once")
	}
	writeText(t, manifestPath, strings.Replace(readText(t, manifestPath), packages, `packages = { distro = ["mise"] }`, 1))
	former := "#!/usr/bin/env python3\n# the former wt-hydrate launcher\n"
	writeText(t, hydrate, former)
	code, output := m.install(t, "worktrunk", []string{"--skip-dependency-install"})
	if code != 0 {
		t.Fatal(tail(output))
	}
	if lines := goLines(output, "worktrunk", "not built"); !reflect.DeepEqual(lines, []string{"[bootstrap] Configuration only: " +
		"worktrunk: its Go commands wt-hydrate not built: they build with the pinned Go " + m.pin + " (installer/mise.toml), " +
		"which is not at " + filepath.Join(m.root, "mise/mise_data_dir/installs/go", m.pin, "bin/go") + "; an explicit install " +
		"puts it there: installer/sync.py install --yes --components worktrunk"}) {
		t.Fatalf("%q\n%s", lines, tail(output))
	}
	if readText(t, hydrate) != former || !isRegularFile(config) || !slices.Contains(m.recorded(t), "worktrunk") {
		t.Fatal(tail(output))
	}
	code, output = m.install(t, "worktrunk", nil)
	if code != 0 || readText(t, hydrate) != "fake binary\n" || !isRegularFile(hydrate) || !isRegularFile(config) {
		t.Fatal(tail(output))
	}
	if info, _ := os.Stat(hydrate); info.Mode().Perm() != 0o755 {
		t.Fatalf("wt-hydrate mode %o", info.Mode().Perm())
	}
	var args []string
	for _, line := range m.calls(t, "go-args ") {
		if strings.Contains(line, "wt-hydrate") {
			args = append(args, line)
		}
	}
	if len(args) != 1 || !strings.HasSuffix(args[0], " ./tools/helpers/cmd/wt-hydrate") {
		t.Fatalf("go-args %q", args)
	}
	var backups []string
	_ = filepath.WalkDir(m.home, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Name() == "wt-hydrate" && strings.Contains(path, "backups") {
			backups = append(backups, readText(t, path))
		}
		return nil
	})
	if !reflect.DeepEqual(backups, []string{former}) || !slices.Contains(m.recorded(t), "worktrunk") {
		t.Fatalf("backups %q", backups)
	}
}

// #307: the git component builds ~/.local/bin/forge-task (the forge-pr-workflow skill's command and the remote
// post-merge watchdog) beside git-ff-default. Without the pinned Go, its configuration and scripts still sync and it is
// recorded (owner decision, #308): only forge-task is skipped, a former file left in place.
func TestTheGitComponentsForgeTaskIsItsGoSyncRootsBuildAndItsOtherFilesSyncWithoutGo(t *testing.T) {
	m := newGoMachine(t)
	forge, gitconfig := filepath.Join(m.home, ".local/bin/forge-task"), filepath.Join(m.home, ".gitconfig")
	// The component's own package (git, a distro one) is not under test here: a pacman that has every package.
	writeText(t, filepath.Join(m.bin, "pacman"), "#!/bin/sh\nexit 0\n")
	if err := os.Chmod(filepath.Join(m.bin, "pacman"), 0o755); err != nil {
		t.Fatal(err)
	}
	former := "#!/bin/sh\n# a former forge-task\n"
	writeText(t, forge, former)
	code, output := m.install(t, "git", []string{"--skip-dependency-install"})
	if code != 0 {
		t.Fatal(tail(output))
	}
	if lines := goLines(output, "git:", "not built"); !reflect.DeepEqual(lines, []string{"[bootstrap] Configuration only: " +
		"git: its Go commands loomux, git-ff-default, forge-task not built: they build with the pinned Go " + m.pin +
		" (installer/mise.toml), " +
		"which is not at " + filepath.Join(m.root, "mise/mise_data_dir/installs/go", m.pin, "bin/go") + "; an explicit install " +
		"puts it there: installer/sync.py install --yes --components git"}) {
		t.Fatalf("%q\n%s", lines, tail(output))
	}
	if readText(t, forge) != former || !slices.Contains(m.recorded(t), "git") ||
		readText(t, gitconfig) != readText(t, filepath.Join(m.repo, "dotfiles/git/.gitconfig")) {
		t.Fatal(tail(output))
	}
	if !isRegularFile(filepath.Join(m.home, ".local/bin/agent-aware-ssh-sign")) {
		t.Fatal(tail(output))
	}
	if _, err := os.Lstat(filepath.Join(m.home, ".local/bin/git-ff-default")); err == nil {
		t.Fatal("git-ff-default linked without its binary") // #310: a link to loomux, made only once it is built
	}
	// The explicit install brings the pinned Go (the git component's implied go key) and builds forge-task.
	code, output = m.install(t, "git", nil)
	if code != 0 || readText(t, forge) != "fake binary\n" || !isRegularFile(forge) {
		t.Fatal(tail(output))
	}
	if calls := m.calls(t, "mise install --locked"); !reflect.DeepEqual(calls, []string{"mise install --locked go"}) {
		t.Fatalf("mise %q", calls)
	}
	if info, _ := os.Stat(forge); info.Mode().Perm() != 0o755 {
		t.Fatalf("forge-task mode %o", info.Mode().Perm())
	}
	var args []string
	for _, line := range m.calls(t, "go-args ") {
		if strings.Contains(line, "forge-task") {
			args = append(args, line)
		}
	}
	if len(args) != 1 || !strings.HasSuffix(args[0], " ./tools/forge/cmd/forge-task") {
		t.Fatalf("go-args %q", args)
	}
	if link, err := os.Readlink(filepath.Join(m.home, ".local/bin/git-ff-default")); err != nil || link != "loomux" {
		t.Fatalf("git-ff-default -> %q %v", link, err)
	}
	var backups []string
	_ = filepath.WalkDir(m.home, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Name() == "forge-task" && strings.Contains(path, "backups") {
			backups = append(backups, readText(t, path))
		}
		return nil
	})
	if !reflect.DeepEqual(backups, []string{former}) {
		t.Fatalf("backups %q", backups)
	}
	// Every later sync rebuilds it (code arrives with every merge).
	code, output = m.install(t, "git", []string{"--skip-dependency-install"}, "FAKE_BUILD=rebuilt binary")
	if code != 0 || readText(t, forge) != "rebuilt binary\n" || !slices.Contains(m.recorded(t), "git") {
		t.Fatal(tail(output))
	}
}

const linkedComponent = `
[components.golinked]
kind = "sync"
label = "Go hello under several names (a test fixture)"
installed_marker = "~/.local/state/loomatic/golinked.installed"
description = "A fixture component with a multi-call Go command."
consequences = ["Builds ~/.local/bin/hello with the pinned Go and links hi and hey to it."]
targets = ["~/.local/bin/hello", "~/.local/bin/hi", "~/.local/bin/hey"]

[[components.golinked.sync_roots]]
type = "go"
source = "tools/hello/cmd/hello"
target = "~/.local/bin/hello"
links = ["~/.local/bin/hi", "~/.local/bin/hey"]

[[components.golinked.sync_roots]]
type = "file"
source = "tools/hello/README"
target = "~/.local/share/hello/README"
`

// test_go_sync_root.py::test_a_go_sync_roots_links_are_managed_symlinks_made_only_once_its_binary_is_built (#310, the
// coordinator's decision for loomux): a go sync root builds one binary and links its other command names to it, managed;
// without the pinned Go nothing is built or linked (the former commands stay, no link ever dangles).
func TestAGoSyncRootsLinksAreManagedSymlinksMadeOnlyOnceItsBinaryIsBuilt(t *testing.T) {
	m := newGoMachine(t)
	m.addComponent(t, linkedComponent)
	bin := filepath.Join(m.home, ".local/bin")
	former := map[string]string{"hi": "#!/bin/sh\n# the former hi launcher\n", "hey": "#!/bin/sh\n# the former hey launcher\n"}
	for name, text := range former {
		writeText(t, filepath.Join(bin, name), text)
	}
	code, output := m.install(t, "golinked", []string{"--skip-dependency-install"})
	if code != 0 {
		t.Fatal(tail(output))
	}
	var skipped []string
	for _, line := range strings.Split(output, "\n") {
		if strings.Contains(line, "not synced") || strings.Contains(line, "not built") {
			skipped = append(skipped, line)
		}
	}
	if !reflect.DeepEqual(skipped, []string{"[bootstrap] Configuration only: golinked: its Go commands hello, hi, hey " +
		"not built: they build with the pinned Go " + m.pin + " (installer/mise.toml), which is not at " +
		filepath.Join(m.root, "mise/mise_data_dir/installs/go", m.pin, "bin/go") + "; an explicit install puts it there: " +
		"installer/sync.py install --yes --components golinked"}) {
		t.Fatalf("%q", skipped)
	}
	// Its other files sync (like the mux component's): only the binary and its links wait for the Go.
	if _, err := os.Stat(filepath.Join(m.home, ".local/share/hello/README")); err != nil {
		t.Fatal(err)
	}
	for name, text := range former {
		if path := filepath.Join(bin, name); readText(t, path) != text || isLinkPath(path) {
			t.Fatalf("%s changed without its binary", name)
		}
	}
	if _, err := os.Lstat(filepath.Join(bin, "hello")); err == nil {
		t.Fatal("hello built without the pinned Go")
	}
	code, output = m.install(t, "golinked", nil)
	if code != 0 || len(m.calls(t, "go-args ")) != 1 || readText(t, filepath.Join(bin, "hello")) != "fake binary\n" ||
		isLinkPath(filepath.Join(bin, "hello")) {
		t.Fatal(tail(output))
	}
	for name := range former {
		if link, err := os.Readlink(filepath.Join(bin, name)); err != nil || link != "hello" ||
			!strings.Contains(output, "Linking "+filepath.Join(bin, name)+" to hello") {
			t.Fatalf("%s -> %q %v\n%s", name, link, err, tail(output))
		}
	}
	backups := map[string]string{}
	_ = filepath.WalkDir(m.home, func(path string, entry fs.DirEntry, err error) error {
		if _, named := former[entry.Name()]; err == nil && named && strings.Contains(path, "backups") {
			backups[entry.Name()] = readText(t, path)
		}
		return nil
	})
	if !reflect.DeepEqual(backups, former) {
		t.Fatalf("backups %q", backups)
	}
	// A repeat leaves the correct links alone; a link elsewhere is replaced and backed up as the link it was.
	os.Remove(filepath.Join(bin, "hey"))
	if err := os.Symlink("/elsewhere/hey", filepath.Join(bin, "hey")); err != nil {
		t.Fatal(err)
	}
	code, output = m.install(t, "golinked", []string{"--skip-dependency-install"})
	if link, _ := os.Readlink(filepath.Join(bin, "hey")); code != 0 || link != "hello" ||
		!strings.Contains(output, filepath.Join(bin, "hi")+" is current (a link to hello)") {
		t.Fatal(tail(output))
	}
	var kept []string
	_ = filepath.WalkDir(m.home, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Name() == "hey" && strings.Contains(path, "backups") {
			if link, err := os.Readlink(path); err == nil {
				kept = append(kept, link)
			}
		}
		return nil
	})
	if !reflect.DeepEqual(kept, []string{"/elsewhere/hey"}) || !slices.Contains(m.recorded(t), "golinked") {
		t.Fatalf("kept %q", kept)
	}
}

func isLinkPath(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

// test_go_sync_root.py::test_a_go_sync_roots_links_must_be_other_names_in_its_targets_directory
func TestAGoSyncRootsLinksMustBeOtherNamesInItsTargetsDirectory(t *testing.T) {
	m := newGoMachine(t)
	for _, links := range []any{[]any{}, "~/.local/bin/hi", []any{"~/.local/share/hi"}, []any{"~/.local/bin/hello"},
		[]any{"~/.local/bin/hi", "~/.local/bin/hi"}, []any{"hi"}, []any{int64(1)}} {
		manifestData := m.manifest(t)
		component := py.Dict(py.Dict(manifestData.Value("components")).Value("gohello"))
		component.Set("sync_roots", []any{py.NewObject("type", "go", "source", "tools/hello/cmd/hello",
			"target", "~/.local/bin/hello", "links", links)})
		if !slices.ContainsFunc(manifest.Validate(manifestData), func(issue string) bool {
			return strings.Contains(issue, "the links of the go sync root '~/.local/bin/hello'")
		}) {
			t.Fatalf("%s accepted", py.Repr(links))
		}
	}
}

// test_go_sync_root.py::test_the_mux_components_loomux_binary_and_its_command_names (#310): the mux component builds
// ~/.local/bin/loomux and links lane, lane-heavy, loomux-job, loomux-service and, for one release, mux, mux-job and
// mux-service to it; the former Python launchers move to the run's backup.
func TestTheMuxComponentsLoomuxBinaryAndItsCommandNames(t *testing.T) {
	m := newGoMachine(t)
	bin := filepath.Join(m.home, ".local/bin")
	names := []string{"lane", "lane-heavy", "loomux-job", "loomux-service", "mux", "mux-job", "mux-service"}
	former := map[string]string{}
	for _, name := range []string{"lane", "lane-heavy", "mux", "mux-job", "mux-service"} {
		former[name] = "#!/usr/bin/env python3\n# the former " + name + " launcher\n"
		writeText(t, filepath.Join(bin, name), former[name])
	}
	if code, output := m.install(t, "mux", []string{"--skip-dependency-install"}); code != 0 {
		t.Fatal(tail(output))
	}
	for name, text := range former {
		if readText(t, filepath.Join(bin, name)) != text {
			t.Fatalf("%s changed without the pinned Go", name)
		}
	}
	for _, name := range []string{"loomux", "loomux-job"} {
		if _, err := os.Lstat(filepath.Join(bin, name)); err == nil {
			t.Fatalf("%s without the pinned Go", name)
		}
	}
	code, output := m.install(t, "mux", nil)
	args := m.calls(t, "go-args ")
	if code != 0 || len(args) != 1 || !strings.HasSuffix(args[0], " ./tools/loomux/cmd/loomux") ||
		readText(t, filepath.Join(bin, "loomux")) != "fake binary\n" {
		t.Fatalf("%q\n%s", args, tail(output))
	}
	for _, name := range names {
		if link, err := os.Readlink(filepath.Join(bin, name)); err != nil || link != "loomux" {
			t.Fatalf("%s -> %q %v", name, link, err)
		}
	}
	backups := map[string]string{}
	_ = filepath.WalkDir(m.home, func(path string, entry fs.DirEntry, err error) error {
		if _, named := former[entry.Name()]; err == nil && named && !entry.IsDir() && strings.Contains(path, "backups") {
			backups[entry.Name()] = readText(t, path)
		}
		return nil
	})
	if !reflect.DeepEqual(backups, former) || !slices.Contains(m.recorded(t), "mux") {
		t.Fatalf("backups %q", backups)
	}
}

// addHelloSkill adds an optional skill, hello, bound to the gohello component (skills/selection.toml); its Claude
// copy's path.
// test_go_sync_root.py::test_the_engram_components_commands_are_its_go_sync_roots_builds_and_the_former_launchers_move_to_the_backup
// (#306): the engram-memory component (a custom kind) syncs its skill copies and hooks, then builds agent-memory, its
// pi-memory alias (the same package) and agent-memory-hook. Without the pinned Go they are skipped with one line and
// the former Python launchers stay; the explicit install brings the Go, builds them and moves those launchers to the
// run's backup.
func TestTheEngramComponentsCommandsAreItsGoSyncRootsBuildsAndTheFormerLaunchersMoveToTheBackup(t *testing.T) {
	m := newGoMachine(t)
	bin := filepath.Join(m.home, ".local/bin")
	former := map[string]string{}
	for _, name := range []string{"agent-memory", "pi-memory"} {
		former[name] = "#!/bin/sh\n# the former " + name + " launcher\n"
		writeText(t, filepath.Join(bin, name), former[name])
	}
	code, output := m.install(t, "engram-memory", []string{"--skip-dependency-install"})
	if code != 0 {
		t.Fatal(tail(output))
	}
	if lines := goLines(output, "engram-memory:", "not built"); !reflect.DeepEqual(lines, []string{
		"[bootstrap] Configuration only: engram-memory: its Go commands agent-memory, pi-memory, agent-memory-hook " +
			"not built: they build with the pinned Go " + m.pin + " (installer/mise.toml), which is not at " +
			filepath.Join(m.root, "mise/mise_data_dir/installs/go", m.pin, "bin/go") + "; an explicit install puts it " +
			"there: installer/sync.py install --yes --components engram-memory"}) {
		t.Fatalf("%q\n%s", lines, tail(output))
	}
	for name, text := range former {
		if readText(t, filepath.Join(bin, name)) != text {
			t.Fatalf("%s replaced", name)
		}
	}
	if exists(filepath.Join(bin, "agent-memory-hook")) || !slices.Contains(m.recorded(t), "engram-memory") ||
		!isRegularFile(filepath.Join(m.home, ".claude/skills/engram-memory/SKILL.md")) {
		t.Fatal(tail(output))
	}
	code, output = m.install(t, "engram-memory", nil)
	if code != 0 {
		t.Fatal(tail(output))
	}
	if calls := m.calls(t, "mise install --locked"); !reflect.DeepEqual(calls, []string{"mise install --locked go"}) {
		t.Fatalf("mise %q", calls)
	}
	for _, name := range []string{"agent-memory", "pi-memory", "agent-memory-hook"} {
		path := filepath.Join(bin, name)
		if info, err := os.Lstat(path); err != nil || readText(t, path) != "fake binary\n" ||
			info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm() != 0o755 {
			t.Fatalf("%s: %v\n%s", name, err, tail(output))
		}
	}
	built := map[string]string{}
	for _, line := range m.calls(t, "go-args ") {
		out := strings.Fields(strings.SplitN(line, " -o ", 2)[1])[0]
		built[filepath.Base(out)] = line[strings.LastIndex(line, " ")+1:]
	}
	if !reflect.DeepEqual(built, map[string]string{"agent-memory": "./tools/engram/cmd/agent-memory",
		"pi-memory": "./tools/engram/cmd/agent-memory", "agent-memory-hook": "./tools/engram/cmd/agent-memory-hook"}) {
		t.Fatalf("built %q", built)
	}
	backups := map[string]string{}
	_ = filepath.WalkDir(m.home, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && strings.HasSuffix(entry.Name(), "-memory") && strings.Contains(path, "backups") {
			backups[entry.Name()] = readText(t, path)
		}
		return nil
	})
	if !reflect.DeepEqual(backups, former) || !slices.Contains(m.recorded(t), "engram-memory") {
		t.Fatalf("backups %q", backups)
	}
}

func (m *goMachine) addHelloSkill(t *testing.T) string {
	t.Helper()
	selection := filepath.Join(m.repo, "skills/selection.toml")
	writeText(t, selection, readText(t, selection)+"\n[optional.hello]\ncomponent = \"gohello\"\nfiles = [\"SKILL.md\"]\n")
	writeText(t, filepath.Join(m.repo, "skills/hello/SKILL.md"),
		"---\nname: hello\ndescription: A fixture skill bound to the gohello component.\n---\n\n# Hello\n")
	return filepath.Join(m.home, ".claude/skills/hello/SKILL.md")
}

// putPinnedGo puts the pinned Go under mise's installs, as an explicit install's package step puts it (the fake mise),
// without an explicit install of gohello: that one would also sync every installed harness its newly enabled skill
// reaches (SkillDependents), and the fake mise cannot install Claude's toolbelt.
func (m *goMachine) putPinnedGo(t *testing.T) {
	t.Helper()
	command := exec.Command(filepath.Join(m.bin, "mise"), "install", "--locked", "go")
	command.Env = m.env()
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
}

// goSkippedRecord is the components the home's install record lists as recorded without their Go commands.
func (m *goMachine) goSkippedRecord(t *testing.T) []string {
	data, err := os.ReadFile(filepath.Join(m.home, ".local/state/loomatic/installed.json"))
	if err != nil {
		return nil
	}
	value, _ := py.Loads(string(data))
	names, _ := py.StringList(py.GetOr(py.Dict(value), "go_skipped", []any{}))
	return names
}

// helloEnabled reports the hello skill is among the home's enabled optional skills.
func (m *goMachine) helloEnabled(t *testing.T) bool {
	enabled, err := skills.EnabledOptional(m.repo, m.home, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return enabled["hello"]
}

// Owner decision (#308): no optional skill without its command. A home that did not have the component gets its files
// and record but not its skill while its Go commands cannot be built; once built, the skill comes, and a later run
// that cannot build them keeps it (the home has the component, and its former command).
func TestAComponentWhoseGoCommandsAreSkippedBringsItsSkillOnlyWhereTheHomeHadIt(t *testing.T) {
	m := newGoMachine(t)
	skill := m.addHelloSkill(t)
	code, output := m.install(t, "claude,gohello", []string{"--skip-dependency-install"})
	if code != 0 || !strings.Contains(output, "Configuration only: gohello: its Go commands hello not built") {
		t.Fatal(tail(output))
	}
	if !isRegularFile(filepath.Join(m.home, ".local/share/hello/README")) || !slices.Contains(m.recorded(t), "gohello") ||
		exists(skill) || !isRegularFile(filepath.Join(m.home, ".claude/skills/implementation/SKILL.md")) {
		t.Fatal(tail(output))
	}
	m.putPinnedGo(t)
	if code, output := m.install(t, "claude,gohello", []string{"--skip-dependency-install"}); code != 0 || !isRegularFile(skill) ||
		readText(t, m.target()) != "fake binary\n" {
		t.Fatal(tail(output))
	}
	os.RemoveAll(filepath.Join(m.root, "mise/mise_data_dir/installs/go"))
	code, output = m.install(t, "claude,gohello", []string{"--skip-dependency-install"})
	if code != 0 || !strings.Contains(output, "Configuration only: gohello: its Go commands hello not built") ||
		!isRegularFile(skill) || readText(t, m.target()) != "fake binary\n" {
		t.Fatal(tail(output))
	}
}

// Review of #322 (M2): the skill of a component whose Go commands were skipped on a home that did not have it stays
// off whatever the order of the components (its sync marks it before a later harness syncs) and on every later run
// that still cannot build them (the record lists it under go_skipped), the harness synced alone included; the run that
// builds its commands brings the skill and clears the entry.
func TestASkippedComponentsSkillStaysOffInEitherOrderAndOnEveryRunUntilItsCommandIsBuilt(t *testing.T) {
	for _, components := range []string{"claude,gohello", "gohello,claude"} {
		t.Run(components, func(t *testing.T) {
			m := newGoMachine(t)
			skill := m.addHelloSkill(t)
			for range 2 {
				code, output := m.install(t, components, []string{"--skip-dependency-install"})
				if code != 0 || !strings.Contains(output, "Configuration only: gohello: its Go commands hello not built") {
					t.Fatal(tail(output))
				}
				if !exists(filepath.Join(m.home, ".local/state/loomatic/gohello.installed")) || !slices.Contains(m.recorded(t), "gohello") ||
					exists(skill) || exists(m.target()) || !isRegularFile(filepath.Join(m.home, ".claude/skills/implementation/SKILL.md")) ||
					m.helloEnabled(t) {
					t.Fatal(tail(output))
				}
			}
			if got := m.goSkippedRecord(t); !slices.Equal(got, []string{"gohello"}) {
				t.Fatalf("go_skipped %q", got)
			}
			if code, output := m.install(t, "claude", []string{"--skip-dependency-install"}); code != 0 || exists(skill) ||
				!slices.Equal(m.goSkippedRecord(t), []string{"gohello"}) {
				t.Fatal(tail(output))
			}
			// An explicit install of gohello alone would bring the skill: it reaches the installed Claude harness.
			platform := linuxPacman()
			var out bytes.Buffer
			a, err := app.New(m.repo, m.home, m.manifest(t), false, app.Deps{Environ: m.env(), Stdout: &out, Stderr: &out,
				Platform: &platform})
			if err != nil {
				t.Fatal(err)
			}
			if dependents, err := a.SkillDependents([]string{"gohello"}, false); err != nil || !slices.Equal(dependents, []string{"claude"}) {
				t.Fatalf("dependents %q %v", dependents, err)
			}
			m.putPinnedGo(t)
			code, output := m.install(t, "gohello", []string{"--skip-dependency-install"}) // builds the command
			if code != 0 || readText(t, m.target()) != "fake binary\n" || len(m.goSkippedRecord(t)) != 0 || !m.helloEnabled(t) {
				t.Fatal(tail(output))
			}
			if code, output := m.install(t, "claude", []string{"--skip-dependency-install"}); code != 0 || !isRegularFile(skill) {
				t.Fatal(tail(output))
			}
		})
	}
}

// Review of #322 (M1): mise is there (nothing pending) but leaves no pinned Go; the explicit install fails before it
// writes any configuration, also on a home that already has the component (whose readiness GoUnready skips). The
// Python's two cases, and a third: the home has the component built (no go_skipped entry), so that only the explicit
// install's own readiness check stands between it and its configuration (in the second case go_skipped lets GoUnready
// decide the readiness first).
func TestAnExplicitInstallWithoutThePinnedGoFailsBeforeAnyConfiguration(t *testing.T) {
	for _, item := range []struct {
		name       string
		had, built bool
	}{{"fresh-home", false, false}, {"home-has-the-component", true, false}, {"home-has-the-component-built", true, true}} {
		had := item.had
		t.Run(item.name, func(t *testing.T) {
			m := newGoMachine(t)
			readme, marker := filepath.Join(m.home, ".local/share/hello/README"), filepath.Join(m.home, ".local/state/loomatic/gohello.installed")
			hookPython := filepath.Join(m.home, ".local/lib/loomatic/python3")
			if had {
				// The hooks' Python link the first sync records (the Python suite's PATH has its interpreter).
				python := hostPython(t)
				saved := hconfig.BootstrapPython
				t.Cleanup(func() { hconfig.BootstrapPython = saved })
				hconfig.BootstrapPython = func(string) string { return python }
				var argv []string
				if !item.built {
					argv = []string{"--skip-dependency-install"}
				}
				code, output := m.install(t, "", argv)
				if code != 0 || !slices.Contains(m.recorded(t), "gohello") || !exists(marker) ||
					slices.Contains(m.goSkippedRecord(t), "gohello") == item.built {
					t.Fatal(tail(output))
				}
				if item.built { // the pinned Go gone again, its build left; the run's calls start afresh
					os.RemoveAll(filepath.Join(m.root, "mise/mise_data_dir/installs/go"))
					os.Remove(m.target())
					writeText(t, m.log, "")
				}
				// What the explicit install would write again first (its configuration starts with the hooks' Python link).
				os.Remove(readme)
				if err := os.Remove(hookPython); err != nil {
					t.Fatal(err)
				}
			}
			record := filepath.Join(m.home, ".local/state/loomatic/installed.json")
			before, _ := os.ReadFile(record)
			writeText(t, filepath.Join(m.bin, "mise"), "#!/bin/sh\nprintf 'mise %s\\n' \"$*\" >> \"$FAKE_LOG\"\nexit 0\n")
			code, output := m.install(t, "", nil)
			goPath := filepath.Join(m.root, "mise/mise_data_dir/installs/go", m.pin, "bin/go")
			if code != 1 || !strings.Contains(output, "bootstrap error: gohello's Go commands need the pinned Go "+m.pin+" at "+goPath+
				": installer/sync.py install --yes --components gohello installs it (mise install --locked)") ||
				strings.Contains(output, "The install did not finish") {
				t.Fatal(tail(output))
			}
			if !slices.ContainsFunc(m.calls(t, "mise "), func(line string) bool {
				return strings.Contains(line, " install ") && slices.Contains(strings.Fields(line), "go")
			}) {
				t.Fatalf("mise %q", m.calls(t, "mise "))
			}
			if exists(readme) || isSymlink(hookPython) || len(m.calls(t, "go-")) > 0 || exists(m.target()) {
				t.Fatal("configuration written or a go ran")
			}
			after, err := os.ReadFile(record)
			if had && !bytes.Equal(after, before) || !had && err == nil {
				t.Fatal("the install record changed")
			}
		})
	}
}

func isSymlink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

// #311 (from #322's re-review): a repin (or a component-listing profile) can drop a go_skipped component from the
// record while its installed marker stays, and the skill selection trusts the marker. The Go installer keeps the
// go_skipped entry while the marker is there, so no skill comes back without its command until a run builds it. The
// Python installer keeps only the recorded components' entries (its latent bug, reported; not in the differential).
func TestAGoSkippedEntryStaysWhileTheMarkerDoesWhenTheRecordDropsTheComponent(t *testing.T) {
	m := newGoMachine(t)
	skill := m.addHelloSkill(t)
	marker := filepath.Join(m.home, ".local/state/loomatic/gohello.installed")
	if code, output := m.install(t, "claude,gohello", []string{"--skip-dependency-install"}); code != 0 ||
		!slices.Equal(m.goSkippedRecord(t), []string{"gohello"}) {
		t.Fatal(tail(output))
	}
	// The repin selects claude alone: the record drops gohello, its marker stays.
	if code, output := m.install(t, "claude", []string{"--skip-dependency-install", "--pin-selection"}); code != 0 ||
		slices.Contains(m.recorded(t), "gohello") || !exists(marker) {
		t.Fatal(tail(output))
	}
	if got := m.goSkippedRecord(t); !slices.Equal(got, []string{"gohello"}) {
		t.Fatalf("go_skipped %q", got)
	}
	if code, output := m.install(t, "claude", []string{"--skip-dependency-install"}); code != 0 || exists(skill) ||
		m.helloEnabled(t) || !slices.Equal(m.goSkippedRecord(t), []string{"gohello"}) {
		t.Fatal(tail(output))
	}
	// A run that builds its command clears the entry, and the skill comes.
	m.putPinnedGo(t)
	if code, output := m.install(t, "gohello", []string{"--skip-dependency-install"}); code != 0 ||
		readText(t, m.target()) != "fake binary\n" || len(m.goSkippedRecord(t)) != 0 || !m.helloEnabled(t) {
		t.Fatal(tail(output))
	}
	if code, output := m.install(t, "claude", []string{"--skip-dependency-install"}); code != 0 || !isRegularFile(skill) {
		t.Fatal(tail(output))
	}
}

// #308: the doctor (the install's preflight) checks every kind's go sync roots for a package directory with *.go, as
// a sync component's: a dependencies or custom component whose Go command package is missing is not ok, and names it.
func TestTheDoctorChecksTheGoSyncRootsOfEveryKind(t *testing.T) {
	m := newGoMachine(t)
	m.addComponent(t, goToolComponent)
	doctor := func(name string) *py.Object {
		t.Helper()
		var out bytes.Buffer
		platform := linuxPacman()
		a, err := app.New(m.repo, m.home, m.manifest(t), false, app.Deps{Environ: m.env(), Stdout: &out, Stderr: &out,
			Platform: &platform})
		if err != nil {
			t.Fatal(err)
		}
		a.SkipDependencyInstall = true
		return py.Dict(py.Dict(a.Doctor([]string{name}, false).Value("components")).Value(name))
	}
	for _, name := range []string{"gotool", "worktrunk"} {
		if entry := doctor(name); entry.Value("ok") != true {
			t.Fatalf("%s: %s", name, py.Repr(entry))
		}
	}
	hello := filepath.Join(m.repo, "tools/hello/cmd/hello/main.go")
	if err := os.Rename(hello, hello+".moved"); err != nil {
		t.Fatal(err)
	}
	if entry := doctor("gotool"); entry.Value("ok") != false ||
		!py.Equal(entry.Value("missing"), []any{filepath.Join(m.repo, "tools/hello/cmd/hello")}) {
		t.Fatalf("gotool: %s", py.Repr(entry))
	}
	hydrate := filepath.Join(m.repo, "tools/helpers/cmd/wt-hydrate")
	if err := os.RemoveAll(hydrate); err != nil {
		t.Fatal(err)
	}
	if entry := doctor("worktrunk"); entry.Value("ok") != false || !slices.Contains(py.Iter(entry.Value("missing")), any(hydrate)) {
		t.Fatalf("worktrunk: %s", py.Repr(entry))
	}
}

// test_go_sync_root.py::test_a_runs_go_directory_the_home_has_stays_until_its_go_command_builds (#310, Herdr's
// plugins): a dir sync root whose files run the component's Go command (runs_go) is left as the home has it while a
// sync cannot build that command; a home without it gets it; the first run that builds the command replaces it.
func TestARunsGoDirectoryTheHomeHasStaysUntilItsGoCommandBuilds(t *testing.T) {
	m := newGoMachine(t)
	m.addComponent(t, "\n[[components.gohello.sync_roots]]\ntype = \"dir\"\nsource = \"tools/hello/plugin\"\n"+
		"target = \"~/.local/share/hello/plugin\"\ndelete = true\nruns_go = true\n")
	writeText(t, filepath.Join(m.repo, "tools/hello/plugin/plugin.toml"), "runs hello\n")
	plugin := filepath.Join(m.home, ".local/share/hello/plugin")
	files := func() map[string]string {
		out := map[string]string{}
		entries, _ := os.ReadDir(plugin)
		for _, entry := range entries {
			out[entry.Name()] = readText(t, filepath.Join(plugin, entry.Name()))
		}
		return out
	}
	if code, output := m.install(t, "", []string{"--skip-dependency-install"}); code != 0 ||
		!reflect.DeepEqual(files(), map[string]string{"plugin.toml": "runs hello\n"}) {
		t.Fatalf("a home without it gets it: %v\n%s", files(), tail(output))
	}
	former := map[string]string{"plugin.toml": "runs the former plugin.py\n", "plugin.py": "# the former plugin\n"}
	for name, text := range former {
		writeText(t, filepath.Join(plugin, name), text)
	}
	code, output := m.install(t, "", []string{"--skip-dependency-install"})
	if code != 0 || !strings.Contains(output, "[bootstrap] "+plugin+" stays as it is: its files run hello, not built\n") ||
		!reflect.DeepEqual(files(), former) {
		t.Fatalf("%v\n%s", files(), tail(output))
	}
	code, output = m.install(t, "", nil)
	if code != 0 || readText(t, m.target()) != "fake binary\n" || strings.Contains(output, "stays as it is") ||
		!reflect.DeepEqual(files(), map[string]string{"plugin.toml": "runs hello\n"}) {
		t.Fatalf("%v\n%s", files(), tail(output))
	}
}

// test_go_sync_root.py::test_the_manifest_refuses_runs_go_elsewhere_than_a_dir_sync_root_of_a_component_with_go
func TestTheManifestRefusesRunsGoElsewhereThanADirSyncRootOfAComponentWithGo(t *testing.T) {
	m := newGoMachine(t)
	refused := func(manifestData *py.Object) bool {
		return slices.ContainsFunc(manifest.Validate(manifestData), func(issue string) bool {
			return strings.Contains(issue, "runs_go = true is a dir sync root's of a component with a go sync root")
		})
	}
	for _, root := range []*py.Object{
		py.NewObject("type", "file", "source", "tools/hello/README", "target", "~/.local/share/hello/README", "runs_go", true),
		py.NewObject("type", "dir", "source", "tools/hello", "target", "~/.local/share/hello", "runs_go", "yes"),
	} {
		manifestData := m.manifest(t)
		component := py.Dict(py.Dict(manifestData.Value("components")).Value("gohello"))
		component.Set("sync_roots", append(py.Iter(component.Value("sync_roots")), root))
		if !refused(manifestData) {
			t.Fatalf("%s accepted", py.Repr(root))
		}
		component.Set("sync_roots", []any{py.NewObject("type", "dir", "source", "tools/hello",
			"target", "~/.local/share/hello", "runs_go", true)})
		if !refused(manifestData) {
			t.Fatal("runs_go without a go sync root accepted")
		}
	}
}
