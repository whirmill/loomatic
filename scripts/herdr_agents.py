#!/usr/bin/env python3
"""Herdr's agent integrations: the `herdr integration install` step of the herdr component.

After its sync the herdr component installs Herdr's own integration for each default harness whose
configuration directory is in the home (Claude Code, Codex, Pi, Antigravity), as the rex component runs
`rex skill setup`: `herdr integration status` first (read-only, no server), then `herdr integration install
<target>` only for a target that is not installed or is outdated, so a current one is never rewritten. Herdr
writes its hook script and registers it, keeping the other hooks (~/.claude/settings.json, ~/.codex/hooks.json,
~/.gemini/config/hooks.json; Pi's is an extension file). Its Codex install also adds `[features] hooks = true` to
~/.codex/config.toml, which the codex component's next render drops: the managed config runs hooks without it,
and Herdr's status does not count it, so nothing installs it again. The CLI is `herdr` on PATH; it runs with HOME
set to the bootstrap home and without CLAUDE_CONFIG_DIR or CODEX_HOME, so it writes where the harness
components do. Herdr owns the integrations' contents and versions.
"""
from __future__ import annotations

import os
import re
from collections.abc import Mapping
from pathlib import Path

from harness_config import safe_target
from loomatic_paths import knob_name

# Herdr's integration target per default harness, and the directory that says the harness is set up here.
TARGETS = {"claude": ".claude", "codex": ".codex", "pi": ".pi/agent", "antigravity-cli": ".gemini/config"}
# What `herdr integration install` writes for each target (its hook and the file that registers it).
WRITES = {
    "claude": (".claude/hooks/herdr-agent-state.sh", ".claude/settings.json"),
    "codex": (".codex/herdr-agent-state.sh", ".codex/hooks.json", ".codex/config.toml"),
    "pi": (".pi/agent/extensions/herdr-agent-state.ts",),
    "antigravity-cli": (".gemini/config/hooks/herdr-agent-state.sh", ".gemini/config/hooks.json"),
}
# Unset or 1 runs the step; any other value (empty too) skips it. The source gate and the tests that install the
# default components into a temporary home set it to 0, so they never run the real Herdr CLI.
SWITCH = knob_name("HERDR_AGENT_SETUP")
# Harness config directories Herdr would honor; bootstrap manages ~/.claude and ~/.codex only.
LEAKING = ("CLAUDE_CONFIG_DIR", "CODEX_HOME")
STATUS_LINE = re.compile(r"^(?P<target>[a-z][a-z-]*)(?: \([^)]*\))?: (?P<state>[a-z][a-z ]*?)(?: \(|$)")


def disabled(environ: Mapping[str, str]) -> str | None:
    """Why the step is switched off (`LOOMATIC_HERDR_AGENT_SETUP=<value>`), or None."""
    return None if SWITCH not in environ or environ[SWITCH] == "1" else f"{SWITCH}={environ[SWITCH]}"


def present(home: Path) -> list[str]:
    """The targets whose harness is set up in this home (its configuration directory exists)."""
    return [target for target, directory in TARGETS.items() if (home / directory).is_dir()]


def states(output: str) -> dict[str, str]:
    """`herdr integration status` lines (`claude: current (v11) (<path>)`, `pi: not installed (<path>)`) by
    target: current, not installed, outdated, ..."""
    found = {}
    for line in output.splitlines():
        match = STATUS_LINE.match(line.strip())
        if match:
            found[match["target"]] = match["state"]
    return found


def wanted(home: Path, output: str) -> list[str]:
    """The targets to install: present here and, by the status, not current. A target the status does not list
    is left alone (an older Herdr without it)."""
    known = states(output)
    return [target for target in present(home) if target in known and known[target] != "current"]


def check_targets(home: Path, targets: list[str]) -> None:
    """Refuse, as the managed installers do, a symlink on the way to what Herdr writes. Raises ValueError."""
    for target in targets:
        for relative in WRITES[target]:
            safe_target(home / relative, home, label="Herdr agent setup")


def environment(home: Path, environ: Mapping[str, str]) -> dict[str, str]:
    result = {key: value for key, value in environ.items() if key not in LEAKING}
    result["HOME"] = str(home)
    return result


def command(herdr: str, *args: str) -> list[str]:
    return [herdr, "integration", *args]


def cli(environ: Mapping[str, str]) -> str | None:
    """`herdr` on the PATH of environ, or None."""
    for directory in (environ.get("PATH") or "").split(os.pathsep):
        candidate = Path(directory or ".") / "herdr"
        if candidate.is_file() and os.access(candidate, os.X_OK):
            return str(candidate)
    return None
