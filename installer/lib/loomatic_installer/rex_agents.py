#!/usr/bin/env python3
"""Rex's agent skill and hooks: the `rex skill setup` step of the rex component.

After its sync the rex component runs `rex skill setup` for Claude Code, Codex and
Pi. Rex writes a small `rex` skill stub (~/.claude/skills/rex, ~/.agents/skills/rex)
and a SessionStart hook (~/.claude/settings.json, ~/.codex/hooks.json) that prints
Rex context only inside a Rex terminal. The CLI is the home's ~/.local/bin/rex shim
(which follows $REX_BIN_DIR, then Rex.app) or $REX_BIN_DIR/rex; it runs with HOME
set to the bootstrap home and without CLAUDE_CONFIG_DIR or CODEX_HOME, so it writes
where the claude and codex components do. Rex does not support Antigravity: its
component copies the stub Rex wrote into ~/.gemini/config/skills/rex when present.
"""
from __future__ import annotations

import json
import os
from collections.abc import Mapping
from pathlib import Path
from typing import Any

from harness.registry import ANTIGRAVITY, CLAUDE, CODEX, HARNESSES
from harness_config import Write, safe_target
from loomatic_paths import knob_name

AGENTS = tuple(harness.key for harness in HARNESSES if harness.rex_agent)
SHIM = ".local/bin/rex"
# The stub Rex writes for Codex and Pi (and opencode); Claude Code gets the same bytes.
SHARED_STUB = ".agents/skills/rex/SKILL.md"
ANTIGRAVITY_STUB = f"{ANTIGRAVITY.skills}/rex/SKILL.md"
STUB_MARKER = b'Installed by "rex skill setup"'
STUB_LIMIT = 64 * 1024
# The shim's exit code when no Rex CLI exists (Rex.app not installed).
MISSING = 127
# Unset or 1 runs the step; any other value (empty too) skips it. The source gate and the tests that install the
# default components into a temporary home set it to 0, so they never run the real Rex CLI.
SWITCH = knob_name("REX_AGENT_SETUP")
# Harness config directories Rex would honor; bootstrap manages ~/.claude and ~/.codex only.
LEAKING = ("CLAUDE_CONFIG_DIR", "CODEX_HOME")


def disabled(environ: Mapping[str, str]) -> str | None:
    """Why the step is switched off (`LOOMATIC_REX_AGENT_SETUP=<value>`), or None when it runs."""
    return None if SWITCH not in environ or environ[SWITCH] == "1" else f"{SWITCH}={environ[SWITCH]}"


def cli(home: Path, environ: Mapping[str, str]) -> Path | None:
    """The Rex CLI to run: the home's shim, else $REX_BIN_DIR/rex; None when neither is executable."""
    candidates = [home / SHIM]
    if environ.get("REX_BIN_DIR"):
        candidates.append(Path(environ["REX_BIN_DIR"]) / "rex")
    return next((path for path in candidates if path.is_file() and os.access(path, os.X_OK)), None)


# What `rex skill setup --agent claude --agent codex --agent pi` writes in the home.
TARGETS = (f"{CLAUDE.skills}/rex/SKILL.md", CLAUDE.hooks, CODEX.hooks, SHARED_STUB)


def check_targets(home: Path) -> None:
    """Refuse, as the managed installers do, a symlink on the way to what Rex writes: a legacy repo-backed
    ~/.codex (materialized only by the codex component, which syncs later) would take Rex's writes into the
    checkout. Raises ValueError naming the path."""
    for relative in TARGETS:
        safe_target(home / relative, home, label="Rex agent setup")


def command(rex: Path, *, dry_run: bool) -> list[str]:
    # --autostart=false: setup needs no server, and bootstrap never starts one.
    agents = [part for agent in AGENTS for part in ("--agent", agent)]
    return [str(rex), "skill", "setup", *agents, "--session-naming=false", "--json", "--autostart=false",
            *(["--dry-run"] if dry_run else [])]


def environment(home: Path, environ: Mapping[str, str]) -> dict[str, str]:
    result = {key: value for key, value in environ.items() if key not in LEAKING}
    result["HOME"] = str(home)
    return result


def summary(output: str) -> str:
    """One line from `rex skill setup --json`: each step's kind, agents and change."""
    try:
        report: Any = json.loads(output)
    except json.JSONDecodeError as error:
        raise ValueError(f"rex skill setup printed no JSON report ({error.msg})") from None
    steps = report.get("steps") if isinstance(report, dict) else None
    if not isinstance(steps, list) or not all(isinstance(step, dict) for step in steps):
        raise ValueError("rex skill setup reported no steps")
    parts = []
    review = False
    for step in steps:
        harnesses = step.get("harnesses") if isinstance(step.get("harnesses"), list) else []
        change = str(step.get("change", "?"))
        reason = f" ({step['reason']})" if step.get("reason") else ""
        parts.append(f"{step.get('kind', '?')} {'+'.join(map(str, harnesses)) or '?'} {change}{reason}")
        review |= step.get("kind") == "hook" and "codex" in harnesses and change in ("created", "updated")
    label = "Rex agent setup (dry run)" if report.get("dry_run") else "Rex agent setup"
    line = f"{label}: " + (", ".join(parts) or "nothing to do")
    if review:
        line += "; Codex asks once to review the new hook, and approving it is yours"
    return line


def antigravity_stub(home: Path) -> Write | None:
    """The Antigravity copy of the stub Rex wrote, or None when Rex has not set itself up in this home
    (no stub, a symlink, an oversized file or a `rex` skill Rex did not write)."""
    source = home / SHARED_STUB
    if source.is_symlink() or not source.is_file() or source.stat().st_size > STUB_LIMIT:
        return None
    content = source.read_bytes()
    if STUB_MARKER not in content:
        return None
    return Write(home / ANTIGRAVITY_STUB, content, 0o644)
