#!/usr/bin/env python3
"""The Neovim configuration and its setup (the nvim component). The installer parts run the Go installer from the
checkout (#311: loomatic_testkit.go_installer; skipped without the pinned Go); setup-nvim's own units (the version
comparison, the command sequence and its isolated tree, the commands' processes and failures, the toolchain minimums)
are Go tests in tools/installer/internal/setupnvim/setupnvim_test.go."""
from __future__ import annotations

import json
import os
import re
import shutil
import tempfile
import tomllib
import unittest
from pathlib import Path

from detached import run_detached
from gate_python import system_path
from loomatic_testkit import go_installer


def ensure(condition: bool, message: str) -> None:
    if not condition:
        raise AssertionError(message)


def isolated_environment(root: Path) -> dict[str, str]:
    """A headless Neovim's environment with HOME and every XDG directory inside root (no user config or state)."""
    env = os.environ | {"HOME": str(root / "home")}
    for name in ("CONFIG", "DATA", "STATE", "CACHE"):
        env[f"XDG_{name}_HOME"] = str(root / name.lower())
    (root / "home").mkdir(parents=True, exist_ok=True)
    return env


class NvimBootstrapTests(unittest.TestCase):
    def test_doctor_filters_components(self) -> None:
        # The dependency filter retired with the dependency engine (#239).
        with tempfile.TemporaryDirectory(prefix="nvim-doctor-") as raw:
            done = go_installer.run("doctor", "--home", raw, "--components", "nvim", "--format", "json")
        report = json.loads(done.stdout)
        ensure(set(report["components"]) == {"nvim"}, "doctor ignored component filter")

    def test_namespace_is_loomatic(self) -> None:
        root = Path(__file__).resolve().parents[2]
        config_root = root / "dotfiles/nvim/.config/nvim"
        ensure(not (config_root / "lua/dotfiles").exists(), "the retired lua/dotfiles namespace is still tracked")
        ensure((config_root / "lua/loomatic/init.lua").is_file(), "the lua/loomatic namespace is missing")

        leftovers = []
        sources = sorted(config_root.rglob("*")) + [root / "tools/installer/internal/setupnvim/setupnvim.go",
                                                root / "tests/dotfiles/nvim_runtime_smoke.lua"]
        for path in sources:
            if not path.is_file() or path.name == "lazy-lock.json":
                continue
            label = path.relative_to(config_root).as_posix() if path.is_relative_to(config_root) else path.name
            for line in path.read_text(encoding="utf-8").splitlines():
                # The repository paths of the config and the smoke (dotfiles/nvim, tests/dotfiles, #174) are not the
                # retired namespace.
                if "dotfiles" in re.sub(r"\b(?:tests/)?dotfiles/(?=nvim/|nvim_runtime_smoke\.lua)", "", line):
                    leftovers.append(f"{label}: {line.strip()}")
        ensure(not leftovers, "dotfiles identifiers remain in the Neovim namespace:\n" + "\n".join(leftovers))

    def test_sync_removes_an_installed_dotfiles_namespace(self) -> None:
        root = Path(__file__).resolve().parents[2]
        manifest = tomllib.loads((root / "installer/manifest.toml").read_text(encoding="utf-8"))
        [sync_root] = [item for item in manifest["components"]["nvim"]["sync_roots"] if item["target"] == "~/.config/nvim"]
        ensure(sync_root["type"] == "dir", "the nvim sync root is no longer a directory sync")
        with tempfile.TemporaryDirectory(prefix="nvim-namespace-sync-") as raw:
            target = Path(raw) / "home/.config/nvim"
            old_module = target / "lua/dotfiles/ide.lua"
            old_module.parent.mkdir(parents=True)
            old_module.write_text("vim.g.dotfiles_ide = 1\n", encoding="utf-8")
            go_installer.run("install", "--yes", "--skip-dependency-install", "--home", str(Path(raw) / "home"),
                             "--components", "nvim")
            ensure(not (target / "lua/dotfiles").exists(), "syncing nvim left the installed lua/dotfiles tree behind")
            ensure((target / "lua/loomatic/ide.lua").is_file(), "syncing nvim did not install lua/loomatic")

    def test_ide_accepts_current_and_transition_flags(self) -> None:
        nvim = shutil.which("nvim")
        if not nvim:
            self.skipTest("Neovim executable absent")
        config_root = Path(__file__).resolve().parents[2] / "dotfiles/nvim/.config/nvim"
        fixture = """
local function record(event)
  local file = assert(io.open(vim.env.LOOMATIC_TEST_LOG, 'a'))
  file:write(event .. '\\n')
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
"""
        cases = {
            "": ["select:plain"],
            "let g:loomatic_ide = 1": ["layout", "select:ide"],
            "let g:dotfiles_ide = 1": ["select:plain"],  # the flag's name before the rename: no longer read
        }
        with tempfile.TemporaryDirectory(prefix="nvim-ide-flag-") as raw:
            root = Path(raw)
            script = root / "fixture.lua"
            script.write_text(fixture, encoding="utf-8")
            env = isolated_environment(root / "xdg")
            for flag, expected in cases.items():
                log_path = root / "events.txt"
                log_path.unlink(missing_ok=True)
                log_path.touch()
                command = [nvim, "--headless", "-u", "NONE", "-i", "NONE", "--cmd", f"set rtp^={config_root}"]
                if flag:
                    command += ["--cmd", flag]
                command += ["-c", f"luafile {script}"]
                completed = run_detached(
                    command, env=env | {"LOOMATIC_TEST_LOG": str(log_path)}, text=True, capture_output=True, timeout=60, check=False
                )
                ensure(completed.returncode == 0, f"nvim failed for {flag or 'no flag'}: {completed.stderr}")
                events = log_path.read_text(encoding="utf-8").splitlines()
                ensure(events == expected, f"IDE flag {flag or '(none)'} produced {events}, expected {expected}")

    def test_language_servers_enable_only_with_their_executables(self) -> None:
        """Each server is enabled while its executable is on PATH; a default one also while Mason installs it, an
        opt-in one never: Mason gets no package for it."""
        nvim = shutil.which("nvim")
        if not nvim:
            self.skipTest("Neovim executable absent")
        config_root = Path(__file__).resolve().parents[2] / "dotfiles/nvim/.config/nvim"
        fixture = """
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
"""
        opt_in = {"rust_analyzer", "gopls", "terraformls", "postgres_lsp", "tailwindcss"}
        with tempfile.TemporaryDirectory(prefix="nvim-lsp-enable-") as raw:
            root = Path(raw)
            script = root / "fixture.lua"
            script.write_text(fixture, encoding="utf-8")
            env = isolated_environment(root / "xdg")
            bin_dir = root / "bin"
            bin_dir.mkdir()
            # Two opt-in servers and two default ones are installed; Mason's bin is empty.
            for name in ("gopls", "terraform-ls", "basedpyright-langserver", "taplo"):
                (bin_dir / name).write_text("#!/bin/sh\nexit 0\n")
                (bin_dir / name).chmod(0o755)
            path = system_path(bin_dir)
            log_path = root / "result.json"
            completed = run_detached(
                [nvim, "--headless", "-u", "NONE", "-i", "NONE", "--cmd", f"set rtp^={config_root}", "-c", f"luafile {script}"],
                env=env | {"PATH": path, "LOOMATIC_TEST_LOG": str(log_path)}, text=True, capture_output=True, timeout=60,
                check=False,
            )
            ensure(completed.returncode == 0, f"nvim failed: {completed.stderr}")
            result = json.loads(log_path.read_text(encoding="utf-8"))
            servers = result["servers"]
            on_path = {name for name, executable in servers.items() if shutil.which(executable, path=path)}
        defaults = set(result["defaults"])
        ensure(set(servers) == defaults | opt_in, f"servers are neither default nor opt-in: {sorted(set(servers) - defaults)}")
        ensure(not defaults & opt_in, f"an opt-in server has a Mason package: {sorted(defaults & opt_in)}")
        ensure({"gopls", "terraformls", "basedpyright", "taplo"} <= on_path, f"fixture executables not found: {on_path}")
        expected = sorted(defaults | (opt_in & on_path))
        ensure(result["enabled"] == expected, f"enabled {result['enabled']}, expected {expected}")
        ensure(not opt_in & set(result["mason_servers"]), f"Mason installs an opt-in server: {result['mason_servers']}")
        ensure(set(result["mason_servers"]) == defaults - on_path, f"Mason servers: {result['mason_servers']}")
        ensure("basedpyright" not in result["mason_servers"] and "taplo" not in result["mason_packages"],
               "Mason installs a server that is already on PATH")
        ensure(result["ruff_hover"] is False, "ruff answers hover beside basedpyright")
        ensure(result["basedpyright"] == {"basedpyright": {"disableOrganizeImports": True}}, f"basedpyright: {result['basedpyright']}")
        ensure(result["python"] == ["ruff_format"], f"Python formatter: {result['python']}")
        compose = "yaml.docker-compose"
        ensure(result["filetypes"] == [compose, compose, compose, compose, "yaml", "terraform", "terraform-vars"],
               f"filetypes the servers attach to: {result['filetypes']}")

    def test_setup_nvim_checks_the_toolchain_on_path_and_names_the_component_install(self) -> None:
        # The toolchain comes from the nvim component's package lists (#171, 8a), not manifest dependencies: setup-nvim
        # checks it on PATH (the home's ~/.local/bin first), Neovim and the tree-sitter CLI at their minimums, and
        # names the component install for what is missing or too old.
        root = Path(__file__).resolve().parents[2]
        with tempfile.TemporaryDirectory() as raw:
            # Resolved: setup-nvim prints the resolved home (macOS's temporary directory is behind /var -> /private/var).
            tools, home = Path(raw).resolve() / "tools", Path(raw).resolve() / "home"
            tools.mkdir()
            (home / ".local/bin").mkdir(parents=True)

            def tool(name: str, output: str = "", where: Path = tools) -> None:
                (where / name).write_text(f"#!/bin/sh\necho '{output}'\n")
                (where / name).chmod(0o755)

            for name in ("cc", "make", "unzip", "tar"):
                tool(name)
            tool("nvim", "NVIM v0.11.5")
            tool("tree-sitter", "tree-sitter 0.27.2 (abc)")

            def setup(*argv: str) -> tuple[int, str, str]:
                done = go_installer.run("setup-nvim", "--repo-root", str(root), "--home", str(home), "--dry-run", *argv,
                                        env=os.environ | {"PATH": str(tools)}, check=False)
                return done.returncode, done.stdout, done.stderr

            code, out, err = setup()
            self.assertEqual((code, out), (1, ""), err)
            self.assertEqual(err.strip(), "sync setup-nvim: Neovim toolchain is incomplete: neovim 0.11.5 (needs 0.12.0+), "
                             "curl. Run: installer/sync install --yes --components nvim (on Linux it names the "
                             "distribution packages to install with sudo; on macOS the C compiler is xcode-select "
                             "--install)")
            # The home's ~/.local/bin comes first: a newer Neovim there passes; curl from PATH completes the toolchain.
            tool("nvim", "NVIM v0.12.6", where=home / ".local/bin")
            tool("curl")
            code, out, err = setup()
            self.assertEqual(code, 0, err)
            self.assertIn(f"[setup-nvim] $ {home / '.local/bin/nvim'} --headless", out)
            # An old tree-sitter CLI fails as Neovim does.
            tool("tree-sitter", "tree-sitter 0.25.0")
            code, out, err = setup()
            self.assertEqual(code, 1)
            self.assertIn("incomplete: tree-sitter 0.25.0 (needs 0.26.1+). Run:", err)

    def test_neovim_source_and_lock_contract(self) -> None:
        root = Path(__file__).resolve().parents[2]
        config_root = root / "dotfiles/nvim/.config/nvim"
        cheatsheet = config_root / "CHEATSHEET.md"
        ensure(cheatsheet.is_file(), "Neovim cheatsheet is missing")
        ensure("<leader>sc" in cheatsheet.read_text(encoding="utf-8"), "command picker is missing from the cheatsheet")
        init = (config_root / "init.lua").read_text(encoding="utf-8")
        ensure(len(init.splitlines()) <= 30, "init.lua is no longer a minimal bootstrap")
        ensure("require('loomatic').setup()" in init, "init.lua does not delegate to loomatic.setup")

        required_modules = {
            "lua/loomatic/config.lua",
            "lua/loomatic/health.lua",
            "lua/loomatic/ide.lua",
            "lua/loomatic/statusline.lua",
            "lua/loomatic/tooling/lsp.lua",
            "lua/loomatic/plugins/treesitter.lua",
        }
        ensure(all((config_root / path).is_file() for path in required_modules), "custom Neovim modules are incomplete")

        plugin_index = (config_root / "lua/loomatic/plugins/init.lua").read_text(encoding="utf-8")
        plugin_imports = re.findall(r"import = 'loomatic\.plugins\.([a-z_]+)'", plugin_index)
        ensure(plugin_imports, "Neovim plugin index has no imports")
        ensure("workflow" not in plugin_imports, "retired OpenCode workflow import remains")
        ensure(
            all((config_root / f"lua/loomatic/plugins/{name}.lua").is_file() for name in plugin_imports),
            "Neovim plugin index imports a missing module",
        )

        runtime_smoke = (root / "tests/dotfiles/nvim_runtime_smoke.lua").read_text(encoding="utf-8")
        ensure('" oa"' not in runtime_smoke, "runtime smoke still expects retired OpenCode mapping")

        tracked_text = "\n".join(
            path.read_text(encoding="utf-8", errors="ignore")
            for path in config_root.rglob("*")
            if path.is_file() and path.name != "lazy-lock.json"
        )
        lowered = tracked_text.lower()
        ensure("kickstart" not in lowered, "Kickstart reference remains in the Neovim snapshot")
        for retired in ("luasnip", "nvim-lint", "opencode", "termopen(", "require('lspconfig')"):
            ensure(retired.lower() not in lowered, f"retired Neovim path remains: {retired}")
        for invasive in ("'<C-a>'", "'<C-x>'", "[';']", "[',']", "'<S-h>'", "'<S-l>'"):
            ensure(invasive not in tracked_text, f"invasive mapping remains: {invasive}")

        lsp = (config_root / "lua/loomatic/tooling/lsp.lua").read_text(encoding="utf-8")
        ensure("vim.lsp.config" in lsp and "vim.lsp.enable" in lsp, "native Neovim 0.12 LSP API is not used")
        treesitter = (config_root / "lua/loomatic/plugins/treesitter.lua").read_text(encoding="utf-8")
        ensure(
            "https://github.com/neovim-treesitter/nvim-treesitter.git" in treesitter,
            "Treesitter does not use the maintained origin",
        )

        lock = json.loads((config_root / "lazy-lock.json").read_text(encoding="utf-8"))
        ensure("bufferline.nvim" in lock, "Bufferline is not locked")
        ensure("fff.nvim" in lock, "fff.nvim is not locked")
        ensure("treesitter-parser-registry" in lock, "Treesitter parser registry is not locked")
        ensure("nvim-treesitter" in lock and lock["nvim-treesitter"]["branch"] == "main", "Treesitter main pin drifted")
        ensure(
            "LuaSnip" not in lock and "nvim-lint" not in lock and "opencode.nvim" not in lock,
            "retired plugins remain locked",
        )


if __name__ == "__main__":
    unittest.main()
