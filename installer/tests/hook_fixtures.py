#!/usr/bin/env python3
"""Test support: the managed hook commands as earlier syncs wrote them, frozen (never edit).

Every form here is a generation a machine may still have installed; sync removes each one through the managed
entries rule (harness_config.drop_hook_matching), which needs no list of them. Tests build their upgrade fixtures
from these builders (and pin some by digest), so a change to the rule is checked against every generation.
"""
from __future__ import annotations

import json
import shlex
from collections.abc import Callable
from pathlib import Path
from typing import Any

from harness_config import (AGY_PASS, HOOK_PYTHON, LANE_SESSION, LANE_SET, NOTIFIER, hook_python_check,
                            hook_python_missing, hook_python_refusal, hook_python_usable, lane_session_command,
                            notify_command)

# The command the missing-interpreter line (hook_python_missing) names, as every sync before the scripts/ forwarding
# stubs retired (stage 8a, #171) wrote it, and as it names it since: frozen, never edit.
PRE_8A_RERUN = "rerun python3 scripts/bootstrap.py install --yes --skip-dependency-install"
RERUN = "rerun python3 installer/sync.py install --yes --skip-dependency-install"


def before_8a(command: str) -> str:
    """`command` (a managed hook command) as a sync before stage 8a (#171) wrote it: its missing-interpreter line
    names scripts/bootstrap.py, the forwarding stub 8a removed, not installer/sync.py. Every earlier form holds it."""
    return command.replace(RERUN, PRE_8A_RERUN)


# The lane authority guard's hook (retired with the guard, #167; every form of it is a managed invocation under
# drop_hook_matching's rule, and since stage 8c, #171, it is removed by hand: docs/cleanup.md), as the last sync before
# its retirement wrote it, frozen: never edit. Its builders below are harness_config's at that sync.
LANE_GUARD = ".local/lib/mux/lane_authority.py"
# Two-tier prefilter (capability keywords, then the background `&` check): skip spawning python3 unless (tier 1,
# inside a lane only) the payload mentions a capability keyword (or, for Claude Code and Codex, JSON-escaped
# `\u0026`), or (tier 2, lanes and coordinators; agy's Go-escaped payload decoded by AGY_UNESCAPE) it contains `&` and matches
# a backgrounding `&` candidate (filtering out `&&`, `2>&1`, `>&`, `<&`, `&>`, `|&`, `;&`
# with `grep -qE`). Accepted gaps were documented in mux's former lane_authority.py (retired, #167). `git send-pack` pushes without a
# pre-push hook: named on its own (`*push*` already holds `http-push`; a pattern for it would never match).
# `accept`: glab's `mr accept`, a merge the guard refuses (system review fable-b #13).
LANE_PREFILTER_CASE = "*push*|*send-pack*|*merge*|*accept*|*forge*task*|*kubectl*|*helm*"
LANE_BG_PREFILTER_ERE = r"(^|[^&><|;])&([^&>]|$)"

def _lane_keywords(prefilter: str) -> str:
    """The tier-1 case patterns, each behind the lane marker `L:` (lane_guard_command matches
    "${lane:+L}:$p" with lane the one marker LANE_SET, so a coordinator's payload, which starts with `:`, never
    matches them)."""
    return "|".join(f"L:{pattern}" for pattern in prefilter.split("|"))


# Antigravity's payloads are Go encoding/json, which writes `&`, `<` and `>` as \u0026, \u003c and \u003e: decoded
# back (sed) before the backgrounding `&` regex, so `a && b` and `2>&1` skip python3 there too.
AGY_UNESCAPE = r"sed -e 's/\\u0026/\&/g' -e 's/\\u003c/</g' -e 's/\\u003e/>/g'"


def lane_guard_problem(home: Path, cause: str, guard: str = LANE_GUARD) -> str:
    """The one line a lane guard hook answers inside a lane when the guard (`guard`, relative to `home`) cannot decide
    (`cause`: it is not installed, or it failed, timed out or gave no valid answer): the cause and the fix, never a
    payload."""
    return (f"Loomatic: the lane authority guard ({home / guard}) {cause}, so this lane refuses the command it "
            f"would check (fail closed). Rerun python3 scripts/bootstrap.py install --yes --skip-dependency-install "
            f"from the Loomatic checkout to reinstall it (mux component), or ask the coordinator to run the step.")


GUARD_ABSENT = "is not installed"
GUARD_FAILED = "failed, timed out or gave no valid answer"
PAYLOAD_UNREAD = "could not be handed the hook's payload (reading it failed)"
# The hook commands run the guard framed (GUARD_FRAMED, its second argument): it then ends its answer with
# GUARD_DECIDED on the same line (lane_auth.cli, keep both in step), and inside a lane the hook passes on only an
# answer that ends with it, so a guard that exits 0 without deciding (an empty or truncated file, an early return, a
# crash before it prints) is refused rather than read as an allow. Unframed (Pi, a hook an earlier sync wrote, still
# loaded in a running lane) the guard answers as before.
GUARD_FRAMED = "--framed"
GUARD_DECIDED = "loomatic-guard-decided"
# The hook commands run the guard isolated (python -I, issue #118): no inherited PYTHONPATH, PYTHONPYCACHEPREFIX,
# PYTHONHOME or user site can run a sitecustomize.py or redirect the guard's bytecode before it decides, as at exec
# time (lane_auth.exec_env GUARD_FLAGS). A sync before it wrote the guard's run without it.
GUARD_ISOLATED = "-I"
# A framed deny is passed on only once the recorded interpreter has parsed it as exactly the decision lane_authority.py
# prints (one JSON object, these keys, a non-empty reason) and printed it again (json.dumps: one line, valid JSON):
# invalid, multi-line or foreign JSON would otherwise reach a harness whose user hooks fail open on it (Antigravity's
# docs say so; Claude Code reads a non-JSON stdout of exit 0 as no decision). Only a deny pays for it: an allow is
# the token alone, matched by the shell. Written without a single quote (it sits in one in the hook command).
CLAUDE_DENY_CHECK = (
    'import json,sys;d=json.loads(sys.argv[1]);h=d.get("hookSpecificOutput") if type(d) is dict else None;'
    'ok=type(h) is dict and list(d)==["hookSpecificOutput"] and sorted(h)==["hookEventName","permissionDecision",'
    '"permissionDecisionReason"] and h["hookEventName"]=="PreToolUse" and h["permissionDecision"]=="deny" and '
    'type(h["permissionDecisionReason"]) is str and h["permissionDecisionReason"]!="";ok or sys.exit(1);'
    'print(json.dumps(d))')
AGY_DENY_CHECK = (
    'import json,sys;d=json.loads(sys.argv[1]);ok=type(d) is dict and sorted(d)==["decision","reason"] and '
    'd["decision"]=="deny" and type(d["reason"]) is str and d["reason"]!="";ok or sys.exit(1);print(json.dumps(d))')
AGY_GUARD_ASK = '{"decision": "ask"}'  # the guard's own `ask` (json.dumps' default separators)


def lane_guard_command(home: Path, harness: str, guard: str = LANE_GUARD) -> str:
    """The guard's hook command, for lanes and coordinators alike: on a prefilter skip it exits 0 at once;
    otherwise it runs the guard isolated (GUARD_ISOLATED) on the recorded interpreter (HOOK_PYTHON), which reads the
    lane's variables itself (a lane: every capability rule and the `&` rule; a coordinator: the `&` rule alone).
    Tier 1, the capability keywords (and Claude Code / Codex's JSON-escaped `\\u0026`), applies only inside a lane
    (LANE_SET); tier 2, a
    backgrounding `&` candidate (LANE_BG_PREFILTER_ERE, `grep -qE`, after AGY_UNESCAPE for Antigravity), applies to
    both. So a coordinator spawns python3 only for a payload holding such a candidate.
    grep and sed run with LC_ALL=C (the patterns are ASCII; a UTF-8 locale makes BSD grep miss and BSD sed fail on
    bytes that are no UTF-8), and inside a lane a grep or sed that fails (exit 2 or more) sends the command to the
    guard instead of skipping it.

    Fail closed inside a lane (principle 6): a command the prefilter sends to the guard is refused when the payload
    cannot be read (PAYLOAD_UNREAD), the guard is not installed (lane_guard_problem, GUARD_ABSENT), its interpreter
    is unusable (hook_python_missing), or the guard exits non-zero, crashes or answers anything but its framed
    decision (GUARD_DECIDED: the token alone, an allow; or a deny that CLAUDE_DENY_CHECK / AGY_DENY_CHECK parse and
    print again; GUARD_FAILED). Claude Code and Codex get exit 2 with the line on stderr (a refusal), Antigravity a
    deny decision (its `ask` would be approved under --dangerously-skip-permissions, and its user hooks fail open on
    a non-zero exit or an answer without a valid decision). The guard bounds its own run below the hook's timeout
    (lane_auth.cli GUARD_DEADLINE_S) and refuses past it. A coordinator keeps the neutral answer for each of these
    (exit 0, the guard's own exit status, or `ask`), so a root session is never locked out of its shell tool."""
    target = str(home / guard)
    python = str(home / HOOK_PYTHON)
    if "'" in target or "'" in python:
        raise ValueError("Home path cannot be quoted safely for the lane authority hook command")
    absent, failed, unread = (lane_guard_problem(home, cause, guard)
                              for cause in (GUARD_ABSENT, GUARD_FAILED, PAYLOAD_UNREAD))
    guard_run = f"o=$(printf '%s' \"$p\" | '{python}' {GUARD_ISOLATED} '{target}' {harness} {GUARD_FRAMED}); r=$?"
    decided = shlex.quote(GUARD_DECIDED)
    lane = '[ -n "$lane" ]'
    # Tier 2: grep's status (0 a candidate, 1 none, 2+ an error) in $s; an error sends a lane's command to the guard.
    candidate = "s=$?; if [ \"$s\" -eq 0 ] || {{ [ \"$s\" -gt 1 ] && {lane}; }}; then g; else {skip}; fi"
    grep = f"LC_ALL=C grep -qE '{LANE_BG_PREFILTER_ERE}'"
    if harness == "agy":
        ask = f"printf '%s\\n' '{AGY_PASS}'"

        def deny(reason: str) -> str:
            return f"printf '%s\\n' {shlex.quote(json.dumps({'decision': 'deny', 'reason': reason}))}"
        check = f"d=$('{python}' -I -c '{AGY_DENY_CHECK}' \"${{o%{decided}}}\" 2>/dev/null)"
        answer = (f"if [ -z \"{LANE_SET}\" ]; then if [ \"$r\" -eq 0 ]; then printf '%s\\n' \"${{o%{decided}}}\"; "
                  f"else {ask}; fi; "
                  f"else case \"$r:$o\" in {shlex.quote('0:' + AGY_GUARD_ASK + GUARD_DECIDED)}) "
                  f"printf '%s\\n' {shlex.quote(AGY_GUARD_ASK)};; "
                  f"'0:{{'*'}}'{decided}) if {check}; then printf '%s\\n' \"$d\"; else {deny(failed)}; fi;; "
                  f"*) {deny(failed)};; esac; fi")
        run = (f"if [ ! -f '{target}' ]; then if [ -n \"{LANE_SET}\" ]; then {deny(absent)}; else {ask}; fi; "
               f"elif {hook_python_usable(home)}; then {guard_run}; {answer}; "
               f"elif [ -n \"{LANE_SET}\" ]; then {deny(hook_python_missing(home))}; else {ask}; fi")
        unescaped = (f"if u=$(printf '%s\\n' \"$p\" | LC_ALL=C {AGY_UNESCAPE}); then printf '%s\\n' \"$u\" | {grep}; "
                     f"{candidate.format(lane=lane, skip=ask)}; elif {lane}; then g; else {ask}; fi")
        return before_8a(f"g() {{ {run}; }}; lane={LANE_SET}; "
                f"if p=$(cat); then :; elif {lane}; then {deny(unread)}; exit 0; else {ask}; exit 0; fi; "
                f"case \"${{lane:+L}}:$p\" in {_lane_keywords(LANE_PREFILTER_CASE)}) g;; "
                f"*\\&*|*\\\\u0026*) {unescaped};; "
                f"*) {ask};; esac")

    def refuse(line: str) -> str:
        return f"printf '%s\\n' {shlex.quote(line)} >&2; exit 2"
    present = f"[ -f '{target}' ] || {{ [ -n \"{LANE_SET}\" ] || exit 0; {refuse(absent)}; }}"
    missing = f"[ -n \"{LANE_SET}\" ] || exit 0; {hook_python_refusal(home)}"
    check = f"o=$('{python}' -I -c '{CLAUDE_DENY_CHECK}' \"${{o%{decided}}}\" 2>/dev/null) || {{ {refuse(failed)}; }}"
    run = (f"{present}; {hook_python_check(home, missing)}; {guard_run}; "
           f"if [ -n \"{LANE_SET}\" ]; then case \"$r:$o\" in '0:'{decided}) o=;; '0:{{'*'}}'{decided}) {check};; "
           f"*) {refuse(failed)};; esac; else o=${{o%{decided}}}; fi; "
           f"[ -z \"$o\" ] || printf '%s\\n' \"$o\"; exit $r")
    return before_8a(f"g() {{ {run}; }}; lane={LANE_SET}; "
            f"p=$(cat) || {{ {lane} || exit 0; {refuse(unread)}; }}; "
            f"case \"${{lane:+L}}:$p\" in {_lane_keywords(LANE_PREFILTER_CASE)}|L:*\\\\u0026*) g;; "
            f"*\\&*) printf '%s\\n' \"$p\" | {grep}; {candidate.format(lane=lane, skip='exit 0')};; esac")


def lane_guard_hooks(home: Path, harness: str) -> dict[str, dict[str, Any]]:
    """PreToolUse on the shell tool (Claude Code and Codex both name it Bash).

    Codex (0.173+) runs it fail-closed: `onFailure: "block"` (a per-handler key of a command hook) makes a
    guard that crashes, exits non-zero or times out deny the command instead of letting it run. Outside a
    lane, without the guard installed, or when the two-tier prefilter skips the command, it exits 0 at once."""
    hook: dict[str, Any] = {"type": "command", "command": lane_guard_command(home, harness), "timeout": 15}
    if harness == "codex":
        hook["onFailure"] = "block"
    return {"PreToolUse": {"matcher": "^Bash$", "hooks": [hook]}}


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


def dual_lane_command(command: str) -> str:
    """`command` (a managed hook command) as a sync during the lane's rename wrote it: its lane marker on either
    name (DUAL_LANE_SET, which DUAL_LANE_SCOPE holds too), its keywords before `accept` (before_accept)."""
    return before_accept(command).replace(LANE_SET, DUAL_LANE_SET)


def former_lane_command(command: str) -> str:
    """`command` (a managed hook command as dual_lane_command gives it) as a sync before the lane's rename wrote it:
    its lane marker on DOTFILES_LANE alone (FORMER_LANE_SCOPE, FORMER_LANE_SET)."""
    return command.replace(DUAL_LANE_SCOPE, FORMER_LANE_SCOPE).replace(DUAL_LANE_SET, FORMER_LANE_SET)


def before_isolated(command: str) -> str:
    """`command` (a managed hook command) as a sync before the hook commands ran the lane guard isolated
    (GUARD_ISOLATED, issue #118) wrote it: the guard's run on HOOK_PYTHON without the flag (no other managed command
    runs a script there with it), every other command unchanged, and its missing-interpreter line before 8a's
    (before_8a). Every earlier form lacks the flag."""
    return before_8a(command).replace(f"/{HOOK_PYTHON}' {GUARD_ISOLATED} '", f"/{HOOK_PYTHON}' '")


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
    return before_8a(f"[ -f '{target}' ] || exit 0; "
            f"{LANE_SCOPE} {_lane_keywords(FORMER_LANE_PREFILTER_CASE)}|L:*\\\\u0026*) {run};; "
            f"*\\&*) printf '%s\\n' \"$p\" | grep -qE '{LANE_BG_PREFILTER_ERE}' || exit 0; {run};; esac")


# The root notifier's and the lane session hook's commands as every sync before the loomux switchover (#310) wrote
# them: the Python notifier and session hook under ~/.local/lib/mux on the recorded interpreter, notify.toml under
# ~/.config/mux. Frozen: never edit.
PRE_LOOMUX_NOTIFY_CONFIG = '"${XDG_CONFIG_HOME:-$HOME/.config}/mux/notify.toml"'
PRE_LOOMUX_NOTIFY_ON = r"^[[:space:]]*enabled[[:space:]]*=[[:space:]]*true"


def pre_loomux_notify_gate(target: str) -> str:
    """harness_config.notify_gate before the loomux switchover, frozen: never edit."""
    return (f"[ -z \"{LANE_SET}\" ] && [ -f '{target}' ] && "
            f"grep -qE '{PRE_LOOMUX_NOTIFY_ON}' {PRE_LOOMUX_NOTIFY_CONFIG} 2>/dev/null")


def pre_loomux_notify_command(home: Path, harness: str) -> str:
    """notify_command before the loomux switchover (the Python notifier on HOOK_PYTHON), frozen: never edit."""
    target = str(home / NOTIFIER)
    python = str(home / HOOK_PYTHON)
    run = f"{hook_python_usable(home)} && '{python}' '{target}' hook {harness} >/dev/null 2>&1"
    if harness == "agy":
        return f"if {pre_loomux_notify_gate(target)}; then {run}; fi; printf '%s\\n' '{AGY_PASS}'"
    return f"{pre_loomux_notify_gate(target)} || exit 0; {run}; exit 0"


def pre_loomux_lane_session_command(home: Path, harness: str) -> str:
    """lane_session_command before the loomux switchover (the Python hook on HOOK_PYTHON), frozen: never edit."""
    target = str(home / LANE_SESSION)
    python = str(home / HOOK_PYTHON)
    gate = f"[ -n \"{LANE_SET}\" ] && [ -f '{target}' ] && {hook_python_usable(home)}"
    if harness == "agy":
        return (f"if {gate}; then '{python}' '{target}' agy 2>/dev/null || printf '%s\\n' '{{}}'; "
                f"else printf '%s\\n' '{{}}'; fi")
    return f"{gate} || exit 0; '{python}' '{target}' {harness} >/dev/null 2>&1; exit 0"


def before_loomux(home: Path) -> Callable[[str], str]:
    """A managed hook command of this home as a sync before the loomux switchover (#310) wrote it: the frozen
    pre_loomux_* form of the notifier (Claude Code, Antigravity) and the lane session hook (Codex, Antigravity),
    every other command unchanged."""
    frozen = {notify_command(home, harness): pre_loomux_notify_command(home, harness) for harness in ("claude", "agy")}
    frozen.update({lane_session_command(home, harness): pre_loomux_lane_session_command(home, harness)
                   for harness in ("codex", "agy")})
    return lambda command: frozen.get(command, command)


def pre_fail_closed_notify_command(home: Path, harness: str) -> str:
    """notify_command for Claude Code as a sync before the notifier ran on HOOK_PYTHON wrote it (a bare python3),
    frozen: never edit. Sync matches it by exact command (before_fail_closed) to replace it."""
    target = str(home / NOTIFIER)
    return f"{pre_loomux_notify_gate(target)} || exit 0; python3 '{target}' hook {harness} >/dev/null 2>&1; exit 0"


def before_fail_closed(home: Path) -> Callable[[str], str]:
    """A managed hook command of this home as a sync before the lane guard failed closed (and the notifier left the
    bare python3) wrote it: the frozen pre_fail_closed_* form of the Claude Code and Codex guard and of Claude
    Code's notifier, every other command unchanged."""
    frozen = {lane_guard_command(home, harness): pre_fail_closed_guard_command(home, harness)
              for harness in ("claude", "codex")}
    frozen[notify_command(home, "claude")] = pre_fail_closed_notify_command(home, "claude")
    return lambda command: frozen.get(command, command)


def earlier_forms(home: Path) -> tuple[Callable[[str], str], ...]:
    """How each earlier sync wrote a managed hook command of this home: before stage 8a (before_8a, the form every
    machine synced before it has), during the lane's rename
    (dual_lane_command), then, from that form, before the lane guard failed closed (before_fail_closed), before the
    lane's rename (former_lane_command), before the prefilter knew `accept` (before_accept) and before the guard ran
    isolated (before_isolated), and before the loomux switchover (before_loomux). The forms on the interpreter link's path before the rename to Loomatic left the
    managed entries rule in stage 8c (#171): docs/cleanup.md names them for removal by hand."""
    before = before_fail_closed(home)

    def dual_before(command: str) -> str:
        return dual_lane_command(before(command))
    return (before_8a, dual_lane_command, dual_before, lambda command: former_lane_command(dual_before(command)),
            before_accept, before_isolated, before_loomux(home))


def earlier_commands(home: Path, command: str) -> list[str]:
    """Every earlier form of `command` (a current managed hook command of `home`) that differs from it, once each."""
    return list(dict.fromkeys(form(command) for form in earlier_forms(home) if form(command) != command))
