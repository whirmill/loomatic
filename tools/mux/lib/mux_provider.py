"""The provider interface: what the generic mux tools ask of a terminal multiplexer (docs/mux.md, Providers).

Rex and Herdr are two providers of one interface, Provider (a typed Protocol): RexProvider (mux_rex/provider.py) and
HerdrProvider (mux_herdr/provider.py) are thin adapters over their CLIs, and the generic logic of mux-job,
mux-service, lane-heavy's sidebar status, the notifier and the lane guard (mux_lane.guard, the handler of Herdr's
pane-state hook) calls only these members (mux-layout and the rest of the lane engine follow in later phases of #211).
Its primitives:

- identity: own_ids (this process's terminal, from its environment), own_workspace, resolve_workspace, workspaces
  (every workspace's ID and label);
- panes: open_pane (a pane, in Rex terms a window, in a session or workspace, running a command), open_workspace (a new
  workspace whose one pane runs a command), locate (a recorded pane, wherever it moved; None once it is gone),
  pane_alive, pane_busy (a program, not the pane's shell, holds its foreground), list_panes, close_pane, describe (its
  workspace's and its own label);
- input and screen: send_text, send_keys, capture;
- agents: agent_state, named_agent_state (by the agent's name), events (the event stream about some panes);
- outputs: notify (a notification to the user), sidebar_status (a program's status beside its pane);
- layout: layout (the tab layout around a pane: mux_layout_plan.LayoutBackend, which mux-layout's commands run on);
- machines: list_hosts (the saved machines this provider reaches: `mux hosts --json`'s host records, schema 1);
- presentation: where, read_hint, agent_read_hint (the command that reads a named agent, for a notice), child_env.

Native differences are declared capabilities (mux_shared.Capability, docs/mux.md's table), never emulations: has()
asks, require() refuses with exit 69 naming the gap. `mux backend set` and MUX_BACKEND choose the provider (select,
mux_dispatch.core.select_backend); provider() builds one for a tool's seam (mux_shared.SEAMS: the variables naming its
CLI). Pane IDs are Rex block IDs (`block:<id>`) or Herdr pane IDs (`w1:p2`); a pane's recorded IDs (`ids`) are the
provider's own keys (id_keys), the first naming the pane and the last its workspace. Every failure a member raises is the provider's error (the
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
from typing import TYPE_CHECKING, Any, Protocol, Self

import mux_shared
from mux_shared import Capability

if TYPE_CHECKING:
    from mux_layout_plan import LayoutBackend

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


WORKSPACE_GONE = "workspace_not_found"  # the code of open_pane's error when its workspace no longer exists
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
    """A provider's event stream about some panes, a context manager (leaving it ends the stream).

    next(timeout) waits up to `timeout` seconds for one event about the panes and returns it, None when none came in
    time; it raises the provider's error when the stream ended or failed (the caller then asks again, or polls).
    Opening the stream (Provider.events) raises the provider's error when it cannot be used here."""

    def __enter__(self) -> Self: ...

    def __exit__(self, *_: object) -> None: ...

    def next(self, timeout: float) -> Event | None: ...


class Provider(Protocol):
    """What the generic mux tools ask of a multiplexer (the module docstring lists the primitives).

    The contract every provider keeps (RexProvider, HerdrProvider, the tests' FakeProvider; the provider contract suite,
    tools/mux/tests/tools/test_mux_provider_contract.py, holds each to it):

    - Errors: a member that cannot do what it is asked raises the provider's error (`error(message, code)`), with
      the multiplexer's code where it has one (code_of: a Herdr error code, a rex exit status as text) and None when
      the call did not run or timed out. Nothing else escapes it (no KeyError, no lane-engine error). The members
      documented as silent (describe, notify, sidebar_status, prepare_notify, agent_read_hint, list_hosts'
      failures) never raise.
    - Timeouts: every multiplexer call is bounded; a bound that passes is the provider's error with code None. The
      bounds are the provider's own: 30 s a call by default, DESCRIBE_S (3 s) for describe, 5 s for Herdr's
      sidebar_status; list_hosts and EventStream.next take theirs as an argument.
    - A gone pane: locate None, pane_alive False, close_pane nothing, describe ('', ''), agent_state None;
      send_text, send_keys and capture raise the provider's error.
    - "Alive" is the pane's ID only: pane_alive says whether the multiplexer still has a pane with that ID, not
      whether its program still runs (a Rex block may stay open after its program exits) nor whether it is still
      the one recorded (Herdr reuses pane IDs). Only locate proves a recorded pane is still the program's; close
      what locate found, never a pane by a recorded ID alone.
    """

    name: str  # "rex" | "herdr": the key of NAMES, LABELS and mux_shared.CAPABILITIES
    label: str  # "Rex" | "Herdr", in messages
    place: str  # what open_pane opens, in messages: "window" (Rex) or "tab" (Herdr)
    workspace_metavar: str  # what --workspace takes: SESSION (Rex) or WORKSPACE (Herdr)
    pane_env: str  # the variable naming the caller's terminal: REX_BLOCK | HERDR_PANE_ID
    pane_noun: str  # what a pane is, in messages: "block" (Rex) or "pane" (Herdr)
    id_keys: tuple[str, ...]  # a pane's recorded IDs, the pane's own first, its workspace's last
    capabilities: frozenset[Capability]  # mux_shared.CAPABILITIES[name]

    # identity and workspaces
    def own_ids(self) -> Ids:
        """This process's terminal, from its environment only (no multiplexer call, never raises): its IDs under
        id_keys' first key, {} outside one. Herdr adds `pane_pid`, this process's PID, which is the pane's identity
        only for a process the pane's shell exec'd (open_pane's program); a child of it must not record it."""
        ...

    def own_workspace(self) -> str:
        """The ID of the workspace (a Rex session, a Herdr workspace) holding this process's terminal; the provider's
        error, saying to pass --workspace, outside one or when the multiplexer cannot tell."""
        ...

    def resolve_workspace(self, target: str) -> str:
        """The ID of the workspace `target` names, by ID first, else by its one label (pick_workspace); the
        provider's error, naming the listing command, for none or several."""
        ...

    def workspaces(self) -> dict[str, str]:
        """Every workspace (a Rex session, a Herdr workspace): its ID and its label ('' without one), in the
        multiplexer's order. The provider's error when it cannot list them."""
        ...

    # panes
    def open_pane(self, workspace: str, label: str, cwd: Path, argv: list[str], env: Mapping[str, str]) -> Ids:
        """Open a pane labeled `label` in `workspace` (an ID), never focused, running `argv` in `cwd` with `env`
        added; its IDs (every id_keys key, Herdr's pane_pid too). The provider's error when it cannot (a Herdr pane
        it opened and could not start is closed again). A workspace that no longer exists is the provider's error
        with the code WORKSPACE_GONE."""
        ...

    def open_workspace(self, workspace_label: str, label: str, cwd: Path, argv: list[str],
                       env: Mapping[str, str]) -> Ids:
        """Open a new workspace labeled `workspace_label`, never focused, whose one pane, labeled `label`, runs
        `argv` as open_pane runs it (Rex: `rex new` with that window as its first; Herdr: the workspace, the tab
        opened in it, then the workspace's initial idle shell pane closed): the pane's IDs, its new workspace's
        among them. The provider's error when it cannot."""
        ...

    def locate(self, ids: Mapping[str, Any], label: str) -> Ids | None:
        """Where the recorded pane `ids` (labeled `label`) is now: `ids` updated to its current IDs, None once it
        is gone or no longer the program's (Herdr: its label and shell PID both, following a pane herdr-layout
        moved to a new ID). The provider's error when the multiplexer cannot tell."""
        ...

    def pane_alive(self, pane: str) -> bool:
        """Whether a pane with this ID exists (the ID only: see the class docstring); the provider's error when the
        multiplexer cannot tell."""
        ...

    def pane_busy(self, pane: str) -> bool:
        """Whether a program other than the pane's shell holds its foreground (Rex: the block's foreground
        program; Herdr: a foreground process that is not the pane's shell); False once the pane is gone. The
        provider's error when the multiplexer cannot tell."""
        ...

    def list_panes(self, workspace: str | None = None) -> list[Pane]:
        """The panes of `workspace` (an ID), every workspace's when None, each with its label and workspace ID.
        On Rex a row is a window (the provider opens one block per window), labeled as the window, its pane the
        window's first block. A workspace with no pane lists none."""
        ...

    def close_pane(self, pane: str) -> None:
        """Close the pane; one already gone is no error."""
        ...

    def describe(self, pane: str) -> tuple[str, str]:
        """(its workspace's label, its own label) for a notice; ('', '') for what the multiplexer cannot say within
        DESCRIBE_S (3 s). Never raises."""
        ...

    # input and screen
    def send_text(self, pane: str, text: str) -> None:
        """Type `text` into the pane as it is (a paste on Rex, `pane send-text` on Herdr; no Enter)."""
        ...

    def send_keys(self, pane: str, *keys: str) -> None:
        """Press `keys` (key names: enter, down, esc, ...) in the pane, in order."""
        ...

    def capture(self, pane: str, lines: int | None = None) -> str:
        """The pane's recent output as plain text without trailing newlines, its last `lines` lines when given."""
        ...

    # agents and events
    def agent_state(self, pane: str) -> str | None:
        """The state the agent in the pane last reported (working, blocked, idle, done, ...); None when the pane
        runs no agent that reported one, or is gone. The provider's error when the multiplexer cannot tell."""
        ...

    def named_agent_state(self, name: str) -> str | None:
        """The state of the live agent called `name` (Herdr names a lane's agent after its lane, and the name follows
        a pane herdr-layout moved), None when no agent has that name or the provider names no agents (Rex: the start
        record is the only registry, so ask agent_state of its pane). The provider's error when the multiplexer
        cannot tell."""
        ...

    def events(self, panes: list[str]) -> EventStream:
        """The event stream about `panes` (EventStream); the provider's error when it cannot be used here."""
        ...

    # outputs
    def notify(self, title: str, body: str, *, sound: str = "request", here: bool = False,
               whole: bool = False) -> None:
        """A notification to the user (`here`: from this program's own terminal, else the caller's); never raises.
        A provider may shorten a long body (Herdr: its first and last lines, at most 400 characters); `whole` asks for
        the body as given, for a notice whose end matters (the lane guard's end with the command to type). Rex's OSC 9
        keeps its terminal limit either way."""
        ...

    def sidebar_status(self, ids: Mapping[str, Any], label: str, source: str, state: str, text: str = "", *,
                       record: str | None = None, badge: str = "",
                       title: str = "") -> None:
        """A program's status beside its pane (`state` "clear" removes it): display only, never raises (bounded:
        5 s on Herdr). `ids`/`label`: the pane (verified with locate when `label` is given); `record`: a child
        record beside the caller's own status; `badge`, `title`: what a provider without a program status shows."""
        ...

    def prepare_notify(self) -> None:
        """Before a wait detaches from the caller's terminal: keep what a later notify needs from it (Rex remembers
        the terminal in MUX_NOTICE_TTY; Herdr needs nothing). Never raises."""
        ...

    # layout
    def layout(self, main: str) -> LayoutBackend:
        """The layout of the tab holding pane `main` (mux_layout_plan.LayoutBackend: read its tree, rearrange it,
        bring panes from other tabs, open a preset), on the multiplexer's own layout interface (Rex: the control API
        through `rex api call`; Herdr: the server's socket). Its commands raise the layout's own error (its fail():
        mux-layout's LayoutError, herdr-layout's HerdrError); building it raises the provider's error where that
        interface cannot be reached (no rex; Herdr without HERDR_SOCKET_PATH)."""
        ...

    # machines
    def list_hosts(self, timeout: float = 30.0) -> HostListing:
        """The saved machines this provider reaches, bounded at `timeout` seconds; a failure is the listing's status
        ("missing", "failed"), never raised."""
        ...

    # presentation of its own IDs
    def where(self, label: str, ids: Mapping[str, Any]) -> str:
        """The recorded pane `ids` in words, for messages: its place, label and every ID."""
        ...

    def read_hint(self, pane: Pane, workspace: str) -> tuple[str, str]:
        """(the listed pane in words, the command that reads its output) for a refusal; `workspace` when the row
        names none."""
        ...

    def agent_read_hint(self, name: str, machine: str | None = None) -> str:
        """The command that reads the agent called `name` (a lane's) in full, for a notice, as typed on the
        coordinator's machine; `machine`: the saved machine (list_hosts' name) the agent runs on, None for this one.
        Herdr: `herdr [--machine M] agent read NAME --source recent-unwrapped`; Rex names no agents: `lane read NAME`
        (the lane tool reads a lane wherever it runs). No multiplexer call, never raises."""
        ...

    def child_env(self) -> dict[str, str]:
        """The seam's variable naming this provider's CLI, for a process it starts; the provider's error when there
        is no CLI."""
        ...


def pick_workspace(rows: object, target: str, key: str, what: str, listing: str,
                   error: ErrorFactory = ProviderError) -> str:
    """resolve_workspace's rule over a listing's `rows`: the row whose `key` (its ID) is `target`, else the one row
    labeled `target`; `error` naming `what` ("Rex session") and `listing` (the command that lists them) for none or
    several."""
    found = [row for row in (rows if isinstance(rows, list) else []) if isinstance(row, dict)
             and isinstance(row.get(key), str) and row[key]]
    matches = [row for row in found if row[key] == target] or [row for row in found if row.get("label") == target]
    if len(matches) == 1:
        return str(matches[0][key])
    if matches:
        ids = ", ".join(str(row[key]) for row in matches[:5])
        raise error(f"--workspace {target!r} labels more than one {what} ({ids}): pass its ID", None)
    raise error(f"no {what} {target!r} (an ID or a label: {listing})", None)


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
