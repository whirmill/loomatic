package app

// test_go_commands_skipped.py: a component whose Go commands this run cannot build (no pinned Go) still syncs its other
// files (owner decision, #308). For each component that builds a helper command (the helpers' switchover): rex (macOS),
// herdr, worktrunk, agent-shell and browser-debug; and git, which builds forge-task (the forge switchover, #307). A
// configuration-only sync into a temporary home without the pinned Go syncs the component's configuration, skips its Go
// commands with one line naming the explicit install, keeps the former command in place, and marks and records the
// component as it would otherwise; an optional skill bound to it stays where the home had the component. (A component
// that is nothing but its Go commands, discord, is stopped whole: bootstrap/discord_test.go.)

import (
	"bytes"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/platforms"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/runner"
)

const formerCommand = "#!/usr/bin/env python3\n# the former command\n"

// syncSkipped runs a configuration-only sync of components into home, every command stubbed (the Python's patched
// runner.run).
func syncSkipped(t *testing.T, home string, components []string, darwin bool) *testApp {
	t.Helper()
	var platform *platforms.Platform
	if darwin {
		platform = &platforms.MacOS // as the platform detection sets it
	}
	a := newTestApp(t, fixtureRepo(t), home, false, platform)
	a.Runner.Fake = func(command []string, _ runner.Options) (runner.Result, error) {
		return runner.Result{Command: command}, nil
	}
	if err := a.ApplyInstall(components, true); err != nil {
		t.Fatalf("%v\n%s", err, a.out)
	}
	return a
}

// formerCommandAt writes the former command at ~/.local/bin/command.
func formerCommandAt(t *testing.T, home, command string) string {
	target := filepath.Join(home, ".local/bin", command)
	writeFile(t, target, []byte(formerCommand), 0o755)
	return target
}

// hasComponent gives home component name: its installed marker.
func hasComponent(t *testing.T, home, name string) {
	writeFile(t, filepath.Join(home, ".local/state/loomatic", name+".installed"),
		[]byte(name+" installed by loomatic bootstrap\n"), 0o644)
}

func expectGoCommandsSkipped(t *testing.T, a *testApp, home, name, command string, names ...string) {
	t.Helper()
	listed := filepath.Base(command)
	if len(names) > 0 {
		listed = strings.Join(names, ", ")
	}
	var lines []string
	for _, line := range strings.Split(a.out.String(), "\n") {
		if strings.Contains(line, name+": its Go commands") {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("lines %q\n%s", lines, a.out)
	}
	if !strings.HasPrefix(lines[0], "[bootstrap] Configuration only: "+name+": its Go commands "+listed+
		" not built: they build with the pinned Go ") ||
		!strings.HasSuffix(lines[0], "installer/sync install --yes --components "+name) {
		t.Fatalf("line %q", lines[0])
	}
	if string(readFile(t, command)) != formerCommand { // the former command stays in place
		t.Fatal("the former command was replaced")
	}
	if a.StoppedComponents[name] {
		t.Fatalf("%s stopped", name)
	}
	recorded, _ := py.StringList(py.Dict(readJSON(t, filepath.Join(home, ".local/state/loomatic/installed.json"))).Value("components"))
	if !slices.Contains(recorded, name) {
		t.Fatalf("%s not recorded: %q", name, recorded)
	}
}

func TestRexSyncsItsConfigurationAndShimAndSkipsRexAppSettings(t *testing.T) {
	home := tempHome(t)
	command := formerCommandAt(t, home, "rex-app-settings")
	a := syncSkipped(t, home, []string{"rex"}, true)
	expectGoCommandsSkipped(t, a, home, "rex", command)
	repo := fixtureRepo(t)
	for _, file := range [][2]string{{"dotfiles/rex/.config/rex/init.lua", ".config/rex/init.lua"},
		{"dotfiles/rex/.config/rex/app-settings.toml", ".config/rex/app-settings.toml"},
		{"tools/helpers/bin/rex", ".local/bin/rex"}} {
		if !bytes.Equal(readFile(t, filepath.Join(home, file[1])), readFile(t, filepath.Join(repo, file[0]))) {
			t.Fatalf("%s", file[1])
		}
	}
	if !isFile(filepath.Join(home, ".local/state/loomatic/rex.installed")) {
		t.Fatal("rex is not marked")
	}
}

func TestHerdrSyncsItsConfigurationAndLaunchersAndSkipsViaEgress(t *testing.T) {
	home := tempHome(t)
	command := formerCommandAt(t, home, "via-egress")
	// herdr-service and herdr-job, links to the loomux binary until v0.3.0 (#334): their former launchers stay too.
	launchers := []string{formerCommandAt(t, home, "herdr-service"), formerCommandAt(t, home, "herdr-job")}
	a := syncSkipped(t, home, []string{"herdr"}, false)
	expectGoCommandsSkipped(t, a, home, "herdr", command, "loomux", "via-egress")
	if !bytes.Equal(readFile(t, filepath.Join(home, ".config/herdr/config.toml")),
		readFile(t, filepath.Join(fixtureRepo(t), "dotfiles/herdr/.config/herdr/config.toml"))) {
		t.Fatal("config.toml")
	}
	for _, launcher := range launchers {
		if string(readFile(t, launcher)) != formerCommand {
			t.Fatalf("%s", launcher)
		}
	}
	if lexists(filepath.Join(home, ".local/bin/loomux")) {
		t.Fatal("loomux built without the pinned Go")
	}
	if !isFile(filepath.Join(home, ".local/state/loomatic/herdr.installed")) {
		t.Fatal("herdr is not marked")
	}
}

// test_herdr_keeps_a_former_plugin_until_loomux_builds, inverted by the #311 cutover (no Python fallback): a mux-era
// home's Herdr plugin (its Python script and the manifest that runs it, #310) is replaced by the current one even while
// loomux cannot build (its commands then run nothing); the former script moves to the run's backup.
func TestHerdrReplacesAFormerPluginWithoutLoomux(t *testing.T) {
	home := tempHome(t)
	plugins := filepath.Join(home, ".local/share/herdr/plugins")
	former := map[string]string{"herdr-plugin.toml": "[[events]]\ncommand = \"python3 autoname.py\"\n",
		"autoname.py": "# the former plugin\n"}
	for name, data := range former {
		writeFile(t, filepath.Join(plugins, "autoname", name), []byte(data), 0o644)
	}
	a := syncSkipped(t, home, []string{"herdr"}, false)
	for _, plugin := range []string{"autoname", "laneguard"} {
		manifest := filepath.Join(plugins, plugin, "herdr-plugin.toml")
		if !bytes.Equal(readFile(t, manifest), readFile(t, filepath.Join(fixtureRepo(t), "tools/loomux/herdr-plugins",
			plugin, "herdr-plugin.toml"))) {
			t.Fatalf("%s is not the current manifest", manifest)
		}
	}
	if lexists(filepath.Join(plugins, "autoname/autoname.py")) {
		t.Fatal("the former plugin script stayed in the plugin")
	}
	if string(readFile(t, filepath.Join(a.BackupDir, ".local/share/herdr/plugins/autoname/autoname.py"))) !=
		former["autoname.py"] {
		t.Fatal("the former plugin script is not in the run's backup")
	}
	if strings.Contains(a.out.String(), "stays as it is") {
		t.Fatal(a.out.String())
	}
	if lexists(filepath.Join(home, ".local/bin/loomux")) {
		t.Fatal("loomux built without the pinned Go")
	}
}

func TestWorktrunkSyncsItsConfigurationAndHooksAndSkipsWtHydrate(t *testing.T) {
	home := tempHome(t)
	command := formerCommandAt(t, home, "wt-hydrate")
	a := syncSkipped(t, home, []string{"worktrunk"}, false)
	expectGoCommandsSkipped(t, a, home, "worktrunk", command, "wt-hydrate", "wt-env") // wt-env since #411
	if !bytes.Equal(readFile(t, filepath.Join(home, ".config/worktrunk/config.toml")),
		readFile(t, filepath.Join(fixtureRepo(t), "dotfiles/worktrunk/.config/worktrunk/config.toml"))) {
		t.Fatal("config.toml")
	}
	if !py.Dict(py.Dict(readJSON(t, filepath.Join(home, ".claude/settings.json"))).Value("hooks")).Has("WorktreeCreate") ||
		!isFile(filepath.Join(home, ".codex/hooks.json")) {
		t.Fatal("the hooks")
	}
}

func TestGitSyncsItsConfigurationAndScriptsAndSkipsForgeTask(t *testing.T) {
	home := tempHome(t)
	command := formerCommandAt(t, home, "forge-task")
	// git-ff-default (the post-merge loop's other command there), a link to the loomux binary (#310): the former
	// Python launcher stays.
	formerFF := formerCommandAt(t, home, "git-ff-default")
	a := syncSkipped(t, home, []string{"git"}, false)
	expectGoCommandsSkipped(t, a, home, "git", command, "loomux", "git-ff-default", "forge-task")
	repo := fixtureRepo(t)
	for _, file := range [][2]string{{"dotfiles/git/.gitconfig", ".gitconfig"},
		{"tools/helpers/bin/agent-aware-ssh-sign", ".local/bin/agent-aware-ssh-sign"}} {
		if !bytes.Equal(readFile(t, filepath.Join(home, file[1])), readFile(t, filepath.Join(repo, file[0]))) {
			t.Fatalf("%s", file[1])
		}
	}
	if string(readFile(t, formerFF)) != formerCommand {
		t.Fatal("git-ff-default")
	}
}

func TestAgentShellKeepsItsMarkerAndSkipsFocusedChecks(t *testing.T) {
	home := tempHome(t)
	hasComponent(t, home, "agent-shell")
	command := formerCommandAt(t, home, "focused-checks")
	a := syncSkipped(t, home, []string{"agent-shell"}, false)
	expectGoCommandsSkipped(t, a, home, "agent-shell", command)
	if !isFile(filepath.Join(home, ".local/state/loomatic/agent-shell.installed")) {
		t.Fatal("agent-shell lost its marker")
	}
}

func TestBrowserDebugKeepsItsSkillWhereTheHomeHasItAndSkipsBrowserSession(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	home := tempHome(t)
	hasComponent(t, home, "browser-debug")
	command := formerCommandAt(t, home, "browser-session")
	a := syncSkipped(t, home, []string{"claude", "browser-debug"}, false)
	expectGoCommandsSkipped(t, a, home, "browser-debug", command)
	if !bytes.Equal(readFile(t, filepath.Join(home, ".claude/skills/browser-debug/SKILL.md")),
		readFile(t, filepath.Join(fixtureRepo(t), "skills/browser-debug/SKILL.md"))) {
		t.Fatal("the browser-debug skill")
	}
	if !isFile(filepath.Join(home, ".local/state/loomatic/browser-debug.installed")) {
		t.Fatal("browser-debug lost its marker")
	}
}

// No skill without its command: a run that brings browser-debug to a home that did not have it, and cannot build
// browser-session, leaves its skill off (GoUnready) while the component's own step goes on.
func TestAHomeWithoutBrowserDebugGetsNoSkillWithoutItsCommand(t *testing.T) {
	home := tempHome(t)
	a := newTestApp(t, fixtureRepo(t), home, false, nil)
	a.SkipDependencyInstall = true
	unready, err := a.GoUnready([]string{"claude", "browser-debug"})
	if err != nil || len(unready) != 1 || !unready["browser-debug"] {
		t.Fatalf("unready %v %v", unready, err)
	}
	if len(a.StoppedComponents) != 0 { // not stopped: only its Go commands are skipped
		t.Fatalf("stopped %v", a.StoppedComponents)
	}
	hasComponent(t, home, "browser-debug")
	if unready, err := a.GoUnready([]string{"browser-debug"}); err != nil || len(unready) != 0 { // a home that has it keeps its skill
		t.Fatalf("unready %v %v", unready, err)
	}
}
