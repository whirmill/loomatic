#!/usr/bin/env python3
"""Helpers shared by the harness installers (Claude Code, Antigravity, Engram, Worktrunk, Herdr orchestration, Pi).

A planned file write and the filter keeping the pending ones, the JSON object reader,
writer and hook-group merge, the one JSON hook-file step (hook_file_write: read, drop former forms, merge, write), the
contract and skills a harness installs as exact files (harness_files, harness_file_writes), the interpreter every managed hook runs on (HOOK_PYTHON, recorded by each
install), the earlier forms of a managed hook's cleanup (drop_hook_matching) and safe target checks. Every installer
module that imports this one counts as a source of the components it renders
(bootstrap follows imports).
"""
from __future__ import annotations

import copy
import json
import os
import re
import shutil
import sys
from dataclasses import dataclass
from pathlib import Path
from collections.abc import Callable, Iterable
from typing import Any

import skill_selection
from harness.registry import Harness
from render_contracts import installed_contract

# The loomux binary (mux component, tools/loomux/cmd/loomux): its entries run the lane session hook
# (`--as=lane-session`) and the root notifier (`--as=loomux-notify`). The lane session hook records a Codex or agy
# lane's own session, for `lane start --resume` by hand; its hook commands return at once outside a lane or when it is
# not installed. Until the binary is built (a home of the Python era without the pinned Go), the same command runs the
# former Python hook (LANE_SESSION) when that file is there, else nothing: never a missing file.
LOOMUX = ".local/bin/loomux"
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


def launcher_shebang(home: Path) -> bytes | None:
    """The first line (with its newline) an installed Python launcher gets: `#!<home>/HOOK_PYTHON`; None when that
    path cannot be one: a relative home (the kernel would resolve it against the caller's working directory), a
    whitespace or control byte in it (any byte up to 0x20, or 0x7f), or longer than MAX_SHEBANG."""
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
            f"python3 installer/sync.py install --yes --skip-dependency-install from the Loomatic checkout with "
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


# The root notifier (mux component: `loomux --as=loomux-notify`, docs/notify.md; until the binary is built, the former
# Python notifier NOTIFIER when that file is there). Its hook commands return at once in a lane (LOOMATIC_LANE set:
# LANE_SET), without either installed, or while notify.toml (the loomux one, else for one release the former
# ~/.config/mux one) does not say `enabled = true` (one grep); otherwise the notifier hands the question to a detached
# sender and returns.
NOTIFIER = ".local/lib/mux/mux_notify.py"
NOTIFY_ON = r"^[[:space:]]*enabled[[:space:]]*=[[:space:]]*true"
NOTIFY_CONFIG = ('{ c="${XDG_CONFIG_HOME:-$HOME/.config}/loomux/notify.toml"; [ -f "$c" ] || '
                 'c="${XDG_CONFIG_HOME:-$HOME/.config}/mux/notify.toml"; grep -qE \'' + NOTIFY_ON + '\' "$c"; }')


@dataclass(frozen=True)
class Write:
    path: Path
    content: bytes
    mode: int


def executable(path: str) -> str:
    """Shell test: path (single-quoted) is an executable file."""
    return f"[ -f '{path}' ] && [ -x '{path}' ]"


def quoted_paths(home: Path, *relative: str) -> list[str]:
    """The absolute paths under home a hook command single-quotes; ValueError when one cannot be quoted safely."""
    paths = [str(home / item) for item in relative]
    if any("'" in path for path in paths):
        raise ValueError("Home path cannot be quoted safely for the hook command")
    return paths


def lane_session_command(home: Path, harness: str) -> str:
    """The lane session hook's command (codex: SessionStart, agy: PreInvocation): outside a lane it does nothing
    (never a refusal: it only records); inside one it runs the loomux binary's hook, else the former Python hook on its
    interpreter while both are there, else nothing; its output and errors discarded. agy's always answers `{}`
    (Antigravity wants a JSON object on stdout)."""
    loomux, former, python = quoted_paths(home, LOOMUX, LANE_SESSION, HOOK_PYTHON)
    go = f"{executable(loomux)}"
    py = f"[ -f '{former}' ] && {hook_python_usable(home)}"
    if harness == "agy":
        return (f"if [ -n \"{LANE_SET}\" ] && {go}; then '{loomux}' --as=lane-session agy 2>/dev/null || "
                f"printf '%s\\n' '{{}}'; elif [ -n \"{LANE_SET}\" ] && {py}; then '{python}' '{former}' agy 2>/dev/null || "
                f"printf '%s\\n' '{{}}'; else printf '%s\\n' '{{}}'; fi")
    return (f"[ -n \"{LANE_SET}\" ] || exit 0; if {go}; then '{loomux}' --as=lane-session {harness}; elif {py}; then "
            f"'{python}' '{former}' {harness}; fi >/dev/null 2>&1; exit 0")


def lane_session_hooks(home: Path) -> dict[str, dict[str, Any]]:
    """Codex's lane session group: SessionStart (startup, resume, a /clear or /new session), no matcher."""
    return {"SessionStart": {"hooks": [{"type": "command", "command": lane_session_command(home, "codex"),
                                        "timeout": 10}]}}


def notify_gate(loomux: str, former: str) -> str:
    """The shell test a notify hook passes before it runs the notifier: a root session (LANE_SET empty), the notifier
    installed (the loomux binary, or the former Python one), on."""
    return (f"[ -z \"{LANE_SET}\" ] && {{ {executable(loomux)} || [ -f '{former}' ]; }} && "
            f"{NOTIFY_CONFIG} 2>/dev/null")


def notify_command(home: Path, harness: str) -> str:
    """The root notifier's hook command for one harness: the payload on stdin, nothing on stdout, exit 0. agy's
    answers Antigravity's neutral PreToolUse decision (AGY_PASS) whatever happens. It runs the loomux binary's notifier,
    else the former Python one on the recorded interpreter (HOOK_PYTHON: it needs 3.11+, and the python3 first on PATH
    may be macOS's 3.9), else nothing: a notifier is no refusal, so a missing one only means no notification."""
    loomux, former, python = quoted_paths(home, LOOMUX, NOTIFIER, HOOK_PYTHON)
    run = (f"if {executable(loomux)}; then '{loomux}' --as=loomux-notify hook {harness}; elif "
           f"{hook_python_usable(home)}; then '{python}' '{former}' hook {harness}; fi >/dev/null 2>&1")
    if harness == "agy":
        return f"if {notify_gate(loomux, former)}; then {run}; fi; printf '%s\\n' '{AGY_PASS}'"
    return f"{notify_gate(loomux, former)} || exit 0; {run}; exit 0"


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


# A single-quoted absolute path in a hook command, as every sync quoted the paths it wrote.
QUOTED_PATH = re.compile(r"'(/[^'\s]*)'")


def script_mention(path: Path) -> str:
    """How any command running `path` names it, however it spells the home: its last two parts."""
    return "/".join(path.parts[-2:])


def hook_invocation(command: str, script_paths: Iterable[Path], home: Path) -> str | None:
    """Whether `command` runs one of `script_paths`: "managed" (the managed entries rule of drop_hook_matching),
    "edited" (it names one otherwise), or None (it names none). The only interpreter a managed invocation names is
    `home`'s own link (HOOK_PYTHON): any other absolute path, however it ends, is an edit."""
    paths = [path for path in script_paths if script_mention(path) in command]
    if not paths:
        return None
    allowed = {str(path) for path in paths} | {str(home / HOOK_PYTHON)}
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
    but `home`'s interpreter link (HOOK_PYTHON, exactly), whatever its lane marker, prefilter or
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


# A JSON hook file's labels by the harness whose hooks it holds: its reader's label and shape (errors name them, never
# the contents), and what drop_hook_matching's report adds to `~/<file>` (Claude's hooks are one key of its settings).
HOOK_FILE_LABELS = {"Claude": ("Claude settings", "an object", " hooks"), "Codex": ("Codex hooks.json", "a JSON object", "")}


def with_hooks(settings: dict[str, Any], managed: dict[str, dict[str, Any]], kind: str, *, home: Path,
               scripts: Iterable[Path] = (), label: str = "hooks") -> dict[str, Any]:
    """`settings` with the `managed` hook groups merged into its hooks object (merge_hooks, `kind` naming it in an
    error), after dropping every earlier sync's form of `scripts` but the current one (drop_hook_matching, reported
    as `label`); no scripts, nothing dropped. Every other key, and its position, stays."""
    hooks = settings.get("hooks")
    scripts = tuple(scripts)
    if scripts:
        hooks = drop_hook_matching(hooks, *scripts, home=home, keep=managed_commands(managed), label=label)
    return {**settings, "hooks": merge_hooks(hooks, managed, kind)}


def hook_file_write(home: Path, relative: str, managed: dict[str, dict[str, Any]], kind: str, *,
                    scripts: Iterable[Path] = ()) -> Write:
    """The one JSON hook-file step of the hook-registering components (Engram, Worktrunk, orchestration): read
    `home`/`relative` (the `kind` harness's JSON hook file, {} when absent), merge the managed groups (with_hooks) and
    plan its write, mode 0600, keeping its bytes when nothing changes (json_write). The caller checks the target
    first (safe_target)."""
    read_label, shape, report = HOOK_FILE_LABELS[kind]
    path = home / relative
    current = read_json(path, read_label, shape=shape)
    merged = with_hooks(current, managed, kind, home=home, scripts=scripts, label=f"~/{relative}{report}")
    return json_write(path, current, merged, 0o600)


def harness_files(repo: Path, home: Path, harness: Harness, optional: Iterable[str] | None = None,
                  extra: Iterable[tuple[str, str]] = ()) -> list[tuple[Path, Path]]:
    """(source, target) of the files a harness installs as exact copies: its root contract, the shared skills of the
    selection (optional: the enabled optional skills; None: the ones this home has installed) under its skills root,
    and `extra` skills ((repository source, skill name): their SKILL.md). ValueError on a target named twice."""
    if harness.skills is None:
        raise ValueError(f"{harness.label} installs no exact skill copies")
    pairs = [(repo / harness.contract, home / harness.installed_contract)]
    target = home / harness.skills
    pairs.extend((origin, target / name / relative)
                 for name, relative, origin in skill_selection.whitelist(repo, home, optional))
    pairs.extend((repo / source, target / name / "SKILL.md") for source, name in extra)
    targets = [path for _, path in pairs]
    if len(targets) != len(set(targets)):
        raise ValueError(f"Duplicate {harness.label} source whitelist target")
    return pairs


def harness_file_writes(repo: Path, home: Path, harness: Harness, pairs: Iterable[tuple[Path, Path]]) -> list[Write]:
    """The planned writes of harness_files' pairs: the root contract rendered with this home's profile
    (installer/sync.py render-contracts), every other file as is; a Python file is executable."""
    writes = []
    for source, target in pairs:
        if source.is_symlink() or not source.is_file():
            raise ValueError(f"Missing or symlinked {harness.label} source file: {source}")
        content = (installed_contract(repo, home, harness.key) if target == home / harness.installed_contract
                   else source.read_bytes())
        writes.append(Write(target, content, 0o755 if source.suffix == ".py" else 0o644))
    return writes
