#!/usr/bin/env python3
"""pi-render's standalone lockfile and the repository's root workspace lock pin the same tree (#174).

The bootstrap runs `npm ci` on pi-render's own package-lock.json in the installed package (a Pi local package installs
no dependencies itself); the root package-lock.json (the npm workspace of pi-packages/* and tests/pi-testkit) locks the
same dependencies for the checkout. pi-packages/pi-render/README.md gives the update order: the package's lock first
(`npm install --workspaces=false` there), then the root one.
"""
from __future__ import annotations

import json
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
PACKAGE = ROOT / "pi-packages/pi-render"
PINNED = ("version", "resolved", "integrity", "license")


def installed(lock: dict) -> dict[str, dict]:
    """The lock's installed packages by node_modules path (workspace links left out)."""
    return {key: value for key, value in lock["packages"].items()
            if key.startswith("node_modules/") and not value.get("link")}


class RenderLockTests(unittest.TestCase):
    def test_the_standalone_lock_pins_what_the_root_lock_pins(self) -> None:
        self.assertTrue((PACKAGE / "package-lock.json").is_file(), "pi-render keeps its standalone lock")
        manifest = json.loads((PACKAGE / "package.json").read_text())
        own = json.loads((PACKAGE / "package-lock.json").read_text())
        root = json.loads((ROOT / "package-lock.json").read_text())
        workspace = root["packages"].get("pi-packages/pi-render")
        self.assertIsNotNone(workspace, "the root lock has pi-render's workspace")
        self.assertEqual(workspace.get("dependencies"), manifest["dependencies"])
        self.assertEqual(own["packages"][""]["dependencies"], manifest["dependencies"])
        mine, shared = installed(own), installed(root)
        self.assertTrue(mine)
        for key, entry in mine.items():
            with self.subTest(package=key):
                self.assertIn(key, shared)
                self.assertEqual({field: shared[key].get(field) for field in PINNED},
                                 {field: entry.get(field) for field in PINNED})


if __name__ == "__main__":
    unittest.main()
