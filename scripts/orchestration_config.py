#!/usr/bin/env python3
"""Root-session orchestration (Rex or Herdr): the shared skill and the Codex lane hooks.

The skill is copied to the native skill roots. Codex gets the lane authority guard
as a PreToolUse hook on Bash in ~/.codex/hooks.json (Claude Code gets it from the
claude component's settings merge), the warn-only foreground advice as a second
PreToolUse group on Bash (mux/lib/foreground_advice.py codex, issue #75), and the lane
session hook as a SessionStart hook (mux/lib/lane_session.py: inside a lane only, it
records the lane's own Codex session, for `lane start --resume` by hand). Codex's other hooks are kept.
"""
from __future__ import annotations

from pathlib import Path

from harness_config import (Write, drop_legacy_hooks, foreground_advice_hooks, json_write, lane_guard_hooks,
                            lane_session_hooks, merge_hooks, pending, read_json, safe_target)

SKILL = "mux/skills/orchestration/SKILL.md"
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
    guard, session = lane_guard_hooks(home, "codex"), lane_session_hooks(home)
    # An earlier sync wrote both on the former interpreter link, or with an earlier lane marker: replaced, never
    # doubled (harness_config.legacy_hooks).
    kept = drop_legacy_hooks(drop_legacy_hooks(codex.get("hooks"), home, guard), home, session)
    merged = merge_hooks(merge_hooks(kept, guard, "Codex"), foreground_advice_hooks(home, "codex"), "Codex")
    merged_codex = {**codex, "hooks": merge_hooks(merged, session, "Codex")}
    desired.append(json_write(hooks_path, codex, merged_codex, 0o600))
    return pending(desired)
