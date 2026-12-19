package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

// runMain makes this test binary the loomcord command (its main) when a test starts it with the variable set.
const runMain = "DISCORD_BOT_TEST_RUN_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(runMain) == "1" {
		main()
		return
	}
	os.Exit(gokit.Main(m))
}

// installed copies this test binary into a temporary home's ~/.local/bin as loomcord and links discord-bot to it, as
// the discord component installs them (#334); it returns that directory and the environment its runs get: the
// temporary home, without a token (a caller's real token never reaches a test, and no command reaches Discord).
func installed(t *testing.T) (string, []string) {
	t.Helper()
	home := gokit.Home(t)
	bin := filepath.Join(home, ".local/bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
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
	if err := os.WriteFile(filepath.Join(bin, "loomcord"), data, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("loomcord", filepath.Join(bin, "discord-bot")); err != nil {
		t.Fatal(err)
	}
	var environ []string
	for _, entry := range gokit.Env(t, runMain+"=1") {
		if !strings.HasPrefix(entry, "DISCORD_BOT_TOKEN=") {
			environ = append(environ, entry)
		}
	}
	return bin, environ
}

type result struct {
	code           int
	stdout, stderr string
}

func runTool(t *testing.T, environ []string, tool string, args ...string) result {
	t.Helper()
	command := exec.Command(tool, args...)
	command.Env = environ
	var stdout, stderr strings.Builder
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	return result{code, stdout.String(), stderr.String()}
}

// The installed command (one binary: no package beside it to miss) names itself loomcord, and its former name
// discord-bot (a link to it for one release, #334) runs the same CLI under the name it was run as: its version line,
// usage and messages (the former Python suite test_discord_cli.py's InstalledLayoutTests). --as=<name> names it
// whatever the file is called.
func TestTheInstalledCommandNamesItself(t *testing.T) {
	bin, environ := installed(t)
	if info, err := os.Lstat(filepath.Join(bin, "discord-bot")); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("discord-bot is no link: %v", err)
	}
	for _, name := range []string{"loomcord", "discord-bot"} {
		tool := filepath.Join(bin, name)
		if got := runTool(t, environ, tool, "--version"); got.code != 0 || got.stdout != name+" 1.4.0\n" {
			t.Errorf("%s --version: %+v", name, got)
		}
		help := runTool(t, environ, tool, "--help")
		if help.code != 0 || !strings.HasPrefix(help.stdout, "usage: "+name+" [-h]") ||
			!strings.Contains(help.stdout, "Drive the Discord bot through the REST API v10") {
			t.Errorf("%s --help: %+v", name, help)
		}
		sub := runTool(t, environ, tool, "send", "--help")
		if sub.code != 0 || !strings.HasPrefix(sub.stdout, "usage: "+name+" send [-h]") {
			t.Errorf("%s send --help: %+v", name, sub)
		}
		// No token (and no secrets.zsh in the temporary home): exit 2 before any request, the message under its name.
		missing := runTool(t, environ, tool, "guilds")
		if missing.code != 2 || missing.stdout != "" ||
			!strings.HasPrefix(missing.stderr, name+": DISCORD_BOT_TOKEN is not set and ~/.config/zsh/secrets.zsh") {
			t.Errorf("%s guilds without a token: %+v", name, missing)
		}
		bad := runTool(t, environ, tool, "no-such-command")
		if bad.code != 2 || !strings.HasPrefix(bad.stderr, "usage: "+name+" ") ||
			!strings.Contains(bad.stderr, name+": error: argument COMMAND: invalid choice: 'no-such-command'") {
			t.Errorf("%s no-such-command: %+v", name, bad)
		}
	}
	if got := runTool(t, environ, filepath.Join(bin, "loomcord"), "--as=discord-bot", "--version"); got.code != 0 ||
		got.stdout != "discord-bot 1.4.0\n" {
		t.Errorf("--as=discord-bot --version: %+v", got)
	}
}

// Under any other name the binary refuses (exit 2) and names the two it answers to, rather than run as something it
// is not; --as= picks one of them whatever the file is called.
func TestAnotherNameIsRefused(t *testing.T) {
	bin, environ := installed(t)
	other := filepath.Join(bin, "discord")
	if err := os.Symlink("loomcord", other); err != nil {
		t.Fatal(err)
	}
	want := "loomcord: unknown command name \"discord\" (expected loomcord, or its former name discord-bot)\n"
	if got := runTool(t, environ, other, "--version"); got.code != 2 || got.stdout != "" || got.stderr != want {
		t.Errorf("discord --version: %+v", got)
	}
	if got := runTool(t, environ, filepath.Join(bin, "loomcord"), "--as=discord", "--version"); got.code != 2 ||
		got.stderr != want {
		t.Errorf("--as=discord: %+v", got)
	}
	if got := runTool(t, environ, other, "--as=loomcord", "--version"); got.code != 0 || got.stdout != "loomcord 1.4.0\n" {
		t.Errorf("discord --as=loomcord --version: %+v", got)
	}
}
