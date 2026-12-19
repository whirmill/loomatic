package bootstrap

// test_discord_bot_command.py (rewritten by #320, the discord switchover): the discord component installs its CLI as
// discord-bot (#174: the Linux Discord client installs a `discord` executable of its own), a Go command built with
// the pinned Go (#305). The manifest's one sync root builds tools/discord/cmd/discord-bot into ~/.local/bin/discord-bot
// (nothing at ~/.local/bin/discord, no ~/.local/lib/discord any more); on a home with the former Python install, the
// explicit install and the configuration-only sync each build it from Go in place of the Python launcher (moved to
// the run's backup) and leave the former ~/.local/lib/discord as it is. The installs run on go_sync_root_test.go's
// machine (a fixture repository, a fake mise and go, or the machine's real Go where there is one).

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

const (
	discordPackage = "tools/discord/cmd/discord-bot"
	// The former install (before #305): a Python launcher over its package in ~/.local/lib/discord.
	pythonLauncher = "#!/usr/bin/env python3\nimport sys\nsys.path.insert(0, 'lib/discord')\n"
)

var formerLibrary = map[string]string{"discord_cli/__init__.py": "NAME = \"discord-bot\"\n", "discord_cli/cli.py": "def main(): ...\n",
	"discord_cli/__pycache__/cli.cpython-314.pyc": "bytecode\n"}

// formerInstall writes the former Python install into home: its launcher and its library; returns the library's files.
func formerInstall(t *testing.T, home string) map[string]string {
	t.Helper()
	launcher := filepath.Join(home, ".local/bin/discord-bot")
	writeText(t, launcher, pythonLauncher)
	if err := os.Chmod(launcher, 0o755); err != nil {
		t.Fatal(err)
	}
	library := map[string]string{}
	for relative, text := range formerLibrary {
		path := filepath.Join(home, ".local/lib/discord", relative)
		writeText(t, path, text)
		library[path] = text
	}
	return library
}

func sameLibrary(t *testing.T, library map[string]string) bool {
	t.Helper()
	for path, text := range library {
		if data, err := os.ReadFile(path); err != nil || string(data) != text {
			return false
		}
	}
	return true
}

func TestTheManifestBuildsDiscordBotFromItsGoPackage(t *testing.T) {
	m := newGoMachine(t)
	component := py.Dict(py.Get(m.manifest(t).Value("components"), "discord"))
	want := []any{py.NewObject("type", "go", "source", discordPackage, "target", "~/.local/bin/discord-bot")}
	if !py.Equal(component.Value("sync_roots"), want) {
		t.Errorf("sync roots %s", py.MustDumps(component.Value("sync_roots"), py.DumpOptions{}))
	}
	var named []string
	for _, list := range []string{"targets", "backup_targets"} {
		names, _ := py.StringList(component.Value(list))
		named = append(named, names...)
	}
	if slices.Contains(named, "~/.local/bin/discord") || slices.ContainsFunc(named, func(target string) bool {
		return strings.HasPrefix(target, "~/.local/lib/discord")
	}) {
		t.Errorf("named %v", named)
	}
}

func TestTheInstallsBuildDiscordBotFromGoInPlaceOfThePythonLauncher(t *testing.T) {
	m := newGoMachine(t)
	target := filepath.Join(m.home, ".local/bin/discord-bot")
	library := formerInstall(t, m.home)
	if code, output := m.install(t, "discord", nil); code != 0 {
		t.Fatalf("exit %d: %s", code, tail(output))
	}
	var built []string
	for _, line := range m.calls(t, "go-args ") {
		fields := strings.Fields(line)
		built = append(built, fields[len(fields)-1])
	}
	if !slices.Equal(built, []string{"./" + discordPackage}) {
		t.Fatalf("the install built %v", built)
	}
	info, err := os.Lstat(target)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o755 || readText(t, target) != "fake binary\n" {
		t.Errorf("the Python launcher is still there, or the binary's mode is wrong")
	}
	if lexists(filepath.Join(m.home, ".local/bin/discord")) {
		t.Error("~/.local/bin/discord was installed")
	}
	// The former launcher moved to the run's backup; its library stays as it was, removed by hand (docs/cleanup.md).
	var backups []string
	_ = filepath.WalkDir(m.home, func(path string, entry os.DirEntry, err error) error {
		if err == nil && entry.Name() == "discord-bot" && path != target && strings.Contains(path, "/backups/") {
			backups = append(backups, readText(t, path))
		}
		return nil
	})
	if !slices.Equal(backups, []string{pythonLauncher}) || !sameLibrary(t, library) ||
		!lexists(filepath.Join(m.home, ".local/state/loomatic/discord.installed")) {
		t.Errorf("backups %q, library kept %v", backups, sameLibrary(t, library))
	}
	// The configuration-only sync (the post-merge one) builds it again from Go, offline, and keeps the library too.
	if code, output := m.install(t, "discord", []string{"--skip-dependency-install"}, "FAKE_BUILD=rebuilt binary"); code != 0 {
		t.Fatalf("exit %d: %s", code, tail(output))
	}
	mods := m.calls(t, "go-mod ")
	if len(m.calls(t, "go-args ")) != 2 || !strings.HasSuffix(mods[len(mods)-1], "proxy=off flags=-mod=readonly") ||
		readText(t, target) != "rebuilt binary\n" || !sameLibrary(t, library) {
		t.Errorf("the configuration-only sync did not rebuild offline: %v", mods)
	}
}

func TestARealGoBuildsABinaryWhereThePythonLauncherWas(t *testing.T) {
	goroot := goToolchain()
	if goroot == "" {
		t.Skip("no Go 1.21+ toolchain on this machine to stand in for the pinned one")
	}
	m := newGoMachine(t)
	m.goroot = goroot
	formerInstall(t, m.home)
	target := filepath.Join(m.home, ".local/bin/discord-bot")
	code, output := m.install(t, "discord", nil) // mise links the real Go as the pinned one
	if code != 0 || !strings.Contains(output, "Installing "+target+" built from ./"+discordPackage) {
		t.Fatalf("exit %d: %s", code, tail(output))
	}
	gokit.NoGoTelemetry(t, m.home)
	data, err := os.ReadFile(target)
	if err != nil || strings.HasPrefix(string(data), "#!") {
		t.Fatalf("%s is a script, not a Go binary", target)
	}
	// The fixture's command package is a stub that says so (the real one: tools/discord/cmd/discord-bot/main_test.go).
	run := exec.Command(target)
	var stderr strings.Builder
	run.Stderr = &stderr
	err = run.Run()
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 || stderr.String() != "fixture stub: nothing runs it\n" {
		t.Errorf("the stub ran: %v %q", err, stderr.String())
	}
}

// The post-merge sync on a home with the former Python install (launcher, library, marker, record) but without the
// pinned Go, or without the modules go.sum pins in the cache: discord stops with one line naming the explicit install,
// its former files stay as they are, and it stays recorded (the home has it).
func TestTheConfigurationOnlySyncKeepsTheFormerInstallWhereGoCannotBuild(t *testing.T) {
	for _, missing := range []string{"go", "modules"} {
		t.Run(missing, func(t *testing.T) {
			m := newGoMachine(t)
			target := filepath.Join(m.home, ".local/bin/discord-bot")
			library := formerInstall(t, m.home)
			marker := filepath.Join(m.home, ".local/state/loomatic/discord.installed")
			writeText(t, marker, "")
			writeText(t, filepath.Join(filepath.Dir(marker), "installed.json"), `{"format": 1, "commit": "`+strings.Repeat("0", 40)+
				`", "components": ["discord"], "dependencies": []}`)
			var extra []string
			if missing == "modules" {
				goPath := filepath.Join(m.root, "mise/mise_data_dir/installs/go", m.pin, "bin/go")
				writeText(t, goPath, readText(t, m.fakeGo))
				if err := os.Chmod(goPath, 0o755); err != nil {
					t.Fatal(err)
				}
				extra = append(extra, "FAKE_MODULES_MISSING=1")
			}
			code, output := m.install(t, "discord", []string{"--skip-dependency-install"}, extra...)
			if code != 0 {
				t.Fatalf("exit %d: %s", code, tail(output))
			}
			var lines []string
			for _, line := range strings.Split(output, "\n") {
				if strings.Contains(line, "discord not synced") {
					lines = append(lines, line)
				}
			}
			if len(lines) != 1 || !strings.HasPrefix(lines[0], "[bootstrap] Configuration only: discord not synced: ") ||
				!strings.HasSuffix(lines[0], "installer/sync install --yes --components discord") {
				t.Fatalf("lines %q: %s", lines, tail(output))
			}
			var mods []string
			if missing == "modules" {
				mods = []string{"go-mod mod download proxy=off flags=-mod=readonly"}
			}
			if len(m.calls(t, "go-args ")) != 0 || !slices.Equal(m.calls(t, "go-mod "), mods) {
				t.Errorf("a build ran, or the module check %v", m.calls(t, "go-mod "))
			}
			if readText(t, target) != pythonLauncher || !sameLibrary(t, library) || !lexists(marker) || !slices.Equal(m.recorded(t), []string{"discord"}) {
				t.Errorf("the former install changed, or discord is no longer recorded: %v", m.recorded(t))
			}
		})
	}
}
