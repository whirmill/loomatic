"""The provider interface: what the generic mux tools ask of a terminal multiplexer (docs/mux.md, Providers).

Rex and Herdr are two providers of one interface, Provider (a typed Protocol): RexProvider (mux_rex/provider.py) and
HerdrProvider (mux_herdr/provider.py) are thin adapters over their CLIs, and the generic logic of mux-job,
mux-service, lane-heavy's sidebar status, the notifier and the lane guard (mux_lane.guard, the handler of Herdr's
pane-state hook) calls only these members; mux-layout through Provider.layout, and the lane engine through LaneProvider (below).
Its primitives:

- identity: own_ids (this process's terminal, from its environment), own_workspace, resolve_workspace, workspaces
  (every workspace's ID and label), server_id (the server whose pane IDs these are), pane_instance (the pane that
  holds an ID now, which a later pane given the same ID never shares);
- panes: open_pane (a pane, in Rex terms a window, in a session or workspace, running a command), open_workspace (a new
  workspace whose one pane runs a command), locate (a recorded pane, wherever it moved; None once it is gone),
  pane_alive, pane_busy (a program, not the pane's shell, holds its foreground), list_panes, close_pane, describe (its
  workspace's and its own label);
- input and screen: send_text, send_keys, capture;
- agents: agent_state, named_agent_state (by the agent's name), events (the event stream about some panes);
- outputs: notify (a notification to the user), sidebar_status (a program's status beside its pane);
- layout: layout (the tab layout around a pane: mux_layout_plan.LayoutBackend, which mux-layout's commands run on);
- machines: list_hosts (the saved machines this provider reaches: `mux hosts --json`'s host records, schema 1;
  mux_dispatch/hosts.py lists both providers' through it);
- presentation: where, read_hint, agent_read_hint (the command that reads a named agent, for a notice), child_env.

The lane engine asks more of a lane's multiplexer: LaneProvider, the Provider primitives and its agents (look, submit,
wait_state, open_lane, start_agent, ...), which the lane engine's providers (mux_lane/backend_rex.py's RexBackend, a
RexProvider; backend_herdr.py's HerdrBackend, a HerdrProvider) and the tests' FakeProvider keep.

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
from collections.abc import Callable, Mapping
from dataclasses import dataclass, field
from datetime import datetime
from pathlib import Path
from typing import TYPE_CHECKING, Any, Protocol, Self

import mux_shared
from mux_shared import Capability, Host, HostListing, host_listing_json  # noqa: F401  (the machine registry's records)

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
    """The multiplexer's code of a provider error, whatever factory built it: its `mux_code` (coded), else a textual
    `code` (a factory that keeps the code there, ProviderError's; never a LaneError's exit status)."""
    if (code := getattr(error, "mux_code", None)) is not None:
        return str(code)
    code = getattr(error, "code", None)
    return code if isinstance(code, str) else None


def coded(failure: Exception, code: str | None) -> Exception:
    """`failure` (what the provider's error factory built) with the multiplexer's `code` readable by code_of: its
    `mux_code`, and its `code` too where the factory left none (the lane engine's LaneError keeps its exit status
    there)."""
    failure.mux_code = code  # type: ignore[attr-defined]
    if getattr(failure, "code", None) is None:
        failure.code = code  # type: ignore[attr-defined]
    return failure


def coded_error(error: ErrorFactory, message: str, code: str | None) -> Exception:
    """What a provider raises: its error factory's `error(message, code)`, with `code` readable by code_of whatever
    the factory kept (coded)."""
    return coded(error(message, code), code)


@dataclass(frozen=True)
class Pane:
    """One row of list_panes: the pane (a Rex block, a Herdr pane), its label, its window or tab and workspace.

    On Rex a pane the provider opened is a window with one block, labeled on the window: `label` is the window's."""

    pane_id: str | None
    label: str | None
    window_id: str | None = None
    workspace_id: str | None = None


WORKSPACE_GONE = "workspace_not_found"  # the code of open_pane's error when its workspace no longer exists
EVENTS_UNAVAILABLE = "events_unavailable"  # the code of an event stream's failure: it cannot be used, or it ended


@dataclass
class Event:
    """One event about some panes.

    kind "state": the agent in `panes` reports `state` (`note`: a harness error or dialog text, where the provider
    reports one: Rex); kind "changed": the panes exited, closed or moved (`moved`: a Herdr pane move; `closed`: a Rex
    block closed; `destroyed`: the Rex session destroyed, whose blocks may be among `panes` with no `block_closed` of
    their own), so the caller asks again where and in what state each pane's agent is. `updated_at`: when the
    harness made the report (Rex's record time, timezone-aware; None on Herdr)."""

    kind: str
    panes: set[str] = field(default_factory=set)
    state: str | None = None
    note: str | None = None
    moved: bool = False
    closed: bool = False
    updated_at: datetime | None = None
    destroyed: str | None = None


class Wakeup(Protocol):
    """What wakes a caller blocked on an event stream (mux_lane.events.Waker, a self-pipe): readable once set."""

    def fileno(self) -> int: ...

    def clear(self) -> None: ...


class EventStream(Protocol):
    """A provider's event stream about some panes (RexStream, HerdrStream, the tests' FakeStream), a context manager
    (leaving it ends the stream).

    next(timeout) waits up to `timeout` seconds for one event about the panes and returns it, None when none came in
    time or a Wakeup given to wake_on was set; it raises the provider's error with code EVENTS_UNAVAILABLE when the
    stream ended or failed (the caller then asks again, or polls). Opening the stream (Provider.events) raises the same
    when it cannot be used here. wake_on(wakeup) lets `wakeup` end a next() at once; a stream that cannot (a Herdr
    event module that predates it) leaves next() to its timeout, and has no `waker` attribute set. A stream may also
    have `follow(panes) -> bool` (Rex: be about other panes on the same stream)."""

    def __enter__(self) -> Self: ...

    def __exit__(self, *_: object) -> None: ...

    def next(self, timeout: float) -> Event | None: ...

    def wake_on(self, waker: Wakeup) -> None: ...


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
    - A gone pane: locate None, pane_alive False, pane_instance None, close_pane nothing, describe ('', ''),
      agent_state None; send_text, send_keys and capture raise the provider's error.
    - "Alive" is the pane's ID only: pane_alive says whether the multiplexer still has a pane with that ID, not
      whether its program still runs (a Rex block may stay open after its program exits) nor whether it is still
      the one recorded (Herdr reuses pane IDs). Only locate proves a recorded pane is still the program's; close
      what locate found, never a pane by a recorded ID alone.
    - Instances: (server_id, pane ID, pane_instance) names one pane for its whole life. pane_instance differs for a
      pane that is later given the same ID (Herdr after a restart), so a record keyed by it goes stale with the pane.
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

    def server_id(self) -> str:
        """The multiplexer server this provider talks to, as a stable string: the namespace its pane IDs are unique in
        (Rex: the server's host_id, the same across its restarts, else its instance_id; Herdr: its session's socket
        path). No secret in it; the provider's error when it cannot tell."""
        ...

    def pane_instance(self, pane: str) -> str | None:
        """The identity of the pane that holds the ID `pane` now, never shared by a pane later given the same ID (Rex:
        the block ID itself, since Rex does not hand a block's ID to another; Herdr: its shell's PID and that
        process's start time, which follow a pane herdr-layout moves to a new ID); None once the pane is gone. The
        provider's error when the multiplexer cannot tell."""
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
        """The event stream about `panes` (EventStream); the provider's error with code EVENTS_UNAVAILABLE when it
        cannot be used here."""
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
    def list_hosts(self, timeout: float = 30.0, env: Mapping[str, str] | None = None) -> HostListing:
        """The saved machines this provider reaches (`mux hosts --json`'s host records), bounded at `timeout` seconds
        and mux_shared.MAX_LISTING_BYTES of output, never connecting to a machine nor starting a server; a failure is
        the listing's status ("missing", "failed"), never raised. `env` (default os.environ): where its CLI is looked
        for (the seam's variables, else its PATH, os.defpath without one) and the listing command's environment."""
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


class LaneProvider(Provider, Protocol):
    """What the lane engine (mux_lane) asks of a lane's multiplexer: every Provider primitive, and its agents (a lane's
    harness: docs/mux.md, lane on Rex; the Herdr provider is the reference). The lane engine's providers are
    mux_lane/backend_rex.py's RexBackend (a RexProvider) and backend_herdr.py's HerdrBackend (a HerdrProvider), built
    for the tool "lane" with its error factory (mux_lane.events.provider_error: a LaneError, an event stream's failure
    EventsUnavailable); their calls take the lane's route (a lane on another machine). The tests' in-memory
    FakeProvider keeps it too, so the generic lane suites run in process against it.

    `target` and `lane` name a lane (its agent's name on Herdr; its start record's block on Rex) or a pane ID; a
    `record` is the lane's start record, read when not given. Every failure is the factory's error, the multiplexer's
    code at the end of its message where it has one ("... failed (pane_not_found)").

    - identity: own_pane (the caller's pane: {pane_id, tab_id, workspace_id, label}, or the error saying to pass
      --workspace), panes (the live panes as {pane_id, label} rows; `local`: this machine's server, not the lane's;
      `timeout`: one bound, in seconds, for every multiplexer call of the listing together, past which it is the
      `unresponsive` error).
    - agents: look ((pane, state, error, note) of the lane's agent now: note is a harness error or a dialog's text
      where the provider knows it; error "agent_not_found" once it is gone), restore_identity (give a restarted
      harness its lane name back: `restores_identity` says whether the provider names agents at all), agent_name (the
      lane in a pane), named_agent (the pane of the live agent so named), wait_state (until the agent is in one of
      `until`, None meaning settled: (state, None or the dialog's text) or (None, error): timeout, pane_gone,
      `unresponsive`), submit ((refusal or None, a note for the outcome, what the submission showed: working,
      blocked, exited or unconfirmed; None when nothing was sent)), screen_lines and screen_text (the lane's recent
      screen; never the multiplexer's error answer as a screen), send_keys (Provider's, a lane name taken too),
      shell_pid (the PID its harness runs under).
    - lifecycle: open_lane (the lane's pane labeled after the lane: {"tab": {"tab_id"}, "root_pane": {"pane_id"}}),
      start_agent (its harness in that pane, named after the lane: "agent_not_ready" in the error when it stops on a
      dialog), close_lane (close the lane's pane: the error, ending "(pane_not_found)", for one already gone, unlike
      Provider.close_pane), notice (a notification on this machine: None when shown, else why not; `sound`: with its
      sound).
    - events: events_unavailable (why the event stream cannot be used here, None when it may be), check_events (raise
      the stream's failure, EventsUnavailable, when it cannot); the stream itself is Provider.events.
    """

    unresponsive: str  # the error code of a call the multiplexer did not answer in time
    restores_identity: bool  # a look gives a restarted harness its lane name back (`send` looks first)

    # identity
    def own_pane(self) -> dict: ...

    def panes(self, timeout: float | None = None) -> list[dict]: ...

    # agents
    def look(self, lane: str, *, restore: bool = True,
             record: dict | None = None) -> tuple[str | None, str | None, str | None, str | None]: ...

    def restore_identity(self, lane: str, record: dict | None = None) -> bool: ...

    def agent_name(self, pane: str) -> str | None: ...

    def named_agent(self, name: str) -> str | None: ...

    def wait_state(self, target: str, until: tuple[str, ...] | None,
                   timeout_ms: int) -> tuple[str | None, str | None]: ...

    def submit(self, lane: str, text: str) -> tuple[str | None, str, str | None]: ...

    def screen_lines(self, name: str) -> list[str] | None: ...

    def screen_text(self, lane: str, lines: int | None) -> tuple[str | None, str | None]: ...

    def shell_pid(self, pane: str) -> int: ...

    # lifecycle
    def open_lane(self, name: str, workspace: str, cwd: str, created: dict | None, *, moved_cwd: bool,
                  env: dict[str, str], argv: list[str], generation: str) -> dict: ...

    def start_agent(self, name: str, kind: str, pane: str, env: dict[str, str], argv: list[str]) -> None: ...

    def close_lane(self, pane: str) -> None: ...

    def notice(self, title: str, body: str, *, sound: bool = True, timeout: float | None = None) -> str | None: ...

    # events
    def events_unavailable(self) -> str | None: ...

    def check_events(self) -> None: ...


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
