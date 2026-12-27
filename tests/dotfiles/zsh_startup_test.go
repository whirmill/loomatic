package dotfiles

// The port of test_zsh_startup.py (#312): the managed zsh startup in an isolated HOME without real secrets.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

var (
	gitFFOnce   sync.Once
	gitFFBinary string
	gitFFError  string
)

// gitFFDefault is the real git-ff-default: the loomux binary of this checkout (#310), built once with the go on PATH
// (CI's pinned one) and linked under that name, which picks the command.
func gitFFDefault(t testing.TB) string {
	t.Helper()
	gitFFOnce.Do(func() {
		dir, err := os.MkdirTemp(os.Getenv(gokit.TestHome), "git-ff-default-")
		if err != nil {
			gitFFError = err.Error()
			return
		}
		command := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-o", filepath.Join(dir, "loomux"), "./tools/loomux/cmd/loomux")
		command.Dir = repoPath(t, ".")
		command.Env = gokit.With(os.Environ(), "GOTOOLCHAIN=local", "GOFLAGS=-mod=readonly", "GOWORK=off", "CGO_ENABLED=0")
		if output, err := command.CombinedOutput(); err != nil {
			gitFFError = fmt.Sprintf("build git-ff-default (the loomux binary): %v\n%s", err, output)
			return
		}
		if err := os.Symlink("loomux", filepath.Join(dir, "git-ff-default")); err != nil {
			gitFFError = err.Error()
			return
		}
		gitFFBinary = filepath.Join(dir, "git-ff-default")
	})
	if gitFFError != "" {
		t.Fatal(gitFFError)
	}
	return gitFFBinary
}

func gitIn(t testing.TB, env zshEnv, dir string, args ...string) string {
	t.Helper()
	command := exec.Command("git", args...)
	command.Dir, command.Env = dir, env.list()
	output, err := command.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(output))
}

// ffFixture is the hook on, git-ff-default (the real one, logging its calls) on PATH, and a clone of a bare origin
// with a linked worktree.
func ffFixture(t *testing.T, home string) (zshEnv, string, string, string) {
	env := zshFixture(t, home).without("CLAUDECODE", "CODEX_THREAD_ID", "GIT_DIR", "GIT_WORK_TREE", "XDG_STATE_HOME")
	env = env.with("LOOMATIC_FF_DEFAULT=1", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=t",
		"GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid")
	writeFile(t, filepath.Join(home, ".local/bin/git-ff-default"),
		"#!/bin/sh\nprintf \"%s\\n\" \"$*\" >> \"$HOME/ff-calls\"\nexec \""+gitFFDefault(t)+"\" \"$@\"\n", 0o755)
	origin, upstream, clone := filepath.Join(home, "origin.git"), filepath.Join(home, "upstream"), filepath.Join(home, "Sources/o/r")
	gitIn(t, env, home, "init", "-q", "--bare", "-b", "main", origin)
	gitIn(t, env, home, "clone", "-q", origin, upstream)
	writeFile(t, filepath.Join(upstream, "a.txt"), "one\n", 0o644)
	gitIn(t, env, upstream, "add", "a.txt")
	gitIn(t, env, upstream, "commit", "-qm", "one")
	gitIn(t, env, upstream, "push", "-q", "origin", "main")
	gitIn(t, env, home, "clone", "-q", origin, clone)
	gitIn(t, env, clone, "worktree", "add", "-q", "-b", "feat/x", filepath.Join(home, "r.feat-x"))
	return env, upstream, clone, origin
}

func advance(t *testing.T, env zshEnv, upstream, name string) string {
	writeFile(t, filepath.Join(upstream, name), name, 0o644)
	gitIn(t, env, upstream, "add", name)
	gitIn(t, env, upstream, "commit", "-qm", name)
	gitIn(t, env, upstream, "push", "-q", "origin", "main")
	return gitIn(t, env, upstream, "rev-parse", "HEAD")
}

// waitFF is typed after a cd: wait for the background result file, then an empty line for the next prompt; a wait
// that never sees it prints WAIT_FF_TIMEDOUT (built at run time: the echoed command line never holds it).
const (
	waitFF = `ff_seen=; for i in {1..300}; do [[ -n "$(print -rl -- ${XDG_CACHE_HOME:-$HOME/.cache}/loomatic/ff-default/` +
		`*.out(N))" ]] && { ff_seen=1; break }; sleep 0.1; done; [[ -n $ff_seen ]] || print -r -- WAIT_FF_TIMED${:-OUT}`
	ffTimedOut = "WAIT_FF_TIMEDOUT"
)

func ffCalls(home string) []string {
	data, err := os.ReadFile(filepath.Join(home, "ff-calls"))
	if err != nil {
		return nil
	}
	return lines(string(data))
}

// antidoteStub is what antidote's static bundle does on `antidote load`: it extends fpath (a completion the one
// compinit must find) and sources plugins that call compdef before that compinit.
const antidoteStub = `antidote() {
  if [[ $1 == home ]]; then REPLY="$HOME/antidote-home"; print -r -- "$REPLY"; return; fi
  [[ $1 == load ]] || return 0
  fpath+=("$HOME/plugin-completions")
  compdef _fixturecmd 'plugincmd=fixturecmd'
}
`

// offlineBundles are the bundles .zsh_plugins.txt lists, as directories under antidote's home, with what each must
// hold for `antidote bundle` to load it offline: an existing clone is never fetched.
var offlineBundles = map[string]map[string]string{
	"github.com/ohmyzsh/ohmyzsh": {"lib/fixture.zsh": "print -r -- \"omz-lib:$ZSH_CACHE_DIR\" >> \"$HOME/plugin-log\"\n",
		"plugins/git/git.plugin.zsh": "compdef _fixturecmd gfixture=fixturecmd\n",
		"plugins/pip/pip.plugin.zsh": "", "plugins/pip/_pipfixture": "#compdef pipfixture\n_values word pip-unique-word\n",
		"plugins/command-not-found/command-not-found.plugin.zsh": "", "plugins/wd/wd.plugin.zsh": ""},
	"github.com/zsh-users/zsh-syntax-highlighting": {"zsh-syntax-highlighting.plugin.zsh": ""},
	"github.com/zsh-users/zsh-completions":         {"zsh-completions.plugin.zsh": ""},
	"github.com/romkatv/powerlevel10k":             {"powerlevel10k.zsh-theme": "print -r -- p10k >> \"$HOME/plugin-log\"\n"},
}

// realAntidote is a checkout of antidote to copy (read only), named by LOOMATIC_TEST_ANTIDOTE, else "". A link
// (~/.local/share/antidote on the full profile) is resolved: copyTree would copy nothing from it.
func realAntidote() string {
	named := os.Getenv("LOOMATIC_TEST_ANTIDOTE")
	if named == "" || !exists(filepath.Join(named, "antidote.zsh")) {
		return ""
	}
	resolved, err := filepath.EvalSymlinks(named)
	if err != nil {
		return ""
	}
	return resolved
}

// compinitFixture: the real compinit, logging each run; a fixturecmd with its own completion; a wt whose shell init
// calls compdef. antidote is a stub's text, or with checkout a real antidote to run against offline bundles.
func compinitFixture(t *testing.T, home, antidote, checkout string) zshEnv {
	env := zshFixture(t, home)
	command := exec.Command(zshPath(t), "-fc", "print -r -- $^fpath/compinit(N[1])")
	output, err := command.Output()
	found := strings.TrimSpace(string(output))
	if err != nil || found == "" {
		t.Fatal("zsh ships no compinit")
	}
	writeFile(t, filepath.Join(home, "completion-fixture/compinit"),
		"print -r -- \"compinit $*\" >> \"$HOME/compinit-log\"\n"+readFile(t, found), 0o644)
	writeFile(t, filepath.Join(home, "completion-fixture/_fixturecmd"), "#compdef fixturecmd\n_values word alpha-unique-word beta\n", 0o644)
	// The managed ~/.zshenv (skip_global_compinit: Ubuntu's /etc/zsh/zshrc would run a compinit of its own).
	writeFile(t, filepath.Join(home, ".zshenv"), readFile(t, repoPath(t, "dotfiles/zsh/.zshenv"))+
		"\nfpath=(\"$HOME/completion-fixture\" $fpath)\n", 0o644)
	writeFile(t, filepath.Join(home, ".local/bin/fixturecmd"), "#!/bin/sh\nprintf \"%s\\n\" \"$*\" >> \"$HOME/fixturecmd-args\"\n", 0o755)
	writeFile(t, filepath.Join(home, ".local/bin/wt"), "#!/bin/sh\n[ \"$*\" = \"config shell init zsh\" ] && echo \"compdef _fixturecmd wt\"\n", 0o755)
	writeFile(t, filepath.Join(home, "plugin-completions/_plugincomp"), "#compdef plugincomp\n_values word plugin-unique-word\n", 0o644)
	target := filepath.Join(home, ".antidote")
	if checkout == "" {
		writeFile(t, filepath.Join(target, "antidote.zsh"), antidote, 0o644)
		return env
	}
	if err := os.RemoveAll(target); err != nil {
		t.Fatal(err)
	}
	copyTree(t, checkout, target)
	bundles := filepath.Join(home, "antidote-home")
	env["ANTIDOTE_HOME"] = bundles
	for bundle, files := range offlineBundles { // present, so antidote never clones
		for name, body := range files {
			writeFile(t, filepath.Join(bundles, bundle, name), body, 0o644)
		}
	}
	return env
}

// copyTree copies a directory's regular files and directories (without .git).
func copyTree(t *testing.T, source, target string) {
	err := filepath.WalkDir(source, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, _ := filepath.Rel(source, path)
		if entry.IsDir() && entry.Name() == ".git" {
			return filepath.SkipDir
		}
		if entry.IsDir() {
			return os.MkdirAll(filepath.Join(target, relative), 0o755)
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			return err
		}
		writeFile(t, filepath.Join(target, relative), readFile(t, path), info.Mode().Perm())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func compinitRuns(home string) []string {
	log := filepath.Join(home, "compinit-log")
	data, _ := os.ReadFile(log)
	_ = os.Remove(log)
	return lines(string(data))
}

var probeLine = regexp.MustCompile(`(?m)^probe:(.*)$`)

// assertCompletion: a TTY startup runs compinits audited compinit(s); Tab completes and compdef after it still counts;
// the compdef a plugin called while it loaded (pluginCompdef, the command it named) holds after that compinit.
func assertCompletion(t *testing.T, env zshEnv, home string, compinits int, pluginCompdef string) {
	t.Helper()
	_ = os.Remove(filepath.Join(home, "fixturecmd-args"))
	named := pluginCompdef
	if named == "" {
		named = "none"
	}
	output := runTtySession(t, env, home, []string{"fixturecmd alp\t",
		`print -r -- "probe:${_comps[wt]}:${commands[wt]}:${_comps[` + named + `]:-unset}:${+_loomatic_compdefs}:${precmd_functions[(I)*compinit*]}"`})
	runs := compinitRuns(home)
	if len(runs) != compinits {
		t.Fatalf("compinit runs %v: %s", runs, output)
	}
	for _, run := range runs {
		if fields := strings.Fields(run); slices.Contains(fields, "-C") || slices.Contains(fields, "-u") {
			t.Errorf("the audit is off: %s", run) // the audit stays on
		}
	}
	args, _ := os.ReadFile(filepath.Join(home, "fixturecmd-args"))
	if !slices.Equal(lines(string(args)), []string{"alpha-unique-word"}) {
		t.Errorf("Tab did not complete: %q: %s", args, output)
	}
	probe := probeLine.FindStringSubmatch(output)
	expected := "unset"
	if pluginCompdef != "" {
		expected = "_fixturecmd"
	}
	if probe == nil || !strings.HasPrefix(probe[1], "_fixturecmd:"+home+"/.local/bin/wt:") || !strings.HasSuffix(probe[1], ":"+expected+":0:0") {
		t.Errorf("probe %v: %s", probe, output) // replayed, the queue gone, no compinit left for a prompt
	}
}

func TestStartupModes(t *testing.T) {
	zshPath(t)
	home := tempRoot(t)
	env := zshFixture(t, home)
	pnpmHome := filepath.Join(home, ".local/share/pnpm")
	if runtime.GOOS == "darwin" {
		pnpmHome = filepath.Join(home, "Library/pnpm")
	}
	count := filepath.Join(home, "secret-count")
	for _, mode := range []string{"-lc", "-ic", "-lic"} {
		_ = os.Remove(count)
		output := runZsh(t, []string{mode, "print -r -- fixture:$FIXTURE_SECRET:$ZSH_ENV_SOURCED_THIS_SHELL:$PNPM_HOME"}, env, false, home)
		if !strings.Contains(output, "fixture:present:1:"+pnpmHome) {
			t.Errorf("%s: %q", mode, output)
		}
		if data, _ := os.ReadFile(count); !slices.Equal(lines(string(data)), []string{"secret-source"}) {
			t.Errorf("%s: secrets sourced %q", mode, data)
		}
	}
	_ = os.Remove(count)
	if output := runZsh(t, []string{"-c", "print -r -- fixture:${FIXTURE_SECRET:-absent}"}, env, false, home); !strings.Contains(output, "fixture:absent") || exists(count) {
		t.Errorf("-c: %q", output)
	}
	// Explicit sourcing remains effective after startup, even with the marker set.
	if output := runZsh(t, []string{"-lic", `EDITOR=changed; source "$HOME/.config/zsh/env.zsh"; print -r -- fixture:$EDITOR`}, env, false, home); !strings.Contains(output, "fixture:vim") {
		t.Errorf("explicit sourcing: %q", output)
	}
	// A child shell must run its own startup, not inherit the guard.
	if output := runZsh(t, []string{"-lic", `zsh -lic "print -r -- child:\$ZSH_ENV_SOURCED_THIS_SHELL"`}, env, false, home); !strings.Contains(output, "child:1") {
		t.Errorf("child: %q", output)
	}
	if output := runZsh(t, []string{"-lic", `setopt allexport; source "$HOME/.config/zsh/env.zsh"; zsh -fc "print -r -- child-no-startup:\${ZSH_ENV_SOURCED_THIS_SHELL:-unset}"`}, env, false, home); !strings.Contains(output, "child-no-startup:unset") {
		t.Errorf("child without startup: %q", output)
	}
	// The real TTY path loads the plugin stub, then restores the removed local bin.
	if output := runZsh(t, []string{"-lic", `print -r -- "tty:$ZSH_HAS_TTY:${path[(I)$HOME/.local/bin]}"`}, env, true, home); !strings.Contains(output, "tty:1:") || strings.Contains(output, "tty:1:0") {
		t.Errorf("tty: %q", output)
	}
}

func TestFreshDefaultBranchHook(t *testing.T) {
	// cd into a primary checkout on main fast-forwards it in the background, throttled, with one note.
	zshPath(t)
	need(t, "git")
	home := tempRoot(t)
	env, upstream, clone, origin := ffFixture(t, home)
	note := "main fast-forwarded 1 commit (origin/main)"
	wanted := advance(t, env, upstream, "b.txt")
	output := runTtySession(t, env, home, []string{
		"cd " + clone, waitFF, "",
		"cd " + home + "; cd " + clone + "/.", // throttled: no second run within 10 minutes
		"cd " + home + "/r.feat-x",            // a linked worktree: never
		`print -r -- "hooks:${chpwd_functions[(I)zsh_ff_default]}"`,
	})
	if calls := ffCalls(home); !slices.Equal(calls, []string{clone}) {
		t.Errorf("calls %v: %s", calls, output)
	}
	if strings.Contains(output, ffTimedOut) || gitIn(t, env, clone, "rev-parse", "HEAD") != wanted {
		t.Errorf("not fast-forwarded: %s", output)
	}
	if strings.Count(output, note) != 1 || strings.Contains(output, "r: "+note) {
		t.Errorf("the note: %s", output)
	}
	if hooks := regexp.MustCompile(`(?m)^hooks:(\d+)$`).FindStringSubmatch(output); hooks == nil || hooks[1] == "0" {
		t.Errorf("no chpwd hook: %s", output)
	}
	if regexp.MustCompile(`(?m)^\[\d+\]|git-ff-default`).MatchString(output) {
		t.Errorf("job-control noise: %s", output)
	}
	// A shell that starts in the checkout runs it at startup; up to date: no note.
	stamps := filepath.Join(home, ".cache/loomatic/ff-default")
	clearStamps := func(keep func(name string) bool) {
		entries, _ := os.ReadDir(stamps)
		for _, entry := range entries {
			if keep == nil || !keep(entry.Name()) {
				_ = os.Remove(filepath.Join(stamps, entry.Name()))
			}
		}
	}
	clearStamps(nil)
	output = runTtySession(t, env, clone, []string{waitFF, ""})
	if strings.Contains(output, ffTimedOut) || !slices.Equal(ffCalls(home), []string{clone, clone}) || strings.Contains(output, "fast-forwarded") {
		t.Errorf("at startup: calls %v: %s", ffCalls(home), output)
	}
	// Off: another branch checked out, LOOMATIC_FF_DEFAULT=0, an agent harness shell, no TTY.
	clearStamps(nil)
	gitIn(t, env, clone, "switch", "-q", "-c", "feat/y")
	runTtySession(t, env, home, []string{"cd " + clone})
	gitIn(t, env, clone, "switch", "-q", "main")
	runTtySession(t, env.with("LOOMATIC_FF_DEFAULT=0"), home, []string{"cd " + clone})
	former := env.without("LOOMATIC_FF_DEFAULT")
	runTtySession(t, env.with("CLAUDECODE=1"), home, []string{"cd " + clone})
	runZsh(t, []string{"-lic", "cd " + clone}, env, false, home)
	if calls := ffCalls(home); !slices.Equal(calls, []string{clone, clone}) {
		t.Errorf("off: calls %v", calls)
	}
	// The knob's name before the rename (DOTFILES_FF_DEFAULT=0) no longer switches it off.
	output = runTtySession(t, former.with("DOTFILES_FF_DEFAULT=0"), home, []string{"cd " + clone, waitFF, ""})
	if calls := ffCalls(home); !slices.Equal(calls, []string{clone, clone, clone}) || strings.Contains(output, ffTimedOut) {
		t.Errorf("the former knob: calls %v: %s", calls, output)
	}
	// A failure is told once, until a success clears it.
	gitIn(t, env, clone, "remote", "set-url", "origin", filepath.Join(home, "gone.git"))
	notFail := func(name string) bool { return !strings.Contains(name, "%") || strings.HasSuffix(name, ".fail") }
	var outputs []string
	for range 2 {
		clearStamps(notFail)
		outputs = append(outputs, runTtySession(t, env, home, []string{"cd " + clone, waitFF, ""}))
	}
	if strings.Contains(outputs[0]+outputs[1], ffTimedOut) || strings.Count(outputs[0], "fresh main skipped (fetch failed: ") != 1 ||
		strings.Contains(outputs[1], "fresh main skipped") {
		t.Errorf("the failure: %q", outputs)
	}
	gitIn(t, env, clone, "remote", "set-url", "origin", origin)
	clearStamps(notFail)
	if output = runTtySession(t, env, home, []string{"cd " + clone, waitFF, ""}); strings.Contains(output, ffTimedOut) {
		t.Errorf("after the success: %s", output)
	}
	if fails, _ := filepath.Glob(filepath.Join(stamps, "*.fail")); len(fails) > 0 {
		t.Errorf("a success left %v", fails)
	}
}

func TestClaudeStartsLean(t *testing.T) {
	// Connectors and the Artifact tool are off by default, an exported value wins, claude-full turns both on (the
	// Artifact switch unset) and the easel mod through --settings (#560), and the shell keeps its defaults after it;
	// Chrome is never ours, and CLAUDE_CODE_SEND_FEEDBACK, which Claude Code removed, is never exported (#565).
	zshPath(t)
	home := tempRoot(t)
	env := zshFixture(t, home).without("ENABLE_CLAUDEAI_MCP_SERVERS", "CLAUDE_CODE_ENABLE_CFC", "CLAUDE_CODE_DISABLE_ARTIFACT",
		"CLAUDE_CODE_SEND_FEEDBACK")
	writeFile(t, filepath.Join(home, ".local/bin/claude"), "#!/bin/sh\nprintf 'claude:%s:%s:%s:%s:%s\\n' \"$ENABLE_CLAUDEAI_MCP_SERVERS\" "+
		"\"${CLAUDE_CODE_DISABLE_ARTIFACT-unset}\" \"${CLAUDE_CODE_SEND_FEEDBACK-unset}\" \"${CLAUDE_CODE_ENABLE_CFC-unset}\" \"$*\"\n", 0o755)
	easel := `--settings {"enabledPlugins":{"cc-plugin-easel@builtin":true}}`
	for _, mode := range []string{"-lc", "-ic"} {
		output := runZsh(t, []string{mode, "claude --resume x; claude-full --continue; claude y"}, env, false, home)
		for _, want := range []string{"claude:false:1:unset:unset:--resume x", "claude:true:unset:unset:unset:" + easel + " --continue", "claude:false:1:unset:unset:y"} {
			if !strings.Contains(output, want) {
				t.Errorf("%s: no %q in %q", mode, want, output)
			}
		}
	}
	output := runZsh(t, []string{"-lc", "claude"}, env.with("ENABLE_CLAUDEAI_MCP_SERVERS=true", "CLAUDE_CODE_DISABLE_ARTIFACT=0"), false, home)
	if !strings.Contains(output, "claude:true:0:unset:unset:") {
		t.Errorf("exported values: %q", output)
	}
}

func TestSingleCompinit(t *testing.T) {
	// One compinit per TTY startup, with and without antidote, and completion works: the fpath antidote's bundle
	// extends is in it, and the compdef calls its plugins make before it hold after it.
	zshPath(t)
	home := tempRoot(t)
	env := compinitFixture(t, home, "", "") // an empty antidote.zsh: no `antidote`, so no plugins
	assertCompletion(t, env, home, 1, "")
	runZsh(t, []string{"-ic", "compdef _fixturecmd wt"}, env, false, home)
	if runs := compinitRuns(home); len(runs) != 1 {
		t.Errorf("-ic compinit runs: %v", runs)
	}
	home = tempRoot(t)
	env = compinitFixture(t, home, antidoteStub, "")
	assertCompletion(t, env, home, 1, "plugincmd")
	if output := runTtySession(t, env, home, []string{`print -r -- "plugin:${_comps[plugincomp]}"`}); !strings.Contains(output, "plugin:_plugincomp") {
		t.Errorf("plugin completion: %s", output)
	}
	installed := realAntidote()
	if installed == "" {
		t.Log("real antidote integration skipped: LOOMATIC_TEST_ANTIDOTE names no antidote checkout")
		return
	}
	home = tempRoot(t)
	env = compinitFixture(t, home, "", installed)
	// The first startup bundles ~/.zsh_plugins.txt into the static ~/.zsh_plugins.zsh; later ones source it.
	for range 2 {
		assertCompletion(t, env, home, 1, "gfixture")
	}
	if !exists(filepath.Join(home, ".zsh_plugins.zsh")) {
		t.Error("no static bundle")
	}
	if output := runTtySession(t, env, home, []string{`print -r -- "pip:${_comps[pipfixture]}"`}); !strings.Contains(output, "pip:_pipfixture") {
		t.Errorf("pip completion: %s", output)
	}
	cache := home + "/antidote-home/github.com/ohmyzsh/ohmyzsh/cache/"
	if log := lines(readFile(t, filepath.Join(home, "plugin-log"))); len(log) < 2 || !slices.Equal(log[:2], []string{"omz-lib:" + cache, "p10k"}) {
		t.Errorf("plugin log %v", log)
	}
}

func TestAntidotePlugins(t *testing.T) {
	// A TTY shell loads ~/.zsh_plugins.txt through antidote, which lists the kept plugins only, in antigen's former
	// order, with the oh-my-zsh variables antigen set; no dead prompt leftovers.
	plugins := repoPath(t, "dotfiles/zsh/.zsh_plugins.txt")
	if !exists(plugins) {
		t.Fatal("dotfiles/zsh/.zsh_plugins.txt lists the plugins")
	}
	var listed []string
	for _, line := range strings.Split(readFile(t, plugins), "\n") {
		if entry, _, _ := strings.Cut(line, "#"); strings.TrimSpace(entry) != "" {
			listed = append(listed, strings.TrimSpace(entry))
		}
	}
	want := []string{"ohmyzsh/ohmyzsh path:lib", "ohmyzsh/ohmyzsh path:plugins/git", "ohmyzsh/ohmyzsh path:plugins/pip",
		"ohmyzsh/ohmyzsh path:plugins/command-not-found", "ohmyzsh/ohmyzsh path:plugins/wd",
		"zsh-users/zsh-syntax-highlighting", "zsh-users/zsh-completions", "romkatv/powerlevel10k"}
	if !slices.Equal(listed, want) {
		t.Errorf("plugins %v", listed)
	}
	zshPath(t)
	home := tempRoot(t)
	env := zshFixture(t, home)
	writeFile(t, filepath.Join(home, ".antidote/antidote.zsh"),
		"antidote() { print -r -- \"$*\" >> \"$HOME/antidote-calls\"; [[ $1 == home ]] && REPLY=\"$HOME/ah\"; }\n", 0o644)
	output := runZsh(t, []string{"-ic", `print -r -- "omz:$ZSH:$ZSH_CACHE_DIR"`}, env, true, home)
	calls := filepath.Join(home, "antidote-calls")
	if got := lines(readFile(t, calls)); !slices.Equal(got, []string{"home", "load " + home + "/.zsh_plugins.txt"}) {
		t.Errorf("antidote calls %v", got)
	}
	omz := home + "/ah/github.com/ohmyzsh/ohmyzsh"
	if !strings.Contains(output, "omz:"+omz+":"+omz+"/cache/") {
		t.Errorf("oh-my-zsh variables: %q", output)
	}
	// No TTY, or no plugin list: antidote is never asked.
	_ = os.Remove(calls)
	runZsh(t, []string{"-ic", "true"}, env, false, home)
	_ = os.Remove(filepath.Join(home, ".zsh_plugins.txt"))
	runZsh(t, []string{"-ic", "true"}, env, true, home)
	if exists(calls) {
		t.Errorf("antidote asked: %s", readFile(t, calls))
	}
	if regexp.MustCompile(`(?m)^\s*#.*(SPACESHIP_|antigen (bundle|theme))`).MatchString(readFile(t, repoPath(t, "dotfiles/zsh/.zshrc"))) {
		t.Error("dead commented prompt lines")
	}
}

func TestAntidoteFromTheMiseLinkFirstElseThePinnedCheckout(t *testing.T) {
	// #262: a TTY shell sources ~/.local/share/antidote/antidote.zsh (the installer's link to mise's install) when it
	// is readable, else ~/.antidote/antidote.zsh (the pinned checkout); never both, and mise never runs to find it.
	zshPath(t)
	home := tempRoot(t)
	env := zshFixture(t, home)
	install := filepath.Join(home, ".local/share/mise/installs/http-antidote/2.4.0")
	writeFile(t, filepath.Join(install, "antidote.zsh"), "print -r -- mise >> \"$HOME/antidote-sourced\"\n"+
		"antidote() { [[ $1 == home ]] && REPLY=\"$HOME/ah\"; }\n", 0o644)
	link, sourced, calls := filepath.Join(home, ".local/share/antidote"), filepath.Join(home, "antidote-sourced"), filepath.Join(home, "mise-calls")
	// A mise on PATH that records any call: the startup must not run it to find antidote.
	writeFile(t, filepath.Join(home, "fake-mise/mise"), "#!/bin/sh\nprintf \"%s\\n\" \"$*\" >> \""+calls+"\"\n", 0o755)
	env["PATH"] = filepath.Join(home, "fake-mise") + string(os.PathListSeparator) + env["PATH"]
	checkoutScript := filepath.Join(home, ".antidote/antidote.zsh")
	for _, check := range []struct {
		name, linked string // linked: "yes", "dangling" or ""
		checkout     bool
		expected     []string
	}{{"both", "yes", true, []string{"mise"}}, {"the link only", "yes", false, []string{"mise"}},
		{"the checkout only", "", true, []string{"checkout"}}, {"a dangling link", "dangling", true, []string{"checkout"}},
		{"neither", "", false, nil}} {
		_ = os.Remove(sourced)
		_ = os.Remove(link)
		switch check.linked {
		case "yes":
			_ = os.Symlink(install, link)
		case "dangling":
			_ = os.Symlink(filepath.Join(home, "gone"), link)
		}
		if check.checkout {
			writeFile(t, checkoutScript, "print -r -- checkout >> \"$HOME/antidote-sourced\"\n"+
				"antidote() { [[ $1 == home ]] && REPLY=\"$HOME/ah\"; }\n", 0o644)
		} else {
			_ = os.Remove(checkoutScript)
		}
		output := runZsh(t, []string{"-ic", "true"}, env, true, home)
		data, _ := os.ReadFile(sourced)
		if found := lines(string(data)); !slices.Equal(found, check.expected) {
			t.Errorf("%s: sourced %v: %s", check.name, found, output)
		}
	}
	// No TTY: neither is sourced.
	_ = os.Remove(sourced)
	_ = os.Symlink(install, link)
	runZsh(t, []string{"-ic", "true"}, env, false, home)
	if exists(sourced) || exists(calls) {
		t.Error("sourced without a TTY, or mise ran")
	}
}

func TestEnvZshDropsUnusedTools(t *testing.T) {
	// No Java 8 java_home subshell, RVM path, Alacritty TERMINAL, orphaned codext note or tmux plugin config;
	// ANDROID_HOME stays.
	envZsh := readFile(t, repoPath(t, "dotfiles/zsh/.config/zsh/env.zsh"))
	for _, gone := range []string{"java_home", ".rvm/bin", "alacritty", "codext", "ZSH_TMUX_CONFIG", ".tmux.conf"} {
		if strings.Contains(envZsh, gone) {
			t.Errorf("env.zsh names %s", gone)
		}
	}
	if !strings.Contains(envZsh, `export ANDROID_HOME="$HOME/Library/Android/sdk"`) {
		t.Error("ANDROID_HOME is gone")
	}
}

// bareZshEnv is the caller's environment without the agent markers, HOME and ZDOTDIR the home (the managed .zshenv
// only, no fixture).
func bareZshEnv(t *testing.T, home string) zshEnv {
	return callerEnv(t).without(agentMarkers...).with("HOME="+home, "ZDOTDIR="+home)
}

func TestRustupKegPrecedesCargoBin(t *testing.T) {
	zshPath(t)
	home := tempRoot(t)
	writeFile(t, filepath.Join(home, ".zshenv"), readFile(t, repoPath(t, "dotfiles/zsh/.zshenv")), 0o644)
	cargoBin, keg := filepath.Join(home, ".cargo/bin"), filepath.Join(home, "brew/opt/rustup/bin")
	writeFile(t, filepath.Join(home, ".cargo/env"), "export PATH=\"$HOME/.cargo/bin:$PATH\"\n", 0o644)
	for _, directory := range []string{cargoBin, keg} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	env := bareZshEnv(t, home).with("HOMEBREW_PREFIX=" + filepath.Join(home, "brew"))
	for _, mode := range []string{"-c", "-lc"} {
		entries := lines(runZsh(t, []string{mode, "print -rl -- $path"}, env, false, home))
		at, cargo := slices.Index(entries, keg), slices.Index(entries, cargoBin)
		if at < 0 || cargo < 0 || at > cargo || countOf(entries, keg) != 1 {
			t.Errorf("%s: %v", mode, entries)
		}
	}
}

func countOf(entries []string, entry string) int {
	count := 0
	for _, item := range entries {
		if item == entry {
			count++
		}
	}
	return count
}

func TestLocalBinWinsOverSystemAndHomebrewCopiesOfAnInheritedPath(t *testing.T) {
	// mise links the pinned tools into ~/.local/bin (#249) while a Homebrew or distro copy may stay: a login or
	// interactive shell puts ~/.local/bin just ahead of the first system or Homebrew directory, whether the inherited
	// PATH has it behind them or lacks it, and the entries the caller had in front of them stay in front, also after
	// macOS's path_helper and `brew shellenv`.
	zshPath(t)
	home := tempRoot(t)
	env := zshFixture(t, home)
	writeFile(t, filepath.Join(home, ".zshenv"), readFile(t, repoPath(t, "dotfiles/zsh/.zshenv"))+readFile(t, filepath.Join(home, ".zshenv")), 0o644)
	localBin, shims, brewBin, venv, gate := filepath.Join(home, ".local/bin"), filepath.Join(home, "shims"),
		filepath.Join(home, "brew/bin"), filepath.Join(home, "venv"), filepath.Join(home, "gate")
	for _, directory := range []string{shims, brewBin, venv, gate} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// gate stands for the caller's own directory before the system ones (the Python's gate python3 directory).
	system := append(slices.Clone(gokit.SystemDirs), gokit.SbinDirs...)
	env["HOMEBREW_PREFIX"] = filepath.Join(home, "brew")
	modes := []string{"-lc", "-lic", "-ic"}
	entriesFor := func(inherited []string, mode string) ([]string, int) {
		env["PATH"] = strings.Join(inherited, string(os.PathListSeparator))
		entries := lines(runZsh(t, []string{mode, "print -rl -- $path"}, env, false, home))
		if slices.Contains(entries, "") || countOf(entries, localBin) != 1 {
			t.Fatalf("%s: %v", mode, entries)
		}
		at := slices.Index(entries, localBin)
		for _, entry := range append([]string{brewBin}, system...) {
			if index := slices.Index(entries, entry); index >= 0 && index < at {
				t.Errorf("%s: %s before ~/.local/bin: %v", mode, entry, entries)
			}
		}
		return entries, at
	}
	// Behind the system directories, with the caller's shims in front.
	for _, mode := range modes {
		entries, at := entriesFor(slices.Concat([]string{shims, brewBin, gate}, system, []string{localBin}), mode)
		if slices.Index(entries, shims) > at {
			t.Errorf("%s: shims after ~/.local/bin: %v", mode, entries)
		}
	}
	// Behind them, nothing of the caller's in front: it goes first among the inherited entries.
	for _, first := range []string{brewBin, "/usr/bin"} {
		inherited := []string{first}
		for _, entry := range slices.Concat([]string{brewBin, gate}, system) {
			if entry != first {
				inherited = append(inherited, entry)
			}
		}
		inherited = append(inherited, localBin)
		for _, mode := range modes {
			entries, at := entriesFor(inherited, mode)
			for _, entry := range entries[:at] {
				if slices.Contains(inherited, entry) {
					t.Errorf("%s %s: %s before ~/.local/bin: %v", mode, first, entry, entries)
				}
			}
		}
	}
	// Absent, with a caller's entry in front of the system directories: it stays in front.
	for _, mode := range modes {
		entries, at := entriesFor(slices.Concat([]string{venv, gate}, system), mode)
		if !(slices.Index(entries, venv) < slices.Index(entries, gate) && slices.Index(entries, gate) < at) {
			t.Errorf("%s: %v", mode, entries)
		}
	}
	// Absent, on a system PATH (a plain login on a fresh terminal): ahead of every system directory.
	for _, mode := range modes {
		entries, at := entriesFor(system, mode)
		for _, entry := range entries[:at] {
			if slices.Contains(system, entry) {
				t.Errorf("%s: %s before ~/.local/bin: %v", mode, entry, entries)
			}
		}
	}
}

func TestRemoteCommandFindsLocalBinWithoutReordering(t *testing.T) {
	// `ssh host cmd` runs `zsh -c` on sshd's system PATH and reads only ~/.zshenv.
	zshPath(t)
	home := tempRoot(t)
	writeFile(t, filepath.Join(home, ".zshenv"), readFile(t, repoPath(t, "dotfiles/zsh/.zshenv")), 0o644)
	localBin := filepath.Join(home, ".local/bin")
	if err := os.MkdirAll(localBin, 0o755); err != nil {
		t.Fatal(err)
	}
	env := bareZshEnv(t, home).with("PATH=" + gokit.SystemPathSbin())
	entries := lines(runZsh(t, []string{"-c", "print -rl -- $path"}, env, false, home))
	if countOf(entries, localBin) != 1 || entries[len(entries)-1] != localBin {
		t.Errorf("appended after the system directories: %v", entries)
	}
	// A PATH that already has it (a lane's guard shims first) keeps its order and gets no second copy.
	shims := filepath.Join(home, "shims")
	env["PATH"] = gokit.SystemPath(shims, localBin)
	entries = lines(runZsh(t, []string{"-c", "print -rl -- $path"}, env, false, home))
	if !(slices.Index(entries, shims) < slices.Index(entries, localBin) && slices.Index(entries, localBin) < len(entries)-1) || countOf(entries, localBin) != 1 {
		t.Errorf("an inherited ~/.local/bin: %v", entries)
	}
	// Interactive and login shells leave it to env.zsh (absent here): .zshenv adds nothing beyond what the
	// system's own startup files do (compared with the same shell started without this .zshenv).
	env["PATH"] = gokit.SystemPath()
	bare := filepath.Join(home, "bare")
	if err := os.Mkdir(bare, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"-ic", "-lc"} {
		ours := lines(runZsh(t, []string{mode, "print -rl -- $path"}, env, false, home))
		system := lines(runZsh(t, []string{mode, "print -rl -- $path"}, env.with("ZDOTDIR="+bare), false, home))
		if countOf(ours, localBin) != countOf(system, localBin) {
			t.Errorf("%s: %v, without .zshenv %v", mode, ours, system)
		}
	}
}
