package bootstrap

// test_bootstrap_pin_selection.py: the pinned machine component selection (--pin-selection / --unpin-selection,
// #53), through the command line with the install's side effects stubbed (app.Stubs), on a synthetic git repository:
// a pin is recorded, later installs and the configuration-only sync follow it (an overlay's selection adds on top),
// --unpin-selection returns to the defaults, and an unknown component fails closed. Its real-process test is in the
// syncmain package.

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/app"
	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/skills"
)

// standardRecordKeys are the install record's own keys: a pinned selection lives outside them.
var standardRecordKeys = []string{"format", "commit", "time", "repo", "components", "dependencies", "overlay"}

func findPinnedList(value any, expected []string) []string {
	if list, ok := value.([]any); ok {
		names, ok := py.StringList(list)
		if ok && sameSet(names, expected) {
			return names
		}
		return nil
	}
	if object, ok := value.(*py.Object); ok {
		for _, key := range object.Keys() {
			if found := findPinnedList(object.Value(key), expected); found != nil {
				return found
			}
		}
	}
	return nil
}

func replacePinnedItem(value any, old, replacement string) bool {
	if object, ok := value.(*py.Object); ok {
		for _, key := range object.Keys() {
			if list, ok := object.Value(key).([]any); ok {
				if names, ok := py.StringList(list); ok && slices.Contains(names, old) {
					list[slices.Index(names, old)] = replacement
					return true
				}
			} else if replacePinnedItem(object.Value(key), old, replacement) {
				return true
			}
		}
	}
	return false
}

func pinnedExtra(record *py.Object) *py.Object {
	out := py.NewObject()
	for _, key := range record.Keys() {
		if !slices.Contains(standardRecordKeys, key) {
			out.Set(key, record.Value(key))
		}
	}
	return out
}

func sameSet(got, want []string) bool {
	a, b := slices.Clone(got), slices.Clone(want)
	sort.Strings(a)
	sort.Strings(b)
	a, b = slices.Compact(a), slices.Compact(b)
	return slices.Equal(a, b)
}

type pinFixture struct {
	root, home, repo, fixture string
	gitEnv                    []string
}

func newPinFixture(t *testing.T) *pinFixture {
	checkout, err := fixture.FixtureRepo()
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.MkdirTemp("", "pin-selection-")
	t.Cleanup(func() { os.RemoveAll(raw) })
	root, _ := filepath.EvalSymlinks(raw)
	f := &pinFixture{root, filepath.Join(root, "home"), filepath.Join(root, "repo"), checkout,
		append(os.Environ(), "GIT_CONFIG_GLOBAL="+filepath.Join(root, "gitconfig"), "GIT_CONFIG_NOSYSTEM=1")}
	os.Mkdir(f.home, 0o777)
	os.Mkdir(f.repo, 0o777)
	f.git(t, "init", "-q", "-b", "main")
	for _, relative := range []string{"installer/manifest.toml", "skills/selection.toml"} {
		f.copy(t, relative)
	}
	// The selection's external sources must exist where it maps them.
	selection, err := skills.Load(checkout)
	if err != nil {
		t.Fatal(err)
	}
	for _, mapping := range selection.Sources {
		for _, source := range mapping {
			f.copy(t, source)
		}
	}
	// The Go pin the default components' go sync roots build with (#308), and the pinned Go, stood in for.
	f.copy(t, "installer/mise.toml")
	if _, err := fixture.ProvideFakeGo(f.home, f.repo); err != nil {
		t.Fatal(err)
	}
	f.write(t, "README.md", "base\n")
	f.commit(t, "base")
	return f
}

func (f *pinFixture) git(t *testing.T, args ...string) string {
	t.Helper()
	command := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"},
		args...)...)
	command.Dir, command.Env = f.repo, f.gitEnv
	output, err := command.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(output))
}

func (f *pinFixture) write(t *testing.T, relative, text string) {
	writeText(t, filepath.Join(f.repo, relative), text)
}

func (f *pinFixture) copy(t *testing.T, relative string) {
	data, err := os.ReadFile(filepath.Join(f.fixture, relative))
	if err != nil {
		t.Fatal(err)
	}
	f.write(t, relative, string(data))
}

func (f *pinFixture) commit(t *testing.T, message string) {
	f.git(t, "add", "-A")
	f.git(t, "commit", "-q", "--allow-empty", "-m", message)
}

func (f *pinFixture) recordPath(home string) string {
	return filepath.Join(home, ".local/state/loomatic/installed.json")
}

func (f *pinFixture) readRecord(t *testing.T, home string) *py.Object {
	data, err := os.ReadFile(f.recordPath(home))
	if err != nil {
		t.Fatal(err)
	}
	value, err := py.Loads(string(data))
	if err != nil {
		t.Fatal(err)
	}
	return py.Dict(value)
}

func (f *pinFixture) defaultComponents(t *testing.T) []string {
	manifestData, err := app.LoadManifest(filepath.Join(f.repo, "installer/manifest.toml"))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	a, err := app.New(f.repo, f.home, manifestData, true, app.Deps{Environ: cleanPinEnv(f.home), Stdout: &out, Stderr: &out})
	if err != nil {
		t.Fatal(err)
	}
	return a.DefaultComponents(nil)
}

func cleanPinEnv(home string) []string {
	var env []string
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "LOOMATIC_") || strings.HasPrefix(name, "XDG_") || strings.HasPrefix(name, "GIT_CONFIG_") ||
			name == "CODEX_HOME" || name == "PI_CODING_AGENT_DIR" || name == "CLAUDE_CONFIG_DIR" || name == "HOME" {
			continue
		}
		env = append(env, entry)
	}
	return append(env, "HOME="+home, "CLAUDE_CONFIG_DIR=")
}

type pinRun struct {
	code             int
	synced, packaged []string
	out, err         string
}

// install runs `install --yes ...` with the install's side effects stubbed; a refusal is exit 1, a usage error 2.
func (f *pinFixture) install(t *testing.T, home string, extra ...string) pinRun {
	t.Helper()
	if home == "" {
		home = f.home
	}
	var run pinRun
	var stdout, stderr bytes.Buffer
	stubs := &app.Stubs{
		Sync:   func(_ *app.App, name string) error { run.synced = append(run.synced, name); return nil },
		Doctor: func(*app.App, []string, bool) *py.Object { return py.NewObject("issues", []any{}) },
		PackageLists: func(_ *app.App, selected []string) error {
			run.packaged = append(run.packaged, selected...)
			return nil
		},
		PiExtensions: func(*app.App) error { return nil },
		Skip: map[string]bool{"report_skipped_local_pi_dependencies": true, "check_antidote": true,
			"clear_zsh_runtime_artifacts": true, "ensure_local_templates": true, "print_next_steps": true,
			"record_hook_python": true, "apply_overlay": true, "render_codex_config": true},
	}
	deps := Deps{Root: f.repo, App: app.Deps{Environ: cleanPinEnv(home), Stdout: &stdout, Stderr: &stderr, Stubs: stubs}}
	args, code, ok := Parse(append([]string{"install", "--yes", "--home", home}, extra...), deps)
	if ok {
		var err error
		if code, err = Run(args, deps); err != nil {
			stderr.WriteString("bootstrap error: " + err.Error() + "\n")
			code = 1
		}
	}
	run.code, run.out, run.err = code, stdout.String(), stderr.String()
	sort.Strings(run.packaged)
	return run
}

func (r pinRun) ok(t *testing.T) pinRun {
	t.Helper()
	if r.code != 0 {
		t.Fatalf("exit %d: %s%s", r.code, r.err, r.out)
	}
	return r
}

func TestPinSelectionRecordsTheSelection(t *testing.T) {
	f := newPinFixture(t)
	run := f.install(t, "", "--components", "zsh,git,mux,nvim", "--pin-selection").ok(t)
	if !sameSet(run.synced, []string{"zsh", "git", "mux", "nvim"}) {
		t.Fatalf("synced %v", run.synced)
	}
	record := f.readRecord(t, f.home)
	components, _ := py.StringList(record.Value("components"))
	for _, name := range []string{"zsh", "git", "mux", "nvim"} {
		if !slices.Contains(components, name) {
			t.Fatalf("%s not recorded", name)
		}
	}
	if findPinnedList(pinnedExtra(record), []string{"zsh", "git", "mux", "nvim"}) == nil {
		t.Fatalf("installed.json did not record the pinned selection outside standard keys: %s", py.Repr(record))
	}
	// A plain partial --components install without --pin-selection pins nothing.
	partial := filepath.Join(f.root, "partial-home")
	os.Mkdir(partial, 0o777)
	if _, err := fixture.ProvideFakeGo(partial, f.repo); err != nil { // git builds forge-task (#307)
		t.Fatal(err)
	}
	if run := f.install(t, partial, "--components", "zsh,git").ok(t); !sameSet(run.synced, []string{"zsh", "git"}) {
		t.Fatalf("synced %v", run.synced)
	}
	if findPinnedList(pinnedExtra(f.readRecord(t, partial)), []string{"zsh", "git"}) != nil {
		t.Fatal("a partial install pinned")
	}
	// A dry run with --pin-selection writes nothing.
	dry := filepath.Join(f.root, "dry-home")
	os.Mkdir(dry, 0o777)
	f.install(t, dry, "--dry-run", "--components", "zsh,git", "--pin-selection").ok(t)
	if _, err := os.Stat(f.recordPath(dry)); err == nil {
		t.Fatal("a dry run wrote the record")
	}
}

func TestPlainInstallUsesPinnedSelectionAndRepinningReplacesIt(t *testing.T) {
	f := newPinFixture(t)
	if run := f.install(t, "", "--components", "zsh,git,mux", "--pin-selection").ok(t); !sameSet(run.synced, []string{"zsh", "git", "mux"}) {
		t.Fatalf("%v", run.synced)
	}
	f.write(t, "dotfiles/git/.gitconfig", "[user]\n\tname = changed\n")
	f.write(t, "dotfiles/claude/.claude/CLAUDE.md", "# changed\n")
	f.commit(t, "update git and claude")
	if run := f.install(t, "").ok(t); !sameSet(run.synced, []string{"zsh", "git", "mux"}) {
		t.Fatalf("%v", run.synced)
	}
	if findPinnedList(pinnedExtra(f.readRecord(t, f.home)), []string{"zsh", "git", "mux"}) == nil {
		t.Fatal("the pin was lost")
	}
	// A partial --components git without --pin-selection keeps the pin.
	f.write(t, "dotfiles/git/.gitconfig", "[user]\n\tname = changed-again\n")
	f.commit(t, "update git again")
	if run := f.install(t, "", "--components", "git").ok(t); !slices.Equal(run.synced, []string{"git"}) {
		t.Fatalf("%v", run.synced)
	}
	if findPinnedList(pinnedExtra(f.readRecord(t, f.home)), []string{"zsh", "git", "mux"}) == nil {
		t.Fatal("a partial install dropped the pin")
	}
	// Re-pinning replaces the pinned selection.
	f.install(t, "", "--components", "zsh,git", "--pin-selection").ok(t)
	if run := f.install(t, "").ok(t); !sameSet(run.synced, []string{"zsh", "git"}) {
		t.Fatalf("%v", run.synced)
	}
}

func TestConfigurationOnlySyncUsesPinnedSelectionAndAnExplicitInstallItsPackages(t *testing.T) {
	f := newPinFixture(t)
	f.install(t, "", "--components", "zsh,git,mux,nvim", "--pin-selection").ok(t)
	f.write(t, "dotfiles/claude/.claude/CLAUDE.md", "# updated\n")
	f.write(t, "tools/mux/bin/lane", "#!/bin/sh\necho mux\n")
	f.write(t, "installer/lib/loomatic_installer/bootstrap_sync.py", "# changed\n")
	f.commit(t, "claude, mux and installer core")
	pinned := []string{"zsh", "git", "mux", "nvim"}
	if run := f.install(t, "", "--skip-dependency-install").ok(t); !sameSet(run.synced, pinned) || len(run.packaged) > 0 {
		t.Fatalf("%v %v", run.synced, run.packaged)
	}
	if run := f.install(t, "").ok(t); !sameSet(run.synced, pinned) || !sameSet(run.packaged, pinned) {
		t.Fatalf("%v %v", run.synced, run.packaged)
	}
}

func TestOverlaySelectionAddsOnTopOfPinnedSelection(t *testing.T) {
	f := newPinFixture(t)
	overlay := filepath.Join(f.root, "overlay")
	writeText(t, filepath.Join(overlay, app.OverlayManifest), "format = 1\n[selection]\ncomponents = [\"posting\"]\n"+
		"[machines.umbrel.selection]\ncomponents = [\"lazydocker\"]\n")
	f.install(t, "", "--components", "zsh,git,mux", "--pin-selection").ok(t)
	f.write(t, "README.md", "v2\n")
	f.commit(t, "v2")
	want := []string{"zsh", "git", "mux", "posting", "lazydocker"}
	run := f.install(t, "", "--overlay", overlay, "--overlay-machine", "umbrel").ok(t)
	if !sameSet(run.synced, want) {
		t.Fatalf("%v", run.synced)
	}
	if record := f.readRecord(t, f.home); !py.Equal(record.Value("overlay"), py.NewObject("path", overlay, "machine", "umbrel")) {
		t.Fatal(py.Repr(record.Value("overlay")))
	}
	f.write(t, "dotfiles/posting/.config/posting/config.yaml", "theme: nord\n")
	f.write(t, "dotfiles/git/.gitconfig", "[user]\n\tname = overlay\n")
	f.write(t, "dotfiles/claude/.claude/CLAUDE.md", "# ignored\n")
	f.commit(t, "posting, git, claude")
	if run := f.install(t, "", "--skip-dependency-install").ok(t); !sameSet(run.synced, want) {
		t.Fatalf("%v", run.synced)
	}
}

func TestUnpinSelectionReturnsMachineToDefaults(t *testing.T) {
	f := newPinFixture(t)
	f.install(t, "", "--components", "zsh,git,mux", "--pin-selection").ok(t)
	f.write(t, "dotfiles/claude/.claude/CLAUDE.md", "# updated\n")
	f.commit(t, "claude change")
	run := f.install(t, "", "--unpin-selection").ok(t)
	defaults := f.defaultComponents(t)
	for _, name := range defaults {
		if !slices.Contains(run.synced, name) {
			t.Fatalf("expected all defaults %v, got %v", defaults, run.synced)
		}
	}
	if record := f.readRecord(t, f.home); findPinnedList(pinnedExtra(record), []string{"zsh", "git", "mux"}) != nil {
		t.Fatalf("installed.json still holds pinned selection after --unpin-selection: %s", py.Repr(record))
	}
	f.write(t, "dotfiles/claude/.claude/CLAUDE.md", "# updated again\n")
	f.commit(t, "claude change 2")
	// And the agent-shell component the default harnesses imply, which the install above installed.
	if run := f.install(t, "", "--skip-dependency-install").ok(t); !sameSet(run.synced, append(slices.Clone(defaults), "agent-shell")) {
		t.Fatalf("%v", run.synced)
	}
	run = f.install(t, "").ok(t)
	for _, name := range defaults {
		if !slices.Contains(run.synced, name) {
			t.Fatalf("%s not synced", name)
		}
	}
}

func TestFailClosedUnknownComponentWhenPinning(t *testing.T) {
	f := newPinFixture(t)
	for _, bad := range []string{"no-such-component", "yazi"} {
		fresh := filepath.Join(f.root, "fresh-"+bad)
		os.Mkdir(fresh, 0o777)
		run := f.install(t, fresh, "--components", "zsh,"+bad, "--pin-selection")
		if run.code != 1 || !strings.Contains(run.err+run.out, bad) || len(run.synced) > 0 {
			t.Fatalf("expected BootstrapError exit 1 for %s, got %d: %s%s", bad, run.code, run.err, run.out)
		}
		if _, err := os.Stat(f.recordPath(fresh)); err == nil {
			t.Fatal("a refused pin wrote the record")
		}
	}
	// Refusing an unknown component preserves an existing valid pin.
	f.install(t, "", "--components", "zsh,git", "--pin-selection").ok(t)
	pinned := f.readRecord(t, f.home)
	f.write(t, "README.md", "v2\n")
	f.commit(t, "v2")
	run := f.install(t, "", "--components", "zsh,no-such-component", "--pin-selection")
	if run.code != 1 || !strings.Contains(run.err+run.out, "no-such-component") || len(run.synced) > 0 ||
		!py.Equal(f.readRecord(t, f.home), pinned) {
		t.Fatalf("exit %d: %s%s", run.code, run.err, run.out)
	}
}

func TestFailClosedUnknownComponentInRecordedPinnedSelection(t *testing.T) {
	f := newPinFixture(t)
	f.install(t, "", "--components", "zsh,git,harlequin", "--pin-selection").ok(t)
	pinned := f.readRecord(t, f.home)
	// Remove [components.harlequin] and its sync roots from the synthetic manifest.
	data, _ := os.ReadFile(filepath.Join(f.repo, "installer/manifest.toml"))
	var kept []string
	skipping := false
	for _, line := range strings.SplitAfter(string(data), "\n") {
		if stripped := strings.TrimSpace(line); strings.HasPrefix(stripped, "[") {
			skipping = stripped == "[components.harlequin]" || stripped == "[[components.harlequin.sync_roots]]"
		}
		if !skipping {
			kept = append(kept, line)
		}
	}
	f.write(t, "installer/manifest.toml", strings.Join(kept, ""))
	f.commit(t, "drop harlequin from manifest")
	for _, args := range [][]string{nil, {"--skip-dependency-install"}} {
		run := f.install(t, "", args...)
		if run.code != 1 || !strings.Contains(run.err+run.out, "harlequin") || len(run.synced) > 0 ||
			!py.Equal(f.readRecord(t, f.home), pinned) {
			t.Fatalf("%v: exit %d: %s%s", args, run.code, run.err, run.out)
		}
	}
	// installed.json's pinned selection itself holds an unknown or removed component name.
	f.copy(t, "installer/manifest.toml")
	f.commit(t, "restore manifest")
	for _, bad := range []string{"no-such-component", "yazi"} {
		tampered := filepath.Join(f.root, "tampered-"+bad)
		os.Mkdir(tampered, 0o777)
		if _, err := fixture.ProvideFakeGo(tampered, f.repo); err != nil { // git builds forge-task (#307)
			t.Fatal(err)
		}
		f.install(t, tampered, "--components", "zsh,git", "--pin-selection").ok(t)
		record := f.readRecord(t, tampered)
		extra := pinnedExtra(record)
		if !replacePinnedItem(extra, "git", bad) {
			t.Fatalf("could not locate pinned list in %s", py.Repr(record))
		}
		record.Update(extra)
		writeText(t, f.recordPath(tampered), py.MustDumps(record, py.DumpOptions{}))
		for _, args := range [][]string{nil, {"--skip-dependency-install"}} {
			run := f.install(t, tampered, args...)
			if run.code != 1 || !strings.Contains(run.err+run.out, bad) || len(run.synced) > 0 ||
				!py.Equal(f.readRecord(t, tampered), record) {
				t.Fatalf("%s %v: exit %d: %s%s", bad, args, run.code, run.err, run.out)
			}
		}
	}
}
