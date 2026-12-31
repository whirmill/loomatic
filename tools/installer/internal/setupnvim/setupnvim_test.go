package setupnvim

// The setup-nvim unit tests, ported from the former tests/dotfiles/test_nvim_bootstrap.py (#311: they imported the
// Python engine's setup_nvim.py and bootstrap.py, now gone): the version comparison the toolchain check uses, the
// headless command sequence and the isolated XDG tree, the commands run in their own processes and stop at the first
// failure, and the toolchain's minimums agree with the health check, the nvim component's package lists and the pins.
// The command line (the toolchain check on PATH) is tests/dotfiles/nvim_bootstrap_test.go's, through the installer's
// command.

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/app"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

func TestVersionsCompareNumerically(t *testing.T) {
	if parsed, err := app.ParseVersion("0.12.4"); err != nil || !slices.Equal(parsed, []int{0, 12, 4}) {
		t.Errorf("ParseVersion(0.12.4) = %v, %v", parsed, err)
	}
	for _, c := range []struct {
		current, minimum string
		want             bool
	}{{"0.12.0", "0.12", true}, {"0.26.8", "0.26.1", true}, {"0.11.5", "0.12.0", false}, {"0.12.10", "0.12.9", true}} {
		if got, err := app.VersionAtLeast(c.current, c.minimum); err != nil || got != c.want {
			t.Errorf("VersionAtLeast(%s, %s) = %v, %v; want %v", c.current, c.minimum, got, err, c.want)
		}
	}
}

func TestTheSetupCommandsAndTheIsolatedTree(t *testing.T) {
	joined := func(commands [][]string) []string {
		var out []string
		for _, command := range commands {
			out = append(out, strings.Join(command, " "))
		}
		return out
	}
	commands := joined(BuildCommands("/test/nvim", "/tmp/health.txt", ""))
	if len(commands) != 3 {
		t.Fatalf("the base sequence changed: %q", commands)
	}
	all := strings.Join(commands, "\n")
	for _, step := range []string{"Lazy! sync", "loomatic.tooling", "loomatic.treesitter", "checkhealth loomatic"} {
		if !strings.Contains(all, step) {
			t.Errorf("%s is missing: %q", step, commands)
		}
	}
	smoke := joined(BuildCommands("/test/nvim", "/tmp/health.txt", "/repo/tests/dotfiles/nvim_runtime_smoke.lua"))
	if len(smoke) != 4 || !strings.Contains(smoke[3], "nvim_runtime_smoke.lua") {
		t.Errorf("the runtime smoke is missing: %q", smoke)
	}

	root := t.TempDir()
	source := filepath.Join(root, "source")
	if err := os.MkdirAll(source, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "init.lua"), []byte("return true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	xdg := filepath.Join(root, "xdg")
	env, err := IsolatedEnvironment(xdg, source, []string{"HOME=/the/real/home"})
	if err != nil {
		t.Fatal(err)
	}
	config, _ := gokit.Lookup(env, "XDG_CONFIG_HOME")
	if filepath.Join(config, "nvim/init.lua") != filepath.Join(xdg, "config/nvim/init.lua") {
		t.Errorf("the isolated config is at %s", config)
	}
	if _, err := os.Stat(filepath.Join(xdg, "config/nvim/init.lua")); err != nil {
		t.Errorf("the config was not copied into the isolated tree: %v", err)
	}
	if home, _ := gokit.Lookup(env, "HOME"); !strings.HasPrefix(home, xdg+string(filepath.Separator)) {
		t.Errorf("the isolated setup kept HOME %s", home)
	}
	runtimeDir, _ := gokit.Lookup(env, "XDG_RUNTIME_DIR")
	if runtimeDir != filepath.Join(xdg, "runtime") {
		t.Errorf("the isolated setup kept XDG_RUNTIME_DIR %s", runtimeDir)
	}
	if info, err := os.Stat(runtimeDir); err != nil {
		t.Errorf("the isolated runtime directory was not created: %v", err)
	} else if !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Errorf("the isolated runtime directory must be a directory with mode 0700, got %v", info.Mode())
	}
	// rustup's proxies keep finding the real toolchains: the real HOME's rustup and cargo homes, unless set.
	for name, want := range map[string]string{"RUSTUP_HOME": "/the/real/home/.rustup", "CARGO_HOME": "/the/real/home/.cargo"} {
		if got, _ := gokit.Lookup(env, name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	set, err := IsolatedEnvironment(filepath.Join(root, "xdg-set"), source, []string{"HOME=/the/real/home", "RUSTUP_HOME=/opt/rustup"})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := gokit.Lookup(set, "RUSTUP_HOME"); got != "/opt/rustup" {
		t.Errorf("a set RUSTUP_HOME became %q", got)
	}
	if got, _ := gokit.Lookup(set, "CARGO_HOME"); got != "/the/real/home/.cargo" {
		t.Errorf("CARGO_HOME = %q beside a set RUSTUP_HOME", got)
	}
}

func TestAutomaticIsolatedHomeFitsPostgresUnixSocket(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS's HOME/Library/Caches socket and long default TMPDIR")
	}
	// The macOS default temp directory is already long before the smoke adds its isolated HOME.
	t.Setenv("TMPDIR", t.TempDir())
	home := t.TempDir()
	bin := filepath.Join(home, ".local/bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tool := range Toolchain {
		output := ""
		switch tool.Name {
		case "neovim":
			output = "NVIM v0.13.0"
		case "tree-sitter":
			output = "tree-sitter 0.27.3"
		}
		if err := os.WriteFile(filepath.Join(bin, tool.Commands[0]), []byte("#!/bin/sh\nprintf '%s\\n' '"+output+"'\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var stdout, stderr bytes.Buffer
	if err := execute(gokit.RepoPath(t, "."), home, false, "", false, true,
		[]string{"HOME=" + home, "PATH=" + bin}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`"([^"\n]+)/loomatic-health.txt"`).FindStringSubmatch(stdout.String())
	if match == nil {
		t.Fatalf("no isolated root in setup commands: %s", &stdout)
	}
	socket := filepath.Join(match[1], "home/Library/Caches/dev.supabase-community.pgls/pgls-socket-0.28.2")
	if len(socket) >= 104 {
		t.Fatalf("isolated postgres socket is %d bytes, must be shorter than macOS SUN_LEN (104): %s", len(socket), socket)
	}
}

// fixtureInit is a config whose stages log to $LOOMATIC_TEST_LOG and fail at $LOOMATIC_TEST_FAIL.
const fixtureInit = `
local function log(stage)
  local file = assert(io.open(vim.env.LOOMATIC_TEST_LOG, 'a'))
  file:write(stage .. '\n')
  file:close()
  assert(vim.env.LOOMATIC_TEST_FAIL ~= stage, stage .. ' failed')
end
log('init')
vim.api.nvim_create_user_command('Lazy', function() log('lazy') end, {bang = true, nargs = '*'})
package.preload['loomatic.tooling'] = function() return {sync = function() log('tooling'); vim.g.fixture_setup_seen = true end} end
package.preload['loomatic.treesitter'] = function() return {sync = function() log('treesitter') end} end
package.preload['loomatic'] = function()
  for _, name in ipairs({'Ide','IdeLazygit','IdeCodex','IdeToggleMinimap'}) do
    vim.api.nvim_create_user_command(name, function() end, {})
  end
  log('smoke')
  return {}
end
`

func TestTheSetupCommandsRunInTheirOwnProcessesAndStopAtTheFirstFailure(t *testing.T) {
	nvim, err := exec.LookPath("nvim")
	if err != nil {
		t.Skip("Neovim is not installed")
	}
	root := t.TempDir()
	source := filepath.Join(root, "source")
	health := filepath.Join(source, "lua/loomatic/health.lua")
	if err := os.MkdirAll(filepath.Dir(health), 0o755); err != nil {
		t.Fatal(err)
	}
	for path, text := range map[string]string{filepath.Join(source, "init.lua"): fixtureInit,
		health: "return {check = function() vim.health.start('fixture'); vim.health.ok('ready') end}\n",
		filepath.Join(root, "runtime]] smoke.lua"): "assert(vim.g.fixture_setup_seen == nil, 'runtime smoke reused " +
			"setup process'); local f = assert(io.open(vim.env.LOOMATIC_TEST_LOG, 'a')); f:write('runtime\\n'); f:close()\n"} {
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	env, err := IsolatedEnvironment(filepath.Join(root, "xdg"), source, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(root, "events.txt")
	report := filepath.Join(root, "health report.txt")
	commands := BuildCommands(nvim, report, filepath.Join(root, "runtime]] smoke.lua"))
	events := func() []string {
		data, _ := os.ReadFile(logPath)
		return strings.Fields(string(data))
	}
	var out bytes.Buffer
	if err := RunCommands(commands, append(env, "LOOMATIC_TEST_LOG="+logPath, "LOOMATIC_TEST_FAIL="), false, &out,
		&out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if got, want := events(), []string{"init", "lazy", "init", "tooling", "treesitter", "init", "smoke", "init",
		"runtime"}; !slices.Equal(got, want) {
		t.Errorf("processes and order: %q, want %q", got, want)
	}
	if data, err := os.ReadFile(report); err != nil {
		t.Errorf("the health report was not written to a path with spaces: %v", err)
	} else if !strings.Contains(string(data), "ready") { // 0.13's :checkhealth is asynchronous
		t.Errorf("the health report was written before the check finished: %q", data)
	}
	for stage, want := range map[string][]string{"lazy": {"init", "lazy"},
		"treesitter": {"init", "lazy", "init", "tooling", "treesitter"}} {
		_ = os.Remove(logPath)
		err := RunCommands(commands, append(env, "LOOMATIC_TEST_LOG="+logPath, "LOOMATIC_TEST_FAIL="+stage), false, &out,
			&out)
		if err == nil || !strings.Contains(err.Error(), "Neovim setup command failed") {
			t.Errorf("a %s failure: %v", stage, err)
		}
		if got := events(); !slices.Equal(got, want) {
			t.Errorf("the steps went on after a %s failure: %q", stage, got)
		}
	}
}

func TestTheToolchainMinimumsMatchTheHealthCheckAndComeWithTheNvimComponent(t *testing.T) {
	config, err := os.ReadFile(gokit.RepoPath(t, "dotfiles/nvim/.config/nvim/lua/loomatic/config.lua"))
	if err != nil {
		t.Fatal(err)
	}
	minimums := map[string]string{}
	for _, tool := range Toolchain {
		minimums[tool.Name] = tool.Minimum
	}
	for name, key := range map[string]string{"neovim": "minimum_nvim", "tree-sitter": "minimum_tree_sitter_cli"} {
		match := regexp.MustCompile(`M\.` + key + ` = \{ ([0-9]+), ([0-9]+), ([0-9]+) \}`).FindSubmatch(config)
		if match == nil {
			t.Fatalf("config.lua has no %s", key)
		}
		if got := string(match[1]) + "." + string(match[2]) + "." + string(match[3]); got != minimums[name] {
			t.Errorf("%s's minimum %s drifted from config.lua's %s", name, minimums[name], got)
		}
	}
	if minimums["neovim"] != "0.12.0" || minimums["tree-sitter"] != "0.26.1" {
		t.Errorf("the toolchain minimums drifted: %v", minimums)
	}
	// Each entry is one of the nvim component's package-list entries on both platforms (the macOS C compiler is the
	// Xcode Command Line Tools, a manual step): Neovim and the tree-sitter CLI mise keys on both (#249), pinned at or
	// above the minimums, the rest Brewfile.optional and distro entries.
	var manifest struct {
		Components map[string]struct {
			Packages     map[string][]string
			Consequences []string
			Dependencies any
		}
		Retired struct{ Dependencies map[string][]string }
	}
	if _, err := toml.DecodeFile(gokit.RepoPath(t, "installer/manifest.toml"), &manifest); err != nil {
		t.Fatal(err)
	}
	var pins struct{ Tools map[string]any }
	if _, err := toml.DecodeFile(gokit.RepoPath(t, "installer/mise.toml"), &pins); err != nil {
		t.Fatal(err)
	}
	nvim := manifest.Components["nvim"]
	mise := map[string]string{"neovim": "aqua:neovim/neovim", "tree-sitter": "aqua:tree-sitter/tree-sitter"}
	brew := map[string]string{"make": "make", "unzip": "unzip", "tar": "gnu-tar", "curl": "curl"}
	distro := map[string]string{"make": "make", "unzip": "unzip", "tar": "tar", "curl": "curl", "c-compiler": "base-devel"}
	var names []string
	for name := range minimums {
		names = append(names, name)
		_, inMise := mise[name]
		_, inDistro := distro[name]
		if !inMise && !inDistro {
			t.Errorf("toolchain entry %s is no package-list entry", name)
		}
	}
	if len(names) != len(mise)+len(distro) {
		t.Errorf("toolchain entries: %v", names)
	}
	for list, entries := range map[string]map[string]string{"mise": mise, "brew": brew, "distro": distro} {
		for _, entry := range entries {
			if !slices.Contains(nvim.Packages[list], entry) {
				t.Errorf("%s is not in the nvim component's %s list: %v", entry, list, nvim.Packages[list])
			}
		}
	}
	for name, key := range mise {
		pin, _ := pins.Tools[key].(string)
		if ok, err := app.VersionAtLeast(pin, minimums[name]); err != nil || !ok {
			t.Errorf("%s %s is below %s (%v)", key, pin, minimums[name], err)
		}
	}
	for _, name := range names { // curl too, since nvm (its last other reason) retired
		if !slices.Equal(manifest.Retired.Dependencies[name], []string{"nvim"}) {
			t.Errorf("%s does not select nvim: %v", name, manifest.Retired.Dependencies[name])
		}
	}
	// Its consequences name the package-list tools with the explicit install, never as dependencies the
	// configuration-only sync would skip: it has none since nvm retired (Node is a package-list entry too).
	if nvim.Dependencies != nil {
		t.Error("nvim takes a manifest dependency again")
	}
	consequence := nvim.Consequences[0]
	if !strings.HasPrefix(consequence, "On an explicit install, ") ||
		strings.Contains(consequence, "unless dependency installation is skipped") {
		t.Errorf("nvim's consequences name a dependency step: %s", consequence)
	}
	for _, name := range []string{"ripgrep", "fd", "uv", "Node"} {
		if !regexp.MustCompile(`\b` + name + `\b`).MatchString(consequence) {
			t.Errorf("%s is not named with the explicit install", name)
		}
	}
}
