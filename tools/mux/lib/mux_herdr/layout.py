"""The Herdr provider's tab layout (mux_layout_plan.LayoutBackend: HerdrLayout), over the Herdr server's socket API
(docs/herdr.md, herdr-layout; mux_provider.Provider.layout).

Herdr 0.9.5 cannot reorder panes inside a tab: a same-tab move is a no-op, layout.apply recreates panes and pane swap
steals focus. The other panes therefore pass through a transient holding tab and come back as splits of the target
tree, which keeps pane IDs, processes and the user's focus. A tab is main's `pane.layout` snapshot and its exported
tree. Presets open their panes without focus (open_preset). Standard library only, beside mux_layout_plan in the mux
library.
"""
from __future__ import annotations

import json
import socket
from typing import Any

import mux_layout_plan
from mux_layout_plan import FALLBACK_LABEL, LABEL_CHARS, Area, Node, Split, leaves, plan, ratios, shape

HOLDING_LABEL = "herdr-layout"


def placements(node: Node) -> list[tuple[str, str, str]]:
    """Moves (pane, direction, target) that grow the tree from its first leaf (mux_layout_plan.placements; Herdr
    sets the ratios afterwards, by path)."""
    return [(pane, direction, target) for pane, direction, target, _ in mux_layout_plan.placements(node)]


def tree_from_export(node: dict[str, Any]) -> Node:
    if node["type"] == "pane":
        return node["pane_id"]
    return Split(node["direction"], node["ratio"], tree_from_export(node["first"]),
                 tree_from_export(node["second"]))


class HerdrError(RuntimeError):
    pass


class Herdr:
    def __init__(self, socket_path: str) -> None:
        self.socket_path = socket_path

    def call(self, method: str, **params: Any) -> dict[str, Any]:
        request = {"id": "herdr-layout", "method": method, "params": params}
        with socket.socket(socket.AF_UNIX) as client:
            client.connect(self.socket_path)
            client.sendall((json.dumps(request) + "\n").encode())
            buffer = b""
            while not buffer.endswith(b"\n"):
                chunk = client.recv(65536)
                if not chunk:
                    break
                buffer += chunk
        response = json.loads(buffer or b"{}")
        if "error" in response:
            error = response["error"]
            raise HerdrError(f"{method}: {error.get('message', error.get('code', 'error'))}")
        return response["result"]

    def move(self, pane: str, destination: dict[str, Any]) -> dict[str, Any]:
        result = self.call("pane.move", pane_id=pane, destination=destination, focus=False)
        return result["move_result"]


def realize(herdr: Herdr, tab: str, target: Node, current: Node) -> None:
    """Make tab hold target; its first leaf must already be in the tab."""
    if shape(current) != shape(target):
        anchor = leaves(target)[0]
        holding = None
        for pane in leaves(current):
            if pane == anchor:
                continue
            if holding is None:
                moved = herdr.move(pane, {"type": "new_tab", "label": HOLDING_LABEL})
                holding = moved["pane"]["tab_id"]
            else:
                herdr.move(pane, {"type": "tab", "tab_id": holding, "split": "right"})
        # The holding tab closes by itself once its last pane leaves.
        for pane, direction, beside_pane in placements(target):
            herdr.move(pane, {"type": "tab", "tab_id": tab, "split": direction,
                              "target_pane_id": beside_pane})
    for path, ratio in ratios(target):
        herdr.call("layout.set_split_ratio", tab_id=tab, path=path, ratio=ratio)


class HerdrLayout:
    """The Herdr adapter of mux_layout_plan's commands (LayoutBackend): a tab is main's `pane.layout` snapshot and
    its exported tree, read once per command step as before the core held them."""

    scope = "workspace"

    def __init__(self, herdr: Herdr) -> None:
        self.herdr = herdr
        self.source_tab: str | None = None

    def fail(self, message: str) -> Exception:
        return HerdrError(message)

    def open_preset(self, preset: Any, main: str) -> str:
        import mux_layout_presets

        return open_preset(self.herdr, preset, main, mux_layout_presets.FIRST_SHARE, mux_layout_presets.opened(preset))

    def tab_of(self, main: str) -> dict[str, Any]:
        """Main's snapshot (unzoomed) and its tab's tree: {"snapshot", "tab", "current"}."""
        snapshot = self.herdr.call("pane.layout", pane_id=main)["layout"]
        tab = snapshot["tab_id"]
        if snapshot["zoomed"]:
            self.herdr.call("pane.zoom", pane_id=main, mode="off")
        current = tree_from_export(self.herdr.call("layout.export", tab_id=tab)["layout"]["root"])
        return {"snapshot": snapshot, "tab": tab, "current": current}

    def tab_leaves(self, tab: dict[str, Any]) -> list[str]:
        return leaves(tab["current"])

    def area(self, tab: dict[str, Any], main: str) -> Area:
        return Area(tab["snapshot"]["area"]["width"], tab["snapshot"]["area"]["height"])

    def arrange(self, tab: dict[str, Any], main: str, target: Node) -> None:
        realize(self.herdr, tab["tab"], target, tab["current"])

    def offload(self, tab: dict[str, Any], others: list[str]) -> None:
        names = {pane["pane_id"]: tab_label(pane)
                 for pane in self.herdr.call("pane.list", workspace_id=tab["snapshot"]["workspace_id"])["panes"]}
        for pane in others:
            self.herdr.move(pane, {"type": "new_tab", "label": names.get(pane, FALLBACK_LABEL)})

    def other_tabs(self, main: str) -> dict[str, str]:
        # A move into another workspace renumbers the pane, so stay in this one.
        return {str(tab["tab_id"]): str(tab.get("label") or "") for tab in other_tabs(self.herdr, main)}

    def tab_panes(self, tab_id: str) -> list[str]:
        return tab_panes(self.herdr, tab_id)

    def bring(self, main: str, incoming: list[str]) -> None:
        bring(self.herdr, main, incoming)

    def gather_destination(self, source: str, target: str) -> str:
        source_info = self.herdr.call("pane.layout", pane_id=source)["layout"]
        source_tab = self.source_tab = source_info["tab_id"]
        destination = target
        panes = self.herdr.call("pane.list")["panes"]
        if destination not in {pane["pane_id"] for pane in panes}:  # a full ID is checked below, with its reason
            listed = self.herdr.call("tab.list", workspace_id=source_info["workspace_id"])["tabs"]
            tabs = {tab["tab_id"] for tab in listed}
            destination = mux_layout_plan.pick(self, "a pane of another tab of this workspace", destination,
                                               {str(pane["pane_id"]): str(pane.get("label") or "") for pane in panes
                                                if pane["tab_id"] in tabs and pane["tab_id"] != source_tab})
        target_info = self.herdr.call("pane.layout", pane_id=destination)["layout"]
        if target_info["tab_id"] == source_tab:
            raise HerdrError(f"gather: {destination} is already in this tab")
        # A move into another workspace renumbers the pane, so stay in this one.
        if target_info["workspace_id"] != source_info["workspace_id"]:
            raise HerdrError(f"gather: {destination} is in another workspace")
        return destination

    def source_panes(self, source: str) -> list[str]:
        assert self.source_tab is not None  # gather_destination read it
        return tab_panes(self.herdr, self.source_tab)

    def focus(self, pane: str) -> None:
        self.herdr.call("pane.focus", pane_id=pane)


def apply(herdr: Herdr, template: str, main: str) -> str:
    """A template around main, or offload (mux_layout_plan.apply)."""
    return mux_layout_plan.apply(HerdrLayout(herdr), template, main)


def tab_label(pane: dict[str, Any]) -> str:
    """A pane's own label, else its terminal title, as the name of its tab."""
    name = pane.get("label") or pane.get("terminal_title_stripped") or FALLBACK_LABEL
    return name[:LABEL_CHARS]


def tab_panes(herdr: Herdr, tab: str) -> list[str]:
    return leaves(tree_from_export(herdr.call("layout.export", tab_id=tab)["layout"]["root"]))


def bring(herdr: Herdr, main: str, incoming: list[str]) -> None:
    """Move panes of other tabs after main's tab mates, main-left around main."""
    snapshot = herdr.call("pane.layout", pane_id=main)["layout"]
    tab = snapshot["tab_id"]
    if snapshot["zoomed"]:
        herdr.call("pane.zoom", pane_id=main, mode="off")
    current = tree_from_export(herdr.call("layout.export", tab_id=tab)["layout"]["root"])
    others = [pane for pane in leaves(current) if pane != main] + incoming
    area = Area(snapshot["area"]["width"], snapshot["area"]["height"])
    realize(herdr, tab, plan("main-left", main, others, area), current)


def other_tabs(herdr: Herdr, main: str) -> list[dict[str, Any]]:
    """Tabs of main's workspace other than its own, in tab order."""
    info = herdr.call("pane.layout", pane_id=main)["layout"]
    return [tab for tab in herdr.call("tab.list", workspace_id=info["workspace_id"])["tabs"]
            if tab["tab_id"] != info["tab_id"]]


def collect(herdr: Herdr, main: str, tabs: list[str]) -> str:
    """Move every pane of the given tabs (ID, unique ID suffix or unique label) beside main, main-left
    (mux_layout_plan.collect)."""
    return mux_layout_plan.collect(HerdrLayout(herdr), main, tabs)


def gather(herdr: Herdr, source: str, destination: str) -> str:
    """Move every pane of source's tab beside destination (ID, unique ID suffix or unique label), main-left
    (mux_layout_plan.gather)."""
    return mux_layout_plan.gather(HerdrLayout(herdr), source, destination)


def destinations(herdr: Herdr, source: str) -> list[tuple[str, str]]:
    """Panes outside source's tab in its workspace, with a readable name."""
    info = herdr.call("pane.layout", pane_id=source)["layout"]
    workspace, source_tab = info["workspace_id"], info["tab_id"]
    tabs = {tab["tab_id"]: tab.get("label") or f"tab {tab['number']}"
            for tab in herdr.call("tab.list", workspace_id=workspace)["tabs"]}
    choices = []
    for pane in herdr.call("pane.list", workspace_id=workspace)["panes"]:
        if pane["tab_id"] == source_tab:
            continue
        name = pane.get("label") or pane.get("agent") or pane.get("terminal_title") or ""
        choices.append((pane["pane_id"], f"{tabs.get(pane['tab_id'], pane['tab_id'])} · {name[:40]}"))
    return choices


def start_pane(herdr: Herdr, pane: str, spec: Any) -> None:
    """Name a new pane and type its preset line into its shell."""
    herdr.call("pane.rename", pane_id=pane, label=spec.label)
    herdr.call("pane.send_input", pane_id=pane, text=spec.line, keys=["Enter"])


def open_column(herdr: Herdr, beside: str, column: Any, share: float) -> None:
    """Split the column off beside's right (beside keeps share of the width), top to bottom, no focus."""
    above = None
    for index, spec in enumerate(column):
        if above is None:
            params = {"target_pane_id": beside, "direction": "right", "ratio": share}
        else:
            # Each split gives the pane above its share of what is left: equal heights.
            params = {"target_pane_id": above, "direction": "down", "ratio": 1 / (len(column) - index + 1)}
        created = herdr.call("pane.split", focus=False, cwd=spec.cwd, **params)["pane"]["pane_id"]
        start_pane(herdr, created, spec)
        above = created


def open_preset(herdr: Herdr, preset: Any, main: str, share: float, report: str) -> str:
    """Open the preset's panes without focus: beside main in its tab (a preset without a tab), else in a new tab.

    Once open (a pane of its labels in main's tab, or a tab of its label) it opens nothing again.
    """
    snapshot = herdr.call("pane.layout", pane_id=main)["layout"]
    workspace, tab = snapshot["workspace_id"], snapshot["tab_id"]
    if preset.tab is None:
        taken = sorted({pane.get("label") for pane in herdr.call("pane.list", workspace_id=workspace)["panes"]
                        if pane["tab_id"] == tab} & preset.labels())
        if taken:
            return f"{preset.name} is already open in this tab ({', '.join(taken)})"
        if snapshot["zoomed"]:
            herdr.call("pane.zoom", pane_id=main, mode="off")  # else the new panes would open hidden
        open_column(herdr, main, preset.column, share)
        return report
    if any(entry.get("label") == preset.tab for entry in herdr.call("tab.list", workspace_id=workspace)["tabs"]):
        return f"{preset.name} is already open: tab {preset.tab} (close it to open it again)"
    created = herdr.call("tab.create", workspace_id=workspace, label=preset.tab, cwd=preset.first.cwd, focus=False)
    first = created["root_pane"]["pane_id"]
    start_pane(herdr, first, preset.first)
    open_column(herdr, first, preset.column, share)
    return report
