#!/usr/bin/env python3
"""Antigravity CLI (`agy`) root harness: exact source whitelist, settings leaves and hook groups.

The root contract goes to ~/.gemini/GEMINI.md and the shared skills to
~/.gemini/config/skills, both as real files (orchestration comes from ~/.agents/skills,
which agy also reads). settings.json gets only the
baseline's top-level leaves and loses the keys antigravity/retired-settings.toml
lists, while they hold a formerly managed value; hooks.json gets five named groups this component
owns, named loomatic-* (Engram recall at SessionStart, a PreToolUse hook denying native
subagents, the lane authority guard as a PreToolUse hook on run_command,
the root notifier as a PreToolUse hook on ask_question, which forwards a root
session's question to ntfy when `mux notify on` and answers the neutral `ask`,
and the lane session hook at PreInvocation, which inside a lane records the lane's
own conversation, for `lane start --resume` by hand, and answers `{}`)
and loses the group of the removed YOLO mode and the same five groups under their
former dotfiles-* names (RETIRED_GROUPS), so a renamed group never runs twice. Rex's `rex` skill stub (which
`rex skill setup` writes for the other harnesses; Rex does not support
Antigravity) is copied into the skills, with no hook, only while Rex has set
itself up in this home (rex_agents.py).
Every other key and group, Herdr's integration hook included, is kept. Login, conversations and account state stay machine-local.
"""
from __future__ import annotations

import copy
import shlex
from collections.abc import Iterable
from pathlib import Path
from typing import Any

import billing_config
from engram_config import SKILL_SOURCE, hook_command
import rex_agents
from render_contracts import installed_contract
import skill_selection
from harness_config import RetiredKeys, Write, drop_retired_keys, json_write, lane_guard_command, \
    lane_session_command, load_retired, notify_command, pending, read_json, safe_target

CONTRACT = ("antigravity/.gemini/GEMINI.md", ".gemini/GEMINI.md")
SKILLS_TARGET = ".gemini/config/skills"
# Skills whose canonical source lives with their own component. Not orchestration: agy reads ~/.agents/skills natively
# (1.5.28), where the orchestration component installs it, so a copy here was a second skill of the same name
# (system review carbon-a #3; the former copy is retired by fingerprint, config/retired-paths.json).
EXTRA_SKILLS = (
    (SKILL_SOURCE, "engram-memory"),
)
SETTINGS_SOURCE = "antigravity/.gemini/antigravity-cli/settings.json"
SETTINGS = ".gemini/antigravity-cli/settings.json"
RETIRED_SETTINGS = "antigravity/retired-settings.toml"
HOOKS = ".gemini/config/hooks.json"
ENGRAM_GROUP = "loomatic-engram"
ROOT_ONLY_GROUP = "loomatic-root-only"
LANE_GROUP = "loomatic-lane-authority"
NOTIFY_GROUP = "loomatic-root-notify"
SESSION_GROUP = "loomatic-lane-session"
# Groups this component formerly owned, removed on sync: YOLO mode (since removed), and the five groups above under
# their names before the rename (dotfiles-*), which the loomatic-* ones replace, so no hook runs twice.
RETIRED_GROUPS = ("dotfiles-yolo", "dotfiles-engram", "dotfiles-root-only", "dotfiles-lane-authority",
                  "dotfiles-root-notify", "dotfiles-lane-session")
SHELL_TOOLS = "run_command"
QUESTION_TOOLS = "ask_question"
# Native subagents, the native swarm and native workflows, by tool name as agy 1.5.28 names them (read from its
# bundled binary: the agent tools invoke_subagent, define_subagent, manage_subagents and send_message, of its
# agent_tools.proto; the swarm coordinator's tools swarm, post_message, read_board and swarm_wait, which /swarm hands
# the model; run_workflow, whose Python script fans out agents with `agent`, `parallel`, `pipeline` and `phase`, its
# bundled run-workflow skill). The matcher is an RE2 regular expression; its bundled hooks docs do not say how agy
# anchors it, so it is grouped and anchored here: it matches these whole names however agy applies it, and never a
# tool that only contains one (mcp__discord__send_message, browser_subagent).
SUBAGENT_TOOLS = ("^(invoke_subagent|define_subagent|manage_subagents|send_message|"
                  "swarm|post_message|read_board|swarm_wait|run_workflow)$")
DENY = ('{"decision":"deny","reason":"Root-only harness: no native subagents. Delegate to a separate '
        'root session through Rex or Herdr (orchestration skill)."}')


def source_files(repo: Path, home: Path, optional: Iterable[str] | None = None) -> list[tuple[Path, Path]]:
    """The managed files; optional: the enabled optional skills (None: the ones this home has installed)."""
    pairs = [(repo / CONTRACT[0], home / CONTRACT[1])]
    target = home / SKILLS_TARGET
    pairs.extend((repo / "skills" / name / relative, target / name / relative)
                 for name, relative in skill_selection.whitelist(repo, home, optional))
    pairs.extend((repo / source, target / name / "SKILL.md") for source, name in EXTRA_SKILLS)
    targets = [path for _, path in pairs]
    if len(targets) != len(set(targets)):
        raise ValueError("Duplicate Antigravity source whitelist target")
    return pairs


def paths(repo: Path, home: Path) -> list[Path]:
    return [target for _, target in source_files(repo, home)] + [home / rex_agents.ANTIGRAVITY_STUB,
                                                                  home / SETTINGS, home / HOOKS]


def retired_settings(path: Path) -> RetiredKeys:
    """The keys of antigravity/retired-settings.toml, each with every value the baseline once gave it."""
    return load_retired(path, ("keys",), (), label="Antigravity")["keys"]


def merge_settings(current: dict[str, Any], baseline: dict[str, Any], retired: RetiredKeys = (),
                   billing: dict[str, Any] | None = None) -> dict[str, Any]:
    """Own the baseline's top-level leaves only and drop retired keys at a formerly managed value; everything
    else stays as the user left it. The machine's billing override (billing_config: its [antigravity] leaves,
    checked) wins over the baseline."""
    if any(isinstance(value, (dict, list)) for value in baseline.values()):
        raise ValueError("Antigravity settings baseline must hold top-level leaves only")
    result = {**copy.deepcopy(current), **baseline}
    if billing:
        billing_config.apply_antigravity(result, billing)
    drop_retired_keys(result, baseline, retired, label="Antigravity")
    return result


def billing_notes(repo: Path, home: Path) -> list[str]:
    """The Antigravity billing defaults this home's billing override changes (install log, doctor)."""
    return billing_config.harness_notes(home, "antigravity",
                                        read_json(repo / SETTINGS_SOURCE, "Antigravity settings baseline"))


def managed_hooks(home: Path) -> dict[str, dict[str, Any]]:
    """Named hook groups this component owns, in Antigravity's hooks.json shape."""
    return {
        ENGRAM_GROUP: {"SessionStart": [{"type": "command", "command": hook_command(home, "antigravity"),
                                         "timeout": 30}]},
        ROOT_ONLY_GROUP: {"PreToolUse": [{"matcher": SUBAGENT_TOOLS, "hooks": [
            {"type": "command", "command": f"printf '%s\\n' {shlex.quote(DENY)}", "timeout": 5}]}]},
        LANE_GROUP: {"PreToolUse": [{"matcher": SHELL_TOOLS, "hooks": [
            {"type": "command", "command": lane_guard_command(home, "agy"), "timeout": 15}]}]},
        NOTIFY_GROUP: {"PreToolUse": [{"matcher": QUESTION_TOOLS, "hooks": [
            {"type": "command", "command": notify_command(home, "agy"), "timeout": 10}]}]},
        SESSION_GROUP: {"PreInvocation": [{"type": "command", "command": lane_session_command(home, "agy"),
                                           "timeout": 10}]},
    }


def merge_hooks(current: dict[str, Any], home: Path) -> dict[str, Any]:
    result = {name: copy.deepcopy(group) for name, group in current.items() if name not in RETIRED_GROUPS}
    result.update(copy.deepcopy(managed_hooks(home)))
    return result


def plan(repo: Path, home: Path, *, preflight: bool = False, optional: Iterable[str] | None = None) -> list[Write]:
    pairs = source_files(repo, home, optional)
    settings, hooks = home / SETTINGS, home / HOOKS
    # Validate every destination and both JSON files before the first write.
    rex_stub = rex_agents.antigravity_stub(home)
    for target in [*(target for _, target in pairs), *([rex_stub.path] if rex_stub else []), settings, hooks]:
        safe_target(target, home, label="Antigravity")
    current_settings = read_json(settings, "Antigravity settings.json")
    merged_settings = merge_settings(current_settings, read_json(repo / SETTINGS_SOURCE, "Antigravity settings baseline"),
                                     retired_settings(repo / RETIRED_SETTINGS),
                                     billing_config.load_overrides(home).get("antigravity"))
    current_hooks = read_json(hooks, "Antigravity hooks.json")
    merged_hooks = merge_hooks(current_hooks, home)
    if preflight:
        return []
    desired = []
    for source, target in pairs:
        if source.is_symlink() or not source.is_file():
            raise ValueError(f"Missing or symlinked Antigravity source file: {source}")
        # The root contract is rendered with this home's profile (scripts/render_contracts.py).
        content = installed_contract(repo, home, "antigravity") if target == home / CONTRACT[1] else source.read_bytes()
        desired.append(Write(target, content, 0o755 if source.suffix == ".py" else 0o644))
    if rex_stub is not None:
        desired.append(rex_stub)
    desired.append(json_write(settings, current_settings, merged_settings, 0o600))
    desired.append(json_write(hooks, current_hooks, merged_hooks, 0o600))
    return pending(desired)
