#!/usr/bin/env python3
"""Installed-runtime check for the claude component's lean context.

Runs the installed, pinned Claude Code twice with `/context`: no model call, no
session saved, no setting sources but the baseline (so no account, user or synced
skill), from a temporary directory, without the claude.ai connectors or Chrome.
- With the baseline, it fails when Claude Code lists a skill to the model in full:
  after a pin bump a new bundled skill shows up here until the baseline's
  skillOverrides hides it (or a decision keeps it). A `name-only` skill is listed by
  design.
- With the baseline's skillOverrides cleared, it fails when a skill the baseline
  hides with `user-invocable-only` is listed to the model but is not a slash command
  of that session: a model-only skill, which that override makes unreachable; it
  needs `name-only`.
- With the baseline, it fails when the session's tool list (the init message) offers a
  tool that the baseline denies by bare name: a pin bump that renames a tool, or a
  deny rule that stopped removing it. Non-interactive sessions never load the Artifact
  and SendFeedback tools, so their per-launch switches (env.zsh, lane) are
  verified live only.
- It warns (never fails) when a skill that claude.ai syncs into this Claude Code for the
  signed-in organization (the sync manifests under <config>/skills/synced, names only) is
  not hidden by the baseline's skillOverrides under both its names: the probes
  load no synced skill, and a new one reaches every live session until it is added.
Claude may still update its own counters in ~/.claude.json.
"""
from __future__ import annotations

import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import tomllib
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
BASELINE = ROOT / "dotfiles/claude/.claude/settings.json"
# The calling Claude session's own variables: a nested probe must start as a fresh session.
SESSION = ("CLAUDECODE", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_CHILD_SESSION", "CLAUDE_CODE_ENTRYPOINT",
           "CLAUDE_CODE_MESSAGING_SOCKET", "CLAUDE_CODE_MESSAGING_TOKEN", "CLAUDE_CONFIG_DIR")


# Claude Code's installer/mise.toml key (the claude component's package list) and how `claude --version` shows it.
MISE_KEY = "aqua:anthropics/claude-code"
VERSION_REGEX = r"([0-9]+\.[0-9]+\.[0-9]+)"


def mise_pin(key: str, repo: Path = ROOT) -> str:
    """key's version in repo's installer/mise.toml: a plain "x.y.z" entry, or a table's version (a key with options,
    such as http: or github: ones), as the installer reads it (package_lists)."""
    entry = tomllib.loads((repo / "installer/mise.toml").read_text())["tools"][key]
    return str(entry["version"] if isinstance(entry, dict) else entry)


def pinned_claude() -> tuple[str | None, str]:
    """The installed claude when it is the pinned version and signed in, else None and why."""
    pinned = mise_pin(MISE_KEY)
    claude = shutil.which("claude")
    if not claude:
        return None, "claude is not installed"
    try:
        output = subprocess.run([claude, "--version"], capture_output=True, text=True, timeout=30).stdout
        found = re.search(VERSION_REGEX, output)
        if not found or found.group(1) != pinned:
            return None, f"installed claude {output.strip()[:40]!r} is not the pinned {pinned}"
        status = subprocess.run([claude, "auth", "status", "--json"], capture_output=True, text=True, timeout=30)
        signed_in = json.loads(status.stdout).get("loggedIn") is True
    except (OSError, subprocess.TimeoutExpired, ValueError, AttributeError) as error:
        return None, f"claude --version or auth status failed ({error})"
    if not signed_in:
        return None, "claude is not signed in"
    return claude, f"claude {pinned}"


def signed_in_account(claude: str) -> tuple[Path, str | None]:
    """The config directory and organization id of the signed-in account (`claude auth status`), never printed."""
    try:
        status = json.loads(subprocess.run([claude, "auth", "status", "--json"], capture_output=True, text=True,
                                           timeout=30).stdout)
    except (OSError, subprocess.TimeoutExpired, ValueError):
        status = {}
    status = status if isinstance(status, dict) else {}
    config = status.get("configDirectory")
    org = status.get("orgId")
    return (Path(config) if isinstance(config, str) and config else Path.home() / ".claude",
            org if isinstance(org, str) and org else None)


def synced_skills(config: Path, org: str | None) -> list[str]:
    """Names of the skills claude.ai syncs into Claude Code, read offline from the sync manifests
    (<config>/skills/synced/<org id>_<id>/manifest.json, `skills[].name` only): the organization's bucket, or every
    bucket when none is that organization's. Empty when nothing is synced; an unreadable manifest is skipped."""
    manifests = sorted((config / "skills/synced").glob("*/manifest.json"))
    own = [path for path in manifests if org and path.parent.name.startswith(f"{org}_")]
    names: set[str] = set()
    for manifest in own or manifests:
        try:
            skills = json.loads(manifest.read_text()).get("skills")
        except (OSError, UnicodeError, ValueError, AttributeError):
            continue
        if isinstance(skills, list):
            names |= {skill["name"] for skill in skills if isinstance(skill, dict) and isinstance(skill.get("name"), str)}
    return sorted(names)


def uncovered(overrides: dict[str, str], synced: list[str]) -> list[str]:
    """Synced skills (as anthropic-skills:<name>) without an override under both their names; any value counts, a
    value other than user-invocable-only being a decision to keep it."""
    return [f"anthropic-skills:{name}" for name in synced if not {name, f"anthropic-skills:{name}"} <= overrides.keys()]


def listed_skills(context: str) -> list[str]:
    """Skill names in the Skills table of `/context` output (none when it has no such table)."""
    if "### Skills" not in context:
        return []
    section = context.split("### Skills", 1)[1].split("\n### ", 1)[0]
    return [cells[1].strip() for line in section.splitlines()
            if len(cells := line.split("|")) > 3 and cells[1].strip() not in ("", "Skill") and "---" not in line]


def read_stream(stream: str) -> tuple[str, set[str], set[str]]:
    """The `/context` text and the init message's slash commands and tools from `--output-format stream-json`
    output."""
    text: list[str] = []
    commands: set[str] = set()
    tools: set[str] = set()
    for line in stream.splitlines():
        message = json.loads(line) if line.startswith("{") else {}
        if message.get("type") == "system" and message.get("subtype") == "init":
            commands, tools = set(message.get("slash_commands", [])), set(message.get("tools", []))
        elif message.get("type") == "assistant":
            text += [block.get("text", "") for block in message["message"]["content"] if block.get("type") == "text"]
    return "\n".join(text), commands, tools


def offered_denied(settings: dict, tools: set[str]) -> list[str]:
    """Tools the session offers although the settings deny them by bare name (a rule without a pattern)."""
    return [rule for rule in settings["permissions"]["deny"] if "(" not in rule and rule in tools]


def unreachable(overrides: dict[str, str], listed: list[str], commands: set[str]) -> list[str]:
    """Listed skills that the overrides hide from the model although the user cannot type them."""
    return [name for name in listed if overrides.get(name) == "user-invocable-only" and name not in commands]


def probe(claude: str, settings: str) -> tuple[list[str], set[str], set[str]]:
    """Skills `/context` lists to the model under these settings, and the session's slash commands and tools."""
    env = {key: value for key, value in os.environ.items() if key not in SESSION}
    env["ENABLE_CLAUDEAI_MCP_SERVERS"] = "false"
    with tempfile.TemporaryDirectory(prefix="claude-runtime-") as raw:
        result = subprocess.run(
            [claude, "-p", "/context", "--setting-sources", "", "--no-session-persistence", "--no-chrome",
             "--settings", settings, "--output-format", "stream-json", "--verbose"],
            cwd=raw, env=env, stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=180)
    context, commands, tools = read_stream(result.stdout) if not result.returncode else ("", set(), set())
    if "## Context Usage" not in context or not commands or not tools:
        raise SystemExit(f"claude /context gave no table, slash commands or tools (exit {result.returncode}): "
                         f"{(result.stdout + result.stderr).strip()[:300]}")
    return listed_skills(context), commands, tools


def main() -> int:
    claude, reason = pinned_claude()
    if not claude:
        raise SystemExit(f"{reason}; install the claude component's CLI first (an explicit install, installer/mise.toml)")
    baseline = json.loads(BASELINE.read_text())
    overrides = baseline["skillOverrides"]
    skills, _, tools = probe(claude, str(BASELINE))
    listed = [name for name in skills if overrides.get(name) != "name-only"]
    lost = unreachable(overrides, *probe(claude, json.dumps({**baseline, "skillOverrides": {}}))[:2])
    offered = offered_denied(baseline, tools)
    missing = uncovered(overrides, synced_skills(*signed_in_account(claude)))
    if missing:
        print(f"[check_claude_runtime] WARNING claude.ai syncs these skills, which skillOverrides does not "
              f"hide from the model: {', '.join(missing)}. Add each, under its plain and its anthropic-skills: name, to "
              "dotfiles/claude/.claude/settings.json as user-invocable-only, or decide to keep it (docs/claude-code.md).",
              file=sys.stderr)
    if listed:
        print(f"Claude Code lists these skills to the model: {', '.join(listed)}. Add each to skillOverrides in "
              "dotfiles/claude/.claude/settings.json as user-invocable-only, or decide to keep it (docs/claude-code.md).",
              file=sys.stderr)
    if lost:
        print(f"Claude Code cannot run these as /name, so user-invocable-only makes them unreachable: "
              f"{', '.join(lost)}. Set each to name-only in dotfiles/claude/.claude/settings.json (docs/claude-code.md).",
              file=sys.stderr)
    if offered:
        print(f"Claude Code still offers these tools that the baseline denies: {', '.join(offered)}. Check the "
              "tool names against this version's tools reference (docs/claude-code.md).", file=sys.stderr)
    if listed or lost or offered:
        return 1
    print(f"[check_claude_runtime] {reason}: the baseline lists no Claude Code skill to the model in full, "
          "every skill it hides is a slash command, and no tool it denies is offered")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
