#!/usr/bin/env python3
"""Harness billing defaults as overridable defaults (issue #160): ~/.config/loomatic/billing.local.toml for Claude
Code and Antigravity, ~/.codex/config.local.toml for Codex; the override wins over the baseline, its absence keeps
the default, root-only values are reapplied last, a non-billing key is refused, and every override is reported in
the install log and in doctor."""
from __future__ import annotations

import contextlib
import io
import json
import os
import re
import subprocess
import sys
import tempfile
import tomllib
import unittest
from pathlib import Path
from unittest.mock import patch

sys.dont_write_bytecode = True

import antigravity_config  # noqa: E402
import billing_config  # noqa: E402
import claude_config  # noqa: E402
from bootstrap import BootstrapApp, BootstrapError  # noqa: E402
from bootstrap_app.overlay import OVERLAY_MANIFEST, load_overlay  # noqa: E402
from render_codex_config import render_codex_config  # noqa: E402
from fixture_tree import fixture_repo  # noqa: E402

REPO = fixture_repo()  # never the checkout's trees (#228)
MANIFEST = tomllib.loads((REPO / "installer/manifest.toml").read_text())
BILLING = ".config/loomatic/billing.local.toml"
CLAUDE_DEFAULTS = {"maxEffortLevel": "high", "fastMode": False, "forceLoginMethod": "claudeai", "fallbackModel": []}
CREDENTIALS = ("ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "CLAUDE_CODE_USE_BEDROCK",
               "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY")
CLAUDE_OVERRIDE = """[claude]
maxEffortLevel = "xhigh"
fastMode = true
forceLoginMethod = "console"
fallbackModel = ["sonnet"]

[claude.env]
ANTHROPIC_API_KEY = false
ANTHROPIC_BASE_URL = true
"""


class BillingOverrideTests(unittest.TestCase):
    def setUp(self) -> None:
        environment = patch.dict(os.environ, {"CLAUDE_CONFIG_DIR": ""})
        environment.start()
        self.addCleanup(environment.stop)
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.home = Path(self.tmp.name).resolve() / "home"
        self.home.mkdir()

    def app(self) -> BootstrapApp:
        return BootstrapApp(repo_root=REPO, home=self.home, manifest=MANIFEST, dry_run=False)

    def install_claude(self) -> str:
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            self.app().apply_install(components=["claude"], dependencies=[], skip_dependency_install=True,
                                     deps_only=False)
        return output.getvalue()

    def billing(self, text: str) -> None:
        path = self.home / BILLING
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text)

    def claude_settings(self) -> dict:
        return json.loads((self.home / ".claude/settings.json").read_text())

    def agy_settings(self) -> dict:
        [write] = [item for item in antigravity_config.plan(REPO, self.home)
                   if item.path == self.home / antigravity_config.SETTINGS]
        return json.loads(write.content)

    def test_without_an_override_the_claude_and_antigravity_defaults_stay(self) -> None:
        log = self.install_claude()
        settings = self.claude_settings()
        self.assertEqual({key: settings[key] for key in CLAUDE_DEFAULTS}, CLAUDE_DEFAULTS)
        self.assertEqual({name: settings["env"][name] for name in CREDENTIALS}, dict.fromkeys(CREDENTIALS, ""))
        self.assertNotIn("billing:", log)
        self.assertFalse(self.agy_settings()["useG1Credits"])

    def test_the_managed_settings_cap_the_effort_and_never_pin_a_level_that_beats_effort(self) -> None:
        # CLAUDE_CODE_EFFORT_LEVEL outranks --effort, so it ran every lane at high: the installed settings carry
        # the cap (maxEffortLevel, which clamps --effort) and a starting effortLevel (which --effort changes), never
        # that pin; a value the user set there by hand stays. (An earlier sync's pin, "high", is removed by hand since
        # stage 8c, #171: docs/cleanup.md.)
        root = self.home / ".claude"
        root.mkdir()
        (root / "settings.json").write_text(json.dumps({"env": {"CLAUDE_CODE_EFFORT_LEVEL": "low"}}))
        self.install_claude()
        settings = self.claude_settings()
        self.assertEqual((settings["maxEffortLevel"], settings["effortLevel"]), ("high", "high"))
        self.assertEqual(settings["env"]["CLAUDE_CODE_EFFORT_LEVEL"], "low")

    def test_a_claude_override_of_each_billing_default_wins_and_is_logged(self) -> None:
        self.billing(CLAUDE_OVERRIDE)
        log = self.install_claude()
        settings = self.claude_settings()
        self.assertEqual({key: settings[key] for key in CLAUDE_DEFAULTS},
                         {"maxEffortLevel": "xhigh", "fastMode": True, "forceLoginMethod": "console",
                          "fallbackModel": ["sonnet"]})
        # false: left to the environment (no longer blanked); true: blanked as by default.
        self.assertNotIn("ANTHROPIC_API_KEY", settings["env"])
        self.assertEqual(settings["env"]["ANTHROPIC_BASE_URL"], "")
        self.assertEqual(settings["env"]["ANTHROPIC_AUTH_TOKEN"], "")
        # Root-only stays.
        self.assertIn("Agent", settings["permissions"]["deny"])
        self.assertIs(settings["autoMemoryEnabled"], False)
        self.assertIn("billing: Claude maxEffortLevel = 'xhigh' overrides the default 'high' "
                      "(~/.config/loomatic/billing.local.toml)", log)
        self.assertIn("billing: Claude fastMode = True overrides the default False", log)
        self.assertIn("billing: Claude env.ANTHROPIC_API_KEY is left to the environment, not blanked", log)
        self.assertNotIn("ANTHROPIC_BASE_URL", log)
        # Removing the override restores every default on the next sync.
        (self.home / BILLING).unlink()
        self.install_claude()
        settings = self.claude_settings()
        self.assertEqual({key: settings[key] for key in CLAUDE_DEFAULTS}, CLAUDE_DEFAULTS)
        self.assertEqual(settings["env"]["ANTHROPIC_API_KEY"], "")

    def test_an_antigravity_override_wins(self) -> None:
        self.billing("[antigravity]\nuseG1Credits = true\n")
        self.assertIs(self.agy_settings()["useG1Credits"], True)
        self.assertEqual(antigravity_config.billing_notes(REPO, self.home),
                         ["billing: Antigravity useG1Credits = True overrides the default False "
                          "(~/.config/loomatic/billing.local.toml)"])

    def test_a_non_billing_key_or_value_is_refused_before_anything_is_written(self) -> None:
        for text, words in (
                ('[claude]\npermissions = { allow = ["Agent"] }\n', "[claude] permissions is no billing setting"),
                ('[claude]\nautoMemoryEnabled = true\n', "[claude] autoMemoryEnabled is no billing setting"),
                ('[claude.env]\nANTHROPIC_API_KEY = "opaque-fixture"\n', "never a value"),
                ('[claude.env]\nLOCAL_ONLY = false\n', "[claude.env] LOCAL_ONLY is no billing setting"),
                ('[claude]\nmaxEffortLevel = "huge"\n', "maxEffortLevel must be"),
                ('[antigravity]\nmodel = "other"\n', "[antigravity] model is no billing setting"),
                ('[codex]\nmulti_agent = true\n', "unknown table(s) codex"),
                ("[claude\n", "unreadable billing overrides")):
            with self.subTest(text=text):
                self.billing(text)
                with self.assertRaisesRegex(ValueError, re.escape(words)) as caught:
                    claude_config.plan(REPO, self.home)
                self.assertNotIn("opaque-fixture", str(caught.exception))
                with self.assertRaisesRegex(ValueError, re.escape(words)):
                    antigravity_config.plan(REPO, self.home)
                self.assertFalse((self.home / ".claude/settings.json").exists())

    def test_a_billing_override_cannot_enable_claude_agents(self) -> None:
        # The one way the override file could re-enable Agent is a non-billing key: refused. A merged override
        # never removes the Agent denial or turns native memories on.
        self.billing('[claude]\npermissions = { deny = [] }\n')
        with self.assertRaisesRegex(ValueError, "is no billing setting"):
            claude_config.plan(REPO, self.home)
        baseline = claude_config.read_settings(REPO / "dotfiles/claude/.claude/settings.json")
        merged = claude_config.merge_settings({"permissions": {"deny": []}, "autoMemoryEnabled": True}, baseline,
                                              billing={"maxEffortLevel": "max"})
        self.assertIn("Agent", merged["permissions"]["deny"])
        self.assertIs(merged["autoMemoryEnabled"], False)
        self.assertEqual(merged["maxEffortLevel"], "max")

    def test_codex_overrides_win_root_only_does_not_and_both_are_reported(self) -> None:
        (self.home / ".codex").mkdir()
        render_codex_config(REPO, self.home)
        rendered = tomllib.loads((self.home / ".codex/config.toml").read_text())
        self.assertEqual(rendered["forced_login_method"], "chatgpt")
        quiet = subprocess.run([sys.executable, str(REPO / "installer/lib/loomatic_installer/render_codex_config.py"), "--repo-root", str(REPO),
                                "--home", str(self.home), "--dry-run"], capture_output=True, text=True, check=True)
        self.assertNotIn("billing:", quiet.stdout)
        (self.home / ".codex/config.local.toml").write_text(
            'forced_login_method = "api"\n[features]\nmulti_agent = true\nmulti_agent_v2 = true\n')
        render_codex_config(REPO, self.home)
        rendered = tomllib.loads((self.home / ".codex/config.toml").read_text())
        self.assertEqual(rendered["forced_login_method"], "api")
        self.assertEqual((rendered["features"]["multi_agent"], rendered["features"]["multi_agent_v2"]), (False, False))
        shown = subprocess.run([sys.executable, str(REPO / "installer/lib/loomatic_installer/render_codex_config.py"), "--repo-root", str(REPO),
                                "--home", str(self.home), "--dry-run"], capture_output=True, text=True, check=True)
        self.assertIn("billing: Codex forced_login_method = 'api' overrides the default 'chatgpt' "
                      "(~/.codex/config.local.toml)", shown.stdout)
        self.assertIn("billing: Codex features.multi_agent = True in ~/.codex/config.local.toml is not applied", shown.stdout)
        self.assertIn("billing: Codex features.multi_agent_v2 = True", shown.stdout)

    def test_codex_root_only_table_is_what_the_render_applies(self) -> None:
        # One table (billing_config.CODEX_ROOT_ONLY) for the notes and the application: an overlay turning every
        # root-only leaf on (native subagents, native memories: features, generation and use) keeps each at its
        # value, and a row added to the table is applied with no other change (#239, stage 15).
        (self.home / ".codex").mkdir()
        (self.home / ".codex/config.local.toml").write_text(
            "[features]\nmulti_agent = true\nmulti_agent_v2 = true\nmemories = true\n"
            "[memories]\ngenerate_memories = true\nuse_memories = true\n")
        render_codex_config(REPO, self.home)
        rendered = tomllib.loads((self.home / ".codex/config.toml").read_text())
        for path, value in billing_config.CODEX_ROOT_ONLY:
            self.assertIs(rendered[path[0]][path[1]], value, path)
        extra = (*billing_config.CODEX_ROOT_ONLY, (("features", "loomatic_test_leaf"), False),
                 (("loomatic_test_table", "leaf"), False))
        with patch.object(billing_config, "CODEX_ROOT_ONLY", extra):
            render_codex_config(REPO, self.home)
        rendered = tomllib.loads((self.home / ".codex/config.toml").read_text())
        self.assertIs(rendered["features"].get("loomatic_test_leaf"), False)
        self.assertEqual(rendered.get("loomatic_test_table"), {"leaf": False})

    def test_doctor_reports_every_overridden_default(self) -> None:
        self.billing(CLAUDE_OVERRIDE + "\n[antigravity]\nuseG1Credits = true\n")
        (self.home / ".codex").mkdir()
        (self.home / ".codex/config.local.toml").write_text('forced_login_method = "api"\n')
        with contextlib.redirect_stdout(io.StringIO()):
            report = self.app().doctor(components=["claude", "antigravity", "codex"], probe_installers=False)
        billing = report.get("billing") or []
        self.assertIn("billing: Claude maxEffortLevel = 'xhigh' overrides the default 'high' "
                      "(~/.config/loomatic/billing.local.toml)", billing)
        self.assertIn("billing: Antigravity useG1Credits = True overrides the default False "
                      "(~/.config/loomatic/billing.local.toml)", billing)
        self.assertIn("billing: Codex forced_login_method = 'api' overrides the default 'chatgpt' "
                      "(~/.codex/config.local.toml)", billing)
        # An invalid override is the harness components' issue.
        self.billing('[claude]\nhooks = {}\n')
        with contextlib.redirect_stdout(io.StringIO()):
            report = self.app().doctor(components=["claude"], probe_installers=False)
        self.assertFalse(report["ok"])
        self.assertTrue(any("[claude] hooks is no billing setting" in issue for issue in report["issues"]))


class BillingOverlayTests(unittest.TestCase):
    """~/.config/loomatic/billing.local.toml is an overlay target, checked by its schema, whose change re-syncs the
    installed Claude and Antigravity settings."""

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        root = Path(self.tmp.name).resolve()
        self.home, self.overlay = root / "home", root / "overlay"
        self.home.mkdir()
        self.overlay.mkdir()
        (self.overlay / OVERLAY_MANIFEST).write_text(
            'format = 1\n[files]\n"~/.config/loomatic/billing.local.toml" = "billing.toml"\n')

    def test_the_billing_overrides_are_an_overlay_target_checked_by_their_schema(self) -> None:
        (self.overlay / "billing.toml").write_text('[antigravity]\nuseG1Credits = true\n')
        try:
            plan = load_overlay(self.overlay, self.home, env={})
        except BootstrapError as error:
            self.fail(f"refused: {error}")
        self.assertEqual([item.target for item in plan.files], [self.home / BILLING])
        (self.overlay / "billing.toml").write_text('[claude]\npermissions = { allow = ["Agent"] }\n')
        with self.assertRaisesRegex(BootstrapError, r"\[claude\] permissions is no billing setting"):
            load_overlay(self.overlay, self.home, env={})

    def test_a_changed_billing_override_syncs_the_installed_claude_and_antigravity(self) -> None:
        (self.overlay / "billing.toml").write_text('[claude]\nmaxEffortLevel = "xhigh"\n')
        app = BootstrapApp(repo_root=REPO, home=self.home, manifest=MANIFEST, dry_run=False)
        with contextlib.redirect_stdout(io.StringIO()):
            try:
                app.set_overlay(self.overlay, None)
            except BootstrapError as error:
                self.fail(f"refused: {error}")
        self.assertEqual(app.overlay_dependents([]), [])  # no harness installed here
        for relative in (".claude/settings.json", ".gemini/antigravity-cli/settings.json"):
            (self.home / relative).parent.mkdir(parents=True, exist_ok=True)
            (self.home / relative).write_text("{}\n")
        self.assertEqual(sorted(app.overlay_dependents([])), ["antigravity", "claude"])


if __name__ == "__main__":
    unittest.main()
