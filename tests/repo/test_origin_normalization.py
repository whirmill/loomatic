#!/usr/bin/env python3
"""Remote normalization agrees across its three copies: mux_shared's (the lane engine imports it), Engram's and
forge-task's mirrors, each installed on its own. Split out of tools/mux/tests/lane/test_lane_start.py (#174): it
reads three units, so it is a repository test. The modules come from the three units' own lib directories
(tools/mux/lib, tools/engram/lib, tools/forge/lib), given to a child interpreter as its PYTHONPATH (stage 7f: the root
pytest configuration has no pythonpath), which writes no bytecode into the checkout."""
from __future__ import annotations

import os
import subprocess
import sys
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
LIBS = ("tools/mux/lib", "tools/engram/lib", "tools/forge/lib")
URLS = ("git@github.com:Owner/Repo.git", "ssh://git@github.com:22/owner/repo", "https://github.com/owner/repo/",
        "https://user@gitlab.example.com/group/sub/repo.git", "/local/path", "file:///x", "", None,
        "git@github.com:a/../b.git")
# One implementation in mux_shared (lane imports it); forge-task's and Engram's are mirrors, each installed on its own.
CHECK = """
import importlib, sys
importlib.import_module("mux_lane.trust")
lane = sys.modules["mux_shared"]
assert sys.modules["mux_lane.trust"].normalize_remote is lane.normalize_remote, "mux_lane.trust has its own copy"
engram = importlib.import_module("engram_app.base")
forge = importlib.import_module("forge.core")
for url in URLS:
    assert lane.normalize_remote(url) == engram.normalize_remote(url), ("mux_shared", url)
    assert forge.normalize_remote(url) == engram.normalize_remote(url), ("forge", url)
print("ok", len(URLS))
"""


class LifecycleStartTests(unittest.TestCase):
    """The class of the suite it was split from, so its test id is unchanged but for the path (#174)."""

    def test_origin_normalization_matches_engram_and_forge_task(self) -> None:
        env = os.environ | {"PYTHONPATH": os.pathsep.join(str(ROOT / lib) for lib in LIBS),
                            "PYTHONDONTWRITEBYTECODE": "1"}
        result = subprocess.run([sys.executable, "-B", "-c", f"URLS = {URLS!r}\n{CHECK}"], cwd=ROOT, env=env,
                                capture_output=True, text=True, timeout=60, check=False)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(result.stdout.strip(), f"ok {len(URLS)}")


if __name__ == "__main__":
    unittest.main()
