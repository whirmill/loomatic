"""The terminal multiplexer behind a lane: Herdr or Rex (docs/mux.md).

Every call about a lane's pane, agent, screen or events goes through the backend of that lane. A
lane's start record names it (`"backend": "rex"`; a record without one is a Herdr lane, as every
record written before Rex was), so an existing lane is always driven through its own backend,
whichever backend the launcher chose. A new lane, or a call that names no recorded lane, uses the launcher's
backend: the one `mux_dispatch` chose for `lane` (a forwarded command's envelope names it on a lane's machine). With no backend
chosen, `lane` has none (there is no built-in one): such a call exits 2 with no_choice().

`ctx.BACKEND` holds the backend of the record the process works on (`state.use_record` sets it
with the machine route); None means the launcher's (`ctx.LAUNCHER_BACKEND`).

The backends are providers (mux_provider.py): HerdrBackend (backend_herdr.py) is a HerdrProvider and RexBackend
(backend_rex.py) a RexProvider, built for the tool "lane" with its error factory (events.provider_error), on the lane's
route; both keep mux_provider.LaneProvider (LaneBackend here), the Provider primitives and a lane's agents, and their
event streams are the providers' (RexStream, HerdrStream: Provider.events). named() is typed with it, so
scripts/check_lane_types.py (basedpyright) fails when either drifts from it. A backend's `capabilities` are
mux_shared.CAPABILITIES[name] (docs/mux.md, Capability differences). Everything the engine asks of a lane's
multiplexer goes through these members; a backend's own extras (Rex's block_of, host_session) are
reached only where the engine has already branched on that backend.
"""
from __future__ import annotations

import contextlib
import os
from collections.abc import Iterable, Iterator
from pathlib import Path

import mux_shared
from mux_provider import Event, EventStream, LaneProvider  # noqa: F401  (the provider interface's, for the engine)

from . import ctx
from .errors import LaneError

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
    if not matches:
        raise LaneError(f"--workspace {value}: no {what} has that ID or label: pick one from `{listing}`")
    if len(matches) > 1:
        ids = ", ".join(row[key] for row in matches[:5])
        raise LaneError(f"--workspace {value}: {len(matches)} {what}s have that label ({ids}): pass the ID")
    return matches[0][key]


# The lane engine's provider interface: mux_provider.LaneProvider (Provider and a lane's agents), its one definition.
LaneBackend = LaneProvider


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


def pane_ids(rows: Iterable[object]) -> set[str]:
    """The pane IDs of a provider's panes() rows: a malformed row (not a dict, no non-empty string `pane_id`) has
    none, so it never matches a record without one."""
    return {pane for row in rows if isinstance(row, dict) and isinstance(pane := row.get("pane_id"), str) and pane}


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
        self._own_error: dict[str, str] = {}

    def live(self, name: str) -> set[str] | None:
        if name not in self._live:
            try:
                self._live[name] = pane_ids(named(name).panes())
            except LaneError:
                self._live[name] = None
        return self._live[name]

    def own(self, name: str) -> dict | None:
        if name not in self._own:
            try:
                self._own[name] = named(name).own_pane()
            except LaneError as error:
                self._own[name] = None
                self._own_error[name] = str(error)
        return self._own[name]

    def own_error(self, name: str) -> str | None:
        """Why own(name) found no pane: that multiplexer's error (None before own(name), or when it found one)."""
        return self._own_error.get(name)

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
    """The backend of a lane by its start record here, else the current one (a LaneError,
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
