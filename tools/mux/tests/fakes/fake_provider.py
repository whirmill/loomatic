"""The in-memory fake provider (mux_provider.Provider) the generic suites run against, in process.

FakeProvider keeps its workspaces, panes, notices and sidebar reports in memory and records every call (`calls`), so
a generic suite (mux-job's core, lane-heavy's sidebar status, the notifier) asserts what it asked of the multiplexer
without a subprocess fake. Its capabilities are given (default: none, as a provider with no native extra), so one
scenario runs with and without a capability. open_pane starts nothing: the suite drives the runner itself, and
`opened` keeps the argv and env it was given. A pane can be moved to a new ID (move), as herdr-layout moves a Herdr
pane, or closed behind the provider's back (vanish). The provider contract suite
(tests/tools/test_mux_provider_contract.py) checks the real providers against their subprocess fakes; this one only
stands in for them, and keeps the same contract (mux_provider.Provider's docstring; the contract suite runs its
agreement cases over it too): a gone pane raises the provider's error where a real one would, never a KeyError.
"""
from __future__ import annotations

import itertools
from collections.abc import Mapping
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

from mux_provider import WORKSPACE_GONE, ErrorFactory, Event, Host, HostListing, Ids, Pane, ProviderError, pick_workspace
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
    agent_name: str | None = None  # the agent's name (named_agent_state), as Herdr names a lane's
    busy: bool = False  # a program, not the pane's shell, holds its foreground


class FakeStream:
    def __init__(self, provider: FakeProvider, panes: list[str]) -> None:
        self.provider, self.panes = provider, set(panes)

    def __enter__(self) -> FakeStream:
        return self

    def __exit__(self, *_: object) -> None:
        pass

    def next(self, timeout: float) -> Event | None:
        while self.provider.pending:
            event = self.provider.pending.pop(0)
            if event.panes & self.panes:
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
            self.add_tab(f"t-{pane}", pane, self.provider.panes[pane].label if pane in self.provider.panes else "")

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
        panes = {pane: (self.provider.panes[pane].label if pane in self.provider.panes else "")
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
        self.workspaces_by_id = dict(workspaces or {"ws1": "work"})  # ID -> label
        self.panes: dict[str, FakePane] = {}
        self.calls: list[tuple[Any, ...]] = []
        self.notices: list[tuple[str, str, str, bool, bool]] = []
        self.sidebar: list[dict[str, Any]] = []
        self.hosts: list[Host] = []
        self.pending: list[Event] = []
        self.prepared = 0
        self.serial = itertools.count(1)
        self.tabs = FakeLayout(self)  # the layout of its tabs (layout())

    def _call(self, *call: Any) -> None:
        self.calls.append(call)

    def _pane(self, pane: str) -> FakePane:
        """The pane, or the provider's error as a real provider raises it for a gone one."""
        found = self.panes.get(pane)
        if found is None:
            raise self.error(f"no fake pane {pane}", "pane_not_found")
        return found

    def add_pane(self, label: str, workspace: str = "ws1", **fields: Any) -> str:
        pane = f"{workspace}:p{next(self.serial)}"
        self.panes[pane] = FakePane(pane, label, workspace, **fields)
        return pane

    def move(self, pane: str) -> str:
        """Give the pane a new ID (herdr-layout moving it)."""
        moved = f"{self.panes[pane].workspace}:p{next(self.serial)}"
        self.panes[moved] = self.panes.pop(pane)
        self.panes[moved].pane_id = moved
        return moved

    def vanish(self, pane: str) -> None:
        self.panes.pop(pane, None)

    # identity and workspaces
    def own_ids(self) -> Ids:
        return {"pane_id": self.own} if self.own else {}

    def own_workspace(self) -> str:
        self._call("own_workspace")
        if not self.own:
            raise self.error("not in a fake pane: pass --workspace", None)
        pane = self.panes.get(self.own)
        return pane.workspace if pane else next(iter(self.workspaces_by_id))

    def resolve_workspace(self, target: str) -> str:
        self._call("resolve_workspace", target)
        rows = [{"workspace_id": key, "label": label} for key, label in self.workspaces_by_id.items()]
        return pick_workspace(rows, target, "workspace_id", "fake workspace", "fake workspaces", self.error)

    def workspaces(self) -> dict[str, str]:
        self._call("workspaces")
        return dict(self.workspaces_by_id)

    # panes
    def open_pane(self, workspace: str, label: str, cwd: Path, argv: list[str], env: Mapping[str, str]) -> Ids:
        self._call("open_pane", workspace, label)
        if workspace not in self.workspaces_by_id:
            raise self.error(f"no fake workspace {workspace}", WORKSPACE_GONE)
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
        pane = self.panes.get(str(ids.get("pane_id")))
        if pane is not None and pane.label == label:
            return dict(ids)
        for other in self.panes.values():  # moved: the one pane with the label (the fake's own identity)
            if other.label == label and other.pane_id != ids.get("pane_id") and label:
                return {**ids, "pane_id": other.pane_id, "workspace_id": other.workspace}
        return None

    def pane_alive(self, pane: str) -> bool:
        self._call("pane_alive", pane)
        return pane in self.panes

    def pane_busy(self, pane: str) -> bool:
        self._call("pane_busy", pane)
        return bool(self.panes[pane].busy) if pane in self.panes else False

    def list_panes(self, workspace: str | None = None) -> list[Pane]:
        self._call("list_panes", workspace)
        return [Pane(pane.pane_id, pane.label, None, pane.workspace) for pane in self.panes.values()
                if workspace is None or pane.workspace == workspace]

    def close_pane(self, pane: str) -> None:
        self._call("close_pane", pane)
        self.panes.pop(pane, None)

    def describe(self, pane: str) -> tuple[str, str]:
        self._call("describe", pane)
        found = self.panes.get(pane)
        return (self.workspaces_by_id.get(found.workspace, ""), found.label) if found else ("", "")

    # input and screen
    def send_text(self, pane: str, text: str) -> None:
        self._call("send_text", pane, text)
        self._pane(pane).typed += text

    def send_keys(self, pane: str, *keys: str) -> None:
        self._call("send_keys", pane, *keys)
        self._pane(pane).keys += keys

    def capture(self, pane: str, lines: int | None = None) -> str:
        self._call("capture", pane, lines)
        text = self._pane(pane).screen.rstrip("\n")
        return "\n".join(text.splitlines()[-lines:]) if lines else text

    # agents and events
    def agent_state(self, pane: str) -> str | None:
        self._call("agent_state", pane)
        return self.panes[pane].agent if pane in self.panes else None

    def named_agent_state(self, name: str) -> str | None:
        self._call("named_agent_state", name)
        return next((pane.agent for pane in self.panes.values() if name and pane.agent_name == name), None)

    def events(self, panes: list[str]) -> FakeStream:
        self._call("events", tuple(panes))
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
    def list_hosts(self, timeout: float = 30.0) -> HostListing:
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
