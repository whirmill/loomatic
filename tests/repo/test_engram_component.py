"""The engram-memory component's real sources (moved from tools/engram/tests/test_engram_bootstrap.py, #306): what the
installer's suites (installer/tests/test_engram_bootstrap.py, on a fixture repository) cannot check on stand-ins.

The component is a default on every platform, its go sync roots name the checkout's Go command packages, and every
harness gets the one engram-memory skill, which names the agent-memory command and its pi-memory alias.
"""
from __future__ import annotations

import subprocess
import tomllib
import unittest
from pathlib import Path

import antigravity_config
import engram_config

ROOT = Path(__file__).resolve().parents[2]
MANIFEST = tomllib.loads((ROOT / "installer/manifest.toml").read_text(encoding="utf-8"))


class EngramComponentTests(unittest.TestCase):
    # test_engram_bootstrap.py::test_component_is_default_and_sources_exist
    def test_component_is_default_and_sources_exist(self) -> None:
        for platform in ("darwin", "linux", "default"):
            self.assertIn("engram-memory", MANIFEST["defaults"]["components"][platform])
        for source, _, _ in engram_config.FILES:
            self.assertTrue((ROOT / source).is_file(), source)
        roots = MANIFEST["components"]["engram-memory"]["sync_roots"]
        self.assertEqual({root["source"] for root in roots},
                         {"tools/engram/cmd/agent-memory", "tools/engram/cmd/agent-memory-hook"})
        for root in roots:
            main = ROOT / root["source"] / "main.go"
            self.assertTrue(main.read_text(encoding="utf-8").startswith("// Command "), main)
            self.assertIn("\npackage main\n", main.read_text(encoding="utf-8"), main)

    # test_engram_bootstrap.py::test_one_skill_source_for_every_harness
    def test_one_skill_source_for_every_harness(self) -> None:
        """Every harness gets the same global skill; the thin Pi package does not copy one into itself."""
        text = (ROOT / engram_config.SKILL_SOURCE).read_text(encoding="utf-8")
        self.assertTrue(text.startswith("---\nname: engram-memory\n"), "engram-memory lost its front matter")
        self.assertIn("`agent-memory` (alias `pi-memory`)", text)
        committed = subprocess.run(["git", "ls-files", "*/engram-memory/SKILL.md"], cwd=ROOT, check=True,
                                   capture_output=True, text=True).stdout.split()
        self.assertEqual(committed, [engram_config.SKILL_SOURCE])
        self.assertEqual({source for source, target, _ in engram_config.FILES if target.endswith("/SKILL.md")},
                         {engram_config.SKILL_SOURCE})
        self.assertIn((engram_config.SKILL_SOURCE, "engram-memory"), antigravity_config.EXTRA_SKILLS)
        self.assertIn((engram_config.SKILL_SOURCE, ".pi/agent/skills/engram-memory/SKILL.md", 0o644),
                      engram_config.FILES)


if __name__ == "__main__":
    unittest.main()
