#!/usr/bin/env python3
"""Provision and verify the repo-managed Neovim config in an isolated XDG tree."""

from __future__ import annotations

import argparse
import json
import os
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

from bootstrap import BootstrapApp, BootstrapError, load_manifest, shlex_quote


TOOLCHAIN_DEPENDENCIES = ("neovim", "tree-sitter", "c-compiler", "make", "unzip", "tar", "curl")


def build_nvim_commands(nvim: str, health_report: Path, runtime_smoke: Path | None = None) -> list[list[str]]:
    smoke = (
        "assert(not vim.version.lt(vim.version(), {0, 12, 0}), 'Neovim 0.12+ required'); "
        "require('loomatic'); "
        "for _, name in ipairs({'Ide','IdeLazygit','IdeCodex','IdeToggleMinimap'}) do "
        "assert(vim.fn.exists(':' .. name) == 2, name .. ' command missing') end"
    )

    def guarded(body: str) -> str:
        return (
            "local ok, err = xpcall(function() " + body + " end, debug.traceback); "
            "if not ok then vim.api.nvim_err_writeln(tostring(err)); vim.cmd('cquit 1') end"
        )

    health_path = json.dumps(str(health_report), ensure_ascii=False)
    commands = [
        [nvim, "--headless", "+lua " + guarded("vim.cmd('Lazy! sync')"), "+qall"],
        [nvim, "--headless", "+lua " + guarded("require('loomatic.tooling').sync(); require('loomatic.treesitter').sync()"), "+qall"],
        [nvim, "--headless", "+lua " + guarded(
            "vim.cmd('checkhealth loomatic'); "
            f"vim.cmd('write! ' .. vim.fn.fnameescape({health_path})); " + smoke
        ), "+qall"],
    ]
    if runtime_smoke is not None:
        smoke_path = json.dumps(str(runtime_smoke), ensure_ascii=False)
        commands.append([nvim, "--headless", "+lua " + guarded(f"dofile({smoke_path})"), "+qall"])
    return commands


def isolated_environment(root: Path, config_source: Path) -> dict[str, str]:
    config_home = root / "config"
    target = config_home / "nvim"
    sandbox_home = root / "home"
    config_home.mkdir(parents=True, exist_ok=True)
    sandbox_home.mkdir(parents=True, exist_ok=True)
    shutil.copytree(config_source, target, symlinks=True)
    env = os.environ.copy()
    env.update(
        {
            "HOME": str(sandbox_home),
            "XDG_CONFIG_HOME": str(config_home),
            "XDG_DATA_HOME": str(root / "data"),
            "XDG_STATE_HOME": str(root / "state"),
            "XDG_CACHE_HOME": str(root / "cache"),
        }
    )
    return env


def validate_toolchain(repo_root: Path, home: Path) -> str:
    manifest = load_manifest(repo_root / "config/bootstrap.toml")
    app = BootstrapApp(repo_root=repo_root, home=home, manifest=manifest, dry_run=False)
    missing = [name for name in TOOLCHAIN_DEPENDENCIES if not app.is_dependency_present(name, app.dependencies[name])]
    if missing:
        raise BootstrapError(
            "Neovim toolchain is incomplete: "
            + ", ".join(missing)
            + ". Run: python3 scripts/bootstrap.py deps install --dependencies nvim --yes"
        )
    resolved = shutil.which("nvim")
    local = home / ".local/bin/nvim"
    if not resolved and local.is_file():
        resolved = str(local)
    if not resolved:
        raise BootstrapError("Neovim passed the manifest probe but its executable could not be resolved")
    return resolved


def run_commands(commands: list[list[str]], *, env: dict[str, str], dry_run: bool) -> None:
    for command in commands:
        print("[setup-nvim] $ " + " ".join(shlex_quote(part) for part in command))
        if dry_run:
            continue
        completed = subprocess.run(command, env=env, text=True, check=False)
        if completed.returncode != 0:
            raise BootstrapError(f"Neovim setup command failed ({completed.returncode}): {command[1:]}")


def parse_args(argv: list[str]) -> argparse.Namespace:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repo-root", type=Path, default=Path(__file__).resolve().parents[1])
    parser.add_argument("--home", type=Path, default=Path.home(), help="Home used for dependency probes only.")
    parser.add_argument("--xdg-root", type=Path, help="Keep the isolated XDG tree at this path instead of a temporary directory.")
    parser.add_argument("--live", action="store_true", help="Use the current XDG directories instead of an isolated copy.")
    parser.add_argument("--dry-run", action="store_true", help="Validate and print commands without running Neovim.")
    return parser.parse_args(argv)


def execute(args: argparse.Namespace) -> None:
    repo_root = args.repo_root.resolve()
    home = args.home.resolve()
    local_bin = home / ".local/bin"
    os.environ["PATH"] = os.pathsep.join((str(local_bin), os.environ.get("PATH", "")))
    nvim = validate_toolchain(repo_root, home)
    config_source = repo_root / "dotfiles/nvim/.config/nvim"
    if not config_source.is_dir():
        raise BootstrapError(f"Neovim config source is missing: {config_source}")

    if args.live:
        if args.xdg_root:
            raise BootstrapError("--live and --xdg-root are mutually exclusive")
        health_report = Path(tempfile.gettempdir()) / "loomatic-nvim-health.txt"
        run_commands(
            build_nvim_commands(nvim, health_report, repo_root / "tests/dotfiles/nvim_runtime_smoke.lua"),
            env=os.environ.copy(),
            dry_run=args.dry_run,
        )
        return

    def run_isolated(root: Path) -> None:
        if root.exists():
            if any(root.iterdir()):
                raise BootstrapError(f"Refusing to reuse non-empty isolated XDG root: {root}")
        else:
            root.mkdir(parents=True)
        env = isolated_environment(root, config_source)
        health_report = root / "loomatic-health.txt"
        run_commands(
            build_nvim_commands(nvim, health_report, repo_root / "tests/dotfiles/nvim_runtime_smoke.lua"),
            env=env,
            dry_run=args.dry_run,
        )

    if args.xdg_root:
        run_isolated(args.xdg_root.resolve())
    else:
        with tempfile.TemporaryDirectory(prefix="loomatic-nvim-xdg-") as raw_root:
            run_isolated(Path(raw_root))


def main(argv: list[str] | None = None) -> int:
    try:
        execute(parse_args(argv or sys.argv[1:]))
    except (BootstrapError, OSError) as error:
        print(f"setup_nvim.py: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
