#!/usr/bin/env python3
"""Harness billing settings: the installer's prudent defaults and their machine-local overrides (issue #160).

The baselines set them (dotfiles/claude/.claude/settings.json: the effort cap, fast mode off, the subscription login, the
native fallback off and the blanked API credential variables; Antigravity's settings: AI credits off; Codex's
config.toml: the ChatGPT login). A machine that decides otherwise overrides them here, never in the baselines:

- Claude Code and Antigravity: ~/.config/loomatic/billing.local.toml (BILLING_LOCAL), machine-local, one table per
  harness ([claude], [antigravity]), read only by the installer's mergers (claude_config.merge_settings,
  antigravity_config.merge_settings), never by a harness. Only the leaves of CLAUDE_LEAVES and
  ANTIGRAVITY_LEAVES are taken; any other key or value is refused before anything is written (fail closed).
  A credential variable is never a value here: [claude.env] only says whether the installer blanks it (true,
  the default) or leaves it to the environment (false).
- Codex: its own ~/.codex/config.local.toml, merged by render_codex_config.py over the baseline as before; the
  leaves of CODEX_LEAVES it changes are reported as overridden billing defaults, and a value re-enabling native
  subagents or memories is reported as not applied (render_codex_config reapplies root-only last).

Every overridden default is reported in the install log and in doctor (notes()).
"""
from __future__ import annotations

import tomllib
from collections.abc import Mapping
from pathlib import Path
from typing import Any

from harness.registry import BY_KEY, HARNESSES as REGISTRY

BILLING_LOCAL = ".config/loomatic/billing.local.toml"
SHOWN = "~/" + BILLING_LOCAL
CLAUDE_EFFORTS = ("low", "medium", "high", "xhigh", "max")
CLAUDE_LOGINS = ("claudeai", "console")
# The variables dotfiles/claude/.claude/settings.json blanks, so a shell's API key or provider switch never bills a session.
CLAUDE_CREDENTIAL_ENV = ("ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "CLAUDE_CODE_USE_BEDROCK",
                         "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY")


def _one_of(choices: tuple[str, ...]):
    def check(value: object) -> bool:
        return isinstance(value, str) and value in choices
    check.__doc__ = " or ".join(repr(choice) for choice in choices)
    return check


def _boolean(value: object) -> bool:
    return isinstance(value, bool)


_boolean.__doc__ = "true or false"


def _models(value: object) -> bool:
    return isinstance(value, str) or (isinstance(value, list) and all(isinstance(item, str) for item in value))


_models.__doc__ = "a model name or a list of them"

# The billing leaves an override may set, per harness: key -> its check (the check's docstring names the values).
CLAUDE_LEAVES = {
    "maxEffortLevel": _one_of(CLAUDE_EFFORTS),  # the effort cap
    "fastMode": _boolean,
    "forceLoginMethod": _one_of(CLAUDE_LOGINS),  # claudeai: the subscription login
    "fallbackModel": _models,  # [] : no native fallback model
}
ANTIGRAVITY_LEAVES = {"useG1Credits": _boolean}  # AI credits
# The harnesses with a billing table (the registry's billing flag), each with its leaves.
_LEAVES = {"claude": CLAUDE_LEAVES, "antigravity": ANTIGRAVITY_LEAVES}
HARNESSES = {harness.key: _LEAVES[harness.key] for harness in REGISTRY if harness.billing}
# Codex's billing leaves in dotfiles/codex/.codex/config.toml (and the provider and service tier it leaves to Codex's default):
# a config.local.toml that sets one is reported as an overridden billing default.
CODEX_LEAVES = ("forced_login_method", "model_provider", "service_tier", "model_reasoning_effort",
                "plan_mode_reasoning_effort")
# Root-only and Engram settings render_codex_config.py reapplies last, from this one table (the notes read it too):
# (path, the value that wins).
CODEX_ROOT_ONLY = ((("features", "multi_agent"), False), (("features", "multi_agent_v2"), False),
                   (("features", "memories"), False), (("memories", "generate_memories"), False),
                   (("memories", "use_memories"), False))


def load_overrides(home: Path) -> dict[str, dict[str, Any]]:
    """The checked billing overrides of home's BILLING_LOCAL, per harness ({} without the file). ValueError for an
    unreadable file, an unknown table, a non-billing key or a bad value, naming the key, never a value."""
    path = home / BILLING_LOCAL
    if not path.exists() and not path.is_symlink():
        return {}
    try:
        text = path.read_text()
    except (OSError, UnicodeError) as error:
        raise ValueError(f"{SHOWN}: unreadable billing overrides ({type(error).__name__}); nothing written") from None
    return parse_overrides(text)


def parse_overrides(text: str) -> dict[str, dict[str, Any]]:
    """BILLING_LOCAL's text, checked as load_overrides says (the overlay checks a source with it too)."""
    try:
        data = tomllib.loads(text)
    except tomllib.TOMLDecodeError as error:
        raise ValueError(f"{SHOWN}: unreadable billing overrides ({type(error).__name__}); nothing written") from None
    unknown = sorted(set(data) - set(HARNESSES))
    if unknown:
        raise ValueError(f"{SHOWN}: unknown table(s) {', '.join(unknown)} (one table per harness: "
                         f"{', '.join(HARNESSES)}; Codex keeps ~/.codex/config.local.toml); nothing written")
    overrides: dict[str, dict[str, Any]] = {}
    for harness, leaves in HARNESSES.items():
        table = data.get(harness)
        if table is None:
            continue
        if not isinstance(table, dict):
            raise ValueError(f"{SHOWN}: {harness} must be a table, [{harness}]; nothing written")
        allowed = [*leaves, *(["env"] if harness == "claude" else [])]
        for key, value in table.items():
            if key not in allowed:
                raise ValueError(f"{SHOWN}: [{harness}] {key} is no billing setting, refused (billing settings: "
                                 f"{', '.join(allowed)}); nothing written")
            if key == "env":
                check_claude_env(value)
            elif not leaves[key](value):
                raise ValueError(f"{SHOWN}: [{harness}] {key} must be {leaves[key].__doc__}; nothing written")
        overrides[harness] = dict(table)
    return overrides


def check_claude_env(value: object) -> None:
    if not isinstance(value, dict):
        raise ValueError(f"{SHOWN}: [claude.env] must be a table; nothing written")
    for name, blank in value.items():
        if name not in CLAUDE_CREDENTIAL_ENV:
            raise ValueError(f"{SHOWN}: [claude.env] {name} is no billing setting, refused (the blanked variables: "
                             f"{', '.join(CLAUDE_CREDENTIAL_ENV)}); nothing written")
        if not isinstance(blank, bool):
            # A credential never goes in an overlay: only whether the installer blanks the variable.
            raise ValueError(f"{SHOWN}: [claude.env] {name} must be true (blanked) or false (left to the environment), "
                             "never a value; nothing written")


def apply_claude(result: dict[str, Any], override: Mapping[str, Any]) -> None:
    """The Claude override's leaves over the merged settings, in place: a leaf replaces the baseline's, an env
    variable set false is no longer blanked (removed while it holds the blank the baseline wrote)."""
    for key, value in override.items():
        if key == "env":
            env = result.get("env")
            for name, blank in value.items():
                if not blank and isinstance(env, dict) and env.get(name) == "":
                    del env[name]
        else:
            result[key] = value


def apply_antigravity(result: dict[str, Any], override: Mapping[str, Any]) -> None:
    result.update(override)


def _leaf(data: Mapping[str, Any], path: tuple[str, ...]) -> tuple[bool, Any]:
    node: Any = data
    for part in path:
        if not isinstance(node, Mapping) or part not in node:
            return False, None
        node = node[part]
    return True, node


def codex_notes(baseline: Mapping[str, Any], overlay: Mapping[str, Any] | None) -> list[str]:
    """What ~/.codex/config.local.toml changes of the billing defaults (overridden) and of root-only (not applied)."""
    if not overlay:
        return []
    notes = []
    for key in CODEX_LEAVES:
        if key in overlay and (key not in baseline or overlay[key] != baseline[key]):
            default = repr(baseline[key]) if key in baseline else "Codex's own"
            notes.append(f"billing: Codex {key} = {overlay[key]!r} overrides the default {default} "
                         "(~/.codex/config.local.toml)")
    for path, value in CODEX_ROOT_ONLY:
        present, wanted = _leaf(overlay, path)
        if present and wanted != value:
            notes.append(f"billing: Codex {'.'.join(path)} = {wanted!r} in ~/.codex/config.local.toml is not applied: "
                         f"root-only orchestration and Engram keep it {value!r}")
    return notes


def harness_notes(home: Path, harness: str, baseline: Mapping[str, Any]) -> list[str]:
    """The billing defaults of harness ("claude", "antigravity") that BILLING_LOCAL overrides."""
    notes = []
    label = BY_KEY[harness].label
    for key, value in load_overrides(home).get(harness, {}).items():
        if key == "env":
            for name, blank in value.items():
                if not blank:
                    notes.append(f"billing: {label} env.{name} is left to the environment, not blanked ({SHOWN})")
        elif baseline.get(key) != value:
            notes.append(f"billing: {label} {key} = {value!r} overrides the default {baseline.get(key)!r} ({SHOWN})")
    return notes
