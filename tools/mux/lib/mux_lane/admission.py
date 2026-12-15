"""`lane start`'s admission: what loads a machine, counted under one lock with the starts still in flight.

The live count of a machine is its live lanes (start records here of lanes on this machine whose pane lives, on
the multiplexer each record names, plus the starts admitted here and still running), the distinct live coordinator
panes that own them (a lane whose coordinator is gone counts no coordinator) and the live lanes mirrored here from
other machines (`.mirror` records whose pane lives, a Herdr one in the session it names; their coordinators run
elsewhere). Rex and Herdr records count alike, whichever backend starts the lane.

A start holds `locked(label)` (one lock per target machine: disjoint budgets never wait on each other) from its
count through `reserve()`, which leaves an in-flight entry of its own attempt (`<lane>.<pid>.<token>.json`, the lane,
coordinator and machine inside) until the start ends either way: concurrent starts see each other, so N of them
against K free places admit at most K. Each entry stays flock-ed by its attempt, so it counts exactly while that
attempt runs: the kernel drops the lock even after SIGKILL (no PID reuse), and the next reserve() sweeps it.

Panes are asked with bounded calls under one shared deadline (PROBE_S, well below LOCK_WAIT_S): each multiplexer
(a Herdr session, the Rex server) is listed once, and one that fails or times out is not asked again in the count,
so a slow or missing server never holds the lock long enough to starve another start.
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
from dataclasses import dataclass, field
from pathlib import Path

from .backend import LocalPanes, pane_backend, record_backend
from .config import CALL_S
from .errors import LaneError
from .state import lane_records, read_json, state_dir

GUARD = "lane_admission"  # guards.guard_mode key
GUARD_ENV = "MUX_GUARD_LANE_ADMISSION"  # its per-call override
LOCK_WAIT_S = 120.0  # holders count panes (bounded by PROBE_S) and write one small file
PROBE_S = 20.0  # every multiplexer call of one count together, well below LOCK_WAIT_S


@dataclass
class Live:
    """A machine's live count: lanes (live and in flight), their distinct live coordinators, mirrored lanes."""
    lanes: int = 0
    coordinators: int = 0
    mirrors: int = 0
    mirror_names: list[str] = field(default_factory=list)

    @property
    def total(self) -> int:
        return self.lanes + self.coordinators + self.mirrors

    def text(self) -> str:
        return (f"{self.lanes} live lane(s) + {self.coordinators} coordinator(s) + {self.mirrors} mirrored lane(s) "
                f"= {self.total}")

    def fields(self) -> dict:
        """lane-heavy status --json's `live` object (the mirror names let a coordinator elsewhere skip its own)."""
        return {"lanes": self.lanes, "coordinators": self.coordinators, "mirrors": self.mirrors,
                "total": self.total, "mirror_names": self.mirror_names}

    @classmethod
    def from_report(cls, report: dict | None) -> Live | None:
        """The `live` object of a machine's lane-heavy report; None from a peer that predates it."""
        row = (report or {}).get("live")
        if not isinstance(row, dict) or not all(type(row.get(key)) is int for key in ("lanes", "coordinators",
                                                                                         "mirrors")):
            return None
        names = row.get("mirror_names")
        return cls(row["lanes"], row["coordinators"], row["mirrors"],
                   [name for name in names if isinstance(name, str)] if isinstance(names, list) else [])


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


def reserve(lane: str, coordinator: str | None, label: str | None) -> Flight:
    """Record this start attempt as in flight (call under locked(label)), sweeping dead attempts' entries; the
    caller ends it with release(). The entry is locked before it is named *.json, so no count sees it unheld."""
    entries(sweep=True)
    directory = flights_dir()
    stem = f"{safe(lane)}.{os.getpid()}.{secrets.token_hex(4)}"
    staged, path = directory / f"{stem}.tmp", directory / f"{stem}.json"
    fd = os.open(staged, os.O_RDWR | os.O_CREAT | os.O_EXCL, 0o644)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX)
        os.write(fd, json.dumps({"lane": lane, "pid": os.getpid(), "coordinator": coordinator, "machine": label,
                                 "t": time.time()}).encode())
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


class Panes(LocalPanes):
    """LocalPanes for a count: whether a pane of this machine lives. Each multiplexer is listed at most once (a Herdr session
    with `herdr pane list`, the Rex server with `rex ls` and one `block ls` per session, every session: a lane's
    block may be moved), every call bounded by what is left of the count's PROBE_S. A multiplexer that cannot be
    asked (missing, unreachable, timed out, out of time) has no live pane, as live_lanes counts it, and is not
    asked again. The start reuses it for its other checks of the same panes (cwd_taken), with no new call."""

    def __init__(self, budget: float | None = None) -> None:
        super().__init__()
        self.deadline = time.monotonic() + (PROBE_S if budget is None else budget)
        self.sets: dict[tuple[str, str | None], set[str] | None] = {}

    def bound(self) -> float | None:
        """This call's timeout: CALL_S, or what is left of the count's deadline; None when none is."""
        left = self.deadline - time.monotonic()
        return min(CALL_S, left) if left > 0.05 else None

    def herdr(self, session: str | None) -> set[str] | None:
        from .backend_herdr import herdr_json, pinned_herdr  # only when a Herdr pane is asked about
        timeout = self.bound()
        if timeout is None:
            return None
        if session is None:
            rows = herdr_json("pane", "list", local=True, timeout=timeout).get("panes") or []
        else:
            with pinned_herdr(session):  # this machine's server of that session: `herdr --session <s>`
                rows = herdr_json("pane", "list", timeout=timeout).get("panes") or []
        return {row["pane_id"] for row in rows if isinstance(row, dict) and isinstance(row.get("pane_id"), str)}

    def rex(self) -> set[str] | None:
        from .backend_rex import NOT_FOUND, RexError, rex_json  # only when a Rex block is asked about
        timeout = self.bound()
        if timeout is None:
            return None
        found: set[str] = set()
        for session in rex_json("ls", "--json", local=True, timeout=timeout).get("sessions") or []:
            if not isinstance(session, dict) or not session.get("session_id"):
                continue
            if (timeout := self.bound()) is None:
                return None
            try:
                listed = rex_json("block", "ls", "-s", str(session["session_id"]), "--json", "--short=false",
                                  local=True, timeout=timeout)
            except RexError as error:
                if error.status == NOT_FOUND:
                    continue  # the session ended meanwhile
                raise
            found |= {row["block_id"] for row in listed.get("blocks") or []
                      if isinstance(row, dict) and isinstance(row.get("block_id"), str)}
        return found

    def live(self, name: str, session: str | None = None) -> set[str] | None:
        backend = name
        key = (backend, None if backend == "rex" or session in (None, "default") else session)
        if key not in self.sets:
            try:
                self.sets[key] = self.rex() if backend == "rex" else self.herdr(key[1])
            except (LaneError, OSError):  # a server-level failure: not asked again in this count
                self.sets[key] = None
        return self.sets[key]

    def alive(self, pane_id: object, backend: str | None = None, session: object = None) -> bool:
        if not isinstance(pane_id, str) or not pane_id:
            return False
        backend = backend or pane_backend(pane_id)
        if session is not None and not isinstance(session, str):
            return False
        return pane_id in (self.live(backend, session) or ())


def local_lanes(skip: str | None, panes: Panes) -> list[tuple[str, dict]]:
    """The start records here of the other live lanes on this machine, each asked on its own multiplexer."""
    return [(lane, record) for lane, record in lane_records() if lane != skip and not record.get("machine")
            and panes.alive(record.get("pane_id"), record_backend(record))]


def mirror_alive(record: dict, panes: Panes) -> bool:
    """A lane mirrored here lives: its pane on its multiplexer, a Herdr one in the session start pinned it to."""
    backend = record_backend(record)
    return panes.alive(record.get("pane_id"), backend, record.get("session") if backend != "rex" else None)


def count(skip: str | None = None, panes: Panes | None = None) -> tuple[Live, list[tuple[str, dict]]]:
    """This machine's live count without lane `skip`, and its live lanes' records (in-flight starts excluded)."""
    panes = panes or Panes()
    live = local_lanes(skip, panes)
    names = {lane for lane, _ in live}
    flights = [(lane, entry) for lane, entry in in_flight(None, skip) if lane not in names]
    owners = {record.get("coordinator") for _, record in live} | {entry.get("coordinator") for _, entry in flights}
    mirrored = [(lane, record) for lane, record in lane_records(".mirror") if mirror_alive(record, panes)]
    mirrors = [lane for lane, _ in mirrored]
    # A coordinator lane's pane is counted once, as a lane (or mirror), never again as its lanes' coordinator.
    subs = {record.get("pane_id") for _, record in [*live, *mirrored] if record.get("orchestrate") is True}
    coordinators = {pane for pane in owners - subs if panes.alive(pane)}
    return Live(len(live) + len(flights), len(coordinators), len(mirrors), mirrors), live


def report_fields() -> dict | None:
    """lane-heavy status's `live` object for this machine; None when it cannot be counted."""
    try:
        return count()[0].fields()
    except Exception:  # noqa: BLE001 - the report is advisory: lane-heavy status never fails on it
        return None
