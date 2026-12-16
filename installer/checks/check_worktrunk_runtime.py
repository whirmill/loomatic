#!/usr/bin/env python3
"""Installed-runtime check for the worktrunk component's hooks.

Exercises the installed `wt` the way Claude Code and Codex call it, in a
temporary repository: no network, no model calls, no user state. Run it after
every Worktrunk bump: `wt config plugins claude hook` is an undocumented
subcommand and may change without notice.
"""
from __future__ import annotations

import json
import os
import re
import shutil
import subprocess
import tempfile
import sys
import tomllib
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
# The test kit's lane_markers.py, whether or not this interpreter is the workspace's.
sys.path.append(str(ROOT / "tests/testkit/src"))

from lane_markers import without_lane_markers  # noqa: E402


def mise_pin(key: str, repo: Path = ROOT) -> str:
    """key's version in repo's installer/mise.toml: a plain "x.y.z" entry, or a table's version (a key with options,
    such as filter_bins), as the installer reads it (package_lists)."""
    entry = tomllib.loads((repo / "installer/mise.toml").read_text())["tools"][key]
    return str(entry["version"] if isinstance(entry, dict) else entry)


# wt's pin: installer/mise.toml's key, which the worktrunk component and every harness install (#171).
KEY = "aqua:max-sixty/worktrunk"
PIN = mise_pin(KEY)
CONFIG = ROOT / "dotfiles/worktrunk/.config/worktrunk/config.toml"
BRANCH = "test/runtime-check"


def main() -> int:
    wt = shutil.which("wt")
    if not wt:
        raise SystemExit("wt is not on PATH; install the worktrunk component's wt first (an explicit install, "
                         "installer/mise.toml)")
    version = subprocess.run([wt, "--version"], capture_output=True, text=True, check=True).stdout.strip()
    if version != f"wt v{PIN}":
        raise SystemExit(f"Installed {version!r} differs from the pinned wt v{PIN}")

    with tempfile.TemporaryDirectory(prefix="wt-runtime-") as raw:
        base = Path(raw).resolve()
        repo = base / "demo"
        repo.mkdir()
        # Keep the user's identity, signing and global config, and a calling lane's markers, out of the fixture.
        env = without_lane_markers(os.environ) | {
            "GIT_CONFIG_GLOBAL": str(base / "gitconfig"), "GIT_CONFIG_NOSYSTEM": "1",
            "GIT_AUTHOR_NAME": "fixture", "GIT_AUTHOR_EMAIL": "fixture@example.invalid",
            "GIT_COMMITTER_NAME": "fixture", "GIT_COMMITTER_EMAIL": "fixture@example.invalid"}
        (base / "gitconfig").write_text("[commit]\n  gpgsign = false\n")
        subprocess.run(["git", "init", "-q", "-b", "main", str(repo)], check=True, env=env)
        subprocess.run(["git", "-C", str(repo), "commit", "-q", "--allow-empty", "-m", "fixture"], check=True, env=env)

        def hook(event: dict) -> subprocess.CompletedProcess[str]:
            payload = {"session_id": "runtime-check", "cwd": str(repo), **event}
            return subprocess.run([wt, "--config", str(CONFIG), "config", "plugins", "claude", "hook"],
                                  input=json.dumps(payload), cwd=repo, env=env, capture_output=True, text=True)

        def marker() -> str:
            return subprocess.run(["git", "-C", str(repo), "config", "--get", "worktrunk.state.main.marker"],
                                  capture_output=True, text=True, env=env).stdout

        results = {}
        created = hook({"hook_event_name": "WorktreeCreate", "name": BRANCH})
        expected = repo.parent / f"demo.{BRANCH.replace('/', '-')}"
        lines = [line for line in created.stdout.splitlines() if line.strip()]
        if created.returncode or not lines or Path(lines[-1].strip()) != expected or not expected.is_dir():
            raise SystemExit(f"WorktreeCreate did not create {expected}: {created.stdout}{created.stderr}")
        branch = subprocess.run(["git", "-C", str(expected), "branch", "--show-current"],
                                capture_output=True, text=True, env=env).stdout.strip()
        if branch != BRANCH:
            raise SystemExit(f"WorktreeCreate checked out {branch!r}, expected {BRANCH!r}")
        results["WorktreeCreate"] = str(expected.name)

        entered = hook({"hook_event_name": "PermissionRequest", "tool_name": "EnterWorktree",
                        "tool_input": {"path": str(expected)}})
        decision = json.loads(entered.stdout or "{}").get("hookSpecificOutput", {}).get("decision", {})
        if entered.returncode or decision.get("behavior") != "allow":
            raise SystemExit(f"EnterWorktree into the template path was not approved: {entered.stdout}{entered.stderr}")
        other = hook({"hook_event_name": "PermissionRequest", "tool_name": "Bash", "tool_input": {"command": "true"}})
        if other.returncode or '"allow"' in other.stdout:
            raise SystemExit(f"A non-worktree permission request was approved: {other.stdout}{other.stderr}")
        results["PermissionRequest"] = "allow only EnterWorktree"

        working = hook({"hook_event_name": "UserPromptSubmit", "prompt": "fixture"})
        if working.returncode or "🤖" not in marker():
            raise SystemExit(f"Claude working marker not set: {working.stderr}")
        for command, expected_marker in (("set 💬", "💬"), ("clear", "")):
            subprocess.run([wt, "config", "state", "marker", *command.split()], cwd=repo, env=env,
                           capture_output=True, text=True, check=True)
            current = marker()
            if (expected_marker and expected_marker not in current) or (not expected_marker and current):
                raise SystemExit(f"Codex marker command `{command}` left {current!r}")
        results["markers"] = "claude hook and codex commands"

        removed = hook({"hook_event_name": "WorktreeRemove", "worktree_path": str(expected)})
        if removed.returncode or expected.exists():
            raise SystemExit(f"WorktreeRemove left {expected}: {removed.stdout}{removed.stderr}")
        results["WorktreeRemove"] = "removed"

    print(json.dumps({"status": "PASS", "wt": re.sub(r"^wt v", "", version), "checks": results}, indent=2))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
