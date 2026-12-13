"""`lane start`'s admission: what loads a machine, counted under one lock with the starts still in flight.

The live count of a machine is its live lanes (start records here of lanes on this machine whose pane lives, on
the multiplexer each record names, plus the starts admitted here and still running), the distinct live coordinator
panes that own them (a lane whose coordinator is gone counts no coordinator) and the live lanes mirrored here from
other machines (`.mirror` records whose pane lives; their coordinators run elsewhere). Rex and Herdr records count
alike, whichever backend starts the lane.

A start holds `locked()` from its count through `reserve()`, which leaves an in-flight entry (its process ID, its
coordinator and the machine it starts on) until the start ends either way: concurrent starts see each other, so N
of them against K free places admit at most K. The kernel drops the lock and a dead process's entry no longer
counts, even after SIGKILL.
"""
from __future__ import annotations

import contextlib
import fcntl
import os
import time
from collections.abc import Iterator
from dataclasses import dataclass, field
from pathlib import Path

from .backend import LocalPanes, pane_backend, record_backend
from .errors import LaneError
from .state import lane_records, read_json, state_dir, state_path, write_json

GUARD = "lane_admission"  # guards.guard_mode key
GUARD_ENV = "MUX_GUARD_LANE_ADMISSION"  # its per-call override
LOCK_WAIT_S = 120.0  # holders only count panes (bounded multiplexer calls) and write one small file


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


@contextlib.contextmanager
def locked() -> Iterator[None]:
    """This machine's admission lock (flock, dropped by the kernel when its holder dies), bounded wait."""
    directory = flights_dir()
    directory.mkdir(parents=True, exist_ok=True)
    fd = os.open(directory / "lock", os.O_WRONLY | os.O_CREAT, 0o644)
    try:
        deadline = time.monotonic() + LOCK_WAIT_S
        while True:
            try:
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
                break
            except BlockingIOError:
                if time.monotonic() >= deadline:
                    raise LaneError(f"lane start admission is busy after {LOCK_WAIT_S:g} s (another start holds "
                                    f"{directory / 'lock'}): try again") from None
                time.sleep(0.02)
        yield
    finally:
        os.close(fd)


def alive(pid: object) -> bool:
    if type(pid) is not int or pid <= 0:
        return False
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        return True
    return True


def in_flight(label: str | None, skip: str | None = None) -> list[tuple[str, dict]]:
    """The starts admitted here on machine `label` (None: this one) whose process still runs: (lane, entry)."""
    rows = []
    with contextlib.suppress(OSError):
        for path in sorted(flights_dir().glob("*.json")):
            lane = path.name.removesuffix(".json")
            entry = read_json(path)
            if lane == skip or not isinstance(entry, dict) or entry.get("machine") != label:
                continue
            if alive(entry.get("pid")):
                rows.append((lane, entry))
    return rows


def reserve(lane: str, coordinator: str | None, label: str | None) -> Path:
    """Record this start as in flight (call under locked()); the caller removes the returned file when it ends."""
    path = flights_dir() / state_path(lane, ".json").name
    write_json(path, {"pid": os.getpid(), "coordinator": coordinator, "machine": label, "t": time.time()})
    return path


def release(path: Path) -> None:
    """End this start's in-flight entry, only while it is still this process's."""
    with contextlib.suppress(OSError):
        entry = read_json(path)
        if isinstance(entry, dict) and entry.get("pid") == os.getpid():
            path.unlink()


class Panes:
    """Whether a pane of this machine lives: Herdr's from one pane list (LocalPanes), a Rex block by inspecting it
    (exact whichever session holds it, one call per block, each asked once). A multiplexer that cannot be asked
    has no live pane, as live_lanes counts it."""

    def __init__(self, here: LocalPanes | None = None) -> None:
        self.here = here or LocalPanes()
        self.blocks: dict[str, bool] = {}

    def alive(self, pane: object, backend: str | None = None) -> bool:
        if not isinstance(pane, str) or not pane:
            return False
        backend = backend or pane_backend(pane)
        if backend != "rex":
            return pane in (self.here.live(backend) or ())
        if pane not in self.blocks:
            from .backend_rex import rex_json  # only when a Rex block is asked about
            try:
                rex_json("block", "inspect", pane, "--json", local=True)
            except (LaneError, OSError):
                self.blocks[pane] = False
            else:
                self.blocks[pane] = True
        return self.blocks[pane]


def local_lanes(skip: str | None, panes: Panes) -> list[tuple[str, dict]]:
    """The start records here of the other live lanes on this machine, each asked on its own multiplexer."""
    return [(lane, record) for lane, record in lane_records() if lane != skip and not record.get("machine")
            and panes.alive(record.get("pane_id"), record_backend(record))]


def count(skip: str | None = None, panes: Panes | None = None) -> tuple[Live, list[tuple[str, dict]]]:
    """This machine's live count without lane `skip`, and its live lanes' records (in-flight starts excluded)."""
    panes = panes or Panes()
    live = local_lanes(skip, panes)
    names = {lane for lane, _ in live}
    flights = [(lane, entry) for lane, entry in in_flight(None, skip) if lane not in names]
    owners = {record.get("coordinator") for _, record in live} | {entry.get("coordinator") for _, entry in flights}
    coordinators = {pane for pane in owners if panes.alive(pane)}
    mirrors = [lane for lane, record in lane_records(".mirror") if panes.alive(record.get("pane_id"),
                                                                                record_backend(record))]
    return Live(len(live) + len(flights), len(coordinators), len(mirrors), mirrors), live


def report_fields() -> dict | None:
    """lane-heavy status's `live` object for this machine; None when it cannot be counted."""
    try:
        return count()[0].fields()
    except Exception:  # noqa: BLE001 - the report is advisory: lane-heavy status never fails on it
        return None

