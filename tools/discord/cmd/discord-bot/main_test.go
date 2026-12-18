package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

// runMain makes this test binary the discord-bot command (its main) when a test starts it with the variable set.
const runMain = "DISCORD_BOT_TEST_RUN_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(runMain) == "1" {
		main()
		return
	}
	os.Exit(gokit.Main(m))
}

// The installed command (one binary: no package beside it to miss) names itself discord-bot
// (the former Python suite test_discord_cli.py's InstalledLayoutTests).
func TestTheInstalledCommandNamesItself(t *testing.T) {
	home := gokit.Home(t)
	tool := filepath.Join(home, ".local/bin/discord-bot")
	if err := os.MkdirAll(filepath.Dir(tool), 0o700); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tool, data, 0o700); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(tool, "--version")
	var environ []string
	for _, entry := range gokit.Env(t, runMain+"=1") {
		if !strings.HasPrefix(entry, "DISCORD_BOT_TOKEN=") { // a caller's real token never reaches a test
			environ = append(environ, entry)
		}
	}
	command.Env = environ
	output, err := command.Output()
	if err != nil {
		t.Fatalf("--version: %v", err)
	}
	if got := string(output); got != "discord-bot 1.4.0\n" || !strings.HasPrefix(got, "discord-bot ") {
		t.Errorf("--version printed %q", got)
	}
}
