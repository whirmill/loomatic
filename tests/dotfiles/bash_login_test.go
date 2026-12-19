package dotfiles

// The port of test_bash_login.py (#312): dotfiles/bash/.bash_profile (the bash-login component, the access-only
// profile's): a login bash reads ~/.profile, then an interactive one becomes zsh (~/.local/bin/zsh first, else zsh on
// PATH) when that zsh starts; non-interactive logins, a zsh that fails to start and a host without zsh stay bash.
// Hermetic: a temporary home with the managed file and fake zsh binaries that record how they were started.

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// fakeLoginZsh passes the start probe (-fc 'exit 0') with probe's status and otherwise records its arguments and SHELL.
func fakeLoginZsh(label string, probe int) string {
	return "#!/bin/sh\nif [ \"$1\" = -fc ]; then exit " + strconv.Itoa(probe) + "; fi\n" +
		"printf '%s %s SHELL=%s\\n' \"" + label + "\" \"$*\" \"$SHELL\" >> \"$HOME/zsh-started\"\n"
}

type bashLogin struct {
	t                   *testing.T
	bash, home, pathBin string
}

func newBashLogin(t *testing.T) *bashLogin {
	bash := need(t, "bash")[0]
	root := tempRoot(t)
	b := &bashLogin{t, bash, filepath.Join(root, "home"), filepath.Join(root, "path-bin")}
	profile := repoPath(t, "dotfiles/bash/.bash_profile")
	writeFile(t, filepath.Join(b.home, ".bash_profile"), readFile(t, profile), 0o644)
	writeFile(t, filepath.Join(b.home, ".profile"), "echo \"profile read\"\n", 0o644)
	if err := os.MkdirAll(b.pathBin, 0o755); err != nil {
		t.Fatal(err)
	}
	return b
}

func (b *bashLogin) fakeZsh(directory, label string, probe int) string {
	return writeFile(b.t, filepath.Join(directory, "zsh"), fakeLoginZsh(label, probe), 0o755)
}

// login runs the file as a login bash runs it, interactive with -i: sourced by a bash that reads no system or user
// startup file, on a PATH of the fakes alone (each fake is a /bin/sh script).
func (b *bashLogin) login(flags ...string) result {
	env := []string{"HOME=" + b.home, "PATH=" + b.pathBin, "LANG=C.UTF-8", "TERM=dumb"}
	args := append(append([]string{b.bash, "--norc", "--noprofile"}, flags...), "-c", `. "$HOME/.bash_profile"; echo still bash`)
	return runDetached(b.t, b.home, env, "", args...)
}

func (b *bashLogin) started() string {
	data, err := os.ReadFile(filepath.Join(b.home, "zsh-started"))
	if err != nil {
		return ""
	}
	return string(data)
}

func TestAnInteractiveLoginExecsTheHomeZshFirst(t *testing.T) {
	b := newBashLogin(t)
	local := b.fakeZsh(filepath.Join(b.home, ".local/bin"), "local", 0)
	b.fakeZsh(b.pathBin, "path", 0)
	done := b.login("-i")
	if !strings.Contains(done.stdout, "profile read") || strings.Contains(done.stdout, "still bash") {
		t.Errorf("stdout %q", done.stdout)
	}
	if got := b.started(); got != "local -l SHELL="+local+"\n" {
		t.Errorf("started %q", got)
	}
}

func TestZshOnPathWhenTheHomeHasNone(t *testing.T) {
	b := newBashLogin(t)
	onPath := b.fakeZsh(b.pathBin, "path", 0)
	if done := b.login("-i"); strings.Contains(done.stdout, "still bash") {
		t.Errorf("stdout %q", done.stdout)
	}
	if got := b.started(); got != "path -l SHELL="+onPath+"\n" {
		t.Errorf("started %q", got)
	}
}

func TestANonInteractiveLoginStaysBash(t *testing.T) {
	b := newBashLogin(t)
	b.fakeZsh(filepath.Join(b.home, ".local/bin"), "local", 0)
	if done := b.login(); done.stdout != "profile read\nstill bash\n" || b.started() != "" {
		t.Errorf("stdout %q, started %q", done.stdout, b.started())
	}
}

func TestAZshThatFailsToStartIsSkipped(t *testing.T) {
	b := newBashLogin(t)
	b.fakeZsh(filepath.Join(b.home, ".local/bin"), "broken", 1)
	onPath := b.fakeZsh(b.pathBin, "path", 0)
	b.login("-i")
	if got := b.started(); got != "path -l SHELL="+onPath+"\n" {
		t.Errorf("started %q", got)
	}
	b.fakeZsh(b.pathBin, "path", 1)
	if err := os.Remove(filepath.Join(b.home, "zsh-started")); err != nil {
		t.Fatal(err)
	}
	if done := b.login("-i"); !strings.Contains(done.stdout, "still bash") || b.started() != "" {
		t.Errorf("stdout %q, started %q", done.stdout, b.started())
	}
}

func TestAZshFunctionOrAliasFromTheProfileNeverStandsForTheZshOnPath(t *testing.T) {
	// ~/.profile may define zsh as a function or alias (and ~/.local/bin/zsh may be a directory): only an executable
	// file is started, the one on PATH, by its absolute path.
	for _, definition := range []string{"zsh() { echo zsh-function; }", "alias zsh='echo zsh-alias'"} {
		b := newBashLogin(t)
		writeFile(t, filepath.Join(b.home, ".profile"), "echo \"profile read\"\n"+definition+"\n", 0o644)
		if err := os.MkdirAll(filepath.Join(b.home, ".local/bin/zsh"), 0o755); err != nil {
			t.Fatal(err)
		}
		onPath := b.fakeZsh(b.pathBin, "path", 0)
		done := b.login("-i")
		if strings.Contains(done.stdout, "still bash") || strings.Contains(done.stdout, "zsh-") {
			t.Errorf("%s: stdout %q", definition, done.stdout)
		}
		if got := b.started(); got != "path -l SHELL="+onPath+"\n" {
			t.Errorf("%s: started %q", definition, got)
		}
	}
}

func TestNoZshStaysBash(t *testing.T) {
	b := newBashLogin(t)
	done := b.login("-i")
	if !strings.Contains(done.stdout, "profile read") || !strings.Contains(done.stdout, "still bash") || b.started() != "" {
		t.Errorf("stdout %q, started %q", done.stdout, b.started())
	}
}
