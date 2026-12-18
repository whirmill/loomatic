package app

// test_discord_bot_command.py: the discord component installs its CLI as discord-bot (#174), nothing at
// ~/.local/bin/discord, and the installed command runs from its installed layout.

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/installer/internal/hconfig"
	"github.com/whirmill/loomatic/installer/internal/py"
)

func TestTheInstalledCommandIsDiscordBot(t *testing.T) {
	repo := fixtureRepo(t)
	component := py.Dict(py.Dict(loadManifest(t, repo).Value("components")).Value("discord"))
	var targets []string
	for _, root := range py.Iter(component.Value("sync_roots")) {
		targets = append(targets, py.Str(py.Dict(root).Value("target")))
	}
	if !slices.Contains(targets, "~/.local/bin/discord-bot") {
		t.Fatalf("targets %v", targets)
	}
	for _, list := range []string{"targets", "backup_targets"} {
		for _, item := range py.Iter(component.Value(list)) {
			targets = append(targets, py.Str(item))
		}
	}
	if slices.Contains(targets, "~/.local/bin/discord") {
		t.Fatal("the discord component names ~/.local/bin/discord")
	}
	home := tempHome(t)
	a := newTestApp(t, repo, home, false, nil)
	if err := a.ApplyInstall([]string{"discord"}, true); err != nil {
		t.Fatalf("%v\n%s", err, a.out)
	}
	command := filepath.Join(home, ".local/bin/discord-bot")
	if info, err := os.Stat(command); err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		t.Fatalf("%s is not an installed executable", command)
	}
	if fileExists(filepath.Join(home, ".local/bin/discord")) {
		t.Fatal("the discord component installed ~/.local/bin/discord")
	}
	python := hconfig.BootstrapPython()
	if python == "" {
		t.Skip("the fixture discord CLI is Python: no python3 3.11+ on PATH")
	}
	output, err := exec.Command(python, command, "--version").CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	if !strings.HasPrefix(string(output), "discord-bot ") {
		t.Fatalf("got %q", output)
	}
}
