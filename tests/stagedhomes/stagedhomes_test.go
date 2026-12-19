package stagedhomes

// The port of tests/repo/test_compare_staged_homes.py (#312): the comparison on two hand-made homes (no install runs):
// each side's own source and home paths compare equal, the install record, backups, installer/sync's build cache and
// the go command's telemetry are left out, and a changed content, executable bit, link target or a path on one side
// only is reported; an installer/sync revision installs with the pinned Go's environment. And the command end to end
// on a throwaway repository whose installer/sync is a shell script and whose go is a fake.

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

func write(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

// side makes root/name/{src,home}: an install record and a backup naming the run, a file naming both paths, an
// executable and a link into the source.
func side(t *testing.T, root, name string) (string, string) {
	t.Helper()
	source, home := filepath.Join(root, name, "src"), filepath.Join(root, name, "home")
	if err := os.MkdirAll(filepath.Join(source, "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(home, ".local/state/loomatic/installed.json"), `{"run": "`+name+"\"}\n", 0o644)
	write(t, filepath.Join(home, ".local/state/loomatic/backups/run/old"), name, 0o644)
	write(t, filepath.Join(home, ".config/tool.toml"), "home = \""+home+"\"\nsource = \""+source+"\"\n", 0o644)
	write(t, filepath.Join(home, ".local/bin/tool"), "#!/bin/sh\n", 0o755)
	if err := os.Symlink(filepath.Join(source, "skills"), filepath.Join(home, "skills")); err != nil {
		t.Fatal(err)
	}
	return source, home
}

func homes(t *testing.T) (string, string, string) {
	t.Helper()
	root := gokit.Home(t)
	_, base := side(t, root, "base")
	_, head := side(t, root, "head")
	return root, base, head
}

func compare(t *testing.T, root string) []string {
	t.Helper()
	snapshot := func(name string) map[string]Entry {
		found, err := Snapshot(filepath.Join(root, name, "home"), filepath.Join(root, name, "src"))
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	return Differences(snapshot("base"), snapshot("head"))
}

func TestEqualHomesCompareEqualWhateverTheirPathsAndRun(t *testing.T) {
	root, base, _ := homes(t)
	found, err := Snapshot(base, filepath.Join(root, "base/src"))
	if err != nil {
		t.Fatal(err)
	}
	if found["skills"] != (Entry{Kind: "link", Target: "<SRC>/skills"}) {
		t.Errorf("skills: %+v", found["skills"])
	}
	for path := range found {
		if strings.HasPrefix(path, ".local/state/loomatic/installed.json") || strings.HasPrefix(path, ".local/state/loomatic/backups") {
			t.Errorf("a run-specific path is compared: %s", path)
		}
	}
	if found[".local/bin/tool"].Exec != "x" || found[".config"].Kind != "dir" {
		t.Errorf("entries: %+v", found)
	}
	if lines := compare(t, root); len(lines) != 0 {
		t.Errorf("equal homes differ: %q", lines)
	}
}

func TestEveryKindOfChangeIsReported(t *testing.T) {
	root, base, head := homes(t)
	write(t, filepath.Join(head, ".config/tool.toml"), "changed\n", 0o644)
	if err := os.Chmod(filepath.Join(head, ".local/bin/tool"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(head, "skills")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "elsewhere"), filepath.Join(head, "skills")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(head, ".config/new"), "x", 0o644)
	write(t, filepath.Join(base, ".config/gone"), "x", 0o644)
	lines := compare(t, root)
	var heads []string
	for _, line := range lines {
		heads = append(heads, strings.Split(line, " (")[0])
	}
	want := []string{"only in base: .config/gone", "only in head: .config/new", "differs: .config/tool.toml",
		"differs: .local/bin/tool", "differs: skills"}
	if !slices.Equal(heads, want) {
		t.Errorf("%q", lines)
	}
	if !slices.Contains(lines, "differs: skills (link <SRC>/skills -> link "+filepath.Join(root, "elsewhere")+")") {
		t.Errorf("the link's line names no targets: %q", lines)
	}
}

func TestInstallerSyncsBuildCacheAndGoTelemetryAreLeftOut(t *testing.T) {
	root, base, head := homes(t)
	for index, home := range []string{base, head} { // each side's installer, built from its sources
		key := strings.Repeat(string(rune('0'+index)), 64)
		write(t, filepath.Join(home, ".cache/loomatic/installer", key, "loomatic-sync"), "binary "+key, 0o755)
		write(t, filepath.Join(home, ".cache/loomatic/installer.lock"), "", 0o644)
		for _, config := range []string{"Library/Application Support", ".config"} { // the go command's run counters
			write(t, filepath.Join(home, config, "go/telemetry/local/go.count"), "runs "+key, 0o644)
		}
	}
	if lines := compare(t, root); len(lines) != 0 {
		t.Errorf("run-specific caches are compared: %q", lines)
	}
}

func TestAnInstallerSyncRevisionInstallsWithThePinnedGo(t *testing.T) {
	root := gokit.Home(t)
	source, home := filepath.Join(root, "src"), filepath.Join(root, "home")
	write(t, filepath.Join(source, "installer/sync"), "#!/bin/sh\n", 0o755)
	toolchain := Toolchain{Go: "/pinned/bin/go", GOROOT: "/pinned", ModuleCache: "/mod", BuildCache: "/build"}
	environ := WrapperEnv([]string{"PATH=/usr/bin", "GOFLAGS=-x", "CGO_ENABLED=1", "HOME=/caller"}, toolchain, "/mise")
	var seen []string
	run := func(argv []string, dir string, env []string) (int, string, error) {
		seen = env
		want := []string{filepath.Join(source, "installer/sync"), "install", "--yes", "--skip-dependency-install", "--home",
			home, "--components", "zsh"}
		if !slices.Equal(argv, want) || dir != source {
			t.Errorf("argv %q in %s", argv, dir)
		}
		return 0, "", nil
	}
	if code, output, err := Install(source, home, "zsh", environ, run); code != 0 || output != "" || err != nil {
		t.Fatalf("%d %q %v", code, output, err)
	}
	for key, want := range map[string]string{"HOME": home, "MISE_DATA_DIR": "/mise", "GOMODCACHE": "/mod",
		"GOCACHE": "/build", "PATH": "/pinned/bin" + string(os.PathListSeparator) + "/usr/bin"} {
		if got, _ := gokit.Lookup(seen, key); got != want {
			t.Errorf("%s=%q, want %q", key, got, want)
		}
	}
	for _, key := range []string{"GOFLAGS", "CGO_ENABLED"} {
		if _, set := gokit.Lookup(seen, key); set {
			t.Errorf("the caller's %s reaches installer/sync", key)
		}
	}
	if !isDir(home) {
		t.Error("the home was not made")
	}
}

func TestAPythonInstallerRevisionIsRefused(t *testing.T) {
	for name, files := range map[string][]string{"installer/sync.py": {"installer/sync", "installer/sync.py"},
		"scripts/bootstrap.py": {"scripts/bootstrap.py"}} {
		source := gokit.Home(t)
		for _, file := range files {
			write(t, filepath.Join(source, file), "#!/bin/sh\n", 0o755)
		}
		run := func([]string, string, []string) (int, string, error) {
			t.Errorf("%s: installed", name)
			return 0, "", nil
		}
		if _, _, err := Install(source, filepath.Join(source, "home"), "", nil, run); !errors.Is(err, ErrPythonRevision) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// fakeRepository is a Git repository whose installer/sync (a shell script) installs a file naming the home and a
// link to the source, plus the content of the tree's payload file, and whose go (a fake on PATH) reports the pin.
func fakeRepository(t *testing.T) (string, []string) {
	t.Helper()
	base := gokit.Home(t)
	repo, bin := filepath.Join(base, "repo"), filepath.Join(base, "bin")
	write(t, filepath.Join(repo, "installer/mise.toml"), "[tools]\ngo = \"9.9.9\"\n", 0o644)
	write(t, filepath.Join(repo, "installer/sync"), `#!/bin/sh
# install --yes --skip-dependency-install --home HOME
home=$5
[ -n "$MISE_DATA_DIR" ] && [ -L "$MISE_DATA_DIR/installs/go/9.9.9" ] || { echo "no pinned Go"; exit 3; }
mkdir -p "$home/.config" "$home/.local/state/loomatic"
printf 'home=%s\n' "$home" > "$home/.config/where"
cp payload "$home/.config/payload"
ln -s "$PWD/payload" "$home/payload"
date > "$home/.local/state/loomatic/installed.json"
`, 0o755)
	write(t, filepath.Join(repo, "payload"), "one\n", 0o644)
	write(t, filepath.Join(bin, "go"), "#!/bin/sh\nprintf '/goroot\\ngo9.9.9\\n/mod\\n/build\\n'\n", 0o755)
	environ := gokit.With(gokit.Env(t), "PATH="+gokit.SystemPath(bin), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid")
	git(t, repo, environ, "init", "-q")
	git(t, repo, environ, "add", ".")
	git(t, repo, environ, "commit", "-q", "-m", "base")
	return repo, environ
}

func git(t *testing.T, repo string, environ []string, args ...string) {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", repo}, args...)...)
	command.Env = environ
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git %q: %v\n%s", args, err, output)
	}
}

func TestTheCommandComparesTwoRevisionsInstalls(t *testing.T) {
	repo, environ := fakeRepository(t)
	run := func(extra ...string) (int, string) {
		var stdout, stderr bytes.Buffer
		code := Main(append([]string{"--base", "HEAD~1", "--head", "HEAD"}, extra...),
			Deps{Root: repo, Environ: environ, Run: Run, Stdout: &stdout, Stderr: &stderr})
		return code, stdout.String() + stderr.String()
	}
	git(t, repo, environ, "commit", "-q", "--allow-empty", "-m", "nothing installed changes")
	if code, output := run(); code != 0 || !strings.Contains(output, "[compare_staged_homes] EQUAL: the installed homes match (7 base entries, 7 head entries; HEAD~1 -> HEAD)") {
		t.Fatalf("equal revisions: exit %d\n%s", code, output)
	}
	write(t, filepath.Join(repo, "payload"), "two\n", 0o644)
	git(t, repo, environ, "commit", "-q", "-am", "the payload changes")
	code, output := run()
	if code != 1 || !strings.Contains(output, "\ndiffers: .config/payload (file - ") ||
		!strings.Contains(output, "[compare_staged_homes] DIFFERENT: 1 path(s) differ") {
		t.Fatalf("different revisions: exit %d\n%s", code, output)
	}
	write(t, filepath.Join(repo, "installer/sync"), "#!/bin/sh\necho broken install\nexit 5\n", 0o755)
	git(t, repo, environ, "commit", "-q", "-am", "the installer breaks")
	if code, output := run(); code != 2 || !strings.Contains(output, "broken install\n") ||
		!strings.Contains(output, "FAILED: the head install (HEAD) exited 5") {
		t.Fatalf("a failed install: exit %d\n%s", code, output)
	}
	if code, output := run("--nope"); code != 2 || !strings.Contains(output, "unrecognized arguments: --nope") {
		t.Fatalf("a usage error: exit %d\n%s", code, output)
	}
}

func TestTheCommandNeedsThePinnedGo(t *testing.T) {
	repo, environ := fakeRepository(t)
	// The first go on PATH is another version, so the real go command (whose telemetry writes into the home, even
	// after it exits, racing the test's cleanup) never runs and the outcome never depends on the machine's Go.
	other := filepath.Join(gokit.Home(t), "bin")
	write(t, filepath.Join(other, "go"), "#!/bin/sh\nprintf '/goroot\\ngo1.0\\n/mod\\n/build\\n'\n", 0o755)
	var stdout bytes.Buffer
	code := Main(nil, Deps{Root: repo, Environ: gokit.With(environ, "PATH="+gokit.SystemPath(other)), Run: Run,
		Stdout: &stdout, Stderr: &stdout})
	if code != 2 || !strings.Contains(stdout.String(), "no Go 9.9.9 (installer/mise.toml) on PATH or in the user's mise installs") {
		t.Fatalf("exit %d\n%s", code, stdout.String())
	}
}
