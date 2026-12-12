#!/usr/bin/env python3
"""Parameterised mux-layout conformance suite over both HerdrLayout and RexLayout adapters (issue #1).

Runs the exact same layout scenarios through mux_layout_plan (apply, collect, gather, run) over
HerdrLayout (herdr-layout) and RexLayout (mux_rex.layout), plus CLI round-trips through
mux/bin/mux-layout with mux_shared.seam_env("mux-layout", backend, ...):
- apply: main-left, main-top, grid (exact tree shape and split ratios, main stays first, others keep order)
- apply: re-applying an already-matching shape resizes only without detaching or moving panes
- apply: offload (main alone, each other pane in its own tab named after its label; second offload is a no-op)
- collect: by tab label, unique ID suffix and full ID (panes brought main-left beside main; bad targets refused)
- gather: moves source tab's panes main-left beside destination pane and focuses destination (same-tab refused)
- run: uniform command dispatcher for templates, offload, collect and gather
- CLI end-to-end: mux/bin/mux-layout main-left, offload and collect via Herdr Unix socket and fake rex CLI
"""
from __future__ import annotations

import itertools
import json
import socket
import subprocess
import sys
import tempfile
import threading
from pathlib import Path
from typing import Any

import pytest

sys.dont_write_bytecode = True

ROOT = Path(__file__).resolve().parents[1]
MUX_LIB = ROOT / "mux/lib"
SCRIPTS = ROOT / "scripts"
HERDR_BIN = ROOT / "herdr/bin"
LAYOUT_LAUNCHER = ROOT / "mux/bin/mux-layout"
for _entry in (MUX_LIB, SCRIPTS):
    if str(_entry) not in sys.path:
        sys.path.insert(0, str(_entry))

import mux_layout_plan  # noqa: E402
from gate_python import system_path  # noqa: E402
from mux_layout_plan import Area, Node, Split, chain, leaves, plan, ratios, shape  # noqa: E402
from mux_rex import layout as rex_layout  # noqa: E402
from mux_shared import BACKEND_NAMES, seam_env  # noqa: E402
from test_herdr_layout import DESKTOP, FakeHerdr, layout as herdr_layout  # noqa: E402
from test_mux_rex_layout import FAKE_REX as FAKE_REX_LAYOUT_BODY  # noqa: E402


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


# ---------------------------------------------------------------------------
# Parameterised adapter conformance scenarios
# ---------------------------------------------------------------------------

@pytest.mark.parametrize("backend", BACKEND_NAMES)
@pytest.mark.parametrize("template", ["main-left", "main-top", "grid"])
def test_layout_apply_templates_produce_planned_tree(backend: str, template: str) -> None:
    initial = chain(["p1", "p2", "p3", "p4"], "right")
    driver = LayoutDriver(backend, {"t1": initial})

    report = mux_layout_plan.apply(driver.adapter, template, "p1")
    assert report == f"{template}: 4 pane(s)"

    expected = plan(template, "p1", ["p2", "p3", "p4"], DESKTOP)
    actual = driver.trees()["t1"]
    _assert_trees_equal(actual, expected)
    assert leaves(actual) == ["p1", "p2", "p3", "p4"]


@pytest.mark.parametrize("backend", BACKEND_NAMES)
def test_layout_reapply_same_shape_only_resizes(backend: str) -> None:
    # Already has main-left shape, but with skewed ratios (0.25 / 0.25).
    skewed = Split("right", 0.25, "p1", Split("down", 0.25, "p2", "p3"))
    driver = LayoutDriver(backend, {"t1": skewed})

    report = mux_layout_plan.apply(driver.adapter, "main-left", "p1")
    assert report == "main-left: 3 pane(s)"
    _assert_trees_equal(driver.trees()["t1"], plan("main-left", "p1", ["p2", "p3"], DESKTOP))

    calls = driver.call_names()
    if backend == "rex":
        assert "session.resize_pane" in calls
        assert "session.detach_block" not in calls
        assert "session.move_block" not in calls
    else:
        assert "layout.set_split_ratio" in calls
        assert "pane.move" not in calls


@pytest.mark.parametrize("backend", BACKEND_NAMES)
def test_layout_apply_rebuild_uses_backend_call_sequence(backend: str) -> None:
    # Vertical stack -> main-left requires a full rebuild on both adapters.
    stacked = chain(["p1", "p2", "p3"], "down")
    driver = LayoutDriver(backend, {"t1": stacked})

    mux_layout_plan.apply(driver.adapter, "main-left", "p1")
    calls = driver.call_names()
    if backend == "rex":
        detach_idx = [i for i, c in enumerate(calls) if c == "session.detach_block"]
        move_idx = [i for i, c in enumerate(calls) if c == "session.move_block"]
        assert len(detach_idx) == 2 and len(move_idx) == 2
        assert max(detach_idx) < min(move_idx), f"Rex must detach all others before moving them back: {calls}"
    else:
        moves = driver.fake.moves
        assert len(moves) == 4  # 2 to holding tab, 2 back to t1
        assert moves[0][1]["type"] == "new_tab" and moves[0][1]["label"] == herdr_layout.HOLDING_LABEL
        assert moves[1][1]["type"] == "tab" and moves[1][1]["tab_id"] != "t1"
        assert all(m[1]["type"] == "tab" and m[1]["tab_id"] == "t1" for m in moves[2:])
        assert "layout.set_split_ratio" in calls


@pytest.mark.parametrize("backend", BACKEND_NAMES)
def test_layout_offload_and_noop_when_alone(backend: str) -> None:
    initial = chain(["p1", "p2", "p3"], "right")
    driver = LayoutDriver(backend, {"t1": initial}, labels={"p1": "coord", "p2": "api", "p3": "web"})

    report = mux_layout_plan.apply(driver.adapter, "offload", "p1")
    assert report == "moved 2 pane(s) to their own tabs"

    trees = driver.trees()
    assert trees["t1"] == "p1", "main pane must remain alone in its tab"
    assert len(trees) == 3
    other_tab_panes = {driver.tab_labels()[tid]: leaves(root) for tid, root in trees.items() if tid != "t1"}
    assert other_tab_panes == {"api": ["p2"], "web": ["p3"]}

    if backend == "rex":
        calls = driver.call_names()
        assert calls.count("session.new_window") == 2
        assert calls.count("block.close") == 2  # placeholders closed

    again = mux_layout_plan.apply(driver.adapter, "offload", "p1")
    assert again == "nothing to offload"


@pytest.mark.parametrize("backend", BACKEND_NAMES)
def test_layout_collect_by_label_suffix_and_full_id(backend: str) -> None:
    driver = LayoutDriver(
        backend,
        {"tab:main": "p1", "tab:alpha-1": "p2", "tab:beta-2": Split("down", 0.5, "p3", "p4")},
        tab_labels={"tab:main": "coord", "tab:alpha-1": "workers", "tab:beta-2": "review"},
    )

    # Collect by label ("workers") and unique ID suffix ("beta-2").
    report = mux_layout_plan.collect(driver.adapter, "p1", ["workers", "beta-2"])
    assert report == "collected 3 pane(s) from 2 tab(s) beside p1"

    trees = driver.trees()
    assert list(trees.keys()) == ["tab:main"]
    _assert_trees_equal(trees["tab:main"], plan("main-left", "p1", ["p2", "p3", "p4"], DESKTOP))


@pytest.mark.parametrize("backend", BACKEND_NAMES)
def test_layout_collect_refuses_unknown_target_without_moving(backend: str) -> None:
    driver = LayoutDriver(
        backend,
        {"t1": "p1", "t2": "p2"},
        tab_labels={"t1": "coord", "t2": "worker"},
    )
    before = driver.trees()
    with pytest.raises(driver.error_type):
        mux_layout_plan.collect(driver.adapter, "p1", ["nonexistent"])
    assert driver.trees() == before


@pytest.mark.parametrize("backend", BACKEND_NAMES)
def test_layout_gather_moves_panes_and_focuses_destination(backend: str) -> None:
    driver = LayoutDriver(
        backend,
        {"t1": Split("right", 0.5, "p1", "p2"), "t2": "p3"},
        labels={"p1": "a", "p2": "b", "p3": "dest-pane"},
        tab_labels={"t1": "src", "t2": "dst"},
    )

    report = mux_layout_plan.gather(driver.adapter, "p1", "dest-pane")
    assert report == "gathered 2 pane(s) beside p3"

    trees = driver.trees()
    assert list(trees.keys()) == ["t2"]
    _assert_trees_equal(trees["t2"], plan("main-left", "p3", ["p1", "p2"], DESKTOP))
    assert driver.fake.focused == "p3"


@pytest.mark.parametrize("backend", BACKEND_NAMES)
def test_layout_gather_refuses_same_tab_target(backend: str) -> None:
    driver = LayoutDriver(
        backend,
        {"t1": Split("right", 0.5, "p1", "p2"), "t2": "p3"},
        labels={"p1": "a", "p2": "b", "p3": "c"},
    )
    before = driver.trees()
    with pytest.raises(driver.error_type):
        mux_layout_plan.gather(driver.adapter, "p1", "p2")
    assert driver.trees() == before


@pytest.mark.parametrize("backend", BACKEND_NAMES)
def test_layout_run_dispatches_all_commands(backend: str) -> None:
    driver = LayoutDriver(
        backend,
        {"t1": Split("down", 0.5, "p1", "p2"), "t2": "p3"},
        labels={"p1": "main", "p2": "side", "p3": "other"},
        tab_labels={"t1": "one", "t2": "two"},
    )

    assert mux_layout_plan.run(driver.adapter, "main-left", "p1", []) == "main-left: 2 pane(s)"
    assert mux_layout_plan.run(driver.adapter, "collect", "p1", ["two"]) == "collected 1 pane(s) from 1 tab(s) beside p1"
    assert mux_layout_plan.run(driver.adapter, "offload", "p1", []) == "moved 2 pane(s) to their own tabs"
    assert leaves(driver.trees()["t1"]) == ["p1"]


# ---------------------------------------------------------------------------
# End-to-end CLI conformance through mux/bin/mux-layout and seam_env
# ---------------------------------------------------------------------------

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


@pytest.mark.parametrize("backend", BACKEND_NAMES)
def test_mux_layout_cli_apply_offload_collect_roundtrip(backend: str) -> None:
    # Keep Unix socket paths well under macOS's 104-byte AF_UNIX limit.
    with tempfile.TemporaryDirectory(prefix="mlc-", dir="/tmp" if Path("/tmp").is_dir() else None) as raw:
        tmp = Path(raw)
        bin_dir = tmp / "bin"
        bin_dir.mkdir()
        home = tmp / "home"
        home.mkdir()

        base_env = {
            "PATH": system_path(),
            "HOME": str(home),
            "LANG": "C.UTF-8",
            "LC_ALL": "C.UTF-8",
            "PYTHONDONTWRITEBYTECODE": "1",
        }
        env = seam_env("mux-layout", backend, bin_dir, base_env, commands_dir=HERDR_BIN)
        server: _HerdrSocketServer | None = None

        if backend == "herdr":
            fake_herdr = FakeHerdr(
                {"t1": Split("down", 0.5, "p1", "p2")},
                labels={"p1": "coord", "p2": "worker"},
            )
            sock_path = tmp / "h.sock"
            server = _HerdrSocketServer(sock_path, fake_herdr)
            env.update({"HERDR_SOCKET_PATH": str(sock_path), "HERDR_PANE_ID": "p1", "HERDR_ENV": "1"})
        else:
            rex_script = bin_dir / "rex"
            rex_script.write_text(f"#!{sys.executable}\n{FAKE_REX_LAYOUT_BODY}", encoding="utf-8")
            rex_script.chmod(0o755)
            state_file = tmp / "rex-layout.json"
            log_file = tmp / "rex-layout.jsonl"
            log_file.touch()
            state_file.write_text(json.dumps({
                "session_id": "session:s1",
                "active": "window:w1",
                "windows": [{
                    "window_id": "window:w1",
                    "label": "main",
                    "focused": "block:b1",
                    "layout": {
                        "split": {
                            "split_id": "split:1",
                            "direction": "vertical",
                            "ratio": 0.5,
                            "before": {"block_id": "block:b1"},
                            "after": {"block_id": "block:b2"},
                        }
                    },
                    "blocks": {"block:b1": "coord", "block:b2": "worker"},
                }],
                "detached": [],
                "detached_labels": {},
                "sizes": {"block:b1": [258, 39, True], "block:b2": [258, 40, True]},
                "titles": {},
                "next": 0,
            }), encoding="utf-8")
            env.update({"REX_BLOCK": "block:b1", "FAKE_REX_STATE": str(state_file), "FAKE_REX_LOG": str(log_file)})

        try:
            def run_cli(*args: str) -> subprocess.CompletedProcess[str]:
                return subprocess.run(
                    [sys.executable, str(LAYOUT_LAUNCHER), *args],
                    env=env,
                    capture_output=True,
                    text=True,
                    timeout=20.0,
                    check=False,
                )

            r_apply = run_cli("main-left")
            assert r_apply.returncode == 0, r_apply.stdout + r_apply.stderr
            assert "main-left: 2 pane(s)" in r_apply.stdout

            r_offload = run_cli("offload")
            assert r_offload.returncode == 0, r_offload.stdout + r_offload.stderr
            assert "moved 1 pane(s) to their own tabs" in r_offload.stdout

            r_collect = run_cli("collect", "worker")
            assert r_collect.returncode == 0, r_collect.stdout + r_collect.stderr
            assert "collected 1 pane(s) from 1 tab(s)" in r_collect.stdout
        finally:
            if server is not None:
                server.close()
