package notify

// test_mux_notify.py, the command: `loomux notify on|off|status|test` (off by default, the token never in the config or
// the output, refused in a lane).

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
)

// test_off_by_default_then_on_status_test_off
func TestOffByDefaultThenOnStatusTestOff(t *testing.T) {
	f := newFixture(t)
	status := f.mux([]string{"status"})
	if status.code != 0 || !strings.Contains(status.stdout, "loomux notify: off (not configured") {
		t.Fatalf("status: %+v", status)
	}
	if code := f.mux([]string{"test"}).code; code != 2 {
		t.Fatalf("test without a server: %d", code)
	}
	refused := f.mux([]string{"on"})
	if refused.code != 2 || !strings.Contains(refused.stderr, "server must be an http(s) URL") {
		t.Fatalf("on without a server: %+v", refused)
	}
	if exists(f.configFile()) {
		t.Fatal("a refused on wrote the config")
	}
	f.switchOn("NTFY_TOKEN=" + testToken)
	text := f.read(f.configFile())
	if info, _ := os.Stat(f.configFile()); info.Mode().Perm() != 0o600 {
		t.Fatalf("config mode %v", info.Mode().Perm())
	}
	if strings.Contains(text, testToken) {
		t.Fatal("the token is in the config")
	}
	var data map[string]any
	if _, err := toml.Decode(text, &data); err != nil {
		t.Fatal(err)
	}
	if data["enabled"] != true || data["server"] != f.ntfy.url || data["topic"] != "loomatic-test" ||
		data["token_env"] != "NTFY_TOKEN" {
		t.Fatalf("config %v", data)
	}
	var report map[string]any
	if err := json.Unmarshal([]byte(f.mux([]string{"status", "--json"}, "NTFY_TOKEN="+testToken).stdout), &report); err != nil {
		t.Fatal(err)
	}
	if report["enabled"] != true || report["server_host"] != "127.0.0.1" || report["topic"] != "loo…" ||
		report["token"] != "found" {
		t.Fatalf("status --json %v", report)
	}
	shown := f.mux([]string{"status"}, "NTFY_TOKEN="+testToken)
	if strings.Contains(shown.stdout+shown.stderr, testToken) || strings.Contains(shown.stdout, "loomatic-test") {
		t.Fatalf("status shows the token or the topic: %+v", shown)
	}
	tested := f.mux([]string{"test"}, "NTFY_TOKEN="+testToken)
	if tested.code != 0 {
		t.Fatalf("test: %+v", tested)
	}
	if count := f.ntfy.count(); count != 1 {
		t.Fatalf("%d requests", count)
	}
	sent := f.ntfy.last(t)
	if sent.path != "/" || sent.body["topic"] != "loomatic-test" || sent.body["title"] != "loomux notify test" ||
		sent.headers.Get("Authorization") != "Bearer "+testToken {
		t.Fatalf("sent %+v", sent)
	}
	if code := f.mux([]string{"off"}).code; code != 0 {
		t.Fatalf("off: %d", code)
	}
	data = nil
	if _, err := toml.Decode(f.read(f.configFile()), &data); err != nil || data["enabled"] != false {
		t.Fatalf("after off: %v %v", data, err)
	}
	if out := f.mux([]string{"status"}).stdout; !strings.Contains(out, "loomux notify: off, server 127.0.0.1") {
		t.Fatalf("status after off: %q", out)
	}
}

// test_token_from_secrets_zsh_never_evaluated
func TestTokenFromSecretsZshNeverEvaluated(t *testing.T) {
	f := newFixture(t)
	secrets := filepath.Join(f.home, ".config/zsh/secrets.zsh")
	if err := os.MkdirAll(filepath.Dir(secrets), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(secrets, []byte("export OTHER=1\nexport NTFY_TOKEN='"+testToken+"'\n"), 0o600)
	f.switchOn()
	if code := f.mux([]string{"test"}).code; code != 0 {
		t.Fatalf("test: %d", code)
	}
	if got := f.ntfy.last(t).headers.Get("Authorization"); got != "Bearer "+testToken {
		t.Fatalf("Authorization %q", got)
	}
	// not a literal: never run, never sent
	os.WriteFile(secrets, []byte("export NTFY_TOKEN=\"$(cat /etc/hostname)\"\n"), 0o600)
	if code := f.mux([]string{"test"}).code; code != 0 {
		t.Fatalf("test: %d", code)
	}
	if _, ok := f.ntfy.last(t).headers["Authorization"]; ok {
		t.Fatal("a token that is not a literal was sent")
	}
}

func onArgs(f *fixture, topic string) [][]string {
	return [][]string{{"on", "--server", f.ntfy.url, "--topic", topic}, {"off"}, {"test"}}
}

// test_the_command_refuses_in_a_lane_except_status
func TestTheCommandRefusesInALaneExceptStatus(t *testing.T) {
	f := newFixture(t)
	for _, action := range onArgs(f, "t") {
		done := f.mux(action, "LOOMATIC_LANE=lane-x")
		if done.code != 1 || !strings.Contains(done.stderr, "refused inside a lane") {
			t.Fatalf("%v: %+v", action, done)
		}
	}
	if code := f.mux([]string{"status"}, "LOOMATIC_LANE=lane-x").code; code != 0 {
		t.Fatalf("status in a lane: %d", code)
	}
	if exists(f.configFile()) || f.ntfy.count() != 0 {
		t.Fatal("a lane changed the config or sent")
	}
}

// test_f13_unnamed_pre_rename_and_env_stripped_lanes_are_refused: LOOMATIC_LANE_SHIMS, the pre-rename DOTFILES_LANE*
// and an env-stripped lane pane (matching a local lane record) are lanes: on/off/test refused, hooks silent.
func TestF13UnnamedPreRenameAndEnvStrippedLanesAreRefused(t *testing.T) {
	f := newFixture(t)
	markers := []string{"LOOMATIC_LANE_SHIMS=/tmp/fake-shims", "DOTFILES_LANE=lane-old",
		"DOTFILES_LANE_SHIMS=/tmp/fake-shims"}
	for _, marker := range markers {
		for _, action := range onArgs(f, "t") {
			done := f.mux(action, marker)
			if done.code != 1 || !strings.Contains(done.stderr, "refused inside a lane") {
				t.Errorf("%s %v: %+v", marker, action, done)
			}
		}
	}
	if exists(f.configFile()) {
		t.Fatal("a lane wrote the config")
	}
	f.switchOn()
	for _, marker := range markers {
		before := f.ntfy.count()
		done := f.hook("pi", obj{"input": askArgs(), "cwd": f.tmp}, marker)
		if done.code != 0 || f.ntfy.count() != before {
			t.Errorf("hook must stay silent for %s: %+v", marker, done)
		}
	}
	// `env -u LOOMATIC_LANE loomux notify ...` in a lane's pane: no lane variable, only REX_BLOCK naming a local lane
	// record, and a rex answering whoami.
	meta := filepath.Join(f.state, "lane/lane-x/.meta")
	if err := os.MkdirAll(meta, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(meta, "lane.json"), []byte(`{"pane_id": "block:lane-x", "backend": "rex", "allow": []}`),
		0o644)
	f.script("rex", "#!/bin/sh\nfor a; do case $a in whoami) printf '%s\\n' "+
		`'{"block_id":"block:lane-x","window_id":"w1","session_id":"s1","label":"lane-x"}'; exit 0 ;; esac; done`+
		"\nexit 1\n")
	for _, action := range [][]string{{"off"}, {"on", "--server", f.ntfy.url, "--topic", "hijack"}, {"test"}} {
		before := f.ntfy.count()
		done := f.mux(action, "REX_BLOCK=block:lane-x")
		if done.code != 1 || !strings.Contains(done.stderr, "refused inside a lane") || f.ntfy.count() != before {
			t.Errorf("env-stripped pane %v: %+v", action, done)
		}
	}
	text := f.read(f.configFile())
	if !strings.Contains(text, `topic = "loomatic-test"`) || !strings.Contains(text, "enabled = true") {
		t.Fatalf("the config changed: %s", text)
	}
}

// test_an_older_config_with_the_retired_fallback_still_loads
func TestAnOlderConfigWithTheRetiredFallbackStillLoads(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(f.tmp, "notify.toml")
	os.WriteFile(path, []byte("enabled = true\nserver = \"https://ntfy.example.org\"\ntopic = \"t\"\nfallback_s = 120\n"),
		0o600)
	config, err := loadConfig(path)
	if err != nil || !config.Enabled || config.Topic != "t" || len(config.problems()) != 0 {
		t.Fatalf("%+v %v %v", config, err, config.problems())
	}
	if err := saveConfig(config, path); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(f.read(path), "fallback") {
		t.Fatal("save kept the retired fallback")
	}
	if strings.Contains(f.mux([]string{"on", "--help"}).stdout, "--fallback-s") {
		t.Fatal("on still offers --fallback-s")
	}
}

// The loomux rename's state directories (#310): the last error a sender of the release before the switch recorded
// under mux-notify is shown beside a loomux-notify directory that has none, and a success clears both.
func TestTheFormerNotifyStateIsReadBesideTheLoomuxOne(t *testing.T) {
	f := newFixture(t)
	formerDir, currentDir := filepath.Join(f.state, "mux-notify"), filepath.Join(f.state, "loomux-notify")
	for _, dir := range []string{formerDir, currentDir} {
		os.MkdirAll(dir, 0o755)
	}
	os.WriteFile(filepath.Join(formerDir, "last-error"), []byte("an older error"), 0o644)
	status := f.mux([]string{"status"})
	if !strings.Contains(status.stdout, "last error: an older error (log: "+filepath.Join(formerDir, "errors.log")+")") {
		t.Fatalf("status %q", status.stdout)
	}
	f.switchOn()
	f.ntfy.set(200, 0)
	f.hook("claude", obj{"hook_event_name": "PreToolUse", "tool_name": "AskUserQuestion", "tool_input": askArgs()})
	f.ntfy.wait(1, 10*time.Second)
	if exists(filepath.Join(formerDir, "last-error")) {
		t.Fatal("a success left the former last-error")
	}
}
