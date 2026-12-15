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
managed_projection and settings_drift state the same rules as names and states, for the
machine report (check_machines.py), which never sees a settings value.
"""
from __future__ import annotations

import copy
import os
from collections.abc import Iterable
from dataclasses import dataclass
from pathlib import Path
from typing import Any

import billing_config
from render_contracts import INSTALLED, installed_contract
import skill_selection
from harness_config import (RetiredKeys, Write, drop_legacy_hooks, drop_retired_entries, drop_retired_keys, json_write,
                            foreground_advice_hooks, lane_guard_hooks, legacy_hooks, load_retired, merge_hooks,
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


# Root-only orchestration and Engram: the baseline's values reasserted after a billing override (merge_settings).
ROOT_ONLY_DENY = "Agent"
ROOT_ONLY_LEAVES = ("autoMemoryEnabled",)


def merge_settings(current: dict[str, Any], baseline: dict[str, Any],
                   retired: RetiredSettings = RetiredSettings(),
                   billing: dict[str, Any] | None = None) -> dict[str, Any]:
    """Own baseline leaves only; preserve unrelated permissions, hooks and plugins; drop retired settings. Then the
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
    drop_retired(result, baseline, retired)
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


# Stands for the home in managed_projection: the lane guard's hook commands name the home of the machine they run on.
HOME_TOKEN = "/@@LOOMATIC_HOME@@"


def managed_projection(baseline: dict[str, Any], retired: RetiredSettings = RetiredSettings()) -> dict[str, Any]:
    """What sync manages in ~/.claude/settings.json, as plain JSON for settings_drift: the baseline leaves it resets
    (path, value), the permission rules it adds, the retired keys (path, formerly managed values) and rules it drops,
    the hook groups it owns (merge_hooks) and every earlier sync's forms of them (before the hooks' interpreter
    moved, before the lane's rename), which it replaces (legacy_hooks: event -> groups). Hook commands carry HOME_TOKEN for the home. Raises ValueError where merge_settings would (a
    key both managed and retired)."""
    merge_settings({}, baseline, retired)
    leaves: list[list[Any]] = []

    def walk(node: dict[str, Any], path: list[str]) -> None:
        for key, value in node.items():
            if isinstance(value, dict):
                walk(value, [*path, key])
            elif not (path == ["permissions"] and key in ("allow", "deny")):  # unions, not leaves
                leaves.append([[*path, key], copy.deepcopy(value)])
    walk(baseline, [])
    permissions = baseline.get("permissions") if isinstance(baseline.get("permissions"), dict) else {}
    home = Path(HOME_TOKEN)
    guard = lane_guard_hooks(home, "claude")
    return {"home_token": HOME_TOKEN, "leaves": leaves,
            "rules": {field: list(permissions.get(field) or []) for field in ("allow", "deny")},
            "retired_keys": [[list(path), list(values)] for path, values in retired.keys],
            "retired_rules": {"allow": sorted(retired.allow), "deny": sorted(retired.deny)},
            "hooks": guard, "legacy_hooks": legacy_hooks(home, guard)}


def settings_drift(home, spec):  # untyped on purpose: shipped as source (see below)
    """How <home>/.claude/settings.json departs from managed_projection's spec, in names and states only, never a
    value: `file` (ok, absent, unreadable, not an object), `blockers` (why sync would refuse the file, so nothing
    below is fixed by it), `leaves` (dotted path -> missing or differs), `rules` (managed permission rules missing),
    `retired` (retired keys still holding a formerly managed value, retired rules still listed), `hooks` (event ->
    missing or changed: the owned group must be exactly the managed one, its hooks in that order, and only one;
    or "in an earlier sync's form" while a group a sync wrote before the hooks' interpreter moved or before the
    lane's rename is left).
    Local additions are never named.

    Self-contained on purpose: check_machines ships this function's source in its probe, which runs on each machine
    with nothing from this repository, so it imports only the standard library, inside, and its annotations stay
    off."""
    import json

    def same(left, right):
        return json.dumps(left, sort_keys=True) == json.dumps(right, sort_keys=True)

    def at_home(value):
        if isinstance(value, str):
            return value.replace(spec["home_token"], str(home))
        if isinstance(value, list):
            return [at_home(item) for item in value]
        if isinstance(value, dict):
            return {key: at_home(item) for key, item in value.items()}
        return value

    drift = {"file": "ok", "blockers": [], "leaves": {}, "rules": {}, "retired": [], "hooks": {}}
    blockers = drift["blockers"]
    target = home / ".claude/settings.json"
    if "'" in str(home):
        blockers.append("the home path holds a quote")
    for path in (home / ".claude", target):
        if path.is_symlink():
            blockers.append(f"~/{path.relative_to(home)} is a symlink")
    if not target.exists():
        drift["file"] = "absent"
        return drift
    try:
        settings = json.loads(target.read_text())
    except (OSError, UnicodeError, ValueError):  # the decoder's message may quote the file: never kept
        drift["file"] = "unreadable"
        return drift
    if not isinstance(settings, dict):
        drift["file"] = "not an object"
        return drift
    if settings.get("apiKeyHelper"):
        blockers.append("apiKeyHelper is set")

    def find(path):
        """(parent object or None, blocked dotted prefix or None) of a key path."""
        node = settings
        for depth, part in enumerate(path[:-1]):
            if part not in node:
                return None, None
            if not isinstance(node[part], dict):
                return None, ".".join(path[:depth + 1])
            node = node[part]
        return node, None

    for path, value in spec["leaves"]:
        parent, blocked = find(path)
        if blocked and f"{blocked} must be an object" not in blockers:
            blockers.append(f"{blocked} must be an object")
        elif parent is None or path[-1] not in parent:
            drift["leaves"][".".join(path)] = "missing"
        elif not same(parent[path[-1]], value):
            drift["leaves"][".".join(path)] = "differs"
    for path, values in spec["retired_keys"]:
        parent, _ = find(path)
        if parent is not None and path[-1] in parent and any(same(parent[path[-1]], value) for value in values):
            drift["retired"].append(".".join(path))
    permissions = settings.get("permissions", {})
    if not isinstance(permissions, dict):
        if "permissions must be an object" not in blockers:  # a managed leaf under it may have named it
            blockers.append("permissions must be an object")
        permissions = {}
    for field in ("allow", "deny"):
        installed = permissions.get(field, [])
        if not isinstance(installed, list) or any(not isinstance(rule, str) for rule in installed):
            blockers.append(f"permissions.{field} must be a string array")
            installed = []
        missing = [rule for rule in spec["rules"][field] if rule not in installed]
        if missing:
            drift["rules"][field] = missing
        drift["retired"] += [f"permissions.{field} {rule}" for rule in spec["retired_rules"][field] if rule in installed]
    env = settings.get("env")
    if isinstance(env, dict):
        blockers += [f"env.{name} is not a string" for name, value in env.items() if not isinstance(value, str)]
    hooks = settings.get("hooks")
    if hooks is None:  # merge_hooks treats a null hooks as none
        hooks = {}
    if not isinstance(hooks, dict):
        blockers.append("hooks must be an object")
        hooks = {}
    for event, group in at_home(spec["hooks"]).items():
        groups = hooks.get(event, [])
        if not isinstance(groups, list) or any(not isinstance(item, dict) for item in groups):
            blockers.append(f"hooks.{event} must be an array of objects")
            continue
        command = group["hooks"][0]["command"]
        owned = [item for item in groups if isinstance(item.get("hooks"), list)
                 and any(isinstance(hook, dict) and hook.get("command") == command for hook in item["hooks"])]
        if not owned:
            drift["hooks"][event] = "missing"
        elif len(owned) > 1 or not same(owned[0], group):
            drift["hooks"][event] = "changed"
    # A group an earlier sync wrote (before the hooks' interpreter moved, or before the lane's rename): sync replaces
    # it. Named only where sync drops it (harness_config.drop_hook: a non-empty group running that command alone); a
    # group mixing it with a local hook by hand is kept by sync, so not named here, and needs manual cleanup. Each
    # event lists those forms (a single group in a spec from before the rename).
    for event, forms in at_home(spec.get("legacy_hooks") or {}).items():
        groups = hooks.get(event, [])
        for group in forms if isinstance(forms, list) else [forms]:
            command = group["hooks"][0]["command"]
            if isinstance(groups, list) and any(isinstance(item, dict) and isinstance(item.get("hooks"), list)
                                                and item["hooks"]
                                                and all(isinstance(hook, dict) and hook.get("command") == command
                                                        for hook in item["hooks"]) for item in groups):
                drift["hooks"][event] = "in an earlier sync's form"
    return drift


def billing_notes(repo: Path, home: Path) -> list[str]:
    """The Claude billing defaults this home's billing override changes (install log, doctor)."""
    return billing_config.harness_notes(home, "claude", read_settings(repo / "claude/.claude/settings.json"))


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
                            retired_settings(repo / RETIRED_SETTINGS),
                            billing_config.load_overrides(home).get("claude"))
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
