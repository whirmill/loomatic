"""The workspace-trust dialogs of Claude Code, Antigravity (`agy`) and Codex, and the trust agy and Codex save.

One rule answers them all (the same-origin trust rule): this machine's Claude trusts a checkout whose normalized
origin is the lane's. An agy or Codex lane gets that trust for its session only (agy's `--settings`, Codex's
`-c projects=...`, never saved), so its dialog does not come; when it comes anyway, it is answered under the
same rule. A trust agy or Codex saved while a lane ran there (that answer, or one given by hand after an exit
3) is removed again at `close`, only after a start that stopped on that dialog.
"""
from __future__ import annotations

import contextlib
import fcntl
import json
import os
import re
import tempfile
import time
import tomllib
from collections.abc import Iterator
from dataclasses import dataclass
from pathlib import Path

from mux_shared import normalize_remote

from . import ctx
from .api import lane_agent, lane_screen, send_keys, wait_state
from .checkouts import git_origin, primary_checkout
from .config import AGY_SESSION, AGY_TRUST, CLAUDE_TRUST, CODEX_TRUST, TRUST_READY_MS, TrustDialog
from .errors import LaneError
from .remote import remote
from .state import log, state_dir, state_path
from .texts import DIALOG_RULE


@dataclass(frozen=True)
class Harness:
    name: str  # as messages say it
    dialog: TrustDialog
    yes: str = "Yes, I trust this folder"  # the option that trusts, as messages say it


HARNESSES = {"claude": Harness("Claude", CLAUDE_TRUST), "agy": Harness("Antigravity", AGY_TRUST),
             "codex": Harness("Codex", CODEX_TRUST, "1. Trust and continue")}


def claude_trusted_checkout(origin: str) -> str | None:
    """A checkout this machine's Claude trusts whose normalized origin is `origin`, or None.

    Reads only the projects' keys and their hasTrustDialogAccepted flags; nothing else of
    the config is used or printed. A key counts only as a checkout's top level (it has .git).
    """
    home = os.environ.get("CLAUDE_CONFIG_DIR")
    config = Path(home).expanduser() / ".claude.json" if home else Path.home() / ".claude.json"
    try:
        projects = json.loads(config.read_text()).get("projects")
    except (OSError, ValueError, AttributeError):
        return None
    if not isinstance(projects, dict):
        return None
    for key, project in projects.items():
        if not (isinstance(project, dict) and project.get("hasTrustDialogAccepted") is True):
            continue
        with contextlib.suppress(OSError, ValueError):
            if (Path(key) / ".git").exists() and normalize_remote(git_origin(key)) == origin:
                return key
    return None


def trust_rule(cwd: str) -> tuple[str | None, str | None, str, list[str]]:
    """(normalized origin, the trusted checkout, why not, the lane's paths) under the same-origin trust rule.

    The origin is read where the lane runs; the trusted checkout is this machine's Claude config's. The
    lane's paths are `cwd` as given and as resolved there (lane_paths; an older peer reports
    only the first). LaneError when the origin cannot be read there."""
    where = ctx.MACHINE["label"] if ctx.MACHINE else "this machine"
    if ctx.MACHINE:
        answer = remote("origin", "--cwd", cwd, timeout=60)
        raw, real = answer.get("origin"), answer.get("real")
        paths = [cwd, real] if isinstance(real, str) and real and real != cwd else [cwd]
    else:
        raw, paths = git_origin(cwd), lane_paths(cwd)
    origin = normalize_remote(raw)
    trusted = claude_trusted_checkout(origin) if origin else None
    why = ("" if trusted else f"no checkout with origin {origin} is trusted in this machine's Claude config" if origin
           else f"{cwd} on {where} has no network origin remote")
    return origin, trusted, why, paths


def trust_dialog(lines: list[str], kind: str = "claude") -> tuple[int, int] | None:
    """`kind`'s workspace-trust dialog on screen: (cursor row, "Yes" row) among its lines, else None."""
    spec = HARNESSES[kind].dialog
    headers = [index for index, line in enumerate(lines) if spec.header.match(line)]
    if not headers:
        return None
    footer = next((index for index in range(headers[-1], len(lines)) if spec.footer.match(lines[index])), None)
    if footer is None:
        return None
    dialog = lines[headers[-1]:footer]
    cursors = [index for index, line in enumerate(dialog) if line.startswith(spec.cursor)]
    yes = [index for index, line in enumerate(dialog) if spec.yes.match(line)]
    if not any(spec.question.search(line) for line in dialog) or len(cursors) != 1 or len(yes) != 1:
        return None
    return cursors[0], yes[0]


def accept_trust(name: str, pane: str, cwd: str, kind: str = "claude") -> str:
    """Answer the harness's trust dialog "yes" when the coordinator trusts the same repository; return why.

    LaneError (exit 3, the usual startup-dialog refusal plus the reason) when the dialog is
    another one, or this machine trusts no checkout of the lane's repository.
    """
    from .starting import read_command  # starting imports this module
    harness, yes_label = HARNESSES[kind].name, HARNESSES[kind].yes
    refusal = f"{name} ({pane}) stopped on a dialog at startup: read it in full with {read_command(name)}"
    where = ctx.MACHINE["label"] if ctx.MACHINE else "this machine"
    screen = lane_screen(name) or []
    if not trust_dialog(screen, kind):
        raise LaneError(f"{refusal}, then {DIALOG_RULE}", 3)
    try:
        origin, trusted, why, _ = trust_rule(cwd)
    except LaneError as error:
        raise LaneError(f"{refusal}. It is {harness}'s workspace-trust dialog, left unanswered: the origin of "
                        f"{cwd} on {where} could not be read ({error})", 3) from None
    if not trusted:
        raise LaneError(f"{refusal}. It is {harness}'s workspace-trust dialog, left unanswered: {why}", 3)
    # Select "Yes" (Codex: "1. Trust and continue") by its label: move the cursor to its row once, see it there,
    # then confirm.
    cursor, yes = trust_dialog(screen, kind)
    if cursor != yes:
        send_keys(name, *(["down" if yes > cursor else "up"] * abs(yes - cursor)))
        deadline = time.monotonic() + 5
        while time.monotonic() < deadline:
            time.sleep(0.3)
            spot = trust_dialog(lane_screen(name) or [], kind)
            if spot and spot[0] == spot[1]:
                cursor = yes
                break
    if cursor != yes:
        raise LaneError(f"{refusal}. It is {harness}'s workspace-trust dialog; the cursor did not reach "
                        f"\"{yes_label}\", nothing was confirmed: answer it there", 3)
    send_keys(name, "enter")
    reason = (f"workspace trust accepted: this machine's Claude trusts {trusted}, a checkout of the same "
              f"repository ({origin}) as {cwd} on {where}")
    log(state_path(name, ".log"), reason)
    state, error = wait_state(name, ("idle", "done"), TRUST_READY_MS)
    if state:
        return reason
    _, state, _ = lane_agent(name)
    if state == "blocked":
        raise LaneError(f"{reason}; then {refusal} (another one)", 3)
    raise LaneError(f"{reason}; then it was not ready within {TRUST_READY_MS // 1000} s ({error}): read it with "
                    f"{read_command(name)}")


# Antigravity's trusted workspaces --------------------------------------------------------------------

AGY_LOCK_S = 10.0  # how long a close waits for another closer's update of agy's settings before it skips its own


def agy_settings_path() -> Path:
    """agy's user settings (~/.gemini/antigravity-cli/settings.json): only trustedWorkspaces is read or written."""
    return Path.home() / ".gemini/antigravity-cli/settings.json"


def lane_paths(cwd: str) -> list[str]:
    """The lane's directory as agy may key it: as given, and resolved (agy records /tmp as /private/tmp)."""
    paths = [cwd]
    with contextlib.suppress(OSError):
        if (real := os.path.realpath(cwd)) != cwd:
            paths.append(real)
    return paths


def agy_trusted_workspaces() -> list[str] | None:
    """The paths in agy's trustedWorkspaces here: empty when there is no settings file or no such key yet,
    None when the file cannot be read or parsed (agy mid-write, corrupt, not an object): unknown."""
    try:
        settings = json.loads(agy_settings_path().read_text(encoding="utf-8"))
    except FileNotFoundError:
        return []
    except (OSError, ValueError):
        return None
    if not isinstance(settings, dict):
        return None
    listed = settings.get("trustedWorkspaces", [])
    return [entry for entry in listed if isinstance(entry, str)] if isinstance(listed, list) else None


def agy_untrusted(cwd: str) -> list[str]:
    """The lane's paths agy does not trust here yet: the ones `close` may remove if they are trusted by then.

    None of them when agy's settings cannot be read: close must never remove a trust it could not see absent."""
    trusted = agy_trusted_workspaces()
    if trusted is None:
        return []
    return [path for path in lane_paths(cwd) if path not in trusted]


def agy_session_settings(trusted_paths: list[str] | None) -> str:
    """agy's --settings for a lane: Default agent mode (no `auto`), and session-only trust when granted."""
    return json.dumps({**AGY_SESSION, **({"trustedWorkspaces": trusted_paths} if trusted_paths else {})},
                      separators=(",", ":"))


def session_trust(kind: str, cwd: str) -> tuple[list[str] | None, str]:
    """(the paths to trust for the session, what start prints) for an agy or Codex lane in `cwd`, under the same-origin trust rule.

    The origin unreadable or no trusted checkout: no trust, and the dialog (if it comes) exits 3 at start.
    On a peer, its path as given and as the peer resolved it (an older peer reports only the first)."""
    where = ctx.MACHINE["label"] if ctx.MACHINE else "this machine"
    what = "agy workspace" if kind == "agy" else "Codex folder"
    try:
        origin, trusted, why, paths = trust_rule(cwd)
    except LaneError as error:
        return None, f"{what} trust not granted: the origin of {cwd} on {where} could not be read ({error})"
    if not trusted:
        return None, f"{what} trust not granted: {why}"
    return paths, (f"{what} trusted for this session only: this machine's Claude trusts {trusted}, a "
                   f"checkout of the same repository ({origin}) as {cwd} on {where}")


def agy_seed(cwd: str) -> tuple[list[str] | None, str]:
    """session_trust for an agy lane."""
    return session_trust("agy", cwd)


@contextlib.contextmanager
def settings_locked(timeout: float | None = None, name: str = "agy-settings") -> Iterator[bool]:
    """This machine's lock for lane updates of a harness's saved trust (`name`: agy-settings, codex-config; every
    closer, Rex or Herdr, local or for a remote coordinator): True once held, False when another closer held it
    past `timeout` seconds. The harness itself does not take it."""
    directory = state_dir() / ".claims"
    directory.mkdir(parents=True, exist_ok=True)
    # A leading dot: no lane's claim (<lane>.lock, a lane name starts with a letter) can be this file.
    fd = os.open(directory / f".{name}.lock", os.O_WRONLY | os.O_CREAT, 0o644)
    try:
        deadline = time.monotonic() + (AGY_LOCK_S if timeout is None else timeout)
        while True:
            try:
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
                break
            except BlockingIOError:
                if time.monotonic() >= deadline:
                    yield False
                    return
                time.sleep(0.05)
        yield True
    finally:
        os.close(fd)


def agy_settings_locked(timeout: float | None = None) -> contextlib.AbstractContextManager[bool]:
    """settings_locked for agy's settings."""
    return settings_locked(timeout, "agy-settings")


def _identity(stat: os.stat_result) -> tuple[int, int, int, int]:
    return stat.st_dev, stat.st_ino, stat.st_size, stat.st_mtime_ns


def _forget_once(path: Path, paths: list[str]) -> tuple[list[str], str] | None:
    """One read-modify-replace of agy's settings: (removed, why not), or None when agy rewrote the file meanwhile."""
    try:
        fd = os.open(path, os.O_RDONLY)
    except FileNotFoundError:
        return [], ""
    with os.fdopen(fd, "rb") as handle:  # one descriptor: the bytes read and the identity checked are the same file
        before = os.fstat(handle.fileno())
        raw = handle.read()
    try:
        settings = json.loads(raw.decode("utf-8"))
    except ValueError:
        return [], "its settings are not valid UTF-8 JSON"
    listed = settings.get("trustedWorkspaces") if isinstance(settings, dict) else None
    if not isinstance(listed, list):
        return [], ""
    removed = list(dict.fromkeys(entry for entry in listed if isinstance(entry, str) and entry in paths))
    if not removed:
        return [], ""
    settings["trustedWorkspaces"] = [entry for entry in listed if entry not in removed]
    data = (json.dumps(settings, indent=2, ensure_ascii=False) + "\n").encode("utf-8")
    return (removed, "") if _replace_unchanged(path, before, data) else None


def _replace_unchanged(path: Path, before: os.stat_result, data: bytes) -> bool:
    """Replace `path` with `data` atomically, keeping its mode, unless it changed since `before`: False then."""
    scratch = None
    try:
        fd, scratch = tempfile.mkstemp(dir=path.parent, prefix=f".{path.name}.", suffix=".tmp")
        with os.fdopen(fd, "wb") as handle:
            handle.write(data)
            handle.flush()
            os.fsync(handle.fileno())
            os.fchmod(handle.fileno(), before.st_mode & 0o777)
        try:
            now = os.stat(path)
        except FileNotFoundError:
            now = None
        if now is None or _identity(now) != _identity(before):
            return False  # the harness wrote it since it was read: read it again rather than overwrite that
        os.replace(scratch, path)
        scratch = None
    finally:
        if scratch is not None:
            with contextlib.suppress(OSError):
                os.unlink(scratch)
    return True


def agy_forget(paths: list[str]) -> tuple[list[str], str]:
    """Remove `paths` from agy's trustedWorkspaces here: (the ones removed, why the update was skipped or "").

    Every other entry and every other key stays; an atomic replace keeps the file's mode. Closers here serialise
    on agy_settings_locked; a change agy itself made between the read and the replace is read again once.
    Never raises: it runs after the lane's pane is gone, and close's bookkeeping must still happen."""
    path = agy_settings_path()
    try:
        with agy_settings_locked() as held:
            if not held:
                return [], f"another close held the agy settings lock for over {AGY_LOCK_S:g} s"
            for _ in range(2):
                outcome = _forget_once(path, paths)
                if outcome is not None:
                    return outcome
            return [], "agy rewrote its settings during the update, twice"
    except Exception as error:  # noqa: BLE001 - best effort after close: report it, never abort the close
        return [], f"{type(error).__name__}: {error}"


def agy_release(record: dict) -> str:
    """At close, after the lane's pane is gone: forget the trusted workspaces agy saved while it ran here.

    Only when its start stopped on a dialog (the record's startup_dialog, set by start), as for Codex: agy saves a
    trust only when its workspace-trust dialog is answered, so a start the session's trust took through without
    one caused no saved trust, and one the user adds meanwhile (to a main checkout the lane shares, say) stays.
    Then only the lane's own paths that agy did not trust at its start (the record's agy_untrusted); a note for
    the close line, or "" when there was nothing to remove. Never raises."""
    listed = record.get("agy_untrusted")
    if (record.get("kind") != "agy" or record.get("startup_dialog") is not True or not isinstance(listed, list)
            or not listed):
        return ""
    paths = [path for path in listed if isinstance(path, str)]
    try:
        removed, problem = agy_forget(paths)
    except Exception as error:  # noqa: BLE001 - as agy_forget
        removed, problem = [], f"{type(error).__name__}: {error}"
    if problem:
        return (f"; agy trust cleanup skipped ({problem}): remove {', '.join(paths)} from "
                f"trustedWorkspaces in {agy_settings_path()} if agy saved it")
    return f"; agy no longer trusts {', '.join(removed)}" if removed else ""


# Codex's trusted projects ------------------------------------------------------------------------------

PROJECT_HEADER = re.compile(r"^\s*\[\s*projects\s*\.")  # a [projects."<path>"] table, read whole by tomllib


def codex_config_path() -> Path:
    """Codex's user config ($CODEX_HOME/config.toml, else ~/.codex/config.toml): only [projects] is read or written."""
    home = os.environ.get("CODEX_HOME")
    return (Path(home).expanduser() if home else Path.home() / ".codex") / "config.toml"


def codex_projects() -> list[str] | None:
    """The paths Codex's config here has a [projects] entry for (trusted or not): empty when there is no config
    or no such table, None when it cannot be read or parsed (unknown)."""
    try:
        config = tomllib.loads(codex_config_path().read_text(encoding="utf-8"))
    except FileNotFoundError:
        return []
    except (OSError, ValueError):
        return None
    projects = config.get("projects", {})
    return list(projects) if isinstance(projects, dict) else None


def codex_trust_paths(cwd: str) -> list[str]:
    """The paths Codex may save a lane's trust under: `cwd` as given and resolved, and the repository root a dialog's
    answer applies to (Codex 0.174: a worktree's or a subdirectory's main checkout, resolved)."""
    paths = lane_paths(cwd)
    with contextlib.suppress(OSError, ValueError):
        if (root := primary_checkout(cwd)) is not None:
            paths += [path for path in lane_paths(str(root)) if path not in paths]
    return paths


def codex_untrusted(cwd: str) -> list[str]:
    """The paths Codex may save a lane's trust under that have no [projects] entry here yet: the ones `close` may
    remove if Codex added them by then. None of them when the config cannot be read (never remove what could not
    be seen absent)."""
    listed = codex_projects()
    if listed is None:
        return []
    return [path for path in codex_trust_paths(cwd) if path not in listed]


def codex_session_override(paths: list[str]) -> str:
    """Codex's `-c` value trusting `paths` for this session only: the whole [projects] table as one inline table.

    A dotted `projects."<path>".trust_level` does not work: Codex splits the key on every dot, the path's
    included (live, 0.174.0). The session's table replaces the saved one, which only says where else Codex may
    start trusted; nothing is written to config.toml."""
    # JSON escapes quotes, backslashes and C0 controls the TOML way; TOML also forbids a raw DEL (U+007F).
    delete = "\\u007f"  # hoisted: a backslash inside an f-string expression is a SyntaxError before Python 3.12
    entries = ",".join(f'{json.dumps(path, ensure_ascii=False).replace(chr(0x7F), delete)}={{trust_level="trusted"}}'
                       for path in paths)
    return f"projects={{{entries}}}"


def _without_projects(config: dict, paths: list[str]) -> dict:
    """`config` with `paths` gone from its [projects] table, the table gone when it is left empty."""
    trimmed = dict(config)
    projects = trimmed.get("projects")
    if isinstance(projects, dict):
        projects = {key: value for key, value in projects.items() if key not in paths}
        if projects:
            trimmed["projects"] = projects
        else:
            del trimmed["projects"]
    return trimmed


def _codex_forget_text(text: str, paths: list[str]) -> tuple[str, list[str], dict[str, str]]:
    """`text` (Codex's config) without the [projects."<path>"] tables of `paths` that hold exactly trust_level (what
    Codex writes): (the new text, the paths removed, why a table of one of them was left, by path)."""
    lines = text.splitlines(keepends=True)
    keep: list[str] = []
    removed: list[str] = []
    problems: dict[str, str] = {}
    index = 0
    while index < len(lines):
        line = lines[index]
        key = None
        if PROJECT_HEADER.match(line):
            with contextlib.suppress(ValueError):
                table = tomllib.loads(line.strip() + "\n").get("projects")
                # [projects."<path>"] itself only: a subtable [projects."<path>".<sub>] parses to {path: {sub: {}}}
                if isinstance(table, dict) and len(table) == 1 and next(iter(table.values())) == {}:
                    key = next(iter(table))
        if key not in paths:
            keep.append(line)
            index += 1
            continue
        end = next((at for at in range(index + 1, len(lines)) if lines[at].lstrip().startswith("[")), len(lines))
        body = lines[index + 1:end]
        content = [at for at, entry in enumerate(body) if entry.strip() and not entry.lstrip().startswith("#")]
        last = content[-1] if content else -1
        try:
            fields = [set(tomllib.loads(entry)) if entry.strip() else set() for entry in body[:last + 1]]
        except ValueError:
            fields = [{"?"}]
        if [field for field in fields if field] != [{"trust_level"}]:  # an empty table is not Codex's either
            problems[key] = f"its entry for {key} holds {'more than' if any(fields) else 'no'} trust_level"
            keep.append(line)
            index += 1
            continue
        tail = last + 1
        while tail < len(body) and not body[tail].strip():  # the blank lines after it go with it
            tail += 1
        if tail == len(body) and end == len(lines):  # the last table: the blank lines before it go instead
            while keep and not keep[-1].strip():
                keep.pop()
        keep.extend(body[tail:])
        removed.append(key)
        index = end
    return "".join(keep), removed, problems


def _codex_forget_once(path: Path, paths: list[str]) -> tuple[list[str], str] | None:
    """One read-modify-replace of Codex's config: (removed, why not), or None when Codex rewrote it meanwhile."""
    try:
        fd = os.open(path, os.O_RDONLY)
    except FileNotFoundError:
        return [], ""
    with os.fdopen(fd, "rb") as handle:  # one descriptor: the bytes read and the identity checked are the same file
        before = os.fstat(handle.fileno())
        raw = handle.read()
    try:
        text = raw.decode("utf-8")
        config = tomllib.loads(text)
    except ValueError:
        return [], "its config is not valid UTF-8 TOML"
    projects = config.get("projects")
    if not isinstance(projects, dict) or not any(path in projects for path in paths):
        return [], ""
    edited, removed, problems = _codex_forget_text(text, paths)
    for lane_path in paths:  # an inline or dotted entry is no table of its own: left, and said so
        if lane_path in projects and lane_path not in removed and lane_path not in problems:
            problems[lane_path] = f"its entry for {lane_path} is not a table of its own"
    problem = "; ".join(problems.values())
    if not removed:
        return [], problem
    # The edit must remove exactly those entries: everything else, comments aside, parses the same.
    try:
        same = tomllib.loads(edited) == _without_projects(config, removed)
    except ValueError:
        same = False
    if not same:
        return [], "removing its [projects] entries for the lane would change more of the config"
    return (removed, problem) if _replace_unchanged(path, before, edited.encode("utf-8")) else None


def codex_forget(paths: list[str]) -> tuple[list[str], str]:
    """Remove `paths` from Codex's [projects] here: (the ones removed, why one or all were skipped, or "").

    Only an entry that is a table of its own holding trust_level and nothing else (what Codex writes when its
    dialog is answered); every other line stays, comments included, and the result must parse as the config
    without those entries. As agy_forget: serialised, read again once when Codex wrote meanwhile, never raises."""
    path = codex_config_path()
    try:
        with settings_locked(name="codex-config") as held:
            if not held:
                return [], f"another close held the Codex config lock for over {AGY_LOCK_S:g} s"
            for _ in range(2):
                outcome = _codex_forget_once(path, paths)
                if outcome is not None:
                    return outcome
            return [], "Codex rewrote its config during the update, twice"
    except Exception as error:  # noqa: BLE001 - best effort after close: report it, never abort the close
        return [], f"{type(error).__name__}: {error}"


def codex_release(record: dict) -> str:
    """At close, after the lane's pane is gone: forget the trusted projects Codex saved while it ran here.

    Only when its start stopped on a dialog (the record's startup_dialog, set by start): Codex saves a trust only
    when its folder-trust dialog is answered, so a start the session's trust took through without one caused no
    saved trust, and one the user adds meanwhile (to the shared main checkout, say) stays. Then only the paths
    that had no [projects] entry at the lane's start (the record's codex_untrusted); a note for the close line,
    or "" when there was nothing to remove. Never raises."""
    listed = record.get("codex_untrusted")
    if (record.get("kind") != "codex" or record.get("startup_dialog") is not True or not isinstance(listed, list)
            or not listed):
        return ""
    paths = [path for path in listed if isinstance(path, str)]
    try:
        removed, problem = codex_forget(paths)
    except Exception as error:  # noqa: BLE001 - as codex_forget
        removed, problem = [], f"{type(error).__name__}: {error}"
    note = f"; Codex no longer trusts {', '.join(removed)}" if removed else ""
    if problem:
        left = [path for path in paths if path not in removed]
        note += (f"; Codex trust cleanup skipped ({problem}): remove the [projects] entries of {', '.join(left)} "
                 f"from {codex_config_path()} if Codex saved them")
    return note


# Both harnesses ----------------------------------------------------------------------------------------

SAVED_TRUST = ("agy", "codex")  # the harnesses a lane trusts for its session, whose saved trust close forgets


def untrusted(kind: str, cwd: str) -> list[str]:
    """What `kind`'s saved trust here lacks for a lane in `cwd` before it starts (the record's <kind>_untrusted)."""
    if kind == "agy":
        return agy_untrusted(cwd)
    return codex_untrusted(cwd) if kind == "codex" else []


def trust_release(record: dict) -> str:
    """At close: the record's harness forgets the trust it saved while the lane ran here; a note, never raises."""
    return codex_release(record) if record.get("kind") == "codex" else agy_release(record)
