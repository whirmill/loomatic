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
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckStalePathsReportsMissingManagerPaths(t *testing.T) {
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
