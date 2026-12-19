package dotfiles

// The port of test_zsh_agy_bypass.py (#312): an interactive root `agy` skips permission prompts unless opted out or
// bypassed (#76). The fake agy is a /bin/sh script logging each call's arguments (unit-separator separated, one call
// per line) where the Python's was a Python script.

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

const skipFlag = "--dangerously-skip-permissions"

const fakeAgy = "#!/bin/sh\nfor argument in \"$@\"; do printf '%s\\037' \"$argument\"; done >> \"$FAKE_AGY_LOG\"\n" +
	"printf '\\n' >> \"$FAKE_AGY_LOG\"\nexit \"${FAKE_AGY_EXIT:-0}\"\n"

var (
	agyScrubPrefixes = []string{"LOOMATIC_", "ANTIGRAVITY_", "CLAUDE", "CODEX_", "HERDR_", "REX_", "DIRENV_", "ZSH_", "NVM_",
		"FAKE_AGY_", "GIT_CONFIG"}
	agyScrubKeys = []string{"XDG_CACHE_HOME", "FPATH", "HOMEBREW_PREFIX", "SDKMAN_DIR"}
)

// agyFixture copies the managed zsh startup files into an isolated home with a logging fake agy first on PATH.
func agyFixture(t *testing.T, home string) (zshEnv, string) {
	for rel, target := range map[string]string{"dotfiles/zsh/.zshenv": ".zshenv", "dotfiles/zsh/.zprofile": ".zprofile",
		"dotfiles/zsh/.zshrc": ".zshrc", "dotfiles/zsh/.config/zsh/env.zsh": ".config/zsh/env.zsh"} {
		writeFile(t, filepath.Join(home, target), readFile(t, repoPath(t, rel)), 0o644)
	}
	// Stub compinit and antidote so interactive and PTY startups stay fast and never read host state.
	completions := filepath.Join(home, "completion-fixture")
	writeFile(t, filepath.Join(completions, "compinit"), "return 0\n", 0o644)
	writeFile(t, filepath.Join(home, ".antidote/antidote.zsh"), "", 0o644)
	fakeBin := filepath.Join(home, "fake-bin")
	agy := writeFile(t, filepath.Join(fakeBin, "agy"), fakeAgy, 0o755)
	// Also in $HOME/.local/bin, which env.zsh prepends ahead of any Homebrew directory .zprofile may add.
	if err := os.MkdirAll(filepath.Join(home, ".local/bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(agy, filepath.Join(home, ".local/bin/agy")); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(home, "agy-calls")
	env := callerEnv(t)
	for key := range env {
		if slices.ContainsFunc(agyScrubPrefixes, func(prefix string) bool { return strings.HasPrefix(key, prefix) }) || slices.Contains(agyScrubKeys, key) {
			delete(env, key)
		}
	}
	return env.with("HOME="+home, "ZDOTDIR="+home, "PATH="+gokit.SystemPath(fakeBin), "FPATH="+completions,
		"TERM=xterm-256color", "LOOMATIC_FF_DEFAULT=0", "LOOMATIC_MISE_ACTIVATE=0", "FAKE_AGY_LOG="+log), log
}

// readCalls is the logged calls (each one's arguments), the log then removed.
func readCalls(t *testing.T, log string) [][]string {
	data, err := os.ReadFile(log)
	if err != nil {
		return nil
	}
	_ = os.Remove(log)
	calls := [][]string{}
	for _, line := range lines(string(data)) {
		arguments := []string{}
		if line != "" {
			arguments = strings.Split(strings.TrimSuffix(line, "\x1f"), "\x1f")
		}
		calls = append(calls, arguments)
	}
	return calls
}

func expectCalls(t *testing.T, log string, want ...[]string) {
	t.Helper()
	got := readCalls(t, log)
	if len(got) != len(want) || !slices.EqualFunc(got, want, slices.Equal[[]string]) {
		t.Errorf("calls %q, want %q", got, want)
	}
}

func agyRun(t *testing.T, env zshEnv, args ...string) result {
	t.Helper()
	return runDetached(t, env["HOME"], env.list(), "", append([]string{zshPath(t)}, args...)...)
}

func agyOK(t *testing.T, env zshEnv, args ...string) {
	t.Helper()
	if done := agyRun(t, env, args...); done.code != 0 {
		t.Fatalf("zsh %v: exit %d: %s", args, done.code, done.stderr)
	}
}

func TestBareCallAndArgumentsPreserveOrderAndQuoting(t *testing.T) {
	zshPath(t)
	env, log := agyFixture(t, tempRoot(t))
	agyOK(t, env, "-ic", "agy")
	expectCalls(t, log, []string{skipFlag})
	agyOK(t, env, "-ic", `agy --model X "do it"`)
	expectCalls(t, log, []string{skipFlag, "--model", "X", "do it"})
	agyOK(t, env, "-ic", `agy --prompt "two  spaces" ""`)
	expectCalls(t, log, []string{skipFlag, "--prompt", "two  spaces", ""})
	// An interactive login shell on a real PTY behaves identically.
	if output, code := onPty(t, zshPath(t), []string{"-lic", `agy; agy --model X "do it"`}, env, env["HOME"], "", 20*time.Second); code != 0 {
		t.Fatalf("PTY: exit %d: %s", code, output)
	}
	expectCalls(t, log, []string{skipFlag}, []string{skipFlag, "--model", "X", "do it"})
}

func TestSubcommandsAndFlagsReceiveSkipFlagFirst(t *testing.T) {
	zshPath(t)
	env, log := agyFixture(t, tempRoot(t))
	agyOK(t, env, "-ic", "agy models; agy --version")
	expectCalls(t, log, []string{skipFlag, "models"}, []string{skipFlag, "--version"})
}

func TestDoesNotDuplicateFlagWhenAlreadyPresent(t *testing.T) {
	zshPath(t)
	env, log := agyFixture(t, tempRoot(t))
	agyOK(t, env, "-ic", "agy --model X; agy "+skipFlag+"; agy "+skipFlag+" --model X; agy --model X "+skipFlag+` "do it"; agy models `+skipFlag)
	expectCalls(t, log, []string{skipFlag, "--model", "X"}, []string{skipFlag}, []string{skipFlag, "--model", "X"},
		[]string{"--model", "X", skipFlag, "do it"}, []string{"models", skipFlag})
}

func TestNotAddedWhenLoomaticLaneIsNonEmpty(t *testing.T) {
	zshPath(t)
	env, log := agyFixture(t, tempRoot(t))
	agyOK(t, env, "-ic", "agy x")
	expectCalls(t, log, []string{skipFlag, "x"})
	// An empty LOOMATIC_LANE is not non-empty: the flag is still added.
	agyOK(t, env.with("LOOMATIC_LANE="), "-ic", "agy x")
	expectCalls(t, log, []string{skipFlag, "x"})
	for _, lane := range []string{"1", "tests-76"} {
		agyOK(t, env.with("LOOMATIC_LANE="+lane), "-ic", `agy; agy --model X "do it"`)
		expectCalls(t, log, []string{}, []string{"--model", "X", "do it"})
	}
}

func TestNotAddedWhenLoomaticAgyPromptsIsOne(t *testing.T) {
	zshPath(t)
	env, log := agyFixture(t, tempRoot(t))
	for _, extra := range [][]string{nil, {"LOOMATIC_AGY_PROMPTS=0"}, {"LOOMATIC_AGY_PROMPTS="}} {
		agyOK(t, env.with(extra...), "-ic", "agy x")
		expectCalls(t, log, []string{skipFlag, "x"})
	}
	agyOK(t, env.with("LOOMATIC_AGY_PROMPTS=1"), "-ic", `agy; agy --model X "do it"`)
	expectCalls(t, log, []string{}, []string{"--model", "X", "do it"})
	// An inline override affects only that call in an interactive shell.
	agyOK(t, env, "-ic", `LOOMATIC_AGY_PROMPTS=1 agy "with prompts"; agy after`)
	expectCalls(t, log, []string{"with prompts"}, []string{skipFlag, "after"})
}

func TestNonInteractiveShellsAreUnaffected(t *testing.T) {
	zshPath(t)
	env, log := agyFixture(t, tempRoot(t))
	agyOK(t, env, "-ic", "agy x")
	expectCalls(t, log, []string{skipFlag, "x"})
	for _, mode := range []string{"-c", "-lc"} {
		done := agyRun(t, env, mode, "agy x; whence -w agy")
		if done.code != 0 || strings.TrimSpace(done.stdout) != "agy: command" {
			t.Errorf("%s: exit %d, %q, %s", mode, done.code, done.stdout, done.stderr)
		}
		expectCalls(t, log, []string{"x"})
	}
}

func TestCommandBuiltinBypassesFunction(t *testing.T) {
	zshPath(t)
	env, log := agyFixture(t, tempRoot(t))
	agyOK(t, env, "-ic", `agy a; command agy x; command agy --model X "do it"`)
	expectCalls(t, log, []string{skipFlag, "a"}, []string{"x"}, []string{"--model", "X", "do it"})
}

func TestPropagatesExitStatus(t *testing.T) {
	zshPath(t)
	env, log := agyFixture(t, tempRoot(t))
	if done := agyRun(t, env.with("FAKE_AGY_EXIT=7"), "-ic", "agy x"); done.code != 7 {
		t.Errorf("exit %d: %s", done.code, done.stderr)
	}
	expectCalls(t, log, []string{skipFlag, "x"})
	agyOK(t, env.with("FAKE_AGY_EXIT=0"), "-ic", "agy x")
	expectCalls(t, log, []string{skipFlag, "x"})
	for _, extra := range []string{"LOOMATIC_LANE=1", "LOOMATIC_AGY_PROMPTS=1"} {
		if done := agyRun(t, env.with(extra, "FAKE_AGY_EXIT=7"), "-ic", "agy x"); done.code != 7 {
			t.Errorf("%s: exit %d: %s", extra, done.code, done.stderr)
		}
		expectCalls(t, log, []string{"x"})
	}
}
