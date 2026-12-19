package syncmain

// installer/sync, the entry point (#311): a POSIX shell wrapper that finds the pinned Go, builds the installer into a
// cache keyed by its sources' hash (or reuses it) and runs it with the same arguments. These run the real wrapper with
// the real pinned Go (the one running this suite, placed where mise installs it in a temporary home) and Go's build
// and module caches of the caller, so a build is warm and offline.

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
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
	gokit.NoGoTelemetry(t, h.home) // the build ran the pinned Go with HOME there (#340)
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
	// Its own name, whatever an inherited LOOMATIC_SYNC_PROG says (the forwarding stub that set one retired).
	inherited := runWrapper(t, checkout, gokit.With(h.env, ProgVariable+"=sync.py"), "--help")
	if !strings.Contains(inherited.stdout, "usage: sync [-h]") {
		t.Fatalf("the program name: %s", inherited.stdout)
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

// pinnedGoOnPath is a directory holding only a link to the pinned Go, for a PATH.
func pinnedGoOnPath(t *testing.T) string {
	t.Helper()
	_, goBinary := pinnedGo(t)
	bin := t.TempDir()
	if err := os.Symlink(goBinary, filepath.Join(bin, "go")); err != nil {
		t.Fatal(err)
	}
	return bin
}

// No command is install, as the installer's parser takes it: the explicit one fetches missing modules, and help is
// no install at all (#331 review).
func TestABareSyncIsAnInstallAndHelpNone(t *testing.T) {
	h := newWrapperHome(t, true)
	checkout := gokit.RepoPath(t, ".")
	env := gokit.With(h.env, "GOMODCACHE="+filepath.Join(h.home, "empty-module-cache"),
		"GOPROXY=file://"+filepath.Join(h.home, "no-proxy"), "GOSUMDB=off")
	for _, args := range [][]string{{}, {"--"}} {
		result := runWrapper(t, checkout, env, args...)
		if result.code != 69 || !strings.Contains(result.stderr, "go mod download failed") {
			t.Fatalf("%q: not the explicit install: %d\n%s", args, result.code, result.stderr)
		}
	}
	for _, args := range [][]string{{"install", "--help"}, {"install", "-h"}, {"install", "--he"}} {
		result := runWrapper(t, checkout, env, args...)
		if result.code != 69 || !strings.Contains(result.stderr, "not in the module cache") {
			t.Fatalf("%q fetched: %d\n%s", args, result.code, result.stderr)
		}
	}
	if entries := cacheEntries(t, h.cache); entries != nil {
		t.Fatalf("cache written: %v", entries)
	}
}

// Without the Go, a bare sync of an access-only home takes the shell path; an install for another home (--home) does
// not (the shell path installs into $HOME only) and names the bootstrap.
func TestABareSyncOfAnAccessOnlyHomeTakesTheShellPath(t *testing.T) {
	repo := fixtureRepo(t)
	_, home, homeEnv := accessOnlyHomes(t)
	env := gokit.With(homeEnv(home), "MISE_DATA_DIR="+filepath.Join(home, "no-mise"))
	sync := func(args ...string) syncResult { return runWrapper(t, repo, env, args...) }
	if result := sync("install", "--yes", "--profile", "access-only"); result.code != 0 {
		t.Fatalf("first install: %d\n%s", result.code, result.stderr)
	}
	if result := sync(); result.code != 0 || !strings.Contains(result.stdout, "Profile: access-only (the install record") {
		t.Fatalf("bare: %d\n%s\n%s", result.code, result.stdout, result.stderr)
	}
	other := filepath.Join(t.TempDir(), "other")
	for _, args := range [][]string{{"install", "--yes", "--home", other}, {"install", "--yes", "--home=" + other},
		{"install", "--yes", "--ho", other}} {
		result := sync(args...)
		if result.code != 69 || !strings.Contains(result.stderr, "run "+filepath.Join(repo, "installer/bootstrap")) {
			t.Fatalf("%q: %d\n%s%s", args, result.code, result.stdout, result.stderr)
		}
	}
	if _, err := os.Lstat(other); !os.IsNotExist(err) {
		t.Fatalf("the other home was written: %v", err)
	}
}

// An install builds the components' Go commands with mise's pinned Go alone, so the same version on PATH is refused
// before anything is written (never a sync whose hooks switch to commands it could not build); any other command
// still runs with it.
func TestAnInstallNeedsMisesPinnedGoNotOneOnPath(t *testing.T) {
	h := newWrapperHome(t, false)
	checkout := gokit.RepoPath(t, ".")
	env := gokit.With(h.env, "PATH="+gokit.SystemPath(pinnedGoOnPath(t)))
	target := filepath.Join(h.home, "target")
	for _, args := range [][]string{{"install", "--yes", "--skip-dependency-install", "--home", target},
		{"install", "--yes", "--home", target}, {}} {
		result := runWrapper(t, checkout, env, args...)
		if result.code != 69 || result.stdout != "" ||
			!strings.Contains(result.stderr, "mise's pinned Go only") ||
			!strings.Contains(result.stderr, "is not installed: run "+filepath.Join(checkout, "installer/bootstrap")) {
			t.Fatalf("%q: %d\n%s\n%s", args, result.code, result.stdout, result.stderr)
		}
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatalf("the home was written: %v", err)
	}
	if entries := cacheEntries(t, h.cache); entries != nil {
		t.Fatalf("cache written: %v", entries)
	}
	if result := runWrapper(t, checkout, env, "list"); result.code != 0 || !strings.HasPrefix(result.stdout, "Components\n") {
		t.Fatalf("list with the pinned Go on PATH: %d\n%s", result.code, result.stderr)
	}
	if result := runWrapper(t, checkout, env, "install", "--help"); result.code != 0 {
		t.Fatalf("install --help with the pinned Go on PATH: %d\n%s", result.code, result.stderr)
	}
}

// appendComment changes checkout's installer sources (a new build).
func appendComment(t *testing.T, checkout, text string) {
	t.Helper()
	main := filepath.Join(checkout, "tools/installer/cmd/loomatic-sync/main.go")
	data, err := os.ReadFile(main)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(main, append(data, []byte("\n// "+text+"\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A build removes another entry only when no sync runs: one that runs (it holds the cache lock shared until its
// installer exits) keeps its entry, and syncs of different sources running at once all succeed.
func TestSyncsOfDifferentSourcesNeverRemoveAnEntryInUse(t *testing.T) {
	h := newWrapperHome(t, true)
	first, second := copyInstallerSources(t), copyInstallerSources(t)
	appendComment(t, second, "second")
	if result := runWrapper(t, first, h.env, "--help"); result.code != 0 {
		t.Fatalf("first: %d\n%s", result.code, result.stderr)
	}
	used := cacheEntries(t, h.cache)
	// A running sync of the first checkout: the shared lock its installer holds.
	held, err := os.OpenFile(h.cache+".lock", os.O_RDONLY|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(held.Fd()), syscall.LOCK_SH); err != nil {
		t.Fatal(err)
	}
	if result := runWrapper(t, second, h.env, "--help"); result.code != 0 {
		t.Fatalf("second: %d\n%s", result.code, result.stderr)
	}
	if got := cacheEntries(t, h.cache); len(got) != 2 || !slices.Contains(got, used[0]) {
		t.Fatalf("the running sync's entry was removed: %v (it used %v)", got, used)
	}
	held.Close()
	appendComment(t, second, "third")
	if result := runWrapper(t, second, h.env, "--help"); result.code != 0 {
		t.Fatalf("third: %d\n%s", result.code, result.stderr)
	}
	if got := cacheEntries(t, h.cache); len(got) != 1 || slices.Contains(got, used[0]) {
		t.Fatalf("an idle cache keeps former builds: %v", got)
	}
	for round := range 3 {
		var wait sync.WaitGroup
		results := make([]syncResult, 2)
		for index, checkout := range []string{first, second} {
			appendComment(t, checkout, fmt.Sprintf("round %d", round))
			wait.Add(1)
			go func() {
				defer wait.Done()
				results[index] = runWrapper(t, checkout, h.env, "--help")
			}()
		}
		wait.Wait()
		for index, result := range results {
			if result.code != 0 {
				t.Fatalf("round %d, checkout %d: %d\n%s", round, index, result.code, result.stderr)
			}
		}
	}
}

// A broken entry (a directory or an empty file where the binary goes) is rebuilt, never built into.
func TestABrokenCacheEntryIsRebuilt(t *testing.T) {
	h := newWrapperHome(t, true)
	checkout := gokit.RepoPath(t, ".")
	if result := runWrapper(t, checkout, h.env, "--help"); result.code != 0 {
		t.Fatalf("build: %d\n%s", result.code, result.stderr)
	}
	binary := filepath.Join(h.cache, cacheEntries(t, h.cache)[0], "loomatic-sync")
	for _, broken := range []string{"directory", "empty"} {
		if err := os.Remove(binary); err != nil {
			t.Fatal(err)
		}
		if broken == "directory" {
			err := os.MkdirAll(filepath.Join(binary, "inside"), 0o755)
			if err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(binary, nil, 0o755); err != nil {
			t.Fatal(err)
		}
		if result := runWrapper(t, checkout, h.env, "--help"); result.code != 0 ||
			!strings.Contains(result.stdout, "usage: sync") {
			t.Fatalf("%s: %d\n%s", broken, result.code, result.stderr)
		}
		if info, err := os.Lstat(binary); err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			t.Fatalf("%s: not rebuilt: %v %v", broken, info, err)
		}
	}
}

// A source it cannot read fails the hash, never a hash of part of the sources.
func TestAnUnreadableSourceFailsTheHash(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads any file")
	}
	h := newWrapperHome(t, true)
	checkout := copyInstallerSources(t)
	source := filepath.Join(checkout, "tools/installer/cmd/loomatic-sync/main.go")
	if err := os.Chmod(source, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(source, 0o644) })
	result := runWrapper(t, checkout, h.env, "--help")
	if result.code != 70 || !strings.Contains(result.stderr, "cannot hash the installer's sources") {
		t.Fatalf("%d\n%s", result.code, result.stderr)
	}
	if entries := cacheEntries(t, h.cache); entries != nil {
		t.Fatalf("cache written: %v", entries)
	}
}

// The installer keeps installer/sync's cache lock for itself: what it runs (a service an install starts) does not
// inherit the descriptor, so it never holds the cache's entries for its whole life.
func TestTheInstallerKeepsTheCacheLockFromWhatItRuns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "installer.lock")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	fd, err := syscall.Open(path, syscall.O_RDONLY, 0) // inherited, as installer/sync's descriptor is
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	inherits := func() bool {
		return exec.Command("/bin/sh", "-c", fmt.Sprintf("[ -e /dev/fd/%d ]", fd)).Run() == nil
	}
	if !inherits() {
		t.Skip("a child does not see an inherited descriptor in /dev/fd here")
	}
	KeepLock(fmt.Sprint(fd))
	if inherits() {
		t.Fatal("a command the installer runs inherits the cache lock")
	}
	for _, value := range []string{"", "x", "2"} {
		KeepLock(value) // no descriptor, or a standard one: nothing
	}
}

// The cache's own paths are written only where they are real: a symbolic link at loomatic, installer, installer.lock
// or the entry's directory (to nothing, or to a directory outside the home) fails before anything is written there or
// where it points (#331 re-review N2).
func TestTheWrapperNeverWritesThroughALinkInTheCache(t *testing.T) {
	checkout := gokit.RepoPath(t, ".")
	for _, test := range []struct {
		link      string // under the cache root (XDG_CACHE_HOME); KEY: the entry's directory (its build removed)
		directory bool   // the link points to an existing directory, else to nothing
	}{
		{"loomatic", true},
		{"loomatic", false},
		{"loomatic/installer", true},
		{"loomatic/installer.lock", false},
		{"loomatic/installer/KEY", true},
		{"loomatic/installer/KEY", false},
	} {
		h := newWrapperHome(t, true)
		if strings.HasSuffix(test.link, "/KEY") {
			// The key hashes the Go's path too (this home's): a build here names it.
			if result := runWrapper(t, checkout, h.env, "--help"); result.code != 0 {
				t.Fatalf("build: %d\n%s", result.code, result.stderr)
			}
			key := cacheEntries(t, h.cache)[0]
			if err := os.RemoveAll(filepath.Join(h.cache, key)); err != nil {
				t.Fatal(err)
			}
			test.link = strings.TrimSuffix(test.link, "KEY") + key
		}
		outside := filepath.Join(t.TempDir(), "outside")
		if test.directory {
			if err := os.MkdirAll(outside, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		link := filepath.Join(filepath.Dir(filepath.Dir(h.cache)), test.link)
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, link); err != nil {
			t.Fatal(err)
		}
		before := treeOf(t, h.home)
		result := runWrapper(t, checkout, h.env, "--help")
		if result.code != 70 || !strings.Contains(result.stderr, "sync: "+link+" is a symbolic link: installer/sync "+
			"never writes through one; remove it") {
			t.Fatalf("%s (directory %v): %d\n%s%s", test.link, test.directory, result.code, result.stdout,
				result.stderr)
		}
		if after := treeOf(t, h.home); !slices.Equal(after, before) {
			t.Fatalf("%s: the home changed:\nbefore %q\nafter  %q", test.link, before, after)
		}
		if entries, err := os.ReadDir(outside); test.directory && (err != nil || len(entries) != 0) {
			t.Fatalf("%s: written through the link: %v %v", test.link, entries, err)
		} else if _, err := os.Lstat(outside); !test.directory && !os.IsNotExist(err) {
			t.Fatalf("%s: created through the link: %v", test.link, err)
		}
	}
}
