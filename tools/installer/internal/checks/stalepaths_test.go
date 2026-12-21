package checks

// check_stale_paths: a configuration file naming a missing manager path (the Homebrew gh a credential helper kept
// after gh moved to mise, an SDKMAN JDK, a hook run with `sh -e`, a runtime manager spelled ~, $HOME or ${HOME}) and a
// dangling ~/.local/bin link are reported by file, line and path, never the line's text. Not reported: an existing
// path, one the file tests itself or below a missing directory it tests (another platform's; below an existing one it
// is reported), a comment, a sibling or a longer path or URL that only contains a manager path, a path with a variable
// or substitution, a valid link and a file outside the list.

import (
	"bytes"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
)

// withStaleLinkDirs sets the shared bin directories the probe reads (never the real ones in a test).
func withStaleLinkDirs(t *testing.T, directories ...string) {
	t.Helper()
	saved := staleLinkDirs
	staleLinkDirs = directories
	t.Cleanup(func() { staleLinkDirs = saved })
}

func TestCheckStalePathsReportsMissingManagerPaths(t *testing.T) {
	withStaleLinkDirs(t)
	home := t.TempDir()
	write := func(path, text string) {
		t.Helper()
		full := filepath.Join(home, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(".gitconfig.local", "[credential \"https://github.com\"]\n\thelper =\n"+
		"\thelper = !/opt/homebrew/bin/gh-loomatic-test-missing auth SECRET-VALUE\n"+
		"# helper = !/opt/homebrew/bin/gh-loomatic-test-commented\n")
	write("Library/Application Support/Code/User/settings.json",
		`{"java.home": "`+home+`/.sdkman/candidates/java/11/Contents/Home"}`+"\n")
	write(".claude/settings.json", `{"command": "sh -e /opt/homebrew/bin/hook-loomatic-test-missing"}`+"\n")
	write(".zshrc", "source ~/.pyenv/init-loomatic-test-missing\n"+
		"export PATH=\"${HOME}/.rbenv/bin-loomatic-test-missing:$HOME/.asdf/present:$PATH\"\n"+
		"[[ -r ~/.jenv/init-loomatic-test ]] && source \"$HOME/.jenv/init-loomatic-test\"\n"+
		"if [ -d /usr/local/opt/openjdk-loomatic-test ]; then\n"+
		"  export PATH=/usr/local/opt/openjdk-loomatic-test/bin:$PATH\nfi\n"+
		"ls ~/.sdkman.bak/candidates ~/.nvmrc /Volumes/Backup/opt/homebrew/bin/gh-loomatic-test-missing\n"+
		"curl https://example.com/usr/local/bin/tool-loomatic-test-missing\n"+
		"for pkg in libpq; do prepend_path /opt/homebrew/opt/$pkg/bin; done\n"+
		"export PATH=\"$HOME/.asdf/installs/$(cat .tool-versions)/bin:/opt/homebrew/opt/python@${v}/bin\"\n"+
		"[[ -d $HOME/.asdf ]] && export PATH=\"$HOME/.asdf/shims-loomatic-test-missing:$PATH\"\n")
	write(".asdf/present", "")
	write(".config/zsh/env.zsh", "if [[ -d /home/linuxbrew/.linuxbrew/opt/libpq-loomatic-test/bin ]]; then\n"+
		"  prepend_path /home/linuxbrew/.linuxbrew/opt/libpq-loomatic-test/bin\nfi\n")
	write(".config/unlisted/settings.json", "/opt/homebrew/bin/gh-loomatic-test-missing\n")
	if err := os.MkdirAll(filepath.Join(home, ".local/bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{"orb": "/Applications/Missing-loomatic-test.app/bin/orb",
		"present": filepath.Join(home, ".asdf/present")} {
		if err := os.Symlink(target, filepath.Join(home, ".local/bin", link)); err != nil {
			t.Fatal(err)
		}
	}
	var stdout, stderr bytes.Buffer
	code := StalePaths(nil, Deps{Stdout: &stdout, Stderr: &stderr, Environ: []string{"HOME=" + home}})
	want := []string{
		home + "/.claude/settings.json:1: /opt/homebrew/bin/hook-loomatic-test-missing (missing)",
		home + "/.gitconfig.local:3: /opt/homebrew/bin/gh-loomatic-test-missing (missing)",
		home + "/.local/bin/orb -> /Applications/Missing-loomatic-test.app/bin/orb (dangling link)",
		home + "/.zshrc:1: ~/.pyenv/init-loomatic-test-missing (missing)",
		home + "/.zshrc:2: ${HOME}/.rbenv/bin-loomatic-test-missing (missing)",
		home + "/.zshrc:11: $HOME/.asdf/shims-loomatic-test-missing (missing)",
		home + "/Library/Application Support/Code/User/settings.json:1: " + home +
			"/.sdkman/candidates/java/11/Contents/Home (missing)",
	}
	for index := range want {
		want[index] = "[check_stale_paths] " + want[index]
	}
	if got := strings.TrimRight(stdout.String(), "\n"); code != 1 || got != strings.Join(want, "\n") {
		t.Fatalf("exit %d:\n%s\nwant:\n%s", code, got, strings.Join(want, "\n"))
	}
	if strings.Contains(stdout.String()+stderr.String(), "SECRET-VALUE") || !strings.Contains(stderr.String(), "7 stale") {
		t.Fatalf("stderr: %s", stderr.String())
	}

	clean := t.TempDir()
	stdout.Reset()
	stderr.Reset()
	if code := StalePaths(nil, Deps{Stdout: &stdout, Stderr: &stderr, Environ: []string{"HOME=" + clean}}); code != 0 ||
		stdout.String() != "[check_stale_paths] no stale absolute paths\n" || stderr.Len() != 0 {
		t.Fatalf("clean home: exit %d: %s%s", code, stdout.String(), stderr.String())
	}
	if Probes["check_stale_paths"] == nil {
		t.Fatal("check_stale_paths is not a probe")
	}
}

// #386: the dangling links of the shared bin directories (an app's CLI link left when the app was removed) are
// reported beside ~/.local/bin's, naming the account their removal needs when the user's rights are not enough; a
// valid link, a
// regular file and a missing directory are not.
func TestCheckStalePathsReportsDanglingLinksInSharedBinDirectories(t *testing.T) {
	root := t.TempDir()
	usrLocal, homebrew := filepath.Join(root, "usr-local-bin"), filepath.Join(root, "homebrew-bin")
	withStaleLinkDirs(t, usrLocal, homebrew, filepath.Join(root, "missing-bin"))
	saved := staleLinkRemover
	staleLinkRemover = func(_, path string) string {
		if filepath.Base(path) == "code" {
			return "root"
		}
		return ""
	}
	t.Cleanup(func() { staleLinkRemover = saved })
	for _, directory := range []string{usrLocal, homebrew} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(homebrew, "tool"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{
		filepath.Join(usrLocal, "code"):   "/Applications/Missing-loomatic-test.app/bin/code",
		filepath.Join(usrLocal, "valid"):  filepath.Join(homebrew, "tool"),
		filepath.Join(homebrew, "cursor"): "/Applications/Cursor-loomatic-test.app/bin/code",
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	var stdout, stderr bytes.Buffer
	code := StalePaths(nil, Deps{Stdout: &stdout, Stderr: &stderr, Environ: []string{"HOME=" + t.TempDir()}})
	want := "[check_stale_paths] " + homebrew + "/cursor -> /Applications/Cursor-loomatic-test.app/bin/code " +
		"(dangling link)\n[check_stale_paths] " + usrLocal + "/code -> /Applications/Missing-loomatic-test.app/bin/code " +
		"(dangling link; removing it needs root: sudo rm)\n"
	if code != 1 || stdout.String() != want || !strings.Contains(stderr.String(), "2 stale") {
		t.Fatalf("exit %d:\n%s%s\nwant:\n%s", code, stdout.String(), stderr.String(), want)
	}
	if _, err := os.Lstat(filepath.Join(usrLocal, "code")); err != nil {
		t.Fatalf("the probe removed a link: %v", err)
	}
}

// #386 review: removing a link needs write and search permission on its directory, whoever owns the link (a root link
// in a directory the user can write is theirs to remove; their own link in root's 0755 directory is not), and in a
// sticky directory owning the link or the directory; root needs nothing.
func TestStaleRemoverFollowsTheDirectoryPermission(t *testing.T) {
	const self, other = 501, 0
	for _, test := range []struct {
		name             string
		self             int
		writable, sticky bool
		directory, link  int
		want             int
	}{
		{"root link in a writable directory", self, true, false, other, other, -1},
		{"own link in root's read-only directory", self, false, false, other, self, other},
		{"own read-only directory", self, false, false, self, other, -1},
		{"another's link in a sticky directory", self, true, true, other, 777, 777},
		{"own link in a sticky directory", self, true, true, other, self, -1},
		{"own sticky directory", self, true, true, self, other, -1},
		{"run as root", 0, false, true, 777, 777, -1},
	} {
		if got := staleRemover(test.self, test.writable, test.sticky, test.directory, test.link); got != test.want {
			t.Errorf("%s: %d, want %d", test.name, got, test.want)
		}
	}
}

// The real lookups the probe runs: the user's own account by name, an unknown uid as "uid N", a link in a directory the
// user can write needing nobody, and the shared directories the probe reads by default.
func TestStaleLinkRemoverAndAccountLookups(t *testing.T) {
	if current, err := user.Current(); err == nil {
		if got := staleAccount(os.Getuid()); got != current.Username {
			t.Errorf("staleAccount(self) = %q, want %q", got, current.Username)
		}
	}
	if got := staleAccount(2147480001); got != "uid 2147480001" {
		t.Errorf("unknown uid: %q", got)
	}
	directory := t.TempDir()
	link := filepath.Join(directory, "dangling")
	if err := os.Symlink(filepath.Join(directory, "missing"), link); err != nil {
		t.Fatal(err)
	}
	if got := staleLinkRemover(directory, link); got != "" {
		t.Errorf("a link in the user's own directory needs %q", got)
	}
	if want := []string{"/usr/local/bin", "/opt/homebrew/bin", "/home/linuxbrew/.linuxbrew/bin"}; strings.Join(staleLinkDirs,
		" ") != strings.Join(want, " ") {
		t.Errorf("staleLinkDirs = %v, want %v", staleLinkDirs, want)
	}
}

// #387 review: the removal hint is a command that runs: sudo rm for root or an account with no name ("uid N", which
// has no sudo -u form), sudo -u NAME rm for a named one.
func TestStalePathRemovalHints(t *testing.T) {
	for remover, want := range map[string]string{
		"":          "/b/x -> /gone (dangling link)",
		"root":      "/b/x -> /gone (dangling link; removing it needs root: sudo rm)",
		"uid 9999":  "/b/x -> /gone (dangling link; removing it needs uid 9999: sudo rm)",
		"linuxbrew": "/b/x -> /gone (dangling link; removing it needs the account linuxbrew: sudo -u linuxbrew rm)",
	} {
		if got := (StalePath{File: "/b/x", Path: "/gone", Remover: remover}).String(); got != want {
			t.Errorf("%q: %s, want %s", remover, got, want)
		}
	}
}
