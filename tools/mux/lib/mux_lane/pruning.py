"""`lane prune` (and `prune --dry-run`, the read-only listing): this machine's lane directories and their removal.

A lane directory (<state dir>/<lane>/: put files, briefs, --new-result files) is never removed by `start`
or `close`. `prune` removes one only with positive release evidence: <lane>.released, written under the
records lock when a generation-stamped lane was released by `close` here (a lane another machine forwarded
here is closed here too), naming this machine (machine null). Everything else is listed and
kept: a live start record or pointer (an empty reservation too), a name reused since, a wait armed on the
name, a path another record, marker or live wait names inside the directory, a file newer than --days or
written after the release, a symlinked directory, legacy directories without evidence.

Collecting flat state (`survey()`, `holds()`, `judge()`), the recursive scan, and the delete run
outside the records lock. Only `remove_all()` takes the records lock — once per run to recheck every
prunable candidate against fresh state (using a `(st_dev, st_ino, st_mtime_ns, st_size)` stat cache
plus fresh `alive()` checks) and rename surviving candidates to hidden quarantine names beside them;
each quarantined directory is then rescanned outside the lock (a `put` that landed meanwhile moves it
back under a brief lock) before any deletion runs. Symlinks are never followed: the walk uses lstat
and removes a link, not its target.
"""
from __future__ import annotations

import argparse
import contextlib
import json
import math
import os
import secrets
import shutil
import stat
import time
from collections.abc import Iterator
from dataclasses import asdict, dataclass, field
from pathlib import Path

import mux_shared

from .assignments import WAIT_PREFIX, WATCH_PREFIX
from .config import LANE_NAME
from .state import read_json, records_locked, state_dir, state_path

META = mux_shared.LANE_META  # a lane's metadata directory: the engine's files, never the lane's own content

QUARANTINE = ".prune-"  # <state dir>/.prune-<lane>-<token>: a directory being removed
PID_SUFFIXES = (".pid", ".watch", ".remote-pid")  # a wait (or one forwarded here) armed on the lane
# Records that may name paths inside a lane dir; a flat .sent is a send marker a lane engine before #234 B5 left: never
# written now, still a hold (prune keeps what it names) until the prune evidence retires (D2).
REF_SUFFIXES = (".lane", ".forward", ".sent")
StatKey = tuple[int, int, int, int]  # (st_dev, st_ino, st_mtime_ns, st_size)


@dataclass
class Entry:
    """One top-level directory of the state directory, as prune judges it."""
    name: str
    path: str
    state: str  # active, released, legacy, symlink, other, quarantine
    prunable: bool = False
    reason: str = ""
    size: int | None = None
    newest: float | None = None
    generation: str | None = None
    released_at: float | None = None


def evidence(name: str) -> tuple[dict | None, str]:
    """The lane's release evidence here, or None and why it is not (still a regular file read, no link)."""
    path = state_path(name, ".released")
    try:
        info = path.lstat()
    except FileNotFoundError:
        return None, "no release evidence (legacy): inventory only"
    except OSError as error:
        return None, f"release evidence unreadable ({error}): inventory only"
    if not stat.S_ISREG(info.st_mode):
        return None, "release evidence is not a regular file: inventory only"
    data = read_json(path)
    if (data is None or type(data.get("v")) is not int or data["v"] != 1 or data.get("lane") != name
            or not isinstance(data.get("generation"), str) or not data["generation"]
            or type(data.get("released_at")) not in (int, float) or not math.isfinite(data["released_at"])
            or "machine" not in data):
        return None, "release evidence unreadable or not this lane's: inventory only"
    if data["released_at"] > time.time():
        return None, "release evidence is dated in the future: inventory only"
    if data["machine"] is not None:
        return None, (f"release evidence is for the lane on {data['machine']}, whose directory is there: "
                      "inventory only")
    return data, ""


def path_strings(value: object) -> Iterator[str]:
    """Every absolute (or ~/) path string in a JSON value."""
    if isinstance(value, str):
        if value.startswith(("/", "~/")):
            yield value
    elif isinstance(value, dict):
        for item in value.values():
            yield from path_strings(item)
    elif isinstance(value, list):
        for item in value:
            yield from path_strings(item)


class PathResolver:
    """Prefix-memoised realpath and state-directory containment check for one prune run.

    Assumption: the prefix memo is reused across survey() and remove_all() within a single run, so
    symlinks created mid-run are not seen. No lane code creates symlinks into the state directory.
    """

    _OTHER = 0
    _MISSING = 1
    _LINK = 2

    def __init__(self, directory: Path) -> None:
        raw_dir = os.fspath(directory)
        self.base_norm = os.path.normpath(raw_dir)
        try:
            self.base_real = os.path.realpath(raw_dir)
        except (OSError, ValueError):
            self.base_real = self.base_norm
        self._norm_prefix = self.base_norm.rstrip(os.sep) + os.sep
        self._real_prefix = self.base_real.rstrip(os.sep) + os.sep
        self._prefixes = ((self._norm_prefix,) if self._norm_prefix == self._real_prefix
                          else (self._norm_prefix, self._real_prefix))
        self._lstat_cache: dict[str, tuple[int, str | None]] = {}
        self._link_cache: dict[str, tuple[str, int]] = {}
        self._realpath_cache: dict[str, str] = {}

    def _lstat(self, path: str) -> tuple[int, str | None]:
        cached = self._lstat_cache.get(path)
        if cached is not None:
            return cached
        try:
            info = os.lstat(path)
        except (OSError, ValueError):
            result: tuple[int, str | None] = (self._MISSING, None)
        else:
            if stat.S_ISLNK(info.st_mode):
                try:
                    target = os.readlink(path)
                except OSError:
                    result = (self._OTHER, None)
                else:
                    result = (self._LINK, target)
            else:
                result = (self._OTHER, None)
        self._lstat_cache[path] = result
        return result

    def _joinrealpath(
        self,
        base: str,
        rest: str,
        seen: dict[str, tuple[str, int] | None],
        missing_depth: int = 0,
    ) -> tuple[str, bool, int]:
        if rest.startswith(os.sep):
            base = os.sep
            missing_depth = 0
            rest = rest.lstrip(os.sep)
        path = base
        ok = True
        for name in rest.split(os.sep):
            if not name or name == ".":
                continue
            if name == "..":
                if path != os.sep:
                    path = os.path.dirname(path)
                    if missing_depth > 0:
                        missing_depth -= 1
                continue
            newpath = os.sep + name if path == os.sep else path + os.sep + name
            if missing_depth > 0:
                path = newpath
                missing_depth += 1
                continue
            kind, target = self._lstat(newpath)
            if kind == self._OTHER:
                path = newpath
                continue
            if kind == self._MISSING:
                path = newpath
                missing_depth = 1
                continue
            assert target is not None
            if (resolved_link := self._link_cache.get(newpath)) is not None:
                path, missing_depth = resolved_link
                continue
            if newpath in seen:
                entry = seen[newpath]
                if entry is not None:
                    path, missing_depth = entry
                    continue
                path = newpath
                missing_depth = 1
                ok = False
                continue
            seen[newpath] = None
            target_path, target_ok, target_missing = self._joinrealpath(path, target, seen, 0)
            if not target_ok:
                ok = False
                path = newpath
                missing_depth = 1
                continue
            seen[newpath] = (target_path, target_missing)
            self._link_cache[newpath] = (target_path, target_missing)
            path = target_path
            missing_depth = target_missing
        return path, ok, missing_depth

    def realpath(self, raw: str) -> str:
        """Component-wise prefix-memoised realpath matching os.path.realpath(..., strict=False).
        Each distinct prefix is lstat'ed at most once; ENOENT is cached and remaining components
        are appended lexically. The final component is resolved so symlink refs still count."""
        cached = self._realpath_cache.get(raw)
        if cached is not None:
            return cached
        resolved, ok, _ = self._joinrealpath(os.sep, raw, {})
        if ok:
            self._realpath_cache[raw] = resolved
        return resolved

    @staticmethod
    def _lane_under(path: str, prefix: str) -> str | None:
        if not path.startswith(prefix):
            return None
        first = path[len(prefix):].partition(os.sep)[0]
        return first if first and first not in (".", "..") else None

    def lanes_for(self, reference: str) -> tuple[str, ...]:
        """Target lane name(s) under state_dir that `reference` names (lexically or once resolved)."""
        raw = os.path.expanduser(reference)
        if not os.path.isabs(raw):
            return ()
        hits: list[str] = []
        norm = os.path.normpath(raw)
        for prefix in self._prefixes:
            if (lane := self._lane_under(norm, prefix)) and lane not in hits:
                hits.append(lane)
        with contextlib.suppress(OSError, ValueError):
            resolved = self.realpath(raw)
            for prefix in self._prefixes:
                if (lane := self._lane_under(resolved, prefix)) and lane not in hits:
                    hits.append(lane)
        return tuple(hits)

    def inside(self, reference: str, directory: Path) -> bool:
        """Whether `reference` names `directory` or something inside it, lexically or once resolved."""
        raw = os.path.expanduser(reference)
        if not os.path.isabs(raw):
            return False
        norm = os.path.normpath(raw)
        dir_norm = os.path.normpath(os.fspath(directory))
        if norm == dir_norm or norm.startswith(dir_norm.rstrip(os.sep) + os.sep):
            return True
        with contextlib.suppress(OSError, ValueError):
            dir_real = self.realpath(os.path.abspath(os.fspath(directory)))
            if norm == dir_real or norm.startswith(dir_real.rstrip(os.sep) + os.sep):
                return True
            resolved = self.realpath(raw)
            return resolved == dir_real or resolved.startswith(dir_real.rstrip(os.sep) + os.sep)
        return False


def inside(reference: str, directory: Path, resolver: PathResolver | None = None) -> bool:
    """Whether a path names the directory or something in it, lexically or once resolved."""
    if resolver is not None:
        return resolver.inside(reference, directory)
    return PathResolver(directory.parent).inside(reference, directory)


def alive(pid: object) -> bool:
    """A process with this pid exists (a reused pid counts too: kept rather than deleted)."""
    if type(pid) is not int or pid <= 0:
        return False
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    except OSError:
        return True
    return True


@dataclass
class Holds:
    """What protects a directory beyond its own records: live waits and cross-lane path references."""
    waited: dict[str, str] = field(default_factory=dict)  # lane -> its live pid file
    by_lane: dict[str, tuple[str, str]] = field(default_factory=dict)  # target lane -> (source, ref)


@dataclass
class HoldsCache:
    """Per-run stat cache for flat reference files (.lane, .forward, .sent).

    Maps filename -> ((st_dev, st_ino, st_mtime_ns, st_size), [(target_lane, ref), ...]) for
    cross-lane references only. Atomic writes (write_json -> mkstemp + os.replace) allocate a new
    st_ino, so unchanged stat keys cannot miss a concurrent rewrite.
    """
    files: dict[str, tuple[StatKey, list[tuple[str, str]]]] = field(default_factory=dict)


def holds(cache: HoldsCache | None = None, resolver: PathResolver | None = None) -> Holds:
    """Read the records and markers only (no records lock; also called under records_locked in remove_all): each lane
    directory's start record and pointer (.meta/lane.json, .meta/forward.json) and the pid files of live waits (its
    .meta/pid, watch, remote-pid and the callers' wait-*.pid and watch-*.pid markers), and the flat send markers a
    lane engine before #234 B5 left (.sent); an unreadable file names nothing. Indexes cross-lane references only
    (never self-references)."""
    found = Holds()
    directory = state_dir()
    if resolver is None:
        resolver = PathResolver(directory)
    entries: list[tuple[str, str, str, Path]] = []  # (its name under the state directory, lane, kind, path)
    with contextlib.suppress(OSError):
        with os.scandir(directory) as listing:
            for item in listing:
                filename = item.name
                if filename.startswith("."):
                    continue
                if LANE_NAME.fullmatch(filename):  # a lane directory: its records and markers in its .meta
                    if not item.is_dir(follow_symlinks=False):  # a symlink (or a file) of a lane's name: never followed
                        continue
                    for suffix in (*REF_SUFFIXES, *PID_SUFFIXES):
                        if suffix in mux_shared.LANE_FILES:
                            path = state_path(filename, suffix)
                            entries.append((f"{filename}/{META}/{path.name}", filename, suffix, path))
                    with contextlib.suppress(OSError):
                        for path in Path(item.path, META).glob("*.pid"):
                            if path.name.startswith((WAIT_PREFIX, WATCH_PREFIX)):
                                entries.append((f"{filename}/{META}/{path.name}", filename, ".pid", path))
                    continue
                name, dot, suffix = filename.partition(".")
                if not dot:
                    continue
                suffix = dot + suffix
                if (suffix in PID_SUFFIXES or suffix in REF_SUFFIXES) and not (
                        suffix in mux_shared.LANE_FILES and LANE_NAME.fullmatch(name)):  # a lane's: in its directory
                    entries.append((filename, name, suffix, Path(item.path)))
    entries.sort(key=lambda row: row[0])
    for filename, name, suffix, path in entries:
        try:
            meta = path.stat()
        except OSError:
            continue
        if not stat.S_ISREG(meta.st_mode):
            continue
        if suffix in PID_SUFFIXES:
            data = read_json(path)
            with contextlib.suppress(OSError, ValueError):
                data = data or {"pid": int(path.read_text().strip())}  # a bare pid, before records
            if data and alive(data.get("pid")):
                found.waited.setdefault(str(data.get("lane") or name), filename)
                for ref in path_strings(data):
                    for target_lane in resolver.lanes_for(ref):
                        if target_lane != name:
                            found.by_lane.setdefault(target_lane, (filename, ref))
        else:
            key: StatKey = (meta.st_dev, meta.st_ino, meta.st_mtime_ns, meta.st_size)
            cached = cache.files.get(filename) if cache is not None else None
            if cached is not None and cached[0] == key:
                targets = cached[1]
            else:
                targets = []
                if (data := read_json(path)) is not None:
                    for ref in path_strings(data):
                        for target_lane in resolver.lanes_for(ref):
                            if target_lane != name:
                                targets.append((target_lane, ref))
                if cache is not None:
                    cache.files[filename] = (key, targets)
            for target_lane, ref in targets:
                found.by_lane.setdefault(target_lane, (filename, ref))
    return found


def legacy_starts(name: str) -> list[dict]:
    """The `start` rows of the lane's flat event log here (<lane>.events), which a lane engine before #234 B5 wrote:
    read, never written (a hold until the prune evidence retires, D2)."""
    rows = []
    with contextlib.suppress(OSError):
        for line in state_path(name, ".events").read_text(encoding="utf-8", errors="replace").splitlines():
            with contextlib.suppress(ValueError):
                if isinstance(row := json.loads(line), dict) and row.get("ev") == "start":
                    rows.append(row)
    return rows


def reused(name: str, proof: dict) -> str:
    """Why the name was used again since its release, from its legacy event log here ("" when it was not; a later
    start keeps a start record, and a later close writes new release evidence)."""
    starts = legacy_starts(name)
    if not starts:
        return ""
    last = starts[-1]
    generation, when = last.get("generation"), last.get("t")
    # The generation decides when the start names one: its event time is rounded and the clock may
    # step. Only a start without a generation falls back to its time.
    if isinstance(generation, str) and generation:
        later = generation != proof["generation"]
    else:
        later = type(when) in (int, float) and when > proof["released_at"]
    return f"name reused since its release (a later start, generation {last.get('generation') or '?'})" if later else ""


def judge(name: str, path: Path, found: Holds) -> Entry:
    """A directory's verdict from flat state only (no records lock); the scan comes later."""
    entry = Entry(name=name, path=str(path), state="other")
    try:
        info = path.lstat()
    except OSError as error:
        entry.reason = f"cannot read it ({error})"
        return entry
    if stat.S_ISLNK(info.st_mode):
        entry.state, entry.reason = "symlink", "a symlink: never followed or removed"
        return entry
    if not stat.S_ISDIR(info.st_mode):  # replaced by a file since the listing: nothing to prune
        entry.reason = "not a directory"
        return entry
    if not LANE_NAME.fullmatch(name):
        entry.reason = "not a lane name"
        return entry
    for suffix, what in ((".lane", "start record"), (".forward", "pointer to another machine")):
        record = state_path(name, suffix)
        if os.path.lexists(record):  # an empty O_EXCL reservation counts: existence, not JSON
            entry.state = "active"
            shown = os.path.relpath(record, state_dir())
            entry.reason = (f"a {what} ({shown}): the lane is live" if read_json(record) is not None
                            else f"an empty or unreadable {what} ({shown}): a start may be running")
            return entry
    proof, why = evidence(name)
    if proof is None:
        entry.state, entry.reason = "legacy", why
        return entry
    entry.state = "released"
    entry.generation, entry.released_at = proof["generation"], float(proof["released_at"])
    if name in found.waited:
        entry.reason = f"a wait is armed on it ({found.waited[name]})"
        return entry
    if hit := found.by_lane.get(name):
        source, ref = hit
        entry.reason = f"{source} names {ref}"
        return entry
    if why := reused(name, proof):
        entry.reason = why
    return entry


def survey(cache: HoldsCache | None = None, resolver: PathResolver | None = None) -> list[Entry]:
    """Every top-level directory (and symlink) of the state directory, judged without holding
    records_locked; no recursion. Quarantine leftovers of an interrupted prune are listed, never removed."""
    directory = state_dir()
    if not directory.is_dir():
        return []
    if resolver is None:
        resolver = PathResolver(directory)
    found = holds(cache=cache, resolver=resolver)
    rows: list[Entry] = []
    with contextlib.suppress(OSError):
        for path in sorted(directory.iterdir()):
            if path.name.startswith(QUARANTINE):
                rows.append(Entry(name=path.name, path=str(path), state="quarantine",
                                  reason="left by an interrupted prune: check it, then remove it by hand"))
            elif not path.name.startswith(".") and (path.is_symlink() or path.is_dir()):
                rows.append(judge(path.name, path, found))
    return rows


@dataclass
class Scan:
    size: int = 0
    newest: float = 0.0
    fresh: str = ""  # why a file blocks removal: newer than the cutoff or written after the release
    error: str = ""


def scan(root: Path, cutoff: float, released_at: float, *, full: bool = False) -> Scan:
    """Walk the directory without following symlinks (lstat only: no file is opened or changed).
    `full` (kept for scripts/test_lane_prune.py: no command sizes a whole tree since #138): size the whole
    tree; else stop at the first file that blocks removal. The lane's metadata directory (META: its record, log and
    markers, which its close and later commands on the name still write) is sized, never judged fresh: a live wait
    there holds the directory through holds()."""
    result = Scan()
    engine = str(root / META)
    stack = [root]
    while stack:
        current = stack.pop()
        try:
            info = current.lstat()
            if stat.S_ISDIR(info.st_mode):
                with os.scandir(current) as listing:
                    entries = list(listing)
            else:
                entries = []
        except OSError as error:
            result.error = result.error or f"cannot read {current.relative_to(root.parent)} ({error.strerror})"
            if not full:
                return result
            continue
        rows: list[tuple[str, os.stat_result]] = [(str(current), info)]  # the directory itself: stated once
        for item in entries:
            try:
                meta = item.stat(follow_symlinks=False)
            except OSError as error:
                result.error = result.error or f"cannot read {os.path.relpath(item.path, root.parent)} ({error.strerror})"
                if not full:
                    return result
                continue
            if stat.S_ISDIR(meta.st_mode):
                stack.append(Path(item.path))  # counted when its own turn comes
            else:
                rows.append((item.path, meta))
        for raw, meta in rows:
            result.size += getattr(meta, "st_blocks", 0) * 512 or meta.st_size
            if raw == engine or raw.startswith(engine + os.sep):
                continue  # sized, never fresh nor the newest of the lane's own files
            result.newest = max(result.newest, meta.st_mtime)
            if not result.fresh and (meta.st_mtime >= cutoff or meta.st_mtime > released_at):
                where = os.path.relpath(raw, root.parent)
                when = time.strftime("%Y-%m-%d %H:%M", time.localtime(meta.st_mtime))
                result.fresh = (f"{where} was written after its release ({when})" if meta.st_mtime > released_at
                                else f"{where} is newer than the cutoff ({when})")
                if not full:
                    return result
    return result


def judge_scan(entry: Entry, cutoff: float, *, days: float) -> None:
    """Size a candidate and complete its verdict with its scan, outside the lock: up to the first
    file that blocks removal."""
    path = Path(entry.path)
    candidate = entry.state == "released" and not entry.reason
    if not candidate or path.is_symlink() or not path.is_dir():
        return
    found = scan(path, cutoff, entry.released_at if entry.released_at is not None else float("inf"))
    complete = not (found.fresh or found.error)
    entry.size, entry.newest = (found.size, found.newest or None) if complete else (None, None)
    if found.error:
        entry.reason = found.error
    elif found.fresh:
        entry.reason = found.fresh
    else:
        entry.prunable = True
        when = time.strftime("%Y-%m-%d", time.localtime(entry.released_at or 0))
        entry.reason = f"released {when} (generation {entry.generation}), nothing newer than {days:g} days"


def recheck(entry: Entry, found: Holds | None = None) -> str:
    """Under records_locked, just before the rename: the same verdict from flat state ("" when still
    prunable), the same evidence (generation and time) and still a real directory."""
    current = judge(entry.name, Path(entry.path), found if found is not None else holds())
    if current.state != "released":
        return current.reason or f"now {current.state}"
    if current.reason:
        return current.reason
    if (current.generation, current.released_at) != (entry.generation, entry.released_at):
        return "its release evidence changed meanwhile"
    return ""


def make_writable(root: Path) -> None:
    """Give every real directory of the tree owner rwx, so read-only ones can be emptied (links untouched)."""
    stack = [root]
    while stack:
        current = stack.pop()
        with contextlib.suppress(OSError):
            mode = current.lstat().st_mode
            if not stat.S_ISDIR(mode):
                continue
            if mode & stat.S_IRWXU != stat.S_IRWXU:
                os.chmod(current, stat.S_IMODE(mode) | stat.S_IRWXU)
            with os.scandir(current) as listing:
                stack += [Path(item.path) for item in listing if item.is_dir(follow_symlinks=False)]


def quarantine(entry: Entry) -> Path:
    """Rename the directory to a hidden name beside it (same parent: its mtime is unchanged)."""
    target = Path(entry.path).parent / f"{QUARANTINE}{entry.name}-{secrets.token_hex(4)}"
    os.rename(entry.path, target)
    return target


@dataclass
class RemoveStats:
    """Outcome and records-lock hold timings of a batched remove_all() run."""
    outcomes: dict[str, tuple[bool, str]] = field(default_factory=dict)  # lane -> (removed, message)
    lock_ms: float = 0.0  # total milliseconds spent holding records_locked()
    max_lock_ms: float = 0.0  # longest single records_locked() hold in milliseconds


def remove_all(
    entries: list[Entry],
    cutoff: float,
    *,
    cache: HoldsCache | None = None,
    resolver: PathResolver | None = None,
) -> RemoveStats:
    """Remove every prunable directory in `entries`: one locked pass to recheck (with the stat cache
    and fresh alive() checks) and rename to quarantine, then rescan and immediate restore before any
    deletion runs, all outside the lock (brief lock only on a rare restore)."""
    stats = RemoveStats()
    candidates = [entry for entry in entries if entry.prunable]
    if not candidates:
        return stats
    if resolver is None:
        resolver = PathResolver(state_dir())
    quarantined: list[tuple[Entry, Path]] = []
    with records_locked():
        t0 = time.monotonic()
        try:
            fresh = holds(cache=cache, resolver=resolver)
            for entry in candidates:
                if why := recheck(entry, fresh):
                    stats.outcomes[entry.name] = (False, f"kept: {why}")
                    continue
                try:
                    moved = quarantine(entry)
                except OSError as error:
                    stats.outcomes[entry.name] = (False, f"kept: cannot rename it ({error.strerror})")
                    continue
                quarantined.append((entry, moved))
        finally:
            held_ms = (time.monotonic() - t0) * 1000.0
    stats.lock_ms += held_ms
    stats.max_lock_ms = max(stats.max_lock_ms, held_ms)

    ready_to_delete: list[tuple[Entry, Path]] = []
    for entry, moved in quarantined:
        found = scan(moved, cutoff, entry.released_at if entry.released_at is not None else float("inf"))
        if found.fresh or found.error:
            why = (found.fresh or found.error).replace(moved.name, entry.name, 1)
            with records_locked():
                t1 = time.monotonic()
                try:
                    if os.path.lexists(entry.path):
                        outcome: tuple[bool, str] = (
                            False,
                            f"kept in {moved}: {why}, and {entry.name} was created again meanwhile",
                        )
                    else:
                        try:
                            os.rename(moved, entry.path)
                        except OSError as error:
                            outcome = (False, f"kept in {moved}: {why}; cannot move it back ({error.strerror})")
                        else:
                            outcome = (False, f"kept: {why}")
                finally:
                    restore_ms = (time.monotonic() - t1) * 1000.0
            stats.lock_ms += restore_ms
            stats.max_lock_ms = max(stats.max_lock_ms, restore_ms)
            stats.outcomes[entry.name] = outcome
        else:
            ready_to_delete.append((entry, moved))

    for entry, moved in ready_to_delete:
        make_writable(moved)
        try:
            shutil.rmtree(moved)
        except OSError as error:
            stats.outcomes[entry.name] = (False, f"partly removed, the rest is in {moved} ({error})")
        else:
            stats.outcomes[entry.name] = (True, "removed")
    return stats


def remove(entry: Entry, cutoff: float) -> tuple[bool, str]:
    """Remove one prunable directory: thin wrapper over remove_all()."""
    was_prunable = entry.prunable
    entry.prunable = True
    try:
        stats = remove_all([entry], cutoff)
    finally:
        entry.prunable = was_prunable
    return stats.outcomes[entry.name]


def human(size: int | None) -> str:
    if size is None:
        return "-"
    value = float(size)
    for unit in ("B", "KB", "MB", "GB"):
        if value < 1024 or unit == "GB":
            return f"{value:.0f} {unit}" if unit == "B" else f"{value:.1f} {unit}"
        value /= 1024
    return f"{value:.1f} GB"


def report(entries: list[Entry], days: float, as_json: bool, verb: str) -> None:
    """Every directory with its state and verdict; only a candidate is sized."""
    prunable = [entry for entry in entries if entry.prunable]
    if as_json:
        print(json.dumps({"state_dir": str(state_dir()), "days": days, "dirs": [asdict(entry) for entry in entries],
                          "prunable": sum(entry.size or 0 for entry in prunable)}, indent=2))
        return
    if not entries:
        print(f"no lane directories in {state_dir()}")
        return
    width = max(len(entry.name) for entry in entries)
    for entry in entries:
        verdict = f"{verb}: " if entry.prunable else "kept: "
        print(f"{entry.name:<{width}}  {entry.state:<10} {human(entry.size):>9}  {verdict}{entry.reason}")
    print(f"{len(entries)} director{'y' if len(entries) == 1 else 'ies'} in {state_dir()}"
          + f"; {verb}: {len(prunable)}, {human(sum(entry.size or 0 for entry in prunable))}"
          + f" (released with evidence, nothing newer than {days:g} days)")


def prune_main(args: argparse.Namespace) -> int:
    """`lane prune`: remove released lane directories; --dry-run lists what it would remove."""
    cutoff = time.time() - args.days * 86_400
    cache = HoldsCache()
    resolver = PathResolver(state_dir())
    entries = survey(cache=cache, resolver=resolver)
    for entry in entries:
        judge_scan(entry, cutoff, days=args.days)
    if args.dry_run:
        report(entries, args.days, args.json, "would remove")
        return 0
    stats = remove_all(entries, cutoff, cache=cache, resolver=resolver)
    failed = 0
    for entry in entries:
        if entry.name not in stats.outcomes:
            continue
        removed, message = stats.outcomes[entry.name]
        entry.prunable = removed
        if not removed:
            entry.reason = message.removeprefix("kept: ")
        failed |= not removed and message.startswith(("partly", "kept in"))
    report(entries, args.days, args.json, "removed")
    return 1 if failed else 0
