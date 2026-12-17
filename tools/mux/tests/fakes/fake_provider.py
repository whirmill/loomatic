"""The in-memory fake provider (mux_provider.Provider) the generic suites run against, in process.

FakeProvider keeps its workspaces, panes, notices and sidebar reports in memory and records every call (`calls`), so
a generic suite (mux-job's core, lane-heavy's sidebar status, the notifier) asserts what it asked of the multiplexer
without a subprocess fake. Its capabilities are given (default: none, as a provider with no native extra), so one
scenario runs with and without a capability. open_pane starts nothing: the suite drives the runner itself, and
`opened` keeps the argv and env it was given. A pane can be moved to a new ID (move), as herdr-layout moves a Herdr
pane, closed behind the provider's back (vanish), or its ID given to a new pane (reuse), as Herdr reuses pane IDs: the
new pane is another instance (pane_instance), from the same counter as the IDs. The provider contract suite
(tests/tools/test_mux_provider_contract.py) checks the real providers against their subprocess fakes; this one only
stands in for them, and keeps the same contract (mux_provider.Provider's docstring; the contract suite runs its
agreement cases over it too): a gone pane raises the provider's error where a real one would, never a KeyError.

It is a mux_provider.LaneProvider too, so the generic lane suites (tests/lane/test_lane_generic.py) run the lane engine
in process against it: a pane's agent has a state (`agent`, "unknown" until one is set), a note (a dialog's text or a
harness error), a lane name (start_agent), and the states it moves through next (`steps`: submit takes the first, else
"working"; wait_state follows them until one ends the wait). `streams=False` stands for a provider without an event
stream here.
"""
from __future__ import annotations

import itertools
from collections.abc import Mapping
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any, Self

from mux_provider import (EVENTS_UNAVAILABLE, WORKSPACE_GONE, ErrorFactory, Event, Host, HostListing, Ids, Pane,
                          ProviderError, Wakeup, coded_error, pick_workspace)
from mux_shared import Capability


@dataclass
class FakePane:
    pane_id: str
    label: str
    workspace: str
    argv: list[str] = field(default_factory=list)
    env: dict[str, str] = field(default_factory=dict)
    cwd: str = ""
    typed: str = ""
    keys: list[str] = field(default_factory=list)
    screen: str = ""
    agent: str | None = None
    note: str | None = None  # what a blocked agent's dialog, or a settled agent's error, says
    agent_name: str | None = None  # the agent's name, as Herdr names a lane's after it (start_agent names it)
    kind: str | None = None
    steps: list[str] = field(default_factory=list)  # the states the agent moves through next (submit, wait_state)
    prompts: list[str] = field(default_factory=list)  # what submit gave it
    pid: int = 4242  # its harness's PID (shell_pid)
    busy: bool = False  # a program, not the pane's shell, holds its foreground
    instance: int = 0  # which pane holds the ID (pane_instance): a new one for an ID given out again (reuse)


class FakeStream:
    """The provider's `pending` events about its panes, in order. next() never blocks: with nothing pending it returns
    None at once, so a Wakeup given to wake_on (kept as `waker`) has no wait to end."""

    waker: Wakeup | None = None

    def __init__(self, provider: FakeProvider, panes: list[str]) -> None:
        self.provider, self.followed = provider, set(panes)

    def wake_on(self, waker: Wakeup) -> None:
        self.waker = waker

    def follow(self, panes: list[str]) -> bool:
        self.followed = set(panes)
        return True

    def __enter__(self) -> Self:
        return self

    def __exit__(self, *_: object) -> None:
        pass

    def next(self, timeout: float) -> Event | None:
        while self.provider.pending:
            event = self.provider.pending.pop(0)
            if event.panes & self.followed:
                return event
        return None


class FakeLayout:
    """mux_layout_plan.LayoutBackend in memory: each workspace's tabs as layout trees (the panes' order), the moves
    applied to them, the focus kept."""

    scope = "workspace"

    def __init__(self, provider: FakeProvider) -> None:
        self.provider = provider
        self.tabs: dict[str, Any] = {}  # tab ID -> its tree
        self.labels: dict[str, str] = {}  # tab ID -> its label
        self.focused: str | None = None

    def fail(self, message: str) -> Exception:
        return self.provider.error(message, None)

    def add_tab(self, tab: str, tree: Any, label: str = "") -> None:
        self.tabs[tab], self.labels[tab] = tree, label

    def tab_of(self, main: str) -> str:
        from mux_layout_plan import leaves

        found = next((tab for tab, tree in self.tabs.items() if main in leaves(tree)), None)
        if found is None:
            raise self.fail(f"{main} is in no fake tab")
        return found

    def tab_leaves(self, tab: str) -> list[str]:
        from mux_layout_plan import leaves

        return leaves(self.tabs[tab])

    def area(self, tab: str, main: str) -> Any:
        from mux_layout_plan import Area

        return Area(200, 60)

    def arrange(self, tab: str, main: str, target: Any) -> None:
        self.tabs[tab] = target

    def offload(self, tab: str, others: list[str]) -> None:
        from mux_layout_plan import leaves

        main = next(pane for pane in leaves(self.tabs[tab]) if pane not in others)
        self.tabs[tab] = main
        for pane in others:
            self.add_tab(f"t-{pane}", pane, self.provider.table[pane].label if pane in self.provider.table else "")

    def other_tabs(self, main: str) -> dict[str, str]:
        home = self.tab_of(main)
        return {tab: self.labels.get(tab, "") for tab in self.tabs if tab != home}

    def tab_panes(self, tab_id: str) -> list[str]:
        return self.tab_leaves(tab_id)

    def bring(self, main: str, incoming: list[str]) -> None:
        from mux_layout_plan import leaves, plan

        home = self.tab_of(main)
        for tab in [tab for tab in self.tabs if tab != home]:
            left = [pane for pane in leaves(self.tabs[tab]) if pane not in incoming]
            if left:
                from mux_layout_plan import chain

                self.tabs[tab] = chain(left, "right")
            else:
                del self.tabs[tab]
        others = [pane for pane in leaves(self.tabs[home]) if pane != main] + incoming
        self.tabs[home] = plan("main-left", main, others, self.area(home, main))

    def gather_destination(self, source: str, target: str) -> str:
        from mux_layout_plan import pick

        home = self.tab_of(source)
        panes = {pane: (self.provider.table[pane].label if pane in self.provider.table else "")
                 for tab in self.tabs if tab != home for pane in self.tab_leaves(tab)}
        self.source = home
        return pick(self, "a pane of another tab of this workspace", target, panes)

    def source_panes(self, source: str) -> list[str]:
        return self.tab_leaves(self.source)

    def focus(self, pane: str) -> None:
        self.focused = pane

    def open_preset(self, preset: Any, main: str) -> str:
        return f"opened {getattr(preset, 'name', preset)}"


class FakeProvider:
    """mux_provider.Provider in memory. `error` is the calling tool's error factory (message, code)."""

    name: str = "fake"
    label: str = "Fake"
    place: str = "pane"
    workspace_metavar: str = "WORKSPACE"
    pane_env: str = "FAKE_PANE_ID"
    pane_noun: str = "pane"
    id_keys: tuple[str, ...] = ("pane_id", "workspace_id")

    def __init__(self, capabilities: frozenset[Capability] = frozenset(), error: ErrorFactory = ProviderError,
                 own: str | None = None, workspaces: Mapping[str, str] | None = None) -> None:
        self.capabilities = capabilities
        self.error = error
        self.own = own  # this process's pane ID, None outside one
        self.workspaces_by_id = dict(workspaces or {"ws1": "work"})  # ID -> label (workspaces() lists them)
        self.table: dict[str, FakePane] = {}  # its panes by ID (panes() lists them)
        self.calls: list[tuple[Any, ...]] = []
        self.notices: list[tuple[str, str, str, bool, bool]] = []
        self.sidebar: list[dict[str, Any]] = []
        self.hosts: list[Host] = []
        self.pending: list[Event] = []
        self.prepared = 0
        self.serial = itertools.count(1)
        self.tabs = FakeLayout(self)  # the layout of its tabs (layout())
        self.streams = True  # whether its event stream can be used here
        self.server = "fake:server-1"  # server_id

    def _call(self, *call: Any) -> None:
        self.calls.append(call)

    def _pane(self, pane: str) -> FakePane:
        """The pane, or the provider's error as a real provider raises it for a gone one."""
        found = self.table.get(pane)
        if found is None:
            raise coded_error(self.error, f"no fake pane {pane}", "pane_not_found")
        return found

    pane_format = "{workspace}:p{serial}"  # its pane IDs (Herdr's form; "block:{serial:02d}" stands in for Rex's)

    def add_pane(self, label: str, workspace: str = "ws1", **fields: Any) -> str:
        serial = next(self.serial)
        pane = self.pane_format.format(workspace=workspace, serial=serial)
        self.table[pane] = FakePane(pane, label, workspace, **{"instance": serial, **fields})
        return pane

    def reuse(self, pane: str, label: str, workspace: str = "ws1", **fields: Any) -> str:
        """Give the ID `pane` (its pane gone, or replaced) to a new pane, as Herdr does after a restart: another
        instance."""
        self.table[pane] = FakePane(pane, label, workspace, **{"instance": next(self.serial), **fields})
        return pane

    def move(self, pane: str) -> str:
        """Give the pane a new ID (herdr-layout moving it)."""
        moved = self.pane_format.format(workspace=self.table[pane].workspace, serial=next(self.serial))
        self.table[moved] = self.table.pop(pane)
        self.table[moved].pane_id = moved
        return moved

    def vanish(self, pane: str) -> None:
        self.table.pop(pane, None)

    # identity and workspaces
    def own_ids(self) -> Ids:
        return {"pane_id": self.own} if self.own else {}

    def own_workspace(self) -> str:
        self._call("own_workspace")
        if not self.own:
            raise self.error("not in a fake pane: pass --workspace", None)
        pane = self.table.get(self.own)
        return pane.workspace if pane else next(iter(self.workspaces_by_id))

    def resolve_workspace(self, target: str) -> str:
        self._call("resolve_workspace", target)
        rows = [{"workspace_id": key, "label": label} for key, label in self.workspaces_by_id.items()]
        return pick_workspace(rows, target, "workspace_id", "fake workspace", "fake workspaces", self.error)

    def workspaces(self) -> dict[str, str]:
        self._call("workspaces")
        return dict(self.workspaces_by_id)

    def server_id(self) -> str:
        self._call("server_id")
        return self.server

    def pane_instance(self, pane: str) -> str | None:
        self._call("pane_instance", pane)
        found = self.table.get(pane)
        return f"fake-{found.instance}" if found is not None else None

    # panes
    def open_pane(self, workspace: str, label: str, cwd: Path, argv: list[str], env: Mapping[str, str]) -> Ids:
        self._call("open_pane", workspace, label)
        if workspace not in self.workspaces_by_id:
            raise coded_error(self.error, f"no fake workspace {workspace}", WORKSPACE_GONE)
        pane = self.add_pane(label, workspace, argv=list(argv), env=dict(env), cwd=str(cwd))
        return {"pane_id": pane, "workspace_id": workspace}

    def open_workspace(self, workspace_label: str, label: str, cwd: Path, argv: list[str],
                       env: Mapping[str, str]) -> Ids:
        self._call("open_workspace", workspace_label, label)
        workspace = f"ws{len(self.workspaces_by_id) + 1}"
        while workspace in self.workspaces_by_id:
            workspace += "x"
        self.workspaces_by_id[workspace] = workspace_label
        pane = self.add_pane(label, workspace, argv=list(argv), env=dict(env), cwd=str(cwd))
        return {"pane_id": pane, "workspace_id": workspace}

    def locate(self, ids: Mapping[str, Any], label: str) -> Ids | None:
        self._call("locate", ids.get("pane_id"), label)
        pane = self.table.get(str(ids.get("pane_id")))
        if pane is not None and pane.label == label:
            return dict(ids)
        for other in self.table.values():  # moved: the one pane with the label (the fake's own identity)
            if other.label == label and other.pane_id != ids.get("pane_id") and label:
                return {**ids, "pane_id": other.pane_id, "workspace_id": other.workspace}
        return None

    def pane_alive(self, pane: str) -> bool:
        self._call("pane_alive", pane)
        return pane in self.table

    def pane_busy(self, pane: str) -> bool:
        self._call("pane_busy", pane)
        return bool(self.table[pane].busy) if pane in self.table else False

    def list_panes(self, workspace: str | None = None) -> list[Pane]:
        self._call("list_panes", workspace)
        return [Pane(pane.pane_id, pane.label, None, pane.workspace) for pane in self.table.values()
                if workspace is None or pane.workspace == workspace]

    def close_pane(self, pane: str) -> None:
        self._call("close_pane", pane)
        self.table.pop(pane, None)

    def describe(self, pane: str) -> tuple[str, str]:
        self._call("describe", pane)
        found = self.table.get(pane)
        return (self.workspaces_by_id.get(found.workspace, ""), found.label) if found else ("", "")

    # input and screen
    def send_text(self, pane: str, text: str) -> None:
        self._call("send_text", pane, text)
        self._pane(pane).typed += text

    def send_keys(self, pane: str, *keys: str) -> None:
        """Press keys in a pane, or in the lane's agent (a lane name, as the lane engine's providers take one)."""
        self._call("send_keys", pane, *keys)
        found = self.lane_pane(pane)
        if found is None:
            raise coded_error(self.error, f"fake send-keys failed (pane_not_found): {pane}", "pane_not_found")
        found.keys += keys

    def capture(self, pane: str, lines: int | None = None) -> str:
        self._call("capture", pane, lines)
        text = self._pane(pane).screen.rstrip("\n")
        return "\n".join(text.splitlines()[-lines:]) if lines else text

    # agents and events
    def agent_state(self, pane: str) -> str | None:
        self._call("agent_state", pane)
        return self.table[pane].agent if pane in self.table else None

    def named_agent_state(self, name: str) -> str | None:
        self._call("named_agent_state", name)
        return next((pane.agent for pane in self.table.values() if name and pane.agent_name == name), None)

    def events(self, panes: list[str]) -> FakeStream:
        self._call("events", tuple(panes))
        if not self.streams:
            raise coded_error(self.error, "fake events: no event stream here", EVENTS_UNAVAILABLE)
        return FakeStream(self, panes)

    # outputs
    def notify(self, title: str, body: str, *, sound: str = "request", here: bool = False,
               whole: bool = False) -> None:
        self._call("notify", title)
        self.notices.append((title, body, sound, here, whole))

    def sidebar_status(self, ids: Mapping[str, Any], label: str, source: str, state: str, text: str = "", *,
                       record: str | None = None, badge: str = "", title: str = "") -> None:
        self._call("sidebar_status", state)
        self.sidebar.append({"pane": ids.get("pane_id"), "ids": dict(ids), "label": label, "source": source, "state": state,
                             "text": text, "record": record, "badge": badge, "title": title})

    def prepare_notify(self) -> None:
        self.prepared += 1

    # layout
    def layout(self, main: str) -> FakeLayout:
        self._call("layout", main)
        return self.tabs

    # machines
    def list_hosts(self, timeout: float = 30.0, env: Mapping[str, str] | None = None) -> HostListing:
        return HostListing("fake", "fake hosts", "listed", None, tuple(self.hosts))

    # presentation
    def where(self, label: str, ids: Mapping[str, Any]) -> str:
        return f"pane {label} ({ids.get('pane_id')}, workspace {ids.get('workspace_id')})"

    def read_hint(self, pane: Pane, workspace: str) -> tuple[str, str]:
        return f"pane {pane.pane_id}", f"fake read {pane.pane_id}"

    def agent_read_hint(self, name: str, machine: str | None = None) -> str:
        return f"fake read {name}" + (f" on {machine}" if machine else "")

    def child_env(self) -> dict[str, str]:
        return {"FAKE_CLI": "/fake/cli"}

    # lanes (mux_provider.LaneProvider) -----------------------------------------------------------------------------
    unresponsive: str = "fake_unresponsive"
    restores_identity: bool = False
    listing_s: float = 0.0  # how long panes() takes to list (a slow server: past a caller's timeout)

    def lane_pane(self, target: str, record: Mapping[str, Any] | None = None) -> FakePane | None:
        """The pane a lane name or pane ID stands for (the record's pane first), None once it is gone."""
        for candidate in ((record or {}).get("pane_id"), target):
            if isinstance(candidate, str) and candidate in self.table:
                return self.table[candidate]
        return next((pane for pane in self.table.values() if pane.agent_name == target), None)

    def add_lane(self, lane: str, *, agent: str = "idle", workspace: str = "ws1", **fields: Any) -> str:
        """A pane whose agent is lane `lane`, already started: its pane ID."""
        pane = self.add_pane(lane, workspace, agent=agent, agent_name=lane, **fields)
        return pane

    def own_pane(self) -> dict:
        self._call("own_pane")
        pane = self.table.get(self.own or "")
        if pane is None:
            raise self.error("cannot find your own fake pane: pass --workspace", None)
        return {"pane_id": pane.pane_id, "tab_id": None, "workspace_id": pane.workspace, "label": pane.label}

    def panes(self, timeout: float | None = None, local: bool = False) -> list[dict]:
        """Its panes; a listing that takes longer (`listing_s`) than `timeout` is the `unresponsive` error, as a real
        provider's past its bound (no wait: the fake takes no time)."""
        self._call("panes", local, timeout)
        if timeout is not None and self.listing_s > timeout:
            raise coded_error(self.error, f"fake pane list failed ({self.unresponsive})", self.unresponsive)
        return [{"pane_id": pane.pane_id, "label": pane.label} for pane in self.table.values()]

    def look(self, lane: str, *, restore: bool = True,
             record: dict | None = None) -> tuple[str | None, str | None, str | None, str | None]:
        self._call("look", lane)
        pane = self.lane_pane(lane, record)
        if pane is None:
            return None, None, "agent_not_found", None
        return pane.pane_id, pane.agent or "unknown", None, pane.note

    def restore_identity(self, lane: str, record: dict | None = None) -> bool:
        return False

    def agent_name(self, pane: str, local: bool = False) -> str | None:
        return self._pane(pane).agent_name

    def named_agent(self, name: str) -> str | None:
        return next((pane.pane_id for pane in self.table.values() if pane.agent_name == name), None)

    def wait_state(self, target: str, until: tuple[str, ...] | None,
                   timeout_ms: int) -> tuple[str | None, str | None]:
        """Until the agent is in one of `until` (None: settled, idle or done), following its `steps`; a blocked
        agent ends a wait for work; a settled one with a note is "failed"; no step left is the timeout."""
        self._call("wait_state", target, until)
        pane = self.lane_pane(target)
        if pane is None:
            return None, "pane_gone"
        wanted = until or ("idle", "done")
        while True:
            state = pane.agent
            if state in wanted or (state == "blocked" and "working" in wanted):
                if state == "blocked":
                    return state, pane.note
                if until is None and pane.note:
                    return "failed", pane.note
                return state, None
            if not pane.steps:
                return None, "timeout"
            pane.agent = pane.steps.pop(0)

    def submit(self, lane: str, text: str) -> tuple[str | None, str, str | None]:
        self._call("submit", lane)
        pane = self.lane_pane(lane)
        if pane is None:
            return f"{self.label} lane {lane}: the prompt failed (agent_not_found). Inspect the lane and its pane.", "", None
        if pane.agent == "blocked":
            return (f"{self.label} lane {lane} is waiting on a dialog, nothing was sent. Read the dialog in full.",
                    "", None)
        pane.prompts.append(text)
        pane.typed += text
        pane.agent = pane.steps.pop(0) if pane.steps else "working"
        return None, "", "blocked" if pane.agent == "blocked" else "working"

    def screen_text(self, lane: str, lines: int | None) -> tuple[str | None, str | None]:
        pane = self.lane_pane(lane)
        if pane is None:
            return None, "agent_not_found"
        text = pane.screen.rstrip("\n")
        return ("\n".join(text.splitlines()[-lines:]) + "\n" if lines else text + "\n"), None

    def screen_lines(self, name: str) -> list[str] | None:
        text, _ = self.screen_text(name, None)
        return None if text is None else [" ".join(line.split()) for line in text.splitlines() if line.strip()]

    def shell_pid(self, pane: str) -> int:
        return self._pane(pane).pid

    def open_lane(self, name: str, workspace: str, cwd: str, created: dict | None, *, moved_cwd: bool,
                  env: dict[str, str], argv: list[str], generation: str) -> dict:
        self._call("open_lane", name, workspace)
        if created:
            pane = created["root_pane"]["pane_id"]
            self._pane(pane).label = name
        else:
            if workspace not in self.workspaces_by_id:
                raise coded_error(self.error, f"no fake workspace {workspace}", "workspace_not_found")
            pane = self.add_pane(name, workspace, argv=list(argv), env=dict(env), cwd=cwd)
        return {"tab": {"tab_id": f"tab-{pane}"}, "root_pane": {"pane_id": pane}}

    def start_agent(self, name: str, kind: str, pane: str, env: dict[str, str], argv: list[str]) -> None:
        self._call("start_agent", name, kind, pane)
        found = self._pane(pane)
        found.agent_name, found.kind, found.argv = name, kind, list(argv)
        found.env.update(env)
        found.agent = found.agent or "idle"
        if found.agent == "blocked":
            raise coded_error(self.error, f"{name} stopped on a dialog ({found.note or 'blocked'}) (agent_not_ready)",
                              "agent_not_ready")

    def close_lane(self, pane: str) -> None:
        self._call("close_lane", pane)
        if pane not in self.table:
            raise coded_error(self.error, "fake pane close failed (pane_not_found)", "pane_not_found")
        self.table.pop(pane)

    def notice(self, title: str, body: str, *, sound: bool = True, timeout: float | None = None) -> str | None:
        self._call("notice", title)
        self.notices.append((title, body, "request" if sound else "", False, False))
        return None

    def events_unavailable(self) -> str | None:
        return None if self.streams else "no fake event stream here"

    def check_events(self) -> None:
        if not self.streams:
            raise coded_error(self.error, "no fake event stream here", EVENTS_UNAVAILABLE)
