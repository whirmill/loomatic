#!/usr/bin/env python3
from __future__ import annotations

import os
import subprocess
import sys
import tempfile
from pathlib import Path
import tomllib
import unittest

from fixture_tree import copy_fixture_repo
from render_codex_config import MANAGED_MARKER


def fail(message: str) -> None:
    print(f"[test_bootstrap_symlink_safety] {message}", file=sys.stderr)
    raise SystemExit(1)


def log(message: str) -> None:
    print(f"[test_bootstrap_symlink_safety] {message}")


def run_bootstrap(repo: Path, home: Path, packages: str | None = None) -> None:
    env = os.environ.copy()
    env["HOME"] = str(home)
    # The default components include rex: never run the real Rex CLI (rex skill setup) from a test.
    env["LOOMATIC_REX_AGENT_SETUP"] = "0"
    result = subprocess.run(
        ["python3", str(repo / "installer/sync.py"), "install", "--yes", "--skip-dependency-install",
         *(["--packages", packages] if packages else [])],
        stdout=subprocess.DEVNULL,
        stderr=subprocess.PIPE,
        text=True,
        env=env,
        check=False,
    )
    if result.returncode != 0:
        fail(f"Bootstrap failed for HOME={home}: {result.stderr.strip()}")


def ensure(condition: bool, message: str) -> None:
    if not condition:
        fail(message)


def load_toml(path: Path) -> dict:
    with path.open("rb") as handle:
        return tomllib.load(handle)


def run(root_arg: Path) -> int:
    fake_home = root_arg / "home"
    nested_home = root_arg / "nested-home"
    platform_home = root_arg / "platform-home"
    # A private fixture repository (fixture_tree.py, #228): the legacy links below point into it.
    repo = copy_fixture_repo(root_arg / "repo")
    # An opt-in component with a platform-specific target, behind a legacy stow-style symlink.
    harlequin_repo_config = repo / "dotfiles/harlequin/.config/harlequin/config.toml"
    harlequin_target = (
        platform_home / "Library/Application Support/harlequin/config.toml"
        if sys.platform == "darwin"
        else platform_home / ".config/harlequin/config.toml"
    )

    for directory in [
        fake_home / ".antidote",
        fake_home / ".config",
        fake_home / ".local/bin",
        fake_home / "Library/Application Support",
    ]:
        directory.mkdir(parents=True, exist_ok=True)

    (fake_home / ".antidote/antidote.zsh").touch()

    os.symlink(repo / "dotfiles/codex/.codex", fake_home / ".codex")
    os.symlink(repo / "dotfiles/nvim/.config/nvim", fake_home / ".config/nvim")
    os.symlink(repo / "dotfiles/ssh/.ssh", fake_home / ".ssh")
    os.symlink(repo / "dotfiles/zsh/.config/zsh", fake_home / ".config/zsh")

    log(f"Running bootstrap against fake HOME rooted at {fake_home}")
    run_bootstrap(repo, fake_home, "default,nvim,ssh")  # nvim and ssh are opt-in

    for directory in [
        fake_home / ".codex",
        fake_home / ".config/nvim",
        fake_home / ".config/zsh",
        fake_home / ".ssh",
    ]:
        ensure(directory.is_dir(), f"Expected directory missing after bootstrap: {directory}")
        ensure(not directory.is_symlink(), f"Directory is still a symlink after bootstrap: {directory}")

    for managed_file in [
        fake_home / ".codex/AGENTS.md",
        fake_home / ".config/nvim/lua/loomatic/health.lua",
    ]:
        ensure(managed_file.is_file(), f"Expected managed file missing after bootstrap: {managed_file}")
        ensure(not managed_file.is_symlink(), f"Managed file is still a symlink after bootstrap: {managed_file}")

    for directory in [
        fake_home / ".codex/.tmp/plugins/plugins/github",
        fake_home / ".codex/plugins/cache/openai-curated/github",
        fake_home / ".codex/vendor_imports",
        fake_home / ".codex/log",
        fake_home / ".codex/sessions/2026/04/16",
        fake_home / ".codex/cache",
    ]:
        directory.mkdir(parents=True, exist_ok=True)

    for path in [
        fake_home / ".codex/.tmp/plugins/plugins/github/runtime-cache",
        fake_home / ".codex/plugins/cache/openai-curated/github/plugin-cache",
        fake_home / ".codex/vendor_imports/local.txt",
        fake_home / ".codex/auth.json",
        fake_home / ".codex/history.jsonl",
        fake_home / ".codex/state_5.sqlite",
        fake_home / ".codex/log/codex-tui.log",
        fake_home / ".codex/sessions/2026/04/16/rollout.jsonl",
        fake_home / ".codex/cache/local-tools.json",
    ]:
        path.parent.mkdir(parents=True, exist_ok=True)
        path.touch()

    (fake_home / ".local/share/unmanaged-tool/bin").mkdir(parents=True)
    (fake_home / ".local/share/unmanaged-tool/bin/tool").touch()
    os.symlink(fake_home / ".local/share/unmanaged-tool/bin/tool", fake_home / ".local/bin/local-tool")
    (fake_home / ".codex/agents").mkdir(parents=True, exist_ok=True)
    (fake_home / ".codex/agents/metis.toml").write_text(
        'name = "metis"\nsource = "local-user-agent"\n',
        encoding="utf-8",
    )

    (fake_home / ".codex/config.toml").write_text(
        f'''{MANAGED_MARKER}

model = "local-drift"

[projects."/tmp/bootstrap-trusted-workspace"]
trust_level = "trusted"
''',
        encoding="utf-8",
    )

    log("Re-running bootstrap to verify machine-local Codex state survives repeat syncs")
    run_bootstrap(repo, fake_home)

    for unmanaged_runtime_file in [
        fake_home / ".codex/.tmp/plugins/plugins/github/runtime-cache",
        fake_home / ".codex/plugins/cache/openai-curated/github/plugin-cache",
        fake_home / ".codex/vendor_imports/local.txt",
        fake_home / ".codex/auth.json",
        fake_home / ".codex/history.jsonl",
        fake_home / ".codex/state_5.sqlite",
        fake_home / ".codex/log/codex-tui.log",
        fake_home / ".codex/sessions/2026/04/16/rollout.jsonl",
        fake_home / ".codex/cache/local-tools.json",
    ]:
        ensure(unmanaged_runtime_file.is_file(), f"Bootstrap removed unmanaged runtime state: {unmanaged_runtime_file}")
    ensure(
        (fake_home / ".local/bin/local-tool").is_symlink(),
        "Bootstrap removed an unrelated local command symlink",
    )
    ensure((fake_home / ".codex/agents/metis.toml").is_file(), "Bootstrap removed a local agent")

    rendered_codex_config = load_toml(fake_home / ".codex/config.toml")
    ensure(rendered_codex_config["model"] != "local-drift", "Bootstrap preserved non-project drift from managed Codex config")
    ensure(
        rendered_codex_config["projects"]["/tmp/bootstrap-trusted-workspace"]["trust_level"] == "trusted",
        "Bootstrap removed managed Codex project trust",
    )

    for repo_file in [
        repo / "dotfiles/codex/.codex/AGENTS.md",
        repo / "dotfiles/nvim/.config/nvim/lua/loomatic/statusline.lua",
    ]:
        ensure(repo_file.exists(), f"Bootstrap removed tracked repo file: {repo_file.relative_to(repo)}")

    for directory in [
        nested_home / ".antidote",
        nested_home / ".config/nvim",
        nested_home / ".local/bin",
        nested_home / "Library/Application Support",
    ]:
        directory.mkdir(parents=True, exist_ok=True)

    (nested_home / ".antidote/antidote.zsh").touch()
    os.symlink(repo / "dotfiles/nvim/.config/nvim/lua", nested_home / ".config/nvim/lua")
    os.symlink(repo / "dotfiles/nvim/.config/nvim/init.lua", nested_home / ".config/nvim/init.lua")
    os.symlink(repo / "dotfiles/nvim/.config/nvim/README.md", nested_home / ".config/nvim/README.md")

    log(f"Running bootstrap against nested-symlink HOME rooted at {nested_home}")
    run_bootstrap(repo, nested_home, "default,nvim")  # nvim is opt-in

    ensure((repo / "dotfiles/nvim/.config/nvim/lua/loomatic/health.lua").exists(), "Bootstrap removed tracked repo file in nested symlink scenario")
    ensure(not (nested_home / ".config/nvim/README.md").is_symlink(), "Nested repo-backed file symlink was not materialized before bootstrap")
    ensure(not (nested_home / ".config/nvim/init.lua").is_symlink(), "Nested repo-backed file symlink was not materialized before bootstrap")
    ensure(
        not (nested_home / ".config/nvim/lua/loomatic/statusline.lua").is_symlink(),
        "Nested repo-backed file under directory sync is still a symlink after bootstrap",
    )

    for directory in [
        platform_home / ".antidote",
        platform_home / ".local/bin",
    ]:
        directory.mkdir(parents=True, exist_ok=True)
    harlequin_target.parent.mkdir(parents=True, exist_ok=True)

    (platform_home / ".antidote/antidote.zsh").touch()
    os.symlink(harlequin_repo_config, harlequin_target)

    log(f"Running bootstrap against a platform-specific legacy symlink HOME rooted at {platform_home}")
    run_bootstrap(repo, platform_home)
    run_bootstrap(repo, platform_home, "harlequin")  # opt-in

    ensure(harlequin_repo_config.is_file(), "Bootstrap removed the tracked harlequin config behind the legacy symlink")
    expected_harlequin_config = harlequin_repo_config.read_bytes()
    ensure(harlequin_target.is_file(), f"harlequin config missing after bootstrap: {harlequin_target}")
    ensure(not harlequin_target.is_symlink(), f"harlequin config is still a symlink after bootstrap: {harlequin_target}")
    ensure(
        harlequin_target.read_bytes() == expected_harlequin_config,
        f"harlequin config does not match repo-managed config after bootstrap: {harlequin_target}",
    )

    log("Bootstrap preserved tracked repo files for top-level, nested, and platform-specific legacy symlink layouts")
    return 0


class BootstrapSymlinkSafetyTests(unittest.TestCase):
    def test_bootstrap_preserves_repo_files_behind_legacy_symlinks(self) -> None:
        # The default root is private and removed, so concurrent gates never share or leak it.
        with tempfile.TemporaryDirectory(prefix="bootstrap-symlink-safety-") as raw:
            self.assertEqual(run(Path(raw)), 0)


if __name__ == "__main__":
    # An explicit root keeps the fixture for debugging: python3 installer/tests/test_bootstrap_symlink_safety.py ROOT
    if len(sys.argv) > 1 and not sys.argv[1].startswith("-"):
        raise SystemExit(run(Path(sys.argv[1])))
    unittest.main()
