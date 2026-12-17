"""The archive of closed lanes, and `lane prune` (with `--dry-run`): this machine's archived lane directories.

`close` moves the lane's directory (<state dir>/<lane>/: the files `put` copied, its --new-result files and its .meta:
the start record, log, checkpoints, assignment record and cursors) to the archive, ARCHIVE/<lane>-<generation>/, under
the records lock and the lane's claim (which lives in .claims/, outside the directory). The archive keeps the lane's
files for reading; a start of the same name gets a fresh directory. Its own mtime is the time it was archived.

Then close removes, synchronously, at most PRUNE_AT_CLOSE archives older than LANE_PRUNE_DAYS, and starts no other one
past PRUNE_BOUND_S. `lane prune [--days N]` removes every archive older than N days (default LANE_PRUNE_DAYS), with no
count or time bound; --dry-run lists them. Nothing else in the state directory is ever removed: a lane's directory
(live or not), the usage log (events.jsonl and its rotation) and the machine-wide dot entries stay.

An archive being removed is first renamed to a hidden REMOVING name in the archive (an atomic claim: two prunes never
remove one twice), so an interrupted removal is finished by the next prune whatever its age. Links are never followed:
the walk removes a link, never its target.
"""
from __future__ import annotations

import argparse
import contextlib
import json
import math
import os
import re
import secrets
import stat
import time
from dataclasses import asdict, dataclass
from pathlib import Path

import mux_shared

from .config import PRUNE_AT_CLOSE, PRUNE_BOUND_S, PRUNE_DAYS
from .state import lane_dir, state_dir

ARCHIVE = ".archive"  # <state dir>/.archive: a dot name, so never a lane's name nor its directory
REMOVING = ".removing-"  # <archive>/.removing-<archive name>-<token>: an archive being removed


def archive_dir() -> Path:
    return state_dir() / ARCHIVE


def token_of(generation: object) -> str:
    """The archive name's suffix: the start's generation (made safe: no "-", so the lane's name is all before the
    last one), else the time of the close."""
    token = re.sub(r"[^A-Za-z0-9_]", "_", generation)[:64] if isinstance(generation, str) else ""
    return token or time.strftime("%Y%m%d%H%M%S")


def archive(lane: str, generation: object = None) -> Path | None:
    """Move the lane's directory here to the archive (the caller holds the records lock): its new path, None when it
    has no directory here (a symlink of its name is no directory: left alone). OSError when it cannot be moved."""
    source = lane_dir(lane)
    try:
        if not stat.S_ISDIR(source.lstat().st_mode):
            return None
    except FileNotFoundError:
        return None
    folder = archive_dir()
    folder.mkdir(mode=0o700, exist_ok=True)
    base = f"{source.name}-{token_of(generation)}"
    target, count = folder / base, 1
    while os.path.lexists(target):
        count += 1
        target = folder / f"{base}.{count}"
    os.rename(source, target)
    with contextlib.suppress(OSError):
        os.utime(target, follow_symlinks=False)  # archived now: prune's age
    return target


@dataclass
class Archive:
    """One entry of the archive, as prune judges it."""
    name: str
    path: str
    archived: float  # its mtime: the time close archived it
    prunable: bool = False
    reason: str = ""


def lane_of(name: str) -> str:
    """The lane an archive's name is of (all before its last "-")."""
    return name.rsplit("-", 1)[0]


def entries() -> list[Archive]:
    """Every entry of the archive, oldest first (lstat: a link is an entry, never followed); [] without one."""
    found = []
    try:
        listing = list(os.scandir(archive_dir()))
    except OSError:
        return []
    for item in listing:
        with contextlib.suppress(OSError):
            found.append(Archive(item.name, item.path, item.stat(follow_symlinks=False).st_mtime))
    return sorted(found, key=lambda entry: (entry.archived, entry.name))


def archived(lane: str) -> list[Path]:
    """The lane's archives here, newest first."""
    return [Path(entry.path) for entry in reversed(entries())
            if not entry.name.startswith(".") and lane_of(entry.name) == lane]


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


def remove_tree(root: Path, deadline: float | None) -> str:
    """Remove `root` (links unlinked, never followed); what another prune removed meanwhile is no error. "" when it is
    gone; "time bound" when the deadline passed first (the next prune finishes it); else the error."""
    try:
        if not stat.S_ISDIR(root.lstat().st_mode):
            root.unlink()
            return ""
    except FileNotFoundError:
        return ""
    except OSError as error:
        return error.strerror or str(error)
    make_writable(root)
    for current, dirs, files in os.walk(root, topdown=False, followlinks=False):
        if deadline is not None and time.monotonic() > deadline:
            return "time bound"
        for name in [*files, *dirs]:
            path = os.path.join(current, name)
            if why := remove_one(path, directory=name in dirs and not os.path.islink(path)):
                return why
    return remove_one(str(root), directory=True)


def remove_one(path: str, *, directory: bool) -> str:
    """Remove one entry (an empty directory, else a file or link): "" when it is gone, else the error."""
    try:
        if directory:
            os.rmdir(path)
        else:
            os.unlink(path)
    except FileNotFoundError:
        return ""
    except OSError as error:
        return f"{path}: {error.strerror or error}"
    return ""


@dataclass
class Pruned:
    """What one prune judged and did."""
    entries: list[Archive]
    removed: list[Archive]
    failed: list[tuple[Archive, str]]
    left: int = 0  # candidates a bound (count or time) left for a later prune


def prune(days: float, *, limit: int | None = None, bound_s: float | None = None, dry_run: bool = False) -> Pruned:
    """Remove the archives older than `days` (and any interrupted removal), oldest first: at most `limit`, none started
    past `bound_s`; --dry-run only judges them."""
    started = time.monotonic()
    deadline = None if bound_s is None else started + bound_s
    cutoff = time.time() - days * 86_400
    found = entries()
    for entry in found:
        if entry.name.startswith(REMOVING):
            entry.prunable, entry.reason = True, "an interrupted removal"
        elif entry.archived < cutoff:
            entry.prunable, entry.reason = True, f"archived {time.strftime('%Y-%m-%d', time.localtime(entry.archived))}"
        else:
            entry.reason = f"archived within {days:g} days"
    result = Pruned(found, [], [])
    candidates = [entry for entry in found if entry.prunable]
    if dry_run:
        return result
    for done, entry in enumerate(candidates):
        if (limit is not None and done >= limit) or (deadline is not None and time.monotonic() > deadline):
            result.left = len(candidates) - done
            break
        path = Path(entry.path)
        if not entry.name.startswith(REMOVING):
            claimed = path.with_name(f"{REMOVING}{entry.name}-{secrets.token_hex(4)}")
            try:
                os.rename(path, claimed)
            except FileNotFoundError:
                continue  # another prune took it
            except OSError as error:
                result.failed.append((entry, f"cannot claim it ({error.strerror or error})"))
                continue
            path = claimed
        if why := remove_tree(path, deadline):
            if why == "time bound":
                result.left = len(candidates) - done
                break
            result.failed.append((entry, f"partly removed, the rest is in {path} ({why})"))
        else:
            result.removed.append(entry)
    return result


def after_close() -> str:
    """Close's bounded prune: the close message's tail ("" when it removed nothing and nothing failed). Never raises;
    with a LANE_PRUNE_DAYS that is not a finite number of at least one day it removes nothing (an archive is kept at
    least a day for reading)."""
    days = PRUNE_DAYS
    if not math.isfinite(days) or days < 1:
        return ""
    try:
        done = prune(days, limit=mux_shared.constant("mux_lane.config.PRUNE_AT_CLOSE", PRUNE_AT_CLOSE),
                     bound_s=mux_shared.constant("mux_lane.config.PRUNE_BOUND_S", PRUNE_BOUND_S))
    except OSError as error:
        return f"; archives not pruned ({error.strerror or error})"
    tail = ""
    if done.removed:
        tail += f"; pruned {len(done.removed)} archive{'s' if len(done.removed) != 1 else ''} older than {days:g} days"
    if done.failed:
        tail += "; not pruned: " + "; ".join(f"{entry.name}: {why}" for entry, why in done.failed)
    return tail


def report(done: Pruned, days: float, as_json: bool, dry_run: bool) -> None:
    verb = "would remove" if dry_run else "removed"
    removed = done.removed if not dry_run else [entry for entry in done.entries if entry.prunable]
    gone = {entry.name for entry in removed}
    failed = {entry.name: why for entry, why in done.failed}
    if as_json:
        rows = [{**asdict(entry), "removed": entry.name in gone and not dry_run,
                 **({"failure": failed[entry.name]} if entry.name in failed else {})} for entry in done.entries]
        print(json.dumps({"archive": str(archive_dir()), "days": days, "dry_run": dry_run, "archives": rows},
                         indent=2))
        return
    if not done.entries:
        print(f"no archived lane directories in {archive_dir()}")
        return
    width = max(len(entry.name) for entry in done.entries)
    for entry in done.entries:
        verdict = (f"not removed: {failed[entry.name]}" if entry.name in failed
                   else f"{verb}: {entry.reason}" if entry.name in gone else f"kept: {entry.reason}")
        print(f"{entry.name:<{width}}  {verdict}")
    print(f"{len(done.entries)} archive{'s' if len(done.entries) != 1 else ''} in {archive_dir()}; {verb}: "
          f"{len(removed)} (archived more than {days:g} days ago)")


def prune_main(args: argparse.Namespace) -> int:
    """`lane prune`: remove the archives older than --days; --dry-run lists them. Never creates a directory."""
    done = prune(args.days, dry_run=args.dry_run)
    report(done, args.days, args.json, args.dry_run)
    return 1 if done.failed else 0
