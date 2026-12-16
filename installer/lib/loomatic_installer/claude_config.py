#!/usr/bin/env python3
"""Exact Claude Code source whitelist and non-destructive native settings plan.

The settings merge also owns hook groups: the root notifier's (notify_hooks: PreToolUse on AskUserQuestion,
Notification on permission prompts), which forward a root session's question to ntfy when `mux notify on`
(docs/notify.md) and do nothing in a lane. A key, rule or hook group the baseline no longer manages stays until you
remove it (docs/cleanup.md).
"""
from __future__ import annotations

import copy
import os
from collections.abc import Iterable
from pathlib import Path
from typing import Any

import billing_config
from render_contracts import INSTALLED, installed_contract
import skill_selection
from harness_config import (NOTIFIER, Write, drop_hook_matching, json_write, managed_commands, merge_hooks,
                            notify_hooks, pending, read_settings, safe_target)


def source_files(repo: Path, home: Path, optional: Iterable[str] | None = None) -> list[tuple[Path, Path]]:
    """The managed files; optional: the enabled optional skills (None: the ones this home has installed)."""
    source = repo / "dotfiles/claude/.claude"
    target = home / ".claude"
    pairs = [(source / name, target / name) for name in ("CLAUDE.md",)]
    for name, relative, origin in skill_selection.whitelist(repo, home, optional):
        pairs.append((origin, target / "skills" / name / relative))
    targets = [target for _, target in pairs]
    if len(targets) != len(set(targets)):
        raise ValueError("Duplicate Claude source whitelist target")
    return pairs


def paths(repo: Path, home: Path) -> list[Path]:
    return [target for _, target in source_files(repo, home)] + [home / ".claude/settings.json"]


# Root-only orchestration and Engram: the baseline's values reasserted after a billing override (merge_settings).
ROOT_ONLY_DENY = "Agent"
ROOT_ONLY_LEAVES = ("autoMemoryEnabled",)


def merge_settings(current: dict[str, Any], baseline: dict[str, Any],
                   billing: dict[str, Any] | None = None) -> dict[str, Any]:
    """Own baseline leaves only; preserve unrelated permissions, hooks and plugins. Then the
    machine's billing override (billing_config: its [claude] leaves, checked) over the baseline, and last the
    baseline's root-only values again (the Agent denial, native memories off), which no override changes."""
    if current.get("apiKeyHelper"):
        raise ValueError("Preserving local Claude apiKeyHelper; remove it manually before subscription setup")
    result = copy.deepcopy(current)

    def merge(target: dict[str, Any], owned: dict[str, Any]) -> None:
        for key, value in owned.items():
            if isinstance(value, dict):
                previous = target.setdefault(key, {})
                if not isinstance(previous, dict):
                    raise ValueError(f"Claude managed setting {key} must be an object")
                merge(previous, value)
            else:
                target[key] = copy.deepcopy(value)

    current_permissions = current.get("permissions", {})
    baseline_permissions = baseline.get("permissions", {})
    unions: dict[str, list[str]] = {}
    for field in ("allow", "deny"):
        previous_rules = current_permissions.get(field, []) if isinstance(current_permissions, dict) else []
        managed_rules = baseline_permissions.get(field) if isinstance(baseline_permissions, dict) else None
        if not isinstance(previous_rules, list) or any(not isinstance(rule, str) for rule in previous_rules):
            raise ValueError(f"Claude permissions.{field} must be a string array")
        if managed_rules is None:
            continue
        if not isinstance(managed_rules, list) or any(not isinstance(rule, str) for rule in managed_rules):
            raise ValueError(f"Managed Claude permissions.{field} must be a string array")
        unions[field] = list(dict.fromkeys(previous_rules + managed_rules))
    merge(result, baseline)
    for field, rules in unions.items():
        result["permissions"][field] = rules
    if billing:
        billing_config.apply_claude(result, billing)
    for key in ROOT_ONLY_LEAVES:
        if key in baseline:
            result[key] = copy.deepcopy(baseline[key])
    if ROOT_ONLY_DENY in unions.get("deny", ()) and ROOT_ONLY_DENY not in result["permissions"]["deny"]:
        result["permissions"]["deny"].append(ROOT_ONLY_DENY)
    if any(not isinstance(value, str) for value in result.get("env", {}).values()):
        raise ValueError("Claude env values must be strings")
    return result


def billing_notes(repo: Path, home: Path) -> list[str]:
    """The Claude billing defaults this home's billing override changes (install log, doctor)."""
    return billing_config.harness_notes(home, "claude", read_settings(repo / "dotfiles/claude/.claude/settings.json"))


def plan(repo: Path, home: Path, optional: Iterable[str] | None = None) -> list[Write]:
    configured = os.environ.get("CLAUDE_CONFIG_DIR")
    if configured and Path(configured).expanduser().resolve() != (home / ".claude").resolve():
        raise ValueError("CLAUDE_CONFIG_DIR differs from --home/.claude; select the intended home or unset it before sync")
    pairs = source_files(repo, home, optional)
    settings = home / ".claude/settings.json"
    # Validate every destination and all settings before the first write.
    for target in [*(target for _, target in pairs), settings]:
        safe_target(target, home)
    current = read_settings(settings)
    merged = merge_settings(current, read_settings(repo / "dotfiles/claude/.claude/settings.json"),
                            billing=billing_config.load_overrides(home).get("claude"))
    notify = notify_hooks(home)
    # Every earlier sync's form of the notifier goes (replaced, never doubled).
    kept = drop_hook_matching(merged.get("hooks"), home / NOTIFIER, home=home,
                              keep=managed_commands(notify), label="~/.claude/settings.json hooks")
    merged["hooks"] = merge_hooks(kept, notify, "Claude")
    desired = []
    for source, target in pairs:
        if source.is_symlink() or not source.is_file():
            raise ValueError(f"Missing or symlinked Claude source file: {source}")
        # The root contract is rendered with this home's profile (installer/sync.py render-contracts).
        content = installed_contract(repo, home, "claude") if target == home / INSTALLED["claude"] else source.read_bytes()
        desired.append(Write(target, content, 0o755 if source.suffix == ".py" else 0o644))
    # Preserves byte representation and mtime when the semantic value already matches.
    desired.append(json_write(settings, current, merged, 0o600))
    return pending(desired)
