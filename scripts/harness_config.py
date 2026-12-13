#!/usr/bin/env python3
"""Helpers shared by the harness installers (Claude Code, Antigravity, Engram, Worktrunk, Herdr orchestration, Pi).

A planned file write and the filter keeping the pending ones, the JSON object reader,
writer and hook-group merge, the interpreter every managed hook runs on (HOOK_PYTHON, recorded by each
install), the lane authority guard's hook command, safe target
checks, and the retired-settings
list each harness keeps next to its baseline (`<harness>/retired-settings.toml`): sync
removes a retired key or list entry only while it holds exactly a formerly managed
value, and refuses one the baseline still manages. Every installer
module that imports this one is re-synced by `install --changed-since` when it
changes (bootstrap follows imports).
"""
from __future__ import annotations

import contextlib
import copy
import json
import os
import re
import shlex
import shutil
import sys
import tomllib
from dataclasses import dataclass
from pathlib import Path
from collections.abc import Callable, Iterable
from typing import Any

KeyPath = tuple[str, ...]
# (key path, every value the baseline once gave it)
RetiredKeys = tuple[tuple[KeyPath, tuple[Any, ...]], ...]

# The lane authority guard (mux component, mux/lib/lane_authority.py). Its hook
# commands return at once outside a lane or when the guard is not installed.
LANE_GUARD = ".local/lib/mux/lane_authority.py"
# The lane session hook (mux component, mux/lib/lane_session.py): a Codex or agy lane's own session, for
# `lane suspend` on Rex. Its hook commands return at once outside a lane or when it is not installed.
LANE_SESSION = ".local/lib/mux/lane_session.py"
# Antigravity's neutral PreToolUse answer: `ask` hands the call to the normal permission flow (no prompt for reads,
# auto-approved under --dangerously-skip-permissions). A user hook that exits non-zero, times out, or answers invalid
# JSON or no valid `decision` fails open since agy 1.5.25 (its bundled hooks docs), so every managed agy hook exits 0
# with an explicit decision. Keep in step with lane_authority.py.
AGY_PASS = '{"decision":"ask"}'
# Two-tier prefilter (capability keywords, then the background `&` check): skip spawning python3 unless (tier 1,
# inside a lane only) the payload mentions a capability keyword (or, for Claude Code and Codex, JSON-escaped
# `\u0026`), or (tier 2, lanes and coordinators; agy's Go-escaped payload decoded by AGY_UNESCAPE) it contains `&` and matches
# a backgrounding `&` candidate (filtering out `&&`, `2>&1`, `>&`, `<&`, `&>`, `|&`, `;&`
# with `grep -qE`). Accepted gaps are documented in mux/lib/lane_authority.py. `git send-pack` pushes without a
# pre-push hook: named on its own (`*push*` already holds `http-push`; a pattern for it would never match).
# `accept`: glab's `mr accept`, a merge the guard refuses (system review fable-b #13).
LANE_PREFILTER_CASE = "*push*|*send-pack*|*merge*|*accept*|*forge*task*|*kubectl*|*helm*"
# A forge API call (gh api, glab api, by any path to the program) names no keyword above, yet may delete or rewrite a
# ref (push-force: a REST DELETE on git/refs or repository/branches, a GraphQL deleteRef; PR #135 review): its own
# tier-1 patterns, behind LANE_PREFILTER_CASE in the hook commands (a sync before them: before_api).
LANE_API_PREFILTER_CASE = "*gh*api*|*glab*api*"
# The keywords as every sync before `accept` wrote them, frozen: never edit (before_accept, the frozen
# pre_fail_closed_guard_command).
FORMER_LANE_PREFILTER_CASE = "*push*|*send-pack*|*merge*|*forge*task*|*kubectl*|*helm*"
LANE_BG_PREFILTER_ERE = r"(^|[^&><|;])&([^&>]|$)"
# The one lane marker every managed hook command tests (shell): non-empty inside a lane (LOOMATIC_LANE).
LANE_SET = "${LOOMATIC_LANE:-}"
# The guard's tier-1 scope: `L:` before the payload inside a lane, `:` outside (_lane_keywords).
LANE_SCOPE = f'p=$(cat); lane={LANE_SET}; case "${{lane:+L}}:$p" in'
# The lane marker as earlier syncs wrote it, frozen: never edit. Sync matches the hook commands it wrote then by
# exact command (earlier_forms, legacy_hooks) to replace them, so an upgrade never leaves a second group. During the
# rename to Loomatic: either name (DUAL_LANE_SET, DUAL_LANE_SCOPE); before it: the former name alone
# (FORMER_LANE_SET, FORMER_LANE_SCOPE).
DUAL_LANE_SET = "${LOOMATIC_LANE:-${DOTFILES_LANE:-}}"
DUAL_LANE_SCOPE = 'p=$(cat); lane=${LOOMATIC_LANE:-${DOTFILES_LANE:-}}; case "${lane:+L}:$p" in'
FORMER_LANE_SET = "${DOTFILES_LANE:-}"
FORMER_LANE_SCOPE = 'p=$(cat); case "${DOTFILES_LANE:+L}:$p" in'

# The Python every managed hook command and extension runs on: a link each install (never a dry run)
# points at the interpreter running the bootstrap, which is at least MIN_PYTHON (tomllib), so no hook depends on
# the python3 first on PATH (macOS's /usr/bin/python3 is 3.9). A hook whose link is missing or dangling fails
# closed with hook_python_missing(home), one line naming the fix; never a bare python3 that may fail open.
HOOK_PYTHON = ".local/lib/loomatic/python3"
# The link's path before the project was renamed from dotfiles, frozen: never edit. Nothing reads it any more;
# legacy_hook_command names the hook commands an earlier sync wrote on it, so sync replaces them instead of adding
# a second group, and retire_former_hook_python removes the link an earlier sync kept there.
FORMER_HOOK_PYTHON = ".local/lib/dotfiles/python3"
MIN_PYTHON = (3, 11)
# The CPython HOOK_PYTHON names (issue #96): the repository's one pin (PYTHON_PIN_FILE, one `3.<minor>` line, which CI's
# `uv python install` reads too), installed by each install with uv into PINNED_PYTHON_DIR (never uv's own directory,
# ~/.local/bin or the user's default Python) and recorded once verified (bootstrap_app/python_pin.py). Without it (no
# uv, offline, a failed verification) the link keeps its valid target, else the bootstrap's own interpreter.
PYTHON_PIN_FILE = ".python-version"
PINNED_PYTHON_DIR = ".local/share/loomatic/python"
# A Python launcher installed into ~/.local/bin whose repository copy starts with ENV_PYTHON_SHEBANG gets
# launcher_shebang(home) instead: it starts on HOOK_PYTHON directly (the link, never its target, so a new pin needs
# no new launcher), not on the python3 first on PATH and then again on the link. Only the first line differs; the
# repository copy keeps running from the checkout. A home whose link path cannot be a #! line keeps the env line.
ENV_PYTHON_SHEBANG = b"#!/usr/bin/env python3\n"
# Linux before 5.1 reads only the first 128 bytes of a script for its #! line (BINPRM_BUF_SIZE).
MAX_SHEBANG = 127
# The first line launcher_shebang gives in any home (a regular expression, anchored at the start of the file): what
# checks that do not know the installing home's spelling (retired fingerprints) undo. The machine report's probe knows
# the probed home and undoes only its own link path, as spelled and as resolved (check_machines.PROBE).
INSTALLED_LAUNCHER_LINE = r"\A#!(?:/\S*)?/" + re.escape(HOOK_PYTHON) + r"\n"


def launcher_shebang(home: Path) -> bytes | None:
    """The first line (with its newline) an installed Python launcher gets: `#!<home>/HOOK_PYTHON`; None when that
    path cannot be one: a relative home (the kernel would resolve it against the caller's working directory), a
    whitespace or control byte in it (any byte up to 0x20, or 0x7f: what INSTALLED_LAUNCHER_LINE's \\S excludes
    and more), or longer than MAX_SHEBANG."""
    if not home.is_absolute():
        return None
    line = b"#!" + os.fsencode(home / HOOK_PYTHON)
    if len(line) > MAX_SHEBANG or any(byte <= 0x20 or byte == 0x7F for byte in line):
        return None
    return line + b"\n"


def installed_launcher(content: bytes, home: Path) -> bytes:
    """A launcher's bytes as installed into <home>/.local/bin: launcher_shebang(home) for ENV_PYTHON_SHEBANG; any
    other file as it is."""
    shebang = launcher_shebang(home)
    if shebang is None or not content.startswith(ENV_PYTHON_SHEBANG):
        return content
    return shebang + content[len(ENV_PYTHON_SHEBANG):]


def hook_python_missing(home: Path) -> str:
    """The one line a hook prints (stderr, or its harness's refusal) when the recorded interpreter is unusable."""
    version = f"{MIN_PYTHON[0]}.{MIN_PYTHON[1]}+"
    link = home / HOOK_PYTHON
    return (f"Loomatic: no Python {version} recorded at {link} (the interpreter of the managed hooks): rerun "
            f"python3 scripts/bootstrap.py install --yes --skip-dependency-install from the Loomatic checkout with "
            f"Python {version} to record it, or restore the link alone: mkdir -p {link.parent} && ln -sfn "
            f"<absolute path of a Python {version}> {link}")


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


def before_api(command: str) -> str:
    """`command` (a managed hook command) as a sync before the keyword prefilter knew forge API calls
    (LANE_API_PREFILTER_CASE, PR #135 review) wrote it: without those patterns, every other command unchanged. Every
    earlier form lacks them."""
    return command.replace(f"|{_lane_keywords(LANE_API_PREFILTER_CASE)}", "")


def before_isolated(command: str) -> str:
    """`command` (a managed hook command) as a sync before the hook commands ran the lane guard isolated
    (GUARD_ISOLATED, issue #118) wrote it: the guard's run on HOOK_PYTHON without the flag (no other managed command
    runs a script there with it), every other command unchanged, and without the forge API patterns (before_api).
    Every earlier form lacks the flag."""
    return before_api(command).replace(f"/{HOOK_PYTHON}' {GUARD_ISOLATED} '", f"/{HOOK_PYTHON}' '")


def before_accept(command: str) -> str:
    """`command` (a managed hook command) as a sync before the keyword prefilter knew `accept` (system review
    fable-b #13) wrote it: its tier-1 keywords FORMER_LANE_PREFILTER_CASE's, and the guard run without GUARD_ISOLATED
    (before_isolated). Every earlier form holds these."""
    return before_isolated(command).replace(_lane_keywords(LANE_PREFILTER_CASE),
                                            _lane_keywords(FORMER_LANE_PREFILTER_CASE))


def earlier_forms(home: Path) -> tuple[Callable[[str], str], ...]:
    """How each earlier sync wrote a managed hook command of this home: during the lane's rename
    (dual_lane_command), then, from that form, before the lane guard failed closed (before_fail_closed), before the
    lane's rename (former_lane_command: HOOK_PYTHON, DOTFILES_LANE alone), after the rename but before the prefilter
    knew `accept` (before_accept), after it but before the guard ran isolated (before_isolated), after it but
    before the prefilter knew forge API calls (before_api: the newest of them; it, before_isolated and before_accept
    are listed here so the others keep their places) and before HOOK_PYTHON moved (legacy_hook_command, the oldest,
    last). Sync drops every one, whatever the order."""
    before = before_fail_closed(home)

    def dual_before(command: str) -> str:
        return dual_lane_command(before(command))
    return (dual_lane_command, dual_before, lambda command: former_lane_command(dual_before(command)),
            before_accept, before_isolated, before_api, lambda command: legacy_hook_command(home, dual_before(command)))


def legacy_hooks(home: Path, managed: dict[str, dict[str, Any]]) -> dict[str, list[dict[str, Any]]]:
    """`managed` (event -> matcher group) as each earlier sync wrote it (earlier_forms): event -> those groups,
    in earlier_forms order, each once and never the current group; an event whose commands never changed
    (Engram's, which test no lane marker, before the rename) has only the forms that differ. Sync drops the groups running one
    (drop_legacy_hooks), so an upgrade from any of them leaves one managed group per event."""
    legacy: dict[str, list[dict[str, Any]]] = {}
    for event, group in managed.items():
        forms: list[dict[str, Any]] = []
        for generation in earlier_forms(home):
            old = copy.deepcopy(group)
            for hook in old["hooks"]:
                hook["command"] = generation(hook["command"])
            if old != group and old not in forms:
                forms.append(old)
        if forms:
            legacy[event] = forms
    return legacy


def drop_legacy_hooks(current: Any, home: Path, managed: dict[str, dict[str, Any]]) -> Any:
    """`current` without the groups that only run an earlier sync's form of a `managed` command (drop_hook)."""
    for groups in legacy_hooks(home, managed).values():
        for group in groups:
            for hook in group["hooks"]:
                current = drop_hook(current, hook["command"])
    return current


def bootstrap_python() -> str:
    """This interpreter as the hooks should run it: a virtual environment's base interpreter (the environment may
    go away), else sys.executable; and the python3 on PATH instead when it is that very file.
    Homebrew's sitecustomize sets sys.executable to /opt/homebrew/opt/python@3.X/bin/python3.X, which survives a
    patch upgrade but goes with that formula; /opt/homebrew/bin/python3 follows brew's current Python. A python3
    on PATH that is another file (an older one, a pyenv or asdf shim) is never preferred. A link left dangling
    anyway fails closed with hook_python_missing, which names the one command that records it again."""
    base = getattr(sys, "_base_executable", "") if sys.prefix != sys.base_prefix else ""
    chosen = base or sys.executable
    on_path = shutil.which("python3")
    if on_path and os.path.isabs(on_path) and chosen and os.path.realpath(on_path) == os.path.realpath(chosen):
        return on_path
    return chosen


def hook_python_problem(home: Path, python: str | None = None) -> str | None:
    """Why record_hook_python(home, python) would refuse, read-only (the install's preflight, so a conflict stops
    it before any hook or launcher is written); None when it would succeed."""
    if sys.version_info < MIN_PYTHON:
        return f"Python {MIN_PYTHON[0]}.{MIN_PYTHON[1]}+ is required to record the hooks' interpreter"
    target = python or bootstrap_python()
    if not target or not os.path.isabs(target) or not os.path.isfile(target) or not os.access(target, os.X_OK):
        return f"Cannot record the hooks' interpreter: {target or '(unknown)'} is not an absolute executable file"
    link = home / HOOK_PYTHON
    current = home
    for part in link.parent.relative_to(home).parts:
        current /= part
        if current.is_symlink() or (current.exists() and not current.is_dir()):
            return f"Hook Python parent must be a real directory; reconcile manually: {current}"
    if os.path.lexists(link) and not link.is_symlink():
        return f"Hook Python path is not a link (a file or directory); reconcile manually: {link}"
    return None


def record_hook_python(home: Path, python: str | None = None) -> bool:
    """Point <home>/HOOK_PYTHON at `python` (default bootstrap_python()), atomically (a staged link renamed over
    it); True when the link changed. Refuses what hook_python_problem names, before writing: an interpreter older
    than MIN_PYTHON (only this one is checked: `python` is the bootstrap's own), a relative or non-executable path,
    a symlinked directory on the way, and a file or directory at the link itself."""
    problem = hook_python_problem(home, python)
    if problem:
        raise ValueError(problem)
    target = python or bootstrap_python()
    link = home / HOOK_PYTHON
    if link.is_symlink() and os.readlink(link) == target:
        return False
    link.parent.mkdir(parents=True, exist_ok=True)
    staged = link.with_name(f".{link.name}.{os.getpid()}")
    staged.unlink(missing_ok=True)
    staged.symlink_to(target)
    os.replace(staged, link)
    return True


def former_hook_python_plan(home: Path, targets: Iterable[str]) -> tuple[bool, str | None]:
    """What retire_former_hook_python does with <home>/FORMER_HOOK_PYTHON, read-only: (remove, note). It is removed
    only when it is a link whose target is one of `targets` (what <home>/HOOK_PYTHON pointed at before this run
    recorded it, and what it points at now): an earlier sync kept it as a second link to the same interpreter.
    Anything else there (a file, a directory, a link elsewhere) is never touched, only named in the note; nothing
    there: (False, None)."""
    former = home / FORMER_HOOK_PYTHON
    if not os.path.lexists(former):
        return False, None
    if former.is_symlink() and os.readlink(former) in set(targets):
        return True, f"~/{FORMER_HOOK_PYTHON} (the former link to the hooks' Python)"
    return False, (f"~/{FORMER_HOOK_PYTHON} is kept: it is not a link to the hooks' Python "
                   f"(~/{HOOK_PYTHON}); nothing reads it any more, remove it by hand once you no longer need it")


def retire_former_hook_python(home: Path, targets: Iterable[str]) -> str | None:
    """Remove <home>/FORMER_HOOK_PYTHON when former_hook_python_plan says so, then its directory when that is left
    empty (a real directory, never a link); the line to log, or None when nothing is there."""
    remove, note = former_hook_python_plan(home, targets)
    if not remove:
        return note
    former = home / FORMER_HOOK_PYTHON
    former.unlink()
    with contextlib.suppress(OSError):  # not empty, or already gone: left as it is
        if not former.parent.is_symlink():
            former.parent.rmdir()
    return f"Removed {note}"


def hook_python_refusal(home: Path) -> str:
    """Shell: the fail-closed answer of a hook without its interpreter: hook_python_missing on stderr, exit 2
    (Claude Code's blocking error, a failed hook for Codex)."""
    return f"printf '%s\\n' '{hook_python_missing(home)}' >&2; exit 2"


def hook_python_usable(home: Path) -> str:
    """Shell test: <home>/HOOK_PYTHON is an executable file (not missing, dangling, a directory or without x)."""
    return f"[ -f '{home / HOOK_PYTHON}' ] && [ -x '{home / HOOK_PYTHON}' ]"


def hook_python_check(home: Path, on_missing: str) -> str:
    """Shell: when <home>/HOOK_PYTHON is not usable (hook_python_usable), run `on_missing`."""
    return f"{hook_python_usable(home)} || {{ {on_missing}; }}"


def hook_python_notice(home: Path, reply: dict[str, Any]) -> str:
    """Shell: the answer of a hook whose harness needs a JSON object on every exit (Antigravity) without its
    interpreter: hook_python_missing on stderr, `reply` on stdout, exit 0."""
    return f"printf '%s\\n' '{hook_python_missing(home)}' >&2; printf '%s\\n' '{json.dumps(reply)}'; exit 0"


def hook_python_command(home: Path, script: Path, *args: str, on_missing: str | None = None) -> str:
    """Shell: run `script` with `args` (shell words, quoted by the caller) on the recorded interpreter; when it is
    unusable, run `on_missing` (default: fail closed, hook_python_refusal)."""
    for path in (home / HOOK_PYTHON, script):
        if "'" in str(path):
            raise ValueError("Home path cannot be quoted safely for a hook command")
    refusal = hook_python_refusal(home) if on_missing is None else on_missing
    return (f"{hook_python_check(home, refusal)}; '{home / HOOK_PYTHON}' '{script}'"
            + "".join(f" {arg}" for arg in args))


# The root notifier (mux component, mux/lib/mux_notify.py, docs/notify.md). Its hook commands return at once in a
# lane (LOOMATIC_LANE set: LANE_SET), without the notifier installed, or while notify.toml does
# not say `enabled = true` (one grep, no python3); otherwise the notifier hands the question to a detached sender
# and returns.
NOTIFIER = ".local/lib/mux/mux_notify.py"
# The warn-only foreground advice (mux component, mux/lib/foreground_advice.py; issue #66).
FOREGROUND_ADVICE = ".local/lib/mux/foreground_advice.py"
# Payload words that can make foreground_advice.py advise; anything else skips python3 entirely.
FOREGROUND_ADVICE_CASE = ("*docker*|*podman*|*ssh*|*scp*|*rsync*|*mosh*|*rex*|*brew*|*npm*|*pnpm*|*yarn*|*uv*|*pip*|"
                          "*bootstrap*|*pytest*|*py.test*|*check_all*|*curl*|*wget*|*clone*")
NOTIFY_ON = r"^[[:space:]]*enabled[[:space:]]*=[[:space:]]*true"
NOTIFY_CONFIG = '"${XDG_CONFIG_HOME:-$HOME/.config}/mux/notify.toml"'


@dataclass(frozen=True)
class Write:
    path: Path
    content: bytes
    mode: int


def _lane_keywords(prefilter: str) -> str:
    """The tier-1 case patterns, each behind the lane marker `L:` (lane_guard_command matches LANE_SCOPE,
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
# time (lane_auth.exec_env GUARD_FLAGS). A sync before it wrote the guard's run without it (before_isolated).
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
        return (f"g() {{ {run}; }}; lane={LANE_SET}; "
                f"if p=$(cat); then :; elif {lane}; then {deny(unread)}; exit 0; else {ask}; exit 0; fi; "
                f"case \"${{lane:+L}}:$p\" in {_lane_keywords(LANE_PREFILTER_CASE)}|"
                f"{_lane_keywords(LANE_API_PREFILTER_CASE)}) g;; "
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
    return (f"g() {{ {run}; }}; lane={LANE_SET}; "
            f"p=$(cat) || {{ {lane} || exit 0; {refuse(unread)}; }}; "
            f"case \"${{lane:+L}}:$p\" in {_lane_keywords(LANE_PREFILTER_CASE)}|"
            f"{_lane_keywords(LANE_API_PREFILTER_CASE)}|L:*\\\\u0026*) g;; "
            f"*\\&*) printf '%s\\n' \"$p\" | {grep}; {candidate.format(lane=lane, skip='exit 0')};; esac")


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


def lane_guard_hooks(home: Path, harness: str) -> dict[str, dict[str, Any]]:
    """PreToolUse on the shell tool (Claude Code and Codex both name it Bash).

    Codex (0.173+) runs it fail-closed: `onFailure: "block"` (a per-handler key of a command hook) makes a
    guard that crashes, exits non-zero or times out deny the command instead of letting it run. Outside a
    lane, without the guard installed, or when the two-tier prefilter skips the command, it exits 0 at once."""
    hook: dict[str, Any] = {"type": "command", "command": lane_guard_command(home, harness), "timeout": 15}
    if harness == "codex":
        hook["onFailure"] = "block"
    return {"PreToolUse": {"matcher": "^Bash$", "hooks": [hook]}}


def lane_session_command(home: Path, harness: str) -> str:
    """The lane session hook's command (codex: SessionStart, agy: PreInvocation): outside a lane, without the hook
    or its interpreter it does nothing (never a refusal: it only records); otherwise it runs the hook, its output
    and errors discarded. agy's always answers `{}` (Antigravity wants a JSON object on stdout)."""
    target = str(home / LANE_SESSION)
    python = str(home / HOOK_PYTHON)
    if "'" in target or "'" in python:
        raise ValueError("Home path cannot be quoted safely for the lane session hook command")
    gate = f"[ -n \"{LANE_SET}\" ] && [ -f '{target}' ] && {hook_python_usable(home)}"
    if harness == "agy":
        return (f"if {gate}; then '{python}' '{target}' agy 2>/dev/null || printf '%s\\n' '{{}}'; "
                f"else printf '%s\\n' '{{}}'; fi")
    return f"{gate} || exit 0; '{python}' '{target}' {harness} >/dev/null 2>&1; exit 0"


def lane_session_hooks(home: Path) -> dict[str, dict[str, Any]]:
    """Codex's lane session group: SessionStart (startup, resume, a /clear or /new session), no matcher."""
    return {"SessionStart": {"hooks": [{"type": "command", "command": lane_session_command(home, "codex"),
                                        "timeout": 10}]}}


def notify_gate(target: str) -> str:
    """The shell test a notify hook passes before it runs python3: a root session (LANE_SET empty), the notifier
    installed, on."""
    return (f"[ -z \"{LANE_SET}\" ] && [ -f '{target}' ] && "
            f"grep -qE '{NOTIFY_ON}' {NOTIFY_CONFIG} 2>/dev/null")


def notify_command(home: Path, harness: str) -> str:
    """The root notifier's hook command for one harness: the payload on stdin, nothing on stdout, exit 0. agy's
    answers Antigravity's neutral PreToolUse decision (AGY_PASS) whatever happens. The notifier runs on the recorded
    interpreter (HOOK_PYTHON: mux_notify.py needs 3.11+, and the python3 first on PATH may be macOS's 3.9), and not
    at all without it: a notifier is no refusal, so an unusable interpreter only means no notification."""
    target = str(home / NOTIFIER)
    python = str(home / HOOK_PYTHON)
    if "'" in target or "'" in python:
        raise ValueError("Home path cannot be quoted safely for the notify hook command")
    run = f"{hook_python_usable(home)} && '{python}' '{target}' hook {harness} >/dev/null 2>&1"
    if harness == "agy":
        return f"if {notify_gate(target)}; then {run}; fi; printf '%s\\n' '{AGY_PASS}'"
    return f"{notify_gate(target)} || exit 0; {run}; exit 0"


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


def notify_hooks(home: Path) -> dict[str, dict[str, Any]]:
    """Claude Code's root notifier groups: the question tool (PreToolUse on AskUserQuestion) and permission prompts
    (Notification, permission_prompt). Each is a group of its own beside the lane guard's PreToolUse on Bash."""
    hook = {"type": "command", "command": notify_command(home, "claude"), "timeout": 10}
    return {"PreToolUse": {"matcher": "^AskUserQuestion$", "hooks": [dict(hook)]},
            "Notification": {"matcher": "permission_prompt", "hooks": [dict(hook)]}}


def foreground_advice_command(home: Path, harness: str = "claude") -> str:
    """The foreground advice hook command of Claude Code or Codex (`harness`, the script's adapter): warn-only, so it
    always exits 0 and never refuses. A payload without one of FOREGROUND_ADVICE_CASE's words returns at once;
    otherwise the advice runs on the recorded interpreter (HOOK_PYTHON), else the python3 on PATH (the script needs
    only Python 3.9), and prints either nothing or one additionalContext line. Without the script nothing happens."""
    if harness not in ("claude", "codex"):
        raise ValueError(f"No foreground advice hook for {harness}")
    target = str(home / FOREGROUND_ADVICE)
    python = str(home / HOOK_PYTHON)
    if "'" in target or "'" in python:
        raise ValueError("Home path cannot be quoted safely for the foreground advice hook command")
    return (f"[ -f '{target}' ] || exit 0; p=$(cat) || exit 0; "
            f"case \"$p\" in {FOREGROUND_ADVICE_CASE}) ;; *) exit 0;; esac; "
            f"if {hook_python_usable(home)}; then py='{python}'; else py=python3; fi; "
            f"printf '%s' \"$p\" | \"$py\" -I '{target}' {harness} 2>/dev/null; exit 0")


def foreground_advice_hooks(home: Path, harness: str = "claude") -> dict[str, dict[str, Any]]:
    """The foreground advice group of Claude Code or Codex: PreToolUse on Bash beside the lane guard's (issues #66,
    #75). No onFailure: advice fails open, as Codex's default does."""
    hook = {"type": "command", "command": foreground_advice_command(home, harness), "timeout": 5}
    return {"PreToolUse": {"matcher": "^Bash$", "hooks": [hook]}}


def drop_hook(current: Any, command: str) -> Any:
    """Remove matcher groups that only run `command`; keep everything else as is."""
    if not isinstance(current, dict):
        return current
    result = copy.deepcopy(current)
    for event, groups in list(result.items()):
        if not isinstance(groups, list):
            continue
        kept = [group for group in groups
                if not (isinstance(group, dict) and isinstance(group.get("hooks"), list) and group["hooks"]
                        and all(isinstance(hook, dict) and hook.get("command") == command for hook in group["hooks"]))]
        if kept:
            result[event] = kept
        else:
            del result[event]
    return result


def safe_target(path: Path, home: Path, *, label: str = "Claude", allowed_link: Path | None = None) -> None:
    """Refuse symlinks on the way; allowed_link admits links resolving inside it."""
    current = home
    for part in path.relative_to(home).parts:
        current /= part
        if current.is_symlink():
            if allowed_link is not None and current.resolve().is_relative_to(allowed_link):
                return  # Repo-backed legacy link: materialized by its component first.
            raise ValueError(f"Preserving symlinked {label} path; reconcile manually: {current}")
        if current != path and current.exists() and not current.is_dir():
            raise ValueError(f"{label} parent must be a directory: {current}")
    if path.exists() and not path.is_file():
        raise ValueError(f"{label} managed target must be a regular file: {path}")


def read_json(path: Path, label: str, *, shape: str = "a JSON object") -> dict[str, Any]:
    """A JSON object file ({} when absent). Errors name `label` and the path, never the contents: a
    JSONDecodeError may include content from a machine-local secret setting."""
    if not path.exists():
        return {}
    try:
        value = json.loads(path.read_text())
    except (UnicodeError, json.JSONDecodeError):
        raise ValueError(f"Invalid {label} JSON; contents suppressed: {path}") from None
    if not isinstance(value, dict):
        raise ValueError(f"{label} must be {shape}")
    return value


def read_settings(path: Path) -> dict[str, Any]:
    """A Claude Code settings.json as an object ({} when absent)."""
    return read_json(path, "Claude settings", shape="an object")


def json_write(path: Path, current: dict[str, Any], merged: dict[str, Any], mode: int) -> Write:
    # Preserve byte representation when the semantic value already matches.
    if path.exists() and current == merged:
        return Write(path, path.read_bytes(), mode)
    return Write(path, (json.dumps(merged, indent=2) + "\n").encode(), mode)


def pending(desired: list[Write]) -> list[Write]:
    """The planned writes whose target is missing, holds other bytes or has another mode."""
    return [item for item in desired if not item.path.exists() or item.path.read_bytes() != item.content
            or item.path.stat().st_mode & 0o777 != item.mode]


def merge_hooks(current: Any, managed: dict[str, dict[str, Any]], label: str) -> dict[str, Any]:
    """Add or update only groups running the managed command; keep the rest."""
    if current is None:
        current = {}
    if not isinstance(current, dict):
        raise ValueError(f"{label} hooks must be an object")
    result = copy.deepcopy(current)
    for event, group in managed.items():
        groups = result.setdefault(event, [])
        if not isinstance(groups, list) or any(not isinstance(item, dict) for item in groups):
            raise ValueError(f"{label} hooks.{event} must be an array of objects")
        command = group["hooks"][0]["command"]
        owned = [index for index, item in enumerate(groups)
                 if any(isinstance(hook, dict) and hook.get("command") == command
                        for hook in item.get("hooks", []) if isinstance(item.get("hooks"), list))]
        if owned:
            groups[owned[0]] = copy.deepcopy(group)
            for index in reversed(owned[1:]):
                del groups[index]
        else:
            groups.append(copy.deepcopy(group))
    return result


def load_retired(path: Path, key_tables: tuple[str, ...], lists: tuple[str, ...], *, label: str) -> dict[str, Any]:
    """Read a harness retired-settings.toml holding exactly `key_tables` ([[name]] tables of `path`, a list of
    key names, and `values`, every formerly managed value) and `lists` (formerly managed list entries).
    Returns key tables as RetiredKeys and lists as tuples."""
    data = tomllib.loads(path.read_text())
    if set(data) != {*key_tables, *lists}:
        raise ValueError(f"Retired {label} settings must hold exactly {', '.join((*key_tables, *lists))}: {path}")
    result: dict[str, Any] = {}
    for table in key_tables:
        entries = []
        if not isinstance(data[table], list):
            raise ValueError(f"Retired {label} {table} must be an array of tables")
        for entry in data[table]:
            key_path, values = (entry.get("path"), entry.get("values")) if isinstance(entry, dict) else (None, None)
            if (not isinstance(entry, dict) or set(entry) != {"path", "values"} or not isinstance(key_path, list)
                    or not key_path or any(not isinstance(part, str) or not part for part in key_path)
                    or not isinstance(values, list) or not values):
                raise ValueError(f"Each retired {label} settings key needs a non-empty path of names and values")
            entries.append((tuple(key_path), tuple(values)))
        result[table] = tuple(entries)
    for name in lists:
        if not isinstance(data[name], list):
            raise ValueError(f"Retired {label} {name} must be an array")
        result[name] = tuple(data[name])
    return result


def same_json(left: Any, right: Any) -> bool:
    """JSON equality that tells true from 1 and 1 from 1.0."""
    return json.dumps(left, sort_keys=True) == json.dumps(right, sort_keys=True)


def drop_retired_keys(settings: dict[str, Any], baseline: dict[str, Any], retired: RetiredKeys, *, label: str) -> None:
    """Remove, in place, each retired key that holds a formerly managed value; prune the objects that removal
    empties. A key the baseline still manages is an error."""
    for key_path, values in retired:
        managed: Any = baseline
        for part in key_path:
            managed = managed.get(part) if isinstance(managed, dict) else None
        if managed is not None:
            raise ValueError(f"{label} setting {'.'.join(key_path)} is both managed and retired")
        parents = [settings]
        for part in key_path[:-1]:
            child = parents[-1].get(part)
            if not isinstance(child, dict):
                break
            parents.append(child)
        else:
            leaf = key_path[-1]
            if leaf in parents[-1] and any(same_json(parents[-1][leaf], value) for value in values):
                del parents[-1][leaf]
                for depth in range(len(parents) - 1, 0, -1):
                    if parents[depth]:
                        break
                    del parents[depth - 1][key_path[depth - 1]]


def drop_retired_entries(entries: list[Any], retired: Any, managed: list[Any], *, label: str) -> list[Any]:
    """`entries` without those exactly equal to a retired entry. A retired entry the baseline still lists is an
    error."""
    retired = list(retired)
    if clash := [entry for entry in retired if any(same_json(entry, item) for item in managed)]:
        raise ValueError(f"{label} entries both managed and retired: {', '.join(map(json.dumps, clash))}")
    return [entry for entry in entries if not any(same_json(entry, item) for item in retired)]
