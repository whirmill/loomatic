package app

// test_herdr_bootstrap.py: the Herdr preferences sync never owns runtime sessions or installed integrations.

import (
	"bytes"
	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/runner"
)

// recordRuns makes the app's runner record its commands instead of running them (patch.object(app.runner, "run")).
func recordRuns(a *testApp, code int) *[]runner.Options {
	var calls []runner.Options
	commands := &[][]string{}
	a.Runner.Fake = func(command []string, options runner.Options) (runner.Result, error) {
		*commands = append(*commands, command)
		calls = append(calls, options)
		return runner.Result{Command: command, ReturnCode: code}, nil
	}
	return &calls
}

func TestUserSelectedNativePreferences(t *testing.T) {
	repo := fixtureRepo(t)
	config, err := py.LoadsTOML(string(readFile(t, filepath.Join(repo, "dotfiles/herdr/.config/herdr/config.toml"))))
	if err != nil {
		t.Fatal(err)
	}
	ui := py.Dict(config.Value("ui"))
	manifestData := loadManifest(t, repo)
	check := func(ok bool, what string) {
		t.Helper()
		if !ok {
			t.Fatal(what)
		}
	}
	check(py.Equal(ui.Value("status_indicators"), "symbols"), "status_indicators")
	check(py.Equal(ui.Value("toast"), py.NewObject("delivery", "herdr")), "toast delivery")
	check(!strings.Contains(py.Str(py.Dict(manifestData.Value("components")).Value("herdr")), "terminal-notifier"),
		"terminal-notifier")
	check(py.Equal(config.Value("theme"), py.NewObject("name", "dracula", "auto_switch", false)), "theme")
	check(config.Value("onboarding") == false, "onboarding")
	check(!ui.Has("sound"), "sound")
	for _, section := range []string{"session", "terminal", "update", "keys"} {
		check(!config.Has(section), section)
	}
	defaults := py.Dict(py.Dict(manifestData.Value("defaults")).Value("components"))
	for _, platform := range []string{"darwin", "linux", "default"} {
		names, _ := py.StringList(defaults.Value(platform))
		check(!slices.Contains(names, "herdr"), "herdr is a default on "+platform)
	}
	for _, field := range []string{"pane_borders", "pane_gaps", "pane_scrollbars", "hide_tab_bar_when_single_tab"} {
		check(!ui.Has(field), "Keep native layout defaults: "+field)
	}
	sidebar := py.Dict(ui.Value("sidebar"))
	check(reflect.DeepEqual(sidebar.Keys(), []string{"agents"}), "sidebar keys")
	want := py.NewObject("rows_by_agent", py.NewObject("pi", []any{[]any{"state_icon", "machine", "workspace", "tab"},
		[]any{"agent"}, []any{py.NewObject("token", "$activity", "dim", true)}}))
	check(py.Equal(sidebar.Value("agents"), want), "sidebar agents")
}

func TestSyncBackupRepeatAndRuntimePreservation(t *testing.T) {
	repo := fixtureRepo(t)
	home := tempHome(t)
	root := filepath.Join(home, ".config/herdr")
	config := filepath.Join(root, "config.toml")
	writeFile(t, config, []byte("onboarding = false\n"), 0o644)
	protected := map[string]string{"sessions/example/state.json": "opaque session", "machines.json": "opaque local machines",
		"herdr.log": "local log", "custom-hook.sh": "local integration"}
	for name, body := range protected {
		writeFile(t, filepath.Join(root, name), []byte(body), 0o644)
	}
	source := readFile(t, filepath.Join(repo, "dotfiles/herdr/.config/herdr/config.toml"))
	// via-egress is a Go command (#308): the pinned Go, stood in for.
	if _, err := fixture.ProvideFakeGo(home, repo); err != nil {
		t.Fatal(err)
	}
	a := newTestApp(t, repo, home, false, nil)
	var ran [][]string
	a.Runner.Fake = func(command []string, options runner.Options) (runner.Result, error) {
		if !runsGo(t, command, options) {
			ran = append(ran, command)
		}
		return runner.Result{}, nil
	}
	installComponents(t, a, "herdr")
	if len(ran) > 0 {
		t.Fatalf("no launch/reload/stop, notifications or sound, only via-egress's go build: %v", ran)
	}
	if !bytes.Equal(readFile(t, config), source) {
		t.Fatal("config.toml is not the baseline")
	}
	if info, _ := os.Lstat(config); info.Mode()&os.ModeSymlink != 0 {
		t.Fatal("config.toml is a link")
	}
	// herdr-service and herdr-job: links to the loomux binary its go sync root builds (#310).
	if got := string(readFile(t, filepath.Join(home, ".local/bin/loomux"))); got != "fixture go build\n" {
		t.Fatalf("loomux: %q", got)
	}
	for _, name := range []string{"herdr-service", "herdr-job"} {
		tool := filepath.Join(home, ".local/bin", name)
		if link, err := os.Readlink(tool); err != nil || link != "loomux" {
			t.Fatalf("%s -> %q %v", name, link, err)
		}
		if info, _ := os.Stat(tool); info.Mode()&0o111 == 0 {
			t.Fatalf("%s is not executable", name)
		}
	}
	// via-egress: its go sync root's build (the stand-in go's output), never a Python launcher.
	egress := filepath.Join(home, ".local/bin/via-egress")
	if got := string(readFile(t, egress)); got != "fixture go build\n" {
		t.Fatalf("via-egress: %q", got)
	}
	if info, _ := os.Stat(egress); info.Mode()&0o111 == 0 {
		t.Fatal("via-egress is not executable")
	}
	if got := string(readFile(t, filepath.Join(a.BackupDir, ".config/herdr/config.toml"))); got != "onboarding = false\n" {
		t.Fatalf("backup %q", got)
	}
	for name, body := range protected {
		if string(readFile(t, filepath.Join(root, name))) != body {
			t.Fatalf("%s changed", name)
		}
	}
	installComponents(t, newTestApp(t, repo, home, false, nil), "herdr")
	if !bytes.Equal(readFile(t, config), source) {
		t.Fatal("config.toml is not the baseline after a repeat")
	}
	for name, body := range protected {
		if string(readFile(t, filepath.Join(root, name))) != body {
			t.Fatalf("%s changed on a repeat", name)
		}
	}
}

// test_herdr_bootstrap.py::test_lane_is_a_link_to_the_mux_components_loomux_binary (#310).
func TestLaneIsALinkToTheMuxComponentsLoomuxBinary(t *testing.T) {
	repo := fixtureRepo(t)
	home := tempHome(t)
	if _, err := fixture.ProvideFakeGo(home, repo); err != nil {
		t.Fatal(err)
	}
	a := newTestApp(t, repo, home, false, nil)
	a.Runner.Fake = func(command []string, options runner.Options) (runner.Result, error) {
		runsGo(t, command, options)
		return runner.Result{}, nil
	}
	installComponents(t, a, "herdr", "mux") // lane is the mux component's
	if link, err := os.Readlink(filepath.Join(home, ".local/bin/lane")); err != nil || link != "loomux" {
		t.Fatalf("lane -> %q %v", link, err)
	}
	if got := string(readFile(t, filepath.Join(home, ".local/bin/lane"))); got != "fixture go build\n" {
		t.Fatalf("lane runs %q", got)
	}
	if fileExists(filepath.Join(home, ".local/lib/mux")) {
		t.Fatal("a Python library installed") // no Python library any more (#310)
	}
}

func TestPluginsAreSyncedAndLinkedOnlyForTheRealHome(t *testing.T) {
	repo := fixtureRepo(t)
	home := tempHome(t)
	// via-egress is a Go command (#308): the pinned Go, stood in for.
	if _, err := fixture.ProvideFakeGo(home, repo); err != nil {
		t.Fatal(err)
	}
	a := newTestApp(t, repo, home, false, nil)
	var ran [][]string
	var options []runner.Options
	a.Runner.Fake = func(command []string, option runner.Options) (runner.Result, error) {
		if !runsGo(t, command, option) {
			ran, options = append(ran, command), append(options, option)
		}
		return runner.Result{}, nil
	}
	installComponents(t, a, "herdr")
	if len(ran) > 0 {
		t.Fatalf("a temporary home never touches the live Herdr server: %v", ran)
	}
	t.Setenv("HOME", home)
	if err := a.LinkHerdrPlugins(); err != nil || len(ran) > 0 {
		t.Fatalf("HOME pointing at it does not make it the real home: %v, %v", ran, err)
	}
	var plugins []string
	for _, name := range []string{"autoname", "laneguard"} {
		plugin := filepath.Join(home, ".local/share/herdr/plugins", name)
		plugins = append(plugins, plugin)
		manifest := readFile(t, filepath.Join(plugin, "herdr-plugin.toml"))
		if !bytes.Equal(manifest, readFile(t, filepath.Join(repo, "tools/loomux/herdr-plugins", name, "herdr-plugin.toml"))) {
			t.Fatalf("%s's manifest differs", name)
		}
		if entries, _ := os.ReadDir(plugin); len(entries) != 1 {
			t.Fatalf("%s holds more than its manifest: %v", name, entries)
		}
		// Each event runs the loomux binary's entry, and nothing while it is not installed (#310).
		table, err := py.LoadsTOML(string(manifest))
		if err != nil {
			t.Fatal(err)
		}
		for _, event := range py.Iter(table.Value("events")) {
			command, _ := py.StringList(py.Dict(event).Value("command"))
			if len(command) != 3 || command[0] != "/bin/sh" || command[1] != "-c" || !strings.HasPrefix(command[2],
				`b="$HOME/.local/bin/loomux"; [ -f "$b" ] && [ -x "$b" ] || exit 0; exec "$b" --as=`) {
				t.Fatalf("%s: %q", name, command)
			}
		}
	}
	if fileExists(filepath.Join(home, ".local/lib/herdr/herdr_events.py")) {
		t.Fatal("the herdr component installed herdr_events.py")
	}
	var calls [][]string
	for _, plugin := range plugins {
		calls = append(calls, []string{"herdr", "plugin", "link", plugin})
	}
	fakeBin := filepath.Join(home, "fake-bin")
	writeFile(t, filepath.Join(fakeBin, "herdr"), []byte("#!/bin/sh\nsleep 5\n"), 0o755)
	t.Setenv("PATH", fakeBin+":"+gokit.SystemPath())
	a.userHome = home // the password database names this home
	for _, test := range []struct {
		code    int
		message string
	}{{0, ""}, {1, "Herdr server not reachable"}, {124, "Herdr server not reachable"}} {
		ran, options = nil, nil
		a.out.Reset()
		a.Runner.Fake = func(command []string, option runner.Options) (runner.Result, error) {
			ran, options = append(ran, command), append(options, option)
			return runner.Result{Command: command, ReturnCode: test.code}, nil
		}
		if err := a.LinkHerdrPlugins(); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(ran, calls) {
			t.Fatalf("code %d: calls %v", test.code, ran)
		}
		for _, option := range options {
			if !option.Probe {
				t.Fatal("not bounded like a probe")
			}
		}
		if logged := strings.Contains(a.out.String(), "Herdr server not reachable"); logged != (test.message != "") {
			t.Fatalf("code %d: %s", test.code, a.out.String())
		}
	}
	// A server that does not answer: the real runner stops the link and the sync goes on.
	a.Runner.Fake = nil
	a.out.Reset()
	t.Setenv("LOOMATIC_PROBE_TIMEOUT", "0.3")
	if err := a.LinkHerdrPlugins(); err != nil {
		t.Fatal(err)
	}
	for _, plugin := range plugins {
		for _, line := range []string{"Probe timed out after 0.3s and counts as not present: herdr plugin link " + plugin,
			"Herdr server not reachable; link the plugin later: herdr plugin link " + plugin} {
			if !strings.Contains(a.out.String(), line) {
				t.Fatalf("missing %q in %s", line, a.out.String())
			}
		}
	}
}

func TestComponentSelectsOnlyHerdrWithoutDesktopHelper(t *testing.T) {
	for _, platform := range []string{"darwin", "linux"} {
		t.Run(platform, func(t *testing.T) {
			home := tempHome(t)
			// via-egress is a Go command (#308): the pinned Go, stood in for.
			if _, err := fixture.ProvideFakeGo(home, fixtureRepo(t)); err != nil {
				t.Fatal(err)
			}
			a := newTestApp(t, fixtureRepo(t), home, false, nil)
			a.Platform.Key = platform
			var steps []map[string][]string
			a.stubs = &Stubs{PackageLists: func(a *App, components []string) error {
				steps = append(steps, a.PackageSelection(components))
				return nil
			}}
			if err := a.ApplyInstall([]string{"herdr"}, false); err != nil {
				t.Fatalf("%v\n%s", err, a.out)
			}
			// The go key comes with via-egress, a Go command since #308.
			if len(steps) != 1 || !reflect.DeepEqual(steps[0]["mise"], []string{"github:herdrdev/herdr", "go"}) ||
				!reflect.DeepEqual(append(slices.Clone(steps[0]["brew"]), steps[0]["distro"]...), []string{"mise"}) {
				t.Fatalf("steps %v", steps)
			}
		})
	}
}

func TestHerdrDryRunDoesNotCreateHome(t *testing.T) {
	home := filepath.Join(tempHome(t), "home")
	installComponents(t, newTestApp(t, fixtureRepo(t), home, true, nil), "herdr")
	if fileExists(home) {
		t.Fatal("a dry run created the home")
	}
}

// #334: herdr-service and herdr-job are no longer public commands (loomux-service and loomux-job run the Herdr entries
// in process): the herdr component's loomux root still links them, for one compatibility release, each marked a former
// link (kept for the panes an older release started and a machine on it; removed by hand in the next, docs/cleanup.md).
func TestTheHerdrComponentMarksHerdrServiceAndHerdrJobFormerLinks(t *testing.T) {
	component := py.Dict(py.Dict(loadManifest(t, fixtureRepo(t)).Value("components")).Value("herdr"))
	want := []string{"~/.local/bin/herdr-service", "~/.local/bin/herdr-job"}
	found := 0
	for _, item := range py.Iter(component.Value("sync_roots")) {
		root := py.Dict(item)
		if py.Str(root.Value("target")) != "~/.local/bin/loomux" {
			continue
		}
		found++
		links, _ := py.StringList(root.Value("links"))
		former, _ := py.StringList(root.Value("former_links"))
		if !reflect.DeepEqual(links, want) || !reflect.DeepEqual(former, want) {
			t.Errorf("the loomux root's links %q, former links %q; want both %q", links, former, want)
		}
	}
	if found != 1 {
		t.Fatalf("%d loomux sync roots in the herdr component", found)
	}
	for _, list := range []string{"targets", "backup_targets"} {
		names, _ := py.StringList(component.Value(list))
		for _, link := range want {
			if !slices.Contains(names, link) {
				t.Errorf("%s does not name %s (the link stays managed for the compatibility release)", list, link)
			}
		}
	}
}
