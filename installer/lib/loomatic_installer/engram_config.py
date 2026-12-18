#!/usr/bin/env python3
"""Shared Engram memory for Pi, Codex and Claude Code: the skill copies and hook registration.

The memory CLI and its hook are Go commands (the Go port, #306): the engram-memory component's go sync roots
(installer/manifest.toml) build agent-memory, its pi-memory alias and agent-memory-hook into ~/.local/bin; the Pi
extension and every harness use the same archive. Hook entries are merged idempotently and never replace unrelated
hooks. They run the installed hook, and fail closed with one line naming the explicit install where it is not there
(a sync that could not build it: no pinned Go); sync drops every earlier sync's form of them
(harness_config.drop_hook_matching: the Python hook on the recorded interpreter, the former bare python3), never the
current group. One exception keeps a working home working (keep_former_hook): a configuration-only sync that cannot
build the Go commands, in a home that still has the Python hook, leaves a harness's lines running it as they are, and
the first sync that builds the Go hook replaces them.
"""
from __future__ import annotations

import json
from pathlib import Path
from typing import Any

from harness.registry import CLAUDE, CODEX
from harness_config import HOOK_FILE_LABELS, Write, hook_file_write, hook_invocation, pending, read_json, safe_target

# The one engram-memory skill: every harness gets a copy of this file.
SKILL_SOURCE = "skills/engram-memory/SKILL.md"
# The Go hook, built by the component's go sync root (tools/engram/cmd/agent-memory-hook).
HOOK_TARGET = ".local/bin/agent-memory-hook"
# The Python hook every sync before the Go port installed (run on the recorded interpreter, or a bare python3 before
# that): its hook lines are earlier syncs' forms, dropped. The file itself is left behind (docs/cleanup.md).
FORMER_HOOK_TARGET = ".local/share/agent-memory/agent-memory-hook"
FILES = (
    (SKILL_SOURCE, ".codex/skills/engram-memory/SKILL.md", 0o644),
    (SKILL_SOURCE, f"{CLAUDE.skills}/engram-memory/SKILL.md", 0o644),
    # Pi loads the one packaged skill; it is not selected from skills/selection.toml.
    (SKILL_SOURCE, ".pi/agent/skills/engram-memory/SKILL.md", 0o644),
)
CLAUDE_SETTINGS = CLAUDE.hooks
CODEX_HOOKS = CODEX.hooks
COMPONENT = "engram-memory"


def hook_missing(home: Path) -> str:
    """The one line the hook command prints when the installed hook is not there (or not an executable file)."""
    return (f"Loomatic: no agent-memory-hook at {home / HOOK_TARGET} (a Go command of the {COMPONENT} component, "
            f"built with the pinned Go): run python3 installer/sync.py install --yes --components {COMPONENT} from the "
            "Loomatic checkout")


def hook_command(home: Path, harness: str) -> str:
    """Shell: run the installed hook for `harness`; without it (missing, a directory, not executable), one line on
    stderr and exit 2 (never a silent skip, never a missing file run). Antigravity expects a JSON object on every
    SessionStart exit and memory never blocks a session there: it gets the line on stderr and as an injected system
    message, exit 0."""
    target = home / HOOK_TARGET
    if "'" in str(target):
        raise ValueError("Home path cannot be quoted safely for the Engram hook command")
    missing = hook_missing(home)
    answer = f"printf '%s\\n' '{missing}' >&2; "
    if harness == "antigravity":
        reply = {"injectSteps": [{"systemMessage": {"systemMessage": missing}}]}
        answer += f"printf '%s\\n' '{json.dumps(reply)}'; exit 0"
    else:
        answer += "exit 2"
    return f"[ -f '{target}' ] && [ -x '{target}' ] || {{ {answer}; }}; '{target}' {harness}"


def former_hook_command(home: Path, harness: str) -> str:
    """The command before the recorded interpreter (a bare python3, which may be too old); sync drops the groups running it."""
    target = str(home / FORMER_HOOK_TARGET)
    if "'" in target:
        raise ValueError("Home path cannot be quoted safely for the Engram hook command")
    return f"python3 '{target}' {harness}"


def runs_former_hook(value: Any, home: Path) -> bool:
    """Whether value (a harness's hooks in any shape: Claude's and Codex's event groups, Antigravity's named group)
    holds a hook running the former Python hook as an earlier sync wrote it (hook_invocation's managed form)."""
    if isinstance(value, dict):
        command = value.get("command")
        if isinstance(command, str) and hook_invocation(command, (home / FORMER_HOOK_TARGET,), home) == "managed":
            return True
        return any(runs_former_hook(item, home) for item in value.values())
    if isinstance(value, list):
        return any(runs_former_hook(item, home) for item in value)
    return False


def managed_hooks(home: Path, harness: str) -> dict[str, dict[str, Any]]:
    """Event -> matcher group. Claude also checkpoints compaction summaries."""
    hook = {"type": "command", "command": hook_command(home, harness), "timeout": 30}
    if harness == "codex":
        return {"SessionStart": {"hooks": [hook]}}
    return {
        "SessionStart": {"matcher": "^(startup|resume|clear|compact)$", "hooks": [hook]},
        "PostCompact": {"hooks": [hook]},
    }


def paths(home: Path) -> list[Path]:
    return [home / target for _, target, _ in FILES] + [home / CLAUDE_SETTINGS, home / CODEX_HOOKS]


def plan(repo: Path, home: Path, *, preflight: bool = False, keep_former_hook: bool = False) -> list[Write]:
    """The pending writes. keep_former_hook (a configuration-only sync that cannot build the Go commands, in a home
    with the former Python hook: BootstrapApp.keep_former_engram_hook): a hook file running the former hook keeps its
    hooks as they are; one that does not gets the Go hook's lines."""
    # Preflight runs before the Codex component materializes a repo-backed
    # legacy ~/.codex link; the real sync re-plans and accepts no link at all.
    allowed = repo.resolve() if preflight else None
    for target in paths(home):
        safe_target(target, home, label="Engram", allowed_link=allowed)
    if preflight:
        return []
    desired: list[Write] = []
    for source, target, mode in FILES:
        path = repo / source
        if path.is_symlink() or not path.is_file():
            raise ValueError(f"Missing or symlinked Engram source file: {path}")
        desired.append(Write(home / target, path.read_bytes(), mode))

    # Every earlier sync's form of the hook goes (replaced, never doubled): the Python hook's included.
    scripts = (home / HOOK_TARGET, home / FORMER_HOOK_TARGET)
    for kind, relative, harness in (("Claude", CLAUDE_SETTINGS, "claude"), ("Codex", CODEX_HOOKS, "codex")):
        if keep_former_hook:
            label, shape, _ = HOOK_FILE_LABELS[kind]
            if runs_former_hook(read_json(home / relative, label, shape=shape).get("hooks"), home):
                continue
        desired.append(hook_file_write(home, relative, managed_hooks(home, harness), kind, scripts=scripts))
    return pending(desired)
