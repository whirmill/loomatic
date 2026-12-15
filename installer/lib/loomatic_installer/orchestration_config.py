#!/usr/bin/env python3
"""Root-session orchestration (Rex or Herdr): the shared skill and the Codex lane hooks.

The skill is copied to the native skill roots. Codex gets the lane session hook as a SessionStart hook in
~/.codex/hooks.json (tools/mux/lib/lane_session.py: inside a lane only, it records the lane's own Codex session, for
`lane start --resume` by hand). Codex's other hooks are kept; a retired hook script's managed group goes
(harness_config.RETIRED_HOOK_SCRIPTS: the foreground advice, #159, and the lane authority guard, #167).
"""
from __future__ import annotations

from pathlib import Path

from harness_config import (LANE_SESSION, RETIRED_HOOK_SCRIPTS, Write, drop_hook_matching, json_write,
                            lane_session_hooks, managed_commands, merge_hooks, pending, read_json, safe_target)

SKILL = "skills/orchestration/SKILL.md"
FILES = (
    (SKILL, ".agents/skills/orchestration/SKILL.md", 0o644),
    (SKILL, ".claude/skills/orchestration/SKILL.md", 0o644),
)
CODEX_HOOKS = ".codex/hooks.json"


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

    hooks_path = home / CODEX_HOOKS
    codex = read_json(hooks_path, "Codex hooks.json")
    session = lane_session_hooks(home)
    # Every earlier sync's form of the session hook goes (replaced, never doubled), and every retired script's group.
    kept = drop_hook_matching(codex.get("hooks"), home / LANE_SESSION,
                              *(home / script for script in RETIRED_HOOK_SCRIPTS), home=home,
                              keep=managed_commands(session), label=f"~/{CODEX_HOOKS}")
    merged_codex = {**codex, "hooks": merge_hooks(kept, session, "Codex")}
    desired.append(json_write(hooks_path, codex, merged_codex, 0o600))
    return pending(desired)
