#!/usr/bin/env python3
"""Shared Engram memory for Pi, Codex and Claude Code: files and hook registration.

The CLI source is tools/engram/lib, installed once (the Pi extension and pi-memory call that copy); every harness uses the same archive.
Hook entries are merged idempotently and never replace unrelated hooks. They run the
hook on the interpreter the bootstrap records (harness_config.HOOK_PYTHON); sync
drops every earlier sync's form of them (harness_config.drop_hook_matching: the former bare python3, the
interpreter's former link), never the current group.
"""
from __future__ import annotations

from pathlib import Path
from typing import Any

from harness_config import (Write, drop_hook_matching, hook_python_command, hook_python_missing, hook_python_notice,
                            json_write, managed_commands, merge_hooks, pending, read_json, read_settings, safe_target)

# The memory CLI lives in tools/engram (#174), installed once under ~/.local/share/agent-memory.
CLI_SOURCE = "tools/engram/lib/engram_memory.py"
# The one engram-memory skill: every harness gets a copy of this file.
SKILL_SOURCE = "skills/engram-memory/SKILL.md"
# The CLI's modules, exact files only.
APP_MODULES = ("__init__.py", "archive.py", "base.py", "binary.py", "commands.py", "config.py", "doctor.py",
               "notes.py", "relevance.py", "rekey.py", "store.py", "sync.py", "sync_state.py", "text.py")
HOOK_TARGET = ".local/share/agent-memory/agent-memory-hook"
FILES = (
    # Modules first: a hook that starts meanwhile never finds a new entry point without them.
    *((f"{CLI_SOURCE.rpartition('/')[0]}/engram_app/{name}", f".local/share/agent-memory/engram_app/{name}", 0o644)
      for name in APP_MODULES),
    (CLI_SOURCE, ".local/share/agent-memory/engram_memory.py", 0o644),
    ("tools/engram/hooks/agent-memory-hook", HOOK_TARGET, 0o755),
    ("tools/engram/bin/agent-memory", ".local/bin/agent-memory", 0o755),
    # The former Pi command, an alias of agent-memory on the same installed CLI.
    ("tools/engram/bin/pi-memory", ".local/bin/pi-memory", 0o755),
    (SKILL_SOURCE, ".codex/skills/engram-memory/SKILL.md", 0o644),
    (SKILL_SOURCE, ".claude/skills/engram-memory/SKILL.md", 0o644),
    (SKILL_SOURCE, ".pi/agent/skills/engram-memory/SKILL.md", 0o644),
)
CLAUDE_SETTINGS = ".claude/settings.json"
CODEX_HOOKS = ".codex/hooks.json"


def hook_command(home: Path, harness: str) -> str:
    """The hook on the recorded interpreter; without it, one line on stderr and exit 2 (never a silent skip).
    Antigravity expects a JSON object on every SessionStart exit and memory never blocks a session there: it gets
    the line on stderr and as an injected system message, exit 0."""
    if "'" in str(home / HOOK_TARGET):
        raise ValueError("Home path cannot be quoted safely for the Engram hook command")
    if harness == "antigravity":
        reply = {"injectSteps": [{"systemMessage": {"systemMessage": hook_python_missing(home)}}]}
        return hook_python_command(home, home / HOOK_TARGET, harness, on_missing=hook_python_notice(home, reply))
    return hook_python_command(home, home / HOOK_TARGET, harness)


def former_hook_command(home: Path, harness: str) -> str:
    """The command before the recorded interpreter (a bare python3, which may be too old); sync drops the groups running it."""
    target = str(home / HOOK_TARGET)
    if "'" in target:
        raise ValueError("Home path cannot be quoted safely for the Engram hook command")
    return f"python3 '{target}' {harness}"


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


def plan(repo: Path, home: Path, *, preflight: bool = False) -> list[Write]:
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

    settings_path = home / CLAUDE_SETTINGS
    settings = read_settings(settings_path)
    kept = drop_hook_matching(settings.get("hooks"), home / HOOK_TARGET, home=home, keep=managed_commands(managed_hooks(home, "claude")),
                              label=f"~/{CLAUDE_SETTINGS} hooks")
    merged = {**settings, "hooks": merge_hooks(kept, managed_hooks(home, "claude"), "Claude")}
    desired.append(json_write(settings_path, settings, merged, 0o600))

    hooks_path = home / CODEX_HOOKS
    codex = read_json(hooks_path, "Codex hooks.json")
    kept_codex = drop_hook_matching(codex.get("hooks"), home / HOOK_TARGET, home=home,
                                    keep=managed_commands(managed_hooks(home, "codex")), label=f"~/{CODEX_HOOKS}")
    merged_codex = {**codex, "hooks": merge_hooks(kept_codex, managed_hooks(home, "codex"), "Codex")}
    desired.append(json_write(hooks_path, codex, merged_codex, 0o600))
    return pending(desired)

