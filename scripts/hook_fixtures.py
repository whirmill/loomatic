#!/usr/bin/env python3
"""Test support: the managed hook commands as earlier syncs wrote them, frozen (never edit).

Every form here is a generation a machine may still have installed; sync removes each one through the managed
entries rule (harness_config.drop_hook_matching), which needs no list of them. Tests build their upgrade fixtures
from these builders (and pin some by digest), so a change to the rule is checked against every generation.
"""
from __future__ import annotations

from collections.abc import Callable
from pathlib import Path

from harness_config import (FORMER_HOOK_PYTHON, GUARD_ISOLATED, HOOK_PYTHON, LANE_BG_PREFILTER_ERE, LANE_GUARD,
                            LANE_PREFILTER_CASE, LANE_SET, NOTIFIER, _lane_keywords, hook_python_check,
                            hook_python_missing, hook_python_refusal, lane_guard_command, notify_command, notify_gate)

# The guard's tier-1 scope as syncs before the lane guard failed closed wrote it: `L:` before the payload inside a
# lane, `:` outside.
LANE_SCOPE = f'p=$(cat); lane={LANE_SET}; case "${{lane:+L}}:$p" in'
# The keywords as every sync before `accept` wrote them.
FORMER_LANE_PREFILTER_CASE = "*push*|*send-pack*|*merge*|*forge*task*|*kubectl*|*helm*"
# The lane marker during the rename to Loomatic (either name), and before it (the former name alone).
DUAL_LANE_SET = "${LOOMATIC_LANE:-${DOTFILES_LANE:-}}"
DUAL_LANE_SCOPE = 'p=$(cat); lane=${LOOMATIC_LANE:-${DOTFILES_LANE:-}}; case "${lane:+L}:$p" in'
FORMER_LANE_SET = "${DOTFILES_LANE:-}"
FORMER_LANE_SCOPE = 'p=$(cat); case "${DOTFILES_LANE:+L}:$p" in'


def legacy_hook_python_missing(home: Path) -> str:
    """hook_python_missing as hook commands before HOOK_PYTHON moved embedded it, frozen: never edit."""
    link = home / FORMER_HOOK_PYTHON
    return (f"dotfiles: no Python 3.11+ recorded at {link} (the interpreter of the managed hooks): rerun "
            f"python3 scripts/bootstrap.py install --yes --skip-dependency-install from the dotfiles checkout with "
            f"Python 3.11+ to record it, or restore the link alone: mkdir -p {link.parent} && ln -sfn "
            f"<absolute path of a Python 3.11+> {link}")


def dual_lane_command(command: str) -> str:
    """`command` (a managed hook command) as a sync during the lane's rename wrote it: its lane marker on either
    name (DUAL_LANE_SET, which DUAL_LANE_SCOPE holds too), its keywords before `accept` (before_accept)."""
    return before_accept(command).replace(LANE_SET, DUAL_LANE_SET)


def former_lane_command(command: str) -> str:
    """`command` (a managed hook command as dual_lane_command gives it) as a sync before the lane's rename wrote it:
    its lane marker on DOTFILES_LANE alone (FORMER_LANE_SCOPE, FORMER_LANE_SET)."""
    return command.replace(DUAL_LANE_SCOPE, FORMER_LANE_SCOPE).replace(DUAL_LANE_SET, FORMER_LANE_SET)


def legacy_hook_command(home: Path, command: str) -> str:
    """The exact command a sync before HOOK_PYTHON moved wrote where it then wrote `command` (a managed hook
    command of this home as dual_lane_command gives it): the former link and the former missing-interpreter line in
    place of the current ones, and the lane marker before the rename (former_lane_command). For the plain shell
    commands of Claude and Codex hooks, matched by exact command; Antigravity's groups are keyed by name and
    replaced in place, so they never go through it."""
    return (former_lane_command(command).replace(hook_python_missing(home), legacy_hook_python_missing(home))
            .replace(str(home / HOOK_PYTHON), str(home / FORMER_HOOK_PYTHON)))


def before_isolated(command: str) -> str:
    """`command` (a managed hook command) as a sync before the hook commands ran the lane guard isolated
    (GUARD_ISOLATED, issue #118) wrote it: the guard's run on HOOK_PYTHON without the flag (no other managed command
    runs a script there with it), every other command unchanged. Every earlier form lacks the flag."""
    return command.replace(f"/{HOOK_PYTHON}' {GUARD_ISOLATED} '", f"/{HOOK_PYTHON}' '")


def before_accept(command: str) -> str:
    """`command` (a managed hook command) as a sync before the keyword prefilter knew `accept` (system review
    fable-b #13) wrote it: its tier-1 keywords FORMER_LANE_PREFILTER_CASE's, and the guard run without GUARD_ISOLATED
    (before_isolated). Every earlier form holds these."""
    return before_isolated(command).replace(_lane_keywords(LANE_PREFILTER_CASE),
                                            _lane_keywords(FORMER_LANE_PREFILTER_CASE))


def pre_fail_closed_guard_command(home: Path, harness: str) -> str:
    """lane_guard_command for Claude Code and Codex as a sync before the lane guard failed closed wrote it (a
    missing guard, or a crash for Claude Code, passed the command; its lane marker then dual_lane_command's),
    frozen: never edit. Sync matches it by exact command (earlier_forms) to replace it."""
    target = str(home / LANE_GUARD)
    python = str(home / HOOK_PYTHON)
    missing = f"[ -n \"{LANE_SET}\" ] || exit 0; {hook_python_refusal(home)}"
    run = f"{hook_python_check(home, missing)}; printf '%s' \"$p\" | '{python}' '{target}' {harness}"
    return (f"[ -f '{target}' ] || exit 0; "
            f"{LANE_SCOPE} {_lane_keywords(FORMER_LANE_PREFILTER_CASE)}|L:*\\\\u0026*) {run};; "
            f"*\\&*) printf '%s\\n' \"$p\" | grep -qE '{LANE_BG_PREFILTER_ERE}' || exit 0; {run};; esac")


def pre_fail_closed_notify_command(home: Path, harness: str) -> str:
    """notify_command for Claude Code as a sync before the notifier ran on HOOK_PYTHON wrote it (a bare python3),
    frozen: never edit. Sync matches it by exact command (before_fail_closed) to replace it."""
    target = str(home / NOTIFIER)
    return f"{notify_gate(target)} || exit 0; python3 '{target}' hook {harness} >/dev/null 2>&1; exit 0"


def before_fail_closed(home: Path) -> Callable[[str], str]:
    """A managed hook command of this home as a sync before the lane guard failed closed (and the notifier left the
    bare python3) wrote it: the frozen pre_fail_closed_* form of the Claude Code and Codex guard and of Claude
    Code's notifier, every other command unchanged."""
    frozen = {lane_guard_command(home, harness): pre_fail_closed_guard_command(home, harness)
              for harness in ("claude", "codex")}
    frozen[notify_command(home, "claude")] = pre_fail_closed_notify_command(home, "claude")
    return lambda command: frozen.get(command, command)


def earlier_forms(home: Path) -> tuple[Callable[[str], str], ...]:
    """How each earlier sync wrote a managed hook command of this home: during the lane's rename
    (dual_lane_command), then, from that form, before the lane guard failed closed (before_fail_closed), before the
    lane's rename (former_lane_command), before the prefilter knew `accept` (before_accept), before the guard ran
    isolated (before_isolated) and before HOOK_PYTHON moved (legacy_hook_command, the oldest)."""
    before = before_fail_closed(home)

    def dual_before(command: str) -> str:
        return dual_lane_command(before(command))
    return (dual_lane_command, dual_before, lambda command: former_lane_command(dual_before(command)),
            before_accept, before_isolated, lambda command: legacy_hook_command(home, dual_before(command)))


def earlier_commands(home: Path, command: str) -> list[str]:
    """Every earlier form of `command` (a current managed hook command of `home`) that differs from it, once each."""
    return list(dict.fromkeys(form(command) for form in earlier_forms(home) if form(command) != command))
