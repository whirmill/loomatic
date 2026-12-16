#!/usr/bin/env python3
"""Installed-runtime check for the antigravity component.

Offline and read-only: no model call, no login or account check, no write. It
verifies that
- `agy` on PATH is the bootstrap-managed copy (~/.local/bin/agy linking into
  mise's install of installer/mise.toml's http:antigravity-cli at its pin) and
  reports the pinned version;
- the installed ~/.gemini/config/hooks.json holds the component's named groups
  exactly as antigravity_config renders them for this HOME, and no retired group
  (group order has no runtime effect and a sync keeps existing positions, so a
  different order is only noted);
- every skill skills/selection.toml selects for this home (an optional one
  only where its component is installed), plus orchestration and
  engram-memory, is installed under ~/.gemini/config/skills with each
  whitelisted file identical to its source.
Other hook groups (Herdr's integration) and unmanaged skills are reported, never
failed. agy documents no turn-start or turn-end hook, so there are no Worktrunk
turn markers to exercise.
"""
from __future__ import annotations

import json
import os
import re
import shutil
import subprocess
import sys
import tomllib
from pathlib import Path

# The installer's engine (installer/lib/loomatic_installer, #174), whose antigravity_config renders what this checks.
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib/loomatic_installer"))

import antigravity_config  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]
SYNC = "python3 installer/sync.py install --yes --packages antigravity --skip-dependency-install"


# agy's installer/mise.toml key (the antigravity component's package list) and how `agy --version` shows its version.
MISE_KEY = "http:antigravity-cli"
VERSION_REGEX = r"([0-9]+\.[0-9]+\.[0-9]+)"


def mise_pin(key: str, repo: Path = ROOT) -> str:
    """key's version in repo's installer/mise.toml: a plain "x.y.z" entry, or a table's version (a key with options,
    such as http: or github: ones), as the installer reads it (package_lists)."""
    entry = tomllib.loads((repo / "installer/mise.toml").read_text())["tools"][key]
    return str(entry["version"] if isinstance(entry, dict) else entry)


def pinned_version(repo: Path = ROOT) -> str:
    """agy's pin: its installer/mise.toml version."""
    return mise_pin(MISE_KEY, repo)


def managed_binary(home: Path, pinned: str, env: dict[str, str] | None = None) -> Path:
    """Where mise installs agy at the pin: MISE_DATA_DIR (else $XDG_DATA_HOME/mise, else ~/.local/share/mise), under
    installs/<the key, ':' and '/' as '-'>/<version>; the installer links ~/.local/bin/agy to it."""
    env = os.environ if env is None else env
    data = env.get("MISE_DATA_DIR") or str(Path(env.get("XDG_DATA_HOME") or home / ".local/share") / "mise")
    return Path(data) / "installs" / re.sub(r"[:/]", "-", MISE_KEY) / pinned / "agy"


def cli_problems(home: Path, pinned: str, found: str | None, version_output: str,
                 env: dict[str, str] | None = None) -> list[str]:
    """Why the agy on PATH is not the managed, pinned copy (empty when it is)."""
    expected = managed_binary(home, pinned, env)
    if not found:
        return ["agy is not on PATH"]
    problems = []
    if Path(found).resolve() != expected.resolve() or not expected.is_file():
        problems.append(f"agy on PATH ({found}) is not the managed copy {expected}")
    match = re.search(VERSION_REGEX, version_output)
    if not match or match.group(1) != pinned:
        problems.append(f"agy --version reports {version_output.strip()[:40]!r}, not the pinned {pinned}")
    return problems


def hook_problems(home: Path, installed: dict) -> list[str]:
    """Managed hook groups missing or different; retired groups still present. Group order is not checked."""
    managed = antigravity_config.managed_hooks(home)
    problems = [f"hook group {name} is missing" for name in managed if name not in installed]
    problems += [f"hook group {name} differs from the managed one" for name, group in managed.items()
                 if name in installed and installed[name] != group]
    problems += [f"retired hook group {name} is still installed" for name in antigravity_config.RETIRED_GROUPS
                 if name in installed]
    return problems


def skill_problems(repo: Path, home: Path) -> tuple[list[str], list[str], list[str]]:
    """(problems, selected skill names, unmanaged installed skill names)."""
    root = home / antigravity_config.SKILLS_TARGET
    pairs = [(source, target) for source, target in antigravity_config.source_files(repo, home)
             if target.is_relative_to(root)]
    problems = [f"{target.relative_to(home)} is missing or symlinked" if target.is_symlink() or not target.is_file()
                else f"{target.relative_to(home)} differs from {source.relative_to(repo)}"
                for source, target in pairs
                if target.is_symlink() or not target.is_file() or target.read_bytes() != source.read_bytes()]
    selected = sorted({target.relative_to(root).parts[0] for _, target in pairs})
    installed = sorted(path.name for path in root.iterdir() if path.is_dir()) if root.is_dir() else []
    return problems, selected, [name for name in installed if name not in selected]


def main() -> int:
    home = Path.home()
    pinned = pinned_version()
    found = shutil.which("agy")
    if not found:
        raise SystemExit("agy is not on PATH; install the antigravity component's CLI first (an explicit install, "
                         "installer/mise.toml)")
    env = os.environ | {"AGY_CLI_DISABLE_AUTO_UPDATE": "true"}
    try:
        version = subprocess.run([found, "--version"], capture_output=True, text=True, timeout=30, env=env,
                                 stdin=subprocess.DEVNULL).stdout
    except (OSError, subprocess.TimeoutExpired) as error:
        raise SystemExit(f"agy --version failed ({error})") from error
    problems = cli_problems(home, pinned, found, version)
    hooks_path = home / antigravity_config.HOOKS
    try:
        installed = json.loads(hooks_path.read_text())
    except (OSError, ValueError) as error:
        installed = None
        problems.append(f"cannot read {hooks_path} ({error})")
    if installed is not None and not isinstance(installed, dict):
        problems.append(f"{hooks_path} is not a JSON object")
        installed = None
    if installed is not None:
        problems += hook_problems(home, installed)
    skills, selected, unmanaged = skill_problems(ROOT, home)
    problems += skills
    if problems:
        print("\n".join(f"[check_antigravity_runtime] {problem}" for problem in problems), file=sys.stderr)
        print(f"[check_antigravity_runtime] Remedy: `{SYNC}` (configuration) or install the pinned "
              "antigravity CLI with an explicit install (docs/antigravity.md)", file=sys.stderr)
        return 1
    managed = list(antigravity_config.managed_hooks(home))
    others = [name for name in installed or {} if name not in managed]
    order = [name for name in installed or {} if name in managed]
    note = "" if order == managed else f", installed order {', '.join(order)} (no runtime effect)"
    print(f"[check_antigravity_runtime] PASS: agy {pinned} (managed copy); hook groups "
          f"{', '.join(managed)} match{note} (others kept: {', '.join(others) or 'none'}); {len(selected)} "
          f"selected skills synced (unmanaged: {', '.join(unmanaged) or 'none'})")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
