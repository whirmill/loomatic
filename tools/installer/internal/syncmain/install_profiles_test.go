package syncmain

// test_install_profiles.py (its command-line cases): `install --profile access-only` on a fixture home, the profile in
// the install record; antidote on access-only a manual prerequisite checked for its pinned checkout, on the full
// profile mise's install checked through its ~/.local/share/antidote link (#262). Hermetic: temporary homes, a PATH
// of fakes that record any package-tool call (sudo among them) before the system directories, no network. The
// profile files and the antidote helpers: app/profiles_test.go.

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/app"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

const (
	// antidote v2.4.0's commit (docs/package-sources.md, antidote) and the one before it, v2.3.0's.
	antidoteCommit = "db7fc72fe4def06248893584f43857c0858a7a3e"
	antidoteFormer = "9bb69ab99c6f05d6e6ae237f7ce222eeeb5b4a14"
)

// profileTools are the package tools no access-only install may run; each fake records its call.
var profileTools = []string{"uv", "brew", "mise", "npm", "curl", "wget", "sudo", "pacman", "apt-get", "dnf"}

var zshFiles = map[string]string{".zprofile": "dotfiles/zsh/.zprofile", ".zshenv": "dotfiles/zsh/.zshenv",
	".zshrc": "dotfiles/zsh/.zshrc", ".p10k.zsh": "dotfiles/zsh/.p10k.zsh",
	".zsh_plugins.txt": "dotfiles/zsh/.zsh_plugins.txt", ".bash_profile": "dotfiles/bash/.bash_profile"}

// installerHome is a temporary root holding the home, the fakes and their call log.
type installerHome struct {
	repo, root, home, calls, path string
}

func newInstallerHome(t *testing.T) *installerHome {
	t.Helper()
	raw, err := os.MkdirTemp("", "profiles-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(raw) })
	root, _ := filepath.EvalSymlinks(raw)
	h := &installerHome{repo: fixtureRepo(t), root: root, home: filepath.Join(root, "home"),
		calls: filepath.Join(root, "calls.log")}
	fakes := filepath.Join(root, "fakes")
	for _, dir := range []string{h.home, fakes} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range profileTools {
		text := "#!/bin/sh\nprintf '%s\\n' \"" + name + " $*\" >> '" + h.calls + "'\nexit 0\n"
		if err := os.WriteFile(filepath.Join(fakes, name), []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h.path = gokit.SystemPath(fakes)
	return h
}

func (h *installerHome) install(t *testing.T, args ...string) syncResult {
	t.Helper()
	env := append([]string{"HOME=" + h.home, "PATH=" + h.path, "LANG=C.UTF-8", "PYTHONDONTWRITEBYTECODE=1",
		"LOOMATIC_REX_AGENT_SETUP=0", "LOOMATIC_HERDR_AGENT_SETUP=0", "UV_PYTHON_DOWNLOADS=never",
		"MISE_DATA_DIR=" + filepath.Join(h.home, ".local/share/mise"), "MISE_CACHE_DIR=" + filepath.Join(h.home, ".cache/mise"),
		"MISE_STATE_DIR=" + filepath.Join(h.home, ".local/state/mise"), "MISE_CONFIG_DIR=" + filepath.Join(h.home, ".config/mise")},
		noNetwork...)
	return runSync(t, h.repo, env, append([]string{"install"}, args...)...)
}

// ok fails the test unless done exited 0.
func ok(t *testing.T, done syncResult) syncResult {
	t.Helper()
	if done.code != 0 {
		output := done.stdout + done.stderr
		t.Fatalf("exit %d: %s", done.code, output[max(0, len(output)-4000):])
	}
	return done
}

func (h *installerHome) packageCalls() string {
	data, _ := os.ReadFile(h.calls)
	return string(data)
}

func (h *installerHome) record(t *testing.T) *py.Object {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(h.home, installRecord))
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := py.Loads(string(data))
	if err != nil {
		t.Fatal(err)
	}
	return py.Dict(loaded)
}

func recordComponents(record *py.Object) []string {
	names, _ := py.StringList(record.Value("components"))
	return names
}

type entry struct {
	mode    fs.FileMode
	content string
}

// snapshot is every entry under root: (mode, content or link target).
func snapshot(t *testing.T, root string) map[string]entry {
	t.Helper()
	found := map[string]entry{}
	_ = filepath.WalkDir(root, func(path string, item fs.DirEntry, err error) error {
		if err != nil || path == root {
			return nil
		}
		info, _ := os.Lstat(path)
		var content string
		if info.Mode()&fs.ModeSymlink != 0 {
			content, _ = os.Readlink(path)
		} else if info.Mode().IsRegular() {
			data, _ := os.ReadFile(path)
			content = string(data)
		}
		relative, _ := filepath.Rel(root, path)
		found[relative] = entry{info.Mode(), content}
		return nil
	})
	return found
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var out []string
	for _, item := range entries {
		out = append(out, item.Name())
	}
	sort.Strings(out)
	return out
}

func lexists(path string) bool { _, err := os.Lstat(path); return err == nil }

func (h *installerHome) checkoutStatus(t *testing.T) string {
	t.Helper()
	command := exec.Command("git", "status", "--porcelain", "--ignored", "--untracked-files=all")
	command.Dir = h.repo
	out, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestAccessOnlySyncsTheZshConfigurationAndBashLoginWithNoPackageEffect(t *testing.T) {
	h := newInstallerHome(t)
	before := h.checkoutStatus(t)
	done := ok(t, h.install(t, "--yes", "--profile", "access-only"))
	for relative, source := range zshFiles {
		got, _ := os.ReadFile(filepath.Join(h.home, relative))
		want, _ := os.ReadFile(filepath.Join(h.repo, source))
		if string(got) != string(want) {
			t.Errorf("%s differs from %s", relative, source)
		}
	}
	// Nothing else: no harness, lane, mux tool, git or ssh configuration, no service.
	for _, relative := range []string{".gitconfig", ".ssh", ".claude", ".codex", ".pi", ".config/mux", ".config/loomux", ".config/systemd"} {
		if lexists(filepath.Join(h.home, relative)) {
			t.Errorf("~/%s was written", relative)
		}
	}
	if bins := names(t, filepath.Join(h.home, ".local/bin")); len(bins) != 0 {
		t.Errorf("no command goes into ~/.local/bin: %v", bins)
	}
	// No package tool ran (no sudo, package manager, fetch or uv), and nothing was written outside the home: the
	// temporary root holds only the home and the fakes, the checkout is as it was.
	if calls := h.packageCalls(); calls != "" {
		t.Errorf("package calls: %s", calls)
	}
	if got := names(t, h.root); !slices.Equal(got, []string{"fakes", "home"}) {
		t.Errorf("root %v", got)
	}
	if h.checkoutStatus(t) != before {
		t.Error("the checkout changed")
	}
	record := h.record(t)
	if record.Value("profile") != "access-only" || !slices.Equal(recordComponents(record), []string{"bash-login", "zsh"}) {
		t.Errorf("record %s", py.MustDumps(record, py.DumpOptions{}))
	}
	if record.Has("dependencies") { // the record keeps no dependencies (#239)
		t.Error("the record kept dependencies")
	}
	if !strings.Contains(done.stdout, "[bootstrap] Profile access-only: no package step runs") ||
		strings.Contains(done.stdout, "chsh") ||
		!strings.Contains(done.stdout, "Log in again: ~/.bash_profile starts zsh for interactive login shells") {
		t.Errorf("stdout %s", done.stdout)
	}
}

func TestARepeatRunIsIdempotentAndKeepsTheRecordedProfile(t *testing.T) {
	h := newInstallerHome(t)
	ok(t, h.install(t, "--yes", "--profile", "access-only"))
	before := snapshot(t, h.home)
	again := ok(t, h.install(t, "--yes")) // no --profile: the record's
	if !strings.Contains(again.stdout, "[bootstrap] Profile: access-only (the install record names it; --profile full leaves it)") {
		t.Errorf("stdout %s", again.stdout)
	}
	if !reflect.DeepEqual(snapshot(t, h.home), before) {
		t.Error("a repeat run leaves the home byte-identical")
	}
	if calls := h.packageCalls(); calls != "" {
		t.Errorf("package calls: %s", calls)
	}
	// The configuration-only sync (the post-merge's command) keeps it too.
	ok(t, h.install(t, "--yes", "--skip-dependency-install"))
	if !reflect.DeepEqual(snapshot(t, h.home), before) || lexists(filepath.Join(h.home, ".gitconfig")) {
		t.Error("the configuration-only sync changed the home")
	}
}

// formerDependencies is a former full install's recorded dependencies (before the dependency engine retired, #239):
// git, the agent toolbelt agent-shell adopts and semgrep, which the semgrep component adopts.
func formerDependencies(t *testing.T, repo string) []any {
	t.Helper()
	manifest, err := app.LoadManifest(filepath.Join(repo, "installer/manifest.toml"))
	if err != nil {
		t.Fatal(err)
	}
	adopted, _ := py.StringList(py.Get(py.Get(py.Get(manifest, "components"), "agent-shell"), "adopts_dependencies"))
	out := []any{"git"}
	for _, name := range adopted {
		out = append(out, name)
	}
	return append(out, "semgrep")
}

func writeRecord(t *testing.T, home string, record *py.Object) {
	t.Helper()
	path := filepath.Join(home, installRecord)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(py.MustDumps(record, py.DumpOptions{})), 0o644); err != nil {
		t.Fatal(err)
	}
}

func formerComponents() []any { return []any{"bash-login", "herdr", "mux", "pi", "rex", "zsh"} }

// A home a full install recorded, then moved to access-only (umbrel, #239): the record lists the profile's components,
// not the former full selection's (nor those its former dependencies adopt), and no dependency.
func TestAnUpgradedHomeRecordsOnlyWhatTheProfileSyncs(t *testing.T) {
	h := newInstallerHome(t)
	writeRecord(t, h.home, py.NewObject("format", int64(1), "profile", "full",
		"dependencies", formerDependencies(t, h.repo), "components", formerComponents()))
	ok(t, h.install(t, "--yes", "--profile", "access-only", "--components", "zsh"))
	// bash-login, recorded before, is one of the profile's: it stays recorded beside the zsh this run synced.
	record := h.record(t)
	if record.Value("profile") != "access-only" || !slices.Equal(recordComponents(record), []string{"bash-login", "zsh"}) ||
		record.Has("dependencies") {
		t.Errorf("record %s", py.MustDumps(record, py.DumpOptions{}))
	}
	ok(t, h.install(t, "--yes", "--skip-dependency-install"))
	if got := recordComponents(h.record(t)); !slices.Equal(got, []string{"bash-login", "zsh"}) {
		t.Errorf("components %v", got)
	}
}

// umbrel's state (#239): the record already names access-only and this checkout, with a former full install's
// components beside it (and its dependencies, or none). The next install rewrites it to what the profile syncs; the
// one after leaves it byte-identical.
func TestAStaleAccessOnlyRecordIsRewrittenThenLeftAlone(t *testing.T) {
	h := newInstallerHome(t)
	stale := func() *py.Object {
		return py.NewObject("format", int64(1), "profile", "access-only", "repo", h.repo, "time", "earlier",
			"components", formerComponents())
	}
	for name, seeded := range map[string]*py.Object{"no dependencies": stale(),
		"dependencies": stale().Set("dependencies", formerDependencies(t, h.repo))} {
		t.Run(name, func(t *testing.T) {
			writeRecord(t, h.home, seeded)
			ok(t, h.install(t, "--yes"))
			record := h.record(t)
			if !slices.Equal(recordComponents(record), []string{"bash-login", "zsh"}) || record.Has("dependencies") {
				t.Errorf("record %s", py.MustDumps(record, py.DumpOptions{}))
			}
			written, _ := os.ReadFile(filepath.Join(h.home, installRecord))
			ok(t, h.install(t, "--yes"))
			if again, _ := os.ReadFile(filepath.Join(h.home, installRecord)); string(again) != string(written) {
				t.Error("the second install rewrote the record")
			}
		})
	}
}

// The machine's own ~/.bash_profile (its login lines) is never lost: the install replaces it with the managed one and
// keeps the original, bytes and mode, in this run's backup, from which copying it back restores it; a repeat run
// backs nothing else up and keeps that backup.
func TestAPreExistingBashProfileIsKeptInTheRunBackupAndRestoresFromIt(t *testing.T) {
	h := newInstallerHome(t)
	original := "# machine-local login lines\nexport LOOMATIC_TEST_LOGIN=1\n"
	bashProfile := filepath.Join(h.home, ".bash_profile")
	if err := os.WriteFile(bashProfile, []byte(original), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(bashProfile, 0o640); err != nil {
		t.Fatal(err)
	}
	ok(t, h.install(t, "--yes", "--profile", "access-only"))
	managed, _ := os.ReadFile(filepath.Join(h.repo, "dotfiles/bash/.bash_profile"))
	if got, _ := os.ReadFile(bashProfile); string(got) != string(managed) {
		t.Error("~/.bash_profile is not the managed one")
	}
	backups := filepath.Join(h.home, ".local/state/loomatic/backups")
	runs := names(t, backups)
	if len(runs) != 1 {
		t.Fatalf("backup runs %v", runs)
	}
	kept := filepath.Join(backups, runs[0], ".bash_profile")
	info, err := os.Lstat(kept)
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("the backup is not a regular file: %v %v", info, err)
	}
	if got, _ := os.ReadFile(kept); string(got) != original || info.Mode().Perm() != 0o640 {
		t.Errorf("backup %q %o", got, info.Mode().Perm())
	}
	ok(t, h.install(t, "--yes"))
	if got := names(t, backups); !slices.Equal(got, runs) {
		t.Errorf("a repeat run backs nothing up and keeps the backup: %v", got)
	}
	// Restoring is copying it back (docs/bootstrap.md, Install behavior: laid out like the home).
	data, _ := os.ReadFile(kept)
	if err := os.WriteFile(bashProfile, data, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(bashProfile, info.Mode().Perm()); err != nil {
		t.Fatal(err)
	}
	restored, _ := os.Stat(bashProfile)
	if got, _ := os.ReadFile(bashProfile); string(got) != original || restored.Mode().Perm() != 0o640 {
		t.Error("the restore did not give the original back")
	}
}

func TestMissingManualStepsAreNamedWithTheirDocumentedStep(t *testing.T) {
	h := newInstallerHome(t)
	if err := os.MkdirAll(filepath.Join(h.home, ".local/bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.home, ".local/bin/herdr"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	done := ok(t, h.install(t, "--yes", "--profile", "access-only"))
	step := `docs/package-sources.md, "access-only (a no-root Linux host)", step 3`
	if strings.Contains(done.stdout, "Manual step: the Herdr TUI") {
		t.Error("the Herdr TUI was named")
	}
	rexOnPath := slices.ContainsFunc(filepath.SplitList(h.path), func(dir string) bool {
		return lexists(filepath.Join(dir, "rex"))
	})
	if !rexOnPath && !strings.Contains(done.stdout, "[bootstrap] Manual step: the Rex Linux server is not installed (rex in "+
		"~/.local/bin or on PATH); see "+step) {
		t.Errorf("the Rex step was not named: %s", done.stdout)
	}
	if !strings.Contains(done.stdout, "[bootstrap] Manual step: antidote (~/.antidote) is missing") {
		t.Errorf("antidote was not named: %s", done.stdout)
	}
}

func TestTheProfileRefusesWhatItDoesNotSyncBeforeWritingAnything(t *testing.T) {
	h := newInstallerHome(t)
	overlay := filepath.Join(h.root, "overlay")
	if err := os.MkdirAll(overlay, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		args    []string
		message string
	}{
		{[]string{"--components", "zsh,git"}, "syncs only zsh, bash-login, not git"},
		{[]string{"--dependencies", "git"}, "--dependencies is not available"},
		{[]string{"--mux-backend", "rex"}, "--mux-backend is not available"},
		{[]string{"--components", "zsh", "--pin-selection"}, "--pin-selection is not available"},
		{[]string{"--overlay", overlay}, "--overlay is not available"},
	} {
		done := h.install(t, append([]string{"--yes", "--profile", "access-only"}, item.args...)...)
		if done.code != 1 || !strings.Contains(done.stderr, item.message) {
			t.Errorf("%v: exit %d: %s", item.args, done.code, done.stdout+done.stderr)
		}
		if got := names(t, h.home); len(got) != 0 {
			t.Errorf("%v wrote %v", item.args, got)
		}
	}
	if calls := h.packageCalls(); calls != "" {
		t.Errorf("package calls: %s", calls)
	}
	unknown := h.install(t, "--yes", "--profile", "nope")
	if unknown.code != 1 || !strings.Contains(unknown.stderr, "unknown profile 'nope' (profiles: access-only, full;") {
		t.Errorf("nope: exit %d: %s", unknown.code, unknown.stderr)
	}
	// An empty name (a wrapper's unset variable) is refused as well, never read as no --profile: on a fresh home it
	// would otherwise run a full install, on an access-only one reapply the record.
	empty := h.install(t, "--yes", "--profile", "")
	if empty.code != 1 || !strings.Contains(empty.stderr, "unknown profile '' (profiles: access-only, full;") ||
		strings.Contains(empty.stderr, "recorded in") {
		t.Errorf("empty: exit %d: %s", empty.code, empty.stdout+empty.stderr)
	}
	if got := names(t, h.home); len(got) != 0 {
		t.Errorf("home %v", got)
	}
	if calls := h.packageCalls(); calls != "" {
		t.Errorf("package calls: %s", calls)
	}
}

func TestAComponentsSubsetOfTheProfileIsAllowed(t *testing.T) {
	h := newInstallerHome(t)
	ok(t, h.install(t, "--yes", "--profile", "access-only", "--components", "zsh"))
	if info, err := os.Stat(filepath.Join(h.home, ".zshrc")); err != nil || !info.Mode().IsRegular() {
		t.Error("~/.zshrc was not synced")
	}
	if lexists(filepath.Join(h.home, ".bash_profile")) {
		t.Error("~/.bash_profile was synced")
	}
	if h.record(t).Value("profile") != "access-only" {
		t.Error("the profile was not recorded")
	}
}

// On the access-only profile antidote is a manual prerequisite (as antigen was, F5): no run fetches it, and every run
// checks that ~/.antidote holds antidote.zsh with its git HEAD detached at the pinned commit, naming the command if not.

// placeAntidote is ~/.antidote with antidote.zsh and, unless head is nil, a .git/HEAD holding head.
func placeAntidote(t *testing.T, home string, head *string) string {
	t.Helper()
	root := filepath.Join(home, ".antidote")
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "antidote.zsh"), []byte("# antidote\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if head != nil {
		if err := os.WriteFile(filepath.Join(root, ".git/HEAD"), []byte(*head), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func linesWith(stdout string, prefixes ...string) []string {
	var out []string
	for _, line := range strings.Split(stdout, "\n") {
		if slices.ContainsFunc(prefixes, func(prefix string) bool { return strings.HasPrefix(line, prefix) }) {
			out = append(out, line)
		}
	}
	return out
}

func manualLines(stdout string) []string {
	return linesWith(stdout, "[bootstrap] Manual step: antidote ")
}

func TestAnotherCheckoutIsNamedOnExplicitAndConfigurationOnlyRuns(t *testing.T) {
	h := newInstallerHome(t)
	for _, head := range []string{antidoteFormer + "\n", "ref: refs/heads/main\n"} {
		root := placeAntidote(t, h.home, &head)
		for _, extra := range [][]string{nil, {"--skip-dependency-install"}} {
			done := ok(t, h.install(t, append([]string{"--yes", "--profile", "access-only", "--components", "zsh"}, extra...)...))
			named := manualLines(done.stdout)
			if len(named) != 1 || !strings.Contains(named[0], "is not checked out at v2.4.0 ("+antidoteCommit+")") ||
				!strings.Contains(named[0], "checkout -q --detach "+antidoteCommit) {
				t.Errorf("%q %v: %q", head, extra, named)
			}
			if got, _ := os.ReadFile(filepath.Join(root, ".git/HEAD")); string(got) != head {
				t.Error("the installer never moves it itself")
			}
			if strings.Contains(h.packageCalls(), "antidote") {
				t.Errorf("package calls: %s", h.packageCalls())
			}
		}
	}
}

func TestThePinnedCheckoutIsAccepted(t *testing.T) {
	h := newInstallerHome(t)
	head := antidoteCommit + "\n"
	placeAntidote(t, h.home, &head)
	done := ok(t, h.install(t, "--yes", "--profile", "access-only", "--components", "zsh"))
	if named := manualLines(done.stdout); len(named) != 0 {
		t.Errorf("named %q", named)
	}
}

// A ~/.local/share/antidote link (a home that was a full one) neither satisfies nor joins the access-only check,
// which names the missing checkout and nothing of mise's.
func TestAccessOnlyChecksTheCheckoutWhateverTheMiseLink(t *testing.T) {
	h := newInstallerHome(t)
	install := filepath.Join(h.home, ".local/share/mise/installs/http-antidote/2.4.0")
	if err := os.MkdirAll(install, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(install, "antidote.zsh"), []byte("# antidote\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(install, filepath.Join(h.home, ".local/share/antidote")); err != nil {
		t.Fatal(err)
	}
	done := ok(t, h.install(t, "--yes", "--profile", "access-only", "--components", "zsh"))
	named := manualLines(done.stdout)
	if len(named) != 1 || !strings.Contains(named[0], "antidote (~/.antidote) is missing") ||
		strings.Contains(done.stdout, "http:antidote") {
		t.Errorf("named %q", named)
	}
	if calls := h.packageCalls(); calls != "" {
		t.Errorf("package calls: %s", calls)
	}
}

// On the full profile antidote is mise's (#262): every run, explicit or configuration-only, checks that
// ~/.local/share/antidote points to mise's install of installer/mise.toml's http:antidote version (under
// MISE_DATA_DIR/installs), naming the explicit install if not, and the pinned checkout ~/.antidote ~/.zshrc falls back
// to meanwhile; ~/.antidote alone never satisfies it.

func (h *installerHome) miseInstall(t *testing.T, version string) string {
	t.Helper()
	install := filepath.Join(h.home, ".local/share/mise/installs/http-antidote", version)
	if err := os.MkdirAll(install, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(install, "antidote.zsh"), []byte("# antidote\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return install
}

func (h *installerHome) antidoteLink() string { return filepath.Join(h.home, ".local/share/antidote") }

func (h *installerHome) linkAntidote(t *testing.T, target string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(h.antidoteLink()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, h.antidoteLink()); err != nil {
		t.Fatal(err)
	}
}

func checkLines(stdout string) []string {
	return linesWith(stdout, "[bootstrap] antidote (~/", "[bootstrap] Manual step: antidote ")
}

func (h *installerHome) zshSync(t *testing.T) syncResult {
	t.Helper()
	return ok(t, h.install(t, "--yes", "--components", "zsh", "--skip-dependency-install"))
}

func TestTheLinkToMisesPinnedInstallIsAccepted(t *testing.T) {
	h := newInstallerHome(t)
	h.linkAntidote(t, h.miseInstall(t, "2.4.0"))
	if named := checkLines(h.zshSync(t).stdout); len(named) != 0 {
		t.Errorf("named %q", named)
	}
	if calls := h.packageCalls(); calls != "" {
		t.Errorf("package calls: %s", calls)
	}
}

func TestAMissingOrWrongLinkNamesTheExplicitInstall(t *testing.T) {
	h := newInstallerHome(t)
	older := h.miseInstall(t, "2.3.0")
	elsewhere := filepath.Join(h.root, "antidote")
	if err := os.MkdirAll(elsewhere, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(elsewhere, "antidote.zsh"), []byte("# antidote\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(h.home, ".local/share/mise/installs/http-antidote/2.4.0")
	for _, item := range []struct{ name, place, problem string }{
		{"missing", "", "is missing"},
		{"another version", older, "does not point to mise's antidote 2.4.0"},
		{"outside mise", elsewhere, "does not point to mise's antidote 2.4.0"},
		{"not installed", empty, "points to " + empty + ", which holds no antidote.zsh"},
		{"emptied install", "empty", "points to " + empty + ", which holds no antidote.zsh"},
		{"a directory", "directory", "is not a link to mise's install"},
	} {
		link := h.antidoteLink()
		if info, err := os.Lstat(link); err == nil && info.Mode()&fs.ModeSymlink != 0 {
			os.Remove(link)
		} else if err == nil && info.IsDir() {
			os.Remove(filepath.Join(link, "antidote.zsh"))
			os.Remove(link)
		}
		switch item.place {
		case "":
		case "empty":
			if err := os.MkdirAll(empty, 0o755); err != nil {
				t.Fatal(err)
			}
			h.linkAntidote(t, empty)
		case "directory":
			if err := os.MkdirAll(link, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(link, "antidote.zsh"), []byte("# antidote\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		default:
			h.linkAntidote(t, item.place)
		}
		named := checkLines(h.zshSync(t).stdout)
		if len(named) != 1 {
			t.Errorf("%s: named %q", item.name, named)
			continue
		}
		line := named[0]
		if !strings.Contains(line, "antidote (~/.local/share/antidote) "+item.problem) ||
			!strings.Contains(line, "an explicit install installs http:antidote 2.4.0 from mise and links it there") ||
			!strings.HasSuffix(line, ": installer/sync.py install --yes") ||
			!strings.Contains(line, "the managed zsh loads no plugins until then") {
			t.Errorf("%s: %s", item.name, line)
		}
		if calls := h.packageCalls(); calls != "" {
			t.Errorf("package calls: %s", calls)
		}
	}
}

// #262 review: the link must resolve to exactly <installs>/<tool>/2.4.0, never the installs themselves, a tool's
// directory or anything deeper (all named 2.4.0 where they can be), and its antidote.zsh must be a regular file.
func TestOnlyThePinnedVersionsDirectoryUnderMisesInstallsIsAccepted(t *testing.T) {
	h := newInstallerHome(t)
	installs := filepath.Join(h.home, ".local/share/mise/installs")
	script := filepath.Join(h.root, "antidote.zsh")
	if err := os.WriteFile(script, []byte("# antidote\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(installs, "http-antidote/2.4.0")
	for _, item := range []struct{ name, target, problem string }{
		{"the installs themselves", installs, "does not point to mise's antidote 2.4.0"},
		{"a tool's directory", filepath.Join(installs, "2.4.0"), "does not point to mise's antidote 2.4.0"},
		{"the versions' directory", filepath.Join(installs, "http-antidote"), "does not point to mise's antidote 2.4.0"},
		{"deeper than a version", filepath.Join(installs, "http-antidote/2.4.0/2.4.0"), "does not point to mise's antidote 2.4.0"},
		{"antidote.zsh a link", linked, "points to " + linked + ", which holds no antidote.zsh"},
	} {
		os.Remove(h.antidoteLink())
		if err := os.RemoveAll(installs); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(item.target, 0o755); err != nil {
			t.Fatal(err)
		}
		if item.target == linked {
			if err := os.Symlink(script, filepath.Join(item.target, "antidote.zsh")); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(filepath.Join(item.target, "antidote.zsh"), []byte("# antidote\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		h.linkAntidote(t, item.target)
		named := checkLines(h.zshSync(t).stdout)
		if len(named) != 1 || !strings.Contains(named[0], "antidote (~/.local/share/antidote) "+item.problem) {
			t.Errorf("%s: named %q", item.name, named)
		}
	}
}

// #262 review: ~/.zshrc sources ~/.antidote/antidote.zsh whatever its HEAD, so a checkout off the pin is named as
// what the shell loads meanwhile, not as no plugins at all.
func TestACheckoutOffThePinIsNamedAsWhatZshrcSources(t *testing.T) {
	h := newInstallerHome(t)
	head := "ref: refs/heads/main\n"
	placeAntidote(t, h.home, &head)
	named := checkLines(h.zshSync(t).stdout)
	if len(named) != 1 || !strings.Contains(named[0], "antidote (~/.local/share/antidote) is missing") ||
		!strings.Contains(named[0], "(~/.zshrc sources ~/.antidote until then, which is not checked out at v2.4.0") ||
		strings.Contains(named[0], "loads no plugins") {
		t.Errorf("named %q", named)
	}
}

func TestThePinnedCheckoutAloneIsNamedAsTheFallback(t *testing.T) {
	h := newInstallerHome(t)
	head := antidoteCommit + "\n"
	placeAntidote(t, h.home, &head)
	named := checkLines(h.zshSync(t).stdout)
	if len(named) != 1 || !strings.Contains(named[0], "antidote (~/.local/share/antidote) is missing") ||
		!strings.Contains(named[0], "~/.zshrc sources the pinned checkout ~/.antidote until then") {
		t.Errorf("named %q", named)
	}
}
