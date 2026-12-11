"""Automatic `prune` of released lane directories: at most once a day, in the background, after a release.

`close` (after it released a lane, a close-on-done included) and a lane's machine (after a guarded
`close-mirror` released a mirror) call trigger(). On those paths it only reads the opt-out and one stamp's
mtime; when a run is due it starts a detached child (through a /bin/sh that exits at once) and returns: no
recursive scan, no lock held, no wait for the run. The child takes a nonblocking lock, checks the stamp again, touches it (an attempt counts, so a
failing run is not retried on every close) and removes exactly what `herdr-lane prune` would: the same
survey, the same scan up to the first file that blocks removal, the same recheck, quarantine and rescan
(pruning.py). Directories without release evidence (legacy) stay inventory-only. One line per run goes
to <state dir>/.auto-prune/log: what it removed, with sizes, what it kept, and lock_ms.

Opt out with LANE_AUTO_PRUNE=0. The cutoff is LANE_PRUNE_DAYS (default 14); a value that is not a finite
number of at least one day skips the run (logged): the manual `prune --days` takes any. Each LANE_<X> name has
the permanent alias HERDR_LANE_<X> (the neutral one wins).
"""
from __future__ import annotations

import contextlib
import fcntl
import math
import os
import subprocess
import sys
import time
from collections import Counter
from pathlib import Path

import mux_shared

from . import ledger
from .config import PRUNE_DAYS
from .pruning import Entry, HoldsCache, PathResolver, human, judge_scan, remove_all, survey
from .state import state_dir

INTERVAL_S = 86_400  # at most one run a day per machine
LOG_LINES = 200  # the log keeps this many last lines
OFF = ("0", "false", "no", "off")
CHILD = ("import sys; sys.path.insert(0, sys.argv[1]); from mux_lane.autoprune import run; "
         "sys.exit(run())")


def enabled() -> bool:
    return (mux_shared.lane_env("AUTO_PRUNE") or "1").strip().lower() not in OFF


def home() -> Path:
    """<state dir>/.auto-prune: the lock, the stamp and the log (a dot directory: survey, the flat
    prune and the lane name space never touch it)."""
    return state_dir() / ".auto-prune"


def due(now: float | None = None) -> bool:
    """No stamp, one at least INTERVAL_S old, or one dated more than an hour ahead (a clock stepped back)."""
    now = time.time() if now is None else now
    try:
        stamped = (home() / "stamp").stat().st_mtime
    except OSError:
        return True
    return stamped <= now - INTERVAL_S or stamped > now + 3600


def trigger() -> bool:
    """From a release path: start a background run when one is due. Never raises, never waits."""
    try:
        if not enabled() or not state_dir().is_dir() or not due():
            return False
        lib = Path(__file__).resolve().parents[1]  # mux/lib or ~/.local/lib/mux: mux_lane, mux_shared
        # sh starts the run in the background and exits at once: the run is reparented (no zombie in a long
        # wait that closed a lane), in its own session, with no descriptor of ours (an SSH channel returns).
        shell = subprocess.Popen(["/bin/sh", "-c", '"$@" &', "sh", sys.executable, "-I", "-B", "-c", CHILD, str(lib)],
                                 cwd="/", close_fds=True, start_new_session=True, stdin=subprocess.DEVNULL,
                                 stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        shell.wait(timeout=10)
        return shell.returncode == 0
    except (OSError, ValueError, subprocess.SubprocessError):
        return False


def log(line: str) -> None:
    """Append one line to the log, keeping its last LOG_LINES; a log that cannot be written is no error."""
    path = home() / "log"
    with contextlib.suppress(OSError):
        try:
            lines = path.read_text(errors="replace").splitlines()[-(LOG_LINES - 1):]
        except FileNotFoundError:
            lines = []
        lines.append(f"{time.strftime('%Y-%m-%d %H:%M:%S')} {line}")
        temporary = path.with_name(f"log.{os.getpid()}")
        temporary.write_text("\n".join(lines) + "\n")
        os.replace(temporary, path)


def summary(
    entries: list[Entry],
    removed: list[Entry],
    failed: list[tuple[Entry, str]],
    seconds: float,
    lock_ms: float = 0.0,
) -> str:
    kept = Counter(entry.state for entry in entries if not entry.prunable)
    names = ", ".join(f"{entry.name} ({human(entry.size)})" for entry in removed)
    line = (f"removed {len(removed)} ({human(sum(entry.size or 0 for entry in removed))}) in {seconds:.2f} s"
            + (f": {names}" if names else ""))
    if kept:
        line += "; kept: " + ", ".join(f"{count} {state}" for state, count in sorted(kept.items()))
    if failed:
        line += "; not removed: " + "; ".join(f"{entry.name}: {message}" for entry, message in failed)
    line += f"; lock_ms={lock_ms:.1f}"
    return line


def prune_once(days: float) -> str:
    """One pass of `herdr-lane prune --days <days>`: the log line."""
    started = time.monotonic()
    cutoff = time.time() - days * 86_400
    cache = HoldsCache()
    resolver = PathResolver(state_dir())
    entries = survey(cache=cache, resolver=resolver)
    for entry in entries:
        judge_scan(entry, cutoff, full=False, days=days)
    stats = remove_all(entries, cutoff, cache=cache, resolver=resolver)
    removed, failed = [], []
    for entry in entries:
        if entry.name not in stats.outcomes:
            continue
        done, message = stats.outcomes[entry.name]
        entry.prunable = done
        if done:
            removed.append(entry)
        elif message.startswith(("partly", "kept in")):  # a plain "kept:" is a recheck that said no
            failed.append((entry, message))
    line = summary(entries, removed, failed, time.monotonic() - started, stats.lock_ms)
    flush_counts, flush_notes = ledger.sweep_flush_payloads()
    parts = [f"{count} {kind}" for kind, count in flush_counts.items() if count]
    if parts:
        line += "; flush payloads: " + ", ".join(parts)
    if flush_notes:
        line += " (" + "; ".join(flush_notes) + ")"
    return line


def run(days: float = PRUNE_DAYS) -> int:
    """The background run: lock, recheck the stamp, touch it, prune, log. 0 unless it could not run."""
    if not state_dir().is_dir():
        return 0
    try:
        home().mkdir(mode=0o700, exist_ok=True)
        fd = os.open(home() / "lock", os.O_WRONLY | os.O_CREAT, 0o600)
    except OSError:
        return 1
    try:
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            return 0  # another run holds it
        if not due():
            return 0  # one ran since the trigger read the stamp
        stamp = home() / "stamp"
        stamp.touch()
        os.utime(stamp)
        if not math.isfinite(days) or days < 1:
            log(f"skipped: LANE_PRUNE_DAYS={days:g} (automatic prune needs a finite number of at least 1 day)")
            return 0
        try:
            log(prune_once(days))
        except Exception as error:  # noqa: BLE001 - a background run reports, never raises
            log(f"failed: {type(error).__name__}: {error}")
            return 1
        return 0
    except OSError:
        return 1
    finally:
        os.close(fd)
