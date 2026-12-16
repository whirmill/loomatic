"""mux-layout's planner, the same for every provider (mux_layout_plan: plan, placements, ratios), in process. The
commands' lifecycle over each provider's adapter is the provider contract suite's (test_mux_provider_contract.py, the
layout cases); each adapter's own moves are its provider's suite's (moved from test_herdr_layout.py's PlanTests,
#211)."""
from __future__ import annotations

import unittest

import mux_layout_plan as layout

DESKTOP = layout.Area(258, 79)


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
        # (pane, direction, anchor, ratio): the ratio for a provider that sets it as it creates the split (Rex);
        # Herdr's (pane, direction, target): test_mux_herdr_provider.py's HerdrPlacementTests.
        self.assertEqual(layout.placements(target)[0], ("a", "right", "m", layout.MAIN_SHARE_GRID))
