#!/usr/bin/env python3
"""The settings merger's shared primitives (harness/merge.py, #239 stage 15): what every harness installer's merge
relies on. The per-harness rules stay tested with their harness (test_claude_bootstrap, test_pi_bootstrap,
test_antigravity_bootstrap, test_codex_config_render, test_billing_overrides)."""
from __future__ import annotations

import unittest

from harness.merge import deep_merge, merge_leaves, merged, string_array, union_strings

SECRET = "opaque-fixture-value"


class DeepMergeTests(unittest.TestCase):
    def test_objects_merge_at_every_depth_and_other_values_replace_whole(self) -> None:
        local = {"tools": {"check": {"x": 1, "enabled": False}, "other": {"y": 2}}, "list": [1, 2, 3], "mine": True}
        managed = {"tools": {"check": {"enabled": True}}, "list": [9], "new": {"a": {"b": 1}}}
        deep_merge(local, managed)
        self.assertEqual(local, {"tools": {"check": {"x": 1, "enabled": True}, "other": {"y": 2}}, "list": [9],
                                 "mine": True, "new": {"a": {"b": 1}}})

    def test_the_merged_values_are_copies(self) -> None:
        managed = {"list": [1], "table": {"inner": [2]}}
        local: dict = {}
        deep_merge(local, managed)
        local["list"].append(3)
        local["table"]["inner"].append(4)
        self.assertEqual(managed, {"list": [1], "table": {"inner": [2]}})

    def test_a_managed_object_replaces_a_local_non_object_unless_strict(self) -> None:
        local = {"permissions": SECRET}
        deep_merge(local, {"permissions": {"allow": []}})
        self.assertEqual(local, {"permissions": {"allow": []}})
        for current in ({"permissions": SECRET}, {"outer": {"permissions": SECRET}}, {"permissions": None}):
            with self.subTest(current=current):
                managed = {"permissions": {"allow": []}} if "outer" not in current else {"outer": {"permissions": {}}}
                with self.assertRaisesRegex(ValueError, "^Claude managed setting permissions must be an object$") \
                        as caught:
                    deep_merge(current, managed, strict="Claude")
                self.assertNotIn(SECRET, str(caught.exception))

    def test_strict_merges_a_missing_object_as_a_copy(self) -> None:
        managed = {"env": {"A": ""}}
        local: dict = {}
        deep_merge(local, managed, strict="Claude")
        self.assertEqual(local, managed)
        self.assertIsNot(local["env"], managed["env"])

    def test_merged_changes_neither_argument(self) -> None:
        base = {"features": {"a": True}, "list": [1]}
        overlay = {"features": {"b": False}, "list": [2]}
        result = merged(base, overlay)
        self.assertEqual(result, {"features": {"a": True, "b": False}, "list": [2]})
        result["features"]["c"] = 1
        result["list"].append(3)
        self.assertEqual((base, overlay), ({"features": {"a": True}, "list": [1]},
                                           {"features": {"b": False}, "list": [2]}))


class StringAndLeafTests(unittest.TestCase):
    def test_union_keeps_the_first_order_and_each_string_once(self) -> None:
        self.assertEqual(union_strings(["b", "a", "b"], ["c", "a", "d"]), ["b", "a", "c", "d"])
        self.assertEqual(union_strings([], ["x"]), ["x"])

    def test_a_string_array_is_checked_by_label_never_by_value(self) -> None:
        self.assertEqual(string_array(["a"], "Pi skills"), ["a"])
        for value in (SECRET, [SECRET, 1], None, {"a": SECRET}):
            with self.subTest(value=value):
                with self.assertRaisesRegex(ValueError, "^Pi skills must be a string array$") as caught:
                    string_array(value, "Pi skills")
                self.assertNotIn(SECRET, str(caught.exception))

    def test_leaves_replace_top_level_keys_whole_and_keep_the_rest(self) -> None:
        current = {"guidance": {"description": "old", "local": 1}, "collapseKey": "c"}
        managed = {"guidance": {"description": "new"}}
        result = merge_leaves(current, managed)
        self.assertEqual(result, {"guidance": {"description": "new"}, "collapseKey": "c"})
        result["guidance"]["x"] = 1
        self.assertEqual(managed, {"guidance": {"description": "new"}})
        self.assertEqual(current["guidance"], {"description": "old", "local": 1})


if __name__ == "__main__":
    unittest.main()
