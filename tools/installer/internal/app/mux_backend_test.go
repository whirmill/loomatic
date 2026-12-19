package app

// test_bootstrap_mux_backend.py's install tests: `install --mux-backend rex|herdr` writes this machine's backend only
// when asked (backed up, other keys kept), never breaking --yes or the configuration-only sync. Its command-line test
// is in the syncmain package, its selector tests in the tui package.

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

const muxConfig = ".config/loomux/config.toml"

type muxFixture struct {
	root, home, repo, config string
	manifest                 *py.Object
}

func newMuxFixture(t *testing.T) *muxFixture {
	root := tempHome(t)
	f := &muxFixture{root, filepath.Join(root, "home"), filepath.Join(root, "repo"), filepath.Join(root, "home", muxConfig),
		py.NewObject("components", py.NewObject("single", py.NewObject("kind", "sync", "sync_roots",
			[]any{py.NewObject("source", "source", "target", "~/.managed", "type", "file")})))}
	writeFile(t, filepath.Join(f.repo, "source"), []byte("managed\n"), 0o644)
	if err := os.MkdirAll(f.home, 0o777); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	unsetenv(t, "XDG_CONFIG_HOME")
	return f
}

func (f *muxFixture) app(t *testing.T, dryRun bool) *testApp {
	var out, errs strings.Builder
	a, err := New(f.repo, f.home, f.manifest, dryRun, Deps{Stdout: &out, Stderr: &errs})
	if err != nil {
		t.Fatal(err)
	}
	return &testApp{a, nil, nil}
}

func (f *muxFixture) install(t *testing.T, a *App, backend string) string {
	var out strings.Builder
	a.Runner.Out, a.stdout = &out, &out
	if backend != "" {
		if err := a.SetMuxBackend(backend); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.ApplyInstall([]string{"single"}, true); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	return out.String()
}

func mode(t *testing.T, path string) fs.FileMode {
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func TestTheChoiceIsWrittenWithOtherKeysKeptAndABackup(t *testing.T) {
	f := newMuxFixture(t)
	output := f.install(t, f.app(t, false).App, "herdr")
	if !strings.Contains(output, "Writing the mux backend choice to "+f.config) {
		t.Fatal(output)
	}
	if got := string(readFile(t, f.config)); got != "backend = \"herdr\"\n" || mode(t, f.config) != 0o644 {
		t.Fatalf("%q %o", got, mode(t, f.config))
	}
	if ConfiguredMuxBackend(f.home, os.LookupEnv) != "herdr" {
		t.Fatal("the configured backend is not herdr")
	}
	writeFile(t, f.config, []byte("# mine\nbackend = \"herdr\"\nother = 1\n"), 0o600)
	os.Chmod(f.config, 0o600)
	f.install(t, f.app(t, false).App, "rex")
	if got := string(readFile(t, f.config)); got != "# mine\nbackend = \"rex\"\nother = 1\n" {
		t.Fatalf("%q", got)
	}
	if mode(t, f.config) != 0o600 {
		t.Fatal("looser than the file it replaces")
	}
	var backups []string
	_ = filepath.WalkDir(filepath.Join(f.home, ".local/state/loomatic/backups"), func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Name() == "config.toml" {
			backups = append(backups, string(readFile(t, path)))
		}
		return nil
	})
	if !slices.Contains(backups, "# mine\nbackend = \"herdr\"\nother = 1\n") {
		t.Fatalf("backups %q", backups)
	}
	output = f.install(t, f.app(t, false).App, "rex")
	if !strings.Contains(output, "already sets backend") || strings.Contains(output, "Writing the mux backend choice") {
		t.Fatal(output)
	}
}

func TestWithoutTheFlagNothingIsWrittenAndTheNextStepSaysHow(t *testing.T) {
	f := newMuxFixture(t)
	output := f.install(t, f.app(t, false).App, "")
	if fileExists(f.config) || strings.Contains(output, "loomux backend set") {
		t.Fatal(output)
	}
	next := func() string {
		var out strings.Builder
		a := f.app(t, false)
		a.stdout = &out
		a.PrintNextSteps([]string{"mux"})
		return out.String()
	}
	steps := next()
	if !strings.Contains(steps, "loomux backend set rex|herdr") ||
		!strings.Contains(steps, "on Linux, Herdr is the local terminal UI and Rex a server") || fileExists(f.config) {
		t.Fatal(steps)
	}
	writeFile(t, f.config, []byte("backend = \"rex\"\n"), 0o644)
	if strings.Contains(next(), "loomux backend set") {
		t.Fatal("the next step is named although the home sets a backend")
	}
}

func TestADryRunLeavesTheMuxFileAsItWas(t *testing.T) {
	f := newMuxFixture(t)
	f.install(t, f.app(t, true).App, "rex")
	if fileExists(filepath.Dir(f.config)) {
		t.Fatal("a dry run created the mux config directory")
	}
}

func TestMuxRefusalsHappenBeforeAnythingIsWritten(t *testing.T) {
	f := newMuxFixture(t)
	a := f.app(t, false)
	expect := func(err error, text string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), text) {
			t.Fatalf("got %v, want %q", err, text)
		}
	}
	expect(a.SetMuxBackend("tmux"), "expected one of rex, herdr")
	writeFile(t, f.config, []byte("backend = \n"), 0o644)
	expect(a.SetMuxBackend("rex"), "cannot read")
	os.Remove(f.config)
	if err := os.Symlink(filepath.Join(f.root, "elsewhere.toml"), f.config); err != nil {
		t.Fatal(err)
	}
	expect(a.SetMuxBackend("rex"), "symlink")
	os.Remove(f.config)
	overlay := filepath.Join(f.root, "overlay")
	writeFile(t, filepath.Join(overlay, OverlayManifest),
		[]byte("format = 1\n[files]\n\"~/.config/loomux/config.toml\" = \"mux.toml\"\n"), 0o644)
	writeFile(t, filepath.Join(overlay, "mux.toml"), []byte("backend = \"herdr\"\n"), 0o644)
	a.Runner.Out = &strings.Builder{}
	if _, err := a.SetOverlay(overlay, ""); err != nil {
		t.Fatal(err)
	}
	expect(a.SetMuxBackend("rex"), "both write")
	if fileExists(f.config) {
		t.Fatal("a refusal wrote the config")
	}
}

func TestXdgConfigHomeIsHonouredInsideTheHomeOnly(t *testing.T) {
	f := newMuxFixture(t)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(f.home, "xdg"))
	f.install(t, f.app(t, false).App, "herdr")
	if got := string(readFile(t, filepath.Join(f.home, "xdg/loomux/config.toml"))); got != "backend = \"herdr\"\n" {
		t.Fatalf("%q", got)
	}
	if ConfiguredMuxBackend(f.home, os.LookupEnv) != "herdr" || fileExists(f.config) {
		t.Fatal("the XDG config is not the one read, or ~/.config was written")
	}
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(f.root, "outside"))
	if err := f.app(t, false).SetMuxBackend("rex"); err == nil || !strings.Contains(err.Error(), "outside --home") {
		t.Fatalf("got %v", err)
	}
}

// test_bootstrap_mux_backend.py::...::test_the_former_config_is_read_and_the_choice_written_to_the_loomux_one (#310).
func TestTheFormerConfigIsReadAndTheChoiceWrittenToTheLoomuxOne(t *testing.T) {
	f := newMuxFixture(t)
	former := filepath.Join(f.home, ".config/mux/config.toml")
	writeFile(t, former, []byte("# mine\nbackend = \"rex\"\nother = 1\n"), 0o644)
	if got := ConfiguredMuxBackend(f.home, os.LookupEnv); got != "rex" {
		t.Fatalf("configured %q", got)
	}
	output := f.install(t, f.app(t, false).App, "rex") // the same choice: still copied to the loomux config
	if !strings.Contains(output, "Writing the mux backend choice to "+f.config) ||
		string(readFile(t, f.config)) != "# mine\nbackend = \"rex\"\nother = 1\n" {
		t.Fatal(output)
	}
	f.install(t, f.app(t, false).App, "herdr")
	if string(readFile(t, f.config)) != "# mine\nbackend = \"herdr\"\nother = 1\n" ||
		string(readFile(t, former)) != "# mine\nbackend = \"rex\"\nother = 1\n" ||
		ConfiguredMuxBackend(f.home, os.LookupEnv) != "herdr" {
		t.Fatal("the loomux config")
	}
}
