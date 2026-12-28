package syncmain

// test_sync_entry.py: the installer's entry point. The Go binary needs no Python or uv: it installs, previews,
// renders the contracts and verifies on a PATH of git, sh and env alone; the post-merge command (here the binary's
// `install --yes --skip-dependency-install`, the command PR B puts in [post_merge]) syncs the recorded selection from
// a noninteractive `zsh -f -c` with fakes of the package tools first on PATH, and none of them runs. The Python-only
// parts (sync.py on the standard library with -I -S, the probes loaded under another name, the refusal on a 3.9
// python3) have no Go counterpart: the binary carries its probes and runs on no interpreter.

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/checks"
	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/verify"
)

const (
	recordedPython = ".local/lib/loomatic/python3"
	installRecord  = ".local/state/loomatic/installed.json"
	pinnedPython   = ".local/share/loomatic/python"
	fakeTool       = "#!/bin/sh\nprintf '%s\\n' \"{name} $*\" >> '{calls}'\nexit 0\n"
	fakeGit        = "#!/bin/sh\nfor arg in \"$@\"; do\n  if [ \"$arg\" = clone ]; then printf '%s\\n' \"git $*\" >> '{calls}'; exit 0; fi\ndone\nexec '{real}' \"$@\"\n"
)

// packageTools are the tools a configuration-only sync must never run: each fake records its call (git only a clone).
var packageTools = []string{"uv", "brew", "mise", "npm", "curl", "sudo", "pacman"}

func toolPath(t *testing.T, directory string, tools ...string) string {
	t.Helper()
	if err := os.MkdirAll(directory, 0o777); err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		found, err := exec.LookPath(tool)
		if err != nil {
			t.Fatalf("%s is not on PATH: these tests need it", tool)
		}
		if err := os.Symlink(found, filepath.Join(directory, tool)); err != nil {
			t.Fatal(err)
		}
	}
	return directory
}

func fakePackageTools(t *testing.T, directory, calls string) string {
	os.MkdirAll(directory, 0o777)
	for _, name := range packageTools {
		text := strings.ReplaceAll(strings.ReplaceAll(fakeTool, "{name}", name), "{calls}", calls)
		if err := os.WriteFile(filepath.Join(directory, name), []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal("git is not on PATH: these tests need it")
	}
	real, _ := filepath.EvalSymlinks(git)
	text := strings.ReplaceAll(strings.ReplaceAll(fakeGit, "{calls}", calls), "{real}", real)
	if err := os.WriteFile(filepath.Join(directory, "git"), []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
	return directory
}

// entryEnv is the environment of a run: the home, the PATH, mise's directories under the home, the agent setups off.
func entryEnv(home, path string, extra ...string) []string {
	return append([]string{"HOME=" + home, "PATH=" + path, "LANG=C.UTF-8", "PYTHONDONTWRITEBYTECODE=1",
		"MISE_DATA_DIR=" + filepath.Join(home, ".local/share/mise"), "MISE_CACHE_DIR=" + filepath.Join(home, ".cache/mise"),
		"MISE_STATE_DIR=" + filepath.Join(home, ".local/state/mise"), "MISE_CONFIG_DIR=" + filepath.Join(home, ".config/mise"),
		"LOOMATIC_REX_AGENT_SETUP=0", "LOOMATIC_HERDR_AGENT_SETUP=0"}, extra...)
}

var noNetwork = []string{"http_proxy=http://127.0.0.1:9", "https_proxy=http://127.0.0.1:9", "HTTP_PROXY=http://127.0.0.1:9",
	"HTTPS_PROXY=http://127.0.0.1:9", "all_proxy=http://127.0.0.1:9", "ALL_PROXY=http://127.0.0.1:9"}

type entryFixture struct {
	repo, base, home, path string
}

func newEntryFixture(t *testing.T) *entryFixture {
	raw, err := os.MkdirTemp("", "sync-entry-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(raw) })
	base, _ := filepath.EvalSymlinks(raw)
	f := &entryFixture{fixtureRepo(t), base, filepath.Join(base, "home"), ""}
	os.Mkdir(f.home, 0o777)
	// git, as on any machine; no uv and no python3.
	f.path = toolPath(t, filepath.Join(base, "bin"), "git", "sh", "env")
	return f
}

func (f *entryFixture) sync(t *testing.T, args ...string) syncResult {
	return runSync(t, f.repo, entryEnv(f.home, f.path), args...)
}

// shell runs command under `zsh -f -c` in the checkout, with the installer's test entry (self) reachable.
func (f *entryFixture) shell(t *testing.T, home, path, command string) syncResult {
	t.Helper()
	self, _ := os.Executable()
	run := exec.Command("zsh", "-f", "-c", strings.ReplaceAll(command, "{self}", "'"+self+"'"))
	run.Dir = f.repo
	run.Env = append(entryEnv(home, path, noNetwork...), reexec+"=1", "LOOMATIC_REPO="+f.repo)
	var stdout, stderr bytes.Buffer
	run.Stdout, run.Stderr = &stdout, &stderr
	err := run.Run()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return syncResult{code, stdout.String(), stderr.String()}
}

func TestSyncInstallsWithoutPythonOrUv(t *testing.T) {
	f := newEntryFixture(t)
	done := f.sync(t, "install", "--yes", "--skip-dependency-install", "--components", "git", "--home", f.home)
	if done.code != 0 {
		t.Fatalf("exit %d: %s%s", done.code, done.stdout, done.stderr)
	}
	for _, relative := range []string{".gitconfig", ".local/bin/agent-aware-ssh-sign"} {
		if _, err := os.Stat(filepath.Join(f.home, relative)); err != nil {
			t.Fatal(err)
		}
	}
	record := readRecord(t, f.home)
	components, _ := py.StringList(record.Value("components"))
	if !slices.Equal(components, []string{"git"}) || !py.Equal(record.Value("repo"), f.repo) {
		t.Fatal(py.Repr(record))
	}
}

func readRecord(t *testing.T, home string) *py.Object {
	data, err := os.ReadFile(filepath.Join(home, installRecord))
	if err != nil {
		t.Fatal(err)
	}
	value, err := py.Loads(string(data))
	if err != nil {
		t.Fatal(err)
	}
	return py.Dict(value)
}

func TestSyncPreviewsAndRendersTheContracts(t *testing.T) {
	f := newEntryFixture(t)
	preview := f.sync(t, "preview", "--components", "git", "--format", "json")
	var decoded any
	if preview.code != 0 || json.Unmarshal([]byte(preview.stdout), &decoded) != nil || !strings.Contains(preview.stdout, "git") {
		t.Fatalf("exit %d: %s", preview.code, preview.stderr)
	}
	if _, err := os.Stat(filepath.Join(f.home, installRecord)); err == nil {
		t.Fatal("a preview wrote an install record")
	}
	if checked := f.sync(t, "render-contracts"); checked.code != 0 {
		t.Fatal(checked.stderr)
	}
	printed := f.sync(t, "render-contracts", "--print", "claude")
	want, _ := os.ReadFile(filepath.Join(f.repo, "dotfiles/claude/.claude/CLAUDE.md"))
	if printed.code != 0 || printed.stdout != string(want) {
		t.Fatalf("exit %d: %s", printed.code, printed.stderr)
	}
}

func TestSyncVerifyRunsTheRuntimeProbesWithoutPython(t *testing.T) {
	f := newEntryFixture(t)
	verify := f.sync(t, "verify")
	lines := strings.Split(strings.TrimRight(verify.stdout, "\n"), "\n")
	if verify.code != 0 || lines[len(lines)-1] != "[verify] passed (runtime checks passed: none; skipped (not passing): "+
		"pi, claude, worktrunk, herdr, antigravity, rex)" {
		t.Fatalf("exit %d: %s%s", verify.code, verify.stdout, verify.stderr)
	}
	unknown := f.sync(t, "verify", "--changed", "no-such-ref-for-verify")
	if unknown.code != 2 || !strings.Contains(unknown.stderr, "cannot list the changes since no-such-ref-for-verify") {
		t.Fatalf("exit %d: %s%s", unknown.code, unknown.stdout, unknown.stderr)
	}
}

// The Go counterpart of test_the_runtime_probes_reach_the_engine_on_a_bare_interpreter: every probe of Loomatic's
// own is in the binary (`check <name>`, #311: installer/checks keeps only the Node probes), each live probe verify
// dispatches among them (the Codex diagnostics included: no probe runs a Python), and an unknown name exits 2.
func TestTheRuntimeProbesAreInTheBinary(t *testing.T) {
	f := newEntryFixture(t)
	scripts, _ := filepath.Glob(filepath.Join(f.repo, "installer/checks/*.py"))
	if len(scripts) > 0 {
		t.Fatalf("Python probes left: %v", scripts)
	}
	for _, name := range []string{"check_claude_runtime.py", "check_rex_runtime.py", "check_worktrunk_runtime.py",
		"check_antigravity_runtime.py", "check_herdr_runtime.py", "check_agent_shell_tools.py",
		"check_browser_runtime.py"} {
		if !slices.Contains(checks.Names(), name) {
			t.Errorf("%s is not in the binary", name)
		}
	}
	for _, live := range verify.Live {
		for _, probe := range live.Probes {
			if !slices.Contains(checks.Names(), probe[0]) {
				t.Errorf("live probe %s is not in the binary", probe[0])
			}
		}
	}
	if unknown := f.sync(t, "check", "check_no_such_probe.py"); unknown.code != 2 ||
		!strings.Contains(unknown.stderr, "unknown probe 'check_no_such_probe.py'") {
		t.Fatalf("exit %d: %s", unknown.code, unknown.stderr)
	}
}

// upgradedHome is a home an earlier Loomatic installed, its package artifacts missing: a pinned selection, a
// remembered overlay whose [selection] still names retired dependency names, installed opt-ins and the hooks' Python
// recorded (here a link to a fake that no run of the binary needs). It returns the install record.
func upgradedHome(t *testing.T, repo, home, overlay, python string) *py.Object {
	write := func(path, text string) {
		os.MkdirAll(filepath.Dir(path), 0o777)
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(overlay, "loomatic-overlay.toml"), "format = 1\n[files]\n\"~/.gitconfig.local\" = \"gitconfig.local\"\n"+
		"[selection]\ndependencies = [\"kubernetes-azure\", \"kubectl\", \"lsp\", \"lsp-go\", \"lsp-rust\", \"full\", \"pandoc\", "+
		"\"act\", \"psql\", \"redis-cli\", \"hadolint\", \"ty\", \"bash\", \"tfswitch\", \"1password-cli\", \"dive\", \"codex-cli\", "+
		"\"herdr\", \"herdr-core\", \"neovim\", \"ruff\", \"agent-checks\", \"uv\"]\n")
	write(filepath.Join(overlay, "gitconfig.local"), "[user]\n\tname = Overlay Fixture\n")
	strs := func(items ...string) []any {
		out := []any{}
		for _, item := range items {
			out = append(out, item)
		}
		return out
	}
	record := py.NewObject("format", int64(1), "repo", repo,
		"components", strs("antigravity", "claude", "codex", "git", "herdr", "herdr-app", "kubernetes-azure", "lazydocker",
			"lsp-extra", "nvim", "pi", "posting", "rex", "semgrep", "ssh", "toolkit", "zsh"),
		"dependencies", strs("actionlint", "antigravity-cli", "argocd", "ast-grep", "az-log-analytics", "azure-cli",
			"c-compiler", "claude-code", "codex-cli", "fd", "fzf", "gh", "git", "glab", "helm", "herdr", "jq", "k9s", "kubectl",
			"kubelogin", "lsp-go", "lsp-rust", "lsp-web", "neovim", "rex", "ripgrep", "ruff", "semgrep", "shellcheck", "shfmt",
			"stern", "stylua", "timeout", "tree-sitter", "uv", "yamllint", "yq", "zsh"),
		"pinned_components", strs("zsh", "git", "pi", "claude", "codex", "antigravity", "herdr", "rex"),
		"overlay", py.NewObject("path", overlay))
	write(filepath.Join(home, installRecord), py.MustDumps(record, py.DumpOptions{}))
	for _, name := range []string{"ssh", "semgrep", "posting", "lazydocker", "kubernetes-azure", "nvim", "lsp-extra", "toolkit",
		"herdr-app"} {
		write(filepath.Join(home, ".local/state/loomatic", name+".installed"), name+" installed by loomatic bootstrap\n")
	}
	os.MkdirAll(filepath.Join(home, ".local/lib/loomatic"), 0o777)
	if err := os.Symlink(python, filepath.Join(home, recordedPython)); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(home, ".gitconfig"), "[user]\n\tname = Before The Sync\n")
	return record
}

func TestThePostMergeCommandSyncsTheRecordedSelectionWithNoPackageEffect(t *testing.T) {
	f := newEntryFixture(t)
	if _, err := exec.LookPath("zsh"); err != nil {
		t.Skip("zsh is not on PATH")
	}
	calls := filepath.Join(f.base, "calls.log")
	old := toolPath(t, filepath.Join(f.base, "old-bin"), "zsh", "sh", "env")
	path := fakePackageTools(t, filepath.Join(f.base, "fakes"), calls) + ":" + old
	// The recorded hooks' Python: a link the Go installer keeps as it is (no python3 3.11+ on this PATH).
	python := filepath.Join(f.base, "recorded-python3")
	os.WriteFile(python, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	home := filepath.Join(f.base, "home-policy")
	os.Mkdir(home, 0o777)
	record := upgradedHome(t, f.repo, home, filepath.Join(f.base, "overlay-policy"), python)
	// An upgraded home has the pinned Go its components' Go commands build with (agent-shell's go key since the Go
	// port's stage 0; herdr, rex, worktrunk and the toolbelt build theirs since #308), stood in for.
	if _, err := fixture.ProvideFakeGo(home, f.repo); err != nil {
		t.Fatal(err)
	}
	postMerge := "{self} install --yes --skip-dependency-install"
	done := f.shell(t, home, path, postMerge)
	output := done.stdout + done.stderr
	tail := func(text string) string { return text[max(0, len(text)-4000):] }
	if done.code != 0 {
		t.Fatalf("exit %d: %s", done.code, tail(output))
	}
	if made, _ := os.ReadFile(calls); len(made) > 0 {
		t.Fatalf("a package tool ran: %s", made)
	}
	same := func(relative, source string) {
		t.Helper()
		got, _ := os.ReadFile(filepath.Join(home, relative))
		want, _ := os.ReadFile(filepath.Join(f.repo, source))
		if !bytes.Equal(got, want) {
			t.Fatalf("%s differs", relative)
		}
	}
	same(".gitconfig", "dotfiles/git/.gitconfig")
	same(".zshrc", "dotfiles/zsh/.zshrc")
	same(".ssh/config", "dotfiles/ssh/.ssh/config")
	exists := func(relative string) bool { _, err := os.Stat(filepath.Join(home, relative)); return err == nil }
	lexists := func(relative string) bool { _, err := os.Lstat(filepath.Join(home, relative)); return err == nil }
	for _, relative := range []string{".pi/agent/AGENTS.md", ".pi/agent/skills/semgrep/SKILL.md", ".config/posting/config.yaml",
		".config/nvim/init.lua", ".config/herdr/config.toml", ".local/state/loomatic/herdr-app.installed",
		".claude/settings.json", ".codex/config.toml", ".gemini/GEMINI.md"} {
		if !exists(relative) {
			t.Fatalf("%s missing: %s", relative, tail(output))
		}
	}
	local, _ := os.ReadFile(filepath.Join(home, ".gitconfig.local"))
	if !strings.Contains(string(local), "Overlay Fixture") {
		t.Fatal("the overlay's file was not installed")
	}
	backups := 0
	_ = filepath.WalkDir(filepath.Join(home, ".local/state/loomatic/backups"), func(item string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Name() == ".gitconfig" && entry.Type().IsRegular() {
			if data, _ := os.ReadFile(item); strings.Contains(string(data), "Before The Sync") {
				backups++
			}
		}
		return nil
	})
	if backups != 1 {
		t.Fatalf("backups %d: %s", backups, tail(output))
	}
	// No package effect: no pinned CPython, no antidote, no Pi package dependencies; the recorded Python kept.
	if exists(pinnedPython) || exists(".antidote") {
		t.Fatal("a package effect ran")
	}
	_ = filepath.WalkDir(filepath.Join(home, ".pi"), func(item string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Name() == "node_modules" {
			t.Fatalf("node_modules: %s", item)
		}
		return nil
	})
	if target, _ := os.Readlink(filepath.Join(home, recordedPython)); target != python {
		t.Fatalf("the recorded Python changed: %s", target)
	}
	kept := readRecord(t, home)
	for _, key := range []string{"pinned_components", "overlay"} {
		if !py.Equal(kept.Value(key), record.Value(key)) {
			t.Fatalf("%s: %s", key, py.Repr(kept.Value(key)))
		}
	}
	components, _ := py.StringList(record.Value("components"))
	components = append(components, "agent-shell")
	slices.Sort(components)
	if got, _ := py.StringList(kept.Value("components")); !slices.Equal(got, components) || kept.Has("dependencies") {
		t.Fatalf("record %s", py.Repr(kept))
	}
	var installed string
	for _, line := range strings.Split(done.stdout, "\n") {
		if strings.Contains(line, "Installed opt-in components") {
			installed = line
			break
		}
	}
	if !strings.Contains(installed, " agent-shell,") {
		t.Fatalf("installed %q", installed)
	}
	deprecated := func(former string) int {
		return strings.Count(done.stderr, "[bootstrap] Deprecated: overlay: [selection] dependencies: '"+former+"' is no longer a dependency")
	}
	for _, former := range []string{"kubernetes-azure", "kubectl", "lsp", "lsp-go", "lsp-rust", "herdr"} {
		if deprecated(former) != 1 {
			t.Fatalf("%s: %s", former, done.stderr)
		}
	}
	for _, text := range []string{"'lsp-rust' is no longer a dependency: it is a documented manual step",
		"'herdr-core' is no longer a dependency: it is a documented manual step",
		"'codex-cli' is no longer a dependency: the package lists install it with the component codex"} {
		if !strings.Contains(done.stderr, text) {
			t.Fatalf("missing %q", text)
		}
	}
	for _, former := range []string{"agent-checks", "uv"} {
		if !strings.Contains(done.stderr, "[bootstrap] Deprecated: overlay: [selection] dependencies: '"+former+
			"' is no longer a dependency: the package lists install it with the component agent-shell") {
			t.Fatalf("missing %s", former)
		}
	}
	for _, former := range []string{"neovim", "ruff"} {
		if !strings.Contains(done.stderr, "[bootstrap] Deprecated: overlay: [selection] dependencies: '"+former+
			"' is no longer a dependency: the package lists install it with the component nvim") {
			t.Fatalf("missing %s", former)
		}
	}
	retired := 0
	for _, line := range strings.Split(done.stderr, "\n") {
		if strings.HasPrefix(line, "[bootstrap] Deprecated: ") {
			retired++
		}
	}
	if retired != 23 {
		t.Fatalf("deprecations %d: %s", retired, done.stderr)
	}
	// The home has kubernetes-azure: the post-merge sync seeds kdash's theme (#610), and installs nothing.
	kdash := ".config/kdash/config.yaml"
	if runtime.GOOS == "darwin" {
		kdash = "Library/Application Support/kdash/config.yaml"
	}
	theme, _ := os.ReadFile(filepath.Join(f.repo, "dotfiles/kdash/.config/kdash/config.yaml"))
	if got, err := os.ReadFile(filepath.Join(home, kdash)); err != nil || len(theme) == 0 || !bytes.Equal(got, theme) ||
		!strings.Contains(done.stdout, "[bootstrap] kubernetes-azure syncs only kdash's theme where kdash has no config; "+
			"its packages are skipped on a configuration-only run") {
		t.Fatalf("kubernetes-azure: ~/%s %v", kdash, err)
	}
	for _, name := range []string{"herdr", "herdr-core", "hc"} {
		if lexists(".local/bin/" + name) {
			t.Fatalf("~/.local/bin/%s", name)
		}
	}
	rex := filepath.Join(home, ".local/bin/rex")
	if runtime.GOOS == "darwin" {
		info, err := os.Lstat(rex)
		shim, _ := os.ReadFile(filepath.Join(f.repo, "tools/helpers/bin/rex"))
		got, _ := os.ReadFile(rex)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !bytes.Equal(got, shim) {
			t.Fatal("the rex shim")
		}
	} else if lexists(".local/bin/rex") {
		t.Fatal("~/.local/bin/rex on Linux")
	}
	for _, text := range []string{"Rex agent setup skipped: LOOMATIC_REX_AGENT_SETUP=0", "Herdr agent setup skipped: LOOMATIC_HERDR_AGENT_SETUP=0"} {
		if !strings.Contains(done.stdout, text) {
			t.Fatalf("missing %q", text)
		}
	}
	if got, _ := py.StringList(kept.Value("components")); !slices.Contains(got, "herdr-app") {
		t.Fatal("herdr-app")
	}
	var skipped []string
	for _, line := range strings.Split(done.stdout, "\n") {
		if strings.HasPrefix(line, "[bootstrap] Configuration only: ") {
			skipped = append(skipped, line)
		}
	}
	for _, effect := range []string{"dependency installation", "npm ci", "package lists"} {
		var named []string
		for _, line := range skipped {
			if strings.Contains(line, effect) {
				named = append(named, line)
			}
		}
		if len(named) != 1 || !strings.Contains(named[0], "installer/sync ") {
			t.Fatalf("%s: %q", effect, skipped)
		}
	}
	if len(skipped) != 3 {
		t.Fatalf("skipped %q", skipped)
	}
	assertAntidoteFromMise(t, done.stdout)
	lists := ""
	for _, line := range skipped {
		if strings.Contains(line, "package lists") {
			lists = line
		}
	}
	if !strings.Contains(strings.Join(strings.Split(done.stdout, "\n"), ""), "aqua:Azure/kubelogin") {
		t.Fatal("kubelogin")
	}
	for _, entry := range []string{"npm:basedpyright", "github:tamasfe/taplo", "go:golang.org/x/tools/gopls", "marksman",
		"github:herdrdev/herdr", "aqua:anthropics/claude-code", "aqua:openai/codex", "http:antigravity-cli", "node",
		"npm:@earendil-works/pi-coding-agent", "aqua:max-sixty/worktrunk"} {
		if !strings.Contains(lists, entry) {
			t.Fatalf("%s missing from %s", entry, lists)
		}
	}
	for _, entry := range []string{"aqua:koalaman/shellcheck", "yamllint", "semgrep", "aqua:astral-sh/uv"} {
		if !strings.Contains(lists, " "+entry) {
			t.Fatalf("%s missing", entry)
		}
	}
	for _, entry := range []string{"git", "zsh", "aqua:neovim/neovim", "aqua:tree-sitter/tree-sitter", "ruff"} {
		if !strings.Contains(lists, " "+entry+",") {
			t.Fatalf("%s missing", entry)
		}
	}
	if strings.Contains(lists, "http:rex") != (runtime.GOOS == "linux") {
		t.Fatal("http:rex")
	}
	platformOnly := [2]string{"base-devel", "gnu-tar"}
	if runtime.GOOS == "darwin" {
		platformOnly = [2]string{"gnu-tar", "base-devel"}
	}
	if !strings.Contains(lists, " "+platformOnly[0]+",") || strings.Contains(lists, " "+platformOnly[1]+",") {
		t.Fatalf("platform entries: %s", lists)
	}

	// An explicit install on the same home still runs the package effects: the package lists' first (the fake mise
	// links nothing, which stops the run there), and with a smaller selection antidote's mise key; never a CPython
	// (the managed CPython retired, #311).
	os.Remove(calls)
	explicit := f.shell(t, home, path, "{self} install --yes")
	made := func() string { data, _ := os.ReadFile(calls); return string(data) }
	if explicit.code == 0 || strings.Contains(explicit.stdout, "Configuration only:") {
		t.Fatalf("exit %d: %s", explicit.code, tail(explicit.stdout+explicit.stderr))
	}
	var mise []string
	for _, line := range strings.Split(made(), "\n") {
		if strings.HasPrefix(line, "mise install --locked ") {
			mise = append(mise, line)
		}
	}
	if len(mise) != 1 || !strings.Contains(mise[0], " aqua:max-sixty/worktrunk") ||
		!strings.Contains(explicit.stderr, "shows no executable to link") {
		t.Fatalf("mise %q: %s", mise, tail(explicit.stdout+explicit.stderr))
	}
	os.Remove(calls)
	explicit = f.shell(t, home, path, "{self} install --yes --components zsh,git --dependencies none")
	if strings.Contains(made(), "uv python install") || exists(pinnedPython) ||
		!strings.Contains(made(), "mise install --locked go http:antidote") || strings.Contains(made(), "mattmc3/antidote") {
		t.Fatalf("calls %s: %s", made(), tail(explicit.stdout+explicit.stderr))
	}
	assertAntidoteFromMise(t, explicit.stdout)
	if exists(".antidote") {
		t.Fatal("~/.antidote")
	}
	for component, key := range map[string]string{"lazydocker": "aqua:jesseduffield/lazydocker", "toolkit": "aqua:gitleaks/gitleaks"} {
		os.Remove(calls)
		explicit = f.shell(t, home, path, "{self} install --yes --components "+component+" --dependencies none")
		if !strings.Contains(made(), "mise install --locked "+key) {
			t.Fatalf("%s: %s", component, tail(explicit.stdout+explicit.stderr))
		}
	}
	os.Remove(calls)
	explicit = f.shell(t, home, path, "{self} install --yes --components agent-shell --dependencies none")
	if runtime.GOOS == "linux" {
		if !strings.Contains(made(), "pacman -T coreutils") {
			t.Fatal(made())
		}
	} else if !strings.Contains(made(), "brew bundle install --no-upgrade") {
		t.Fatal(made())
	}
	if !strings.Contains(made(), "mise install --locked go python aqua:astral-sh/uv aqua:mikefarah/yq github:ast-grep/ast-grep "+
		"aqua:gitlab.com/gitlab-org/cli aqua:koalaman/shellcheck aqua:mvdan/sh aqua:rhysd/actionlint "+
		"aqua:BurntSushi/ripgrep aqua:sharkdp/fd aqua:junegunn/fzf aqua:jqlang/jq aqua:cli/cli") {
		t.Fatalf("%s: %s", made(), tail(explicit.stdout+explicit.stderr))
	}
}

// assertAntidoteFromMise: one line names the explicit install that installs antidote from mise and links it.
func assertAntidoteFromMise(t *testing.T, stdout string) {
	t.Helper()
	var named []string
	for _, line := range strings.Split(stdout, "\n") {
		if strings.HasPrefix(line, "[bootstrap] antidote (~/") {
			named = append(named, line)
		}
	}
	if len(named) != 1 || !strings.Contains(named[0], "antidote (~/.local/share/antidote) is missing; an explicit install "+
		"installs http:antidote 2.4.0 from mise and links it there") || !strings.HasSuffix(named[0], ": installer/sync install --yes") ||
		strings.Contains(stdout, "Manual step: antidote") {
		t.Fatalf("antidote lines %q", named)
	}
}
