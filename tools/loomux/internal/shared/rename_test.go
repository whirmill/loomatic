package shared

// The loomux rename (#310) after its compatibility release (v0.2.0): only the loomux state directories and
// configuration files are read; the former mux-* directories and ~/.config/mux files a home may still hold are not.

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestAStateDirectoryIsTheLoomuxOneOnly(t *testing.T) {
	home := gokit.Home(t)
	jobs := StateDirs(home, "loomux-job", "rex")
	if want := []string{filepath.Join(home, "loomux-job", "rex")}; !equal(jobs, want) {
		t.Errorf("loomux-job: %v, the former mux-job is no longer read", jobs)
	}
	if got := StateDirs(home, "herdr-service"); !equal(got, []string{filepath.Join(home, "herdr-service")}) {
		t.Errorf("herdr-service: %v", got)
	}
	write := func(path string) {
		os.MkdirAll(filepath.Dir(path), 0o700)
		os.WriteFile(path, []byte("{}\n"), 0o600)
	}
	former := filepath.Join(home, "mux-job", "rex")
	write(filepath.Join(former, "a.json"))
	if got := StateFile(jobs, "a.json"); got != filepath.Join(jobs[0], "a.json") {
		t.Errorf("a record only the former directory holds is not read: %s", got)
	}
	write(filepath.Join(jobs[0], "b.json"))
	write(filepath.Join(jobs[0], "c.json"))
	write(filepath.Join(former, "d.json"))
	if got, want := StateGlob(jobs, "*.json"), []string{filepath.Join(jobs[0], "b.json"),
		filepath.Join(jobs[0], "c.json")}; !equal(got, want) {
		t.Errorf("the loomux records only, sorted: %v", got)
	}
	if got := StateFile(jobs, "b.json"); got != filepath.Join(jobs[0], "b.json") {
		t.Errorf("a loomux record: %s", got)
	}
	if _, err := os.Stat(filepath.Join(former, "a.json")); err != nil {
		t.Errorf("the former directory is never moved or deleted: %v", err)
	}
	t.Setenv("XDG_STATE_HOME", home)
	if got := StateDir(nil, "job"); got != filepath.Join(home, "loomux-job") {
		t.Errorf("StateDir: %s", got)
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

func TestAConfigFileIsTheLoomuxOneEvenWhereOnlyTheFormerOneExists(t *testing.T) {
	xdg := gokit.Home(t)
	env := Env{"XDG_CONFIG_HOME": xdg}
	current, former := filepath.Join(xdg, "loomux", "notify.toml"), filepath.Join(xdg, "mux", "notify.toml")
	if got := ConfigFile(env, "notify.toml"); got != current {
		t.Errorf("neither: %s", got)
	}
	os.MkdirAll(filepath.Dir(former), 0o700)
	os.WriteFile(former, nil, 0o600)
	if got := ConfigFile(env, "notify.toml"); got != current {
		t.Errorf("only the former, which is no longer read: %s", got)
	}
	if got := ConfigFile(env, "routing.toml"); got != filepath.Join(xdg, "loomux", "routing.toml") {
		t.Errorf("per file: %s", got)
	}
	if got := ConfigFile(Env{"HOME": "/h"}, "config.toml"); got != "/h/.config/loomux/config.toml" {
		t.Errorf("without XDG_CONFIG_HOME: %s", got)
	}
}
