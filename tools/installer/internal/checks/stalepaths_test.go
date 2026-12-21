package checks

// check_stale_paths: a configuration file naming a missing manager path (the Homebrew gh a credential helper kept
// after gh moved to mise, an SDKMAN JDK) and a dangling ~/.local/bin link are reported by file and line, never by the
// line's text; an existing path, one the file tests itself (another platform's: `[[ -d PATH ]]`) and a file outside
// the list are not.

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
	write(".gitconfig.local", "[user]\n  signingkey = SECRET-VALUE\n[credential \"https://github.com\"]\n"+
		"\thelper =\n\thelper = !/opt/homebrew/bin/gh-loomatic-test-missing auth git-credential\n")
	write("Library/Application Support/Code/User/settings.json",
		`{"java.home": "`+home+`/.sdkman/candidates/java/11/Contents/Home"}`+"\n")
	write(".zprofile", "if [[ -x $HOME/.nvm/present ]]; then :; fi\n")
	write(".nvm/present", "")
	write(".config/zsh/env.zsh", "if [[ -d /home/linuxbrew/.linuxbrew/opt/libpq-loomatic-test/bin ]]; then\n"+
		"  prepend_path /home/linuxbrew/.linuxbrew/opt/libpq-loomatic-test/bin\nfi\n")
	write(".config/unlisted/settings.json", "/opt/homebrew/bin/gh-loomatic-test-missing\n")
	if err := os.MkdirAll(filepath.Join(home, ".local/bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/Applications/Missing-loomatic-test.app/bin/orb", filepath.Join(home, ".local/bin/orb")); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := StalePaths(nil, Deps{Stdout: &stdout, Stderr: &stderr, Environ: []string{"HOME=" + home}})
	want := []string{
		"[check_stale_paths] " + home + "/.gitconfig.local:5: /opt/homebrew/bin/gh-loomatic-test-missing (missing)",
		"[check_stale_paths] " + home + "/.local/bin/orb -> /Applications/Missing-loomatic-test.app/bin/orb (dangling link)",
		"[check_stale_paths] " + home + "/Library/Application Support/Code/User/settings.json:1: " + home +
			"/.sdkman/candidates/java/11/Contents/Home (missing)",
	}
	if got := strings.Split(strings.TrimRight(stdout.String(), "\n"), "\n"); code != 1 || strings.Join(got, "\n") !=
		strings.Join(want, "\n") {
		t.Fatalf("exit %d:\n%s\nwant:\n%s", code, stdout.String(), strings.Join(want, "\n"))
	}
	if strings.Contains(stdout.String()+stderr.String(), "SECRET-VALUE") || !strings.Contains(stderr.String(), "3 stale") {
		t.Fatalf("stderr: %s", stderr.String())
	}

	clean := t.TempDir()
	stdout.Reset()
	if code := StalePaths(nil, Deps{Stdout: &stdout, Stderr: &stderr, Environ: []string{"HOME=" + clean}}); code != 0 ||
		stdout.String() != "[check_stale_paths] no stale absolute paths\n" {
		t.Fatalf("clean home: exit %d: %s", code, stdout.String())
	}
}
