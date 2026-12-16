#!/usr/bin/env python3
"""The Codex rules seed (~/.codex/rules/default.rules, written only when missing) allows read-mostly commands of
the toolbelt and the forge only: no rule for one vendor account or service CLI a public user may not have. (Moved
from installer/tests by #228: it reads the checkout's seed.)"""
from __future__ import annotations

import ast
import re
import unittest
from pathlib import Path

SEED = Path(__file__).resolve().parents[2] / "dotfiles/codex/.codex/rules/default.rules"
TOOLS = {"rg", "jq", "fzf", "git", "gh", "docker"}


class CodexRulesSeedTests(unittest.TestCase):
    def test_the_seed_allows_only_toolbelt_and_forge_reads(self) -> None:
        patterns = [ast.literal_eval(match) for match in re.findall(r"prefix_rule\(pattern=(\[[^\]]*\])", SEED.read_text())]
        self.assertTrue(patterns)
        self.assertEqual(sorted({pattern[0] for pattern in patterns} - TOOLS), [])


if __name__ == "__main__":
    unittest.main()
