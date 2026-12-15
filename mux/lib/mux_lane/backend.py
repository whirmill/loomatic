"""The terminal multiplexer behind a lane: Herdr or Rex (docs/mux.md).

Every call about a lane's pane, agent, screen or events goes through the backend of that lane. A
lane's start record names it (`"backend": "rex"`; a record without one is a Herdr lane, as every
record written before Rex was), so an existing lane is always driven through its own backend,
whichever backend the launcher chose. A new lane, or a call that names no recorded lane, uses the launcher's
backend: the one `mux_dispatch` chose for `lane` (`lane remote --backend` on a lane's machine). With no backend
chosen, `lane` has none (there is no built-in one): such a call exits 2 with no_choice().

`ctx.BACKEND` holds the backend of the record the process works on (`state.set_machine` sets it
with the machine route); None means the launcher's (`ctx.LAUNCHER_BACKEND`).

LaneBackend is the one interface both backends implement (HerdrBackend in backend_herdr.py, RexBackend in
backend_rex.py), and EventStream the one their `subscribe` returns: named() is typed with it, so
scripts/check_lane_types.py (basedpyright) fails when either backend drifts from it. A backend's `capabilities`
are mux_shared.CAPABILITIES[name] (docs/mux.md, Capability differences). Everything the engine asks of a lane's
multiplexer goes through these members; a backend's own extras (Rex's block_of, rex_host, host_session) are
reached only where the engine has already branched on that backend.
"""
from __future__ import annotations

import contextlib
import os
from collections.abc import Iterator
from dataclasses import dataclass, field
from datetime import datetime
from pathlib import Path
from typing import TYPE_CHECKING, Protocol, Self

import mux_shared
from mux_shared import Capability

from . import ctx
from .errors import LaneError

if TYPE_CHECKING:
    from .events import Waker

NAMES = mux_shared.BACKEND_NAMES
# Each backend's `label`, readable without importing the backend's module (`lane --help` names it).
LABELS = mux_shared.BACKEND_LABELS


def no_choice() -> str:
    """The refusal of a call that needs the launcher's backend when `lane` has none (exit 2)."""
    config = Path(os.environ.get("XDG_CONFIG_HOME") or Path.home() / ".config") / "mux" / "config.toml"
    return (f"no backend chosen (not inside Rex or Herdr, no MUX_BACKEND, no backend in {config}) and no lane "
            "record names one; there is no built-in one: run `mux backend set rex|herdr` on this machine, or set "
            "MUX_BACKEND=rex|herdr")


def pick_workspace(rows: list, value: str, key: str, what: str, listing: str) -> str:
    """`lane start --workspace value` as the ID (`key`) of one of `rows` (`what`: "Herdr workspace", "Rex session"):
    an exact ID first, else the one row labeled `value`; a missing or ambiguous label is refused naming it and
    `listing`, the command that lists them, before anything is created."""
    rows = [row for row in rows if isinstance(row, dict) and isinstance(row.get(key), str) and row[key]]
    matches = [row for row in rows if row[key] == value] or [row for row in rows if row.get("label") == value]
    where = f" on {ctx.MACHINE['label']}" if ctx.MACHINE else ""
    if not matches:
        raise LaneError(f"--workspace {value}: no {what}{where} has that ID or label: pick one from `{listing}`")
    if len(matches) > 1:
        ids = ", ".join(row[key] for row in matches[:5])
        raise LaneError(f"--workspace {value}: {len(matches)} {what}s{where} have that label ({ids}): pass the ID")
    return matches[0][key]


@dataclass
class Event:
    """One normalized event about lane panes.

    kind "state": the agent in `panes` reports `state` (`note`: a harness error or dialog text);
    kind "changed": the panes exited, closed or moved (`moved`: a Herdr pane move; `closed`: a Rex block
    closed; `destroyed`: the Rex session destroyed, whose blocks may be among `panes` with no `block_closed`
    of their own), so a follower asks again where and in what state each lane's agent is.
    `updated_at`: when the harness made the report (Rex's record time, timezone-aware; None on Herdr).
    """
    kind: str
    panes: set[str] = field(default_factory=set)
    state: str | None = None
    note: str | None = None
    moved: bool = False
    closed: bool = False
    updated_at: datetime | None = None
    destroyed: str | None = None


class EventStream(Protocol):
    """A backend's stream of normalized events about lane panes (HerdrStream, RexStream), a context manager.

    next() waits up to `timeout` seconds for one Event (None: none came, or a Waker set by wake_on ended the wait).
    A stream may also have `follow(panes) -> bool` (Rex: follow other panes on the same stream) and a `waker`
    attribute once wake_on took effect; the follower (following.Held) reads both with getattr."""

    def __enter__(self) -> Self: ...

    def __exit__(self, *_: object) -> None: ...

    def next(self, timeout: float) -> Event | None: ...

    def wake_on(self, waker: Waker) -> None: ...


class LaneBackend(Protocol):
    """What the lane engine asks of a lane's multiplexer (docs/mux.md, lane on Rex; the Herdr backend is the
    reference). Pane IDs are Herdr pane IDs or Rex block IDs (`block:<id>`); every LaneError a member raises is
    the multiplexer's refusal, with its code at the end of the message where it has one."""

    name: str  # "herdr" | "rex": the key of NAMES, LABELS and mux_shared.CAPABILITIES
    label: str  # "Herdr" | "Rex", in messages
    unresponsive: str  # the error code of a call the multiplexer did not answer in time
    restores_identity: bool  # a look gives a restarted harness its lane name back (`send` looks first)
    capabilities: frozenset[Capability]  # mux_shared.CAPABILITIES[name]

    # identity
    def own_pane(self) -> dict: ...

    def own_pane_env(self) -> str | None: ...

    def resolve_workspace(self, value: str) -> str: ...

    def panes(self, local: bool = False) -> list[dict]: ...

    # agents
    def look(self, lane: str, *, restore: bool = True,
             record: dict | None = None) -> tuple[str | None, str | None, str | None, str | None]: ...

    def restore_identity(self, lane: str, record: dict | None = None) -> bool: ...

    def agent_name(self, pane: str, local: bool = False) -> str | None: ...

    def named_agent(self, name: str) -> str | None: ...

    def wait_state(self, target: str, until: tuple[str, ...] | None,
                   timeout_ms: int) -> tuple[str | None, str | None]: ...

    def submit(self, lane: str, text: str) -> tuple[str | None, str, str | None]: ...

    def screen_lines(self, name: str) -> list[str] | None: ...

    def screen_text(self, lane: str, lines: int | None) -> tuple[str | None, str | None]: ...

    def send_keys(self, target: str, *keys: str) -> None: ...

    def shell_pid(self, pane: str) -> int: ...

    # lifecycle
    def open_lane(self, name: str, workspace: str, cwd: str, created: dict | None, *, moved_cwd: bool,
                  env: dict[str, str], argv: list[str], generation: str) -> dict: ...

    def start_agent(self, name: str, kind: str, pane: str, env: dict[str, str], argv: list[str]) -> None: ...

    def close_pane(self, pane: str) -> None: ...

    def notify(self, title: str, body: str, *, sound: bool = True, timeout: float | None = None) -> str | None: ...

    # events
    def events_unavailable(self) -> str | None: ...

    def check_events(self) -> None: ...

    def subscribe(self, panes: list[str]) -> EventStream: ...


_INSTANCES: dict[str, LaneBackend] = {}


def record_backend(record: dict | None) -> str | None:
    """The backend a record names: its `backend`, else herdr; None for no record (the launcher's backend)."""
    if not record:
        return None
    name = record.get("backend")
    return name if name in NAMES else "herdr"


def pane_backend(pane_id: object) -> str:
    """The multiplexer a pane ID belongs to: Rex block IDs read `block:<id>`, every other ID is Herdr's
    (`w1:p1`). The forms are disjoint, so a coordinator pane is always asked on its own multiplexer."""
    return "rex" if isinstance(pane_id, str) and pane_id.startswith("block:") else "herdr"


class LocalPanes:
    """This machine's panes per multiplexer, each asked at most once: the live pane IDs and the caller's own
    pane there (None when that multiplexer cannot be asked, or the caller has no pane on it).

    A lane's coordinator may sit on the other local multiplexer than the launcher's (a Herdr coordinator
    driving a Rex lane by its record, or the reverse): its liveness and the caller's identity are judged on
    the coordinator's own multiplexer.
    """

    def __init__(self, seed: dict[str, set[str] | None] | None = None) -> None:
        self._live: dict[str, set[str] | None] = dict(seed or {})
        self._own: dict[str, dict | None] = {}

    def live(self, name: str) -> set[str] | None:
        if name not in self._live:
            try:
                self._live[name] = {item["pane_id"] for item in named(name).panes(local=True)}
            except LaneError:
                self._live[name] = None
        return self._live[name]

    def own(self, name: str) -> dict | None:
        if name not in self._own:
            try:
                self._own[name] = named(name).own_pane()
            except LaneError:
                self._own[name] = None
        return self._own[name]

    def alive(self, pane_id: object) -> bool | None:
        """Whether a pane of this machine lives, on its own multiplexer; None when that cannot be asked."""
        panes = self.live(pane_backend(pane_id))
        return None if panes is None else pane_id in panes


def current_name() -> str:
    """The record's backend, else the launcher's; a LaneError (exit 2, no_choice()) when `lane` has none."""
    name = ctx.BACKEND or ctx.LAUNCHER_BACKEND
    if name is None:
        raise LaneError(no_choice(), 2)
    return name


def chosen_name() -> str | None:
    """current_name() without its refusal: None when neither a record nor the launcher names a backend."""
    return ctx.BACKEND or ctx.LAUNCHER_BACKEND


def named(name: str) -> LaneBackend:
    """The backend called `name` (one instance per process)."""
    if name not in _INSTANCES:
        if name == "rex":
            from .backend_rex import RexBackend
            _INSTANCES[name] = RexBackend()
        else:
            from .backend_herdr import HerdrBackend
            _INSTANCES[name] = HerdrBackend()
    return _INSTANCES[name]


def launcher_label() -> str:
    """"Herdr" or "Rex": the launcher's multiplexer, in messages (`lane`: its backend), or
    "Rex or Herdr" for `lane` with none chosen. Its backend's `label` (LABELS), without importing that backend: as
    named() picks it, any name but rex is Herdr."""
    if ctx.LAUNCHER_BACKEND is None:
        return f"{LABELS['rex']} or {LABELS['herdr']}"
    return LABELS["rex" if ctx.LAUNCHER_BACKEND == "rex" else "herdr"]


def current() -> LaneBackend:
    """The backend of the record being worked on, else the launcher's (current_name)."""
    return named(current_name())


def lane_backend(lane: str) -> str:
    """The backend of a lane by its records here (start record, else mirror), else the current one (a LaneError,
    exit 2, when neither is known: current_name)."""
    from .state import lane_record  # state imports nothing of the backends
    return record_backend(lane_record(lane)) or current_name()


@contextlib.contextmanager
def using(name: str | None) -> Iterator[None]:
    """Run the calls inside on backend `name` (None: leave the current one)."""
    if name is None:
        yield
        return
    before = ctx.BACKEND
    ctx.BACKEND = name
    try:
        yield
    finally:
        ctx.BACKEND = before
