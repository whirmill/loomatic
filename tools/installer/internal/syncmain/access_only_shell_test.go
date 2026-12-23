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
	"time"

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
	gokit.NoGoTelemetry(t, home) // installer/sync asked a go on the system PATH its version (#340)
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

// writeRecordText writes text as home's install record.
func writeRecordText(t *testing.T, home, text string) string {
	t.Helper()
	record := filepath.Join(home, ".local/state/loomatic/installed.json")
	if err := os.MkdirAll(filepath.Dir(record), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(record, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return record
}

// A record that still holds a former full install's pinned selection (#454) does not stop the shell path: it keeps
// the pin, as the Go installer does under access-only (a later full install reapplies it), and writes the same record
// and home as the Go installer, then changes nothing on a repeat.
func TestTheAccessOnlyShellPathKeepsAFormerFullInstallsPin(t *testing.T) {
	repo := fixtureRepo(t)
	pin := "  \"pinned_components\": [\n    \"zsh\",\n    \"git\",\n    \"mux\",\n    \"nvim\"\n  ],\n"
	onePin := "  \"pinned_components\": [\n    \"zsh\"\n  ],\n"
	repoLine := "  \"repo\": " + py.MustDumps(repo, py.DumpOptions{}) + ",\n"
	accessOnly := func(pin string) string {
		return "{\n  \"components\": [\n    \"bash-login\",\n    \"zsh\"\n  ],\n  \"format\": 1,\n" + pin +
			"  \"profile\": \"access-only\",\n" + repoLine + "  \"time\": \"2026-12-12T10:00:00+00:00\"\n}\n"
	}
	for name, test := range map[string]struct{ text, pin string }{
		// The record of #454: an access-only install's, the pin a former full install left.
		"access-only": {accessOnly(pin), pin},
		// A pin of one name (no line ends with a comma).
		"a one-name pin": {accessOnly(onePin), onePin},
		// A full install's own record (with a release binary source, which access-only drops).
		"full": {"{\n  \"binary_source\": \"release\",\n  \"components\": [\n    \"git\",\n    \"zsh\"\n  ],\n" +
			"  \"format\": 1,\n" + pin + "  \"profile\": \"full\",\n" + repoLine +
			"  \"time\": \"2026-12-12T10:00:00+00:00\"\n}\n", pin},
	} {
		t.Run(name, func(t *testing.T) {
			goHome, shellHome, env := accessOnlyHomes(t)
			text, pin := test.text, test.pin
			records := map[string]string{"go": writeRecordText(t, goHome, text), "shell": writeRecordText(t, shellHome, text)}
			for _, args := range [][]string{{"install", "--yes", "--profile", "access-only"}, {"install", "--yes"}} {
				goRun := runSync(t, repo, env(goHome), args...)
				shellRun := shellInstall(t, repo, env(shellHome), args...)
				if goRun.code != 0 || shellRun.code != 0 {
					t.Fatalf("%v: go %d, shell %d\n%s\n%s", args, goRun.code, shellRun.code, goRun.stderr,
						shellRun.stderr)
				}
				if got, want := normalized(shellRun, shellHome), normalized(goRun, goHome); got != want {
					t.Fatalf("%v output differs:\nshell:\n%s\ngo:\n%s", args, got, want)
				}
				if got, want := homeTree(t, shellHome), homeTree(t, goHome); !slices.Equal(got, want) {
					t.Fatalf("%v home differs:\nshell %q\ngo    %q", args, got, want)
				}
				for which, record := range records {
					data, err := os.ReadFile(record)
					if err != nil {
						t.Fatal(err)
					}
					if !strings.Contains(string(data), "  \"format\": 1,\n"+pin+"  \"profile\": \"access-only\",\n") {
						t.Fatalf("%v: the %s record lost the pin:\n%s", args, which, data)
					}
				}
			}
		})
	}
}

// What the shell path still refuses in a record, before it writes anything (#454): an overlay (the Go installer
// refuses it too, until --overlay none forgets it), skipped Go commands (which entries stay needs the Go installer's
// marker rules; dropping one would enable a skill whose command was never built) and a pin it cannot carry as the Go
// installer writes it. Each key is looked for in any layout (#454 review: a newline between the key and its colon).
func TestTheAccessOnlyShellPathRefusesARecordItCannotCarry(t *testing.T) {
	repo := fixtureRepo(t)
	head := "{\n  \"components\": [\n    \"bash-login\",\n    \"zsh\"\n  ],\n  \"format\": 1,\n"
	tail := "  \"profile\": \"access-only\",\n  \"repo\": \"/repo\",\n  \"time\": \"2026-12-12T10:00:00+00:00\"\n}\n"
	for name, test := range map[string]struct{ record, message string }{
		"overlay": {head + "  \"overlay\": {\n    \"path\": \"/overlay\"\n  },\n" + tail,
			"remembers an overlay"},
		"go_skipped": {head + "  \"go_skipped\": [\n    \"engram-memory\"\n  ],\n" + tail,
			"lists components recorded without their Go commands"},
		"a compact record": {`{"components": ["bash-login", "zsh"], "format": 1, "pinned_components": ["zsh"], ` +
			`"profile": "access-only", "repo": "/repo", "time": "2026-12-12T10:00:00+00:00"}` + "\n",
			"holds a pinned selection the access-only shell path cannot carry"},
		"a pin that is no list of names": {head + "  \"pinned_components\": \"zsh\",\n" + tail,
			"holds a pinned selection the access-only shell path cannot carry"},
		"an empty pin": {head + "  \"pinned_components\": [],\n" + tail,
			"holds a pinned selection the access-only shell path cannot carry"},
		"an empty pin on two lines": {head + "  \"pinned_components\": [\n  ],\n" + tail,
			"holds a pinned selection the access-only shell path cannot carry"},
		"a pin as the last key": {head + strings.TrimSuffix(tail, "\n}\n") + ",\n  \"pinned_components\": [\n" +
			"    \"zsh\"\n  ]\n}\n", "holds a pinned selection the access-only shell path cannot carry"},
		"two pins": {head + "  \"pinned_components\": [\n    \"zsh\"\n  ],\n  \"pinned_components\": [\n" +
			"    \"git\"\n  ],\n" + tail, "holds a pinned selection the access-only shell path cannot carry"},
		"a compact overlay": {`{"components": ["bash-login", "zsh"], "format": 1, "overlay": {"path": "/overlay"}, ` +
			`"profile": "access-only", "repo": "/repo", "time": "2026-12-12T10:00:00+00:00"}` + "\n",
			"remembers an overlay"},
		"an overlay whose colon is on the next line": {head + "  \"overlay\"\n  : {\n    \"path\": \"/overlay\"\n" +
			"  },\n" + tail, "remembers an overlay"},
		"go_skipped whose colon is on the next line": {head + "  \"go_skipped\"\n  : [\n    \"engram-memory\"\n" +
			"  ],\n" + tail, "lists components recorded without their Go commands"},
		"a pin whose colon is on the next line": {head + "  \"pinned_components\"\n  : [\n    \"zsh\"\n  ],\n" + tail,
			"holds a pinned selection the access-only shell path cannot carry"},
	} {
		t.Run(name, func(t *testing.T) {
			_, home, env := accessOnlyHomes(t)
			record := writeRecordText(t, home, test.record)
			before := homeTree(t, home)
			result := shellInstall(t, repo, env(home), "install", "--yes", "--profile", "access-only")
			if result.code != 1 || !strings.Contains(result.stderr, "bootstrap error: "+record+" "+test.message) ||
				!strings.Contains(result.stderr, "installer/sync install --yes") {
				t.Fatalf("%d\n%s", result.code, result.stderr)
			}
			if data, _ := os.ReadFile(record); string(data) != test.record {
				t.Fatalf("the record changed:\n%s", data)
			}
			if after := homeTree(t, home); !slices.Equal(after, before) {
				t.Fatalf("the home changed:\nbefore %q\nafter  %q", before, after)
			}
		})
	}
}

// A record it cannot read is refused, never treated as one without an overlay, a pin or skipped Go commands and
// rewritten (#454 review).
func TestTheAccessOnlyShellPathRefusesARecordItCannotRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads any file")
	}
	repo := fixtureRepo(t)
	_, home, env := accessOnlyHomes(t)
	text := "{\n  \"components\": [\n    \"bash-login\",\n    \"zsh\"\n  ],\n  \"format\": 1,\n" +
		"  \"overlay\": {\n    \"path\": \"/overlay\"\n  },\n  \"profile\": \"access-only\",\n  \"repo\": \"/repo\",\n" +
		"  \"time\": \"2026-12-12T10:00:00+00:00\"\n}\n"
	record := writeRecordText(t, home, text)
	before := homeTree(t, home)
	if err := os.Chmod(record, 0); err != nil {
		t.Fatal(err)
	}
	result := shellInstall(t, repo, env(home), "install", "--yes", "--profile", "access-only")
	info, err := os.Lstat(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(record, 0o644); err != nil {
		t.Fatal(err)
	}
	if result.code != 1 || result.stderr != "bootstrap error: cannot read "+record+"\n" {
		t.Fatalf("%d\n%s\n%s", result.code, result.stdout, result.stderr)
	}
	if info.Mode().Perm() != 0 {
		t.Fatalf("the record was replaced: %v", info.Mode())
	}
	if after := homeTree(t, home); !slices.Equal(after, before) {
		t.Fatalf("the home changed:\nbefore %q\nafter  %q", before, after)
	}
}

// The record is read under the install lock, as the Go installer reads it: what a run holding the lock wrote while the
// shell path waited (a pin, an overlay) is what the shell path keeps or refuses, never a stale read (#454 review).
func TestTheAccessOnlyShellPathReadsTheRecordUnderTheLock(t *testing.T) {
	repo := fixtureRepo(t)
	head := "{\n  \"components\": [\n    \"bash-login\",\n    \"zsh\"\n  ],\n  \"format\": 1,\n"
	tail := "  \"profile\": \"access-only\",\n  \"repo\": " + py.MustDumps(repo, py.DumpOptions{}) + ",\n" +
		"  \"time\": \"2026-12-12T10:00:00+00:00\"\n}\n"
	pin := "  \"pinned_components\": [\n    \"zsh\",\n    \"git\"\n  ],\n"
	for name, test := range map[string]struct {
		written string
		code    int
	}{
		"a pin":      {head + pin + tail, 0},
		"an overlay": {head + "  \"overlay\": {\n    \"path\": \"/overlay\"\n  },\n" + tail, 1},
	} {
		t.Run(name, func(t *testing.T) {
			_, home, env := accessOnlyHomes(t)
			record := writeRecordText(t, home, head+tail)
			held, err := app.AcquireInstallLock(home, func(string) {}, 1)
			if err != nil {
				t.Fatal(err)
			}
			released := false
			defer func() {
				if !released {
					held.Release()
				}
			}()
			output := filepath.Join(t.TempDir(), "output")
			stdout, err := os.Create(output)
			if err != nil {
				t.Fatal(err)
			}
			defer stdout.Close()
			var stderr bytes.Buffer
			command := exec.Command("/bin/sh", filepath.Join(repo, "installer/bootstrap"), "install", "--yes",
				"--profile", "access-only")
			command.Env = gokit.With(env(home), "LOOMATIC_INSTALL_LOCK_TIMEOUT=60")
			command.Dir, command.Stdout, command.Stderr = t.TempDir(), stdout, &stderr
			if err := command.Start(); err != nil {
				t.Fatal(err)
			}
			for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
				if data, _ := os.ReadFile(output); bytes.Contains(data, []byte("waiting up to 60s for ")) {
					break
				}
				if time.Now().After(deadline) {
					_ = command.Process.Kill()
					_ = command.Wait()
					t.Fatalf("the shell path never waited on the lock:\n%s", stderr.String())
				}
			}
			// What the run holding the lock writes before it releases the lock.
			if err := os.WriteFile(record, []byte(test.written), 0o644); err != nil {
				t.Fatal(err)
			}
			held.Release()
			released = true
			err = command.Wait()
			code := 0
			if exit, ok := err.(*exec.ExitError); ok {
				code = exit.ExitCode()
			} else if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			if code != test.code {
				t.Fatalf("exit %d, want %d\n%s\nrecord:\n%s", code, test.code, stderr.String(), data)
			}
			if test.code == 0 && !strings.Contains(string(data), "  \"format\": 1,\n"+pin+"  \"profile\": \"access-only\",\n") {
				t.Fatalf("the record lost the pin written while the run waited:\n%s", data)
			}
			if test.code != 0 {
				if !strings.Contains(stderr.String(), "bootstrap error: "+record+" remembers an overlay") {
					t.Fatalf("%s", stderr.String())
				}
				if string(data) != test.written {
					t.Fatalf("the record changed:\n%s", data)
				}
				if _, err := os.Lstat(filepath.Join(home, ".zshrc")); !os.IsNotExist(err) {
					t.Fatalf("written on refusal: %v", err)
				}
			}
		})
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

// treeOf is homeTree of a path that may not exist (nil then).
func treeOf(t *testing.T, path string) []string {
	t.Helper()
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return nil
	}
	return homeTree(t, path)
}

// A symbolic link at any path the shell path writes, or on the way there from the home (a link to nothing too, in the
// state and backup directories, the lock's), is refused before anything is written: the home and what the link points
// to stay as they were (#331 review B1, B2).
func TestTheAccessOnlyShellPathRefusesEveryLinkBeforeWriting(t *testing.T) {
	repo := fixtureRepo(t)
	for _, test := range []struct {
		link      string
		directory bool // the link points to an existing directory, else to nothing
	}{
		{".config/zsh", true},
		{".config/zsh/secrets.zsh", false},
		{".local/state/loomatic/backups", true},
		{".bash_profile", false},
		{".zshrc.local.example", false},
		{".local/state/loomatic/installed.json", false},
		{".local/state/loomatic/bash-login.installed", false},
		{".local/state/loomatic/install.lock", false},
		{".local/state", true},
		{".zsh_plugins.zsh", false},
	} {
		t.Run(strings.ReplaceAll(test.link, "/", "_"), func(t *testing.T) {
			_, home, env := accessOnlyHomes(t)
			outside := filepath.Join(t.TempDir(), "outside")
			if test.directory {
				if err := os.MkdirAll(outside, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			// A file the run would back up and replace, and the link's directory.
			if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte("# mine\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(home, test.link)
			if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, link); err != nil {
				t.Fatal(err)
			}
			before, outsideBefore := homeTree(t, home), treeOf(t, outside)
			result := shellInstall(t, repo, env(home), "install", "--yes", "--profile", "access-only")
			if result.code != 1 || !strings.Contains(result.stderr, "bootstrap error: "+link+" is a symbolic link") {
				t.Fatalf("%s: %d\n%s\n%s", test.link, result.code, result.stdout, result.stderr)
			}
			if after := homeTree(t, home); !slices.Equal(after, before) {
				t.Fatalf("%s: the home changed:\nbefore %q\nafter  %q", test.link, before, after)
			}
			if after := treeOf(t, outside); !slices.Equal(after, outsideBefore) {
				t.Fatalf("%s: written through the link: %q", test.link, after)
			}
		})
	}
}

// A home given with a trailing slash, under a linked directory (macOS's /var): the same install.
func TestTheAccessOnlyShellPathTakesAHomeWithATrailingSlash(t *testing.T) {
	repo := fixtureRepo(t)
	base := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "real/home"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "real"), filepath.Join(base, "linked")); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "linked/home")
	env := gokit.Env(t, "HOME="+home+"/", "PATH="+gokit.SystemPath(), "TZ=UTC")
	result := shellInstall(t, repo, env, "install", "--yes", "--profile", "access-only")
	if result.code != 0 || strings.Contains(result.stdout, home+"//") {
		t.Fatalf("%d\n%s\n%s", result.code, result.stdout, result.stderr)
	}
	if _, err := os.Stat(filepath.Join(home, ".local/state/loomatic/installed.json")); err != nil {
		t.Fatal(err)
	}
}

// The shell path holds the home's install lock, the Go installer's: while that is held it waits, then gives up
// without writing; once released it installs and releases the lock in turn (#331 review M3).
func TestTheAccessOnlyShellPathHoldsTheGoInstallersLock(t *testing.T) {
	repo := fixtureRepo(t)
	_, home, env := accessOnlyHomes(t)
	held, err := app.AcquireInstallLock(home, func(string) {}, 1)
	if err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(home, ".local/state/loomatic/install.lock")
	result := shellInstall(t, repo, gokit.With(env(home), "LOOMATIC_INSTALL_LOCK_TIMEOUT=0.5"), "install", "--yes",
		"--profile", "access-only")
	held.Release()
	if result.code != 1 || !strings.Contains(result.stdout, "waiting up to 0.5s for "+lock) ||
		!strings.Contains(result.stderr, "Another bootstrap install is running in "+home+" (lock "+lock+
			"); gave up after 0.5s") {
		t.Fatalf("while held: %d\n%s\n%s", result.code, result.stdout, result.stderr)
	}
	if _, err := os.Lstat(filepath.Join(home, ".zshrc")); !os.IsNotExist(err) {
		t.Fatalf("written while the lock was held: %v", err)
	}
	if result := shellInstall(t, repo, env(home), "install", "--yes", "--profile", "access-only"); result.code != 0 {
		t.Fatalf("released: %d\n%s", result.code, result.stderr)
	}
	if _, err := os.Lstat(lock); !os.IsNotExist(err) {
		t.Fatalf("the lock was not released: %v", err)
	}
	if result := shellInstall(t, repo, gokit.With(env(home), "LOOMATIC_INSTALL_LOCK_TIMEOUT=soon"), "install",
		"--yes"); result.code != 1 || !strings.Contains(result.stderr, "must be a number of seconds") {
		t.Fatalf("a bad timeout: %d\n%s", result.code, result.stderr)
	}
}

// The pruning line counts the backup runs it removed, as the Go installer's does: one it cannot remove is not counted.
func TestTheAccessOnlyShellPathCountsTheBackupRunsItRemoved(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes any file")
	}
	repo := fixtureRepo(t)
	_, home, env := accessOnlyHomes(t)
	backups := filepath.Join(home, ".local/state/loomatic/backups")
	for index := range 12 {
		if err := os.MkdirAll(filepath.Join(backups, fmt.Sprintf("20200101-0000%02d", index)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// The oldest run holds a file it cannot remove.
	stuck := filepath.Join(backups, "20200101-000000/stuck")
	if err := os.MkdirAll(stuck, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stuck, "file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(stuck, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(stuck, 0o755) })
	result := shellInstall(t, repo, env(home), "install", "--yes", "--profile", "access-only")
	want := "[bootstrap] Removed 1 old backup run(s) from " + backups + ", keeping the 10 most recent: 20200101-000001\n"
	if result.code != 0 || !strings.Contains(result.stdout, want) {
		t.Fatalf("%d\n%s\n%s", result.code, result.stdout, result.stderr)
	}
}

// systemCommand is name's path in the system directories, or "".
func systemCommand(name string) string {
	for _, directory := range gokit.SystemDirs {
		path := filepath.Join(directory, name)
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return path
		}
	}
	return ""
}

// lockPath is a PATH directory with the system directories' commands but perl, flock and stat; flock is flock(1) when
// withFlock (the system's, else a flock(2) by perl's path), and stat is: "gnu" GNU stat (the system's when it takes
// -c, else one by perl's path), "probe" that GNU stat for two calls (lock_tool's probe) then failing, "bsd" a stat
// without -c. So the shell path takes its flock(1) branch on macOS too.
func lockPath(t *testing.T, withFlock bool, stat string) string {
	t.Helper()
	directory, stubs := t.TempDir(), t.TempDir()
	perl := systemCommand("perl")
	for _, system := range gokit.SystemDirs {
		entries, err := os.ReadDir(system)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			name := entry.Name()
			if strings.HasPrefix(name, "perl") || name == "flock" || name == "stat" {
				continue
			}
			if _, err := os.Lstat(filepath.Join(directory, name)); err == nil {
				continue
			}
			if err := os.Symlink(filepath.Join(system, name), filepath.Join(directory, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	write := func(path, text string) {
		if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	needPerl := func(what string) {
		if perl == "" {
			t.Skipf("no %s and no perl to stand in for it", what)
		}
	}
	if withFlock {
		if system := systemCommand("flock"); system != "" {
			if err := os.Symlink(system, filepath.Join(directory, "flock")); err != nil {
				t.Fatal(err)
			}
		} else {
			needPerl("flock(1)")
			write(filepath.Join(directory, "flock"), "#!/bin/sh\n[ \"$1 $2\" = '-n -x' ] || exit 64\nexec "+perl+
				` -MFcntl=:flock -e 'open(my $f, "<&=", $ARGV[0]) or exit 2; flock($f, LOCK_EX | LOCK_NB) or exit 1' "$3"`+
				"\n")
		}
	}
	gnu := systemCommand("stat")
	if gnu == "" || exec.Command(gnu, "-L", "-c", "%d %i", "/").Run() != nil {
		needPerl("GNU stat")
		gnu = filepath.Join(stubs, "stat")
		write(gnu, "#!/bin/sh\nfollow=no\nwhile :; do\n\tcase $1 in -L) follow=yes; shift ;; -c) shift 2 ;; "+
			"--) shift; break ;; *) break ;; esac\ndone\nexec "+perl+` -e 'my ($follow, $path) = @ARGV; my @s;
if ($path =~ m{^/dev/fd/(\d+)$}) { open(my $f, "<&=", $1) or exit 1; @s = stat($f) }
else { @s = $follow eq "yes" ? stat($path) : lstat($path) }
@s or exit 1; print "$s[0] $s[1]\n"' "$follow" "$1"`+"\n")
	}
	switch stat {
	case "gnu":
		if err := os.Symlink(gnu, filepath.Join(directory, "stat")); err != nil {
			t.Fatal(err)
		}
	case "probe":
		count := filepath.Join(stubs, "count")
		write(filepath.Join(directory, "stat"), "#!/bin/sh\ncount=$(cat '"+count+"' 2>/dev/null || echo 0)\n"+
			"echo $((count + 1)) >'"+count+"'\n[ \"$count\" -lt 2 ] || exit 1\nexec '"+gnu+"' \"$@\"\n")
	case "bsd":
		write(filepath.Join(directory, "stat"), "#!/bin/sh\necho 'stat: illegal option -- c' >&2\nexit 1\n")
	}
	return directory
}

// Without perl the shell path holds the install lock with flock(1) and GNU stat: it waits on the Go installer's lock,
// then installs what the perl path installs and releases the lock (#331 re-review: the flock(1) path tested).
func TestTheAccessOnlyShellPathHoldsTheLockWithFlockAlone(t *testing.T) {
	repo := fixtureRepo(t)
	perlHome, home, env := accessOnlyHomes(t)
	path := lockPath(t, true, "gnu")
	held, err := app.AcquireInstallLock(home, func(string) {}, 1)
	if err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(home, ".local/state/loomatic/install.lock")
	result := shellInstall(t, repo, gokit.With(env(home), "PATH="+path, "LOOMATIC_INSTALL_LOCK_TIMEOUT=0.5"),
		"install", "--yes", "--profile", "access-only")
	held.Release()
	if result.code != 1 || !strings.Contains(result.stderr, "Another bootstrap install is running in "+home+
		" (lock "+lock+"); gave up after 0.5s") {
		t.Fatalf("while held: %d\n%s\n%s", result.code, result.stdout, result.stderr)
	}
	if _, err := os.Lstat(filepath.Join(home, ".zshrc")); !os.IsNotExist(err) {
		t.Fatalf("written while the lock was held: %v", err)
	}
	if result := shellInstall(t, repo, gokit.With(env(home), "PATH="+path), "install", "--yes", "--profile",
		"access-only"); result.code != 0 {
		t.Fatalf("flock: %d\n%s\n%s", result.code, result.stdout, result.stderr)
	}
	if result := shellInstall(t, repo, env(perlHome), "install", "--yes", "--profile", "access-only"); result.code != 0 {
		t.Fatalf("perl: %d\n%s", result.code, result.stderr)
	}
	if flock, perl := homeTree(t, home), homeTree(t, perlHome); !slices.Equal(flock, perl) {
		t.Fatalf("flock and perl install differently:\nflock %q\nperl  %q", flock, perl)
	}
	if _, err := os.Lstat(lock); !os.IsNotExist(err) {
		t.Fatalf("the lock was not released: %v", err)
	}
}

// With no way to take the lock and check it is the file at its path (neither flock(1) nor perl; flock(1) with a stat
// that has no -c, or that fails once the lock is taken), the shell path fails without installing; before it locks,
// it creates nothing (#331 re-review N3, N4).
func TestTheAccessOnlyShellPathNeverTakesTheLockUnchecked(t *testing.T) {
	repo := fixtureRepo(t)
	for _, test := range []struct {
		name, stat, want string
		flock, untouched bool
	}{
		{"neither", "gnu", "cannot take the install lock: neither flock nor perl is installed", false, true},
		{"bsd_stat", "bsd", "cannot take the install lock with flock: it needs GNU stat (stat -c) and /dev/fd", true,
			true},
		{"stat_fails_locked", "probe", "cannot take and check the install lock: it needs perl, or flock with GNU stat",
			true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, home, env := accessOnlyHomes(t)
			path := lockPath(t, test.flock, test.stat)
			result := shellInstall(t, repo, gokit.With(env(home), "PATH="+path, "LOOMATIC_INSTALL_LOCK_TIMEOUT=1"),
				"install", "--yes", "--profile", "access-only")
			if result.code != 1 || !strings.Contains(result.stderr, "bootstrap error: "+test.want) {
				t.Fatalf("%d\n%s\n%s", result.code, result.stdout, result.stderr)
			}
			if _, err := os.Lstat(filepath.Join(home, ".zshrc")); !os.IsNotExist(err) {
				t.Fatalf("installed: %v", err)
			}
			if entries, err := os.ReadDir(home); test.untouched && (err != nil || len(entries) != 0) {
				t.Fatalf("the home changed: %v %v", entries, err)
			}
		})
	}
}

// A directory at the lock's path, or a file there it cannot open, is no lock another run holds: the shell path fails
// at once, as the Go installer does, never waiting out the timeout (#331 re-review N4).
func TestTheAccessOnlyShellPathFailsAtOnceOnALockItCannotOpen(t *testing.T) {
	repo := fixtureRepo(t)
	for _, test := range []struct{ name, want string }{
		{"directory", " is not a regular file: remove it"},
		{"read_only", " (not readable and writable)"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.name == "read_only" && os.Geteuid() == 0 {
				t.Skip("root opens any file")
			}
			_, home, env := accessOnlyHomes(t)
			lock := filepath.Join(home, ".local/state/loomatic/install.lock")
			if test.name == "directory" {
				if err := os.MkdirAll(lock, 0o755); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.MkdirAll(filepath.Dir(lock), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(lock, nil, 0o400); err != nil {
					t.Fatal(err)
				}
			}
			result := shellInstall(t, repo, gokit.With(env(home), "LOOMATIC_INSTALL_LOCK_TIMEOUT=2"), "install",
				"--yes", "--profile", "access-only")
			if result.code != 1 || !strings.Contains(result.stderr, lock+test.want) ||
				strings.Contains(result.stdout+result.stderr, "Another bootstrap install is running") {
				t.Fatalf("%d\n%s\n%s", result.code, result.stdout, result.stderr)
			}
			if _, err := os.Lstat(filepath.Join(home, ".zshrc")); !os.IsNotExist(err) {
				t.Fatalf("installed: %v", err)
			}
		})
	}
}
