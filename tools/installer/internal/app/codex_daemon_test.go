package app

// test_codex_daemon.py: Codex's update checks and the app-server daemon's package pin (the codex component),
// hermetic. Its doctor text test is in the bootstrap package (PrintDoctor).

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

// misePackage is where an explicit install puts the pinned codex-package, linked from ~/.local/bin/codex.
const misePackage = ".local/share/mise/installs/aqua-openai-codex/0.179.0"

const fakeDaemonUpdate = `#!/bin/sh
# Simulates ` + "`codex app-server daemon update --from-cli --yes`" + ` from a pinned package.
echo "$CODEX_HOME $*" > "$CODEX_HOME/../update-args"
[ -f "$CODEX_HOME/../fail" ] && { echo "daemon update refused" >&2; exit 1; }
root="$CODEX_HOME/packages/app-server-daemon"
release="$root/releases/local-abc-aarch64-apple-darwin"
mkdir -p "$release/bin"
printf '{"version": "0.179.0"}' > "$release/codex-package.json"
ln -sfn "$release" "$root/current"
rm -f "$root/auto-update-version"
`

func TestUpdateChecksAreOff(t *testing.T) {
	repo := fixtureRepo(t)
	baseline, err := py.LoadsTOML(string(readFile(t, filepath.Join(repo, "dotfiles/codex/.codex/config.toml"))))
	if err != nil {
		t.Fatal(err)
	}
	if baseline.Value("check_for_update_on_startup") != false {
		t.Fatal("check_for_update_on_startup is not false")
	}
	a := newTestApp(t, repo, tempHome(t), false, nil)
	target := filepath.Join(a.Home, ".codex/app-server-daemon/settings.json")
	if err := a.DisableCodexDaemonUpdater(); err != nil {
		t.Fatal(err)
	}
	if got := readJSON(t, target); !py.Equal(got, py.NewObject("updater", py.NewObject("autoUpdateEnabled", false))) ||
		mode(t, target) != 0o600 {
		t.Fatalf("%s %o", py.Repr(got), mode(t, target))
	}
	writeFile(t, target, []byte(`{"remoteControlEnabled": true, "shutdownGraceSeconds": 30, "updater": `+
		`{"autoUpdateEnabled": true, "updateIntervalMinutes": 120}}`), 0o600)
	if err := a.DisableCodexDaemonUpdater(); err != nil {
		t.Fatal(err)
	}
	want := py.NewObject("remoteControlEnabled", true, "shutdownGraceSeconds", int64(30), "updater",
		py.NewObject("autoUpdateEnabled", false, "updateIntervalMinutes", int64(120)))
	if got := readJSON(t, target); !py.Equal(got, want) {
		t.Fatal(py.Repr(got))
	}
	info, _ := os.Stat(target)
	before := info.ModTime()
	if err := a.DisableCodexDaemonUpdater(); err != nil { // idempotent: no rewrite
		t.Fatal(err)
	}
	if info, _ := os.Stat(target); !info.ModTime().Equal(before) {
		t.Fatal("rewritten")
	}
	for _, invalid := range []string{"not json", "[]", `{"updater": true}`} {
		writeFile(t, target, []byte(invalid), 0o600)
		if err := a.DisableCodexDaemonUpdater(); !asError(err, new(*bootstrapError)) {
			t.Fatalf("%q: got %v", invalid, err)
		}
		if string(readFile(t, target)) != invalid {
			t.Fatal("rewritten")
		}
	}
	os.Remove(target)
	if err := os.Symlink(filepath.Join(a.Home, "elsewhere.json"), target); err != nil {
		t.Fatal(err)
	}
	if err := a.DisableCodexDaemonUpdater(); !asError(err, new(*bootstrapError)) {
		t.Fatalf("got %v", err)
	}
}

type daemonFixture struct {
	*testApp
	home, codex string
}

func newDaemonFixture(t *testing.T) *daemonFixture {
	home := tempHome(t)
	// Never reach a real codex on the host PATH: only fixture packages may run.
	t.Setenv("PATH", gokit.SystemPath())
	a := newTestApp(t, fixtureRepo(t), home, false, nil)
	return &daemonFixture{a, home, filepath.Join(home, ".codex")}
}

func (f *daemonFixture) daemon(t *testing.T, version string, latest, legacy bool) string {
	root := filepath.Join(f.codex, "packages/app-server-daemon")
	if legacy {
		root = filepath.Join(f.codex, "packages/standalone")
	}
	release := filepath.Join(root, "releases", version+"-aarch64-apple-darwin")
	writeFile(t, filepath.Join(release, "codex-package.json"), []byte(`{"version": "`+version+
		`", "target": "aarch64-apple-darwin"}`), 0o644)
	if err := os.MkdirAll(filepath.Join(release, "bin"), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(release, filepath.Join(root, "current")); err != nil {
		t.Fatal(err)
	}
	if latest {
		writeFile(t, filepath.Join(root, "auto-update-version"), []byte(version+"-aarch64-apple-darwin\n"), 0o644)
	}
	pid := "daemon-updater.pid"
	if legacy {
		pid = "app-server.pid"
	}
	writeFile(t, filepath.Join(f.codex, "app-server-daemon", pid), []byte("{}"), 0o644)
	return release
}

func (f *daemonFixture) pinnedPackage(t *testing.T) string {
	pkg := filepath.Join(f.home, misePackage)
	writeFile(t, filepath.Join(pkg, "codex-package.json"), []byte(`{"version": "0.179.0"}`), 0o644)
	writeFile(t, filepath.Join(pkg, "bin/codex"), []byte(fakeDaemonUpdate), 0o755)
	if err := os.MkdirAll(filepath.Join(f.home, ".local/bin"), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(pkg, "bin/codex"), filepath.Join(f.home, ".local/bin/codex")); err != nil {
		t.Fatal(err)
	}
	return pkg
}

func (f *daemonFixture) pin(t *testing.T, real bool) string {
	f.userHome = f.home
	if !real {
		f.userHome = filepath.Join(f.home, "elsewhere")
	}
	f.out.Reset()
	if err := f.PinCodexDaemon(); err != nil {
		t.Fatal(err)
	}
	return f.out.String()
}

func (f *daemonFixture) state(t *testing.T) *DaemonState {
	state, err := f.CodexDaemonState()
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func TestNoDaemonIsLeftAloneAndNeverStarted(t *testing.T) {
	f := newDaemonFixture(t)
	f.pinnedPackage(t)
	writeFile(t, filepath.Join(f.codex, "app-server-daemon/settings.json"), []byte(`{"updater": {"autoUpdateEnabled": false}}`), 0o644)
	if f.state(t) != nil || f.pin(t, true) != "" || fileExists(filepath.Join(f.home, "update-args")) {
		t.Fatal("a daemon that never existed was touched")
	}
}

func TestLatestChannelDaemonIsBackedUpAndPinnedOnce(t *testing.T) {
	f := newDaemonFixture(t)
	old := f.daemon(t, "0.170.0", true, false)
	pkg := f.pinnedPackage(t)
	if got, _ := f.PinnedCodexPackage(); got != pkg {
		t.Fatalf("pinned package %q", got)
	}
	if state := f.state(t); state.Version != "0.170.0" || !state.FollowsLatest || state.Exact {
		t.Fatalf("%+v", state)
	}
	log := f.pin(t, true)
	if got := strings.Fields(string(readFile(t, filepath.Join(f.home, "update-args")))); !reflect.DeepEqual(got,
		[]string{f.codex, "app-server", "daemon", "update", "--from-cli", "--yes"}) {
		t.Fatalf("args %q", got)
	}
	for _, line := range []string{"Pinning the Codex app-server daemon package (0.170.0 on the latest channel) to 0.179.0 from " + pkg,
		"Codex app-server daemon package pinned: 0.179.0"} {
		if !strings.Contains(log, line) {
			t.Fatalf("missing %q in %s", line, log)
		}
	}
	if state := f.state(t); state.Version != "0.179.0" || state.FollowsLatest || !state.Exact {
		t.Fatalf("%+v", state)
	}
	backup := filepath.Join(f.BackupDir, ".codex/packages/app-server-daemon")
	if !fileExists(filepath.Join(backup, "releases", filepath.Base(old), "codex-package.json")) {
		t.Fatal("no backup of the old release")
	}
	if info, err := os.Lstat(filepath.Join(backup, "current")); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the backup's current is not a link")
	}
	if !fileExists(old) {
		t.Fatal("the bootstrap removed the old release")
	}
	os.Remove(filepath.Join(f.home, "update-args"))
	if f.pin(t, true) != "" || fileExists(filepath.Join(f.home, "update-args")) {
		t.Fatal("not idempotent")
	}
}

func TestPinnedVersionStillOnTheLatestChannelIsReselected(t *testing.T) {
	f := newDaemonFixture(t)
	f.daemon(t, "0.179.0", true, false)
	f.pinnedPackage(t)
	if f.state(t).Exact {
		t.Fatal("exact before the pin")
	}
	f.pin(t, true)
	if !f.state(t).Exact {
		t.Fatal("not exact after the pin")
	}
}

func TestLegacyDaemonOnTheStandalonePackageIsMigrated(t *testing.T) {
	f := newDaemonFixture(t)
	f.daemon(t, "0.179.0", true, true)
	f.pinnedPackage(t)
	if state := f.state(t); state.Package != filepath.Join(f.codex, "packages/standalone") || state.Exact {
		t.Fatalf("%+v", state)
	}
	f.pin(t, true)
	if !f.state(t).Exact {
		t.Fatal("not exact after the pin")
	}
}

func TestTemporaryHomeDryRunFilesOnlyAndMissingPackageDoNotRun(t *testing.T) {
	f := newDaemonFixture(t)
	f.daemon(t, "0.170.0", true, false)
	expect := func(log, text string) {
		t.Helper()
		if !strings.Contains(log, text) {
			t.Fatalf("missing %q in %s", text, log)
		}
	}
	expect(f.pin(t, false), "only the real home's daemon is changed")
	f.Runner.DryRun = true
	expect(f.pin(t, true), "Would pin the Codex app-server daemon package")
	f.Runner.DryRun = false
	f.SkipDependencyInstall = true
	expect(f.pin(t, true), "files-only syncs leave the daemon alone")
	f.SkipDependencyInstall = false
	expect(f.pin(t, true), "WARNING: no complete Codex 0.179.0 package")
	if fileExists(filepath.Join(f.home, "update-args")) || fileExists(f.BackupDir) {
		t.Fatal("something ran or was backed up")
	}
}

func TestFailureKeepsTheBackupAndSaysHowToRestore(t *testing.T) {
	f := newDaemonFixture(t)
	f.daemon(t, "0.170.0", true, false)
	f.pinnedPackage(t)
	writeFile(t, filepath.Join(f.home, "fail"), nil, 0o644)
	log := f.pin(t, true)
	backup := filepath.Join(f.BackupDir, ".codex/packages/app-server-daemon")
	for _, text := range []string{"WARNING: pinning the Codex app-server daemon package failed (exit 1; now 0.170.0): daemon update refused",
		"cp -a " + backup + " " + filepath.Join(f.codex, "packages/app-server-daemon")} {
		if !strings.Contains(log, text) {
			t.Fatalf("missing %q in %s", text, log)
		}
	}
	if info, err := os.Lstat(filepath.Join(backup, "current")); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the backup's current is not a link")
	}
}
