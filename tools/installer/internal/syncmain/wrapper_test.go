package syncmain

// installer/sync, the entry point (#311): a POSIX shell wrapper that finds the pinned Go, builds the installer into a
// cache keyed by its sources' hash (or reuses it) and runs it with the same arguments. These run the real wrapper with
// the real pinned Go (the one running this suite, placed where mise installs it in a temporary home) and Go's build
// and module caches of the caller, so a build is warm and offline.

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

var pinnedGoLine = regexp.MustCompile(`(?m)^go = "([0-9.]+)"\s*$`)

// pinnedGo is installer/mise.toml's go version and the go binary of this suite's toolchain (skips when they differ:
// the wrapper builds with the pinned Go only).
func pinnedGo(t *testing.T) (string, string) {
	t.Helper()
	data, err := os.ReadFile(gokit.RepoPath(t, "installer/mise.toml"))
	if err != nil {
		t.Fatal(err)
	}
	match := pinnedGoLine.FindSubmatch(data)
	if match == nil {
		t.Fatal("installer/mise.toml pins no go")
	}
	version := string(match[1])
	if runtime.Version() != "go"+version {
		t.Skipf("this suite runs on %s, not the pinned go%s", runtime.Version(), version)
	}
	goBinary := filepath.Join(runtime.GOROOT(), "bin", "go")
	if found, err := exec.LookPath("go"); err == nil {
		goBinary = found
	}
	return version, goBinary
}

type wrapperHome struct {
	home, cache string
	env         []string
}

// newWrapperHome is a temporary home whose mise installs hold the pinned Go (a link to this suite's), with the
// caller's Go caches, a system PATH (no go on it) and a cache directory of its own.
func newWrapperHome(t *testing.T, withGo bool) wrapperHome {
	t.Helper()
	env := gokit.Env(t)
	home, _ := gokit.Lookup(env, "HOME")
	data := filepath.Join(home, "mise-data")
	if withGo {
		version, goBinary := pinnedGo(t)
		bin := filepath.Join(data, "installs/go", version, "bin")
		if err := os.MkdirAll(bin, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(goBinary, filepath.Join(bin, "go")); err != nil {
			t.Fatal(err)
		}
	}
	cache := filepath.Join(home, "cache")
	return wrapperHome{home, filepath.Join(cache, "loomatic/installer"), gokit.With(env, "MISE_DATA_DIR="+data,
		"XDG_CACHE_HOME="+cache, "PATH="+gokit.SystemPath())}
}

// runWrapper runs sh <checkout>/installer/sync args in env.
func runWrapper(t *testing.T, checkout string, env []string, args ...string) syncResult {
	t.Helper()
	command := exec.Command("/bin/sh", append([]string{filepath.Join(checkout, "installer/sync")}, args...)...)
	command.Env, command.Dir = env, t.TempDir()
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return syncResult{code, stdout.String(), stderr.String()}
}

func cacheEntries(t *testing.T, cache string) []string {
	t.Helper()
	entries, err := os.ReadDir(cache)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func TestTheWrapperBuildsTheInstallerOnceThenReusesIt(t *testing.T) {
	h := newWrapperHome(t, true)
	checkout := gokit.RepoPath(t, ".")
	first := runWrapper(t, checkout, h.env, "list")
	if first.code != 0 || !strings.HasPrefix(first.stdout, "Components\n") {
		t.Fatalf("list: %d\n%s\n%s", first.code, first.stdout, first.stderr)
	}
	entries := cacheEntries(t, h.cache)
	if len(entries) != 1 || !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(entries[0]) {
		t.Fatalf("cache entries %v", entries)
	}
	binary := filepath.Join(h.cache, entries[0], "loomatic-sync")
	before, err := os.Stat(binary)
	if err != nil {
		t.Fatal(err)
	}
	second := runWrapper(t, checkout, h.env, "list")
	if second.code != 0 || second.stdout != first.stdout {
		t.Fatalf("second list: %d\n%s\n%s", second.code, second.stdout, second.stderr)
	}
	after, err := os.Stat(binary)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
		t.Fatal("the second run rebuilt the installer for the same sources")
	}
}

func TestTheWrapperForwardsTheArgumentsTheExitStatusAndItsName(t *testing.T) {
	h := newWrapperHome(t, true)
	checkout := gokit.RepoPath(t, ".")
	help := runWrapper(t, checkout, h.env, "--help")
	if help.code != 0 || !strings.Contains(help.stdout, "usage: sync [-h] {install,doctor,preview,list}") {
		t.Fatalf("--help: %d\n%s\n%s", help.code, help.stdout, help.stderr)
	}
	stub := runWrapper(t, checkout, gokit.With(h.env, ProgVariable+"=sync.py"), "--help")
	if !strings.Contains(stub.stdout, "usage: sync.py [-h]") {
		t.Fatalf("the forwarded name: %s", stub.stdout)
	}
	refused := runWrapper(t, checkout, h.env, "install", "--no-such-flag")
	if refused.code != 2 || !strings.Contains(refused.stderr, "unrecognized arguments: --no-such-flag") {
		t.Fatalf("a usage error: %d\n%s", refused.code, refused.stderr)
	}
	// The installer finds the checkout from the wrapper, never from the working directory, and the variables it
	// was handed do not reach what it runs.
	env := runWrapper(t, checkout, h.env, "render-contracts")
	if env.code != 0 {
		t.Fatalf("render-contracts: %d\n%s\n%s", env.code, env.stdout, env.stderr)
	}
}

func TestWithoutThePinnedGoTheWrapperChangesNothingAndNamesTheBootstrap(t *testing.T) {
	h := newWrapperHome(t, false)
	checkout := gokit.RepoPath(t, ".")
	for _, args := range [][]string{{"install", "--yes", "--skip-dependency-install"}, {"list"}} {
		result := runWrapper(t, checkout, h.env, args...)
		if result.code != 69 || result.stdout != "" ||
			!strings.Contains(result.stderr, filepath.Join(checkout, "installer/bootstrap")) {
			t.Fatalf("%v: %d\n%s\n%s", args, result.code, result.stdout, result.stderr)
		}
	}
	if entries := cacheEntries(t, h.cache); entries != nil {
		t.Fatalf("cache written: %v", entries)
	}
	// A go on PATH that is not the pinned version is no substitute.
	bin := filepath.Join(h.home, "other-go")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	fake := "#!/bin/sh\n[ \"$1 $2\" = 'env GOVERSION' ] && { echo go1.0.1; exit 0; }\necho \"ran: $*\" >&2\nexit 3\n"
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	result := runWrapper(t, checkout, gokit.With(h.env, "PATH="+gokit.SystemPath(bin)), "list")
	if result.code != 69 || strings.Contains(result.stderr, "ran:") ||
		!strings.Contains(result.stderr, "is not installed: run "+filepath.Join(checkout, "installer/bootstrap")) {
		t.Fatalf("another go on PATH: %d\n%s", result.code, result.stderr)
	}
}

func TestOnlyAnExplicitInstallFetchesMissingModules(t *testing.T) {
	h := newWrapperHome(t, true)
	checkout := gokit.RepoPath(t, ".")
	modules := filepath.Join(h.home, "empty-module-cache")
	// No proxy can answer: a fetch is visible as its failure.
	env := gokit.With(h.env, "GOMODCACHE="+modules, "GOPROXY=file://"+filepath.Join(h.home, "no-proxy"),
		"GOSUMDB=off")
	for _, args := range [][]string{
		{"install", "--yes", "--skip-dependency-install"},
		{"install", "--yes", "--skip-dep"},
		{"install", "--yes", "--dry-run"},
		{"list"},
	} {
		result := runWrapper(t, checkout, env, args...)
		if result.code != 69 || !strings.Contains(result.stderr, "not in the module cache: run "+
			filepath.Join(checkout, "installer/sync")+" install --yes") {
			t.Fatalf("%v: %d\n%s", args, result.code, result.stderr)
		}
	}
	result := runWrapper(t, checkout, env, "install", "--yes", "--components", "zsh")
	if result.code != 69 || !strings.Contains(result.stderr, "go mod download failed") {
		t.Fatalf("explicit install: %d\n%s", result.code, result.stderr)
	}
	if entries := cacheEntries(t, h.cache); entries != nil {
		t.Fatalf("cache written: %v", entries)
	}
}

// copyInstallerSources copies what installer/sync builds from into a new checkout.
func copyInstallerSources(t *testing.T) string {
	t.Helper()
	checkout := t.TempDir()
	for _, relative := range []string{"go.mod", "go.sum", "installer/sync", "installer/mise.toml", "tools/installer",
		"internal"} {
		source := gokit.RepoPath(t, relative)
		err := filepath.Walk(source, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(gokit.RepoPath(t, "."), path)
			target := filepath.Join(checkout, rel)
			if info.IsDir() {
				if info.Name() == "testdata" {
					return filepath.SkipDir
				}
				return os.MkdirAll(target, 0o755)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			return os.WriteFile(target, data, info.Mode().Perm())
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return checkout
}

func TestChangedSourcesRebuildAndReplaceOnlyFormerBuilds(t *testing.T) {
	h := newWrapperHome(t, true)
	checkout := copyInstallerSources(t)
	if result := runWrapper(t, checkout, h.env, "--help"); result.code != 0 {
		t.Fatalf("--help: %d\n%s", result.code, result.stderr)
	}
	first := cacheEntries(t, h.cache)
	// Not a build: kept.
	kept := filepath.Join(h.cache, "notes")
	if err := os.MkdirAll(kept, 0o755); err != nil {
		t.Fatal(err)
	}
	// A test file is no source of the binary: the same build.
	if err := os.WriteFile(filepath.Join(checkout, "tools/installer/cmd/loomatic-sync/extra_test.go"),
		[]byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if result := runWrapper(t, checkout, h.env, "--help"); result.code != 0 {
		t.Fatal(result.stderr)
	}
	if got := cacheEntries(t, h.cache); len(got) != 2 || got[0] != first[0] {
		t.Fatalf("a test file changed the build: %v -> %v", first, got)
	}
	main := filepath.Join(checkout, "tools/installer/cmd/loomatic-sync/main.go")
	data, err := os.ReadFile(main)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(main, append(data, []byte("\n// changed\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	if result := runWrapper(t, checkout, h.env, "--help"); result.code != 0 {
		t.Fatal(result.stderr)
	}
	got := cacheEntries(t, h.cache)
	if len(got) != 2 || got[0] == first[0] && got[1] == "notes" || !strings.Contains(strings.Join(got, " "), "notes") {
		t.Fatalf("after a source change: %v (before %v)", got, first)
	}
	for _, name := range got {
		if name == first[0] {
			t.Fatalf("the former build was kept: %v", got)
		}
	}
}

// installer/sync.py is a forwarding stub for one release (#311): any python3 runs installer/sync with the same
// arguments, under the name sync.py, with its exit status; it imports nothing but os and sys.
func TestTheSyncPyStubForwardsToTheWrapper(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3 on PATH")
	}
	data, err := os.ReadFile(gokit.RepoPath(t, "installer/sync.py"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if (strings.HasPrefix(line, "import ") || strings.HasPrefix(line, "from ")) && line != "import os" &&
			line != "import sys" {
			t.Fatalf("the stub imports %q", line)
		}
	}
	h := newWrapperHome(t, true)
	checkout := gokit.RepoPath(t, ".")
	for _, args := range [][]string{{"--help"}, {"install", "--no-such-flag"}} {
		command := exec.Command(python, append([]string{"-I", "-S", filepath.Join(checkout, "installer/sync.py")},
			args...)...)
		command.Env, command.Dir = h.env, t.TempDir()
		var stdout, stderr bytes.Buffer
		command.Stdout, command.Stderr = &stdout, &stderr
		err := command.Run()
		code := 0
		if exit, ok := err.(*exec.ExitError); ok {
			code = exit.ExitCode()
		}
		switch args[0] {
		case "--help":
			if code != 0 || !strings.Contains(stdout.String(), "usage: sync.py [-h] {install,doctor,preview,list}") {
				t.Fatalf("--help: %d\n%s\n%s", code, stdout.String(), stderr.String())
			}
		default:
			if code != 2 || !strings.Contains(stderr.String(), "sync.py: error: unrecognized arguments: --no-such-flag") {
				t.Fatalf("%v: %d\n%s", args, code, stderr.String())
			}
		}
	}
}
