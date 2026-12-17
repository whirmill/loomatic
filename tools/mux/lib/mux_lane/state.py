"""Lane state files: records, send markers, logs and result bookkeeping."""
from __future__ import annotations

import contextlib
import fcntl
import hashlib
import json
import os
import re
import subprocess
import sys
import threading
import time
import types
from collections.abc import Callable, Iterator
from pathlib import Path

import mux_shared
# The one implementation of atomic state files (mux_shared, shared with laneguard and mux_heavy, and with
# herdr-service through herdr_shared); the package's modules import them from here.
from mux_shared import read_json, replace_file, write_json

from . import ctx
from .config import LANE_NAME, LOCK_TIMEOUT_S, PRUNE_DAYS, PUT_MAX, PUT_NAME
from .errors import LaneError, StateLockBusy


# Where records_locked() and try_locked() log each hold (_trace_lock), "" for nowhere: a module constant only the test
# kit changes (mux_shared.constant), read at each hold.
LOCK_TRACE = ""


def lock_timeout() -> float:
    """Bounded wait (seconds) for the state directory lock (config.LOCK_TIMEOUT_S, 10), read at each call."""
    return mux_shared.constant("mux_lane.config.LOCK_TIMEOUT_S", LOCK_TIMEOUT_S)


def state_dir() -> Path:
    """This machine's lane state directory (mux_shared.lane_state_dir): records, markers, logs, lane directories."""
    return mux_shared.lane_state_dir()


# The delivery records and wait markers a forwarded command keeps in its scratch directory (ctx.OVERLAY): the
# caller's cursors, never this machine's own (forwarded.py).
OVERLAY_SUFFIXES = frozenset({".sent", ".events", ".seen", ".pid", ".replaced", ".watch", ".watch.replaced"})


def state_path(lane: str, suffix: str) -> Path:
    """The lane's file of this kind here: in its lane directory's metadata directory for a lane name and a kind the
    lane directory holds (mux_shared.LANE_FILES: its record, pointer, session, log, checkpoints and pid markers), else
    flat beside the lane directories; a forwarded command's delivery records and wait markers in its scratch
    directory (OVERLAY_SUFFIXES)."""
    if ctx.OVERLAY is not None and suffix in OVERLAY_SUFFIXES:
        return ctx.OVERLAY / (re.sub(r"[^A-Za-z0-9_.-]", "_", lane) + suffix)
    return mux_shared.lane_file(lane, suffix)


def lane_dir(lane: str) -> Path:
    """The lane's own directory in this machine's state directory: files `put` copies, --new-result files, and its
    metadata directory (mux_shared.LANE_META)."""
    return state_dir() / re.sub(r"[^A-Za-z0-9_.-]", "_", lane)


_LOCK = threading.local()  # this thread's depth in records_locked


@contextlib.contextmanager
def records_locked(timeout: float | None = None, *, create: bool = True) -> Iterator[None]:
    """Hold this machine's lock on the lane state directory (flock, released when the process exits).

    Use it for record updates, reservation/publication, removal and name-keyed release effects, and for
    numbering ledger events. Never hold it over a Herdr or SSH call. Re-entrant within a thread: a second
    flock on a new descriptor of the directory from the same process would block on the first (macOS and Linux).

    When `timeout` is given (seconds), polls non-blockingly until the lock is acquired or raises StateLockBusy
    past the bound (never blocking indefinitely). When `create` is False, never creates a missing state directory
    and raises FileNotFoundError if it is gone before or during acquisition.

    Set LOCK_TRACE=<path> (a test constant) to log one JSON line per hold (wait_s, hold_s, and timeout=True on timeout)
    for contention measurements; unset incurs no I/O.
    """
    if getattr(_LOCK, "depth", 0):
        _LOCK.depth += 1
        try:
            yield
        finally:
            _LOCK.depth -= 1
        return
    directory = state_dir()
    if create:
        directory.mkdir(parents=True, exist_ok=True)
    elif not directory.is_dir():
        raise FileNotFoundError(directory)
    trace = mux_shared.constant("mux_lane.state.LOCK_TRACE", LOCK_TRACE)
    asked = held = time.monotonic() if trace else 0.0
    timed_out = False
    fd = os.open(directory, os.O_RDONLY)
    try:
        if timeout is None:
            fcntl.flock(fd, fcntl.LOCK_EX)
        else:
            deadline = time.monotonic() + max(0.0, timeout)
            step = 0.005
            while True:
                try:
                    fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
                    break
                except BlockingIOError:
                    if not create and not directory.is_dir():
                        raise FileNotFoundError(directory) from None
                    left = deadline - time.monotonic()
                    if left <= 0:
                        timed_out = True
                        raise StateLockBusy(f"state lock busy after {timeout:g} s (not a lane result)") from None
                    time.sleep(min(step, left))
                    step = min(step * 1.5, 0.05)
        if not create:
            try:
                dir_stat = os.stat(directory)
                fd_stat = os.fstat(fd)
            except OSError:
                raise FileNotFoundError(directory) from None
            if (dir_stat.st_dev, dir_stat.st_ino) != (fd_stat.st_dev, fd_stat.st_ino):
                raise FileNotFoundError(directory)
        if trace:
            held = time.monotonic()
        _LOCK.depth = 1
        try:
            yield
        finally:
            _LOCK.depth = 0
            if trace:  # still held: the rows of acquired holds follow the lock's order
                _trace_lock(trace, held - asked, time.monotonic() - held, _caller_frame())
    finally:
        os.close(fd)
        if trace and timed_out:
            _trace_lock(trace, time.monotonic() - asked, 0.0, _caller_frame(), timed_out=True)


@contextlib.contextmanager
def try_locked(*, create: bool = True) -> Iterator[bool]:
    """Non-blocking acquisition of the lane state directory lock: yields True when held, False when busy.

    Re-entrant within a thread (yields True when already inside records_locked or try_locked). Used for
    best-effort pre-outcome saves so a busy lock never stalls wait/watch startup or progress. Set
    LOCK_TRACE=<path> (a test constant) to log acquired holds (wait_s=0.0, hold_s).
    """
    if getattr(_LOCK, "depth", 0):
        _LOCK.depth += 1
        try:
            yield True
        finally:
            _LOCK.depth -= 1
        return
    directory = state_dir()
    if create:
        directory.mkdir(parents=True, exist_ok=True)
    elif not directory.is_dir():
        yield False
        return
    trace = mux_shared.constant("mux_lane.state.LOCK_TRACE", LOCK_TRACE)
    held = 0.0
    try:
        fd = os.open(directory, os.O_RDONLY)
    except OSError:
        yield False
        return
    try:
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            yield False
            return
        if not create:
            try:
                dir_stat = os.stat(directory)
                fd_stat = os.fstat(fd)
            except OSError:
                yield False
                return
            if (dir_stat.st_dev, dir_stat.st_ino) != (fd_stat.st_dev, fd_stat.st_ino):
                yield False
                return
        if trace:
            held = time.monotonic()
        _LOCK.depth = 1
        try:
            yield True
        finally:
            _LOCK.depth = 0
            if trace:  # still held, as in records_locked
                _trace_lock(trace, 0.0, time.monotonic() - held, _caller_frame())
    finally:
        os.close(fd)


def _caller_frame() -> types.FrameType | None:
    """The `with records_locked()` (or `with try_locked()`) that ended, seen from the generator's own
    finally: this helper, the generator, contextlib's __exit__, then the caller."""
    try:
        return sys._getframe(3)
    except ValueError:
        return None


def _trace_lock(path: str, waited: float, held: float, frame: types.FrameType | None,
                *, timed_out: bool = False) -> None:
    """LOCK_TRACE=<path>: one JSON line per records_locked()/try_locked() hold (who, how long it
    waited and held the lock; plus timeout=True when a bounded wait expired). Only the program's name and
    subcommand are kept, never its arguments (a prompt, a path). The row of an acquired hold is written
    before the lock is released, so these rows are in the lock's order (a waiter's row never precedes
    the row of the hold it waited for). Never fatal; nothing at all when unset."""
    words = [Path(sys.argv[0]).name if sys.argv and sys.argv[0] else "python"]
    if len(sys.argv) > 1 and re.fullmatch(r"[a-z][a-z-]{0,31}", sys.argv[1]):
        words.append(sys.argv[1])
    where = f"{Path(frame.f_code.co_filename).stem}.{frame.f_code.co_name}:{frame.f_lineno}" if frame else "?"
    row: dict[str, object] = {"at": round(time.time(), 3), "pid": os.getpid(), "who": " ".join(words), "where": where,
                              "thread": threading.current_thread().name, "wait_s": round(waited, 4),
                              "hold_s": round(held, 4)}
    if timed_out:
        row["timeout"] = True
    with contextlib.suppress(OSError):
        fd = os.open(path, os.O_WRONLY | os.O_APPEND | os.O_CREAT, 0o600)
        try:
            os.write(fd, (json.dumps(row) + "\n").encode())
        finally:
            os.close(fd)


@contextlib.contextmanager
def lane_claim(lane: str) -> Iterator[bool]:
    """Nonblocking per-name start/close ownership; the kernel drops it even on SIGKILL.

    Keep lock inodes stable across generations, outside the flat prune. The record directory lock is
    only needed for each identity check and state change, not for the lifetime of this claim.
    """
    directory = state_dir() / ".claims"
    directory.mkdir(parents=True, exist_ok=True)
    fd = os.open(directory / state_path(lane, ".lock").name, os.O_WRONLY | os.O_CREAT, 0o644)
    try:
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            yield False
        else:
            yield True
    finally:
        os.close(fd)


@contextlib.contextmanager
def cwd_claim(cwd: str) -> Iterator[bool]:
    """Nonblocking per-worktree start ownership, as lane_claim is per name: one lock per canonical path
    (realpath), held by a writer's start from its one-writer check until its record names the cwd, so two starts
    of other names into one worktree (local, or forwarded here) cannot both pass the check."""
    directory = state_dir() / ".claims"
    directory.mkdir(parents=True, exist_ok=True)
    key = hashlib.sha256(os.path.realpath(cwd).encode()).hexdigest()[:32]
    fd = os.open(directory / f"cwd-{key}.lock", os.O_WRONLY | os.O_CREAT, 0o644)
    try:
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            yield False
        else:
            yield True
    finally:
        os.close(fd)


def start_record(lane: str) -> dict | None:
    """None means absent; an empty/unreadable start record still reserves the name."""
    try:
        data = json.loads(state_path(lane, ".lane").read_text())
    except FileNotFoundError:
        return None
    except (OSError, ValueError):
        return {}
    return data if isinstance(data, dict) else {}


def identity_fields(record: dict) -> dict:
    """Optional identity metadata, beyond pane_id (which is sent as --pane on the wire)."""
    return {key: record[key] for key in ("generation", "started") if key in record}


def same_identity(record: dict | None, expected: dict) -> bool:
    """Match the pane plus the strongest available identity; never downgrade either side."""
    if record is None or not isinstance(record.get("pane_id"), str) or not record["pane_id"]:
        return False
    if record["pane_id"] != expected.get("pane_id"):
        return False
    if "generation" in record or "generation" in expected:
        generation = record.get("generation")
        return isinstance(generation, str) and bool(generation) and generation == expected.get("generation")
    if "started" in record or "started" in expected:
        started = record.get("started")
        other = expected.get("started")
        return type(started) in (int, float) and type(other) in (int, float) and started == other
    return True  # oldest mirrors had only a pane ID


def update_record(path: Path, change: Callable[[dict], object], *, best_effort: bool = False,
                  timeout: float | None = None) -> dict | None:
    """Read-modify-write one JSON record under records_locked (or try_locked when best_effort=True): `change`
    edits the record in place, and returning False leaves the file as it is. Returns the record written, or
    None when the file is missing, unreadable, not a JSON object (an empty record of a start still running),
    left as it is, or skipped because best_effort found the lock busy. A failed write raises OSError and keeps
    the old record."""
    if best_effort:
        with try_locked() as locked:
            if not locked:
                return None
            data = read_json(path)
            if data is None or change(data) is False:
                return None
            write_json(path, data)
            return data
    with records_locked(timeout=timeout):
        data = read_json(path)
        if data is None or change(data) is False:
            return None
        write_json(path, data)
        return data


def notify(title: str, body: str) -> None:
    """A notification on this machine's multiplexer (Rex: OSC 9 on the caller's terminal); one that cannot be shown
    is no error."""
    from .api import notify_failure  # api imports this module
    with contextlib.suppress(OSError, subprocess.SubprocessError):
        notify_failure(title, body[:500], timeout=30)


def lane_records(suffix: str = ".lane") -> list[tuple[str, dict]]:
    """Every start record here (or every record of another kind: the pointers, ".forward"), each in its lane's
    directory: (lane, record). A flat record of the previous layout is never read (flat_records names it)."""
    return [(lane, data) for lane, path in mux_shared.lane_records(suffix) if (data := read_json(path)) is not None]


def flat_records() -> list[str]:
    """The flat start records and pointers of the previous layout still here (<lane>.lane, <lane>.forward): named by
    `status` and refused by `start`, never read."""
    return mux_shared.flat_records()


def flat_record_note(lane: str | None = None) -> str:
    """What to do about the flat records of the previous layout here (of `lane` only, when given); "" for none."""
    found = [name for name in flat_records() if lane is None or name.rsplit(".", 1)[0] == lane]
    if not found:
        return ""
    return (f"{', '.join(found)} in {state_dir()}: a lane record of the previous layout (before one directory per lane), "
            "never read by this version: close that lane with the previous version, or remove the file")


USAGE_LOG = "events.jsonl"  # this machine's usage log (usage.py), and its rotation (events.jsonl.1)
USAGE_FILES = frozenset({USAGE_LOG, f"{USAGE_LOG}.1", f".{USAGE_LOG}.lock"})  # the log, its rotation, its lock


def prune_state(days: float = PRUNE_DAYS) -> int:
    """Remove state files of released lanes (no start record, no pointer to another machine) not touched for `days`.

    Flat files only, never a lane directory (`lane prune` removes those), never the release
    evidence (<lane>.released) of a lane directory still there: prune needs it, and never the usage log, its rotation
    or its rotation lock (USAGE_FILES)."""
    directory = state_dir()
    cutoff = time.time() - days * 86_400
    removed = 0
    with contextlib.suppress(OSError):
        for path in directory.iterdir():
            base = path.name.lstrip(".").split(".", 1)[0]
            if path.suffix in (".lane", ".forward") or not path.is_file() or path.name in USAGE_FILES:
                continue
            if path.name.endswith(".released") and os.path.lexists(directory / path.name.removesuffix(".released")):
                continue
            if not path.name.startswith(".") and (state_path(base, ".lane").exists()
                                                  or state_path(base, ".forward").exists()):
                continue
            with contextlib.suppress(OSError):
                if path.stat().st_mtime < cutoff:
                    path.unlink()
                    removed += 1
    return removed


def log(path: Path, message: str) -> None:
    """Append to a lane log; a log that cannot be written never stops a wait."""
    with contextlib.suppress(OSError):
        path.parent.mkdir(parents=True, exist_ok=True)
        with path.open("a") as handle:
            handle.write(f"{time.strftime('%Y-%m-%d %H:%M:%S')} {message}\n")


def digest(path: Path) -> str | None:
    try:
        return hashlib.sha256(path.read_bytes()).hexdigest()
    except OSError:
        return None


def sent_marker(lane: str) -> dict:
    """The last `send`: its time and, when it named a result file, that file's content digest then."""
    try:
        raw = state_path(lane, ".sent").read_text()
    except OSError:
        return {"time": 0.0}
    try:
        marker = json.loads(raw)
    except ValueError:
        marker = None
    if isinstance(marker, dict):
        return marker
    with contextlib.suppress(ValueError):  # a bare timestamp, written before digests
        return {"time": float(raw)}
    return {"time": 0.0}


def mark_seen(lane: str, path: Path) -> None:
    """Record that a wait delivered this result (its digest, in <lane>.seen on the result file's
    machine): laneguard there never announces it as unread, even when the wait is gone by the
    time its hook looks."""
    if (found := digest(path)) is not None:
        with contextlib.suppress(OSError):
            replace_file(state_path(lane, ".seen"), found)


def lane_record(lane: str) -> dict:
    """The lane's start record here; {} without one (a lane on another machine has a pointer here instead)."""
    return read_json(state_path(lane, ".lane")) or {}


def use_lane_record(lane: str) -> dict:
    """Work on the lane's multiplexer, as its start record names it; return the record."""
    record = read_json(state_path(lane, ".lane")) or {}
    use_record(record)
    return record


def use_record(record: dict) -> None:
    """Work on the multiplexer a start record names (ctx.BACKEND); {} for the launcher's."""
    ctx.BACKEND = (record.get("backend") or "herdr") if record else None  # its multiplexer (backend.py)


def rearm_command(lane: str, until_file: Path | None) -> str:
    return f"{ctx.TOOL} wait {lane}" + (f" --until-file {until_file}" if until_file else "")


def save_checkpoints(lane: str, spec: dict | None) -> None:
    """Keep the checkpoint baseline in the send marker, so a re-armed wait counts only later ones.

    Best-effort pre-outcome save (try_locked): never blocks a wait or watch when the state lock is busy; a
    `send` meanwhile keeps its new marker."""
    with contextlib.suppress(OSError):
        current = sent_marker(lane)
        if (current.get("checkpoints") == spec) if spec else ("checkpoints" not in current):
            return
        with try_locked() as locked:
            if not locked:
                return
            marker = sent_marker(lane)
            if spec:
                marker["checkpoints"] = spec
            else:
                marker.pop("checkpoints", None)
            write_json(state_path(lane, ".sent"), marker)


def last_line(path: Path) -> str:
    try:
        lines = path.read_text(errors="replace").splitlines()
    except OSError:
        return ""
    return next((line.strip() for line in reversed(lines) if line.strip()), "")


def put_local(lane: str, name: str, data: bytes) -> tuple[Path, bool]:
    """Write `data` as <lane dir>/<name> on this machine (atomically): (its path, whether it replaced one)."""
    if not LANE_NAME.fullmatch(lane):
        raise LaneError(f"put needs a lane name ({LANE_NAME.pattern}), not {lane!r}")
    if not PUT_NAME.fullmatch(name):
        raise LaneError(f"put: the file name {name!r} must match {PUT_NAME.pattern} (no directories)")
    if len(data) > PUT_MAX:
        raise LaneError(f"put: {len(data)} bytes is above the {PUT_MAX}-byte bound")
    directory = lane_dir(lane)
    directory.mkdir(parents=True, exist_ok=True)
    target = directory / name
    replaced = target.exists()
    replace_file(target, data)
    return target, replaced


def recorded_result_file(lane: str) -> Path | None:
    """The result file the lane's last --until-file named, from its start record."""
    with contextlib.suppress(OSError, ValueError, TypeError, AttributeError):
        named = json.loads(state_path(lane, ".lane").read_text()).get("result_file")
        return Path(named) if named else None
    return None


def known_result_file(lane: str, marker: dict) -> Path | None:
    """The lane's result file as recorded here: its start record's, else the one its delivery or its send named
    (a bare agent, such as Pi's lane_wait without `start`, has no start record)."""
    if recorded := recorded_result_file(lane):
        return recorded
    delivered = marker.get("delivered") if isinstance(marker.get("delivered"), dict) else {}
    named = next((value for value in (delivered.get("file"), marker.get("file")) if isinstance(value, str) and value),
                 None)
    return Path(named) if named else None


def remember_result_file(lane: str, path: Path) -> None:
    """Note the lane's result file in its start record, for `status` (best-effort: never blocks on busy lock)."""
    with contextlib.suppress(OSError):
        update_record(state_path(lane, ".lane"), lambda data: data.update(result_file=str(path)), best_effort=True)
