#!/usr/bin/env python3
"""Worktrunk for Pi, Codex and Claude Code: shared user config, hook registration and wt-hydrate.

Pi uses the pi-worktrunk package. Claude Code and Codex get the hooks of the
official Worktrunk plugins, wired straight to the pinned `wt` binary instead of
a marketplace plugin. Hook entries are merged idempotently and never replace
unrelated hooks (Engram, Herdr). `wt-hydrate` (explicit worktree dependency
hydration, never run by lane start) is installed into ~/.local/bin beside `wt`.
"""
from __future__ import annotations

from pathlib import Path
from typing import Any

from harness.registry import CLAUDE, CODEX
from harness_config import (Write, installed_launcher, json_write, merge_hooks, pending, read_json, read_settings,
                            safe_target)

CONFIG_SOURCE = "dotfiles/worktrunk/.config/worktrunk/config.toml"
CONFIG_TARGET = ".config/worktrunk/config.toml"
HYDRATE_SOURCE = "tools/helpers/bin/wt-hydrate"
HYDRATE_TARGET = ".local/bin/wt-hydrate"
CLAUDE_SETTINGS = CLAUDE.hooks
CODEX_HOOKS = CODEX.hooks

# `wt config plugins claude hook` dispatches on the payload's event: worktree
# lifecycle, activity markers, and approval of entering a Worktrunk worktree.
CLAUDE_HOOK = "wt config plugins claude hook"
CLAUDE_MARKER = f"{CLAUDE_HOOK} || true"
CODEX_WORKING = "wt config state marker set 🤖 || true"
CODEX_WAITING = "wt config state marker set 💬 || true"
CODEX_CLEAR = "wt config state marker clear || true"


def _group(command: str, matcher: str | None = None, timeout: int | None = None, *,
           async_hook: bool = False) -> dict[str, Any]:
    hook: dict[str, Any] = {"type": "command", "command": command}
    if timeout is not None:
        hook["timeout"] = timeout
    if async_hook:
        hook["async"] = True
    group: dict[str, Any] = {"hooks": [hook]}
    if matcher is not None:
        group["matcher"] = matcher
    return group


def managed_hooks(harness: str) -> dict[str, dict[str, Any]]:
    """Event -> matcher group, as in the official plugins."""
    if harness == "codex":
        return {
            "UserPromptSubmit": _group(CODEX_WORKING),
            "PermissionRequest": _group(CODEX_WAITING, ""),
            "Stop": _group(CODEX_WAITING),
            "SessionEnd": _group(CODEX_CLEAR, timeout=3),
        }
    return {
        # Marker-only events run asynchronously so prompt submission, notifications and
        # turn completion do not wait on `wt`; SessionEnd stays synchronous so exit cleans up.
        "UserPromptSubmit": _group(CLAUDE_MARKER, async_hook=True),
        "Notification": _group(CLAUDE_MARKER, "", async_hook=True),
        "PreToolUse": _group(CLAUDE_MARKER, "AskUserQuestion"),
        "PermissionRequest": _group(CLAUDE_MARKER, ""),
        "Stop": _group(CLAUDE_MARKER, async_hook=True),
        "SessionEnd": _group(CLAUDE_MARKER, ""),
        # Failures must surface: a worktree that Worktrunk did not create is a bug.
        "WorktreeCreate": _group(CLAUDE_HOOK),
        "WorktreeRemove": _group(CLAUDE_HOOK),
    }


def paths(home: Path) -> list[Path]:
    return [home / CONFIG_TARGET, home / HYDRATE_TARGET, home / CLAUDE_SETTINGS, home / CODEX_HOOKS]


def plan(repo: Path, home: Path, *, preflight: bool = False) -> list[Write]:
    # Preflight runs before the Codex component materializes a repo-backed
    # legacy ~/.codex link; the real sync re-plans and accepts no link at all.
    allowed = repo.resolve() if preflight else None
    for target in paths(home):
        safe_target(target, home, label="Worktrunk", allowed_link=allowed)
    if preflight:
        return []
    desired: list[Write] = []
    for relative, target, mode in ((CONFIG_SOURCE, CONFIG_TARGET, 0o644), (HYDRATE_SOURCE, HYDRATE_TARGET, 0o755)):
        source = repo / relative
        if source.is_symlink() or not source.is_file():
            raise ValueError(f"Missing or symlinked Worktrunk source file: {source}")
        content = source.read_bytes()
        # wt-hydrate starts on the hooks' interpreter link, as the other launchers in ~/.local/bin.
        desired.append(Write(home / target, installed_launcher(content, home) if target == HYDRATE_TARGET else content,
                             mode))

    settings_path = home / CLAUDE_SETTINGS
    settings = read_settings(settings_path)
    merged = {**settings, "hooks": merge_hooks(settings.get("hooks"), managed_hooks("claude"), "Claude")}
    desired.append(json_write(settings_path, settings, merged, 0o600))

    hooks_path = home / CODEX_HOOKS
    codex = read_json(hooks_path, "Codex hooks.json")
    merged_codex = {**codex, "hooks": merge_hooks(codex.get("hooks"), managed_hooks("codex"), "Codex")}
    desired.append(json_write(hooks_path, codex, merged_codex, 0o600))
    return pending(desired)
