package checks

// test_antigravity_bootstrap.py's test_runtime_check_accepts_only_the_managed_pinned_cli.

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

func lookup(values map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) { value, ok := values[name]; return value, ok }
}

func TestRuntimeCheckAcceptsOnlyTheManagedPinnedCLI(t *testing.T) {
	repo, err := fixture.FixtureRepo()
	if err != nil {
		t.Fatal(err)
	}
	pinned, err := misePin(repo, antigravityKey)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(repo, "installer/mise.toml"))
	table, _ := py.LoadsTOML(string(data))
	if !py.Equal(py.Dict(py.Dict(table.Value("tools")).Value("http:antigravity-cli")).Value("version"), pinned) {
		t.Fatalf("pin %q", pinned)
	}
	home := shortTemp(t)
	none := lookup(nil)
	binary := ManagedAgy(home, pinned, none)
	if binary != filepath.Join(home, ".local/share/mise/installs/http-antigravity-cli", pinned, "agy") {
		t.Fatalf("managed %s", binary)
	}
	if got := ManagedAgy(home, pinned, lookup(map[string]string{"XDG_DATA_HOME": "/x"})); got !=
		"/x/mise/installs/http-antigravity-cli/"+pinned+"/agy" {
		t.Fatalf("XDG %s", got)
	}
	if got := ManagedAgy(home, pinned, lookup(map[string]string{"MISE_DATA_DIR": "/m"})); got !=
		"/m/installs/http-antigravity-cli/"+pinned+"/agy" {
		t.Fatalf("MISE_DATA_DIR %s", got)
	}
	if got := AgyProblems(home, pinned, "", "", none); !reflect.DeepEqual(got, []string{"agy is not on PATH"}) {
		t.Fatalf("%q", got)
	}
	write := func(path string) {
		if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(binary)
	link := filepath.Join(home, ".local/bin/agy")
	os.MkdirAll(filepath.Dir(link), 0o777)
	if err := os.Symlink(binary, link); err != nil {
		t.Fatal(err)
	}
	if got := AgyProblems(home, pinned, link, pinned+"\n", none); len(got) > 0 {
		t.Fatalf("%q", got)
	}
	other := filepath.Join(home, "elsewhere/agy")
	write(other)
	problems := AgyProblems(home, pinned, other, "1.5.99\n", none)
	if len(problems) != 2 || !strings.Contains(problems[0], "is not the managed copy") ||
		!strings.Contains(problems[1], "not the pinned") {
		t.Fatalf("%q", problems)
	}
	// The former archive install (~/.local/share/antigravity/<pin>) is no managed copy any more.
	former := filepath.Join(home, ".local/share/antigravity", pinned, "antigravity")
	write(former)
	os.Remove(link)
	if err := os.Symlink(former, link); err != nil {
		t.Fatal(err)
	}
	if got := AgyProblems(home, pinned, link, pinned+"\n", none); len(got) == 0 || !strings.Contains(got[0],
		"is not the managed copy") {
		t.Fatalf("%q", got)
	}
}
