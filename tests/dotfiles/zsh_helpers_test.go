package dotfiles

// The managed zsh's fixture and runners, shared by the zsh suites (test_zsh_startup.py's fixture, run_zsh and
// run_tty_session): a temporary home with the managed startup files, stubs for antidote and completions, and zsh run
// detached (no terminal) or on a pty it owns (an interactive shell's real TTY path).

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

// zshEnv is an environment as a list of KEY=VALUE entries with map-like helpers.
type zshEnv map[string]string

func (e zshEnv) list() []string {
	var entries []string
	for key, value := range e {
		entries = append(entries, key+"="+value)
	}
	slices.Sort(entries)
	return entries
}

func (e zshEnv) with(extra ...string) zshEnv {
	copied := zshEnv{}
	for key, value := range e {
		copied[key] = value
	}
	for _, entry := range extra {
		key, value, _ := strings.Cut(entry, "=")
		copied[key] = value
	}
	return copied
}

func (e zshEnv) without(keys ...string) zshEnv {
	copied := e.with()
	for _, key := range keys {
		delete(copied, key)
	}
	return copied
}

// callerEnv is the hermetic environment of this process (gokit.Env) as a zshEnv.
func callerEnv(t testing.TB) zshEnv {
	env := zshEnv{}
	for _, entry := range gokit.Env(t) {
		key, value, _ := strings.Cut(entry, "=")
		env[key] = value
	}
	return env
}

var agentMarkers = []string{"CLAUDECODE", "CODEX_THREAD_ID", "ANTIGRAVITY_AGENT", "ANTIGRAVITY_CONVERSATION_ID",
	"LOOMATIC_LANE", "LOOMATIC_ZSH_BASH_COMPAT"}

// zshFixture lays out the managed zsh in home and returns the environment its shells run in.
func zshFixture(t testing.TB, home string) zshEnv {
	t.Helper()
	// Owner-only, as a real home and the Python original's mkdtemp: t.TempDir's is 0777 less the umask, group-writable
	// under umask 002, and compaudit flags a group-writable parent of an fpath directory (~/completion-fixture's) unless
	// its group is the user's private one, so compinit would prompt, then abort.
	if err := os.Chmod(home, 0o700); err != nil {
		t.Fatal(err)
	}
	copyRepo := func(rel, target string) {
		writeFile(t, filepath.Join(home, target), readFile(t, repoPath(t, rel)), 0o644)
	}
	copyRepo("dotfiles/zsh/.zprofile", ".zprofile")
	copyRepo("dotfiles/zsh/.zshrc", ".zshrc")
	if exists(repoPath(t, "dotfiles/zsh/.zsh_plugins.txt")) { // TestAntidotePlugins asserts it is there
		copyRepo("dotfiles/zsh/.zsh_plugins.txt", ".zsh_plugins.txt")
	}
	// This probes startup/secret loading, not host completion ownership: completions are isolated from
	// runner-specific prompts, as antidote is.
	writeFile(t, filepath.Join(home, "completion-fixture/compinit"), "return 0\n", 0o644)
	writeFile(t, filepath.Join(home, ".zshenv"), "fpath=(\"$HOME/completion-fixture\")\n", 0o644)
	copyRepo("dotfiles/zsh/.config/zsh/env.zsh", ".config/zsh/env.zsh")
	for _, directory := range []string{".local/bin", "go/bin", ".docker/completions", "Library/pnpm", ".local/share/pnpm", "plugin/bin"} {
		if err := os.MkdirAll(filepath.Join(home, directory), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, filepath.Join(home, ".config/zsh/secrets.zsh"),
		"print -r -- secret-source >> \"$HOME/secret-count\"\nexport FIXTURE_SECRET=present\n", 0o644)
	writeFile(t, filepath.Join(home, ".antidote/antidote.zsh"), "antidote() {\n"+
		"  if [[ $1 == home ]]; then\n"+
		"    REPLY=\"$HOME/antidote-home\"; print -r -- \"$REPLY\"\n"+
		"  elif [[ $1 == load ]]; then\n"+
		"    path=(${path:#$HOME/.local/bin})\n"+
		"    export PATH=\"$HOME/plugin/bin:$PATH\"\n"+
		"  fi\n"+
		"}\n", 0o644)
	env := callerEnv(t)
	for key := range env {
		for _, prefix := range []string{"HERDR_", "LOOMATIC_LANE", "GIT_CONFIG", "MISE_", "__MISE_"} {
			if strings.HasPrefix(key, prefix) {
				delete(env, key)
			}
		}
	}
	for _, key := range append([]string{"ZSH_ENV_SOURCED_THIS_SHELL", "ZSH_ENV_SECRETS_LOADED", "FIXTURE_SECRET",
		"XDG_CACHE_HOME", "LOOMATIC_FF_DEFAULT"}, agentMarkers...) {
		delete(env, key)
	}
	// Nor another home's ~/.local/bin (the invoking user's real tools, named as the stubs): env.zsh keeps an
	// inherited entry ahead of the system directories in front of the fixture home's ~/.local/bin (#249).
	var path []string
	for _, entry := range filepath.SplitList(env["PATH"]) {
		if exists(filepath.Join(entry, "lane-shim.sh")) || strings.HasSuffix(filepath.Clean(entry), "/.local/bin") {
			continue
		}
		path = append(path, entry)
	}
	env["PATH"] = strings.Join(path, string(os.PathListSeparator))
	// The fresh-default-branch hook stays off unless a test turns it on; a real mise stays out of these suites.
	for key, value := range map[string]string{"HOME": home, "ZDOTDIR": home, "TERM": "xterm-256color",
		"LOOMATIC_MISE_ACTIVATE": "0", "LOOMATIC_FF_DEFAULT": "0", "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1"} {
		env[key] = value
	}
	return env
}

func zshPath(t testing.TB) string {
	t.Helper()
	return need(t, "zsh")[0]
}

// runZsh runs zsh with args (no terminal, or on a pty it owns with tty) and returns its output; a failing shell fails
// the test.
func runZsh(t testing.TB, args []string, env zshEnv, tty bool, cwd string) string {
	t.Helper()
	zsh := zshPath(t)
	if !tty {
		done := runDetached(t, cwd, env.list(), "", append([]string{zsh}, args...)...)
		if done.code != 0 {
			t.Fatalf("zsh %v: exit %d: %s%s", args, done.code, done.stdout, done.stderr)
		}
		return done.stdout
	}
	output, code := onPty(t, zsh, args, env, cwd, "", 20*time.Second)
	if code != 0 {
		t.Fatalf("zsh %v on a TTY: exit %d: %s", args, code, output)
	}
	return output
}

// runTtySession runs an interactive login zsh on a pty in cwd that reads lines as typed input (then exit): its whole
// output, carriage returns dropped.
func runTtySession(t testing.TB, env zshEnv, cwd string, lines []string) string {
	t.Helper()
	output, code := onPty(t, zshPath(t), []string{"-li"}, env, cwd, strings.Join(append(slices.Clone(lines), "exit"), "\n")+"\n",
		40*time.Second)
	if code != 0 {
		t.Fatalf("zsh session: exit %d: %s", code, output)
	}
	return strings.ReplaceAll(output, "\r", "")
}

// lockedBuffer collects a pty's output for one reader and one waiter.
type lockedBuffer struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.String()
}

// onPty runs a command as the session leader of a new pty (its controlling terminal), typing input into it, until it
// exits and the pty drains: its output and exit code.
func onPty(t testing.TB, binary string, args []string, env zshEnv, cwd, input string, timeout time.Duration) (string, int) {
	t.Helper()
	master, slave, err := openPty()
	if err != nil {
		t.Fatalf("open a pty: %v", err)
	}
	defer master.Close()
	command := exec.Command(binary, args...)
	command.Dir, command.Env = cwd, env.list()
	command.Stdin, command.Stdout, command.Stderr = slave, slave, slave
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := command.Start(); err != nil {
		slave.Close()
		t.Fatal(err)
	}
	slave.Close()
	var output lockedBuffer
	drained := make(chan struct{})
	go func() {
		_, _ = io.Copy(&output, master) // EIO once no process holds the pty
		close(drained)
	}()
	if input != "" {
		if _, err := master.Write([]byte(input)); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	var waitErr error
	select {
	case waitErr = <-done:
	case <-time.After(timeout):
		_ = command.Process.Kill()
		<-done
		t.Fatalf("%s %v timed out: %s", binary, args, output.String())
	}
	select {
	case <-drained:
	case <-time.After(5 * time.Second): // a background child still holding the pty: what it wrote so far
	}
	code := 0
	var exit *exec.ExitError
	if errors.As(waitErr, &exit) {
		code = exit.ExitCode()
	} else if waitErr != nil {
		t.Fatal(waitErr)
	}
	return output.String(), code
}

// lines splits output into its lines (no trailing empty one).
func lines(text string) []string {
	text = strings.TrimSuffix(text, "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}
