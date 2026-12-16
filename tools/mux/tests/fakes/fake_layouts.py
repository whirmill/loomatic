"""The layout adapters' fakes: Herdr's (FakeHerdr: tab trees as export JSON with Herdr 0.9.5's move rules, in process,
over the herdr-layout module; _HerdrSocketServer serves it on a Unix socket for herdr-layout's CLI) and Rex's (FAKE_REX:
a stateful `rex api call` script; FakeRex: the same control API in process). LayoutDriver drives mux_layout_plan's
commands over either adapter (RexLayout, HerdrLayout) with one way to inspect them. The provider contract suite runs
the layout cases over both (test_mux_provider_contract.py); each provider's own suite its adapter's own
(test_mux_rex_provider.py, test_mux_herdr_provider.py). Moved from test_herdr_layout.py, test_mux_rex_layout.py and
test_mux_conformance_layout.py (#211).
"""
from __future__ import annotations

import importlib.machinery
import importlib.util
import itertools
import json
import socket
import sys
import threading
from pathlib import Path
from typing import Any

from mux_layout_plan import Area, Node, leaves, ratios, shape
from mux_rex import layout as rex_layout

REPO = Path(__file__).resolve().parents[4]
loader = importlib.machinery.SourceFileLoader("herdr_layout", str(REPO / "tools/mux/bin/herdr-layout"))
spec = importlib.util.spec_from_loader("herdr_layout", loader)
layout = importlib.util.module_from_spec(spec)
# Registered first: dataclasses resolve their module through sys.modules (Python 3.14).
sys.modules["herdr_layout"] = layout
loader.exec_module(layout)

DESKTOP = layout.Area(258, 79)


class FakeHerdr(layout.Herdr):
    """Tab trees as export JSON, with Herdr 0.9.5's move rules."""

    def __init__(self, tabs: dict[str, layout.Node], labels: dict[str, str] | None = None) -> None:
        self.tabs = {tab: self.export(node) for tab, node in tabs.items()}
        self.labels = labels or {}  # pane labels
        self.tab_labels: dict[str, str] = {}
        self.ids = itertools.count(100)
        self.moves: list[tuple[str, dict[str, Any]]] = []
        self.focused: str | None = None
        self.workspaces: dict[str, str] = {}  # tab -> workspace, default "w"
        self.typed: dict[str, str] = {}  # pane -> the line typed into it (pane.send_input + Enter)
        self.cwds: dict[str, str] = {}  # new pane -> its cwd
        self.splits: list[dict[str, Any]] = []  # pane.split params
        self.zoomed: set[str] = set()
        self.calls: list[str] = []

    @staticmethod
    def export(node: layout.Node) -> dict[str, Any]:
        if isinstance(node, str):
            return {"type": "pane", "pane_id": node}
        return {"type": "split", "direction": node.direction, "ratio": node.ratio,
                "first": FakeHerdr.export(node.first), "second": FakeHerdr.export(node.second)}

    def tab_of(self, pane: str) -> str:
        return next(tab for tab, root in self.tabs.items() if pane in layout.leaves(layout.tree_from_export(root)))

    def detach(self, node: dict[str, Any], pane: str) -> dict[str, Any] | None:
        if node["type"] == "pane":
            return None if node["pane_id"] == pane else node
        first, second = self.detach(node["first"], pane), self.detach(node["second"], pane)
        if first is None or second is None:
            return first or second
        return {**node, "first": first, "second": second}

    def attach(self, node: dict[str, Any], target: str, pane: str, direction: str) -> dict[str, Any]:
        if node["type"] == "pane":
            if node["pane_id"] != target:
                return node
            return {"type": "split", "direction": direction, "ratio": 0.5, "first": node,
                    "second": {"type": "pane", "pane_id": pane}}
        return {**node, "first": self.attach(node["first"], target, pane, direction),
                "second": self.attach(node["second"], target, pane, direction)}

    def call(self, method: str, **params: Any) -> dict[str, Any]:
        self.calls.append(method)
        if method == "pane.layout":
            area = {"width": DESKTOP.width, "height": DESKTOP.height}
            tab = self.tab_of(params["pane_id"])
            return {"layout": {"workspace_id": self.workspaces.get(tab, "w"), "tab_id": tab,
                               "zoomed": params["pane_id"] in self.zoomed, "area": area}}
        if method == "pane.zoom":
            self.zoomed.discard(params["pane_id"])
            return {}
        if method == "tab.create":
            assert params["focus"] is False, "a preset must never take the user's focus"
            tab, pane = f"t{next(self.ids)}", f"p{next(self.ids)}"
            self.tabs[tab] = {"type": "pane", "pane_id": pane}
            self.tab_labels[tab] = params["label"]
            self.workspaces[tab] = params["workspace_id"]
            self.cwds[pane] = params["cwd"]
            return {"tab": {"tab_id": tab, "label": params["label"]}, "root_pane": {"pane_id": pane, "tab_id": tab}}
        if method == "pane.split":
            assert params["focus"] is False, "a preset must never take the user's focus"
            self.splits.append(params)
            target, pane = params["target_pane_id"], f"p{next(self.ids)}"
            tab = self.tab_of(target)
            self.tabs[tab] = self.attach(self.tabs[tab], target, pane, params["direction"])
            node = self.tabs[tab]
            while node["type"] == "split" and node["second"].get("pane_id") != pane:
                node = node["first"] if target in layout.leaves(layout.tree_from_export(node["first"])) else node["second"]
            node["ratio"] = params["ratio"]
            self.cwds[pane] = params["cwd"]
            return {"type": "pane_info", "pane": {"pane_id": pane, "tab_id": tab}}
        if method == "pane.rename":
            self.labels[params["pane_id"]] = params["label"]
            return {}
        if method == "pane.send_input":
            assert params["keys"] == ["Enter"], params
            self.typed[params["pane_id"]] = params["text"]
            return {}
        if method == "tab.list":
            return {"tabs": [{"tab_id": tab, "label": self.tab_labels.get(tab, tab.upper()), "number": index,
                              "pane_count": len(layout.leaves(layout.tree_from_export(root))),
                              "agent_status": "idle"}
                             for index, (tab, root) in enumerate(self.tabs.items(), 1)
                             if params.get("workspace_id") in (None, self.workspaces.get(tab, "w"))]}
        if method == "pane.list":
            return {"panes": [{"pane_id": pane, "tab_id": tab, "label": self.labels.get(pane),
                               "agent": f"agent-{pane}", "terminal_title_stripped": f"title {pane}"}
                              for tab, root in self.tabs.items()
                              for pane in layout.leaves(layout.tree_from_export(root))]}
        if method == "pane.focus":
            self.focused = params["pane_id"]
            return {}
        if method == "layout.export":
            return {"layout": {"root": self.tabs[params["tab_id"]]}}
        if method == "layout.set_split_ratio":
            node = self.tabs[params["tab_id"]]
            for second in params["path"]:
                node = node["second" if second else "first"]
            node["ratio"] = params["ratio"]
            return {}
        if method == "pane.move":
            return {"move_result": self.relocate(params["pane_id"], params["destination"], params["focus"])}
        raise AssertionError(f"unexpected call {method}")

    def relocate(self, pane: str, destination: dict[str, Any], focus: bool) -> dict[str, Any]:
        assert focus is False, "a layout must never take the user's focus"
        self.moves.append((pane, destination))
        source = self.tab_of(pane)
        if destination["type"] == "new_tab":
            tab = f"t{next(self.ids)}"
            self.tab_labels[tab] = destination["label"]
            new_root = {"type": "pane", "pane_id": pane}
        else:
            tab = destination["tab_id"]
            assert tab != source, "Herdr ignores a move inside the same tab"
            root = self.tabs[tab]
            target = destination.get("target_pane_id")
            if target is None:
                new_root = {"type": "split", "direction": destination["split"], "ratio": 0.5,
                            "first": root, "second": {"type": "pane", "pane_id": pane}}
            else:
                new_root = self.attach(root, target, pane, destination["split"])
        rest = self.detach(self.tabs[source], pane)
        if rest is None:
            del self.tabs[source]  # Herdr closes an emptied tab.
        else:
            self.tabs[source] = rest
        self.tabs[tab] = new_root
        return {"pane": {"pane_id": pane, "tab_id": tab}}

    def tree(self, tab: str) -> layout.Node:
        return layout.tree_from_export(self.tabs[tab])

herdr_layout = layout  # the herdr-layout module, by the name the adapter cases use


# A stateful stand-in for `rex --autostart=false api call -s TARGET METHOD ARGS`: it keeps one
# session in FAKE_REX_STATE, appends each call to FAKE_REX_LOG and fails the call named by
# FAKE_REX_FAIL ("method#n", the n-th call of that method).
FAKE_REX = r'''
import json, os, sys

state_path, log_path = os.environ["FAKE_REX_STATE"], os.environ["FAKE_REX_LOG"]
state = json.load(open(state_path))
argv = sys.argv[1:]
assert argv[:3] == ["--autostart=false", "api", "call"] and argv[3] == "-s", argv
target, method = argv[4], argv[5]
args = json.loads(argv[6]) if len(argv) > 6 else {}
with open(log_path, "a") as log:
    log.write(json.dumps({"target": target, "method": method, "args": args}) + "\n")
counts = state.setdefault("counts", {})
counts[method] = counts.get(method, 0) + 1

def fail(message, status=1):
    json.dump(state, open(state_path, "w"))
    print(f"Error: {method}: {message}", file=sys.stderr)
    sys.exit(status)

if os.environ.get("FAKE_REX_FAIL") == f"{method}#{counts[method]}":
    fail("injected failure")
blocks = {b for w in state["windows"] for b in w["blocks"]} | set(state["detached"])
if target != state["session_id"] and target not in blocks:
    fail(f"session or block {target!r} not found")

def leaves(node):
    if node is None:
        return []
    if "block_id" in node:
        return [node["block_id"]]
    return leaves(node["split"]["before"]) + leaves(node["split"]["after"])

def remove(node, block):
    if node is None or node.get("block_id") == block:
        return None
    if "block_id" in node:
        return node
    split = node["split"]
    before, after = remove(split["before"], block), remove(split["after"], block)
    if before is None:
        return after
    if after is None:
        return before
    return {"split": {**split, "before": before, "after": after}}

def window_of(block):
    for window in state["windows"]:
        if block in leaves(window["layout"]):
            return window
    return None

def take_out(block):
    if block in state["detached"]:
        state["detached"].remove(block)
        return
    window = window_of(block)
    if window is None:
        fail(f"block {block} not found")
    window["layout"] = remove(window["layout"], block)
    del window["blocks"][block]
    if window["layout"] is None:
        state["windows"].remove(window)
    elif window["focused"] == block:
        window["focused"] = leaves(window["layout"])[0]

def replace(node, anchor, new):
    if "block_id" in node:
        return new if node["block_id"] == anchor else node
    split = node["split"]
    return {"split": {**split, "before": replace(split["before"], anchor, new),
                      "after": replace(split["after"], anchor, new)}}

def find_split(node, direction, before, after):
    if node is None or "block_id" in node:
        return None
    split = node["split"]
    inner = find_split(split["before"], direction, before, after) or find_split(split["after"], direction, before, after)
    if inner:
        return inner
    if split["direction"] == direction and before in leaves(split["before"]) and after in leaves(split["after"]):
        return split
    return None

def with_rects(node, rect):
    if "block_id" in node:
        return {"rect": rect, "block_id": node["block_id"]}
    split = node["split"]
    x, y, w, h = rect
    r = split["ratio"]
    if split["direction"] == "horizontal":
        first, second = [x, y, w * r, h], [x + w * r, y, w * (1 - r), h]
    else:
        first, second = [x, y, w, h * r], [x, y + h * r, w, h * (1 - r)]
    return {"rect": rect, "split": {**split, "before": with_rects(split["before"], first),
                                    "after": with_rects(split["after"], second)}}

def build(node, labels):
    """A requested layout as a tree with new block IDs; each new block's options go to state["options"]."""
    if "block" in node:
        state["next"] += 1
        block_id = f"block:new{state['next']}"
        labels[block_id] = node["block"].get("label", "shell")
        state.setdefault("options", {})[block_id] = node["block"].get("options", {})
        return {"tree": {"block_id": block_id}, "labels": labels}
    split = node["split"]
    before = build(split["before"], labels)["tree"]
    after = build(split["after"], labels)["tree"]
    return {"tree": {"split": {"split_id": f"split:n{state['next']}", "direction": split["direction"],
                               "ratio": split.get("ratio", 0.5), "before": before, "after": after}},
            "labels": labels}

result = {"revision": 1}
if method == "session.view":
    windows = []
    for w in state["windows"]:
        entry = {"window_id": w["window_id"], "label": w["label"], "focused_block_id": w["focused"],
                 "layers": [{"layer_id": "layer:" + w["window_id"], "kind": "tiled", "bounds": [0, 0, 1, 1],
                             "layout": with_rects(w["layout"], [0, 0, 1, 1]),
                             "blocks": [{"block_id": b, "label": w["blocks"][b]} for b in leaves(w["layout"])]}]}
        if w.get("zoomed"):
            entry["zoomed_block_id"] = entry["tiled_zoomed_block_id"] = w["zoomed"]
        windows.append(entry)
    result = {"revision": 1, "session_id": state["session_id"], "active_window_id": state["active"], "windows": windows}
elif method == "session.detach_block":
    label = window_of(args["block_id"])["blocks"][args["block_id"]]
    take_out(args["block_id"])
    state["detached"].append(args["block_id"])
    state["detached_labels"][args["block_id"]] = label
elif method == "session.move_block":
    block, anchor = args["block_id"], args["anchor_block_id"]
    if block == anchor:
        fail("bad_request")
    window = window_of(anchor)
    if window is None:
        fail(f"anchor {anchor} not found")
    label = state["detached_labels"].pop(block, None)
    steals = False  # as in Rex, a block that had focus in its window takes focus along
    if label is None:
        source = window_of(block)
        label, steals = source["blocks"][block], source["focused"] == block
    take_out(block)
    window = window_of(anchor)
    pair = [{"block_id": anchor}, {"block_id": block}]
    if args.get("side") == "before":
        pair.reverse()
    split = {"split": {"split_id": f"split:{block}", "direction": args.get("direction", "horizontal"),
                       "ratio": args.get("ratio", 0.5), "before": pair[0], "after": pair[1]}}
    window["layout"] = replace(window["layout"], anchor, split)
    window["blocks"][block] = label
    if steals:
        window["focused"], state["active"] = block, window["window_id"]
    result = {"created_split_id": f"split:{block}", "revision": 1}
elif method == "session.resize_pane":
    found = None
    for w in state["windows"]:
        found = found or find_split(w["layout"], args["direction"], args["before_block_id"], args["after_block_id"])
    if found is None:
        fail("not_found: no such border")
    found["ratio"] = args["ratio"]
elif method == "session.new_window":
    if args.get("focus"):
        fail("a layout must never take the focus")
    state["windows_made"] = state.get("windows_made", 0) + 1
    window_id = f"window:new{state['windows_made']}"
    built = build(args["layout"], {})
    tree = built["tree"]
    state["windows"].append({"window_id": window_id, "label": args.get("window_label", ""),
                             "focused": leaves(tree)[0], "layout": tree, "blocks": built["labels"]})
    result = {"window_id": window_id, "block_ids": leaves(tree), "revision": 1}
elif method == "session.new_split":
    if args.get("focus"):
        fail("a layout must never take the focus")
    anchor = args["anchor_id"]
    window = window_of(anchor)
    if window is None:
        fail(f"not_found: {anchor}")
    built = build(args["layout"], {})
    pair = [{"block_id": anchor}, built["tree"]]
    if args["side"] == "before":
        pair.reverse()
    window["layout"] = replace(window["layout"], anchor, {"split": {
        "split_id": f"split:new{state['next']}", "direction": args["direction"], "ratio": args.get("ratio", 0.5),
        "before": pair[0], "after": pair[1]}})
    window["blocks"].update(built["labels"])
    result = {"anchor_id": anchor, "block_ids": leaves(built["tree"]), "revision": 1}
elif method == "block.close":
    take_out(args["block_id"])
elif method == "block.method":
    block = args["block_id"]
    if args["method"] == "size":
        if block not in state["sizes"]:
            fail("no size")
        columns, rows, *driven = state["sizes"][block]
        result = {"columns": columns, "rows": rows}
        if driven:  # False: no app shows it (Rex lists no desired size)
            result["desired"] = [{"client_id": "client:app", "columns": columns, "rows": rows}] if driven[0] else []
    elif args["method"] == "title":
        result = {"title": state["titles"].get(block, "")}
    else:
        fail("method_not_found")
elif method == "session.zoom_block":
    for w in state["windows"]:
        if w["window_id"] == args["window_id"]:
            w["zoomed"] = None
elif method == "session.focus_block":
    window = window_of(args["block_id"])
    window["focused"] = args["block_id"]
    state["active"] = window["window_id"]
else:
    fail("method_not_found")
json.dump(state, open(state_path, "w"))
print(json.dumps(result))
'''


# ---------------------------------------------------------------------------
# In-process FakeRex matching Rex control API semantics for RexLayout
# ---------------------------------------------------------------------------

class FakeRex(rex_layout.Rex):
    """In-process stateful Rex stand-in implementing the control API methods RexLayout calls."""

    def __init__(
        self,
        tabs: dict[str, Node],
        labels: dict[str, str] | None = None,
        tab_labels: dict[str, str] | None = None,
        area: Area = DESKTOP,
    ) -> None:
        super().__init__("fake-rex", "session:s1")
        self.area = area
        self.labels = dict(labels or {})
        self.windows: list[dict[str, Any]] = []
        for tab_id, root in tabs.items():
            tab_panes = leaves(root)
            self.windows.append({
                "window_id": tab_id,
                "label": (tab_labels or {}).get(tab_id, tab_id.upper()),
                "focused": tab_panes[0],
                "layout": self._to_rex_node(root),
                "blocks": {p: self.labels.get(p, "shell") for p in tab_panes},
                "zoomed": None,
            })
        self.active = self.windows[0]["window_id"] if self.windows else None
        self.detached: list[str] = []
        self.detached_labels: dict[str, str] = {}
        self.ids = itertools.count(100)
        self.calls: list[tuple[str, dict[str, Any]]] = []
        self.focused: str | None = self.windows[0]["focused"] if self.windows else None

    @staticmethod
    def _to_rex_node(node: Node) -> dict[str, Any]:
        if isinstance(node, str):
            return {"block_id": node}
        direction = "horizontal" if node.direction == "right" else "vertical"
        return {
            "split": {
                "split_id": f"split:{leaves(node.first)[0]}:{leaves(node.second)[0]}",
                "direction": direction,
                "ratio": node.ratio,
                "before": FakeRex._to_rex_node(node.first),
                "after": FakeRex._to_rex_node(node.second),
            }
        }

    @staticmethod
    def _leaves(node: dict[str, Any] | None) -> list[str]:
        if node is None:
            return []
        if "block_id" in node:
            return [node["block_id"]]
        return FakeRex._leaves(node["split"]["before"]) + FakeRex._leaves(node["split"]["after"])

    @staticmethod
    def _remove(node: dict[str, Any] | None, block: str) -> dict[str, Any] | None:
        if node is None or node.get("block_id") == block:
            return None
        if "block_id" in node:
            return node
        split = node["split"]
        before = FakeRex._remove(split["before"], block)
        after = FakeRex._remove(split["after"], block)
        if before is None:
            return after
        if after is None:
            return before
        return {"split": {**split, "before": before, "after": after}}

    @staticmethod
    def _replace(node: dict[str, Any], anchor: str, new: dict[str, Any]) -> dict[str, Any]:
        if "block_id" in node:
            return new if node["block_id"] == anchor else node
        split = node["split"]
        return {
            "split": {
                **split,
                "before": FakeRex._replace(split["before"], anchor, new),
                "after": FakeRex._replace(split["after"], anchor, new),
            }
        }

    @staticmethod
    def _find_split(node: dict[str, Any] | None, direction: str, before: str, after: str) -> dict[str, Any] | None:
        if node is None or "block_id" in node:
            return None
        split = node["split"]
        inner = (
            FakeRex._find_split(split["before"], direction, before, after)
            or FakeRex._find_split(split["after"], direction, before, after)
        )
        if inner is not None:
            return inner
        if (
            split["direction"] == direction
            and before in FakeRex._leaves(split["before"])
            and after in FakeRex._leaves(split["after"])
        ):
            return split
        return None

    @staticmethod
    def _with_rects(node: dict[str, Any], rect: list[float]) -> dict[str, Any]:
        if "block_id" in node:
            return {"rect": rect, "block_id": node["block_id"]}
        split = node["split"]
        x, y, w, h = rect
        r = split["ratio"]
        if split["direction"] == "horizontal":
            first, second = [x, y, w * r, h], [x + w * r, y, w * (1 - r), h]
        else:
            first, second = [x, y, w, h * r], [x, y + h * r, w, h * (1 - r)]
        return {
            "rect": rect,
            "split": {
                **split,
                "before": FakeRex._with_rects(split["before"], first),
                "after": FakeRex._with_rects(split["after"], second),
            },
        }

    def _window_of(self, block: str) -> dict[str, Any] | None:
        for window in self.windows:
            if block in self._leaves(window["layout"]):
                return window
        return None

    def _take_out(self, block: str) -> None:
        if block in self.detached:
            self.detached.remove(block)
            return
        window = self._window_of(block)
        if window is None:
            raise rex_layout.LayoutError(f"block {block} not found")
        window["layout"] = self._remove(window["layout"], block)
        window["blocks"].pop(block, None)
        if window["layout"] is None:
            self.windows.remove(window)
        elif window["focused"] == block:
            window["focused"] = self._leaves(window["layout"])[0]

    def call(self, api_method: str, **params: Any) -> dict[str, Any]:
        args = {k: v for k, v in params.items() if v is not None}
        self.calls.append((api_method, args))
        if api_method == "session.view":
            out_windows = []
            for w in self.windows:
                entry: dict[str, Any] = {
                    "window_id": w["window_id"],
                    "label": w["label"],
                    "focused_block_id": w["focused"],
                    "layers": [{
                        "layer_id": "layer:" + w["window_id"],
                        "kind": "tiled",
                        "bounds": [0, 0, 1, 1],
                        "layout": self._with_rects(w["layout"], [0, 0, 1, 1]),
                        "blocks": [{"block_id": b, "label": w["blocks"][b]} for b in self._leaves(w["layout"])],
                    }],
                }
                if w.get("zoomed"):
                    entry["zoomed_block_id"] = entry["tiled_zoomed_block_id"] = w["zoomed"]
                out_windows.append(entry)
            return {"revision": 1, "session_id": self.session, "active_window_id": self.active, "windows": out_windows}

        if api_method == "block.method":
            block = args["block_id"]
            if args["method"] == "size":
                window = self._window_of(block)
                assert window is not None
                rects: dict[str, list[float]] = {}
                rex_layout.tree_from_layout(self._with_rects(window["layout"], [0, 0, 1, 1]), rects)
                rect = rects[block]
                return {
                    "columns": round(self.area.width * rect[2]),
                    "rows": round(self.area.height * rect[3]),
                    "desired": [{"client_id": "c1", "columns": self.area.width, "rows": self.area.height}],
                }
            if args["method"] == "title":
                return {"title": f"title {block}"}
            raise rex_layout.LayoutError(f"unknown block.method {args['method']}")

        if api_method == "session.detach_block":
            block = args["block_id"]
            window = self._window_of(block)
            assert window is not None
            self.detached_labels[block] = window["blocks"][block]
            self._take_out(block)
            self.detached.append(block)
            return {"revision": 1}

        if api_method == "session.move_block":
            block, anchor = args["block_id"], args["anchor_block_id"]
            if block == anchor:
                raise rex_layout.LayoutError("bad_request: block == anchor")
            label = self.detached_labels.pop(block, None)
            steals = False
            if label is None:
                src = self._window_of(block)
                assert src is not None
                label = src["blocks"][block]
                steals = src["focused"] == block
            self._take_out(block)
            dest = self._window_of(anchor)
            assert dest is not None
            pair = [{"block_id": anchor}, {"block_id": block}]
            if args.get("side") == "before":
                pair.reverse()
            split = {
                "split": {
                    "split_id": f"split:{block}",
                    "direction": args.get("direction", "horizontal"),
                    "ratio": args.get("ratio", 0.5),
                    "before": pair[0],
                    "after": pair[1],
                }
            }
            dest["layout"] = self._replace(dest["layout"], anchor, split)
            dest["blocks"][block] = label
            if steals:
                dest["focused"] = block
                self.active = dest["window_id"]
            return {"created_split_id": f"split:{block}", "revision": 1}

        if api_method == "session.resize_pane":
            found = None
            for w in self.windows:
                found = found or self._find_split(
                    w["layout"], args["direction"], args["before_block_id"], args["after_block_id"]
                )
            if found is None:
                raise rex_layout.LayoutError("not_found: no such border")
            found["ratio"] = args["ratio"]
            return {"revision": 1}

        if api_method == "session.new_window":
            assert args.get("focus") is False, "offload/preset must not take focus"
            n = next(self.ids)
            wid, bid = f"window:new{n}", f"block:ph{n}"
            self.windows.append({
                "window_id": wid,
                "label": args.get("window_label", ""),
                "focused": bid,
                "layout": {"block_id": bid},
                "blocks": {bid: args["layout"]["block"].get("label", "shell")},
                "zoomed": None,
            })
            return {"window_id": wid, "block_ids": [bid], "revision": 1}

        if api_method == "block.close":
            self._take_out(args["block_id"])
            return {"revision": 1}

        if api_method == "session.focus_block":
            block = args["block_id"]
            window = self._window_of(block)
            assert window is not None
            window["focused"] = block
            self.active = window["window_id"]
            self.focused = block
            return {"revision": 1}

        if api_method == "session.zoom_block":
            for w in self.windows:
                if w["window_id"] == args["window_id"]:
                    w["zoomed"] = None
            return {"revision": 1}

        raise AssertionError(f"unexpected Rex call {api_method}: {args}")

    def trees(self) -> dict[str, Node]:
        return {
            w["window_id"]: rex_layout.tree_from_layout(w["layout"], {})
            for w in self.windows
        }

    def tab_labels(self) -> dict[str, str]:
        return {w["window_id"]: w["label"] for w in self.windows}


# ---------------------------------------------------------------------------
# Unified LayoutDriver wrapping either HerdrLayout or RexLayout
# ---------------------------------------------------------------------------

class LayoutDriver:
    """Drives mux_layout_plan commands over HerdrLayout or RexLayout with uniform inspection."""

    def __init__(
        self,
        backend: str,
        tabs: dict[str, Node],
        labels: dict[str, str] | None = None,
        tab_labels: dict[str, str] | None = None,
    ) -> None:
        self.backend = backend
        if backend == "herdr":
            self.fake: Any = FakeHerdr(tabs, labels=labels)
            if tab_labels:
                self.fake.tab_labels.update(tab_labels)
            self.adapter: Any = herdr_layout.HerdrLayout(self.fake)
            self.error_type: type[Exception] = herdr_layout.HerdrError
        else:
            self.fake = FakeRex(tabs, labels=labels, tab_labels=tab_labels)
            self.adapter = rex_layout.RexLayout(self.fake)
            self.error_type = rex_layout.LayoutError

    def trees(self) -> dict[str, Node]:
        if self.backend == "herdr":
            return {tid: herdr_layout.tree_from_export(root) for tid, root in self.fake.tabs.items()}
        return self.fake.trees()

    def tab_labels(self) -> dict[str, str]:
        if self.backend == "herdr":
            return {tid: self.fake.tab_labels.get(tid, tid.upper()) for tid in self.fake.tabs}
        return self.fake.tab_labels()

    def call_names(self) -> list[str]:
        if self.backend == "herdr":
            return list(self.fake.calls)
        return [name for name, _ in self.fake.calls]

    def reset_calls(self) -> None:
        self.fake.calls.clear()


def _assert_trees_equal(actual: Node, expected: Node) -> None:
    assert shape(actual) == shape(expected), f"tree shape mismatch:\n  actual:   {actual}\n  expected: {expected}"
    for (p_act, r_act), (p_exp, r_exp) in zip(ratios(actual), ratios(expected)):
        assert p_act == p_exp
        assert abs(r_act - r_exp) < 1e-6, f"ratio mismatch at {p_act}: {r_act} != {r_exp}"


class _HerdrSocketServer:
    """Minimal Unix socket server dispatching herdr-layout JSON-RPC calls to FakeHerdr."""

    def __init__(self, path: Path, fake: FakeHerdr) -> None:
        self.fake = fake
        self.server = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.server.bind(str(path))
        self.server.listen()
        self._thread = threading.Thread(target=self._serve, daemon=True)
        self._thread.start()

    def _serve(self) -> None:
        while True:
            try:
                conn, _ = self.server.accept()
            except OSError:
                return
            with conn:
                buf = b""
                while not buf.endswith(b"\n"):
                    chunk = conn.recv(65536)
                    if not chunk:
                        break
                    buf += chunk
                if not buf:
                    continue
                req = json.loads(buf)
                try:
                    result = self.fake.call(req["method"], **req.get("params", {}))
                    reply: dict[str, Any] = {"id": req.get("id"), "result": result}
                except Exception as exc:  # noqa: BLE001
                    reply = {"id": req.get("id"), "error": {"code": "error", "message": str(exc)}}
                conn.sendall((json.dumps(reply) + "\n").encode())

    def close(self) -> None:
        self.server.close()
