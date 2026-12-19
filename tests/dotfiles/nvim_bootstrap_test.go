package dotfiles

// test_nvim_bootstrap.py's twin: the Neovim component and its setup (the Go installer's `setup-nvim` and install
// commands, run from the checkout), the managed config's namespace, IDE flag, language servers and lock contract.
// The tests that run Neovim itself skip without an nvim on PATH, as the Python's did.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"

	"github.com/whirmill/loomatic/tests/gokit"
)

const nvimConfig = "dotfiles/nvim/.config/nvim"

// isolatedNvim is the setup's isolated environment (setupnvim.IsolatedEnvironment): the config copied into
// root/config/nvim, HOME and the XDG directories under root.
func isolatedNvim(t *testing.T, root, source string, environ []string) []string {
	copyTree(t, source, filepath.Join(root, "config/nvim"))
	if err := os.MkdirAll(filepath.Join(root, "home"), 0o755); err != nil {
		t.Fatal(err)
	}
	return gokit.With(environ, "HOME="+filepath.Join(root, "home"), "XDG_CONFIG_HOME="+filepath.Join(root, "config"),
		"XDG_DATA_HOME="+filepath.Join(root, "data"), "XDG_STATE_HOME="+filepath.Join(root, "state"),
		"XDG_CACHE_HOME="+filepath.Join(root, "cache"))
}

// fakeToolchain is a directory of stand-ins for the toolchain setup-nvim checks (nvim and tree-sitter print versions).
func fakeToolchain(t *testing.T, dir, nvim, treeSitter string, withCurl bool) string {
	tool := func(name, output string) {
		writeFile(t, filepath.Join(dir, name), "#!/bin/sh\necho '"+output+"'\n", 0o755)
	}
	for _, name := range []string{"cc", "make", "unzip", "tar"} {
		tool(name, "")
	}
	if nvim != "" {
		tool("nvim", nvim)
	}
	tool("tree-sitter", treeSitter)
	if withCurl {
		tool("curl", "")
	}
	return dir
}

func setupNvim(t *testing.T, home, path string, extra []string, args ...string) result {
	t.Helper()
	command := exec.Command(loomaticSync(t), append([]string{"setup-nvim", "--repo-root", repoPath(t, "."), "--home", home}, args...)...)
	command.Env = gokit.Env(t, append([]string{"HOME=" + home, "PATH=" + path}, extra...)...)
	var stdout, stderr strings.Builder
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return result{code, stdout.String(), stderr.String()}
}

func TestDoctorFiltersComponents(t *testing.T) {
	home := tempRoot(t)
	done := runSyncUmask(t, home, "", "doctor", "--components", "nvim", "--format", "json", "--home", home)
	var report struct {
		Components map[string]any `json:"components"`
	}
	if err := json.Unmarshal([]byte(done.stdout), &report); err != nil {
		t.Fatalf("doctor: exit %d: %v: %s%s", done.code, err, done.stdout, done.stderr)
	}
	if len(report.Components) != 1 || report.Components["nvim"] == nil {
		t.Errorf("doctor ignored the component filter: %v", report.Components)
	}
}

func TestSetupNvimChecksTheToolchainOnPathAndNamesTheComponentInstall(t *testing.T) {
	// The toolchain comes from the nvim component's package lists: setup-nvim checks it on PATH (the home's
	// ~/.local/bin first), Neovim and the tree-sitter CLI at their minimums (the version comparison of
	// test_numeric_version_parsing_and_comparison: 0.11.5 < 0.12.0, 0.12.6 and 0.27.2 pass, 0.25.0 < 0.26.1), and names
	// the component install for what is missing or too old.
	root := tempRoot(t)
	tools, home := filepath.Join(root, "tools"), filepath.Join(root, "home")
	fakeToolchain(t, tools, "NVIM v0.11.5", "tree-sitter 0.27.2 (abc)", false)
	if err := os.MkdirAll(filepath.Join(home, ".local/bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	done := setupNvim(t, home, tools, nil, "--dry-run")
	want := "setup_nvim.py: Neovim toolchain is incomplete: neovim 0.11.5 (needs 0.12.0+), curl. Run: python3 installer/sync.py " +
		"install --yes --components nvim (on Linux it names the distribution packages to install with sudo; on macOS the C " +
		"compiler is xcode-select --install)"
	if done.code != 1 || done.stdout != "" || strings.TrimSpace(done.stderr) != want {
		t.Errorf("exit %d, %q, %q", done.code, done.stdout, done.stderr)
	}
	// The home's ~/.local/bin comes first: a newer Neovim there passes; curl from PATH completes the toolchain.
	writeFile(t, filepath.Join(home, ".local/bin/nvim"), "#!/bin/sh\necho 'NVIM v0.12.6'\n", 0o755)
	writeFile(t, filepath.Join(tools, "curl"), "#!/bin/sh\necho ''\n", 0o755)
	done = setupNvim(t, home, tools, nil, "--dry-run")
	if done.code != 0 || !strings.Contains(done.stdout, "[setup-nvim] $ "+filepath.Join(home, ".local/bin/nvim")+" --headless") {
		t.Errorf("exit %d, %q, %q", done.code, done.stdout, done.stderr)
	}
	// An old tree-sitter CLI fails as Neovim does.
	writeFile(t, filepath.Join(tools, "tree-sitter"), "#!/bin/sh\necho 'tree-sitter 0.25.0'\n", 0o755)
	if done = setupNvim(t, home, tools, nil, "--dry-run"); done.code != 1 || !strings.Contains(done.stderr, "incomplete: tree-sitter 0.25.0 (needs 0.26.1+). Run:") {
		t.Errorf("exit %d, %q", done.code, done.stderr)
	}
}

func TestSetupCommandAssemblyAndIsolation(t *testing.T) {
	// The setup's commands (Lazy sync, the tooling and treesitter sync, the health check and smoke, the runtime
	// smoke) in its isolated XDG tree, which holds a copy of the config and its own HOME.
	root := tempRoot(t)
	home, xdg := filepath.Join(root, "home"), filepath.Join(root, "xdg")
	tools := fakeToolchain(t, filepath.Join(root, "tools"), "NVIM v0.12.6", "tree-sitter 0.27.2", true)
	done := setupNvim(t, home, tools, nil, "--dry-run", "--xdg-root", xdg)
	if done.code != 0 {
		t.Fatalf("exit %d: %s", done.code, done.stderr)
	}
	var commands []string
	for _, line := range lines(done.stdout) {
		if strings.HasPrefix(line, "[setup-nvim] $ ") {
			commands = append(commands, line)
		}
	}
	joined := strings.Join(commands, "\n")
	if len(commands) != 4 || !strings.Contains(joined, "Lazy! sync") || !strings.Contains(joined, "loomatic.tooling") ||
		!strings.Contains(joined, "loomatic.treesitter") || !strings.Contains(joined, "checkhealth loomatic") ||
		!strings.Contains(commands[len(commands)-1], "nvim_runtime_smoke.lua") {
		t.Errorf("commands:\n%s", joined)
	}
	if readFile(t, filepath.Join(xdg, "config/nvim/init.lua")) != readFile(t, repoPath(t, nvimConfig+"/init.lua")) {
		t.Error("the config was not copied into the isolated XDG root")
	}
	if !exists(filepath.Join(xdg, "home")) {
		t.Error("the isolated setup has no HOME of its own")
	}
}

const setupFixtureInit = `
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

func TestSetupCommandsExecuteAndStopOnFailure(t *testing.T) {
	nvim, err := exec.LookPath("nvim")
	if err != nil {
		t.Skip("Neovim executable absent; command integration check skipped")
	}
	// A repository root whose config is the fixture and whose runtime smoke sits behind a path that needs quoting.
	root := tempRoot(t)
	repo := filepath.Join(root, "repo]] x")
	writeFile(t, filepath.Join(repo, nvimConfig, "init.lua"), setupFixtureInit, 0o644)
	writeFile(t, filepath.Join(repo, nvimConfig, "lua/loomatic/health.lua"),
		"return {check = function() vim.health.start('fixture'); vim.health.ok('ready') end}\n", 0o644)
	writeFile(t, filepath.Join(repo, "tests/dotfiles/nvim_runtime_smoke.lua"),
		"assert(vim.g.fixture_setup_seen == nil, 'runtime smoke reused setup process'); "+
			"local f = assert(io.open(vim.env.LOOMATIC_TEST_LOG, 'a')); f:write('runtime\\n'); f:close()\n", 0o644)
	tools := fakeToolchain(t, filepath.Join(root, "tools"), "", "tree-sitter 0.27.2", true)
	path := tools + string(os.PathListSeparator) + filepath.Dir(nvim)
	log := filepath.Join(root, "events.txt")
	run := func(fail string) result {
		xdg := filepath.Join(root, "xdg with space "+fail)
		command := exec.Command(loomaticSync(t), "setup-nvim", "--repo-root", repo, "--home", filepath.Join(root, "home"), "--xdg-root", xdg)
		command.Env = gokit.Env(t, "PATH="+path, "LOOMATIC_TEST_LOG="+log, "LOOMATIC_TEST_FAIL="+fail)
		output, err := command.CombinedOutput()
		code := 0
		if exit, ok := err.(*exec.ExitError); ok {
			code = exit.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		if fail == "" && !exists(filepath.Join(xdg, "loomatic-health.txt")) {
			t.Error("the health report was not written to a path with spaces")
		}
		return result{code: code, stdout: string(output)}
	}
	if done := run(""); done.code != 0 {
		t.Fatalf("setup: exit %d: %s", done.code, done.stdout)
	}
	if events := lines(readFile(t, log)); !slices.Equal(events, []string{"init", "lazy", "init", "tooling", "treesitter", "init", "smoke", "init", "runtime"}) {
		t.Errorf("wrong process or order: %v", events)
	}
	for _, check := range []struct {
		stage    string
		expected []string
	}{{"lazy", []string{"init", "lazy"}}, {"treesitter", []string{"init", "lazy", "init", "tooling", "treesitter"}}} {
		_ = os.Remove(log)
		done := run(check.stage)
		if done.code == 0 || !strings.Contains(done.stdout, "Neovim setup command failed") {
			t.Errorf("%s: exit %d: %s", check.stage, done.code, done.stdout)
		}
		if events := lines(readFile(t, log)); !slices.Equal(events, check.expected) {
			t.Errorf("%s: steps continued after the failure: %v", check.stage, events)
		}
	}
}

var retiredNamespacePath = regexp.MustCompile(`\b(?:tests/)?dotfiles/(nvim/|nvim_runtime_smoke\.lua)`)

func TestNamespaceIsLoomatic(t *testing.T) {
	config := repoPath(t, nvimConfig)
	if exists(filepath.Join(config, "lua/dotfiles")) || !exists(filepath.Join(config, "lua/loomatic/init.lua")) {
		t.Fatal("the lua/dotfiles namespace is tracked or lua/loomatic is missing")
	}
	var sources []string
	_ = filepath.WalkDir(config, func(path string, entry os.DirEntry, err error) error {
		if err == nil && entry.Type().IsRegular() && entry.Name() != "lazy-lock.json" {
			sources = append(sources, path)
		}
		return err
	})
	sources = append(sources, repoPath(t, "installer/internal/setupnvim/setupnvim.go"), repoPath(t, "tests/dotfiles/nvim_runtime_smoke.lua"))
	var leftovers []string
	for _, path := range sources {
		for _, line := range strings.Split(readFile(t, path), "\n") {
			// The repository paths of the config and the smoke (dotfiles/nvim, tests/dotfiles) are not the retired
			// namespace.
			if strings.Contains(retiredNamespacePath.ReplaceAllString(line, "$1"), "dotfiles") {
				leftovers = append(leftovers, filepath.Base(path)+": "+strings.TrimSpace(line))
			}
		}
	}
	if len(leftovers) > 0 {
		t.Errorf("dotfiles identifiers remain in the Neovim namespace:\n%s", strings.Join(leftovers, "\n"))
	}
}

func TestSyncRemovesAnInstalledDotfilesNamespace(t *testing.T) {
	var manifest struct {
		Components map[string]struct {
			SyncRoots []map[string]any `toml:"sync_roots"`
		} `toml:"components"`
	}
	if _, err := toml.DecodeFile(repoPath(t, "installer/manifest.toml"), &manifest); err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(manifest.Components["nvim"].SyncRoots, func(root map[string]any) bool { return root["target"] == "~/.config/nvim" })
	if index < 0 || manifest.Components["nvim"].SyncRoots[index]["type"] != "dir" {
		t.Fatal("the nvim sync root is no longer a directory sync")
	}
	home := tempRoot(t)
	writeFile(t, filepath.Join(home, ".config/nvim/lua/dotfiles/ide.lua"), "vim.g.dotfiles_ide = 1\n", 0o644)
	if done := runSyncUmask(t, home, "", "install", "--yes", "--skip-dependency-install", "--components", "nvim", "--home", home); done.code != 0 {
		t.Fatalf("install: exit %d: %s%s", done.code, done.stdout, done.stderr)
	}
	if exists(filepath.Join(home, ".config/nvim/lua/dotfiles")) || !exists(filepath.Join(home, ".config/nvim/lua/loomatic/ide.lua")) {
		t.Error("syncing nvim left lua/dotfiles behind or did not install lua/loomatic")
	}
}

const ideFixture = `
local function record(event)
  local file = assert(io.open(vim.env.LOOMATIC_TEST_LOG, 'a'))
  file:write(event .. '\n')
  file:close()
end
package.preload['oil'] = function()
  return {
    get_cursor_entry = function() return nil end,
    select = function(opts) record(opts == nil and 'select:plain' or 'select:ide') end,
  }
end
local ide = require 'loomatic.ide'
ide.setup()
ide.layout = function() record('layout') end
vim.api.nvim_create_autocmd('VimEnter', {
  callback = function()
    vim.schedule(function()
      ide.oil_select()
      vim.cmd 'qall!'
    end)
  end,
})
`

func TestIdeAcceptsCurrentAndTransitionFlags(t *testing.T) {
	nvim, err := exec.LookPath("nvim")
	if err != nil {
		t.Skip("Neovim executable absent")
	}
	root := tempRoot(t)
	script := writeFile(t, filepath.Join(root, "fixture.lua"), ideFixture, 0o644)
	if err := os.Mkdir(filepath.Join(root, "empty-config"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := isolatedNvim(t, filepath.Join(root, "xdg"), filepath.Join(root, "empty-config"), gokit.Env(t))
	for _, check := range []struct {
		flag     string
		expected []string
	}{{"", []string{"select:plain"}}, {"let g:loomatic_ide = 1", []string{"layout", "select:ide"}},
		{"let g:dotfiles_ide = 1", []string{"select:plain"}}} { // the flag's name before the rename: no longer read
		log := writeFile(t, filepath.Join(root, "events.txt"), "", 0o644)
		args := []string{nvim, "--headless", "-u", "NONE", "-i", "NONE", "--cmd", "set rtp^=" + repoPath(t, nvimConfig)}
		if check.flag != "" {
			args = append(args, "--cmd", check.flag)
		}
		args = append(args, "-c", "luafile "+script)
		if done := runDetached(t, root, gokit.With(env, "LOOMATIC_TEST_LOG="+log), "", args...); done.code != 0 {
			t.Fatalf("nvim failed for %q: %s", check.flag, done.stderr)
		}
		if events := lines(readFile(t, log)); !slices.Equal(events, check.expected) {
			t.Errorf("IDE flag %q produced %v, expected %v", check.flag, events, check.expected)
		}
	}
}

const lspFixture = `
local calls = {}
package.preload['mason'] = function() return { setup = function() end } end
package.preload['mason-lspconfig'] = function()
  return { setup = function(opts) calls.servers = opts.ensure_installed end }
end
package.preload['mason-tool-installer'] = function()
  return { setup = function(opts) calls.packages = opts.ensure_installed end }
end
local ok, err = pcall(function()
  local config = require 'loomatic.config'
  require('loomatic.core.options').setup()
  require('loomatic.tooling.lsp').setup()
  local enabled = {}
  for name in pairs(config.servers) do
    if vim.lsp.is_enabled(name) then enabled[#enabled + 1] = name end
  end
  table.sort(enabled)
  local defaults = {}
  for name in pairs(config.mason.servers) do defaults[#defaults + 1] = name end
  table.sort(defaults)
  local servers = {}
  for name, server in pairs(config.servers) do servers[name] = server.executable end
  local ruff = vim.lsp.config.ruff
  local client = { server_capabilities = { hoverProvider = true } }
  ruff.on_attach(client)
  local file = assert(io.open(vim.env.LOOMATIC_TEST_LOG, 'w'))
  file:write(vim.json.encode {
    enabled = enabled, defaults = defaults, servers = servers, mason_servers = calls.servers or {},
    mason_packages = calls.packages or {}, ruff_hover = client.server_capabilities.hoverProvider,
    basedpyright = vim.lsp.config.basedpyright.settings, python = require('loomatic.config').formatters_by_ft.python,
    filetypes = vim.tbl_map(function(name) return vim.filetype.match { filename = name } end,
      { 'compose.yaml', 'docker-compose.yml', 'compose.prod.yaml', 'docker-compose.override.yml', 'other.yaml', 'main.tf', 'x.tfvars' }),
  })
  file:close()
end)
if not ok then vim.api.nvim_err_writeln(tostring(err)); vim.cmd 'cquit 1' end
vim.cmd 'qall!'
`

func TestLanguageServersEnableOnlyWithTheirExecutables(t *testing.T) {
	// Each server is enabled while its executable is on PATH; a default one also while Mason installs it, an opt-in
	// one never: Mason gets no package for it.
	nvim, err := exec.LookPath("nvim")
	if err != nil {
		t.Skip("Neovim executable absent")
	}
	optIn := []string{"gopls", "postgres_lsp", "rust_analyzer", "tailwindcss", "terraformls"}
	root := tempRoot(t)
	script := writeFile(t, filepath.Join(root, "fixture.lua"), lspFixture, 0o644)
	if err := os.Mkdir(filepath.Join(root, "empty-config"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := isolatedNvim(t, filepath.Join(root, "xdg"), filepath.Join(root, "empty-config"), gokit.Env(t))
	bin := filepath.Join(root, "bin")
	// Two opt-in servers and two default ones are installed; Mason's bin is empty.
	for _, name := range []string{"gopls", "terraform-ls", "basedpyright-langserver", "taplo"} {
		writeFile(t, filepath.Join(bin, name), "#!/bin/sh\nexit 0\n", 0o755)
	}
	path := gokit.SystemPath(bin)
	log := filepath.Join(root, "result.json")
	done := runDetached(t, root, gokit.With(env, "PATH="+path, "LOOMATIC_TEST_LOG="+log), "", nvim, "--headless", "-u", "NONE",
		"-i", "NONE", "--cmd", "set rtp^="+repoPath(t, nvimConfig), "-c", "luafile "+script)
	if done.code != 0 {
		t.Fatalf("nvim failed: %s", done.stderr)
	}
	var found struct {
		Enabled       []string          `json:"enabled"`
		Defaults      []string          `json:"defaults"`
		Servers       map[string]string `json:"servers"`
		MasonServers  []string          `json:"mason_servers"`
		MasonPackages []string          `json:"mason_packages"`
		RuffHover     bool              `json:"ruff_hover"`
		Basedpyright  any               `json:"basedpyright"`
		Python        []string          `json:"python"`
		Filetypes     []string          `json:"filetypes"`
	}
	if err := json.Unmarshal([]byte(readFile(t, log)), &found); err != nil {
		t.Fatal(err)
	}
	onPath := map[string]bool{}
	for name, executable := range found.Servers {
		for _, directory := range filepath.SplitList(path) {
			if info, err := os.Stat(filepath.Join(directory, executable)); err == nil && info.Mode()&0o111 != 0 {
				onPath[name] = true
			}
		}
	}
	var all, expected, notOnPathDefaults []string
	for name := range found.Servers {
		all = append(all, name)
	}
	slices.Sort(all)
	union := slices.Sorted(slices.Values(slices.Compact(slices.Sorted(slices.Values(append(slices.Clone(found.Defaults), optIn...))))))
	if !slices.Equal(all, union) {
		t.Errorf("servers %v are neither default nor opt-in", all)
	}
	for _, name := range found.Defaults {
		if slices.Contains(optIn, name) {
			t.Errorf("an opt-in server has a Mason package: %s", name)
		}
		if !onPath[name] {
			notOnPathDefaults = append(notOnPathDefaults, name)
		}
	}
	for _, name := range []string{"gopls", "terraformls", "basedpyright", "taplo"} {
		if !onPath[name] {
			t.Errorf("the fixture executable of %s is not found", name)
		}
	}
	expected = slices.Clone(found.Defaults)
	for _, name := range optIn {
		if onPath[name] {
			expected = append(expected, name)
		}
	}
	slices.Sort(expected)
	if !slices.Equal(found.Enabled, expected) {
		t.Errorf("enabled %v, expected %v", found.Enabled, expected)
	}
	masonServers := slices.Sorted(slices.Values(found.MasonServers))
	if slices.ContainsFunc(masonServers, func(name string) bool { return slices.Contains(optIn, name) }) ||
		!slices.Equal(masonServers, slices.Sorted(slices.Values(notOnPathDefaults))) {
		t.Errorf("Mason servers %v", found.MasonServers)
	}
	if slices.Contains(found.MasonServers, "basedpyright") || slices.Contains(found.MasonPackages, "taplo") {
		t.Error("Mason installs a server that is already on PATH")
	}
	if found.RuffHover {
		t.Error("ruff answers hover beside basedpyright")
	}
	if !reflect.DeepEqual(found.Basedpyright, any(map[string]any{"basedpyright": map[string]any{"disableOrganizeImports": true}})) {
		t.Errorf("basedpyright: %v", found.Basedpyright)
	}
	if !slices.Equal(found.Python, []string{"ruff_format"}) {
		t.Errorf("Python formatter: %v", found.Python)
	}
	compose := "yaml.docker-compose"
	if !slices.Equal(found.Filetypes, []string{compose, compose, compose, compose, "yaml", "terraform", "terraform-vars"}) {
		t.Errorf("filetypes: %v", found.Filetypes)
	}
}

// toolchainMinimums reads setupnvim.Toolchain's entries (name -> minimum, "" for none) from the Go installer's source.
func toolchainMinimums(t *testing.T) map[string]string {
	text := readFile(t, repoPath(t, "installer/internal/setupnvim/setupnvim.go"))
	start := strings.Index(text, "var Toolchain = []Tool{")
	if start < 0 {
		t.Fatal("setupnvim.Toolchain moved")
	}
	body := text[start:]
	body = body[:strings.Index(body, "\n}\n")]
	found := map[string]string{}
	for _, match := range regexp.MustCompile(`\{"([a-z-]+)", \[\]string\{[^}]*\}, "([0-9.]*)"`).FindAllStringSubmatch(body, -1) {
		found[match[1]] = match[2]
	}
	return found
}

// versionAtLeast compares dotted numeric versions, the shorter padded with zeros.
func versionAtLeast(version, minimum string) bool {
	parse := func(text string) []int {
		var parts []int
		for _, part := range strings.Split(text, ".") {
			number := 0
			for _, char := range part {
				if char < '0' || char > '9' {
					break
				}
				number = number*10 + int(char-'0')
			}
			parts = append(parts, number)
		}
		return parts
	}
	a, b := parse(version), parse(minimum)
	for len(a) < len(b) {
		a = append(a, 0)
	}
	for len(b) < len(a) {
		b = append(b, 0)
	}
	return slices.Compare(a, b) >= 0
}

func TestTheToolchainMinimumsMatchTheHealthCheckAndComeWithTheNvimComponent(t *testing.T) {
	config := readFile(t, repoPath(t, nvimConfig+"/lua/loomatic/config.lua"))
	toolchain := toolchainMinimums(t)
	for _, check := range [][2]string{{"neovim", "minimum_nvim"}, {"tree-sitter", "minimum_tree_sitter_cli"}} {
		minimum := regexp.MustCompile(`M\.` + check[1] + ` = \{ ([0-9]+), ([0-9]+), ([0-9]+) \}`).FindStringSubmatch(config)
		if minimum == nil || toolchain[check[0]] != strings.Join(minimum[1:], ".") {
			t.Errorf("%s minimum drifted from config.lua: %v", check[0], minimum)
		}
	}
	if toolchain["neovim"] != "0.12.0" || toolchain["tree-sitter"] != "0.26.1" {
		t.Errorf("toolchain minimums drifted: %v", toolchain)
	}
	var manifest map[string]any
	if _, err := toml.DecodeFile(repoPath(t, "installer/manifest.toml"), &manifest); err != nil {
		t.Fatal(err)
	}
	nvim := manifest["components"].(map[string]any)["nvim"].(map[string]any)
	packages := nvim["packages"].(map[string]any)
	mise := map[string]string{"neovim": "aqua:neovim/neovim", "tree-sitter": "aqua:tree-sitter/tree-sitter"}
	brew := map[string]string{"make": "make", "unzip": "unzip", "tar": "gnu-tar", "curl": "curl"}
	distro := map[string]string{"make": "make", "unzip": "unzip", "tar": "tar", "curl": "curl", "c-compiler": "base-devel"}
	var names []string
	for name := range distro {
		names = append(names, name)
	}
	for name := range mise {
		names = append(names, name)
	}
	slices.Sort(names)
	var entries []string
	for name := range toolchain {
		entries = append(entries, name)
	}
	slices.Sort(entries)
	if !slices.Equal(names, entries) {
		t.Errorf("toolchain entries %v", entries)
	}
	has := func(list any, items map[string]string) bool {
		values := []string{}
		for _, item := range list.([]any) {
			values = append(values, item.(string))
		}
		for _, item := range items {
			if !slices.Contains(values, item) {
				return false
			}
		}
		return true
	}
	if !has(packages["mise"], mise) || !has(packages["brew"], brew) || !has(packages["distro"], distro) {
		t.Errorf("the nvim component's package lists: %v", packages)
	}
	var pins struct {
		Tools map[string]any `toml:"tools"`
	}
	if _, err := toml.DecodeFile(repoPath(t, "installer/mise.toml"), &pins); err != nil {
		t.Fatal(err)
	}
	for name, key := range mise {
		if pin, _ := pins.Tools[key].(string); !versionAtLeast(pin, toolchain[name]) {
			t.Errorf("%s %s is below %s", key, pin, toolchain[name])
		}
	}
	retired := manifest["retired"].(map[string]any)["dependencies"].(map[string]any)
	for name := range toolchain { // curl too, since nvm retired; no dependency table is left
		if value, _ := retired[name].([]any); len(value) != 1 || value[0] != "nvim" {
			t.Errorf("%s does not select nvim", name)
		}
	}
	// Its consequences name the package-list tools with the explicit install, not as dependencies.
	if _, ok := nvim["dependencies"]; ok {
		t.Error("nvim takes a manifest dependency again")
	}
	consequence := nvim["consequences"].([]any)[0].(string)
	if !strings.HasPrefix(consequence, "On an explicit install, ") || strings.Contains(consequence, "unless dependency installation is skipped") {
		t.Errorf("nvim's consequences name a dependency step: %s", consequence)
	}
	for _, name := range []string{"ripgrep", "fd", "uv", "Node"} {
		if !regexp.MustCompile(`\b` + name + `\b`).MatchString(consequence) {
			t.Errorf("%s is not named with the explicit install", name)
		}
	}
}

func TestNeovimSourceAndLockContract(t *testing.T) {
	config := repoPath(t, nvimConfig)
	if cheatsheet := filepath.Join(config, "CHEATSHEET.md"); !exists(cheatsheet) || !strings.Contains(readFile(t, cheatsheet), "<leader>sc") {
		t.Error("the cheatsheet or its command picker is missing")
	}
	init := readFile(t, filepath.Join(config, "init.lua"))
	if len(lines(init)) > 30 || !strings.Contains(init, "require('loomatic').setup()") {
		t.Error("init.lua is no minimal bootstrap delegating to loomatic.setup")
	}
	for _, module := range []string{"lua/loomatic/config.lua", "lua/loomatic/health.lua", "lua/loomatic/ide.lua",
		"lua/loomatic/statusline.lua", "lua/loomatic/tooling/lsp.lua", "lua/loomatic/plugins/treesitter.lua"} {
		if !exists(filepath.Join(config, module)) {
			t.Errorf("%s is missing", module)
		}
	}
	imports := regexp.MustCompile(`import = 'loomatic\.plugins\.([a-z_]+)'`).FindAllStringSubmatch(readFile(t, filepath.Join(config, "lua/loomatic/plugins/init.lua")), -1)
	if len(imports) == 0 {
		t.Error("the plugin index has no imports")
	}
	for _, match := range imports {
		if match[1] == "workflow" || !exists(filepath.Join(config, "lua/loomatic/plugins", match[1]+".lua")) {
			t.Errorf("the plugin index imports %s", match[1])
		}
	}
	if strings.Contains(readFile(t, repoPath(t, "tests/dotfiles/nvim_runtime_smoke.lua")), `" oa"`) {
		t.Error("the runtime smoke still expects the retired OpenCode mapping")
	}
	var tracked strings.Builder
	_ = filepath.WalkDir(config, func(path string, entry os.DirEntry, err error) error {
		if err == nil && entry.Type().IsRegular() && entry.Name() != "lazy-lock.json" {
			tracked.WriteString(readFile(t, path) + "\n")
		}
		return err
	})
	lowered := strings.ToLower(tracked.String())
	for _, retired := range []string{"kickstart", "luasnip", "nvim-lint", "opencode", "termopen(", "require('lspconfig')"} {
		if strings.Contains(lowered, strings.ToLower(retired)) {
			t.Errorf("a retired Neovim path remains: %s", retired)
		}
	}
	for _, invasive := range []string{"'<C-a>'", "'<C-x>'", "[';']", "[',']", "'<S-h>'", "'<S-l>'"} {
		if strings.Contains(tracked.String(), invasive) {
			t.Errorf("an invasive mapping remains: %s", invasive)
		}
	}
	lsp := readFile(t, filepath.Join(config, "lua/loomatic/tooling/lsp.lua"))
	if !strings.Contains(lsp, "vim.lsp.config") || !strings.Contains(lsp, "vim.lsp.enable") {
		t.Error("the native Neovim 0.12 LSP API is not used")
	}
	if !strings.Contains(readFile(t, filepath.Join(config, "lua/loomatic/plugins/treesitter.lua")), "https://github.com/neovim-treesitter/nvim-treesitter.git") {
		t.Error("Treesitter does not use the maintained origin")
	}
	var lock map[string]map[string]any
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(config, "lazy-lock.json"))), &lock); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"bufferline.nvim", "fff.nvim", "treesitter-parser-registry", "nvim-treesitter"} {
		if lock[name] == nil {
			t.Errorf("%s is not locked", name)
		}
	}
	if lock["nvim-treesitter"]["branch"] != "main" {
		t.Error("the Treesitter main pin drifted")
	}
	for _, retired := range []string{"LuaSnip", "nvim-lint", "opencode.nvim"} {
		if lock[retired] != nil {
			t.Errorf("%s remains locked", retired)
		}
	}
}
