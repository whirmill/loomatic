#!/usr/bin/env python3
from __future__ import annotations

import contextlib
import io
import json
import os
import re
import shutil
import subprocess
import tempfile
import tomllib
import unittest
from pathlib import Path
from unittest.mock import patch

import setup_nvim

from bootstrap import BootstrapApp, load_manifest, parse_version, version_at_least
from bootstrap_sync import apply_directory_sync_plan, plan_directory_sync
from gate_python import system_path
from setup_nvim import build_nvim_commands, isolated_environment, run_commands


def ensure(condition: bool, message: str) -> None:
    if not condition:
        raise AssertionError(message)


class NvimBootstrapTests(unittest.TestCase):
    def test_numeric_version_parsing_and_comparison(self) -> None:
        ensure(parse_version("0.12.4") == (0, 12, 4), "version parser changed numeric components")
        ensure(version_at_least("0.12.0", "0.12"), "equal padded versions did not compare")
        ensure(version_at_least("0.26.8", "0.26.1"), "newer tree-sitter was rejected")
        ensure(not version_at_least("0.11.5", "0.12.0"), "old Neovim was accepted")

    def test_version_probe_accepts_only_sufficient_output(self) -> None:
        app = BootstrapApp(repo_root=Path("/repo"), home=Path("/home"), manifest={}, dry_run=False)
        config = {
            "detect_commands": ["nvim"],
            "version_command": ["nvim", "--version"],
            "version_regex": r"NVIM v([0-9]+\.[0-9]+\.[0-9]+)",
            "minimum_version": "0.12.0",
            "_resolved_detect_command": "/test/nvim",
        }
        with patch.object(
            app.runner,
            "run",
            return_value=subprocess.CompletedProcess(["nvim"], 0, "NVIM v0.11.5\n", ""),
        ):
            ensure(not app.dependency_command_check_passes(config), "old Neovim passed the version probe")
        with patch.object(
            app.runner,
            "run",
            return_value=subprocess.CompletedProcess(["nvim"], 0, "NVIM v0.12.4\n", ""),
        ):
            ensure(app.dependency_command_check_passes(config), "supported Neovim failed the version probe")

    def test_package_install_reprobes_then_uses_linux_fallback(self) -> None:
        manifest = {
            "dependencies": {
                "neovim": {
                    "minimum_version": "0.12.0",
                    "fallback_installer": {"linux": "upstream"},
                    "installers": {
                        "apt-get": {"method": "package", "package": "neovim"},
                        "upstream": {"method": "archive-release"},
                    },
                }
            }
        }
        app = BootstrapApp(repo_root=Path("/repo"), home=Path("/home"), manifest=manifest, dry_run=False)
        app.platform.key = "linux"
        # The package step needs sudo: without this the run asks the machine's own `sudo -n true`, and where sudo wants
        # a password (tuxedo) it skips apt-get and goes straight to the fallback, whatever the probes say.
        app.sudo_usable = lambda: True  # type: ignore[method-assign]
        probes = iter((False, False, True))
        installers: list[str] = []
        app.is_dependency_present = lambda *_args: next(probes)  # type: ignore[method-assign]
        app.select_dependency_installer = lambda _config: ("apt-get", manifest["dependencies"]["neovim"]["installers"]["apt-get"])  # type: ignore[method-assign]
        app.run_dependency_installer = lambda _name, installer, _config: installers.append(installer)  # type: ignore[method-assign]
        app.install_dependency("neovim")
        ensure(installers == ["apt-get", "upstream"], f"unexpected installer order: {installers}")

    def test_version_probe_prefers_user_local_fallback(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw)
            local_nvim = home / ".local/bin/nvim"
            local_nvim.parent.mkdir(parents=True)
            local_nvim.write_text("fallback\n", encoding="utf-8")
            config = {
                "detect_commands": ["nvim"],
                "version_command": ["nvim", "--version"],
                "version_regex": r"NVIM v([0-9]+\.[0-9]+\.[0-9]+)",
                "minimum_version": "0.12.0",
            }
            app = BootstrapApp(repo_root=Path("/repo"), home=home, manifest={}, dry_run=False)

            def probe(command: list[str], **_kwargs: object) -> subprocess.CompletedProcess[str]:
                version = "0.12.6" if command[0] == str(local_nvim) else "0.11.5"
                return subprocess.CompletedProcess(command, 0, f"NVIM v{version}\n", "")

            with patch("shutil.which", return_value="/usr/bin/nvim"), patch.object(app.runner, "run", side_effect=probe):
                ensure(app.is_dependency_present("neovim", config), "user-local verified fallback lost to old system Neovim")

    def test_doctor_filters_components_and_dependencies(self) -> None:
        manifest = {
            "components": {"nvim": {"kind": "sync", "sync_roots": []}, "git": {"kind": "sync", "sync_roots": []}},
            "dependencies": {"neovim": {}, "git": {}},
        }
        app = BootstrapApp(repo_root=Path("/repo"), home=Path("/home"), manifest=manifest, dry_run=True)
        report = app.doctor(components=["nvim"], dependencies=["neovim"])
        ensure(set(report["components"]) == {"nvim"}, "doctor ignored component filter")
        ensure(set(report["dependencies"]) == {"neovim"}, "doctor ignored dependency filter")

    def test_setup_command_assembly_and_isolation(self) -> None:
        commands = build_nvim_commands("/test/nvim", Path("/tmp/health.txt"))
        joined = [" ".join(command) for command in commands]
        ensure(len(commands) == 3, "base setup command sequence changed")
        ensure(any("Lazy! sync" in command for command in joined), "Lazy sync is missing")
        ensure(any("loomatic.tooling" in command for command in joined), "Mason/tooling sync hook is missing")
        ensure(any("loomatic.treesitter" in command for command in joined), "Treesitter sync hook is missing")
        ensure(any("checkhealth loomatic" in command for command in joined), "loomatic health check is missing")
        smoke_commands = build_nvim_commands("/test/nvim", Path("/tmp/health.txt"), Path("/repo/scripts/nvim_runtime_smoke.lua"))
        ensure(len(smoke_commands) == 4 and "nvim_runtime_smoke.lua" in " ".join(smoke_commands[-1]), "runtime smoke is missing")

        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw)
            source = root / "source"
            source.mkdir()
            (source / "init.lua").write_text("return true\n", encoding="utf-8")
            xdg = root / "xdg"
            env = isolated_environment(xdg, source)
            ensure(Path(env["XDG_CONFIG_HOME"]) / "nvim/init.lua" == xdg / "config/nvim/init.lua", "wrong isolated config path")
            ensure((xdg / "config/nvim/init.lua").is_file(), "config was not copied into isolated XDG root")
            ensure(Path(env["HOME"]).is_relative_to(xdg), "isolated setup retained the real HOME")

    def test_setup_commands_execute_and_stop_on_failure(self) -> None:
        nvim = shutil.which("nvim")
        if not nvim:
            print("Neovim executable absent; command integration check skipped")
            return
        with tempfile.TemporaryDirectory(prefix="nvim-setup-fixture-") as raw:
            root = Path(raw)
            source = root / "source"
            health = source / "lua/loomatic/health.lua"
            health.parent.mkdir(parents=True)
            (source / "init.lua").write_text(
                """
local function log(stage)
  local file = assert(io.open(vim.env.LOOMATIC_TEST_LOG, 'a'))
  file:write(stage .. '\\n')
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
""",
                encoding="utf-8",
            )
            health.write_text("return {check = function() vim.health.start('fixture'); vim.health.ok('ready') end}\n", encoding="utf-8")
            smoke = root / "runtime]] smoke.lua"
            smoke.write_text(
                "assert(vim.g.fixture_setup_seen == nil, 'runtime smoke reused setup process'); "
            "local f = assert(io.open(vim.env.LOOMATIC_TEST_LOG, 'a')); f:write('runtime\\n'); f:close()\n",
                encoding="utf-8",
            )
            env = isolated_environment(root / "xdg", source)
            log_path = root / "events.txt"
            env.update({"LOOMATIC_TEST_LOG": str(log_path), "LOOMATIC_TEST_FAIL": ""})
            report = root / "health report.txt"
            commands = build_nvim_commands(nvim, report, smoke)
            run_commands(commands, env=env, dry_run=False)
            events = log_path.read_text(encoding="utf-8").splitlines()
            ensure(events == ["init", "lazy", "init", "tooling", "treesitter", "init", "smoke", "init", "runtime"], f"wrong process/order: {events}")
            ensure(report.is_file(), "health report was not written to path with spaces")

            for failing_stage, expected in (("lazy", ["init", "lazy"]), ("treesitter", ["init", "lazy", "init", "tooling", "treesitter"])):
                log_path.unlink()
                failed_env = env | {"LOOMATIC_TEST_FAIL": failing_stage}
                try:
                    run_commands(commands, env=failed_env, dry_run=False)
                except Exception as error:
                    ensure("Neovim setup command failed" in str(error), f"unclear {failing_stage} failure: {error}")
                else:
                    raise AssertionError(f"{failing_stage} failure was ignored")
                ensure(log_path.read_text(encoding="utf-8").splitlines() == expected, f"steps continued after {failing_stage} failure")

    def test_namespace_is_loomatic(self) -> None:
        root = Path(__file__).resolve().parents[2]
        config_root = root / "dotfiles/nvim/.config/nvim"
        ensure(not (config_root / "lua/dotfiles").exists(), "the retired lua/dotfiles namespace is still tracked")
        ensure((config_root / "lua/loomatic/init.lua").is_file(), "the lua/loomatic namespace is missing")

        leftovers = []
        sources = sorted(config_root.rglob("*")) + [root / "installer/lib/loomatic_installer/setup_nvim.py", root / "tests/dotfiles/nvim_runtime_smoke.lua"]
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
        manifest = load_manifest(root / "installer/manifest.toml")
        [sync_root] = [item for item in manifest["components"]["nvim"]["sync_roots"] if item["target"] == "~/.config/nvim"]
        ensure(sync_root["type"] == "dir", "the nvim sync root is no longer a directory sync")
        with tempfile.TemporaryDirectory(prefix="nvim-namespace-sync-") as raw:
            target = Path(raw) / "home/.config/nvim"
            old_module = target / "lua/dotfiles/ide.lua"
            old_module.parent.mkdir(parents=True)
            old_module.write_text("vim.g.dotfiles_ide = 1\n", encoding="utf-8")
            plan = plan_directory_sync(
                root / sync_root["source"], target, delete=bool(sync_root.get("delete")), exclude=sync_root.get("exclude", [])
            )
            apply_directory_sync_plan(plan)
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
            (root / "empty-config").mkdir()
            env = isolated_environment(root / "xdg", root / "empty-config")
            for flag, expected in cases.items():
                log_path = root / "events.txt"
                log_path.unlink(missing_ok=True)
                log_path.touch()
                command = [nvim, "--headless", "-u", "NONE", "-i", "NONE", "--cmd", f"set rtp^={config_root}"]
                if flag:
                    command += ["--cmd", flag]
                command += ["-c", f"luafile {script}"]
                completed = subprocess.run(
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
            (root / "empty-config").mkdir()
            env = isolated_environment(root / "xdg", root / "empty-config")
            bin_dir = root / "bin"
            bin_dir.mkdir()
            # Two opt-in servers and two default ones are installed; Mason's bin is empty.
            for name in ("gopls", "terraform-ls", "basedpyright-langserver", "taplo"):
                (bin_dir / name).write_text("#!/bin/sh\nexit 0\n")
                (bin_dir / name).chmod(0o755)
            path = system_path(bin_dir)
            log_path = root / "result.json"
            completed = subprocess.run(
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
        # The toolchain comes from the nvim component's package lists (#171, 8a), not manifest dependencies: setup_nvim
        # checks it on PATH (the home's ~/.local/bin first), Neovim and the tree-sitter CLI at their minimums, and
        # names the component install for what is missing or too old.
        root = Path(__file__).resolve().parents[2]
        with tempfile.TemporaryDirectory() as raw:
            # Resolved: setup_nvim prints the resolved home (macOS's temporary directory is behind /var -> /private/var).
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
                out, err = io.StringIO(), io.StringIO()
                with patch.dict(os.environ, {"PATH": str(tools)}), contextlib.redirect_stdout(out), \
                        contextlib.redirect_stderr(err):
                    code = setup_nvim.main(["--repo-root", str(root), "--home", str(home), "--dry-run", *argv])
                return code, out.getvalue(), err.getvalue()

            code, out, err = setup()
            self.assertEqual((code, out), (1, ""), err)
            self.assertEqual(err.strip(), "setup_nvim.py: Neovim toolchain is incomplete: neovim 0.11.5 (needs 0.12.0+), "
                             "curl. Run: python3 installer/sync.py install --yes --components nvim (on Linux it names the "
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

    def test_the_toolchain_minimums_match_the_health_check_and_come_with_the_nvim_component(self) -> None:
        root = Path(__file__).resolve().parents[2]
        config = (root / "dotfiles/nvim/.config/nvim/lua/loomatic/config.lua").read_text(encoding="utf-8")
        toolchain = setup_nvim.TOOLCHAIN
        for name, key in (("neovim", "minimum_nvim"), ("tree-sitter", "minimum_tree_sitter_cli")):
            minimum = re.search(rf"M\.{key} = {{ ([0-9]+), ([0-9]+), ([0-9]+) }}", config)
            ensure(minimum is not None, f"config.lua has no {key}")
            ensure(toolchain[name][1] == ".".join(minimum.groups()), f"{name} minimum drifted from config.lua")
        ensure((toolchain["neovim"][1], toolchain["tree-sitter"][1]) == ("0.12.0", "0.26.1"), "toolchain minimums drifted")
        # Each toolchain entry is one of the nvim component's package-list entries on both platforms (the macOS C
        # compiler is the Xcode Command Line Tools, a manual step; Homebrew's CLI formula is tree-sitter-cli).
        manifest = tomllib.loads((root / "installer/manifest.toml").read_text())
        packages = manifest["components"]["nvim"]["packages"]
        brew = {"neovim": "neovim", "tree-sitter": "tree-sitter-cli", "make": "make", "unzip": "unzip", "tar": "gnu-tar",
                "curl": "curl"}
        distro = {**brew, "tar": "tar", "c-compiler": "base-devel"}
        ensure(set(distro) == set(toolchain), f"toolchain entries: {sorted(toolchain)}")
        ensure(set(brew.values()) <= set(packages["brew"]), f"brew: {packages['brew']}")
        ensure(set(distro.values()) <= set(packages["distro"]), f"distro: {packages['distro']}")
        for name in set(toolchain) - {"curl"}:  # curl stays a dependency while nvm requires it
            ensure(name not in manifest["dependencies"], f"{name} is still a manifest dependency")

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
