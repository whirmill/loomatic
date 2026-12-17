#!/usr/bin/env python3
"""Provision and verify the repo-managed Neovim config in an isolated XDG tree."""

from __future__ import annotations

import argparse
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

from bootstrap import BootstrapError, shlex_quote, version_at_least

# The editor toolchain the nvim component installs from the package lists (docs/package-sources.md, "Package sources",
# rows 22-28): name -> the executables any one of which provides it, and the minimum version its `--version` must
# report (the minimums of the Neovim config's health check, lua/loomatic/config.lua) with the pattern that reads it.
TOOLCHAIN: dict[str, tuple[tuple[str, ...], str | None, str | None]] = {
    "neovim": (("nvim",), "0.12.0", r"NVIM v([0-9]+\.[0-9]+\.[0-9]+)"),
    "tree-sitter": (("tree-sitter",), "0.26.1", r"tree-sitter ([0-9]+\.[0-9]+\.[0-9]+)"),
    "c-compiler": (("cc", "clang", "gcc"), None, None),
    "make": (("make",), None, None),
    "unzip": (("unzip",), None, None),
    "tar": (("tar",), None, None),
    "curl": (("curl",), None, None),
}
INSTALL_COMMAND = "python3 installer/sync.py install --yes --components nvim"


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


def toolchain_problem(name: str) -> str | None:
    """What keeps toolchain entry name from being usable on PATH (None: it is)."""
    commands, minimum, pattern = TOOLCHAIN[name]
    found = next((path for path in map(shutil.which, commands) if path), None)
    if found is None:
        return name
    if minimum is None or pattern is None:
        return None
    try:
        completed = subprocess.run([found, "--version"], capture_output=True, text=True, timeout=30, check=False)
    except (OSError, subprocess.TimeoutExpired):
        return f"{name} (its --version failed; needs {minimum}+)"
    match = re.search(pattern, completed.stdout)
    if completed.returncode != 0 or match is None:
        return f"{name} (its --version failed; needs {minimum}+)"
    if not version_at_least(match.group(1), minimum):
        return f"{name} {match.group(1)} (needs {minimum}+)"
    return None


def validate_toolchain() -> str:
    """The nvim executable, once every toolchain entry is on PATH at its minimum version."""
    missing = [problem for problem in map(toolchain_problem, TOOLCHAIN) if problem]
    if missing:
        raise BootstrapError(
            "Neovim toolchain is incomplete: " + ", ".join(missing) + f". Run: {INSTALL_COMMAND} (on Linux it names "
            "the distribution packages to install with sudo; on macOS the C compiler is xcode-select --install)"
        )
    resolved = shutil.which("nvim")
    if not resolved:
        raise BootstrapError("Neovim passed the toolchain check but its executable could not be resolved")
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
    parser.add_argument("--repo-root", type=Path, default=Path(__file__).resolve().parents[3])
    parser.add_argument("--home", type=Path, default=Path.home(), help="Home whose ~/.local/bin is searched first for the toolchain.")
    parser.add_argument("--xdg-root", type=Path, help="Keep the isolated XDG tree at this path instead of a temporary directory.")
    parser.add_argument("--live", action="store_true", help="Use the current XDG directories instead of an isolated copy.")
    parser.add_argument("--dry-run", action="store_true", help="Validate and print commands without running Neovim.")
    return parser.parse_args(argv)


def execute(args: argparse.Namespace) -> None:
    repo_root = args.repo_root.resolve()
    home = args.home.resolve()
    local_bin = home / ".local/bin"
    os.environ["PATH"] = os.pathsep.join((str(local_bin), os.environ.get("PATH", "")))
    nvim = validate_toolchain()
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
