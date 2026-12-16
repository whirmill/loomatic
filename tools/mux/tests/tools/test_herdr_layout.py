#!/usr/bin/env python3
"""herdr-layout plans templates and realizes them through moves Herdr accepts."""
from __future__ import annotations

import contextlib
import importlib.machinery
import importlib.util
import sys
import io
import itertools
import shutil
import tempfile
import unittest
from pathlib import Path
from typing import Any
from unittest import mock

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


class PlanTests(unittest.TestCase):
    def test_main_left_stacks_then_wraps_into_columns(self) -> None:
        self.assertEqual(layout.plan("main-left", "m", [], DESKTOP), "m")
        one = layout.plan("main-left", "m", ["a"], DESKTOP)
        self.assertEqual(layout.shape(one), ("right", "m", "a"))
        self.assertEqual(one.ratio, layout.MAIN_SHARE)
        three = layout.plan("main-left", "m", ["a", "b", "c"], DESKTOP)
        self.assertEqual(layout.shape(three), ("right", "m", ("down", "a", ("down", "b", "c"))))
        self.assertAlmostEqual(three.second.ratio, 1 / 3)
        # 79 rows fit three 20-row panes; a fourth opens a second balanced column.
        four = layout.plan("main-left", "m", ["a", "b", "c", "d"], DESKTOP)
        self.assertEqual(layout.shape(four), ("right", "m", ("right", ("down", "a", "b"), ("down", "c", "d"))))
        self.assertEqual(four.ratio, layout.MAIN_SHARE_GRID)

    def test_main_top_and_grid(self) -> None:
        # 258 columns fit three 80-column panes per row, so four make two rows of two.
        top = layout.plan("main-top", "m", ["a", "b", "c"], DESKTOP)
        self.assertEqual(layout.shape(top), ("down", "m", ("right", "a", ("right", "b", "c"))))
        top = layout.plan("main-top", "m", ["a", "b", "c", "d"], DESKTOP)
        self.assertEqual(layout.shape(top), ("down", "m", ("down", ("right", "a", "b"), ("right", "c", "d"))))
        grid = layout.plan("grid", "m", ["a", "b", "c"], DESKTOP)
        self.assertEqual(layout.shape(grid), ("down", ("right", "m", "a"), ("right", "b", "c")))
        grid = layout.plan("grid", "m", ["a", "b", "c", "d"], DESKTOP)
        self.assertEqual(layout.shape(grid), ("down", ("right", "m", ("right", "a", "b")), ("right", "c", "d")))
        with self.assertRaises(ValueError):
            layout.plan("spiral", "m", [], DESKTOP)

    def test_ratios_and_placements_rebuild_the_same_tree(self) -> None:
        target = layout.plan("main-left", "m", list("abcde"), DESKTOP)
        self.assertEqual(layout.ratios(target)[0], ([], layout.MAIN_SHARE_GRID))
        self.assertEqual([move[0] for move in layout.placements(target)], list("adbce"))
        self.assertEqual(layout.placements(target)[0], ("a", "right", "m"))


class RealizeTests(unittest.TestCase):
    def test_templates_keep_panes_and_end_in_the_planned_tree(self) -> None:
        start = layout.chain(["m", "a", "b", "c", "d"], "right")
        herdr = FakeHerdr({"t1": start, "user": "u"})
        for template in ("main-left", "main-top", "grid", "main-left"):
            with self.subTest(template=template):
                self.assertIn(template, layout.apply(herdr, template, "m"))
                tree = herdr.tree("t1")
                self.assertEqual(tree, layout.plan(template, "m", list("abcd"), DESKTOP))
                self.assertEqual(set(herdr.tabs), {"t1", "user"}, "holding tab left behind")
        self.assertEqual(herdr.tree("user"), "u")

    def test_reapplying_a_layout_only_rebalances(self) -> None:
        herdr = FakeHerdr({"t1": layout.chain(["m", "a", "b"], "right")})
        layout.apply(herdr, "main-left", "m")
        moves = len(herdr.moves)
        herdr.call("layout.set_split_ratio", tab_id="t1", path=[], ratio=0.8)
        layout.apply(herdr, "main-left", "m")
        self.assertEqual(len(herdr.moves), moves)
        self.assertEqual(herdr.tree("t1").ratio, layout.MAIN_SHARE)

    def test_main_need_not_be_first_and_keeps_others_in_order(self) -> None:
        herdr = FakeHerdr({"t1": layout.chain(["a", "m", "b"], "down")})
        layout.apply(herdr, "main-left", "m")
        self.assertEqual(layout.shape(herdr.tree("t1")), ("right", "m", ("down", "a", "b")))

    def test_offload_gives_each_other_pane_its_own_named_tab(self) -> None:
        herdr = FakeHerdr({"t1": layout.plan("main-left", "m", list("abc"), DESKTOP)},
                          labels={"a": "feat-lane-tabs", "c": "x" * 40})
        self.assertEqual(layout.apply(herdr, "offload", "m"), "moved 3 pane(s) to their own tabs")
        self.assertEqual(herdr.tree("t1"), "m")
        self.assertEqual([(pane, dest["label"]) for pane, dest in herdr.moves],
                         [("a", "feat-lane-tabs"), ("b", "title b"), ("c", "x" * layout.LABEL_CHARS)])
        self.assertEqual(len(herdr.tabs), 4)
        self.assertEqual(layout.apply(herdr, "offload", "m"), "nothing to offload")


class CollectTests(unittest.TestCase):
    def test_collect_reverses_offload_and_keeps_the_users_focus(self) -> None:
        herdr = FakeHerdr({"t1": layout.plan("main-left", "m", list("ab"), DESKTOP), "user": "u"})
        layout.apply(herdr, "offload", "m")
        lanes = [tab for tab in herdr.tabs if tab not in ("t1", "user")]
        self.assertEqual(layout.collect(herdr, "m", lanes), "collected 2 pane(s) from 2 tab(s) beside m")
        self.assertEqual(herdr.tree("t1"), layout.plan("main-left", "m", list("ab"), DESKTOP))
        self.assertEqual(set(herdr.tabs), {"t1", "user"}, "emptied lane tabs close")
        self.assertIsNone(herdr.focused)

    def test_collect_appends_tabs_in_the_given_order_and_refuses_foreign_tabs(self) -> None:
        herdr = FakeHerdr({"t1": layout.chain(["m", "x"], "down"), "p": layout.chain(["a", "b"], "right"),
                           "q": "c"})
        layout.collect(herdr, "m", ["q", "p", "q"])
        self.assertEqual(layout.leaves(herdr.tree("t1")), ["m", "x", "c", "a", "b"])
        for tabs in (["t1"], ["nope"]):
            with self.subTest(tabs=tabs), self.assertRaises(layout.HerdrError):
                layout.collect(herdr, "m", tabs)

    def test_collect_takes_a_label_or_a_unique_id_suffix_as_on_rex(self) -> None:
        """Issue #141: collect's tabs, like Rex's, by full ID, unique ID suffix or unique label; an ambiguous or
        unknown one is refused before any move."""
        herdr = FakeHerdr({"t1": "m", "tab-p": "a", "tab-q": "b", "tab-r": "c"})
        herdr.tab_labels.update({"tab-p": "lanes", "tab-q": "docs", "tab-r": "docs"})
        self.assertEqual(layout.collect(herdr, "m", ["lanes", "-q"]), "collected 2 pane(s) from 2 tab(s) beside m")
        self.assertEqual(layout.leaves(herdr.tree("t1")), ["m", "a", "b"])
        herdr = FakeHerdr({"t1": "m", "one-q": "b", "two-q": "c"})
        herdr.tab_labels.update({"one-q": "docs", "two-q": "docs"})
        for value, message in (("docs", "matches more than one"), ("-q", "matches more than one"),
                               ("nope", "is not another tab of this workspace")):
            with self.subTest(value=value), self.assertRaisesRegex(layout.HerdrError, message):
                layout.collect(herdr, "m", [value])
        self.assertEqual(herdr.moves, [])

    def test_picker_toggles_tabs_and_applies_on_enter(self) -> None:
        herdr = FakeHerdr({"t1": "m", "p": "a", "q": layout.chain(["b", "c"], "down"), "r": "d"})
        out = io.StringIO()
        with mock.patch.object(layout, "read_key", side_effect=["1", "3", "1", "2", "\r"]), \
                contextlib.redirect_stdout(out):
            self.assertIn("from 2 tab(s)", layout.run(herdr, "collect", "m", []))
        self.assertIn("Q · 2 pane(s) · idle", out.getvalue())
        self.assertEqual(layout.leaves(herdr.tree("t1")), ["m", "b", "c", "d"])
        self.assertIn("p", herdr.tabs)
        for keys in (["1", "q"], ["\n"]):
            with self.subTest(keys=keys), mock.patch.object(layout, "read_key", side_effect=keys), \
                    contextlib.redirect_stdout(io.StringIO()):
                self.assertIsNone(layout.run(herdr, "collect", "m", []), "cancel leaves the tabs alone")
        self.assertEqual(layout.run(FakeHerdr({"t1": "m"}), "collect", "m", []), "no other tab in this workspace")


class GatherTests(unittest.TestCase):
    def test_gather_brings_a_tab_beside_the_chosen_pane(self) -> None:
        herdr = FakeHerdr({"t1": "m", "lanes": layout.chain(["a", "b"], "down"), "user": "u"})
        self.assertIn("gathered 2 pane(s) beside m", layout.gather(herdr, "a", "m"))
        self.assertEqual(herdr.tree("t1"), layout.plan("main-left", "m", list("ab"), DESKTOP))
        self.assertNotIn("lanes", herdr.tabs)
        self.assertEqual(herdr.focused, "m", "the user follows the panes back")

    def test_gather_keeps_destination_panes_first_and_refuses_its_own_tab(self) -> None:
        herdr = FakeHerdr({"t1": layout.chain(["m", "x"], "down"), "lanes": layout.chain(["a", "b"], "down")})
        layout.gather(herdr, "b", "m")
        self.assertEqual(layout.leaves(herdr.tree("t1")), ["m", "x", "a", "b"])
        with self.assertRaises(layout.HerdrError):
            layout.gather(herdr, "a", "m")

    def test_gather_refuses_another_workspace_before_any_move(self) -> None:
        herdr = FakeHerdr({"t1": "m", "lanes": layout.chain(["a", "b"], "down")})
        herdr.workspaces["t1"] = "w2"
        with self.assertRaisesRegex(layout.HerdrError, "another workspace"):
            layout.gather(herdr, "a", "m")
        self.assertEqual(herdr.moves, [])

    def test_gather_takes_a_pane_label_or_a_unique_id_suffix_as_on_rex(self) -> None:
        """Issue #141: gather's destination, like Rex's, by full ID, unique ID suffix or unique label, among the panes
        of this workspace's other tabs; an ambiguous one is refused before any move."""
        herdr = FakeHerdr({"t1": "pane-m", "lanes": layout.chain(["a", "b"], "down")}, labels={"pane-m": "coord"})
        self.assertIn("gathered 2 pane(s) beside pane-m", layout.gather(herdr, "a", "coord"))
        herdr = FakeHerdr({"t1": "pane-m", "lanes": layout.chain(["a", "b"], "down")})
        self.assertIn("beside pane-m", layout.gather(herdr, "a", "-m"))
        herdr = FakeHerdr({"t1": layout.chain(["m", "x"], "right"), "lanes": "a", "far": "f"},
                          labels={"m": "dup", "x": "dup", "f": "away"})
        herdr.workspaces["far"] = "w2"
        for value, message in (("dup", "matches more than one"), ("away", "is not a pane of another tab"),
                               ("a", "already in this tab"), ("f", "another workspace")):
            with self.subTest(value=value), self.assertRaisesRegex(layout.HerdrError, message):
                layout.gather(herdr, "a", value)
        self.assertEqual(herdr.moves, [])

    def test_picker_lists_panes_of_other_tabs_and_runs_the_choice(self) -> None:
        herdr = FakeHerdr({"t1": layout.chain(["m", "x"], "right"), "lanes": layout.chain(["a", "b"], "down")})
        self.assertEqual(layout.destinations(herdr, "a"), [("m", "T1 · agent-m"), ("x", "T1 · agent-x")])
        with mock.patch.object(layout, "read_key", side_effect=["2"]), contextlib.redirect_stdout(io.StringIO()):
            self.assertIn("beside x", layout.run(herdr, "gather", "a", []))
        self.assertEqual(layout.leaves(herdr.tree("t1")), ["x", "m", "a", "b"])
        self.assertEqual(layout.run(herdr, "gather", "m", []), "no pane in another tab of this workspace")
        herdr = FakeHerdr({"t1": "m", "lanes": "a"})
        with mock.patch.object(layout, "read_key", side_effect=["6", "q"]), contextlib.redirect_stdout(io.StringIO()):
            self.assertIsNone(layout.run(herdr, "menu", "a", []), "cancel leaves the tabs alone")
        self.assertEqual(herdr.moves, [])


class PresetTests(unittest.TestCase):
    """review and ops against the fake: the panes, their lines, notes for missing tools, no focus."""

    def setUp(self) -> None:
        self.tmp = Path(tempfile.mkdtemp(prefix="herdr layout presets "))
        self.addCleanup(shutil.rmtree, self.tmp, True)
        self.bin = self.tmp / "bin"
        self.bin.mkdir()
        self.state = self.tmp / "state"
        self.worktree = self.tmp / "worktree"
        (self.worktree / ".git").mkdir(parents=True)

    def tools(self, *names: str) -> None:
        for name in names:
            path = self.bin / name
            path.write_text("#!/bin/sh\n")
            path.chmod(0o755)

    def run_preset(self, herdr: FakeHerdr, *argv: str, cwd: Path | None = None) -> str:
        env = {"PATH": str(self.bin), "HOME": str(self.tmp / "home"), "XDG_STATE_HOME": str(self.state)}
        with mock.patch.dict("os.environ", env, clear=True), \
                mock.patch.object(layout.os, "getcwd", return_value=str(cwd or self.worktree)):
            result = layout.run(herdr, argv[0], "m", list(argv[1:]))
        assert result is not None
        return result

    def assert_no_focus(self, herdr: FakeHerdr) -> None:
        self.assertNotIn("pane.focus", herdr.calls)
        self.assertIsNone(herdr.focused)

    def test_presets_match_the_shared_module(self) -> None:
        self.assertEqual(layout.PRESETS, layout.load_presets().PRESETS)

    def test_review_opens_lazygit_and_nvim_in_a_new_tab(self) -> None:
        self.tools("lazygit", "nvim")
        result = self.worktree / "result-1.md"
        result.write_text("RESULT: done\n")
        herdr = FakeHerdr({"t1": "m"})
        report = self.run_preset(herdr, "review", "result-1.md")
        self.assertEqual(report, "review: opened lazygit, nvim in tab review:result-1, focus unchanged")
        tab = next(tab for tab, label in herdr.tab_labels.items() if label == "review:result-1")
        git, viewer = layout.leaves(herdr.tree(tab))
        self.assertEqual(layout.shape(herdr.tree(tab)), ("right", git, viewer))
        self.assertEqual((herdr.labels[git], herdr.typed[git]), ("review:lazygit", "lazygit"))
        self.assertEqual((herdr.labels[viewer], herdr.typed[viewer]), ("review:nvim", f"nvim -R '{result.resolve()}'"))
        self.assertEqual(herdr.tree("t1"), "m")
        self.assert_no_focus(herdr)
        self.assertEqual(self.run_preset(herdr, "review", "result-1.md"),
                         "review is already open: tab review:result-1 (close it to open it again)")

    def test_review_notes_missing_nvim_and_a_directory_outside_git(self) -> None:
        self.tools("lazygit")
        (self.state / "lane").mkdir(parents=True)
        outside = self.tmp / "plain"
        outside.mkdir()
        herdr = FakeHerdr({"t1": "m"})
        self.run_preset(herdr, "review", cwd=outside)
        tab = next(tab for tab, label in herdr.tab_labels.items() if label == "review")
        git, viewer = layout.leaves(herdr.tree(tab))
        self.assertIn("not a Git worktree", herdr.typed[git])
        self.assertIn("nvim is not installed", herdr.typed[viewer])
        self.assertIn("default dependency", herdr.typed[viewer])

    def test_review_without_a_file_browses_the_lane_results(self) -> None:
        self.tools("lazygit", "nvim")
        (self.state / "lane").mkdir(parents=True)
        herdr = FakeHerdr({"t1": "m"})
        self.run_preset(herdr, "review")
        viewer = layout.leaves(herdr.tree(next(iter(set(herdr.tabs) - {"t1"}))))[1]
        self.assertEqual(herdr.typed[viewer], f"nvim -R '{self.state / 'lane'}'")

    def test_review_of_a_missing_file_opens_nothing(self) -> None:
        herdr = FakeHerdr({"t1": "m"})
        with self.assertRaisesRegex(layout.HerdrError, "review: no such file: nope.md"):
            self.run_preset(herdr, "review", "nope.md")
        self.assertEqual(list(herdr.tabs), ["t1"])
        self.assertEqual(herdr.typed, {})

    def test_ops_opens_btop_logs_and_services_in_a_new_tab(self) -> None:
        self.tools("btop", "watch", "mux-service")
        jobs = self.state / "mux-job" / "herdr"
        jobs.mkdir(parents=True)
        (jobs / "build.log").write_text("ok\n")
        herdr = FakeHerdr({"t1": "m"})
        self.assertEqual(self.run_preset(herdr, "ops"),
                         "ops: opened btop, logs, services in tab ops, focus unchanged")
        tab = next(tab for tab, label in herdr.tab_labels.items() if label == "ops")
        btop, logs, services = layout.leaves(herdr.tree(tab))
        self.assertEqual(layout.shape(herdr.tree(tab)), ("right", btop, ("down", logs, services)))
        self.assertEqual(herdr.typed, {btop: "btop", logs: f"tail -n 20 -F '{jobs}'/*.log",
                                       services: "watch -n 10 mux-service list"})
        self.assertEqual([herdr.labels[pane] for pane in (btop, logs, services)],
                         ["ops:btop", "ops:logs", "ops:services"])
        self.assert_no_focus(herdr)
        self.assertEqual(self.run_preset(herdr, "ops"), "ops is already open: tab ops (close it to open it again)")

    def test_ops_notes_each_missing_tool(self) -> None:
        herdr = FakeHerdr({"t1": "m"})
        report = self.run_preset(herdr, "ops")
        self.assertTrue(report.endswith("; a note instead of: btop, logs, services"), report)
        tab = next(tab for tab, label in herdr.tab_labels.items() if label == "ops")
        btop, logs, services = (herdr.typed[pane] for pane in layout.leaves(herdr.tree(tab)))
        self.assertIn("btop is not installed", btop)
        # The toolkit is a component since its packages moved to the package lists (#171, 8a).
        self.assertIn("installer/sync.py install --yes --components toolkit", btop)
        self.assertIn("no mux-job logs yet", logs)
        self.assertIn("watch is not installed", services)
        self.assertIn("--components toolkit", services)


class CommandLineTests(unittest.TestCase):
    def test_usage_and_environment_errors(self) -> None:
        with contextlib.redirect_stderr(io.StringIO()):
            self.assertEqual(layout.main([]), 2)
            self.assertEqual(layout.main(["spiral"]), 2)
            self.assertEqual(layout.main(["main-left", "m"]), 2)
            self.assertEqual(layout.main(["gather", "m", "x"]), 2)
            self.assertEqual(layout.main(["menu", "x"]), 2)
            self.assertEqual(layout.main(["ops", "x"]), 2)
            self.assertEqual(layout.main(["review", "a.md", "b.md"]), 2)
            with mock.patch.dict("os.environ", {}, clear=True):
                self.assertEqual(layout.main(["main-left"]), 2)
        # Issue #141: -h and --help print the usage and the help on stdout and exit 0, as mux-layout on Rex.
        for flag in ("-h", "--help"):
            with self.subTest(flag=flag), contextlib.redirect_stdout(io.StringIO()) as out:
                self.assertEqual(layout.main([flag]), 0)
            self.assertTrue(out.getvalue().startswith("usage: herdr-layout "), out.getvalue())
            self.assertIn("Arrange the panes of one Herdr tab", out.getvalue())


    def test_mux_layout_runs_herdr_layout_on_the_herdr_backend(self) -> None:
        """Issue #141: mux-layout with MUX_BACKEND=herdr execs herdr-layout (its sibling or on PATH); --help answers."""
        import os
        import subprocess
        root = Path(__file__).resolve().parents[4]
        with tempfile.TemporaryDirectory() as tmp:
            (Path(tmp) / "herdr-layout").symlink_to(root / "tools/mux/bin/herdr-layout")
            env = {"PATH": f"{tmp}:{os.environ.get('PATH', '')}", "HOME": tmp, "MUX_BACKEND": "herdr"}
            done = subprocess.run([sys.executable, str(root / "tools/mux/bin/mux-layout"), "--help"], env=env,
                                  capture_output=True, text=True, timeout=60)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertTrue(done.stdout.startswith("usage: herdr-layout "), done.stdout)

if __name__ == "__main__":
    unittest.main()
