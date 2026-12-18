#!/usr/bin/env python3
from __future__ import annotations

import contextlib
import io
import json
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import check_codex_plugins as plugins

REPO = Path(__file__).resolve().parents[2]


class PluginCheckerTests(unittest.TestCase):
    def test_baseline_launches_no_global_mcp_server(self) -> None:
        # The live invariant of the retired check_codex_mcp.py: an empty [mcp_servers] and no plugin overrides.
        baseline = (Path(__file__).resolve().parents[2] / "dotfiles/codex/.codex/config.toml").read_text()
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw)
            config = root / "dotfiles/codex/.codex/config.toml"
            config.parent.mkdir(parents=True)
            config.write_text(baseline)
            plugins.configured_plugins(root)
            for extra, message in (('\n[mcp_servers.fixture]\ncommand = "fixture"\n', "global MCP servers"),
                                   ('\n[plugins."github@openai-curated-remote".mcp_servers.fixture]\nenabled = true\n',
                                    "plugin-provided MCP policy")):
                config.write_text(baseline + extra)
                with contextlib.redirect_stderr(io.StringIO()) as error, self.assertRaises(SystemExit):
                    plugins.configured_plugins(root)
                self.assertIn(message, error.getvalue())

    def test_local_manifest_and_skill_inventory(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw)
            (root / ".codex-plugin").mkdir()
            (root / "skills/example").mkdir(parents=True)
            (root / "skills/example/SKILL.md").write_text("---\nname: example\n---\n")
            (root / ".codex-plugin/plugin.json").write_text(json.dumps({
                "interface": {"defaultPrompt": ["Try example"]}, "skills": "skills"
            }))
            found = plugins.plugin_skill_files({
                "pluginId": "example@local", "source": {"source": "local", "path": str(root)}
            })
            self.assertEqual(found, [(root / "skills/example/SKILL.md").resolve()])

    def test_remote_source_has_no_local_manifest_path(self) -> None:
        self.assertIsNone(plugins.plugin_skill_files({
            "pluginId": "github@openai-curated-remote",
            "source": {"source": "remote", "id": "plugin_connector_example"},
        }))

    def test_native_remote_enablement_does_not_count_as_disabled(self) -> None:
        remote = {"pluginId":"template-creator@openai-primary-runtime","enabled":True,"installed":True}
        with tempfile.TemporaryDirectory() as raw:
            with patch.object(plugins,"installed_plugins",return_value=[remote]), \
                 patch.object(plugins,"marketplace_names",return_value=set()), \
                 contextlib.redirect_stderr(io.StringIO()) as error:
                with self.assertRaises(SystemExit):
                    plugins.validate_runtime(Path(raw),"codex",set(),strict_prompt_discovery=False)
                self.assertIn("Native plugin remains enabled",error.getvalue())

    def test_stock_plugins_can_remain_natively_enabled(self) -> None:
        stock=[{'pluginId':name+'@openai-curated-remote','name':name,'installed':True,'enabled':True,
                'source':{'source':'remote','id':'plugin_connector_fixture'}} for name in ('sites','work-pets')]
        prompt=type('Result',(),{'returncode':0,'stdout':'[]','stderr':''})()
        with tempfile.TemporaryDirectory() as raw, \
             patch.object(plugins,'installed_plugins',return_value=stock), \
             patch.object(plugins,'marketplace_names',return_value=set()), \
             patch.object(plugins,'selected_skill_dirs',return_value=[]), \
             patch.object(plugins.subprocess,'run',return_value=prompt), \
             contextlib.redirect_stdout(io.StringIO()):
            plugins.validate_runtime(Path(raw),'codex',set(),strict_prompt_discovery=False)

    def test_malformed_sources_fail(self) -> None:
        for source in ({}, {"source": "remote"}, {"source": "local"},
                       {"source": "unknown", "path": "/tmp"}):
            with self.subTest(source=source), contextlib.redirect_stderr(io.StringIO()):
                with self.assertRaises(SystemExit):
                    plugins.plugin_skill_files({"pluginId": "bad@example", "source": source})

    def test_enabled_installed_and_strict_remote_inventory(self) -> None:
        remote = {
            "pluginId": "github@openai-curated-remote", "name": "github",
            "installed": True, "enabled": True,
            "source": {"source": "remote", "id": "plugin_connector_example"},
        }
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw)
            prompt = type("Result", (), {"returncode": 0, "stdout": "[]", "stderr": ""})()
            with patch.object(plugins, "marketplace_names", return_value=set()), \
                 patch.object(plugins, "selected_skill_dirs", return_value=[]), \
                 patch.object(plugins.subprocess, "run", return_value=prompt):
                for field in ("installed", "enabled"):
                    with self.subTest(field=field), \
                         patch.object(plugins, "installed_plugins", return_value=[remote | {field: False}]), \
                         contextlib.redirect_stderr(io.StringIO()):
                        with self.assertRaises(SystemExit):
                            plugins.validate_runtime(root, "codex", {remote["pluginId"]},
                                                     strict_prompt_discovery=False)
                with patch.object(plugins, "installed_plugins", return_value=[remote]), \
                     contextlib.redirect_stdout(io.StringIO()) as output:
                    plugins.validate_runtime(root, "codex", {remote["pluginId"]},
                                             strict_prompt_discovery=False)
                    self.assertIn("manifests and skill inventories unverified", output.getvalue())
                with patch.object(plugins, "installed_plugins", return_value=[remote]), \
                     contextlib.redirect_stderr(io.StringIO()) as error:
                    with self.assertRaises(SystemExit):
                        plugins.validate_runtime(root, "codex", {remote["pluginId"]},
                                                 strict_prompt_discovery=True)
                    self.assertIn("cannot establish complete remote skill inventory", error.getvalue())

    def test_plugins_feature_off_expects_no_loaded_plugin(self) -> None:
        github = {"pluginId": "github@openai-curated-remote", "name": "github", "installed": True, "enabled": True,
                  "source": {"source": "remote", "id": "plugin_connector_example"}}
        with tempfile.TemporaryDirectory() as raw:
            with patch.object(plugins, "installed_plugins", return_value=[]), \
                 contextlib.redirect_stdout(io.StringIO()) as output:
                plugins.validate_runtime(Path(raw), "codex", {github["pluginId"]}, strict_prompt_discovery=True,
                                         plugins_enabled=False)
                self.assertIn("features.plugins is off", output.getvalue())
            with patch.object(plugins, "installed_plugins", return_value=[github]), \
                 contextlib.redirect_stderr(io.StringIO()) as error, self.assertRaises(SystemExit):
                plugins.validate_runtime(Path(raw), "codex", set(), strict_prompt_discovery=False,
                                         plugins_enabled=False)
            self.assertIn("features.plugins is off but Codex reports enabled plugins", error.getvalue())

    def test_feature_flag_parsing(self) -> None:
        listing = "apps                 stable   false\npersonality          removed  false\nplugins              stable   true\n"
        result = type("Result", (), {"returncode": 0, "stdout": listing, "stderr": ""})()
        with patch.object(plugins.subprocess, "run", return_value=result):
            self.assertTrue(plugins.feature_enabled("codex", "plugins"))
            self.assertFalse(plugins.feature_enabled("codex", "apps"))
            with contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
                plugins.feature_enabled("codex", "missing")

    def test_baseline_keeps_plugins_and_apps_off(self) -> None:
        root = Path(plugins.__file__).resolve().parents[2]
        with contextlib.redirect_stderr(io.StringIO()):
            self.assertEqual(plugins.configured_plugins(root),
                             {"github@openai-curated-remote", "code-review@openai-bundled"})
        with tempfile.TemporaryDirectory() as raw:
            fixture = Path(raw)
            (fixture / "dotfiles/codex/.codex").mkdir(parents=True)
            text = (root / "dotfiles/codex/.codex/config.toml").read_text().replace("apps = false", "apps = true")
            (fixture / "dotfiles/codex/.codex/config.toml").write_text(text)
            with contextlib.redirect_stderr(io.StringIO()) as error, self.assertRaises(SystemExit):
                plugins.configured_plugins(fixture)
            self.assertIn("features.apps = false", error.getvalue())


    def source_check(self, check: object) -> object:
        """Run a real-repository source check, failing with its diagnostics instead of a bare SystemExit."""
        with contextlib.redirect_stderr(io.StringIO()) as error:
            try:
                return check(REPO)  # type: ignore[operator]
            except SystemExit:
                self.fail(error.getvalue().strip())

    def test_repository_plugin_baseline(self) -> None:
        # The source half of check_codex_plugins.py, run in-process.
        self.assertEqual(self.source_check(plugins.configured_plugins),
                         {"github@openai-curated-remote", "code-review@openai-bundled"})

    def test_repository_skill_ownership(self) -> None:
        self.source_check(plugins.validate_source_ownership)

    def test_source_ownership_rejects_collisions_and_plugin_owned_names(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw)
            dirs = []
            for directory, name in (("alpha", "alpha"), ("beta", "alpha"), ("yeet", "yeet")):
                (root / directory).mkdir()
                (root / directory / "SKILL.md").write_text(f"---\nname: {name}\n---\n")
                dirs.append(root / directory)
            for selected, message in ((dirs[:2], "exposed-name collisions: {'alpha': ['alpha', 'beta']}"),
                                      (dirs[2:], "plugin-owned names: yeet")):
                with (patch.object(plugins, "selected_skill_dirs", return_value=selected),
                      contextlib.redirect_stderr(io.StringIO()) as error, self.assertRaises(SystemExit)):
                    plugins.validate_source_ownership(root)
                self.assertIn(message, error.getvalue())


if __name__ == "__main__":
    unittest.main()
