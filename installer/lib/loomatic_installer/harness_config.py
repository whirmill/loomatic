#!/usr/bin/env python3
"""Helpers shared by the harness installers (Claude Code, Antigravity, Engram, Worktrunk, Herdr orchestration, Pi).

A planned file write and the filter keeping the pending ones, the JSON object reader,
writer and hook-group merge, the interpreter every managed hook runs on (HOOK_PYTHON, recorded by each
install), the retired hook scripts' cleanup (drop_hook_matching), safe target checks, and the retired-settings
list each harness keeps (`installer/legacy/<harness>/retired-settings.toml`): sync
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

# The lane session hook (mux component, tools/mux/lib/lane_session.py): a Codex or agy lane's own session, recorded
# for `lane start --resume` by hand. Its hook commands return at once outside a lane or when it is not installed.
LANE_SESSION = ".local/lib/mux/lane_session.py"
# Antigravity's neutral PreToolUse answer: `ask` hands the call to the normal permission flow (no prompt for reads,
# auto-approved under --dangerously-skip-permissions). A user hook that exits non-zero, times out, or answers invalid
# JSON or no valid `decision` fails open since agy 1.5.25 (its bundled hooks docs), so every managed agy hook exits 0
# with an explicit decision.
AGY_PASS = '{"decision":"ask"}'
# The one lane marker every managed hook command tests (shell): non-empty inside a lane (LOOMATIC_LANE).
LANE_SET = "${LOOMATIC_LANE:-}"

# The Python every managed hook command and extension runs on: a link each install (never a dry run)
# points at the interpreter running the bootstrap, which is at least MIN_PYTHON (tomllib), so no hook depends on
# the python3 first on PATH (macOS's /usr/bin/python3 is 3.9). A hook whose link is missing or dangling fails
# closed with hook_python_missing(home), one line naming the fix; never a bare python3 that may fail open.
HOOK_PYTHON = ".local/lib/loomatic/python3"
# The link's path before the project was renamed from dotfiles, frozen: never edit. Nothing reads it any more; a hook
# command an earlier sync wrote on it is still a managed invocation (drop_hook_matching), and
# retire_former_hook_python removes the link an earlier sync kept there.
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
# checks that do not know the installing home's spelling (retired fingerprints) undo.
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


# The root notifier (mux component, tools/mux/lib/mux_notify.py, docs/notify.md). Its hook commands return at once in a
# lane (LOOMATIC_LANE set: LANE_SET), without the notifier installed, or while notify.toml does
# not say `enabled = true` (one grep, no python3); otherwise the notifier hands the question to a detached sender
# and returns.
NOTIFIER = ".local/lib/mux/mux_notify.py"
NOTIFY_ON = r"^[[:space:]]*enabled[[:space:]]*=[[:space:]]*true"
NOTIFY_CONFIG = '"${XDG_CONFIG_HOME:-$HOME/.config}/mux/notify.toml"'


@dataclass(frozen=True)
class Write:
    path: Path
    content: bytes
    mode: int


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


def notify_hooks(home: Path) -> dict[str, dict[str, Any]]:
    """Claude Code's root notifier groups: the question tool (PreToolUse on AskUserQuestion) and permission prompts
    (Notification, permission_prompt). Each is a group of its own."""
    hook = {"type": "command", "command": notify_command(home, "claude"), "timeout": 10}
    return {"PreToolUse": {"matcher": "^AskUserQuestion$", "hooks": [dict(hook)]},
            "Notification": {"matcher": "permission_prompt", "hooks": [dict(hook)]}}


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


# Hook scripts no component installs any more: sync removes their managed invocations (drop_hook_matching)
# from Claude Code's settings.json and Codex's hooks.json; the scripts themselves retire by fingerprint
# (installer/legacy/retired-paths.json). The foreground advice (#159); the lane authority guard (#167), whose path keeps, for
# one release, an always-allow stub (tools/mux/lib/lane_authority.py) for the sessions started before the sync, which
# hold the guard's hook (a framed hook refuses an answer without the guard's decided token).
RETIRED_HOOK_SCRIPTS = (".local/lib/mux/foreground_advice.py", ".local/lib/mux/lane_authority.py")
# A single-quoted absolute path in a hook command, as every sync quoted the paths it wrote.
QUOTED_PATH = re.compile(r"'(/[^'\s]*)'")


def script_mention(path: Path) -> str:
    """How any command running `path` names it, however it spells the home: its last two parts."""
    return "/".join(path.parts[-2:])


def hook_invocation(command: str, script_paths: Iterable[Path], home: Path) -> str | None:
    """Whether `command` runs one of `script_paths`: "managed" (the managed entries rule of drop_hook_matching),
    "edited" (it names one otherwise), or None (it names none). The only interpreters a managed invocation names are
    `home`'s own links (HOOK_PYTHON, FORMER_HOOK_PYTHON): any other absolute path, however it ends, is an edit."""
    paths = [path for path in script_paths if script_mention(path) in command]
    if not paths:
        return None
    allowed = {str(path) for path in paths} | {str(home / HOOK_PYTHON), str(home / FORMER_HOOK_PYTHON)}
    quoted = QUOTED_PATH.findall(command)
    if {str(path) for path in paths} & set(quoted) and set(quoted) <= allowed:
        return "managed"
    return "edited"


def managed_commands(*managed: dict[str, dict[str, Any]]) -> set[str]:
    """The commands of `managed` hook groups (event -> matcher group): drop_hook_matching's `keep`."""
    return {hook["command"] for groups in managed for group in groups.values() for hook in group["hooks"]}


def report_edited_hook(text: str) -> None:
    """drop_hook_matching's default report: one line on stderr."""
    print(f"warning: {text}", file=sys.stderr)


def drop_hook_matching(settings: Any, *script_paths: Path, home: Path, keep: Iterable[str] = (), label: str = "hooks",
                       report: Callable[[str], None] = report_edited_hook) -> Any:
    """`settings` (a hooks object: event -> matcher groups) without the managed invocations of `script_paths`
    (absolute paths in `home`, the home the commands name), every generation a sync wrote.

    The managed entries rule of this merger (hook_invocation): a hook runs a managed invocation of a script when its
    command names it as every sync wrote it, single-quoted ('<path>'), and names no other single-quoted absolute path
    but `home`'s interpreter links (HOOK_PYTHON, FORMER_HOOK_PYTHON, exactly), whatever its lane marker, prefilter or
    interpreter was. Such a hook goes unless its command is in `keep` (the current form, which merge_hooks then
    updates in place); a group left without hooks goes, and an event left without groups; every other hook, matcher,
    key and the order stay. A hook that names a script otherwise (unquoted, through ~ or $HOME, beside a path of its
    own) is the user's edit: kept, and reported (`label`, the event and the script's name; never the command, which
    may hold a secret). It replaces the enumeration of every earlier sync's exact commands."""
    if not isinstance(settings, dict):
        return settings
    kept = set(keep)
    result = copy.deepcopy(settings)
    for event, groups in list(result.items()):
        if not isinstance(groups, list):
            continue
        left = []
        for group in groups:
            hooks = group.get("hooks") if isinstance(group, dict) else None
            if not isinstance(hooks, list):
                left.append(group)
                continue
            survivors = []
            for hook in hooks:
                command = hook.get("command") if isinstance(hook, dict) else None
                verdict = hook_invocation(command, script_paths, home) if isinstance(command, str) else None
                if verdict == "managed" and command not in kept:
                    continue
                if verdict == "edited" and command not in kept:
                    names = ", ".join(path.name for path in script_paths if script_mention(path) in command)
                    report(f"{label}.{event} runs {names} in a form no sync wrote; left as it is: review it")
                survivors.append(hook)
            if len(survivors) == len(hooks):
                left.append(group)
            elif survivors:
                left.append({**group, "hooks": survivors})
        if left:
            result[event] = left
        else:
            del result[event]
    return result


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
