package shared

// The loomux rename's one-release compatibility (#310): the former state directories and configuration files are
// read while the loomux ones do not exist; a former MUX_* variable stands in for its unset LOOMUX_* one.

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestAStateDirectoryIsTheFormerOneOnlyWhileTheLoomuxOneIsAbsent(t *testing.T) {
	home := gokit.Home(t)
	if got := StatePath(home, "loomux-job", "rex"); got != filepath.Join(home, "loomux-job", "rex") {
		t.Errorf("neither: %s", got)
	}
	os.MkdirAll(filepath.Join(home, "mux-job", "rex"), 0o700)
	if got := StatePath(home, "loomux-job", "rex"); got != filepath.Join(home, "mux-job", "rex") {
		t.Errorf("only the former: %s", got)
	}
	if got := StatePath(home, "loomux-service", "rex"); got != filepath.Join(home, "loomux-service", "rex") {
		t.Errorf("another tool's former directory is not this one's: %s", got)
	}
	if got := StatePath(home, "herdr-service"); got != filepath.Join(home, "herdr-service") {
		t.Errorf("a directory the rename kept: %s", got)
	}
	os.MkdirAll(filepath.Join(home, "loomux-job"), 0o700)
	if got := StatePath(home, "loomux-job", "rex"); got != filepath.Join(home, "loomux-job", "rex") {
		t.Errorf("both: the loomux one wins: %s", got)
	}
	if _, err := os.Stat(filepath.Join(home, "mux-job", "rex")); err != nil {
		t.Errorf("the former directory is never moved or deleted: %v", err)
	}
	t.Setenv("XDG_STATE_HOME", home)
	if got := StateDir(nil, "job"); got != filepath.Join(home, "loomux-job") {
		t.Errorf("StateDir: %s", got)
	}
}

func TestAConfigFileIsTheFormerOneOnlyWhileTheLoomuxOneIsAbsent(t *testing.T) {
	xdg := gokit.Home(t)
	env := Env{"XDG_CONFIG_HOME": xdg}
	current, former := filepath.Join(xdg, "loomux", "notify.toml"), filepath.Join(xdg, "mux", "notify.toml")
	if got := ConfigFile(env, "notify.toml"); got != current {
		t.Errorf("neither: %s", got)
	}
	os.MkdirAll(filepath.Dir(former), 0o700)
	os.WriteFile(former, nil, 0o600)
	if got := ConfigFile(env, "notify.toml"); got != former {
		t.Errorf("only the former: %s", got)
	}
	if got := ConfigFile(env, "routing.toml"); got != filepath.Join(xdg, "loomux", "routing.toml") {
		t.Errorf("per file: %s", got)
	}
	if got := ConfigWriteFile(env, "notify.toml"); got != current {
		t.Errorf("writes go to the loomux directory: %s", got)
	}
	os.MkdirAll(filepath.Dir(current), 0o700)
	os.WriteFile(current, nil, 0o600)
	if got := ConfigFile(env, "notify.toml"); got != current {
		t.Errorf("both: %s", got)
	}
	if got := ConfigFile(Env{"HOME": "/h"}, "config.toml"); got != "/h/.config/loomux/config.toml" {
		t.Errorf("without XDG_CONFIG_HOME: %s", got)
	}
}

func TestAdoptLegacyGivesAFormerVariableToItsUnsetLoomuxName(t *testing.T) {
	got := Env{"MUX_BACKEND": "rex", "MUX_JOB_POLL_S": "1", "LOOMUX_JOB_POLL_S": "", "MUX_": "x", "MUXER": "y"}.AdoptLegacy()
	want := Env{"MUX_BACKEND": "rex", "LOOMUX_BACKEND": "rex", "MUX_JOB_POLL_S": "1", "LOOMUX_JOB_POLL_S": "",
		"MUX_": "x", "MUXER": "y"}
	if len(got) != len(want) {
		t.Fatalf("%v", got)
	}
	for key, value := range want {
		if got[key] != value {
			t.Errorf("%s: %q, want %q", key, got[key], value)
		}
	}
	if Env(nil).AdoptLegacy() != nil {
		t.Error("nil is the process's environment")
	}
	t.Setenv("MUX_CALL_S", "7")
	t.Setenv("MUX_NOTICE_TTY", "none")
	t.Setenv("LOOMUX_NOTICE_TTY", "/dev/ttys001")
	os.Unsetenv("LOOMUX_CALL_S")
	t.Cleanup(func() { os.Unsetenv("LOOMUX_CALL_S") })
	AdoptLegacyEnv()
	if os.Getenv("LOOMUX_CALL_S") != "7" || os.Getenv("LOOMUX_NOTICE_TTY") != "/dev/ttys001" {
		t.Errorf("process: %q %q", os.Getenv("LOOMUX_CALL_S"), os.Getenv("LOOMUX_NOTICE_TTY"))
	}
}
