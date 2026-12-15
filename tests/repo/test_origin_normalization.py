#!/usr/bin/env python3
"""Remote normalization agrees across its three copies: mux_shared's (the lane engine imports it), Engram's and
forge-task's mirrors, each installed on its own. Split out of tools/mux/tests/lane/test_lane_start.py (#174): it
reads three units, so it is a repository test; the modules come from the root pytest pythonpath (tools/mux/lib,
tools/engram/lib) and, until forge moves to tools/forge/lib, from the forge-pr-workflow skill's scripts/."""
from __future__ import annotations

import importlib
import sys
import unittest
from pathlib import Path

sys.dont_write_bytecode = True  # imported from the repository's sources: no __pycache__ there

ROOT = Path(__file__).resolve().parents[2]


class LifecycleStartTests(unittest.TestCase):
    """The class of the suite it was split from, so its test id is unchanged but for the path (#174)."""

    def test_origin_normalization_matches_engram_and_forge_task(self) -> None:
        # One implementation in mux_shared (lane imports it); forge-task's and Engram's are mirrors, each
        # installed on its own.
        importlib.import_module("mux_lane.trust")
        lane = sys.modules["mux_shared"]
        self.assertIs(sys.modules["mux_lane.trust"].normalize_remote, lane.normalize_remote)
        engram = importlib.import_module("engram_app.base")
        sys.path.insert(0, str(ROOT / "skills/forge-pr-workflow/scripts"))
        self.addCleanup(sys.path.remove, str(ROOT / "skills/forge-pr-workflow/scripts"))
        written, sys.dont_write_bytecode = sys.dont_write_bytecode, True
        self.addCleanup(setattr, sys, "dont_write_bytecode", written)
        forge = importlib.import_module("forge.core")
        for url in ("git@github.com:Owner/Repo.git", "ssh://git@github.com:22/owner/repo", "https://github.com/owner/repo/",
                    "https://user@gitlab.example.com/group/sub/repo.git", "/local/path", "file:///x", "", None,
                    "git@github.com:a/../b.git"):
            self.assertEqual(lane.normalize_remote(url), engram.normalize_remote(url), url)
            self.assertEqual(forge.normalize_remote(url), engram.normalize_remote(url), url)


if __name__ == "__main__":
    unittest.main()
