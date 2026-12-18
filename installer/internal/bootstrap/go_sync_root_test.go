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

	"github.com/whirmill/loomatic/installer/internal/app"
	"github.com/whirmill/loomatic/installer/internal/fixture"
	"github.com/whirmill/loomatic/installer/internal/gobuild"
	"github.com/whirmill/loomatic/installer/internal/manifest"
	"github.com/whirmill/loomatic/installer/internal/pkglists"
	"github.com/whirmill/loomatic/installer/internal/platforms"
	"github.com/whirmill/loomatic/installer/internal/py"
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

func TestTheConfigurationOnlySyncWithoutThePinnedGoStopsTheComponentWithOneLine(t *testing.T) {
	m := newGoMachine(t)
	code, output := m.install(t, "", []string{"--skip-dependency-install"})
	if code != 0 {
		t.Fatal(tail(output))
	}
	var lines []string
	for _, line := range strings.Split(output, "\n") {
		if strings.Contains(line, "gohello not synced") {
			lines = append(lines, line)
		}
	}
	goPath := filepath.Join(m.root, "mise/mise_data_dir/installs/go", m.pin, "bin/go")
	if !reflect.DeepEqual(lines, []string{"[bootstrap] Configuration only: gohello not synced: its Go commands build with the " +
		"pinned Go " + m.pin + " (installer/mise.toml), which is not at " + goPath + "; an explicit install puts it there: " +
		"installer/sync.py install --yes --components gohello"}) {
		t.Fatalf("%q\n%s", lines, tail(output))
	}
	if exists(m.target()) || exists(filepath.Join(m.home, ".local/share/hello")) ||
		exists(filepath.Join(m.home, ".local/state/loomatic/gohello.installed")) ||
		len(m.calls(t, "go-")) > 0 || len(m.calls(t, "path-go")) > 0 || len(m.calls(t, "mise ")) > 0 {
		t.Fatal("something of the component was synced or a go ran")
	}
}

func TestTheConfigurationOnlySyncWithoutTheModulesInTheCacheStopsTheComponent(t *testing.T) {
	m := newGoMachine(t)
	if code, output := m.install(t, "", nil); code != 0 || !isRegularFile(m.target()) {
		t.Fatal(tail(output))
	}
	os.Remove(m.target())
	code, output := m.install(t, "", []string{"--skip-dependency-install"}, "FAKE_MODULES_MISSING=1")
	var lines []string
	for _, line := range strings.Split(output, "\n") {
		if strings.Contains(line, "gohello not synced") {
			lines = append(lines, line)
		}
	}
	if code != 0 || !reflect.DeepEqual(lines, []string{"[bootstrap] Configuration only: gohello not synced: the Go modules go.sum " +
		"pins are not all in the module cache, and this sync downloads nothing; an explicit install downloads them: " +
		"installer/sync.py install --yes --components gohello"}) {
		t.Fatalf("%q\n%s", lines, tail(output))
	}
	if !reflect.DeepEqual(m.calls(t, "go-mod ")[1:], []string{"go-mod mod download proxy=off flags=-mod=readonly"}) ||
		len(m.calls(t, "go-args ")) != 1 || exists(m.target()) {
		t.Fatal("built without the modules")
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
		{py.NewObject("type", "go", "source", "tools/hello/cmd/hello", "target", "~/.local/bin/hello"), "dependencies"},
	} {
		manifestData := m.manifest(t)
		if issues := manifest.Validate(manifestData); len(issues) > 0 {
			t.Fatalf("%q", issues)
		}
		component := py.Dict(py.Dict(manifestData.Value("components")).Value("gohello"))
		component.Set("kind", item.kind)
		py.Iter(component.Value("sync_roots"))[0] = item.root
		if item.kind == "dependencies" {
			component.Set("packages", py.NewObject("mise", []any{"node"}))
		}
		if !slices.ContainsFunc(manifest.Validate(manifestData), func(issue string) bool {
			return strings.Contains(issue, "a go sync root of a sync component builds source tools/<unit>/cmd/<binary>")
		}) {
			t.Fatalf("%s accepted", py.Repr(item.root))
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

func TestAStoppedComponentTheHomeDidNotHaveIsNotRecorded(t *testing.T) {
	m := newGoMachine(t)
	if code, output := m.install(t, "", []string{"--skip-dependency-install"}); code != 0 || !strings.Contains(output, "gohello not synced") ||
		slices.Contains(m.recorded(t), "gohello") {
		t.Fatal(tail(output))
	}
	if code, output := m.install(t, "", nil); code != 0 || !slices.Contains(m.recorded(t), "gohello") {
		t.Fatal(tail(output))
	}
	os.RemoveAll(filepath.Join(m.root, "mise/mise_data_dir/installs/go"))
	if code, output := m.install(t, "", []string{"--skip-dependency-install"}); code != 0 || !strings.Contains(output, "gohello not synced") ||
		!slices.Contains(m.recorded(t), "gohello") || !isRegularFile(m.target()) {
		t.Fatal(tail(output))
	}
}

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
		var lines []string
		for _, line := range strings.Split(out.String(), "\n") {
			if strings.Contains(line, "gohello not synced") {
				lines = append(lines, line)
			}
		}
		return results, a.StoppedComponents, lines
	}
	results, stopped, lines := calls("FAKE_MODULES_MISSING=1")
	if !reflect.DeepEqual(results, []bool{false, false}) || !reflect.DeepEqual(stopped, map[string]bool{"gohello": true}) ||
		!reflect.DeepEqual(lines, []string{"[bootstrap] Configuration only: gohello not synced: the Go modules go.sum pins are not " +
			"all in the module cache, and this sync downloads nothing; an explicit install downloads them: installer/sync.py " +
			"install --yes --components gohello"}) {
		t.Fatalf("%v %v %q", results, stopped, lines)
	}
	os.RemoveAll(filepath.Join(m.root, "mise/mise_data_dir/installs/go"))
	results, stopped, lines = calls()
	if !reflect.DeepEqual(results, []bool{false, false}) || !reflect.DeepEqual(stopped, map[string]bool{"gohello": true}) ||
		!reflect.DeepEqual(lines, []string{"[bootstrap] Configuration only: gohello not synced: its Go commands build with the " +
			"pinned Go " + m.pin + " (installer/mise.toml), which is not at " + filepath.Join(m.root, "mise/mise_data_dir/installs/go",
			m.pin, "bin/go") + "; an explicit install puts it there: installer/sync.py install --yes --components gohello"}) {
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
