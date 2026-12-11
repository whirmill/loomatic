#!/usr/bin/env python3
"""mux-layout on Rex (mux/lib/mux_rex/layout.py) against a fake `rex` CLI that records its calls."""
from __future__ import annotations

import json
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from typing import Any

ROOT = Path(__file__).resolve().parents[1]
sys.dont_write_bytecode = True  # no __pycache__ in the repository
sys.path.insert(0, str(ROOT / "scripts"))
import bytecode_snapshot  # noqa: E402
from gate_python import system_path  # noqa: E402

LAUNCHER = ROOT / "mux/bin/mux-layout"
SESSION = "session:s1"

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


def leaf(block: str) -> dict[str, Any]:
    return {"block_id": block}


def split(direction: str, ratio: float, before: dict[str, Any], after: dict[str, Any]) -> dict[str, Any]:
    return {"split": {"split_id": "split:x", "direction": direction, "ratio": ratio, "before": before, "after": after}}


def h(ratio: float, before: dict[str, Any], after: dict[str, Any]) -> dict[str, Any]:
    return split("horizontal", ratio, before, after)


def v(ratio: float, before: dict[str, Any], after: dict[str, Any]) -> dict[str, Any]:
    return split("vertical", ratio, before, after)


def short(node: dict[str, Any] | None) -> Any:
    """A layout as nested tuples: block name, or (h|v, ratio, before, after)."""
    if node is None:
        return None
    if "block_id" in node:
        return node["block_id"].removeprefix("block:")
    s = node["split"]
    return (s["direction"][0], round(s["ratio"], 3), short(s["before"]), short(s["after"]))


def window(window_id: str, label: str, layout: dict[str, Any], labels: dict[str, str] | None = None,
           focused: str | None = None) -> dict[str, Any]:
    names = labels or {}
    blocks = {b: names.get(b, "shell") for b in leaf_ids(layout)}
    return {"window_id": window_id, "label": label, "layout": layout, "blocks": blocks,
            "focused": focused or leaf_ids(layout)[0], "zoomed": None}


def leaf_ids(node: dict[str, Any]) -> list[str]:
    if "block_id" in node:
        return [node["block_id"]]
    return leaf_ids(node["split"]["before"]) + leaf_ids(node["split"]["after"])


class MuxRexLayoutTest(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = Path(tempfile.mkdtemp(prefix="mux rex layout ")).resolve()  # macOS: /var is /private/var
        self.addCleanup(shutil.rmtree, self.tmp, True)
        self.home = self.tmp / "home"
        self.home.mkdir()
        self.bin = self.tmp / "fake bin"
        self.bin.mkdir()
        rex = self.bin / "rex"
        rex.write_text(f"#!{sys.executable}\n{FAKE_REX}")
        rex.chmod(0o755)
        self.state_path = self.tmp / "state.json"
        self.log_path = self.tmp / "calls.jsonl"

    def seed(self, windows: list[dict[str, Any]], sizes: dict[str, list[int]] | None = None,
             titles: dict[str, str] | None = None) -> None:
        state = {"session_id": SESSION, "active": windows[0]["window_id"], "windows": windows, "detached": [],
                 "detached_labels": {}, "sizes": sizes or {}, "titles": titles or {}, "next": 0}
        self.state_path.write_text(json.dumps(state))
        self.log_path.write_text("")

    def state(self) -> dict[str, Any]:
        return json.loads(self.state_path.read_text())

    def layouts(self) -> dict[str, Any]:
        return {w["label"]: short(w["layout"]) for w in self.state()["windows"]}

    def calls(self) -> list[dict[str, Any]]:
        return [json.loads(line) for line in self.log_path.read_text().splitlines()]

    def methods(self) -> list[str]:
        return [call["method"] for call in self.calls()]

    def mux_layout(self, *args: str, block: str | None = "block:main", path: str | None = None,
                   cwd: Path | None = None, **env: str) -> subprocess.CompletedProcess[str]:
        base = {"PATH": path if path is not None else system_path(self.bin), "HOME": str(self.home),
                "MUX_BACKEND": "rex", "FAKE_REX_STATE": str(self.state_path), "FAKE_REX_LOG": str(self.log_path)}
        if block is not None:
            base["REX_BLOCK"] = block
        return subprocess.run([sys.executable, str(LAUNCHER), *args], env={**base, **env}, text=True,
                              capture_output=True, check=False, cwd=cwd)

    def ok(self, *args: str, **env: str) -> str:
        done = self.mux_layout(*args, **env)
        self.assertEqual(done.returncode, 0, done.stderr)
        return done.stdout

    def messy(self) -> None:
        """One tab: main top-left, a below it, b and c on the right; another tab with d."""
        self.seed([window("window:w1", "work", h(0.7, v(0.5, leaf("block:main"), leaf("block:a")),
                                                v(0.5, leaf("block:b"), leaf("block:c"))), focused="block:main"),
                   window("window:w2", "logs", leaf("block:d"))],
                  sizes={"block:main": [200, 30]})

    def test_main_left_rebuilds_around_main(self) -> None:
        self.messy()
        self.assertEqual(self.ok("main-left"), "main-left: 4 pane(s)\n")
        third = round(1 / 3, 3)
        self.assertEqual(self.layouts()["work"], ("h", 0.5, "main", ("v", third, "a", ("v", 0.5, "b", "c"))))
        moved = [call["args"] for call in self.calls() if call["method"] in ("session.detach_block", "session.move_block")]
        self.assertNotIn("block:main", [args["block_id"] for args in moved], "main never moves")
        self.assertEqual(self.state()["windows"][0]["focused"], "block:main")
        self.assertEqual(self.state()["detached"], [])
        # Every call after the first view targets the session, not the block.
        self.assertEqual(self.calls()[0]["target"], "block:main")
        self.assertEqual({call["target"] for call in self.calls()[1:]}, {SESSION})

    def test_focus_stays_on_another_pane(self) -> None:
        self.messy()
        state = self.state()
        state["windows"][0]["focused"] = "block:b"
        self.state_path.write_text(json.dumps(state))
        self.ok("main-left")
        self.assertEqual(self.state()["windows"][0]["focused"], "block:b")

    def test_reapplying_only_resizes(self) -> None:
        self.messy()
        self.ok("main-left")
        # The terminal follows its new place: half the width, the full height.
        state = self.state()
        state["sizes"]["block:main"] = [100, 60]
        self.state_path.write_text(json.dumps(state))
        self.ok("main-left")
        second = self.methods()[self.methods().index("session.view", 1):]
        self.assertNotIn("session.detach_block", second)
        self.assertNotIn("session.move_block", second)
        self.assertEqual(second.count("session.resize_pane"), 3)

    def test_main_left_wraps_short_rows(self) -> None:
        panes = ["a", "b", "c", "d", "e"]
        layout = leaf("block:main")
        for name in panes:
            layout = h(0.5, layout, leaf(f"block:{name}"))
        # main fills half the width and the full height: the tab is 40 rows, so 2 rows per column.
        self.seed([window("window:w1", "work", layout)], sizes={"block:main": [10, 40]})
        self.ok("main-left")
        tree = self.layouts()["work"]
        self.assertEqual(tree[:3], ("h", 0.4, "main"))
        columns = tree[3]
        self.assertEqual(columns[0], "h")
        self.assertEqual(columns[2], ("v", 0.5, "a", "b"))

    def test_size_no_app_drives_is_ignored(self) -> None:
        panes = ["a", "b", "c", "d"]
        layout = leaf("block:main")
        for name in panes:
            layout = h(0.5, layout, leaf(f"block:{name}"))
        # main has a stale size; an app drives a's, full height: the tab is 40 rows, two panes per column.
        self.seed([window("window:w1", "work", layout)], sizes={"block:main": [10, 400, False], "block:a": [10, 40, True]})
        self.ok("main-left")
        self.assertEqual(self.layouts()["work"][:3], ("h", 0.4, "main"))
        # No size any app drives: no wrapping.
        self.seed([window("window:w1", "work", layout)], sizes={"block:main": [10, 20, False]})
        self.ok("main-left")
        self.assertEqual(self.layouts()["work"][:3], ("h", 0.5, "main"))

    def test_main_top_and_grid(self) -> None:
        self.messy()
        self.ok("main-top")
        third = round(1 / 3, 3)
        self.assertEqual(self.layouts()["work"], ("v", 0.5, "main", ("h", third, "a", ("h", 0.5, "b", "c"))))
        self.ok("grid")
        self.assertEqual(self.layouts()["work"], ("v", 0.5, ("h", 0.5, "main", "a"), ("h", 0.5, "b", "c")))

    def test_offload_names_tabs_after_label_or_title(self) -> None:
        self.seed([window("window:w1", "work", h(0.5, leaf("block:main"), v(0.5, leaf("block:a"), leaf("block:b"))),
                          labels={"block:a": "agent-x"})],
                  titles={"block:b": "✳ Claude Code on a long branch name over the limit"})
        self.assertEqual(self.ok("offload"), "moved 2 pane(s) to their own tabs\n")
        self.assertEqual(self.layouts(), {"work": "main", "agent-x": "a", "Claude Code on a long branch nam": "b"})
        placeholders = [c["args"] for c in self.calls() if c["method"] == "session.new_window"]
        self.assertTrue(all(p["focus"] is False for p in placeholders))
        closed = [c["args"]["block_id"] for c in self.calls() if c["method"] == "block.close"]
        self.assertEqual(closed, ["block:new1", "block:new2"])
        self.assertEqual(self.ok("offload"), "nothing to offload\n")

    def test_offload_falls_back_to_lane(self) -> None:
        self.seed([window("window:w1", "work", h(0.5, leaf("block:main"), leaf("block:a")))])
        self.ok("offload")
        self.assertEqual(self.layouts(), {"work": "main", "lane": "a"})

    def test_collect_by_id_suffix_and_label(self) -> None:
        self.seed([window("window:w1", "work", h(0.5, leaf("block:main"), leaf("block:a"))),
                   window("window:w2", "logs", leaf("block:d")),
                   window("window:w3", "tests", v(0.5, leaf("block:e"), leaf("block:f"))),
                   window("window:w4", "spare", leaf("block:g"))],
                  sizes={"block:main": [100, 100]})
        out = self.ok("collect", "w2", "tests", "window:w2")
        self.assertEqual(out, "collected 3 pane(s) from 2 tab(s) beside block:main\n")
        # d and e had focus in their tabs and took it along; the main pane gets it back.
        self.assertEqual((self.state()["active"], self.state()["windows"][0]["focused"]), ("window:w1", "block:main"))
        q = 0.25
        self.assertEqual(self.layouts(), {
            "work": ("h", 0.5, "main", ("v", q, "a", ("v", round(1 / 3, 3), "d", ("v", 0.5, "e", "f")))),
            "spare": "g"})

    def test_collect_unknown_or_own_tab_changes_nothing(self) -> None:
        self.messy()
        for target in ("nope", "window:w1", "work"):
            done = self.mux_layout("collect", target)
            self.assertEqual(done.returncode, 1, target)
            self.assertIn(f"mux-layout: {target!r} is not another tab of this session", done.stderr)
            self.assertEqual(set(self.methods()), {"session.view"}, target)
            self.log_path.write_text("")

    def test_collect_ambiguous_label(self) -> None:
        self.seed([window("window:w1", "work", leaf("block:main")), window("window:w2", "logs", leaf("block:a")),
                   window("window:w3", "logs", leaf("block:b"))])
        done = self.mux_layout("collect", "logs")
        self.assertEqual(done.returncode, 1)
        self.assertIn("matches more than one", done.stderr)

    def test_gather_beside_destination_and_focus(self) -> None:
        self.seed([window("window:w1", "lane", v(0.5, leaf("block:main"), leaf("block:a"))),
                   window("window:w2", "coordinator", h(0.5, leaf("block:coord"), leaf("block:x")),
                          labels={"block:coord": "coordinator"})],
                  sizes={"block:coord": [100, 60]})
        self.assertEqual(self.ok("gather", "coordinator"), "gathered 2 pane(s) beside block:coord\n")
        third = round(1 / 3, 3)
        self.assertEqual(self.layouts(), {"coordinator": ("h", 0.5, "coord", ("v", third, "x", ("v", 0.5, "main", "a")))})
        self.assertEqual(self.state()["active"], "window:w2")
        self.assertEqual(self.state()["windows"][0]["focused"], "block:coord")

    def test_gather_refuses_own_tab_and_unknown(self) -> None:
        self.messy()
        for target in ("block:a", "a"):
            done = self.mux_layout("gather", target)
            self.assertEqual(done.returncode, 1)
            self.assertIn("block:a is already in this tab", done.stderr)
        done = self.mux_layout("gather", "block:elsewhere")
        self.assertEqual(done.returncode, 1)
        self.assertIn("is not a pane of another tab of this session", done.stderr)
        self.assertEqual(set(self.methods()), {"session.view"})

    def test_choices(self) -> None:
        self.messy()
        menu = json.loads(self.ok("menu", "--choices", block=None))
        self.assertEqual([item["id"] for item in menu], ["main-left", "main-top", "grid", "offload", "collect", "gather"])
        tabs = json.loads(self.ok("collect", "--choices"))
        self.assertEqual(tabs, [{"id": "window:w2", "title": "logs", "subtitle": "1 pane(s)", "icon": "terminal"}])
        panes = json.loads(self.ok("gather", "--choices"))
        self.assertEqual([(p["id"], p["title"]) for p in panes], [("block:d", "logs · shell")])
        self.assertEqual(set(self.methods()), {"session.view"})

    def test_zoomed_tab_is_restored_by_window(self) -> None:
        self.messy()
        state = self.state()
        state["windows"][0]["zoomed"] = "block:main"
        self.state_path.write_text(json.dumps(state))
        self.ok("main-left")
        zoom = [c["args"] for c in self.calls() if c["method"] == "session.zoom_block"]
        self.assertEqual(zoom, [{"window_id": "window:w1", "zoom": False}])

    def test_failed_move_brings_detached_panes_back(self) -> None:
        self.messy()
        done = self.mux_layout("main-left", FAKE_REX_FAIL="session.move_block#2")
        self.assertEqual(done.returncode, 1)
        self.assertIn("mux-layout: session.move_block: Error: session.move_block: injected failure", done.stderr)
        state = self.state()
        self.assertEqual(state["detached"], [])
        self.assertEqual(sorted(state["windows"][0]["blocks"]), ["block:a", "block:b", "block:c", "block:main"])

    def test_usage_and_environment_errors(self) -> None:
        self.messy()
        for args in ([], ["tile"], ["main-left", "x"], ["gather", "a", "b"], ["offload", "--choices"],
                     ["collect", "w2", "--choices"]):
            done = self.mux_layout(*args)
            self.assertEqual(done.returncode, 2, args)
            self.assertTrue(done.stderr.startswith("usage: mux-layout"), (args, done.stderr))
        for args in (["menu"], ["collect"], ["gather"]):
            done = self.mux_layout(*args)
            self.assertEqual(done.returncode, 2, args)
            self.assertIn("only through the Rex action", done.stderr)
        done = self.mux_layout("main-left", block=None)
        self.assertEqual((done.returncode, done.stderr), (2, "mux-layout: run it in a Rex terminal (no REX_BLOCK)\n"))
        done = self.mux_layout("main-left", path=system_path())
        self.assertEqual(done.returncode, 2)
        self.assertIn("rex not found", done.stderr)
        done = self.mux_layout("main-left", block="block:gone")
        self.assertEqual(done.returncode, 1)
        self.assertIn("not found", done.stderr)
        self.assertEqual(self.mux_layout("--help").returncode, 0)
        self.assertEqual(self.calls()[-1]["method"], "session.view")

    # Presets: PATH holds only the fake rex and the fake tools, so which tools exist is the test's choice.

    def preset(self, *args: str, tools: tuple[str, ...] = (), cwd: Path | None = None) -> str:
        tool_dir = self.tmp / "tools"
        tool_dir.mkdir(exist_ok=True)
        for name in tools:
            (tool_dir / name).write_text("#!/bin/sh\n")
            (tool_dir / name).chmod(0o755)
        worktree = self.tmp / "worktree"
        (worktree / ".git").mkdir(parents=True, exist_ok=True)
        done = self.mux_layout(*args, path=f"{self.bin}:{tool_dir}", cwd=cwd or worktree,
                               XDG_STATE_HOME=str(self.tmp / "state"))
        self.assertEqual(done.returncode, 0, done.stderr)
        return done.stdout

    def opened(self, window_label: str) -> dict[str, tuple[str, str, str]]:
        """The new blocks of a window: short ID -> (label, typed line, cwd)."""
        state = self.state()
        window = next(w for w in state["windows"] if w["label"] == window_label)
        options = state.get("options", {})
        return {b.removeprefix("block:"): (label, options[b]["initial_input"], options[b]["cwd"])
                for b, label in window["blocks"].items() if b in options}

    def assert_focus_kept(self) -> None:
        self.assertNotIn("session.focus_block", self.methods())
        self.assertEqual((self.state()["active"], self.state()["windows"][0]["focused"]), ("window:w1", "block:main"))
        self.assertTrue(all(not call["args"].get("focus") for call in self.calls()))

    def test_review_opens_lazygit_and_nvim_in_a_new_tab(self) -> None:
        self.seed([window("window:w1", "work", leaf("block:main"))])
        worktree = self.tmp / "worktree"
        (worktree / ".git").mkdir(parents=True)
        (worktree / "result-7.md").write_text("RESULT: done\n")
        out = self.preset("review", "result-7.md", tools=("lazygit", "nvim"))
        self.assertEqual(out, "review: opened lazygit, nvim in tab review:result-7, focus unchanged\n")
        self.assertEqual(self.layouts(), {"work": "main", "review:result-7": ("h", 0.5, "new1", "new2")})
        self.assertEqual(self.opened("review:result-7"), {
            "new1": ("review:lazygit", "lazygit\n", str(worktree)),
            "new2": ("review:nvim", f"nvim -R '{worktree / 'result-7.md'}'\n", str(worktree))})
        self.assert_focus_kept()
        self.assertEqual(self.preset("review", "result-7.md", tools=("lazygit", "nvim")),
                         "review is already open: tab review:result-7 (close it to open it again)\n")

    def test_review_notes_and_a_missing_file(self) -> None:
        self.seed([window("window:w1", "work", leaf("block:main"))])
        plain = self.tmp / "plain"
        plain.mkdir()
        self.preset("review", cwd=plain, tools=("lazygit",))
        (git, _, _), (viewer, viewer_line, _) = self.opened("review").values()
        self.assertEqual((git, viewer), ("review:lazygit", "review:nvim"))
        self.assertIn("not a Git worktree", self.opened("review")["new1"][1])
        self.assertIn("nvim is not installed", viewer_line)
        self.log_path.write_text("")
        done = self.mux_layout("review", "nope.md", cwd=plain)
        self.assertEqual((done.returncode, done.stderr), (1, "mux-layout: review: no such file: nope.md\n"))
        self.assertEqual(self.calls(), [])

    def test_ops_opens_btop_logs_and_services(self) -> None:
        self.seed([window("window:w1", "work", leaf("block:main"))])
        out = self.preset("ops", tools=("watch", "mux-service"))
        self.assertEqual(out, "ops: opened btop, logs, services in tab ops, focus unchanged; a note instead of: btop, logs\n")
        self.assertEqual(self.layouts(), {"work": "main", "ops": ("h", 0.5, "new1", ("v", 0.5, "new2", "new3"))})
        opened = self.opened("ops")
        self.assertIn("btop is not installed", opened["new1"][1])
        self.assertEqual([opened[b][:2] for b in ("new2", "new3")],
                         [("ops:logs", opened["new2"][1]), ("ops:services", "watch -n 10 mux-service list\n")])
        self.assertIn("no mux-job logs yet", opened["new2"][1])  # none yet: a note, not tail on an empty glob
        self.assert_focus_kept()

    def test_preset_usage(self) -> None:
        self.messy()
        for args in (["cockpit"], ["ops", "x"], ["ops", "--choices"], ["review", "a.md", "b.md"], ["review", "--choices"]):
            done = self.mux_layout(*args)
            self.assertEqual(done.returncode, 2, args)
            self.assertTrue(done.stderr.startswith("usage: mux-layout"), (args, done.stderr))
        self.assertEqual(self.calls(), [])

    def test_rex_from_the_app_bundle(self) -> None:
        self.messy()
        bundled = self.home / "Library/Application Support/com.superlogical.rex/RexServer/Versions/Current/Rex Server.app/Contents/MacOS"
        bundled.mkdir(parents=True)
        shutil.copy2(self.bin / "rex", bundled / "rex")
        self.assertEqual(self.ok("main-left", path=system_path()), "main-left: 4 pane(s)\n")

    def test_no_bytecode_in_repository(self) -> None:
        lib = ROOT / "mux/lib/mux_rex"
        before = bytecode_snapshot.snapshot(lib)  # what this run writes, not what another left
        self.messy()
        self.ok("main-left")
        self.assertEqual(bytecode_snapshot.written(before, lib), [])


if __name__ == "__main__":
    unittest.main()
