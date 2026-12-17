"""`lane start`'s admission: one cap, this machine's lanes, counted under one lock with the starts still in flight.

The count of a machine is its lanes: the start records here of lanes on this machine whose pane lives (each asked on
the multiplexer its record names, through the provider interface: backend.LocalPanes lists each multiplexer once; a
lane another machine forwarded here is a start record here, one of this machine's lanes), plus the starts admitted
here and still running, each lane once (a start whose pane already lives and whose entry is still held is one, not
two). Rex and Herdr records count alike, whichever backend starts the lane. The cap is lane-heavy's lane budget
(LANE_HEAVY_LANE_BUDGET, else about cores / 1.5); `--force` lifts it, and nothing else admits or refuses here (the
name and the worktree a lane writes in are checked apart, and `--force` never lifts them).

A start holds `locked(label)` (one lock per target machine: disjoint budgets never wait on each other) from its
count through `reserve()`, which leaves an in-flight entry of its own attempt (`<lane>.<pid>.<token>.json`, the lane
and machine inside) until the start ends either way (release()): concurrent starts see each other, so N of them
against K free places admit at most K. Each entry stays flock-ed by its attempt, so it counts exactly while that
attempt runs: the kernel drops the lock even after SIGKILL (no PID reuse), and the next reserve() sweeps it.
A multiplexer that cannot be asked counts no live lane, its provider's calls bounded by their own timeouts; one whose
server failed (not one that timed out) is `down`, and the start's one-writer check does not ask it again.
"""
from __future__ import annotations

import contextlib
import fcntl
import json
import os
import re
import secrets
import time
from collections.abc import Iterator
from dataclasses import dataclass
from pathlib import Path

from .api import live_lanes
from .backend import LocalPanes, named
from .errors import LaneError
from .state import read_json, state_dir

LOCK_WAIT_S = 120.0  # holders list each multiplexer once (bounded calls) and write one small file


def flights_dir() -> Path:
    return state_dir() / ".admission"


def safe(name: str) -> str:
    return re.sub(r"[^A-Za-z0-9_.-]", "_", name)


@contextlib.contextmanager
def locked(label: str | None = None) -> Iterator[None]:
    """The admission lock of target machine `label` (None: this one), an flock the kernel drops when its holder
    dies, bounded wait. Machines have their own budgets, so a start to one never waits on a start to another."""
    directory = flights_dir()
    directory.mkdir(parents=True, exist_ok=True)
    path = directory / ("lock" if label is None else f"machine-{safe(label)}.lock")
    fd = os.open(path, os.O_WRONLY | os.O_CREAT, 0o644)
    try:
        deadline = time.monotonic() + LOCK_WAIT_S
        while True:
            try:
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
                break
            except BlockingIOError:
                if time.monotonic() >= deadline:
                    raise LaneError(f"lane start admission is busy after {LOCK_WAIT_S:g} s (another start holds "
                                    f"{path}): try again") from None
                time.sleep(0.02)
        yield
    finally:
        os.close(fd)


def held(path: Path) -> bool:
    """Whether a start attempt still holds its in-flight entry (its flock; a dead one's is free)."""
    try:
        fd = os.open(path, os.O_RDONLY)
    except OSError:
        return False
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        return True
    except OSError:
        return False
    finally:
        os.close(fd)  # drops a lock taken just now
    return False


def entries(sweep: bool = False) -> list[tuple[str, dict]]:
    """The in-flight entries of running start attempts, every machine: (lane, entry). `sweep` (under a lock)
    removes the entries no attempt holds any more (a start killed with SIGKILL, an older format)."""
    rows = []
    with contextlib.suppress(OSError):
        if sweep:  # an attempt killed between creating its entry and naming it (a minute old: not one being made)
            for path in flights_dir().glob("*.tmp"):
                with contextlib.suppress(OSError):
                    if time.time() - path.stat().st_mtime < 60 or held(path):
                        continue
                    path.unlink()
        for path in sorted(flights_dir().glob("*.json")):
            if not held(path):
                if sweep:
                    with contextlib.suppress(FileNotFoundError):
                        path.unlink()
                continue
            entry = read_json(path)
            if isinstance(entry, dict) and isinstance(entry.get("lane"), str):
                rows.append((entry["lane"], entry))
    return rows


def in_flight(label: str | None, skip: str | None = None) -> list[tuple[str, dict]]:
    """The starts admitted here on machine `label` (None: this one) still running, one per lane: (lane, entry)."""
    found: dict[str, dict] = {}
    for lane, entry in entries():
        if lane != skip and entry.get("machine") == label:
            found.setdefault(lane, entry)
    return list(found.items())


def duplicate(lane: str) -> bool:
    """Whether another start attempt of `lane` is in flight here (on any machine: a lane name is this state's)."""
    return any(name == lane for name, _ in entries())


@dataclass
class Flight:
    """One start attempt's in-flight entry: its file and the descriptor holding its flock."""
    path: Path
    fd: int


def reserve(lane: str, label: str | None) -> Flight:
    """Record this start attempt as in flight (call under locked(label)), sweeping dead attempts' entries; the
    caller ends it with release(). The entry is locked before it is named *.json, so no count sees it unheld."""
    entries(sweep=True)
    directory = flights_dir()
    stem = f"{safe(lane)}.{os.getpid()}.{secrets.token_hex(4)}"
    staged, path = directory / f"{stem}.tmp", directory / f"{stem}.json"
    fd = os.open(staged, os.O_RDWR | os.O_CREAT | os.O_EXCL, 0o644)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX)
        os.write(fd, json.dumps({"lane": lane, "pid": os.getpid(), "machine": label, "t": time.time()}).encode())
        os.rename(staged, path)
    except BaseException:
        os.close(fd)
        with contextlib.suppress(OSError):
            staged.unlink()
        raise
    return Flight(path, fd)


def release(flight: Flight) -> None:
    """End this attempt's in-flight entry (its own file only: another attempt's is never touched)."""
    with contextlib.suppress(OSError):
        flight.path.unlink()
    with contextlib.suppress(OSError):
        os.close(flight.fd)


class Listing(LocalPanes):
    """LocalPanes for a count (each multiplexer listed once, through the provider interface), keeping `down`: the
    multiplexers whose server failed, which the start's one-writer check (checkouts.cwd_taken) skips; never one that
    only timed out (its panes may well be alive: that check asks it again)."""

    def __init__(self) -> None:
        super().__init__()
        self.down: set[str] = set()

    def live(self, name: str) -> set[str] | None:
        if name not in self._live:
            try:
                self._live[name] = {item["pane_id"] for item in named(name).panes()}
            except (LaneError, OSError) as error:
                self._live[name] = None
                if not unresponsive(error):
                    self.down.add(name)
        return self._live[name]


def unresponsive(error: BaseException) -> bool:
    """Whether a multiplexer call failed by its timeout (backend_herdr.herdr_json's herdr_unresponsive,
    backend_rex.rex_run's rex_unresponsive), not by a server that answered with a failure or could not be run."""
    return str(error).endswith(("(herdr_unresponsive)", "(rex_unresponsive)"))


def count(skip: str | None = None, here: LocalPanes | None = None) -> tuple[int, list[tuple[str, dict]]]:
    """This machine's lanes without lane `skip` (live ones and starts in flight, each lane once), and the live
    lanes' records (in-flight starts excluded)."""
    live = live_lanes(skip or "", here)  # "" skips no lane: no lane has an empty name
    names = {lane for lane, _ in live}
    flights = [lane for lane, _ in in_flight(None, skip) if lane not in names]
    return len(live) + len(flights), live


def report_fields() -> dict | None:
    """lane-heavy status's `live` object for this machine (what lane start counts against the cap); None when it
    cannot be counted."""
    try:
        return {"lanes": count()[0]}
    except Exception:  # noqa: BLE001 - the report is advisory: lane-heavy status never fails on it
        return None
