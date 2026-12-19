package fixture_test

// test_fixture_tree.py: the fixture repository's switch, its Go stubs and its executables (#228, #244).

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
)

func TestMain(m *testing.M) {
	code := gokit.Main(m)
	fixture.Cleanup()
	os.Exit(code)
}

// repo is the fixture repository itself, whatever the caller's switch.
func repo(t *testing.T) string {
	t.Helper()
	t.Setenv(fixture.Trees, "")
	root, err := fixture.FixtureRepo()
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func TestCheckoutSelectsTheCheckout(t *testing.T) {
	t.Setenv(fixture.Trees, "checkout")
	root, err := fixture.FixtureRepo()
	if err != nil || root != fixture.Checkout() {
		t.Fatalf("got %q, %v; want the checkout %q", root, err, fixture.Checkout())
	}
}

func TestAnUnknownValueIsRefused(t *testing.T) {
	for _, value := range []string{"real", "1", "Checkout", "fixture"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv(fixture.Trees, value)
			if _, err := fixture.FixtureRepo(); err == nil || !strings.Contains(err.Error(), fixture.Trees) {
				t.Fatalf("got %v, want a refusal naming %s", err, fixture.Trees)
			}
		})
	}
}

func TestAGoSyncRootsSourceStubsAsAMainPackageOfTheFixtureModule(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	source := filepath.Join(root, "tools/demo/cmd/demo")
	if err := fixture.WriteStub(root, fixture.Source{Path: source, Kind: "go", Executable: true}); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(source)
	if len(entries) != 1 || entries[0].Name() != "main.go" {
		t.Fatalf("entries %v, want [main.go]", entries)
	}
	if data, _ := os.ReadFile(filepath.Join(source, "main.go")); !strings.Contains(string(data), "package main\n") {
		t.Fatalf("main.go is no main package: %q", data)
	}
	if data, _ := os.ReadFile(filepath.Join(root, "go.mod")); string(data) != fixture.GoModStub {
		t.Fatalf("go.mod %q", data)
	}
	// A second command keeps the one go.mod; an existing source is left as it is.
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module kept\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(root, "tools/demo/cmd/other"), source} {
		if err := fixture.WriteStub(root, fixture.Source{Path: path, Kind: "go", Executable: true}); err != nil {
			t.Fatal(err)
		}
	}
	if data, _ := os.ReadFile(filepath.Join(root, "go.mod")); string(data) != "module kept\n" {
		t.Fatalf("go.mod rewritten: %q", data)
	}
	if info, err := os.Stat(filepath.Join(root, "tools/demo/cmd/other/main.go")); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("the second command's stub is missing: %v", err)
	}
}

func TestEveryExecutableTheInstallerCopiesCanRun(t *testing.T) {
	root := repo(t)
	sources, err := fixture.Sources(root)
	if err != nil {
		t.Fatal(err)
	}
	var executables []string
	for _, source := range sources {
		if source.Kind == "file" && source.Executable {
			executables = append(executables, source.Path)
		}
	}
	if !slices.Contains(executables, filepath.Join(root, "tools/helpers/bin/rex")) {
		t.Fatalf("the rex shim is not among the executables: %v", executables)
	}
	for _, source := range executables {
		relative, _ := filepath.Rel(root, source)
		t.Run(relative, func(t *testing.T) {
			info, err := os.Stat(source)
			if err != nil || !info.Mode().IsRegular() {
				t.Fatalf("not a file: %v", err)
			}
			if info.Mode()&0o111 == 0 {
				t.Fatal("not executable")
			}
			if data, _ := os.ReadFile(source); !strings.HasPrefix(string(data), "#!") {
				t.Fatal("no interpreter line")
			}
		})
	}
}

func TestTheRexShimRunsRexBinDirAndExits127WithoutIt(t *testing.T) {
	shim := filepath.Join(repo(t), "tools/helpers/bin/rex")
	root, _ := filepath.EvalSymlinks(t.TempDir())
	fake := filepath.Join(root, "fake-bin/rex")
	if err := os.MkdirAll(filepath.Dir(fake), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fake, []byte("#!/bin/sh\necho \"$*\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	missing := "rex: no Rex CLI found (fixture shim)\n"
	for _, test := range []struct {
		name           string
		extra          []string
		code           int
		stdout, stderr string
	}{
		{"rex bin dir", []string{"REX_BIN_DIR=" + filepath.Dir(fake)}, 0, "skill setup --json\n", ""},
		{"no rex bin dir", nil, 127, "", missing},
		{"no rex in it", []string{"REX_BIN_DIR=" + root}, 127, "", missing},
		{"itself", []string{"REX_BIN_DIR=" + filepath.Dir(shim)}, 127, "", missing},
	} {
		t.Run(test.name, func(t *testing.T) {
			command := exec.Command(shim, "skill", "setup", "--json")
			command.Env = append([]string{"PATH=" + gokit.SystemPath(), "HOME=" + root}, test.extra...)
			var stdout, stderr strings.Builder
			command.Stdout, command.Stderr = &stdout, &stderr
			err := command.Run()
			code := 0
			if exit, ok := err.(*exec.ExitError); ok {
				code = exit.ExitCode()
			} else if err != nil {
				t.Fatalf("the fixture rex shim cannot start: %v", err)
			}
			if code != test.code || stdout.String() != test.stdout || stderr.String() != test.stderr {
				t.Fatalf("got (%d, %q, %q), want (%d, %q, %q)", code, stdout.String(), stderr.String(), test.code,
					test.stdout, test.stderr)
			}
		})
	}
}
