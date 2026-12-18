package rexappsettings

// The Python suite's tests (tools/helpers/tests/test_rex_app_settings.py), one to one: Main against a fake rex CLI
// on PATH.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

// managed is the settings file the rex component installs.
var managed, _ = filepath.Abs("../../../../dotfiles/rex/.config/rex/app-settings.toml")

// fakeRex: client ls --json prints $FAKE_CLIENTS; `-C ID do ACTION --args JSON` is logged, or refused like Rex.app.
const fakeRex = `#!/bin/sh
if [ "$1" = client ]; then printf '%s\n' "$FAKE_CLIENTS"; exit 0; fi
if [ "$1" = -C ] && [ "$3" = do ]; then
  if [ -n "${FAKE_REFUSE:-}" ]; then
    echo "Error: Rex.app is not accepting actions. Turn on Remote Control in its Settings under General." >&2
    exit 0
  fi
  printf '%s %s %s\n' "$2" "$4" "$6" >> "$FAKE_LOG"
  exit 0
fi
exit 2
`

const (
	mac = "client:aaa-mac1"
	ios = "client:bbb-ios2"
)

var clients = map[string]any{"clients": []any{
	map[string]any{"client_id": mac, "info": map[string]any{"kind": "app", "platform": "macos"}},
	map[string]any{"client_id": ios, "info": map[string]any{"kind": "app", "platform": "ios"}},
	map[string]any{"client_id": "client:ccc-cli", "info": map[string]any{"kind": "cli", "platform": "macos"}},
	map[string]any{"client_id": "client:ddd-unknown"},
}}

type fixture struct {
	t        *testing.T
	dir, log string
	settings string
	base     []string
}

func setUp(t *testing.T) *fixture {
	dir := gokit.Home(t)
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "rex"), []byte(fakeRex), 0o755); err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, dir: dir, log: filepath.Join(dir, "log"), settings: filepath.Join(dir, "app-settings.toml")}
	if err := os.WriteFile(f.settings, []byte("[mac]\n\"terminal.typography.size\" = 15\n\"themes.dark.palette\" = \"x y\"\n"+
		"[ios]\n\"terminal.typography.size\" = 13\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	listing, _ := json.Marshal(clients)
	f.base = []string{"PATH=" + gokit.SystemPath(bin), "HOME=" + dir, "FAKE_LOG=" + f.log,
		"FAKE_CLIENTS=" + string(listing), "REX_APP_SETTINGS=" + f.settings}
	return f
}

type result struct {
	code           int
	stdout, stderr string
}

func (f *fixture) run(args []string, env ...string) result {
	var stdout, stderr bytes.Buffer
	code := Main(args, Deps{Environ: gokit.With(f.base, env...), Stdout: &stdout, Stderr: &stderr})
	return result{code, stdout.String(), stderr.String()}
}

func (f *fixture) logged() []string {
	data, err := os.ReadFile(f.log)
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

func TestManagedFileSetsTheTerminalFont(t *testing.T) {
	f := setUp(t)
	done := f.run([]string{"show"}, "REX_APP_SETTINGS="+managed)
	var shown struct {
		Mac map[string]any `json:"mac"`
	}
	if err := json.Unmarshal([]byte(done.stdout), &shown); done.code != 0 || err != nil {
		t.Fatalf("show: %+v %v", done, err)
	}
	if shown.Mac["terminal.typography.font"] != "CaskaydiaCove Nerd Font Mono" || shown.Mac["terminal.typography.size"] != 15.0 {
		t.Errorf("managed [mac]: %v", shown.Mac)
	}
}

func TestApplyPerPlatformAndOnlyToApps(t *testing.T) {
	f := setUp(t)
	if done := f.run([]string{"apply"}); done.code != 0 {
		t.Fatalf("apply: %+v", done)
	}
	want := []string{
		mac + ` client.setting.terminal.typography.size {"value": 15}`,
		mac + ` client.setting.themes.dark.palette {"value": "x y"}`,
		ios + ` client.setting.terminal.typography.size {"value": 13}`,
	}
	if got := f.logged(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("logged %q, want %q", got, want)
	}
}

func TestClientFilterAndDryRun(t *testing.T) {
	f := setUp(t)
	done := f.run([]string{"apply", "--client", "ios2", "--dry-run"})
	if done.code != 0 || done.stdout != ios+": would set terminal.typography.size = 13\n" || f.logged() != nil {
		t.Errorf("dry run: %+v, logged %q", done, f.logged())
	}
	done = f.run([]string{"apply", "--client", "nope"})
	if done.code != 3 || !strings.Contains(done.stderr, "no connected Rex app with an ID ending in nope") {
		t.Errorf("no match: %+v", done)
	}
}

func TestRemoteControlOffStopsThatApp(t *testing.T) {
	f := setUp(t)
	done := f.run([]string{"apply"}, "FAKE_REFUSE=1")
	if done.code != 1 || f.logged() != nil {
		t.Errorf("refused: %+v, logged %q", done, f.logged())
	}
	// One refusal per app, not one per setting.
	if count := strings.Count(done.stderr, "Turn on Remote Control"); count != 2 {
		t.Errorf("%d refusals, want 2: %q", count, done.stderr)
	}
}

func TestNoAppsAndBadFiles(t *testing.T) {
	f := setUp(t)
	if done := f.run([]string{"apply"}, `FAKE_CLIENTS={"clients": []}`); done.code != 3 {
		t.Errorf("no apps: %+v", done)
	}
	os.WriteFile(f.settings, []byte("[mac]\n\"x\" = [1]\n"), 0o600)
	if done := f.run([]string{"show"}); !strings.Contains(done.stderr, "must be a string, number or boolean") {
		t.Errorf("list value: %+v", done)
	}
	os.Remove(f.settings)
	if done := f.run([]string{"apply"}); done.code != 1 || !strings.Contains(done.stderr, "is missing: sync the rex component") {
		t.Errorf("missing file: %+v", done)
	}
	if done := f.run([]string{"apply"}, "PATH="+gokit.SystemPath(), "REX_APP_SETTINGS="+managed); !strings.Contains(done.stderr, "rex is not on PATH") {
		t.Errorf("no rex: %+v", done)
	}
}
