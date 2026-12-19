#!/usr/bin/env python3
"""Remote normalization agrees across its copies: loomux's (shared.NormalizeRemote, which the lane engine uses), and
Engram's and forge-task's mirrors, each installed on its own. Split out of tools/mux/tests/lane/test_lane_start.py
(#174): it reads three units, so it is a repository test. All three are Go (agent-memory since #306, forge-task since
#307, loomux since #310, when this test stopped running mux_shared's Python copy): each one's table test (GO_TABLES,
run by its unit) pins the same results, which this test checks are EXPECTED ("" where a remote has no network form),
and the lane engine keeps no copy of its own."""
from __future__ import annotations

import re
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
# Each URL and its normalized form ("": no network remote to match).
EXPECTED = {"git@github.com:Owner/Repo.git": "github.com/owner/repo",
            "ssh://git@github.com:22/owner/repo": "github.com/owner/repo",
            "https://github.com/owner/repo/": "github.com/owner/repo",
            "https://user@gitlab.example.com/group/sub/repo.git": "gitlab.example.com/group/sub/repo",
            "/local/path": "", "file:///x": "", "": "", "git@github.com:a/../b.git": ""}
GO_TABLES = (ROOT / "tools/loomux/internal/shared/origin_test.go",
             ROOT / "tools/forge/internal/forgetask/pyval_test.go", ROOT / "tools/engram/internal/memory/origin_test.go")
# loomux's one implementation: no other normalize function in its sources.
LOOMUX = ROOT / "tools/loomux"
ONE = "tools/loomux/internal/shared/lanes.go"


class LifecycleStartTests(unittest.TestCase):
    """The class of the suite it was split from, so its test id is unchanged but for the path (#174)."""

    def test_origin_normalization_matches_engram_and_forge_task(self) -> None:
        for path in GO_TABLES:
            table = path.read_text(encoding="utf-8")
            for url, expected in EXPECTED.items():
                self.assertIn(f'{{"{url}", "{expected}"}}', table, (path.name, url))
        found = sorted(path.relative_to(ROOT).as_posix() for path in LOOMUX.rglob("*.go")
                       if not path.name.endswith("_test.go")
                       and re.search(r"^func [Nn]ormalize_?[Rr]emote\(", path.read_text(encoding="utf-8"), re.MULTILINE))
        self.assertEqual(found, [ONE], "loomux keeps one remote normalization")
        trust = (LOOMUX / "internal/lane/trust.go").read_text(encoding="utf-8")
        self.assertIn("shared.NormalizeRemote(", trust, "the lane engine matches origins with loomux's one copy")


if __name__ == "__main__":
    unittest.main()
