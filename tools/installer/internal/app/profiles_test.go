package app

// test_install_profiles.py (ProfileFileTests and the antidote helpers of AntidoteManualStepTests): the shipped
// profiles, their machine neutrality and the refusals of an invalid one; the bounded, never-blocking read of
// ~/.antidote's HEAD and the command that checks antidote out at its pin. The command-line cases are in
// syncmain/install_profiles_test.go.

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

const (
	pinnedAntidote = "db7fc72fe4def06248893584f43857c0858a7a3e"
	formerAntidote = "9bb69ab99c6f05d6e6ae237f7ce222eeeb5b4a14"
)

func TestTheShippedProfilesLoadAndFullIsTheBuiltInDefault(t *testing.T) {
	repo := fixtureRepo(t)
	manifest := loadManifest(t, repo)
	if got := ProfileNames(repo); !slices.Equal(got, []string{"access-only", "full"}) {
		t.Errorf("profiles %v", got)
	}
	full, err := LoadProfile(repo, "full", manifest)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(full.Components, Full.Components) || full.PackageSteps != Full.PackageSteps ||
		!reflect.DeepEqual(full.Manual, Full.Manual) {
		t.Errorf("full %+v, want %+v", full, Full)
	}
	access, err := LoadProfile(repo, "access-only", manifest)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(access.Components, []string{"zsh", "bash-login"}) || access.PackageSteps {
		t.Errorf("access-only %+v", access)
	}
	// Rex only (#239, one backend per machine): its backend, a manual step; no Herdr TUI.
	var commands [][]string
	for _, step := range access.Manual {
		commands = append(commands, step.Commands)
	}
	if !reflect.DeepEqual(commands, [][]string{{"zsh"}, {"rex"}}) {
		t.Errorf("manual %v", commands)
	}
	if access.MuxBackend != "rex" || full.MuxBackend != "" {
		t.Errorf("backends %q %q", access.MuxBackend, full.MuxBackend)
	}
	// The bash-login component is opt-in: never a default of the full profile.
	defaults := py.Dict(py.Get(py.Get(manifest, "defaults"), "components"))
	for _, platform := range defaults.Keys() {
		names, _ := py.StringList(defaults.Value(platform))
		if slices.Contains(names, "bash-login") {
			t.Errorf("%s defaults name bash-login", platform)
		}
	}
}

// G7: no home path, account, host or address; the manual steps point at the documentation.
func TestProfileFilesAreMachineNeutral(t *testing.T) {
	repo := fixtureRepo(t)
	paths, err := filepath.Glob(filepath.Join(repo, "installer/profiles/*.toml"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no profiles: %v", err)
	}
	sort.Strings(paths)
	personal := regexp.MustCompile(`/home/|/Users/|@|https?://|\b\d{1,3}(\.\d{1,3}){3}\b`)
	for _, path := range paths {
		text := string(readFile(t, path))
		if personal.MatchString(text) {
			t.Errorf("%s names a machine", filepath.Base(path))
		}
		table, err := py.LoadsTOML(text)
		if err != nil {
			t.Fatal(err)
		}
		for _, step := range py.Iter(py.GetOr(table, "manual", []any{})) {
			if !strings.HasPrefix(py.Str(py.Get(step, "step")), "docs/package-sources.md, ") {
				t.Errorf("%s: step %v", filepath.Base(path), step)
			}
		}
	}
}

func TestInvalidProfilesAreRefused(t *testing.T) {
	manifest := loadManifest(t, fixtureRepo(t))
	valid := func() *py.Object {
		return py.NewObject("description", "d", "components", []any{"zsh"}, "package_steps", false)
	}
	for _, item := range []struct {
		data    *py.Object
		message string
	}{
		{valid().Set("extra", int64(1)), "unknown keys extra"},
		{valid().Set("description", ""), "description must be"},
		{valid().Set("package_steps", "no"), "package_steps must be"},
		{valid().Set("components", []any{}), "components must be a non-empty list"},
		{valid().Set("components", []any{"zsh", "zsh"}), "components must be a non-empty list"},
		{valid().Set("components", []any{"nope"}), "unknown components nope"},
		{valid().Set("components", []any{"bash"}), "install packages only"},
		{py.NewObject("description", "d", "package_steps", false), "lists its components"},
		{valid().Set("manual", []any{py.NewObject("name", "x", "commands", []any{"/bin/x"}, "step", "s")}), "no path"},
		{valid().Set("manual", []any{py.NewObject("name", "x", "commands", []any{"x"})}), "exactly name, commands and step"},
	} {
		_, err := ParseProfile("p", item.data, manifest, "installer/profiles/p.toml")
		if err == nil || !strings.Contains(err.Error(), item.message) {
			t.Errorf("%s: %v, want %q", py.MustDumps(item.data, py.DumpOptions{}), err, item.message)
		}
	}
}

func TestTheAntidoteCheckReadsABoundedHeadAndNeverBlocks(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".antidote")
	writeFile(t, filepath.Join(root, "antidote.zsh"), []byte("# antidote\n"), 0o644)
	head := filepath.Join(root, ".git/HEAD")
	if err := os.MkdirAll(filepath.Dir(head), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct{ text, problem string }{
		{pinnedAntidote, ""}, {pinnedAntidote + "\n", ""},
		{formerAntidote, "is not checked out"}, {"ref: refs/heads/" + pinnedAntidote + "\n", "is not checked out"},
		{pinnedAntidote + "\n" + strings.Repeat("#", 256), "is not checked out"}, {"", "is not checked out"},
	} {
		writeFile(t, head, []byte(item.text), 0o644)
		found := AntidoteState(root)
		if (item.problem == "" && found != "") || !strings.Contains(found, item.problem) {
			t.Errorf("%.60q: %q, want %q", item.text, found, item.problem)
		}
	}
	// A directory, a FIFO (never opened to block) or a missing HEAD is no checkout; no antidote.zsh is missing.
	if err := os.Remove(head); err != nil {
		t.Fatal(err)
	}
	if got := AntidoteState(root); got != "is not a git checkout" {
		t.Errorf("missing HEAD: %q", got)
	}
	if err := syscall.Mkfifo(head, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := AntidoteState(root); got != "is not a git checkout" {
		t.Errorf("FIFO: %q", got)
	}
	if err := os.Remove(head); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(head, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := AntidoteState(root); got != "is not a git checkout" {
		t.Errorf("directory: %q", got)
	}
	if err := os.Remove(head); err != nil {
		t.Fatal(err)
	}
	writeFile(t, head, []byte(pinnedAntidote), 0o644)
	if err := os.Remove(filepath.Join(root, "antidote.zsh")); err != nil {
		t.Fatal(err)
	}
	if got := AntidoteState(root); got != "is missing" {
		t.Errorf("no antidote.zsh: %q", got)
	}
}

// docs/package-sources.md carries the same command (tests/repo/bootstrap_docs_test.go).
func TestTheNamedCommandChecksOutAntidoteAtItsPinnedCommit(t *testing.T) {
	want := "git init -q ~/.antidote && git -C ~/.antidote fetch -q --depth 1 https://github.com/mattmc3/antidote.git " +
		pinnedAntidote + " && git -C ~/.antidote -c advice.detachedHead=false checkout -q --detach " + pinnedAntidote
	if got := AntidoteCommand(); got != want {
		t.Errorf("command %q", got)
	}
	manifest := loadManifest(t, fixtureRepo(t))
	if antigen := py.Get(py.Get(py.Get(manifest, "retired"), "dependencies"), "antigen"); !py.Equal(antigen, []any{}) {
		t.Errorf("antigen %v", antigen)
	}
}
