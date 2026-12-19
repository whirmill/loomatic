#!/usr/bin/env python3
"""Root-session orchestration (Rex or Herdr): the shared skill and the Codex lane hooks.

The skill is copied to the native skill roots. Codex gets the lane session hook as a SessionStart hook in
~/.codex/hooks.json (the loomux binary's `--as=lane-session`, or the former Python hook until it is built: inside a lane only, it records the lane's own Codex session, for
`lane start --resume` by hand). Codex's other hooks are kept.
"""
from __future__ import annotations

from pathlib import Path

from harness.registry import CLAUDE, CODEX
from harness_config import LANE_SESSION, LOOMUX, Write, hook_file_write, lane_session_hooks, pending, safe_target

SKILL = "skills/orchestration/SKILL.md"
FILES = (
    (SKILL, ".agents/skills/orchestration/SKILL.md", 0o644),
    (SKILL, f"{CLAUDE.skills}/orchestration/SKILL.md", 0o644),
)
CODEX_HOOKS = CODEX.hooks


def paths(home: Path) -> list[Path]:
    return [home / target for _, target, _ in FILES] + [home / CODEX_HOOKS]


def plan(repo: Path, home: Path, *, preflight: bool = False) -> list[Write]:
    # Preflight runs before the Codex component materializes a repo-backed
    # legacy ~/.codex link; the real sync re-plans and accepts no link at all.
    allowed = repo.resolve() if preflight else None
    for target in paths(home):
        safe_target(target, home, label="Orchestration", allowed_link=allowed)
    if preflight:
        return []
    desired: list[Write] = []
    for source, target, mode in FILES:
        path = repo / source
        if path.is_symlink() or not path.is_file():
            raise ValueError(f"Missing or symlinked orchestration source file: {path}")
        desired.append(Write(home / target, path.read_bytes(), mode))

    # Every earlier sync's form of the session hook goes (replaced, never doubled).
    desired.append(hook_file_write(home, CODEX_HOOKS, lane_session_hooks(home), "Codex",
                                   scripts=(home / LANE_SESSION, home / LOOMUX)))
    return pending(desired)
