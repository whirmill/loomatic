package dotfiles

// The port of test_zsh_agent_shell.py (#312): bash-compatible agent zsh guards, .zshrc neutralisation, quoting and
// env.zsh isolation.

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

var (
	agentShellMarkers = []string{"CLAUDECODE", "CODEX_THREAD_ID", "ANTIGRAVITY_AGENT", "ANTIGRAVITY_CONVERSATION_ID", "LOOMATIC_LANE"}
	agentScrubEnv     = append(slices.Clone(agentShellMarkers), "LOOMATIC_ZSH_BASH_COMPAT", "LOOMATIC_LANE_SHIMS", "DIRENV_DIR",
		"DIRENV_FILE", "DIRENV_DIFF", "DIRENV_WATCHES", "ZSH_ENV_SOURCED_THIS_SHELL", "ZSH_ENV_SECRETS_LOADED", "REX_BIN_DIR",
		"HOMEBREW_PREFIX", "ZSH_PROJECT_NODE_KEY", "ZSH_PROJECT_NODE_BIN", "NVM_BIN", "NVM_INC", "NVM_NO_USE", "NVM_AUTO_USE",
		"NVM_LAZY_LOAD", "NVM_AUTO_USE_ACTIVE", "XDG_CACHE_HOME", "FPATH")
	envZshFunctionsRequired = []string{"prepend_path", "append_path", "prepend_fpath", "find_up_file", "zsh_mise_activate",
		"zsh_rex_bin_first", "zsh_ff_default_hook", "zsh_env_reapply_paths"}
)

const agentProbe = `v="a b"; set -- $v; echo $#; echo /nonexistent_*`

// agentFixture copies the real managed zsh files into an isolated home with every agent marker scrubbed.
func agentFixture(t *testing.T, home string) zshEnv {
	for rel, target := range map[string]string{"dotfiles/zsh/.zshenv": ".zshenv", "dotfiles/zsh/.zprofile": ".zprofile",
		"dotfiles/zsh/.zshrc": ".zshrc", "dotfiles/zsh/.config/zsh/env.zsh": ".config/zsh/env.zsh"} {
		writeFile(t, filepath.Join(home, target), readFile(t, repoPath(t, rel)), 0o644)
	}
	completions := filepath.Join(home, "completion-fixture")
	writeFile(t, filepath.Join(completions, "compinit"), "return 0\n", 0o644)
	// A real mise on the machine stays out of this suite (mise_activation_test.go covers its activation).
	return callerEnv(t).without(agentScrubEnv...).with("HOME="+home, "ZDOTDIR="+home, "FPATH="+completions,
		"TERM=xterm-256color", "LOOMATIC_FF_DEFAULT=0", "LOOMATIC_MISE_ACTIVATE=0")
}

func zshResult(t *testing.T, args []string, env zshEnv, input string) result {
	t.Helper()
	return runDetached(t, env["HOME"], env.list(), input, append([]string{zshPath(t)}, args...)...)
}

// ttyHookLine runs an interactive `zsh -i -c` on a pty: its last HOOK= line (else its whole output).
func ttyHookLine(t *testing.T, command string, env zshEnv) string {
	output, _ := onPty(t, zshPath(t), []string{"-i", "-c", command}, env, env["HOME"], "", 20*time.Second)
	var found []string
	for _, line := range strings.Split(output, "\n") {
		if strings.Contains(line, "HOOK=") {
			found = append(found, strings.TrimSpace(line))
		}
	}
	if len(found) == 0 {
		return output
	}
	return found[len(found)-1]
}

func assertBashCompat(t *testing.T, done result, label string) {
	t.Helper()
	if done.code != 0 || !slices.Equal(lines(done.stdout), []string{"2", "/nonexistent_*"}) {
		t.Errorf("%s: not bash-compatible: exit %d, %q, %q", label, done.code, done.stdout, done.stderr)
	}
}

func assertStockZsh(t *testing.T, done result, label string) {
	t.Helper()
	if done.code == 0 || !slices.Contains(lines(done.stdout), "1") || strings.Contains(done.stdout, "/nonexistent_*") ||
		!strings.Contains(done.stderr, "no matches found") {
		t.Errorf("%s: not stock zsh: exit %d, %q, %q", label, done.code, done.stdout, done.stderr)
	}
}

func TestMatrixMarkersOptOutAndInvocationModes(t *testing.T) {
	zshPath(t)
	home := tempRoot(t)
	env := agentFixture(t, home)
	script := writeFile(t, filepath.Join(home, "probe.zsh"), agentProbe+"\n", 0o644)
	// Every marker enables bash-compat in non-interactive -c and -lc.
	for _, marker := range agentShellMarkers {
		for _, mode := range []string{"-c", "-lc"} {
			assertBashCompat(t, zshResult(t, []string{mode, agentProbe}, env.with(marker+"=1"), ""), marker+" "+mode)
		}
	}
	// Unmarked -c / -lc and LOOMATIC_ZSH_BASH_COMPAT=0 keep stock zsh semantics; the knob's name before the rename
	// (DOTFILES_ZSH_BASH_COMPAT=0) no longer opts out.
	for _, mode := range []string{"-c", "-lc"} {
		assertStockZsh(t, zshResult(t, []string{mode, agentProbe}, env, ""), "unmarked "+mode)
		assertStockZsh(t, zshResult(t, []string{mode, agentProbe}, env.with("CLAUDECODE=1", "LOOMATIC_ZSH_BASH_COMPAT=0"), ""), "opt-out "+mode)
		assertBashCompat(t, zshResult(t, []string{mode, agentProbe}, env.with("CLAUDECODE=1", "DOTFILES_ZSH_BASH_COMPAT=0"), ""), "former name "+mode)
	}
	// Interactive -ic/-lic, script files and stdin scripts keep stock zsh semantics, marker or not.
	for label, runEnv := range map[string]zshEnv{"unmarked": env, "marked": env.with("CLAUDECODE=1")} {
		for _, mode := range []string{"-ic", "-lic"} {
			assertStockZsh(t, zshResult(t, []string{mode, agentProbe}, runEnv, ""), label+" "+mode)
		}
		assertStockZsh(t, zshResult(t, []string{script}, runEnv, ""), label+" script")
		assertStockZsh(t, zshResult(t, nil, runEnv, agentProbe+"\n"), label+" stdin")
	}
}

func TestScriptStartedFromMarkedCommandShellKeepsDefaultSemantics(t *testing.T) {
	zshPath(t)
	home := tempRoot(t)
	env := agentFixture(t, home)
	writeFile(t, filepath.Join(home, "probe.zsh"), agentProbe+"\n", 0o644)
	for _, check := range [][2]string{{"CLAUDECODE", "-c"}, {"CODEX_THREAD_ID", "-lc"}} {
		assertStockZsh(t, zshResult(t, []string{check[1], `zsh "$HOME/probe.zsh"`}, env.with(check[0]+"=1"), ""), check[0]+" "+check[1]+" child script")
	}
}

func TestPathWithSpaceIdenticalAfterZshenvAndZprofile(t *testing.T) {
	zshPath(t)
	home := tempRoot(t)
	env := agentFixture(t, home)
	spaceDir, keg := filepath.Join(home, "dir with space/bin"), filepath.Join(home, "brew/opt/rustup/bin")
	for _, directory := range []string{spaceDir, keg} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	env = env.with("HOMEBREW_PREFIX="+filepath.Join(home, "brew"), "PATH="+gokit.SystemPath(spaceDir, keg))
	for _, mode := range []string{"-c", "-lc"} {
		plain := zshResult(t, []string{mode, `print -rl -- "${path[@]}"`}, env, "")
		agent := zshResult(t, []string{mode, `print -rl -- "${path[@]}"`}, env.with("CLAUDECODE=1"), "")
		if plain.code != 0 || agent.code != 0 {
			t.Fatalf("%s: %s %s", mode, plain.stderr, agent.stderr)
		}
		entries := lines(agent.stdout)
		if !slices.Equal(entries, lines(plain.stdout)) || countOf(entries, spaceDir) != 1 || slices.Contains(entries, filepath.Join(home, "dir")) ||
			countOf(entries, keg) != 1 {
			t.Errorf("%s: %v, plain %v", mode, entries, lines(plain.stdout))
		}
	}
}

func TestSnapshotSimulationZshrcNeutralisationAndRexBinDir(t *testing.T) {
	zshPath(t)
	home := tempRoot(t)
	rexBin := "/tmp/a b/bin"
	env := agentFixture(t, home).with("REX_BIN_DIR="+rexBin, "PATH="+gokit.SystemPath(rexBin))
	marked := env.with("CLAUDECODE=1")
	// Probe stock options at the top (env.zsh), lower (compinit) and late (Worktrunk's eval'd init) parts of .zshrc.
	probe := func(tag string) string {
		return `print -r -- "PROBE:` + tag + `:$([[ -o shwordsplit ]] && echo on || echo off):$([[ -o nomatch ]] && echo on || echo off)"` + "\n"
	}
	envZsh := filepath.Join(home, ".config/zsh/env.zsh")
	writeFile(t, envZsh, probe("top")+readFile(t, envZsh), 0o644)
	writeFile(t, filepath.Join(home, "completion-fixture/compinit"), probe("compinit")+"return 0\n", 0o644)
	writeFile(t, filepath.Join(home, "wt-init.zsh"), probe("wt"), 0o644)
	writeFile(t, filepath.Join(home, ".local/bin/wt"), "#!/bin/sh\n[ \"$*\" = \"config shell init zsh\" ] && cat \"$HOME/wt-init.zsh\"\n", 0o755)
	// Exact snapshot simulation: marked `zsh -lc 'source ~/.zshrc; print -rl -- "${path[@]}"'`.
	done := zshResult(t, []string{"-lc", `source ~/.zshrc; print -rl -- "${path[@]}"`}, marked, "")
	if done.code != 0 {
		t.Fatal(done.stderr)
	}
	output := lines(done.stdout)
	if !slices.Contains(output, "PROBE:compinit:off:on") || !slices.Contains(output, "PROBE:wt:off:on") {
		t.Errorf("probes: %v", output)
	}
	var entries []string
	for _, line := range output {
		if !strings.HasPrefix(line, "PROBE:") {
			entries = append(entries, line)
		}
	}
	if len(entries) == 0 || entries[0] != rexBin || countOf(entries, rexBin) != 1 || slices.Contains(entries, "/tmp/a") || slices.Contains(entries, "b/bin") {
		t.Errorf("path: %v", entries)
	}
	// Options before, top (env.zsh sourced inside .zshrc), compinit, wt and restored after .zshrc.
	command := `unset ZSH_ENV_SOURCED_THIS_SHELL; ` +
		`print -r -- "PROBE:before:$([[ -o shwordsplit ]] && echo on || echo off):$([[ -o nomatch ]] && echo on || echo off)"; ` +
		`source ~/.zshrc; ` +
		`print -r -- "PROBE:after:$([[ -o shwordsplit ]] && echo on || echo off):$([[ -o nomatch ]] && echo on || echo off)"`
	lifecycle := zshResult(t, []string{"-lc", command}, marked, "")
	if lifecycle.code != 0 {
		t.Fatal(lifecycle.stderr)
	}
	var probes []string
	for _, line := range lines(lifecycle.stdout) {
		if strings.HasPrefix(line, "PROBE:") {
			probes = append(probes, line)
		}
	}
	want := []string{
		"PROBE:top:off:on",      // .zprofile before the guard
		"PROBE:before:on:off",   // after .zprofile guard, before .zshrc
		"PROBE:top:off:on",      // top of .zshrc (after line-1 neutralisation)
		"PROBE:compinit:off:on", // lower .zshrc (compinit)
		"PROBE:wt:off:on",       // late .zshrc (Worktrunk's eval'd shell init)
		"PROBE:after:on:off",    // restored at the end of .zshrc
	}
	if !slices.Equal(probes, want) {
		t.Errorf("probes %v", probes)
	}
}

// snapshotOptions is a shell's setopt output without the options of how it was started.
func snapshotOptions(t *testing.T, done result) []string {
	if done.code != 0 {
		t.Fatal(done.stderr)
	}
	var options []string
	for _, option := range lines(done.stdout) {
		if !slices.Contains([]string{"login", "interactive", "norcs"}, option) {
			options = append(options, option)
		}
	}
	if !slices.Contains(options, "shwordsplit") || !slices.Contains(options, "nonomatch") {
		t.Errorf("options %v", options)
	}
	return options
}

func writeSnapshot(t *testing.T, path string, options []string) string {
	var text strings.Builder
	for _, option := range options {
		text.WriteString("setopt " + option + "\n")
	}
	return writeFile(t, path, text.String(), 0o644)
}

func TestClaudeStyleSnapshotFunctionsAndAliasesMatch(t *testing.T) {
	zshPath(t)
	home := tempRoot(t)
	env := agentFixture(t, home)
	marked := env.with("CLAUDECODE=1")
	dump := `source ~/.zshrc; print -r -- "===FUNCS==="; print -rl -- ${(ok)functions}; print -r -- "===ALIASES==="; print -rl -- ${(ok)aliases}`
	plain, agent := zshResult(t, []string{"-lc", dump}, env, ""), zshResult(t, []string{"-lc", dump}, marked, "")
	if plain.code != 0 || agent.code != 0 || agent.stdout != plain.stdout {
		t.Errorf("functions and aliases differ: %s %s", plain.stderr, agent.stderr)
	}
	if names := lines(agent.stdout); !slices.Contains(names, "nvimide") || !slices.Contains(names, "nvim-ide") {
		t.Error("nvimide or nvim-ide is missing")
	}
	// nvimide sets the IDE flag under its current name.
	if body := zshResult(t, []string{"-lc", "source ~/.zshrc; whence -f nvimide"}, env, ""); !strings.Contains(body.stdout, "let g:loomatic_ide = 1") ||
		strings.Contains(body.stdout, "dotfiles_ide") {
		t.Errorf("nvimide: %q", body.stdout)
	}
	// Sourcing a Claude-style snapshot preserves bash-compat options for the command.
	snap := writeSnapshot(t, filepath.Join(home, "claude.snap"), snapshotOptions(t, zshResult(t, []string{"-lc", "source ~/.zshrc; setopt"}, marked, "")))
	assertBashCompat(t, zshResult(t, []string{"-fc", `source "` + snap + `"; ` + agentProbe}, env, ""), "claude snapshot")
}

func TestCodexStyleSetoptSnapshot(t *testing.T) {
	zshPath(t)
	home := tempRoot(t)
	env := agentFixture(t, home)
	snap := writeSnapshot(t, filepath.Join(home, "codex.snap"), snapshotOptions(t, zshResult(t, []string{"-lc", "setopt"}, env.with("CODEX_THREAD_ID=thread-1"), "")))
	assertBashCompat(t, zshResult(t, []string{"-fc", `source "` + snap + `"; ` + agentProbe}, env, ""), "codex setopt snapshot")
}

func TestSourceStartupFilesInUnmarkedShellExitsZero(t *testing.T) {
	zshPath(t)
	home := tempRoot(t)
	env := agentFixture(t, home)
	for _, check := range [][2]string{{"-fc", "$HOME/.zshrc"}, {"-c", "$HOME/.zshrc"}, {"-lc", "$HOME/.zshrc"},
		{"-fc", "$HOME/.zshenv"}, {"-fc", "$HOME/.zprofile"}} {
		if done := zshResult(t, []string{check[0], `source "` + check[1] + `"`}, env, ""); done.code != 0 {
			t.Errorf("%s %s: exit %d: %q %q", check[0], check[1], done.code, done.stdout, done.stderr)
		}
	}
}

func TestZloginSourcingProfileWithUnquotedExpansion(t *testing.T) {
	zshPath(t)
	home := tempRoot(t)
	env := agentFixture(t, home)
	if err := os.MkdirAll(filepath.Join(home, "rvm/bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(home, ".zlogin"), "[[ -s \"$HOME/.profile\" ]] && source \"$HOME/.profile\"\n", 0o644)
	writeFile(t, filepath.Join(home, ".profile"), "_val=\"hello world\"\n_copy=$_val\n[[ -s $HOME/.profile_extra ]] && . $HOME/.profile_extra\n"+
		"export ZLOGIN_PROBE=\"$_copy:${EXTRA_OK:-no}\"\n", 0o644)
	writeFile(t, filepath.Join(home, ".profile_extra"), "export EXTRA_OK=yes\nexport PATH=\"$HOME/rvm/bin:$PATH\"\n", 0o644)
	check := `print -r -- "$ZLOGIN_PROBE"; print -r -- "${path[(I)$HOME/rvm/bin]}"`
	plain, marked := zshResult(t, []string{"-lc", check}, env, ""), zshResult(t, []string{"-lc", check}, env.with("CLAUDECODE=1"), "")
	if plain.code != 0 || marked.code != 0 || marked.stdout != plain.stdout {
		t.Fatalf("plain %q, marked %q: %s %s", plain.stdout, marked.stdout, plain.stderr, marked.stderr)
	}
	output := lines(marked.stdout)
	if index, _ := strconv.Atoi(output[1]); output[0] != "hello world:yes" || index <= 0 {
		t.Errorf("%v", output)
	}
	// A marked login shell still has bash-compat active after .zlogin finishes.
	assertBashCompat(t, zshResult(t, []string{"-lc", agentProbe}, env.with("CLAUDECODE=1"), ""), "marked after zlogin")
}

func TestEnvZshFunctionsHaveEmulateLZshAndZprofileDropsOrbstack(t *testing.T) {
	text := strings.Split(readFile(t, repoPath(t, "dotfiles/zsh/.config/zsh/env.zsh")), "\n")
	found := map[string]string{}
	pattern := regexp.MustCompile(`^([a-zA-Z0-9_]+)\(\)\s*\{$`)
	for index, line := range text {
		match := pattern.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		first := ""
		for _, body := range text[index+1:] {
			if trimmed := strings.TrimSpace(body); trimmed != "" && !strings.HasPrefix(trimmed, "#") {
				first = trimmed
				break
			}
		}
		found[match[1]] = first
	}
	for _, name := range envZshFunctionsRequired {
		if body, ok := found[name]; !ok || body != "emulate -L zsh" {
			t.Errorf("function %s missing or not starting with emulate -L zsh: %q", name, body)
		}
	}
	for name, body := range found {
		if (strings.HasPrefix(name, "zsh_") || strings.HasPrefix(name, "_zsh_")) && body != "emulate -L zsh" {
			t.Errorf("%s must start with emulate -L zsh", name)
		}
	}
	if strings.Contains(strings.ToLower(readFile(t, repoPath(t, "dotfiles/zsh/.zprofile"))), "orbstack") {
		t.Error(".zprofile names orbstack")
	}
}

func TestDirenvHookOnlyInTTYShellsOutsideLanes(t *testing.T) {
	zshPath(t)
	probe := `if typeset -f _direnv_hook >/dev/null; then h=on; else h=off; fi; print "HOOK=$h:${DIRENV_PROBE:-none}"`
	home := tempRoot(t)
	fakeBin := filepath.Join(home, "fake-bin")
	writeFile(t, filepath.Join(fakeBin, "direnv"), "#!/bin/sh\ncase \"$1 $2\" in\n  \"hook zsh\") echo \"_direnv_hook() { :; }\" ;;\n"+
		"  \"export zsh\") echo \"export DIRENV_PROBE=early\" ;;\nesac\nexit 0\n", 0o755)
	env := agentFixture(t, home).with("PATH=" + gokit.SystemPath(fakeBin))
	// The user's TTY shell: the early export before the instant prompt, then the hook.
	if got := ttyHookLine(t, probe, env); got != "HOOK=on:early" {
		t.Errorf("a TTY shell: %q", got)
	}
	for _, marker := range []string{"LOOMATIC_LANE", "CLAUDECODE", "CODEX_THREAD_ID", "ANTIGRAVITY_AGENT", "ANTIGRAVITY_CONVERSATION_ID"} {
		if got := ttyHookLine(t, probe, env.with(marker+"=1")); got != "HOOK=off:none" {
			t.Errorf("%s: %q", marker, got)
		}
	}
	for label, extra := range map[string][]string{"plain": nil, "claude": {"CLAUDECODE=1"}} {
		done := zshResult(t, []string{"-ilc", probe}, env.with(extra...), "")
		if done.code != 0 || !slices.Contains(lines(done.stdout), "HOOK=off:none") {
			t.Errorf("%s: exit %d, %q", label, done.code, done.stdout)
		}
	}
}

func TestEnvZshKeepsAnInheritedKubeconfig(t *testing.T) {
	zshPath(t)
	home := tempRoot(t)
	env := agentFixture(t, home)
	show := `source ~/.config/zsh/env.zsh; print -r -- "K=$KUBECONFIG:$KUBE_CONFIG_PATH"`
	if done := zshResult(t, []string{"-c", show}, env.with("KUBECONFIG=/tmp/client/kubeconfig"), ""); done.code != 0 ||
		!slices.Contains(lines(done.stdout), "K=/tmp/client/kubeconfig:/tmp/client/kubeconfig") {
		t.Errorf("inherited: %q %q", done.stdout, done.stderr)
	}
	if done := zshResult(t, []string{"-c", show}, env.without("KUBECONFIG"), ""); done.code != 0 ||
		!slices.Contains(lines(done.stdout), "K="+home+"/.kube/config:"+home+"/.kube/config") {
		t.Errorf("default: %q %q", done.stdout, done.stderr)
	}
}

func TestEnvZshDropsOnlyTheRetiredDeltaLazygitOverlay(t *testing.T) {
	// A process started before the sync that retired the delta component may still export the overlay's
	// LG_CONFIG_FILE: a new shell drops it, never a value set elsewhere.
	zshPath(t)
	home := tempRoot(t)
	env := agentFixture(t, home).without("LG_CONFIG_FILE", "ZSH_DELTA_LG_CONFIG_FILE")
	show := `source ~/.config/zsh/env.zsh; print -r -- "L=${LG_CONFIG_FILE-unset}:${ZSH_DELTA_LG_CONFIG_FILE-unset}"`
	overlay := home + "/.config/delta/lazygit.yml"
	for _, check := range []struct {
		label    string
		extra    []string
		expected string
	}{
		{"ours", []string{"LG_CONFIG_FILE=" + overlay, "ZSH_DELTA_LG_CONFIG_FILE=" + overlay}, "L=unset:unset"},
		{"theirs", []string{"LG_CONFIG_FILE=/tmp/mine.yml", "ZSH_DELTA_LG_CONFIG_FILE=" + overlay}, "L=/tmp/mine.yml:unset"},
		{"plain", []string{"LG_CONFIG_FILE=/tmp/mine.yml"}, "L=/tmp/mine.yml:unset"},
		{"none", nil, "L=unset:unset"},
	} {
		if done := zshResult(t, []string{"-c", show}, env.with(check.extra...), ""); done.code != 0 || !slices.Contains(lines(done.stdout), check.expected) {
			t.Errorf("%s: %q %q", check.label, done.stdout, done.stderr)
		}
	}
}

func TestEnvZshPiOsc52OnlyInMultiplexersOnLinux(t *testing.T) {
	zshPath(t)
	home := tempRoot(t)
	base := agentFixture(t, home).without("REX_BLOCK", "HERDR_ENV", "PI_CLIPBOARD_OSC52")
	for _, check := range []struct {
		ostype   string
		extra    []string
		expected string
	}{
		{"linux-gnu", []string{"REX_BLOCK=block:x"}, "1"},
		{"linux-gnu", []string{"HERDR_ENV=1"}, "1"},
		{"linux-gnu", []string{"REX_BLOCK=block:x", "PI_CLIPBOARD_OSC52=0"}, "0"},
		{"linux-gnu", nil, "unset"},
		{"darwin25.0", []string{"REX_BLOCK=block:x"}, "unset"},
	} {
		show := "OSTYPE=" + check.ostype + `; source ~/.config/zsh/env.zsh; print -r -- "P=${PI_CLIPBOARD_OSC52-unset}"`
		if done := zshResult(t, []string{"-c", show}, base.with(check.extra...), ""); done.code != 0 || !slices.Contains(lines(done.stdout), "P="+check.expected) {
			t.Errorf("%s %v: %q %q", check.ostype, check.extra, done.stdout, done.stderr)
		}
	}
}

func TestZshSyntaxCheck(t *testing.T) {
	zshPath(t)
	for _, rel := range []string{"dotfiles/zsh/.zshenv", "dotfiles/zsh/.zprofile", "dotfiles/zsh/.zshrc", "dotfiles/zsh/.config/zsh/env.zsh"} {
		if done := runDetached(t, "", gokit.Env(t), "", zshPath(t), "-n", repoPath(t, rel)); done.code != 0 {
			t.Errorf("%s: %s", rel, done.stderr)
		}
	}
}
