package dotfiles

// The port of test_zsh_mise_activation.py (#312): mise activation in every kind of managed zsh (#171, F7): a fake mise
// on PATH answers `mise activate zsh` with a hook that puts a tool directory first on PATH, as mise does for the user's
// own configuration.

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

const fakeMise = `#!/bin/sh
printf '%s shims=%s\n' "$*" "${MISE_ACTIVATE_SHIMS-unset}" >> "$MISE_TEST_LOG"
if [ "$1" = activate ] && [ "$2" = zsh ]; then
  cat <<'EOS'
export FAKE_MISE_ACTIVE=1
_fake_mise_hook() { path=("$FAKE_MISE_TOOLS" "${(@)path:#$FAKE_MISE_TOOLS}"); export PATH; }
typeset -ga precmd_functions chpwd_functions
precmd_functions+=(_fake_mise_hook)
chpwd_functions+=(_fake_mise_hook)
_fake_mise_hook
EOS
fi
`

const (
	miseProbe = `print -r -- "M|${FAKE_MISE_ACTIVE:-unset}|${commands[node]:-none}|${path[1]}"`
	// Bash-compatible word splitting and globbing in an agent's command shell (zsh_agent_shell_test.go).
	compatProbe = `v="a b"; set -- $v; echo $#; echo /nonexistent_*`
)

// miseFixture is the managed zsh in an isolated home; a fake mise (logging its calls) and the tool directory its hook
// activates, with a node in it.
func miseFixture(t *testing.T, home string, withMise bool) zshEnv {
	env := zshFixture(t, home)
	for key := range env {
		for _, prefix := range []string{"MISE_", "__MISE_", "REX_", "NVM_", "FAKE_MISE_"} {
			if strings.HasPrefix(key, prefix) {
				delete(env, key)
			}
		}
	}
	delete(env, "LOOMATIC_MISE_ACTIVATE")
	tools := filepath.Join(home, "mise-tools/bin")
	writeFile(t, filepath.Join(tools, "node"), "#!/bin/sh\necho mise-node\n", 0o755)
	binDir := filepath.Join(home, "fake-bin")
	for _, directory := range []string{binDir, filepath.Join(home, "proj")} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	env = env.with("MISE_TEST_LOG="+filepath.Join(home, "mise-calls.log"), "FAKE_MISE_TOOLS="+tools)
	if withMise {
		// In ~/.local/bin, which env.zsh puts first before it activates mise: ahead of a login shell's Homebrew prefix.
		writeFile(t, filepath.Join(home, ".local/bin/mise"), fakeMise, 0o755)
		env["PATH"] = gokit.SystemPath()
		return env
	}
	// The system directories may hold a real mise (a distro package): link everything else instead.
	for _, directory := range gokit.SystemDirs {
		entries, _ := os.ReadDir(directory)
		for _, entry := range entries {
			if link := filepath.Join(binDir, entry.Name()); entry.Name() != "mise" && !exists(link) {
				_ = os.Symlink(filepath.Join(directory, entry.Name()), link)
			}
		}
	}
	env["PATH"] = binDir
	return env
}

func miseCalls(home string) []string {
	data, _ := os.ReadFile(filepath.Join(home, "mise-calls.log"))
	return lines(string(data))
}

func miseRows(output string) [][]string {
	var found [][]string
	for _, line := range lines(strings.ReplaceAll(output, "\r", "")) {
		if strings.HasPrefix(line, "M|") {
			found = append(found, strings.Split(line, "|")[1:])
		}
	}
	return found
}

func miseRun(t *testing.T, args []string, env zshEnv) result {
	t.Helper()
	return runDetached(t, env["HOME"], env.list(), "", append([]string{zshPath(t)}, args...)...)
}

func expectRows(t *testing.T, got [][]string, want ...[]string) {
	t.Helper()
	if len(got) != len(want) || !slices.EqualFunc(got, want, slices.Equal[[]string]) {
		t.Errorf("rows %q, want %q", got, want)
	}
}

func TestEveryShellKindActivatesMiseOnce(t *testing.T) {
	// A lane's `zsh -lc`, an interactive `zsh -ic` and a TTY shell each run `mise activate zsh` once: the tools of the
	// user's mise configuration come first on PATH, ahead of ~/.local/bin, without mise's shims directory
	// (MISE_ACTIVATE_SHIMS=false, exported); a value the user exported is kept.
	zshPath(t)
	home := tempRoot(t)
	env := miseFixture(t, home, true)
	tools := env["FAKE_MISE_TOOLS"]
	log := filepath.Join(home, "mise-calls.log")
	for _, mode := range []string{"-lc", "-ic"} {
		_ = os.Remove(log)
		done := miseRun(t, []string{mode, miseProbe}, env)
		if done.code != 0 {
			t.Fatal(done.stderr)
		}
		expectRows(t, miseRows(done.stdout), []string{"1", tools + "/node", tools})
		if calls := miseCalls(home); !slices.Equal(calls, []string{"activate zsh shims=false"}) {
			t.Errorf("%s: calls %v", mode, calls)
		}
	}
	_ = os.Remove(log)
	output := runZsh(t, []string{"-lic", miseProbe}, env, true, home)
	expectRows(t, miseRows(output), []string{"1", tools + "/node", tools})
	if calls := miseCalls(home); !slices.Equal(calls, []string{"activate zsh shims=false"}) {
		t.Errorf("TTY: calls %v", calls)
	}
	_ = os.Remove(log)
	if done := miseRun(t, []string{"-lc", miseProbe}, env.with("MISE_ACTIVATE_SHIMS=true")); done.code != 0 ||
		!slices.Equal(miseCalls(home), []string{"activate zsh shims=true"}) {
		t.Errorf("an exported value: calls %v: %s", miseCalls(home), done.stderr)
	}
}

func TestWithoutMiseOrOptedOutNothingChanges(t *testing.T) {
	// An access-only home (no mise on PATH) starts without an error and without activation; so does a shell with
	// LOOMATIC_MISE_ACTIVATE=0, which never runs mise.
	zshPath(t)
	home := tempRoot(t)
	env := miseFixture(t, home, false)
	tools := env["FAKE_MISE_TOOLS"]
	done := miseRun(t, []string{"-ic", miseProbe + `; print -r -- "W|${commands[mise]:-none}"`}, env)
	if found := miseRows(done.stdout); done.code != 0 || strings.Contains(done.stderr, "mise") || !strings.Contains(done.stdout, "W|none") ||
		len(found) == 0 || found[0][0] != "unset" || strings.Contains(done.stdout, tools) {
		t.Errorf("without mise: exit %d, %q, %q", done.code, done.stdout, done.stderr)
	}
	output := runZsh(t, []string{"-ic", miseProbe}, env, true, home)
	if found := miseRows(output); len(found) == 0 || found[0][0] != "unset" || strings.Contains(output, tools) {
		t.Errorf("without mise on a TTY: %q", output)
	}
	home = tempRoot(t)
	env = miseFixture(t, home, true).with("LOOMATIC_MISE_ACTIVATE=0")
	tools = env["FAKE_MISE_TOOLS"]
	for _, mode := range []string{"-lc", "-ic"} {
		done := miseRun(t, []string{mode, miseProbe}, env)
		if found := miseRows(done.stdout); done.code != 0 || len(found) == 0 || found[0][0] != "unset" || strings.Contains(done.stdout, tools) {
			t.Errorf("opted out %s: %q %q", mode, done.stdout, done.stderr)
		}
	}
	output = runZsh(t, []string{"-lic", miseProbe}, env, true, home)
	if found := miseRows(output); len(found) == 0 || found[0][0] != "unset" || len(miseCalls(home)) > 0 {
		t.Errorf("opted out on a TTY: %q, calls %v", output, miseCalls(home))
	}
}

func TestRexCLIStaysFirstAndAgentOptionsSurviveCd(t *testing.T) {
	// Rex's CLI ($REX_BIN_DIR) stays path[1] at startup and after cd, ahead of what mise's hook adds; an agent's
	// command shell keeps its bash-compatible options after mise's hooks ran on cd; in a TTY shell the
	// fresh-default-branch hook sits beside mise's chpwd hooks.
	zshPath(t)
	home := tempRoot(t)
	env := miseFixture(t, home, true)
	rexBin := filepath.Join(home, "rex-bin")
	if err := os.Mkdir(rexBin, 0o755); err != nil {
		t.Fatal(err)
	}
	env = env.with("REX_BIN_DIR="+rexBin, "PATH="+rexBin+string(os.PathListSeparator)+env["PATH"])
	tools := env["FAKE_MISE_TOOLS"]
	command := miseProbe + `; cd "$HOME/proj"; ` + miseProbe + `; cd "$HOME"; ` + miseProbe
	row := []string{"1", tools + "/node", rexBin}
	done := miseRun(t, []string{"-lc", command}, env)
	if done.code != 0 {
		t.Fatal(done.stderr)
	}
	expectRows(t, miseRows(done.stdout), row, row, row)
	output := runZsh(t, []string{"-lic", command + `; print -r -- "M|${chpwd_functions[(I)zsh_ff_default]}|` +
		`${chpwd_functions[(I)_fake_mise_hook]}|${chpwd_functions[(I)zsh_rex_bin_first]}"`}, env, true, home)
	found := miseRows(output)
	if len(found) != 4 {
		t.Fatalf("rows %q: %s", found, output)
	}
	expectRows(t, found[:3], row, row, row)
	for _, index := range found[3] {
		if number, err := strconv.Atoi(index); err != nil || number == 0 {
			t.Errorf("a chpwd hook is missing: %v", found[3])
		}
	}
	for _, path := range []string{`"$HOME/proj"`, `"$HOME/proj"; cd "$HOME"`} {
		after := miseRun(t, []string{"-lc", "cd " + path + "; " + compatProbe}, env.with("CLAUDECODE=1"))
		if after.code != 0 || !slices.Equal(lines(after.stdout), []string{"2", "/nonexistent_*"}) {
			t.Errorf("%s: %q %q", path, after.stdout, after.stderr)
		}
	}
}
