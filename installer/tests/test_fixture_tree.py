#!/usr/bin/env python3
"""The fixture repository's switch (installer/tests/fixture_tree.py, #228): LOOMATIC_INSTALLER_TREES selects the
checkout's own trees with "checkout" and refuses any other value, so a misspelled switch never reruns the fixture
where pr-gate means the real trees."""
from __future__ import annotations

import os
import unittest
from unittest import mock

import fixture_tree


class TreeSwitchTests(unittest.TestCase):
    def test_checkout_selects_the_checkout(self) -> None:
        with mock.patch.dict(os.environ, {fixture_tree.TREES: "checkout"}):
            self.assertEqual(fixture_tree.fixture_repo(), fixture_tree.CHECKOUT)

    def test_an_unknown_value_is_refused(self) -> None:
        for value in ("real", "1", "Checkout", "fixture"):
            with self.subTest(value), mock.patch.dict(os.environ, {fixture_tree.TREES: value}):
                with self.assertRaisesRegex(ValueError, fixture_tree.TREES):
                    fixture_tree.fixture_repo()


if __name__ == "__main__":
    unittest.main()
