package dotfiles

// The port of test_nvim_bootstrap.py (#312): the Neovim component and its setup (the Go installer's `doctor`,
// `setup-nvim` and install commands, run from the checkout), the managed config's namespace, IDE flag, language servers
// and lock contract. setup-nvim's own units (the version comparison, the command sequence and its isolated tree, the
// commands' processes and failures, the toolchain minimums) are tools/installer/internal/setupnvim/setupnvim_test.go's
// (#311). The tests that run Neovim itself skip without an nvim on PATH, as the Python's did.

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

// isolatedNvim is a headless Neovim's environment with HOME and every XDG directory under root (no user config or
// state).
func isolatedNvim(t *testing.T, root string, environ []string) []string {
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
	want := "sync setup-nvim: Neovim toolchain is incomplete: neovim 0.11.5 (needs 0.12.0+), curl. Run: installer/sync " +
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
	sources = append(sources, repoPath(t, "tools/installer/internal/setupnvim/setupnvim.go"), repoPath(t, "tests/dotfiles/nvim_runtime_smoke.lua"))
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
	env := isolatedNvim(t, filepath.Join(root, "xdg"), gokit.Env(t))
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
      { 'compose.yaml', 'docker-compose.yml', 'compose.prod.yaml', 'docker-compose.override.yml', 'other.yaml', 'main.tf', 'x.tfvars', 'index.gotmpl', 'page.gohtml' }),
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
	env := isolatedNvim(t, filepath.Join(root, "xdg"), gokit.Env(t))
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
	// TypeScript 7 is its own language server (#663): `tsc --lsp`, which Mason's `tsc` package also brings.
	if _, wrapper := found.Servers["ts_ls"]; wrapper || found.Servers["tsc"] != "tsc" ||
		!slices.Contains(found.Enabled, "tsc") || !slices.Contains(found.MasonPackages, "tsc") {
		t.Errorf("the TypeScript server is not TypeScript's own: servers %v, Mason packages %v", found.Servers, found.MasonPackages)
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
	if !slices.Equal(found.Filetypes, []string{compose, compose, compose, compose, "yaml", "terraform", "terraform-vars", "gotmpl", "gotmpl"}) {
		t.Errorf("filetypes: %v", found.Filetypes)
	}
}

// deprecationFixture records every vim.deprecate call while the config's own setup (Treesitter's too, against a stand-in
// for its plugin), its health check, its yank highlight and its buffer mappings (LSP attach and detach, gitsigns) run,
// and what they leave behind, so a call that did nothing is seen too.
const deprecationFixture = `
local deprecated = {}
vim.deprecate = function(name) deprecated[#deprecated + 1] = name end
for _, name in ipairs { 'mason', 'mason-lspconfig', 'mason-tool-installer' } do
  package.preload[name] = function() return { setup = function() end } end
end
package.preload['nvim-treesitter'] = function() return { setup = function() end } end
package.preload['gitsigns'] = function()
  return setmetatable({}, { __index = function() return function() end end })
end
local ok, result = pcall(function()
  for _, name in ipairs { 'core.options', 'core.diagnostics', 'core.keymaps', 'core.autocmds', 'ide', 'tooling.lsp', 'treesitter' } do
    require('loomatic.' .. name).setup()
  end
  local treesitter = #vim.api.nvim_get_autocmds { group = 'loomatic-treesitter' } > 0
  local reports = 0
  for _, level in ipairs { 'ok', 'warn', 'error', 'info' } do
    local report = vim.health[level]
    vim.health[level] = function(...)
      reports = reports + 1
      return report(...)
    end
  end
  require('loomatic.health').check()
  local buf = vim.api.nvim_get_current_buf()
  vim.api.nvim_buf_set_lines(buf, 0, -1, false, { 'yanked' })
  vim.cmd 'normal! yy'
  local highlighted = #vim.api.nvim_buf_get_extmarks(buf, -1, 0, -1, {}) > 0
  require('loomatic.plugins.git')[1].opts.on_attach(buf)
  vim.lsp.get_client_by_id = function(id) return { id = id, supports_method = function() return true end } end
  vim.api.nvim_exec_autocmds('LspAttach', { buffer = buf, data = { client_id = 1 } })
  local function count() return #vim.api.nvim_get_autocmds { group = 'loomatic-lsp-highlight', buffer = buf } end
  local attached = count()
  vim.api.nvim_exec_autocmds('LspDetach', { buffer = buf, data = { client_id = 1 } })
  local function is_local(lhs) return vim.fn.maparg(lhs, 'n', false, true).buffer == 1 end
  return { treesitter = treesitter, health = reports > 0, highlighted = highlighted, attached = attached, detached = count(), lsp_map = is_local 'grn', git_map = is_local ']c' }
end)
local file = assert(io.open(vim.env.LOOMATIC_TEST_LOG, 'w'))
file:write(vim.json.encode { err = ok and '' or tostring(result), deprecated = table.concat(deprecated, ', '), result = ok and result or nil })
file:close()
vim.cmd 'qall!'
`

func TestTheConfigCallsNothingNeovimDeprecates(t *testing.T) {
	nvim, err := exec.LookPath("nvim")
	if err != nil {
		t.Skip("Neovim executable absent")
	}
	root := tempRoot(t)
	script := writeFile(t, filepath.Join(root, "fixture.lua"), deprecationFixture, 0o644)
	log := filepath.Join(root, "result.json")
	env := gokit.With(isolatedNvim(t, filepath.Join(root, "xdg"), gokit.Env(t)), "LOOMATIC_TEST_LOG="+log)
	done := runDetached(t, root, env, "", nvim, "--headless", "-u", "NONE", "-i", "NONE", "--cmd",
		"set rtp^="+repoPath(t, nvimConfig), "-c", "luafile "+script)
	if done.code != 0 {
		t.Fatalf("nvim failed: %s", done.stderr)
	}
	type outcome struct {
		Treesitter  bool `json:"treesitter"`
		Health      bool `json:"health"`
		Highlighted bool `json:"highlighted"`
		Attached    int  `json:"attached"`
		Detached    int  `json:"detached"`
		LspMap      bool `json:"lsp_map"`
		GitMap      bool `json:"git_map"`
	}
	var found struct {
		Err        string  `json:"err"`
		Deprecated string  `json:"deprecated"`
		Result     outcome `json:"result"`
	}
	if err := json.Unmarshal([]byte(readFile(t, log)), &found); err != nil {
		t.Fatal(err)
	}
	if found.Err != "" {
		t.Fatalf("the config failed: %s", found.Err)
	}
	if found.Deprecated != "" {
		t.Errorf("the config calls what Neovim deprecates: %s", found.Deprecated)
	}
	if want := (outcome{Treesitter: true, Health: true, Highlighted: true, Attached: 4, Detached: 0, LspMap: true, GitMap: true}); found.Result != want {
		t.Errorf("the config's events left %+v, expected %+v", found.Result, want)
	}
}

func TestRuntimeSmokeStopsPrettierdAfterSuccessOrFailure(t *testing.T) {
	smoke := readFile(t, repoPath(t, "tests/dotfiles/nvim_runtime_smoke.lua"))
	run := strings.Index(smoke, "local ok, failure = pcall(function()")
	prepare := strings.Index(smoke, "prettierd.prepare()")
	verify := strings.Index(smoke, "prettierd.verify()")
	stop := strings.Index(smoke, "prettierd.stop()")
	remove := strings.Index(smoke, `vim.fn.delete(root, "rf")`)
	assertFailure := strings.Index(smoke, "assert(ok, failure)")
	if run < 0 || prepare <= run || verify <= prepare || stop <= verify || remove <= stop || assertFailure <= remove {
		t.Fatal("runtime smoke must resolve lazy-loaded Prettierd at formatting time, verify its daemon, then clean up before deleting state or reporting fixture failure")
	}

	nvim, err := exec.LookPath("nvim")
	if err != nil {
		t.Skip("Neovim is not installed")
	}
	root := t.TempDir()
	env := gokit.With(isolatedNvim(t, root, gokit.Env(t)),
		"LOOMATIC_PRETTIERD_HELPER="+repoPath(t, "tests/dotfiles/nvim_smoke_prettierd.lua"))
	done := runDetached(t, root, env, "", nvim, "--headless", "-u", "NONE", "-i", "NONE",
		"-l", repoPath(t, "tests/dotfiles/nvim_smoke_prettierd_test.lua"))
	if done.code != 0 || !strings.Contains(done.stdout+done.stderr, "prettierd lifecycle: all scenarios passed") {
		t.Fatalf("Prettierd lifecycle regression failed (%d): %s%s", done.code, done.stdout, done.stderr)
	}
}

func TestRuntimeSmokeAlwaysDeletesScratchRootAndReportsBothFailures(t *testing.T) {
	nvim, err := exec.LookPath("nvim")
	if err != nil {
		t.Skip("Neovim is not installed")
	}
	root := t.TempDir()
	env := gokit.With(isolatedNvim(t, root, gokit.Env(t)),
		"LOOMATIC_RUNTIME_SMOKE="+repoPath(t, "tests/dotfiles/nvim_runtime_smoke.lua"))
	done := runDetached(t, root, env, "", nvim, "--headless", "-u", "NONE", "-i", "NONE",
		"-l", repoPath(t, "tests/dotfiles/nvim_runtime_cleanup_test.lua"))
	if done.code != 0 || !strings.Contains(done.stdout+done.stderr, "runtime cleanup: fixture and cleanup errors preserved") {
		t.Fatalf("runtime cleanup regression failed (%d): %s%s", done.code, done.stdout, done.stderr)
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
	// The active upstream (#665), under its own name: a home's clone of the archived fork is named nvim-treesitter.
	treesitter := readFile(t, filepath.Join(config, "lua/loomatic/plugins/treesitter.lua"))
	if !strings.Contains(treesitter, "url = 'https://github.com/nvim-treesitter/nvim-treesitter.git'") ||
		!strings.Contains(treesitter, "name = 'nvim-treesitter-upstream'") || strings.Contains(treesitter, "neovim-treesitter/") {
		t.Error("Treesitter does not use the maintained origin")
	}
	// lazy.nvim fails the first file opened when a plugin's dependency is not installed (a first start offline).
	if strings.Contains(treesitter, "dependencies") {
		t.Error("the text objects depend on the Treesitter plugin")
	}
	var lock map[string]map[string]any
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(config, "lazy-lock.json"))), &lock); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"bufferline.nvim", "fff.nvim", "nvim-treesitter-upstream"} {
		if lock[name] == nil {
			t.Errorf("%s is not locked", name)
		}
	}
	if lock["nvim-treesitter-upstream"]["branch"] != "main" {
		t.Error("the Treesitter main pin drifted")
	}
	for _, retired := range []string{"LuaSnip", "nvim-lint", "opencode.nvim", "nvim-treesitter", "treesitter-parser-registry"} {
		if lock[retired] != nil {
			t.Errorf("%s remains locked", retired)
		}
	}
}

// treesitterSyncFixture runs loomatic.treesitter's sync() against stand-ins for lazy.nvim and nvim-treesitter that do
// what the real ones do to the runtime path and the install directory (#391): setup prepends the install directory to
// 'runtimepath'; install looks its modules up through the runtime path (building Neovim's search-path cache), then
// writes each parser as <install_dir>/parser/<language>.so, all but $LOOMATIC_TEST_SKIP's.
const treesitterSyncFixture = `
local skip = vim.env.LOOMATIC_TEST_SKIP or ''
package.preload['lazy'] = function()
  return {
    load = function(opts)
      assert(vim.deep_equal(opts and opts.plugins, { 'nvim-treesitter-upstream' }), 'sync loads ' .. vim.inspect(opts))
      require('loomatic.treesitter').setup()
    end,
  }
end
package.preload['nvim-treesitter'] = function()
  local install_dir
  return {
    setup = function(opts)
      install_dir = vim.fs.normalize(opts.install_dir)
      vim.o.rtp = install_dir .. ',' .. vim.o.rtp
    end,
    install = function(languages)
      vim.api.nvim_get_runtime_file('lua/nvim-treesitter/*.lua', true)
      return {
        wait = function()
          local parser_dir = vim.fs.joinpath(install_dir, 'parser')
          vim.fn.mkdir(parser_dir, 'p')
          local queries_only = require('loomatic.config').treesitter_queries
          for _, language in ipairs(languages) do
            -- A query-only package writes queries, never a parser (nvim-treesitter's need_parser = false).
            if language ~= skip and not vim.list_contains(queries_only, language) then
              vim.fn.writefile({}, vim.fs.joinpath(parser_dir, language .. '.so'))
            end
          end
          return true
        end,
      }
    end,
  }
end
local treesitter = require 'loomatic.treesitter'
local ok, err = pcall(treesitter.sync)
local file = assert(io.open(vim.env.LOOMATIC_TEST_LOG, 'w'))
file:write(vim.json.encode { ok = ok, err = ok and '' or tostring(err), missing = table.concat(treesitter.missing(), ', ') })
file:close()
vim.cmd 'qall!'
`

func TestTreesitterSyncChecksTheParsersItInstalled(t *testing.T) {
	// A first sync (no install directory yet) reports success and leaves every parser visible to the session; a parser
	// the install did not write fails by name even when an older one is elsewhere on the runtime path (tuxedo's
	// ~/.local/share/nvim/site/parser).
	nvim, err := exec.LookPath("nvim")
	if err != nil {
		t.Skip("Neovim executable absent")
	}
	for _, check := range []struct {
		name, skip, stale, err string
	}{
		{name: "fresh install directory"},
		{name: "parser not installed", skip: "yaml", stale: "yaml", err: "Treesitter synchronization left parsers missing: yaml"},
	} {
		t.Run(check.name, func(t *testing.T) {
			root := tempRoot(t)
			script := writeFile(t, filepath.Join(root, "fixture.lua"), treesitterSyncFixture, 0o644)
			env := isolatedNvim(t, filepath.Join(root, "xdg"), gokit.Env(t))
			if check.stale != "" {
				writeFile(t, filepath.Join(root, "xdg/data/nvim/site/parser", check.stale+".so"), "", 0o644)
			}
			log := filepath.Join(root, "result.json")
			done := runDetached(t, root, gokit.With(env, "LOOMATIC_TEST_LOG="+log, "LOOMATIC_TEST_SKIP="+check.skip), "",
				nvim, "--headless", "-u", "NONE", "-i", "NONE", "--cmd", "set rtp^="+repoPath(t, nvimConfig), "-c", "luafile "+script)
			if done.code != 0 {
				t.Fatalf("nvim failed: %s", done.stderr)
			}
			var found struct {
				Ok      bool   `json:"ok"`
				Err     string `json:"err"`
				Missing string `json:"missing"`
			}
			if err := json.Unmarshal([]byte(readFile(t, log)), &found); err != nil {
				t.Fatal(err)
			}
			if check.err == "" {
				if !found.Ok || found.Missing != "" {
					t.Errorf("sync: ok %v, error %q, runtime missing %q", found.Ok, found.Err, found.Missing)
				}
			} else if found.Ok || !strings.HasSuffix(found.Err, check.err) {
				t.Errorf("sync: ok %v, error %q, expected one ending with %q", found.Ok, found.Err, check.err)
			}
		})
	}
}

// forkParsersFixture runs the config's whole setup against stand-ins for lazy.nvim, which calls the Treesitter plugin's
// config callback when $LOOMATIC_TEST_PLUGIN is "installed" (not at all for "missing", after the setup for "late"), and
// for nvim-treesitter, whose setup prepends the install directory to 'runtimepath'. It records the yaml parser and query
// the session finds, the data directories on 'runtimepath' in order, and what a Vim script buffer (its parser is
// Neovim's own) gets.
const forkParsersFixture = `
local plugin = vim.env.LOOMATIC_TEST_PLUGIN
local function config()
  package.preload['nvim-treesitter'] = function()
    return { setup = function(opts) vim.o.rtp = vim.fs.normalize(opts.install_dir) .. ',' .. vim.o.rtp end }
  end
  require('loomatic.treesitter').setup()
end
package.preload['lazy'] = function()
  return { setup = function() if plugin == 'installed' then config() end end }
end
require('loomatic').setup()
if plugin == 'late' then config() end
vim.bo.filetype = 'vim'
local function found(name) return vim.api.nvim_get_runtime_file(name, false)[1] or '' end
local data = vim.fs.normalize(vim.fn.stdpath 'data') .. '/nvim-treesitter'
local directories = vim.tbl_filter(function(entry) return vim.startswith(entry, data) end, vim.split(vim.o.rtp, ','))
local file = assert(io.open(vim.env.LOOMATIC_TEST_LOG, 'w'))
file:write(vim.json.encode {
  parser = found 'parser/yaml.so',
  query = found 'queries/yaml/highlights.scm',
  directories = table.concat(vim.tbl_map(vim.fs.basename, directories), ' '),
  highlighted = vim.treesitter.highlighter.active[vim.api.nvim_get_current_buf()] ~= nil,
  indented = vim.bo.indentexpr:find('loomatic.treesitter', 1, true) ~= nil,
})
file:close()
vim.cmd 'qall!'
`

func TestTheForksParsersServeUntilTheFirstUpstreamInstall(t *testing.T) {
	// A home that had the archived fork (#665) keeps the fork's parsers with the fork's queries after a
	// configuration-only sync, also while upstream's plugin is not installed (a first start offline) and when it arrives
	// later in the session; once upstream has installed parsers, the fork's directory is out of the runtime path. Each
	// directory is there once, upstream's first, although the setup runs twice.
	nvim, err := exec.LookPath("nvim")
	if err != nil {
		t.Skip("Neovim executable absent")
	}
	type outcome struct {
		Parser      string `json:"parser"`
		Query       string `json:"query"`
		Directories string `json:"directories"`
		Highlighted bool   `json:"highlighted"`
		Indented    bool   `json:"indented"`
	}
	for _, check := range []struct {
		name, plugin, installed string
		fork                    bool
		want                    outcome
	}{
		{name: "nothing installed yet", plugin: "installed", fork: true,
			want: outcome{Directories: "nvim-treesitter-upstream nvim-treesitter", Highlighted: true, Indented: true}},
		{name: "plugin not installed", plugin: "missing", fork: true,
			want: outcome{Directories: "nvim-treesitter", Highlighted: true}},
		{name: "plugin installed later", plugin: "late", fork: true,
			want: outcome{Directories: "nvim-treesitter-upstream nvim-treesitter", Highlighted: true, Indented: true}},
		{name: "upstream installed", plugin: "installed", installed: "lua",
			want: outcome{Directories: "nvim-treesitter-upstream", Highlighted: true, Indented: true}},
	} {
		t.Run(check.name, func(t *testing.T) {
			root := tempRoot(t)
			script := writeFile(t, filepath.Join(root, "fixture.lua"), forkParsersFixture, 0o644)
			data := filepath.Join(root, "xdg/data/nvim")
			parser := writeFile(t, filepath.Join(data, "nvim-treesitter/parser/yaml.so"), "", 0o644)
			query := writeFile(t, filepath.Join(data, "nvim-treesitter/queries/yaml/highlights.scm"), "", 0o644)
			if check.installed != "" {
				writeFile(t, filepath.Join(data, "nvim-treesitter-upstream/parser", check.installed+".so"), "", 0o644)
			}
			log := filepath.Join(root, "result.json")
			env := gokit.With(isolatedNvim(t, filepath.Join(root, "xdg"), gokit.Env(t)), "LOOMATIC_TEST_LOG="+log,
				"LOOMATIC_TEST_PLUGIN="+check.plugin)
			done := runDetached(t, root, env, "", nvim, "--headless", "-u", "NONE", "-i", "NONE", "--cmd",
				"set rtp^="+repoPath(t, nvimConfig), "-c", "luafile "+script)
			if done.code != 0 {
				t.Fatalf("nvim failed: %s", done.stderr)
			}
			var found outcome
			if err := json.Unmarshal([]byte(readFile(t, log)), &found); err != nil {
				t.Fatal(err)
			}
			want := check.want
			if check.fork {
				want.Parser, want.Query = parser, query
			}
			if found != want {
				t.Errorf("found %+v, expected %+v", found, want)
			}
		})
	}
}
