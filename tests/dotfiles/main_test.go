// Package dotfiles holds the configuration behavior tests in Go (the Go port's stage 8, #312): the ports of
// tests/dotfiles' Python suites, which they replaced (zsh, bash login, Git and SSH precedence, Neovim), one *_test.go
// per Python file, named after it without its test_ prefix. pr-gate runs them on every pull request (its Go step, with
// zsh) and on-demand's go-core on Ubuntu and macOS. Hermetic through tests/gokit: temporary homes only, the scrubbed
// environment; every shell a test starts runs detached from the terminal the gate runs in (runDetached).
package dotfiles

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestMain(m *testing.M) {
	if os.Getenv(watcherVariable) != "" {
		os.Exit(watch())
	}
	os.Exit(gokit.Main(m))
}

func repoPath(t testing.TB, rel string) string {
	t.Helper()
	return gokit.RepoPath(t, rel)
}

func readFile(t testing.TB, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func writeFile(t testing.TB, path, text string, mode os.FileMode) string {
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
	return path
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// need skips the test unless every command is on PATH, returning their paths.
func need(t testing.TB, commands ...string) []string {
	t.Helper()
	var found []string
	for _, command := range commands {
		path, err := exec.LookPath(command)
		if err != nil {
			t.Skipf("needs %s", command)
		}
		found = append(found, path)
	}
	return found
}

type result struct {
	code           int
	stdout, stderr string
}

// runDetached runs a command in a session of its own (no controlling terminal to take: an interactive zsh or bash
// would otherwise make itself the terminal's foreground process group, #241), stdin from /dev/null unless input is
// given, with exactly env.
func runDetached(t testing.TB, dir string, env []string, input string, args ...string) result {
	t.Helper()
	command := exec.Command(args[0], args[1:]...)
	command.Dir, command.Env = dir, env
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if input != "" {
		command.Stdin = strings.NewReader(input)
	}
	var stdout, stderr strings.Builder
	command.Stdout, command.Stderr = &stdout, &stderr
	command.WaitDelay = 10 * time.Second
	done := make(chan error, 1)
	if err := command.Start(); err != nil {
		t.Fatalf("%s: %v", args[0], err)
	}
	go func() { done <- command.Wait() }()
	var err error
	select {
	case err = <-done:
	case <-time.After(60 * time.Second):
		_ = command.Process.Kill()
		<-done
		t.Fatalf("%v timed out: %s%s", args, stdout.String(), stderr.String())
	}
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	return result{code, stdout.String(), stderr.String()}
}

// tempRoot is a new temporary directory, its symbolic links resolved (macOS's sit behind /var).
func tempRoot(t testing.TB) string {
	t.Helper()
	return gokit.Home(t)
}
