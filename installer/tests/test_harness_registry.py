#!/usr/bin/env python3
"""The one harness registry (harness/registry.py, #239 stage 15): its facts, and the installer tables that are its
projections. Each table's expected value is written out here, so a table that drifts from the registry (or a local
table re-added in its place) fails, and so does a registry entry that changes what the installer writes."""
from __future__ import annotations

import ast
import sys
import unittest
from pathlib import Path

import billing_config
import herdr_agents
import render_contracts
import rex_agents
import skill_selection
from bootstrap_app import overlay
from fixture_tree import fixture_repo
from harness import registry
from harness.registry import BY_KEY, HARNESSES

ROOT = fixture_repo()  # never the checkout's trees (#228); the checkout's with LOOMATIC_INSTALLER_TREES=checkout
PACKAGE = Path(registry.__file__).resolve().parent


class HarnessRegistryTests(unittest.TestCase):
    def test_every_harness_once_in_the_installer_order(self) -> None:
        self.assertEqual([harness.key for harness in HARNESSES], ["claude", "codex", "pi", "antigravity"])
        self.assertEqual(list(BY_KEY), [harness.key for harness in HARNESSES])
        self.assertEqual(len({harness.lane_kind for harness in HARNESSES}), len(HARNESSES))
        self.assertEqual(len({harness.herdr_target for harness in HARNESSES}), len(HARNESSES))

    def test_antigravity_keeps_its_three_names(self) -> None:
        # Owner decision HR-4: the installer key, Herdr's target and the command (mux's lane kind) stay distinct.
        antigravity = BY_KEY["antigravity"]
        self.assertEqual((antigravity.key, antigravity.herdr_target, antigravity.lane_kind),
                         ("antigravity", "antigravity-cli", "agy"))

    def test_each_harness_has_its_contract_and_baseline(self) -> None:
        for harness in HARNESSES:
            with self.subTest(harness.key):
                self.assertTrue((ROOT / "contracts" / f"{harness.key}.md").is_file())
                self.assertTrue((ROOT / harness.contract).is_file())
                self.assertTrue((ROOT / harness.settings_source).is_file())
                self.assertEqual(Path(harness.settings).name, Path(harness.settings_source).name)

    def test_the_registry_imports_no_installer_module(self) -> None:
        # Every harness installer imports it: an installer import here would be a cycle.
        allowed = {"__future__", "dataclasses"}
        for path in sorted(PACKAGE.glob("*.py")):
            tree = ast.parse(path.read_text(encoding="utf-8"), str(path))
            for node in ast.walk(tree):
                if isinstance(node, ast.ImportFrom):
                    self.assertEqual(node.level, 0, f"{path.name}: relative import")
                    self.assertIn(node.module, allowed, path.name)
                elif isinstance(node, ast.Import):
                    for alias in node.names:
                        self.assertIn(alias.name.split(".")[0], sys.stdlib_module_names, path.name)


class ProjectionTests(unittest.TestCase):
    def test_contract_tables(self) -> None:
        self.assertEqual({key: path.relative_to(render_contracts.ROOT).as_posix()
                          for key, path in render_contracts.TARGETS.items()},
                         {"claude": "dotfiles/claude/.claude/CLAUDE.md", "codex": "dotfiles/codex/.codex/AGENTS.md",
                          "pi": "dotfiles/pi/.pi/agent/AGENTS.md",
                          "antigravity": "dotfiles/antigravity/.gemini/GEMINI.md"})
        self.assertEqual(render_contracts.INSTALLED,
                         {"claude": ".claude/CLAUDE.md", "codex": ".codex/AGENTS.md", "pi": ".pi/agent/AGENTS.md",
                          "antigravity": ".gemini/GEMINI.md"})

    def test_skill_roots(self) -> None:
        # Codex mirrors whole directories under a receipt: no exact-copy root.
        self.assertEqual(skill_selection.TARGETS, {"claude": ".claude/skills", "pi": ".pi/agent/skills",
                                                   "antigravity": ".gemini/config/skills"})

    def test_billing_tables(self) -> None:
        self.assertEqual(list(billing_config.HARNESSES), ["claude", "antigravity"])
        self.assertIs(billing_config.HARNESSES["claude"], billing_config.CLAUDE_LEAVES)
        self.assertIs(billing_config.HARNESSES["antigravity"], billing_config.ANTIGRAVITY_LEAVES)
        billing = overlay.ALLOWED_TARGETS["~/" + billing_config.BILLING_LOCAL]
        self.assertEqual(billing.dependents, (("claude", ".claude/settings.json"),
                                              ("antigravity", ".gemini/antigravity-cli/settings.json")))
        codex = overlay.ALLOWED_TARGETS["~/.codex/config.local.toml"]
        self.assertEqual(codex.dependents, (("codex", ".codex/config.toml"),))

    def test_rex_and_herdr_tables(self) -> None:
        self.assertEqual(rex_agents.AGENTS, ("claude", "codex", "pi"))
        self.assertEqual(rex_agents.ANTIGRAVITY_STUB, ".gemini/config/skills/rex/SKILL.md")
        self.assertEqual(rex_agents.TARGETS, (".claude/skills/rex/SKILL.md", ".claude/settings.json",
                                              ".codex/hooks.json", ".agents/skills/rex/SKILL.md"))
        self.assertEqual(herdr_agents.TARGETS, {"claude": ".claude", "codex": ".codex", "pi": ".pi/agent",
                                                "antigravity-cli": ".gemini/config"})
        self.assertEqual(herdr_agents.WRITES, {
            "claude": (".claude/hooks/herdr-agent-state.sh", ".claude/settings.json"),
            "codex": (".codex/herdr-agent-state.sh", ".codex/hooks.json", ".codex/config.toml"),
            "pi": (".pi/agent/extensions/herdr-agent-state.ts",),
            "antigravity-cli": (".gemini/config/hooks/herdr-agent-state.sh", ".gemini/config/hooks.json"),
        })

    def test_settings_and_hook_files(self) -> None:
        self.assertEqual({harness.key: (harness.settings, harness.hooks) for harness in HARNESSES}, {
            "claude": (".claude/settings.json", ".claude/settings.json"),
            "codex": (".codex/config.toml", ".codex/hooks.json"),
            "pi": (".pi/agent/settings.json", None),
            "antigravity": (".gemini/antigravity-cli/settings.json", ".gemini/config/hooks.json"),
        })


if __name__ == "__main__":
    unittest.main()
