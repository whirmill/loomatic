#!/usr/bin/env python3
"""Exact Claude Code source whitelist and non-destructive native settings plan.

The settings merge also owns hook groups: PreToolUse on Bash running the lane
authority guard (lane_guard_command), which refuses unauthorized lane commands, and the
root notifier's groups (notify_hooks: PreToolUse on AskUserQuestion, Notification on
permission prompts), which forward a root session's question to ntfy when `mux notify on`
(docs/notify.md) and do nothing in a lane, and the warn-only foreground advice
(foreground_advice_hooks: PreToolUse on Bash, mux/lib/foreground_advice.py). Sync also drops the settings keys and permission
rules the baseline no longer manages (claude/retired-settings.toml), each only while it holds
a formerly managed value.
"""
from __future__ import annotations

import copy
import os
from collections.abc import Iterable
from dataclasses import dataclass
from pathlib import Path
from typing import Any

from render_contracts import INSTALLED, installed_contract
import skill_selection
from harness_config import (RetiredKeys, Write, drop_legacy_hooks, drop_retired_entries, drop_retired_keys, json_write,
                            foreground_advice_hooks, lane_guard_hooks, load_retired, merge_hooks,
                            notify_hooks, pending,
                            read_settings, safe_target)


def source_files(repo: Path, home: Path, optional: Iterable[str] | None = None) -> list[tuple[Path, Path]]:
    """The managed files; optional: the enabled optional skills (None: the ones this home has installed)."""
    source = repo / "claude/.claude"
    target = home / ".claude"
    pairs = [(source / name, target / name) for name in ("CLAUDE.md",)]
    root = repo / "skills"
    for name, relative in skill_selection.whitelist(repo, home, optional):
        pairs.append((root / name / relative, target / "skills" / name / relative))
    targets = [target for _, target in pairs]
    if len(targets) != len(set(targets)):
        raise ValueError("Duplicate Claude source whitelist target")
    return pairs


def paths(repo: Path, home: Path) -> list[Path]:
    return [target for _, target in source_files(repo, home)] + [home / ".claude/settings.json"]


RETIRED_SETTINGS = "claude/retired-settings.toml"


@dataclass(frozen=True)
class RetiredSettings:
    """Settings the baseline once managed: key paths with every formerly managed value, and permission rules."""
    keys: RetiredKeys = ()
    allow: frozenset[str] = frozenset()
    deny: frozenset[str] = frozenset()


def retired_settings(path: Path) -> RetiredSettings:
    """Read claude/retired-settings.toml: `keys` ([[keys]] path + values), `allow` and `deny` rule lists."""
    data = load_retired(path, ("keys",), ("allow", "deny"), label="Claude")
    for field in ("allow", "deny"):
        if any(not isinstance(rule, str) for rule in data[field]):
            raise ValueError(f"Retired Claude permissions.{field} must be a string array")
    return RetiredSettings(data["keys"], frozenset(data["allow"]), frozenset(data["deny"]))


def drop_retired(settings: dict[str, Any], baseline: dict[str, Any], retired: RetiredSettings) -> None:
    """Remove retired keys holding a formerly managed value and retired rules, in place; prune emptied objects."""
    permissions = settings.get("permissions")
    managed_permissions = baseline.get("permissions") if isinstance(baseline.get("permissions"), dict) else {}
    for field, rules in (("allow", retired.allow), ("deny", retired.deny)):
        installed = permissions.get(field) if isinstance(permissions, dict) else None
        kept = drop_retired_entries(installed if isinstance(installed, list) else [], sorted(rules),
                                    managed_permissions.get(field, []), label=f"Claude permissions.{field}")
        if isinstance(installed, list):
            permissions[field] = kept
    drop_retired_keys(settings, baseline, retired.keys, label="Claude")


def merge_settings(current: dict[str, Any], baseline: dict[str, Any],
                   retired: RetiredSettings = RetiredSettings()) -> dict[str, Any]:
    """Own baseline leaves only; preserve unrelated permissions, hooks and plugins; drop retired settings."""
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
    drop_retired(result, baseline, retired)
    if any(not isinstance(value, str) for value in result.get("env", {}).values()):
        raise ValueError("Claude env values must be strings")
    return result


def plan(repo: Path, home: Path, optional: Iterable[str] | None = None) -> list[Write]:
    configured = os.environ.get("CLAUDE_CONFIG_DIR")
    if configured and Path(configured).expanduser().resolve() != (home / ".claude").resolve():
        raise ValueError("CLAUDE_CONFIG_DIR differs from --home/.claude; select the intended home or unset it before sync")
    pairs = source_files(repo, home, optional)
    settings = home / ".claude/settings.json"
    # Validate every destination and all settings before the first write/journal.
    for target in [*(target for _, target in pairs), settings]:
        safe_target(target, home)
    current = read_settings(settings)
    merged = merge_settings(current, read_settings(repo / "claude/.claude/settings.json"),
                            retired_settings(repo / RETIRED_SETTINGS))
    guard, notify = lane_guard_hooks(home, "claude"), notify_hooks(home)
    # An earlier sync wrote the guard on the former interpreter link, and both groups with an earlier lane marker
    # (harness_config.earlier_forms): replaced, never doubled.
    merged["hooks"] = merge_hooks(drop_legacy_hooks(merged.get("hooks"), home, guard), guard, "Claude")
    merged["hooks"] = merge_hooks(drop_legacy_hooks(merged["hooks"], home, notify), notify, "Claude")
    merged["hooks"] = merge_hooks(merged["hooks"], foreground_advice_hooks(home), "Claude")
    desired = []
    for source, target in pairs:
        if source.is_symlink() or not source.is_file():
            raise ValueError(f"Missing or symlinked Claude source file: {source}")
        # The root contract is rendered with this home's profile (scripts/render_contracts.py).
        content = installed_contract(repo, home, "claude") if target == home / INSTALLED["claude"] else source.read_bytes()
        desired.append(Write(target, content, 0o755 if source.suffix == ".py" else 0o644))
    # Preserves byte representation and mtime when the semantic value already matches.
    desired.append(json_write(settings, current, merged, 0o600))
    return pending(desired)
