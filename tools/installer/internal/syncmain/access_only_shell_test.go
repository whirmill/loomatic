package syncmain

// installer/bootstrap's pure-shell path for the access-only profile (#311, owner: no mise, no Go, no download): the
// same home and the same lines as the Go installer's install of that profile, on the same fixture repository; its
// file list and manual prerequisites are the manifest's and the profile's; it fails closed where the Go installer
// reconciles (a symlink on a target's way) and on a flag it does not take.

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/app"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

var (
	runDir     = regexp.MustCompile(`backups/[0-9]{8}-[0-9]{6}(-[0-9]+)?`)
	recordTime = regexp.MustCompile(`"time": "[^"]*"`)
)

// shellInstall runs sh <repo>/installer/bootstrap args with env.
func shellInstall(t *testing.T, repo string, env []string, args ...string) syncResult {
	t.Helper()
	command := exec.Command("/bin/sh", append([]string{filepath.Join(repo, "installer/bootstrap")}, args...)...)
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

// homeTree is every path under home: its kind, permissions and content digest (a link: its target), backup run names
// and the record's time masked.
func homeTree(t *testing.T, home string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(home, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, _ := filepath.Rel(home, path)
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		line := fmt.Sprintf("%s %v", runDir.ReplaceAllString(relative, "backups/RUN"), info.Mode())
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			target, _ := os.Readlink(path)
			line += " -> " + target
		case info.Mode().IsRegular():
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			data = recordTime.ReplaceAll(data, []byte(`"time": "TIME"`))
			line += fmt.Sprintf(" %x", sha256.Sum256(data))
		}
		out = append(out, line)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(out)
	return out
}

// normalized is a run's output with the home and the backup run names masked.
func normalized(result syncResult, home string) string {
	return runDir.ReplaceAllString(strings.ReplaceAll(result.stdout+"\n--\n"+result.stderr, home, "HOME"), "backups/RUN")
}

// accessOnlyHomes is a home for each path, with the same environment but HOME (a system PATH: no zsh or rex in it
// unless the system has them, the same for both).
func accessOnlyHomes(t *testing.T) (string, string, func(home string) []string) {
	t.Helper()
	base := t.TempDir()
	goHome, shellHome := filepath.Join(base, "go"), filepath.Join(base, "shell")
	for _, home := range []string{goHome, shellHome} {
		if err := os.Mkdir(home, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return goHome, shellHome, func(home string) []string {
		return gokit.Env(t, "HOME="+home, "PATH="+gokit.SystemPath(), "TZ=UTC")
	}
}

// prepareRerun gives a home what the second run handles: a conflicting file, a changed plugin list with antidote's
// static bundle, a completion dump and a group-writable directory under ~/.antidote.
func prepareRerun(t *testing.T, home string) {
	t.Helper()
	for relative, text := range map[string]string{".zshrc": "# edited\n", ".zsh_plugins.txt": "old/plugin\n",
		".zsh_plugins.zsh": "bundle\n", ".zcompdump": "dump\n", ".zshrc.zwc": "compiled\n"} {
		if err := os.WriteFile(filepath.Join(home, relative), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	directory := filepath.Join(home, ".antidote/plugins")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(directory, 0o777); err != nil {
		t.Fatal(err)
	}
}

func TestTheAccessOnlyShellPathInstallsWhatTheGoInstallerDoes(t *testing.T) {
	repo := fixtureRepo(t)
	goHome, shellHome, env := accessOnlyHomes(t)
	goRun := runSync(t, repo, env(goHome), "install", "--yes", "--profile", "access-only")
	shellRun := shellInstall(t, repo, env(shellHome), "install", "--yes", "--profile", "access-only")
	if goRun.code != 0 || shellRun.code != 0 {
		t.Fatalf("fresh: go %d, shell %d\n%s\n%s", goRun.code, shellRun.code, goRun.stderr, shellRun.stderr)
	}
	if got, want := normalized(shellRun, shellHome), normalized(goRun, goHome); got != want {
		t.Fatalf("fresh output differs:\nshell:\n%s\ngo:\n%s", got, want)
	}
	if got, want := homeTree(t, shellHome), homeTree(t, goHome); !slices.Equal(got, want) {
		t.Fatalf("fresh home differs:\nshell %q\ngo    %q", got, want)
	}

	// A rerun (the record names the profile: no --profile) with conflicts, a changed plugin list and stale caches;
	// then a repeat that changes nothing; then the post-merge's configuration-only sync (a no-op flag there).
	for _, round := range []string{"rerun", "repeat", "post-merge"} {
		if round == "rerun" {
			prepareRerun(t, goHome)
			prepareRerun(t, shellHome)
		}
		args := []string{"install", "--yes"}
		if round == "post-merge" {
			args = append(args, "--skip-dependency-install")
		}
		goRun = runSync(t, repo, env(goHome), args...)
		shellRun = shellInstall(t, repo, env(shellHome), args...)
		if goRun.code != 0 || shellRun.code != 0 {
			t.Fatalf("%s: go %d, shell %d\n%s\n%s", round, goRun.code, shellRun.code, goRun.stderr, shellRun.stderr)
		}
		if got, want := normalized(shellRun, shellHome), normalized(goRun, goHome); got != want {
			t.Fatalf("%s output differs:\nshell:\n%s\ngo:\n%s", round, got, want)
		}
		if got, want := homeTree(t, shellHome), homeTree(t, goHome); !slices.Equal(got, want) {
			t.Fatalf("%s home differs:\nshell %q\ngo    %q", round, got, want)
		}
	}
	if !strings.Contains(shellRun.stdout, "Profile: access-only (the install record names it") {
		t.Fatalf("the repeat did not take the recorded profile:\n%s", shellRun.stdout)
	}
}

func TestInstallerSyncTakesTheShellPathForAccessOnlyWithoutTheGo(t *testing.T) {
	repo := fixtureRepo(t)
	_, home, env := accessOnlyHomes(t)
	command := exec.Command("/bin/sh", filepath.Join(repo, "installer/sync"), "install", "--yes", "--profile",
		"access-only")
	command.Env = gokit.With(env(home), "MISE_DATA_DIR="+filepath.Join(home, "no-mise"))
	output, err := command.CombinedOutput()
	if err != nil || !strings.Contains(string(output), "[bootstrap] Install record: ") {
		t.Fatalf("%v\n%s", err, output)
	}
	if _, err := os.Stat(filepath.Join(home, ".cache/loomatic")); err == nil {
		t.Fatal("a Go build was attempted")
	}
	// Another profile without the Go: nothing runs.
	other := exec.Command("/bin/sh", filepath.Join(repo, "installer/sync"), "install", "--yes", "--profile", "full")
	other.Env = command.Env
	output, err = other.CombinedOutput()
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 69 {
		t.Fatalf("full without Go: %v\n%s", err, output)
	}
}

func TestTheAccessOnlyShellPathFailsClosed(t *testing.T) {
	repo := fixtureRepo(t)
	_, home, env := accessOnlyHomes(t)
	// A flag it does not take: exit 2, nothing written.
	if result := shellInstall(t, repo, env(home), "install", "--yes", "--profile", "access-only", "--dry-run"); result.code != 2 ||
		!strings.Contains(result.stderr, "not --dry-run") {
		t.Fatalf("--dry-run: %d %s", result.code, result.stderr)
	}
	if entries, _ := os.ReadDir(home); len(entries) != 0 {
		t.Fatalf("written: %v", entries)
	}
	// A symlink on a target's way: refused, the link and what it points to untouched.
	elsewhere := filepath.Join(t.TempDir(), "zsh")
	if err := os.MkdirAll(elsewhere, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".config"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(home, ".config/zsh")); err != nil {
		t.Fatal(err)
	}
	result := shellInstall(t, repo, env(home), "install", "--yes", "--profile", "access-only")
	if result.code != 1 || !strings.Contains(result.stderr, "bootstrap error: "+filepath.Join(home, ".config/zsh")+
		" is a symbolic link") {
		t.Fatalf("symlinked ~/.config/zsh: %d %s", result.code, result.stderr)
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Fatalf("written through the link: %v", entries)
	}
	if _, err := os.Stat(filepath.Join(home, ".local/state/loomatic/installed.json")); err == nil {
		t.Fatal("recorded")
	}
}

// The shell path's lists are the manifest's file sync roots of zsh and bash-login (in order, .hushlogin on macOS
// only) and the profile's manual prerequisites.
func TestTheAccessOnlyShellPathFollowsTheManifestAndTheProfile(t *testing.T) {
	checkout := gokit.RepoPath(t, ".")
	script, err := os.ReadFile(filepath.Join(checkout, "installer/bootstrap"))
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`(?s)\nzsh_files='([^']*)'`).FindSubmatch(script)
	if match == nil {
		t.Fatal("no zsh_files in installer/bootstrap")
	}
	var listed []string
	for _, file := range strings.Fields(string(match[1])) {
		listed = append(listed, "dotfiles/zsh/"+file+" -> ~/"+file)
	}
	listed = append(listed, "dotfiles/zsh/.hushlogin -> ~/.hushlogin [darwin]",
		"dotfiles/bash/.bash_profile -> ~/.bash_profile")
	data, err := app.LoadManifest(filepath.Join(checkout, "installer/manifest.toml"))
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, name := range []string{"zsh", "bash-login"} {
		component := py.Dict(py.Dict(data.Value("components")).Value(name))
		if kind := py.Str(component.Value("kind")); kind != "sync" {
			t.Fatalf("%s is %s", name, kind)
		}
		for _, item := range py.Iter(component.Value("sync_roots")) {
			root := py.Dict(item)
			if py.Str(py.GetOr(root, "type", "file")) != "file" || !py.Truthy(root.Value("backup")) {
				t.Fatalf("%s: a sync root the shell path does not take: %s", name, py.Repr(root))
			}
			line := py.Str(root.Value("source")) + " -> " + py.Str(root.Value("target"))
			if platform := py.Str(py.GetOr(root, "platform", "")); platform != "" {
				line += " [" + platform + "]"
			}
			want = append(want, line)
		}
	}
	if !slices.Equal(listed, want) {
		t.Fatalf("installer/bootstrap's files %q, the manifest's %q", listed, want)
	}
	profile, err := os.ReadFile(filepath.Join(checkout, "installer/profiles/access-only.toml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range regexp.MustCompile(`(?m)^step = "((?:[^"\\]|\\.)*)"$`).FindAllSubmatch(profile, -1) {
		text := strings.ReplaceAll(string(step[1]), `\"`, `"`)
		if !bytes.Contains(script, []byte(text)) {
			t.Errorf("installer/bootstrap does not name the manual step %q", text)
		}
	}
	if runtime.GOOS == "" {
		t.Skip()
	}
}
