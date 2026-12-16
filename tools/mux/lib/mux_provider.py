"""The provider interface: what the generic mux tools ask of a terminal multiplexer (docs/mux.md, Providers).

Rex and Herdr are two providers of one interface, Provider (a typed Protocol): RexProvider (mux_rex/provider.py) and
HerdrProvider (mux_herdr/provider.py) are thin adapters over their CLIs, and the generic logic of mux-job, lane-heavy's
sidebar status and the notifier calls only these members (mux-service, mux-layout and the lane engine follow in later
phases of #211). Its primitives:

- identity: own_ids (this process's terminal, from its environment), own_workspace, resolve_workspace;
- panes: open_pane (a pane, in Rex terms a window, in a session or workspace, running a command), locate (a recorded
  pane, wherever it moved; None once it is gone), pane_alive, list_panes, close_pane, describe (its workspace's and its
  own label);
- input and screen: send_text, send_keys, capture;
- agents: agent_state, events (the event stream about some panes);
- outputs: notify (a notification to the user), sidebar_status (a program's status beside its pane);
- machines: list_hosts (the saved machines this provider reaches: `mux hosts --json`'s host records, schema 1).

Native differences are declared capabilities (mux_shared.Capability, docs/mux.md's table), never emulations: has()
asks, require() refuses with exit 69 naming the gap. `mux backend set` and MUX_BACKEND choose the provider (select,
mux_dispatch.core.select_backend); provider() builds one for a tool's seam (mux_shared.SEAMS: the variables naming its
CLI). Pane IDs are Rex block IDs (`block:<id>`) or Herdr pane IDs (`w1:p2`); a pane's recorded IDs (`ids`) are the
provider's own keys (id_keys), the first naming the pane. Every failure a member raises is the provider's error (the
`error` factory it was built with: the calling tool's own exception), with the multiplexer's code where it has one.

Standard library only; installed as ~/.local/lib/mux/mux_provider.py (mux component).
"""
from __future__ import annotations

import importlib
import json
import subprocess
from collections.abc import Callable, Mapping
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any, Protocol, Self

import mux_shared
from mux_shared import Capability

NAMES = mux_shared.BACKEND_NAMES
LABELS = mux_shared.BACKEND_LABELS
EX_UNAVAILABLE = mux_shared.EX_UNAVAILABLE
Ids = dict[str, Any]
ErrorFactory = Callable[[str, "str | None"], Exception]


class ProviderError(Exception):
    """A provider call that failed: the message and the multiplexer's code (a Herdr error code, a rex exit status as
    text), None when it has none."""

    def __init__(self, message: str, code: str | None = None) -> None:
        super().__init__(message)
        self.code = code


def code_of(error: BaseException) -> str | None:
    """The multiplexer's code of a provider error, whatever factory built it."""
    return getattr(error, "code", None)


@dataclass(frozen=True)
class Pane:
    """One row of list_panes: the pane (a Rex block, a Herdr pane), its label, its window or tab and workspace.

    On Rex a pane the provider opened is a window with one block, labeled on the window: `label` is the window's."""

    pane_id: str | None
    label: str | None
    window_id: str | None = None
    workspace_id: str | None = None


@dataclass(frozen=True)
class Host:
    """One saved machine of one provider (`mux hosts --json`'s host record, schema 1): its name (the provider's
    label), the provider's own key for it (`id`, None without one), whether it is enabled there, and the SSH target
    that drives it (None, with the reason in `unusable`, when it has none)."""

    backend: str
    name: str
    id: str | None
    enabled: bool
    ssh_target: str | None
    unusable: str | None = None


@dataclass(frozen=True)
class HostListing:
    """One provider's listing: `command` (as messages name it), `status` "listed", "missing" (its CLI is not
    installed) or "failed" (`error` says why), and the hosts it listed."""

    backend: str
    command: str
    status: str
    error: str | None = None
    hosts: tuple[Host, ...] = ()


HOST_KINDS = {"rex": "Rex host", "herdr": "Herdr machine"}  # one saved machine of each provider, in messages


def host_listing_json(argv: list[str], backend: str, command: str, timeout: float, *,
                      missing_status: int | None = None) -> tuple[Any, HostListing | None]:
    """(the parsed JSON stdout of a listing command, None), or (None, the HostListing of its failure). Bounded at
    `timeout` seconds, stdin closed; `missing_status`: an exit status that means the CLI is not really installed
    (the managed rex shim without Rex.app exits 127). Empty output is no rows."""
    kind = HOST_KINDS[backend]
    try:
        result = subprocess.run(argv, stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=timeout)
    except FileNotFoundError:
        return None, HostListing(backend, command, "missing", f"{argv[0]} not found")
    except subprocess.TimeoutExpired:
        return None, HostListing(backend, command, "failed",
                                 f"cannot list the saved {kind}s: {command} timed out after {timeout:g} s")
    except (OSError, subprocess.SubprocessError) as error:
        return None, HostListing(backend, command, "failed", f"cannot list the saved {kind}s: {error}")
    if missing_status is not None and result.returncode == missing_status:
        return None, HostListing(backend, command, "missing", f"{argv[0]} exited {missing_status} (not installed)")
    detail = " ".join(result.stderr.split())[:200]
    if result.returncode != 0:
        return None, HostListing(backend, command, "failed",
                                 f"{command} failed: {detail or f'exit {result.returncode}'}")
    if not result.stdout.strip():
        return None, None
    try:
        return json.loads(result.stdout), None
    except ValueError:
        return None, HostListing(backend, command, "failed", f"{command} failed: its output is not JSON")


@dataclass
class Event:
    """One event about some panes: kind "state" (the agent in `panes` reports `state`) or "changed" (the panes
    exited, closed or moved: ask again where they are)."""

    kind: str
    panes: set[str] = field(default_factory=set)
    state: str | None = None


class EventStream(Protocol):
    """A provider's event stream about some panes, a context manager: next() waits up to `timeout` seconds for one
    event (None: none came)."""

    def __enter__(self) -> Self: ...

    def __exit__(self, *_: object) -> None: ...

    def next(self, timeout: float) -> Event | None: ...


class Provider(Protocol):
    """What the generic mux tools ask of a multiplexer (the module docstring lists the primitives)."""

    name: str  # "rex" | "herdr": the key of NAMES, LABELS and mux_shared.CAPABILITIES
    label: str  # "Rex" | "Herdr", in messages
    place: str  # what open_pane opens, in messages: "window" (Rex) or "tab" (Herdr)
    workspace_metavar: str  # what --workspace takes: SESSION (Rex) or WORKSPACE (Herdr)
    pane_env: str  # the variable naming the caller's terminal: REX_BLOCK | HERDR_PANE_ID
    id_keys: tuple[str, ...]  # a pane's recorded IDs, the pane's own first
    capabilities: frozenset[Capability]  # mux_shared.CAPABILITIES[name]

    # identity and workspaces
    def own_ids(self) -> Ids: ...

    def own_workspace(self) -> str: ...

    def resolve_workspace(self, target: str) -> str: ...

    # panes
    def open_pane(self, workspace: str, label: str, cwd: Path, argv: list[str], env: Mapping[str, str]) -> Ids: ...

    def locate(self, ids: Mapping[str, Any], label: str) -> Ids | None: ...

    def pane_alive(self, pane: str) -> bool: ...

    def list_panes(self, workspace: str) -> list[Pane]: ...

    def close_pane(self, pane: str) -> None: ...

    def describe(self, pane: str) -> tuple[str, str]: ...

    # input and screen
    def send_text(self, pane: str, text: str) -> None: ...

    def send_keys(self, pane: str, *keys: str) -> None: ...

    def capture(self, pane: str, lines: int | None = None) -> str: ...

    # agents and events
    def agent_state(self, pane: str) -> str | None: ...

    def events(self, panes: list[str]) -> EventStream: ...

    # outputs
    def notify(self, title: str, body: str, *, sound: str = "request", here: bool = False) -> None: ...

    def sidebar_status(self, ids: Mapping[str, Any], label: str, source: str, state: str, text: str = "", *,
                       record: str | None = None, badge: str = "",
                       title: str = "") -> None: ...

    def prepare_notify(self) -> None: ...

    # machines
    def list_hosts(self, timeout: float = 30.0) -> HostListing: ...

    # presentation of its own IDs
    def where(self, label: str, ids: Mapping[str, Any]) -> str: ...

    def read_hint(self, pane: Pane, workspace: str) -> tuple[str, str]: ...

    def child_env(self) -> dict[str, str]: ...


# The capability query ------------------------------------------------------------------------------------------

def has(provider: Provider, capability: Capability) -> bool:
    """Whether `provider` has `capability` (docs/mux.md, Capability differences)."""
    return capability in provider.capabilities


def require(provider: Provider, capability: Capability, command: str, *, prog: str | None = None) -> None:
    """Return when `provider` has `capability`; else print the gap and exit 69 (nothing changed, never emulated)."""
    if not has(provider, capability):
        mux_shared.refuse_capability(provider.name, capability, command, prog=prog)


# Choosing and building a provider ------------------------------------------------------------------------------

MODULES = {"rex": "mux_rex.provider", "herdr": "mux_herdr.provider"}
CLASSES = {"rex": "RexProvider", "herdr": "HerdrProvider"}


def select(env: Mapping[str, str]) -> str | None:
    """The provider `mux backend set` or MUX_BACKEND (or the terminal this runs in) chose, None when none did
    (mux_dispatch.core.select_backend; there is no built-in one). ValueError for a choice that names no provider."""
    from mux_dispatch.core import MuxError, select_backend

    try:
        chosen = select_backend(env)
    except MuxError as error:
        raise ValueError(str(error)) from None
    return chosen.backend if chosen else None


def terminals(env: Mapping[str, str]) -> list[tuple[str, Ids]]:
    """The providers whose terminal this process runs in, with that terminal's IDs: a Rex block (REX_BLOCK, not from a
    Herdr pane nested in it) and a live Herdr pane (HERDR_PANE_ID with its server's socket); both for a Herdr pane in
    a Rex terminal without HERDR_ENV. A program's status beside its own terminal goes to each."""
    found: list[tuple[str, Ids]] = []
    if env.get("REX_BLOCK") and env.get("HERDR_ENV") != "1":
        found.append(("rex", {"block_id": env["REX_BLOCK"]}))
    if env.get("HERDR_PANE_ID") and env.get("HERDR_SOCKET_PATH"):
        found.append(("herdr", {"pane_id": env["HERDR_PANE_ID"]}))
    return found


def provider(name: str, tool: str = "mux-job", error: ErrorFactory | None = None) -> Provider:
    """The provider called `name` for `tool`'s seam (mux_shared.SEAMS: the variables naming its CLI), raising
    `error(message, code)` (default ProviderError). KeyError for a name that is no provider."""
    module = importlib.import_module(MODULES[name])
    built: Provider = getattr(module, CLASSES[name])(tool=tool, error=error or ProviderError)
    return built
