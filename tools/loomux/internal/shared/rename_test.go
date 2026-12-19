package shared

// The loomux rename's one-release compatibility (#310): the former state directories are read beside the loomux ones,
// the former configuration files while the loomux ones do not exist; a former MUX_* variable stands in for its unset
// LOOMUX_* one.

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestAStateDirectoryIsReadWithTheFormerOneBesideIt(t *testing.T) {
	home := gokit.Home(t)
	jobs := StateDirs(home, "loomux-job", "rex")
	if want := []string{filepath.Join(home, "loomux-job", "rex"), filepath.Join(home, "mux-job", "rex")}; !equal(jobs, want) {
		t.Errorf("loomux-job: %v", jobs)
	}
	if got := StateDirs(home, "herdr-service"); !equal(got, []string{filepath.Join(home, "herdr-service")}) {
		t.Errorf("a directory the rename kept has no former one: %v", got)
	}
	if got := StateDirs(home, "lane", "loomux-job"); !equal(got, []string{filepath.Join(home, "lane", "loomux-job")}) {
		t.Errorf("only a first part is renamed: %v", got)
	}
	if got := StateFile(jobs, "a.json"); got != filepath.Join(jobs[0], "a.json") {
		t.Errorf("neither: a new record is written under loomux-job: %s", got)
	}
	write := func(path string) {
		os.MkdirAll(filepath.Dir(path), 0o700)
		os.WriteFile(path, []byte("{}\n"), 0o600)
	}
	write(filepath.Join(jobs[1], "a.json"))
	if got := StateFile(jobs, "a.json"); got != filepath.Join(jobs[1], "a.json") {
		t.Errorf("only the former record: %s", got)
	}
	write(filepath.Join(jobs[0], "b.json"))
	if got := StateFile(jobs, "a.json"); got != filepath.Join(jobs[1], "a.json") {
		t.Errorf("the former record stays read once loomux-job exists: %s", got)
	}
	write(filepath.Join(jobs[1], "b.json"))
	write(filepath.Join(jobs[1], "c.json"))
	got := StateGlob(jobs, "*.json")
	want := []string{filepath.Join(jobs[0], "b.json"), filepath.Join(jobs[1], "a.json"), filepath.Join(jobs[1], "c.json")}
	if !equal(got, want) {
		t.Errorf("both, once per name, the loomux record winning: %v", got)
	}
	if _, err := os.Stat(filepath.Join(jobs[1], "b.json")); err != nil {
		t.Errorf("the former directory is never moved or deleted: %v", err)
	}
	t.Setenv("XDG_STATE_HOME", home)
	if got := StateDir(nil, "job"); got != filepath.Join(home, "loomux-job") {
		t.Errorf("StateDir is the one written, the former one existing or not: %s", got)
	}
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for index := range a {
		if a[index] != b[index] {
			return false
		}
	}
	return true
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
