#!/usr/bin/env python3
"""Remote normalization agrees across its copies: mux_shared's (the lane engine imports it), Engram's mirror and
forge-task's Go port, each installed on its own. Split out of tools/mux/tests/lane/test_lane_start.py (#174): it
reads three units, so it is a repository test. The Python modules come from their units' own lib directories
(tools/mux/lib, tools/engram/lib), given to a child interpreter as its PYTHONPATH (stage 7f: the root pytest
configuration has no pythonpath), which writes no bytecode into the checkout. forge-task is Go since #307: its
normalizeRemote's table test (tools/forge/internal/forgetask/pyval_test.go, run by the forge unit) pins the same
results, which this test checks are the ones the Python copies give."""
from __future__ import annotations

import os
import subprocess
import sys
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
LIBS = ("tools/mux/lib", "tools/engram/lib")
# Each URL and its normalized form (None: no network remote to match).
EXPECTED = {"git@github.com:Owner/Repo.git": "github.com/owner/repo",
            "ssh://git@github.com:22/owner/repo": "github.com/owner/repo",
            "https://github.com/owner/repo/": "github.com/owner/repo",
            "https://user@gitlab.example.com/group/sub/repo.git": "gitlab.example.com/group/sub/repo",
            "/local/path": None, "file:///x": None, "": None, None: None, "git@github.com:a/../b.git": None}
URLS = tuple(EXPECTED)
# One implementation in mux_shared (lane imports it); Engram's is a mirror, installed on its own.
CHECK = """
import importlib, sys
importlib.import_module("mux_lane.trust")
lane = sys.modules["mux_shared"]
assert sys.modules["mux_lane.trust"].normalize_remote is lane.normalize_remote, "mux_lane.trust has its own copy"
engram = importlib.import_module("engram_app.base")
for url, expected in EXPECTED.items():
    assert lane.normalize_remote(url) == expected, ("mux_shared", url)
    assert engram.normalize_remote(url) == expected, ("engram", url)
print("ok", len(EXPECTED))
"""
GO_TABLE = ROOT / "tools/forge/internal/forgetask/pyval_test.go"


class LifecycleStartTests(unittest.TestCase):
    """The class of the suite it was split from, so its test id is unchanged but for the path (#174)."""

    def test_origin_normalization_matches_engram_and_forge_task(self) -> None:
        env = os.environ | {"PYTHONPATH": os.pathsep.join(str(ROOT / lib) for lib in LIBS),
                            "PYTHONDONTWRITEBYTECODE": "1"}
        result = subprocess.run([sys.executable, "-B", "-c", f"EXPECTED = {EXPECTED!r}\n{CHECK}"], cwd=ROOT, env=env,
                                capture_output=True, text=True, timeout=60, check=False)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(result.stdout.strip(), f"ok {len(EXPECTED)}")
        # forge-task's Go table holds every string URL with the same result ("" where the Python gives None).
        table = GO_TABLE.read_text(encoding="utf-8")
        for url, expected in EXPECTED.items():
            if url is not None:
                self.assertIn(f'{{"{url}", "{expected or ""}"}}', table, url)


if __name__ == "__main__":
    unittest.main()
