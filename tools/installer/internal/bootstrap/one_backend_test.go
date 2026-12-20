package bootstrap

// test_one_backend_per_machine.py: one multiplexer backend per machine (#239). The default selection installs the
// backend the machine is told (install --mux-backend, else the remembered overlay's mux config, else
// ~/.config/loomux/config.toml, else the install profile's mux_backend) and none when nothing tells it; a backend a home
// already has stays selected. The selection runs as dry runs with the sync recorded (app.Deps.Sync). The
// configuration-only sync test is in the syncmain package.

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/app"
	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
	"github.com/whirmill/loomatic/tools/installer/internal/platforms"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/tui"
)

var muxBackends = []string{"rex", "herdr"}

const (
	muxConfig = ".config/loomux/config.toml"
	noneLine  = "[bootstrap] Multiplexer backend: none installed, nothing chose one (there is no built-in one); choose it with"
)

// cleanEnv is the process environment without the XDG, Loomatic and mux variables, for home.
func cleanEnv(home string) []string {
	var env []string
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "XDG_") || strings.HasPrefix(name, "LOOMATIC_") || strings.HasPrefix(name, "MUX_") ||
			name == "CODEX_HOME" || name == "HOME" || name == "CLAUDE_CONFIG_DIR" || name == "PATH" {
			continue
		}
		env = append(env, entry)
	}
	return append(env, "HOME="+home, "CLAUDE_CONFIG_DIR=", "PATH="+gokit.SystemPath(),
		"LOOMATIC_REX_AGENT_SETUP=0", "LOOMATIC_HERDR_AGENT_SETUP=0")
}

type backendHome struct {
	root, home, repo string
	manifest         *py.Object
}

func newBackendHome(t *testing.T) *backendHome {
	repo, err := fixture.FixtureRepo()
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.MkdirTemp("", "h")
	t.Cleanup(func() { os.RemoveAll(raw) })
	root, _ := filepath.EvalSymlinks(raw)
	home := filepath.Join(root, "home")
	os.Mkdir(home, 0o777)
	manifestData, err := app.LoadManifest(filepath.Join(repo, "installer/manifest.toml"))
	if err != nil {
		t.Fatal(err)
	}
	return &backendHome{root, home, repo, manifestData}
}

func writeText(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// selectComponents is the components an install --dry-run (--yes unless selector) syncs, and its output.
func (h *backendHome) selectComponents(t *testing.T, platform platforms.Platform, selector func(*tui.Model) ([]string, error),
	extra ...string) ([]string, string) {
	t.Helper()
	var synced []string
	var out bytes.Buffer
	argv := []string{"install"}
	if selector == nil {
		argv = append(argv, "--yes")
	}
	argv = append(append(argv, "--dry-run", "--home", h.home), extra...)
	deps := Deps{Root: h.repo, App: app.Deps{Environ: cleanEnv(h.home), Stdout: &out, Stderr: &out, Platform: &platform,
		Stubs: &app.Stubs{Sync: func(_ *app.App, name string) error { synced = append(synced, name); return nil }}}}
	if selector != nil {
		deps.Selector = selector
		deps.Interactive = func() bool { return true }
	}
	args, code, ok := Parse(argv, deps)
	if !ok {
		t.Fatalf("parse exit %d: %s", code, out.String())
	}
	code, err := Run(args, deps)
	if err != nil {
		t.Fatalf("install --dry-run failed: %v\n%s", err, out.String())
	}
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	return synced, out.String()
}

func backendsOf(synced []string) []string {
	var out []string
	for _, name := range synced {
		if slices.Contains(muxBackends, name) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

func sameStrings(got, want []string) bool {
	return len(got) == len(want) && (len(got) == 0 || reflect.DeepEqual(got, want))
}

func TestNoDefaultNamesABackend(t *testing.T) {
	h := newBackendHome(t)
	defaults := py.Dict(py.Dict(h.manifest.Value("defaults")).Value("components"))
	for _, platform := range defaults.Keys() {
		names, _ := py.StringList(defaults.Value(platform))
		for _, backend := range muxBackends {
			if slices.Contains(names, backend) {
				t.Fatalf("a backend is a built-in %s default", platform)
			}
		}
	}
	for _, name := range muxBackends {
		if !py.Equal(py.Dict(py.Dict(h.manifest.Value("components")).Value(name)).Value("installed_marker"),
			"~/.local/state/loomatic/"+name+".installed") {
			t.Fatalf("%s's marker", name)
		}
	}
}

func TestAMachineToldNothingInstallsNoBackendAndSaysHowToChoose(t *testing.T) {
	for _, platform := range []platforms.Platform{platforms.MacOS, platforms.Linux} {
		h := newBackendHome(t)
		synced, output := h.selectComponents(t, platform, nil)
		if len(backendsOf(synced)) > 0 {
			t.Fatalf("%s: backends %v", platform.Key, synced)
		}
		for _, name := range []string{"mux", "zsh", "git", "claude"} {
			if !slices.Contains(synced, name) {
				t.Fatalf("%s: %s not synced: %v", platform.Key, name, synced)
			}
		}
		if !strings.Contains(output, noneLine+" install --yes --mux-backend rex|herdr") ||
			strings.Contains(output, "github:herdrdev/herdr") || strings.Contains(output, "http:rex") {
			t.Fatalf("%s: %s", platform.Key, output)
		}
		if entries, _ := os.ReadDir(h.home); len(entries) > 0 {
			t.Fatalf("a dry run writes nothing: %v", entries)
		}
	}
}

func TestInstallMuxBackendSelectsThatBackendOnly(t *testing.T) {
	packages := map[string]string{"rex": "http:rex", "herdr": "github:herdrdev/herdr"}
	for backend, other := range map[string]string{"rex": "herdr", "herdr": "rex"} {
		h := newBackendHome(t)
		synced, output := h.selectComponents(t, platforms.Linux, nil, "--mux-backend", backend)
		if !sameStrings(backendsOf(synced), []string{backend}) || strings.Contains(output, noneLine) {
			t.Fatalf("%s: %v\n%s", backend, synced, output)
		}
		step := ""
		for _, line := range strings.Split(output, "\n") {
			if strings.Contains(line, "mise install --locked") {
				step = line
				break
			}
		}
		if !strings.Contains(step, packages[backend]) || strings.Contains(step, packages[other]) {
			t.Fatalf("%s: step %q", backend, step)
		}
	}
}

func TestTheHomesMuxConfigTellsTheBackend(t *testing.T) {
	h := newBackendHome(t)
	writeText(t, filepath.Join(h.home, muxConfig), "backend = \"herdr\"\n")
	synced, output := h.selectComponents(t, platforms.Linux, nil)
	if !sameStrings(backendsOf(synced), []string{"herdr"}) || strings.Contains(output, noneLine) {
		t.Fatalf("%v", synced)
	}
	// --mux-backend wins over the file.
	if synced, _ := h.selectComponents(t, platforms.Linux, nil, "--mux-backend", "rex"); !sameStrings(backendsOf(synced), []string{"rex"}) {
		t.Fatalf("%v", synced)
	}
}

func (h *backendHome) overlay(t *testing.T, backend string) string {
	overlay := filepath.Join(h.root, "overlay")
	writeText(t, filepath.Join(overlay, "mux.toml"), "backend = \""+backend+"\"\n")
	writeText(t, filepath.Join(overlay, "loomatic-overlay.toml"), "format = 1\n\n[files]\n\"~/.config/loomux/config.toml\" = \"mux.toml\"\n")
	return overlay
}

func TestTheOverlaysMuxConfigTellsTheBackend(t *testing.T) {
	h := newBackendHome(t)
	synced, output := h.selectComponents(t, platforms.Linux, nil, "--overlay", h.overlay(t, "rex"))
	if !sameStrings(backendsOf(synced), []string{"rex"}) || strings.Contains(output, noneLine) {
		t.Fatalf("%v", synced)
	}
}

func TestTheOverlaysMuxConfigWinsOverTheHomes(t *testing.T) {
	h := newBackendHome(t)
	writeText(t, filepath.Join(h.home, muxConfig), "backend = \"herdr\"\n")
	if synced, _ := h.selectComponents(t, platforms.Linux, nil, "--overlay", h.overlay(t, "rex")); !sameStrings(backendsOf(synced), []string{"rex"}) {
		t.Fatalf("%v", synced)
	}
}

func (h *backendHome) app(t *testing.T) *app.App {
	var out bytes.Buffer
	linux := platforms.Linux
	a, err := app.New(h.repo, h.home, h.manifest, true, app.Deps{Environ: cleanEnv(h.home), Stdout: &out, Stderr: &out,
		Platform: &linux})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestTheHomesMuxConfigWinsOverTheProfilesBackend(t *testing.T) {
	h := newBackendHome(t)
	writeText(t, filepath.Join(h.home, muxConfig), "backend = \"rex\"\n")
	a := h.app(t)
	a.Profile = &app.Profile{Name: "owner", Description: "An owner's profile.", PackageSteps: true, MuxBackend: "herdr"}
	if got := a.MachineMuxBackend(""); got != "rex" {
		t.Fatalf("machine backend %q", got)
	}
	if got := backendsOf(a.DefaultComponents(nil)); !sameStrings(got, []string{"rex"}) {
		t.Fatalf("%v", got)
	}
}

func TestAProfileMayNameItsBackend(t *testing.T) {
	h := newBackendHome(t)
	a := h.app(t)
	if got := backendsOf(a.DefaultComponents(nil)); len(got) > 0 {
		t.Fatalf("%v", got)
	}
	a.Profile = &app.Profile{Name: "owner", Description: "An owner's profile.", PackageSteps: true, MuxBackend: "herdr"}
	if got := a.DefaultComponents(nil); !slices.Contains(got, "herdr") || slices.Contains(got, "rex") {
		t.Fatalf("%v", got)
	}
	// The machine's own choice wins over the profile's.
	a.ToldMuxBackend = "rex"
	if got := backendsOf(a.DefaultComponents(nil)); !sameStrings(got, []string{"rex"}) {
		t.Fatalf("%v", got)
	}
}

func TestProfileBackendsAreValidated(t *testing.T) {
	h := newBackendHome(t)
	base := func() *py.Object {
		return py.NewObject("description", "d", "components", []any{"zsh"}, "package_steps", false)
	}
	for _, item := range []struct {
		data    *py.Object
		message string
	}{{base().Set("mux_backend", "tmux"), "mux_backend must be one of rex, herdr"},
		{base().Set("mux_backend", "rex").Set("manual", []any{py.NewObject("name", "the Herdr TUI", "commands",
			[]any{"herdr"}, "step", "docs")}), "names the other backend"}} {
		if _, err := app.ParseProfile("p", item.data, h.manifest, "p.toml"); err == nil || !strings.Contains(err.Error(), item.message) {
			t.Fatalf("got %v", err)
		}
	}
	profile, err := app.ParseProfile("p", base().Set("mux_backend", "rex"), h.manifest, "p.toml")
	if err != nil || profile.MuxBackend != "rex" {
		t.Fatalf("%v %v", profile, err)
	}
}

// recordingSelector cycles the mux backend choice to choice and returns the selected components; offers records
// whether the selector offered the choice.
func recordingSelector(choice string, offers *[]bool) func(*tui.Model) ([]string, error) {
	return func(model *tui.Model) ([]string, error) {
		*offers = append(*offers, model.OfferMuxBackend)
		for model.OfferMuxBackend && model.MuxBackend != choice {
			model.CycleMuxBackend()
		}
		var out []string
		for _, item := range model.Items {
			if item.Section == "component" && model.Selected[item.Name] {
				out = append(out, item.Name)
			}
		}
		return out, nil
	}
}

func TestAnInteractiveInstallToldNothingAsksAndInstallsTheAnswer(t *testing.T) {
	h := newBackendHome(t)
	var offers []bool
	synced, output := h.selectComponents(t, platforms.Linux, recordingSelector("herdr", &offers))
	if !reflect.DeepEqual(offers, []bool{true}) || !sameStrings(backendsOf(synced), []string{"herdr"}) ||
		!strings.Contains(output, "backend = \"herdr\"") {
		t.Fatalf("offers %v, synced %v\n%s", offers, synced, output)
	}
}

func TestAnInteractiveInstallToldABackendDoesNotAsk(t *testing.T) {
	h := newBackendHome(t)
	var offers []bool
	synced, _ := h.selectComponents(t, platforms.Linux, recordingSelector("", &offers), "--mux-backend", "rex")
	if !reflect.DeepEqual(offers, []bool{false}) || !sameStrings(backendsOf(synced), []string{"rex"}) {
		t.Fatalf("offers %v, synced %v", offers, synced)
	}
}

func TestAnInteractiveInstallWhoseOverlayTellsTheBackendDoesNotAsk(t *testing.T) {
	h := newBackendHome(t)
	var offers []bool
	synced, _ := h.selectComponents(t, platforms.Linux, recordingSelector("", &offers), "--overlay", h.overlay(t, "herdr"))
	if !reflect.DeepEqual(offers, []bool{false}) || !sameStrings(backendsOf(synced), []string{"herdr"}) {
		t.Fatalf("offers %v, synced %v", offers, synced)
	}
}

func selected(model *tui.Model) []string {
	var out []string
	for name, on := range model.Selected {
		if on {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

func TestTheChoiceSelectsItsComponentAndTakesBackTheOneItSelected(t *testing.T) {
	var items []tui.Item
	for _, name := range []string{"herdr", "mux", "rex"} {
		items = append(items, tui.Item{Name: name, Section: "component", Group: "shell"})
	}
	model := tui.New(items, []string{"mux"}, map[string]string{"os": "linux", "package_manager": "apt"}, true)
	type state struct {
		backend  string
		selected []string
	}
	cycle := func() []state {
		var seen []state
		for range 3 {
			model.CycleMuxBackend()
			seen = append(seen, state{model.MuxBackend, selected(model)})
		}
		return seen
	}
	// The third cycle returns to not set and takes back the herdr the second one selected.
	if got := cycle(); !reflect.DeepEqual(got, []state{{"rex", []string{"mux", "rex"}}, {"herdr", []string{"herdr", "mux"}},
		{"", []string{"mux"}}}) {
		t.Fatalf("%v", got)
	}
	// A backend selected by hand stays through every cycle, back to not set included.
	model.Selected["herdr"] = true
	if got := cycle(); !reflect.DeepEqual(got, []state{{"rex", []string{"herdr", "mux", "rex"}},
		{"herdr", []string{"herdr", "mux"}}, {"", []string{"herdr", "mux"}}}) {
		t.Fatalf("%v", got)
	}
}

// press is the selector after keys (then Enter), through its key loop on a screen of 40x120 (no terminal).
func press(t *testing.T, keys string, index int) *tui.Model {
	var items []tui.Item
	for _, name := range []string{"herdr", "mux", "rex"} {
		items = append(items, tui.Item{Name: name, DisplayName: name, Section: "component", Group: "shell", Strategy: "sync"})
	}
	model := tui.New(items, []string{"mux"}, map[string]string{"os": "linux", "package_manager": "apt"}, true)
	model.Index = index
	for _, key := range append([]rune(keys), 10) {
		model.Draw(tui.NewScreen(40, 120, false))
		if model.Key(int(key)) {
			break
		}
	}
	if !model.Applied {
		t.Fatal("not applied")
	}
	return model
}

func TestAResetKeyThatDropsTheChosenBackendDropsTheChoice(t *testing.T) {
	if model := press(t, "m", 0); model.MuxBackend != "rex" || !reflect.DeepEqual(selected(model), []string{"mux", "rex"}) {
		t.Fatalf("%q %v", model.MuxBackend, selected(model))
	}
	for _, key := range "drn" {
		if model := press(t, "m"+string(key), 0); model.Selected["rex"] || model.MuxBackend != "" {
			t.Fatalf("%c: %q %v", key, model.MuxBackend, selected(model))
		}
	}
	// a (all) keeps the chosen backend's component, so the choice stays; Space on it (index 2) drops both.
	if model := press(t, "ma", 0); model.MuxBackend != "rex" {
		t.Fatalf("%q", model.MuxBackend)
	}
	if model := press(t, "ma ", 2); model.MuxBackend != "" || model.Selected["rex"] {
		t.Fatalf("%q %v", model.MuxBackend, selected(model))
	}
}

func writeBackendRecord(t *testing.T, home string, record *py.Object) {
	record = py.NewObject("format", int64(1), "dependencies", []any{}).Update(record)
	writeText(t, filepath.Join(home, app.InstallRecord), py.MustDumps(record, py.DumpOptions{}))
}

func TestADevelopmentMachineKeepsBothBackends(t *testing.T) {
	h := newBackendHome(t)
	writeBackendRecord(t, h.home, py.NewObject("components", []any{"git", "herdr", "mux", "rex", "zsh"}))
	for _, extra := range [][]string{nil, {"--mux-backend", "rex"}} {
		synced, output := h.selectComponents(t, platforms.Linux, nil, extra...)
		if !sameStrings(backendsOf(synced), []string{"herdr", "rex"}) || strings.Contains(output, noneLine) {
			t.Fatalf("%v: %v", extra, synced)
		}
	}
	if _, output := h.selectComponents(t, platforms.Linux, nil, "--mux-backend", "rex"); !strings.Contains(output,
		"[bootstrap] Multiplexer backends this home has: also syncing herdr") {
		t.Fatal(output)
	}
}

func TestABackendShownOnlyByItsMarkerStays(t *testing.T) {
	h := newBackendHome(t)
	writeText(t, filepath.Join(h.home, ".local/state/loomatic/herdr.installed"), "herdr installed by loomatic bootstrap\n")
	if synced, _ := h.selectComponents(t, platforms.Linux, nil); !sameStrings(backendsOf(synced), []string{"herdr"}) {
		t.Fatalf("%v", synced)
	}
}

func TestAPinnedSelectionSaysWhatTheMachineHas(t *testing.T) {
	h := newBackendHome(t)
	writeBackendRecord(t, h.home, py.NewObject("components", []any{"herdr", "zsh"}, "pinned_components", []any{"zsh"}))
	if synced, _ := h.selectComponents(t, platforms.Linux, nil); len(backendsOf(synced)) > 0 {
		t.Fatalf("%v", synced)
	}
}
