#!/usr/bin/env python3
from __future__ import annotations

import contextlib
import io
import hashlib
import json
import os
import re
import shlex
import shutil
import socket
import subprocess
import sys
import tempfile
import tomllib
import unittest
from collections.abc import Iterator
from pathlib import Path
from typing import Any
from unittest.mock import patch

import bootstrap_app.pi as bootstrap_pi
import engram_config
import pi_config
import skill_selection
from bootstrap import BootstrapApp, BootstrapError, RunResult
from pi_config import load_api_keys, load_settings, merge_settings, source_roots

REPO = Path(__file__).resolve().parents[1]
MANIFEST = tomllib.loads((REPO / "config/bootstrap.toml").read_text())
BASELINE = load_settings(REPO / "pi/.pi/agent/settings.json")


@contextlib.contextmanager
def watch_replacement(target: Path) -> Iterator[tuple[list[bool], list[Path]]]:
    """Record, for each os.replace onto target, whether target existed just before it, and every
    shutil.move away from target: a never-absent replacement has only the first, all True."""
    present: list[bool] = []
    moved: list[Path] = []
    real_replace, real_move = os.replace, shutil.move

    def replace(source: Any, destination: Any, **kwargs: Any) -> None:
        if Path(destination) == target:
            present.append(target.exists())
        real_replace(source, destination, **kwargs)

    def move(source: Any, destination: Any, *args: Any, **kwargs: Any) -> Any:
        if Path(source) == target:
            moved.append(Path(source))
        return real_move(source, destination, *args, **kwargs)

    with patch("os.replace", replace), patch("shutil.move", move):
        yield present, moved


class PiBootstrapTests(unittest.TestCase):
    def setUp(self) -> None:
        environment = patch.dict("os.environ", {"OPENROUTER_API_KEY": "", "ANTHROPIC_API_KEY": "", "ZAI_API_KEY": ""})
        environment.start()
        self.addCleanup(environment.stop)

    def app(self, home: Path, *, repo: Path = REPO, dry_run: bool = False) -> BootstrapApp:
        return BootstrapApp(repo_root=repo, home=home, manifest=MANIFEST, dry_run=dry_run)

    def install(self, app: BootstrapApp) -> None:
        with contextlib.redirect_stdout(io.StringIO()):
            app.apply_install(components=["pi"], dependencies=[], skip_dependency_install=True, deps_only=False)

    def test_whitelist_and_pins(self) -> None:
        selection = skill_selection.load(REPO)
        self.assertEqual(set(selection.skills), {"implementation", "exploration", "review", "security-audit", "git-publish-workflow", "forge-pr-workflow", "finish-pr", "modern-python", "database-workflow", "frontend-design", "incident-triage"})
        self.assertEqual({name: component for name, (component, _) in selection.optional.items()},
                         {"discord": "discord", "browser-debug": "browser-debug", "semgrep": "semgrep",
                          "api-probes": "posting"})
        # The default is the Google AI Ultra plan's built-in subscription provider (a sign-in, no synced key).
        self.assertEqual(BASELINE["defaultProvider"], "google-ai-ultra")
        self.assertEqual(BASELINE["defaultModel"], "gemini-4-neon")
        self.assertIn("google-ai-ultra/gemini-4-neon", BASELINE["enabledModels"])
        self.assertEqual(BASELINE["modelThinkingLevels"]["google-ai-ultra/gemini-4-neon"], "high")
        self.assertEqual(BASELINE["defaultThinkingLevel"], "high")
        # Pi draws the real (blinking) terminal cursor instead of its reverse-video one.
        self.assertIs(BASELINE["showHardwareCursor"], True)
        self.assertIs(merge_settings({}, BASELINE)["showHardwareCursor"], True)
        # Pi's one-time Radius intro stays marked shown, so an unattended lane never meets it.
        self.assertIs(BASELINE["radiusIntroShown"], True)
        self.assertIs(merge_settings({"radiusIntroShown": False}, BASELINE)["radiusIntroShown"], True)
        self.assertIn("openai-codex/gpt-6-luna", BASELINE["enabledModels"])
        for model in ("google-ai-ultra/gemini-4-hydrogen", "google-ai-ultra/gemini-4-carbon"):
            self.assertIn(model, BASELINE["enabledModels"])
            self.assertEqual(BASELINE["modelThinkingLevels"][model], "high")
        self.assertFalse([model for model in BASELINE["enabledModels"] if model.startswith("zai/") or model == "openai/gpt-6-luna"])
        self.assertIn("./packages/pi-render", BASELINE["packages"])
        self.assertIn("./packages/loomatic-core", BASELINE["packages"])
        for retired in ("./packages/herdr-lane-wait", "./packages/pi-rex-status"):
            self.assertNotIn(retired, BASELINE["packages"])
        self.assertEqual(BASELINE["modelThinkingLevels"]["openai-codex/gpt-6-luna"], "high")
        for platform in ("darwin", "linux", "default"):
            self.assertIn("pi", MANIFEST["defaults"]["components"][platform])
        self.assertEqual(MANIFEST["dependencies"]["pi-coding-agent"]["installers"]["default"]["package"], "@earendil-works/pi-coding-agent@1.9.1")

    def test_pi_sync_preserves_colab_config_resource_filters(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            settings = home / ".pi/agent/settings.json"
            settings.parent.mkdir(parents=True)
            entry = {"source": "./packages/pi-colab", "extensions": ["+index.ts"], "skills": []}
            settings.write_text(json.dumps({"packages": [entry]}))
            self.install(self.app(home))
            self.assertIn(entry, load_settings(settings)["packages"])
            self.install(self.app(home))
            self.assertIn(entry, load_settings(settings)["packages"])

    def test_pi_sync_keeps_vast_package_enabled(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            settings = home / ".pi/agent/settings.json"
            settings.parent.mkdir(parents=True)
            settings.write_text(json.dumps({"packages": ["./packages/pi-vast"]}))  # as the vast-llm component writes it
            self.install(self.app(home))
            packages = load_settings(settings)["packages"]
            self.assertIn("./packages/pi-vast", packages)
            self.assertNotIn({"source": "./packages/pi-vast", "extensions": []}, packages)

    def test_combined_sync_rollback_restores_pi_owned_colab_paths(self) -> None:
        for colab_first in (False, True):
            with self.subTest(colab_first=colab_first), tempfile.TemporaryDirectory() as raw:
                home = Path(raw).resolve()
                root = home / ".pi/agent"
                root.mkdir(parents=True)
                settings = root / "settings.json"
                settings.write_text('{"theme":"local","packages":["npm:local@1"]}')
                # Include an existing package file to verify restoration, plus absent
                # files to verify cleanup of partially installed package resources.
                package = root / "packages/pi-colab"
                package.mkdir(parents=True)
                (package / "README.md").write_bytes((REPO / "pi/.pi/agent/packages/pi-colab/README.md").read_bytes())
                before = {str(path.relative_to(home)): path.read_bytes() for path in home.rglob("*") if path.is_file()}
                app = self.app(home)
                components = ["colab-llm", "pi"] if colab_first else ["pi", "colab-llm"]
                if colab_first:
                    app.ensure_local_templates = lambda _: (_ for _ in ()).throw(OSError("after both components"))
                    failure = contextlib.nullcontext()
                else:
                    failure = patch("colab_llm.apply", side_effect=OSError("after Pi sync"))
                with failure, contextlib.redirect_stdout(io.StringIO()), self.assertRaises(OSError):
                    app.apply_install(components=components, dependencies=[], skip_dependency_install=True, deps_only=False)
                after = {str(path.relative_to(home)): path.read_bytes() for path in home.rglob("*") if path.is_file()}
                self.assertEqual(after, before)
                self.assertFalse(list(home.glob(".bootstrap-config-journal-*")))
                self.assertFalse(app.backup_dir.exists())

    def test_npm_pin_selects_managed_theme_and_keeps_resource_preferences(self) -> None:
        current = {
            "theme": "dracula",
            "packages": [{"source": "npm:pi-worktrunk@0.13.1", "themes": []}],
        }
        merged = merge_settings(current, BASELINE)
        self.assertEqual(merged["theme"], "claude-dark-teal", "the managed theme replaces a local choice")
        pinned = [item for item in merged["packages"]
                  if isinstance(item, dict) and item.get("source") == "npm:pi-worktrunk@0.13.2"]
        self.assertEqual(pinned, [{"source": "npm:pi-worktrunk@0.13.2", "themes": []}])
        self.assertEqual(merge_settings(merged, BASELINE), merged)
        self.assertEqual(BASELINE["theme"], "claude-dark-teal")

    def test_a_baseline_without_theme_keeps_the_installed_one(self) -> None:
        # docs/pi-harness.md: dropping `theme` from the managed baseline keeps another theme.
        baseline = {key: value for key, value in BASELINE.items() if key != "theme"}
        merged = merge_settings({"theme": "dracula"}, baseline)
        self.assertEqual(merged["theme"], "dracula")
        self.assertNotIn("theme", merge_settings({}, baseline))

    def test_fresh_sync_repeat_and_local_preservation(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw) / "home"
            root = home / ".pi/agent"
            root.mkdir(parents=True)
            custom = {"theme": "local-theme", "retry": {"enabled": False}, "defaultModel": "old", "showHardwareCursor": False, "modelThinkingLevels": {"custom/model": "low"}, "enabledModels": ["custom/model"], "packages": [{"source": "npm:pi-worktrunk", "extensions": ["only-me"]}, "npm:unmanaged@3"]}
            (root / "settings.json").write_text(json.dumps(custom))
            protected = {"prompts/custom.md": b"local prompt", "extensions/custom.ts": b"// local extension", "auth.json": b"opaque-fixture", "trust.json": b"local-trust", "sessions/session.jsonl": b"local-session", "skills/custom/SKILL.md": b"local-skill", "cache/local": b"local-cache", "pi-subagent/parent/worker.json": b"local-worker-state", "notify.json": b"opaque-local-notifications", "packages/pi-subagent-policy/local-note": b"preserve local addition", "packages/engram-memory/local-note": b"preserve local memory addition", "themes/dracula.json": b"local theme"}
            for name, body in protected.items():
                p = root / name; p.parent.mkdir(parents=True, exist_ok=True); p.write_bytes(body)
            models = {"providers": {"openrouter": {"apiKey": "opaque-local-credential", "headers": {"X-Local": "local"}, "models": [{"id": "local/model", "name": "Local"}]}, "local": {"models": [{"id": "only-local"}]}}}
            (root / "models.json").write_text(json.dumps(models))
            self.install(self.app(home))
            installed_models = load_settings(root / "models.json")
            self.assertEqual(installed_models["providers"]["openrouter"]["apiKey"], "opaque-local-credential")
            self.assertEqual(installed_models["providers"]["openrouter"]["headers"], {"X-Local": "local"})
            self.assertIn({"id": "local/model", "name": "Local"}, installed_models["providers"]["openrouter"]["models"])
            self.assertEqual(installed_models["providers"]["local"], models["providers"]["local"])
            settings = load_settings(root / "settings.json")
            self.assertEqual(settings["theme"], "claude-dark-teal", "a managed top-level key replaces local-theme")
            theme = root / "themes/claude-dark-teal.json"
            self.assertEqual(theme.read_bytes(), (REPO / "pi/.pi/agent/themes/claude-dark-teal.json").read_bytes())
            self.assertEqual(json.loads(theme.read_text())["name"], settings["theme"], "settings select the installed theme by name")
            self.assertIs(settings["showHardwareCursor"], True, "a managed top-level key like defaultModel")
            self.assertEqual(settings["retry"], custom["retry"])
            self.assertEqual(settings["modelThinkingLevels"]["custom/model"], "low")
            self.assertIn("custom/model", settings["enabledModels"])
            self.assertIn({"source": "npm:pi-worktrunk@0.13.2", "extensions": ["only-me"]}, settings["packages"])
            self.assertIn("npm:unmanaged@3", settings["packages"])
            self.assertEqual((root / "skills/git-publish-workflow/SKILL.md").read_bytes(), (REPO / "skills/git-publish-workflow/SKILL.md").read_bytes())
            for name in ("review", "plan", "handoff"):
                self.assertEqual((root / "prompts" / f"{name}.md").read_bytes(), (REPO / "pi/.pi/agent/prompts" / f"{name}.md").read_bytes())
            before = (root / "settings.json").stat().st_mtime_ns
            self.install(self.app(home))
            self.assertEqual(load_settings(root / "settings.json"), settings)
            self.assertEqual(load_settings(root / "models.json"), installed_models)
            self.assertEqual((root / "settings.json").stat().st_mtime_ns, before)
            for name, body in protected.items():
                self.assertEqual((root / name).read_bytes(), body)
            for name in ("safe-run", "pi-memory"):
                self.assertTrue((home / ".local/bin" / name).stat().st_mode & 0o111)
            for package, filename in (("engram-memory", "cli/engram_memory.py"),):
                self.assertIn(f"./packages/{package}", settings["packages"])
                self.assertEqual((root / "packages" / package / filename).read_bytes(),
                                 (REPO / "pi/.pi/agent/packages" / package / filename).read_bytes())
            self.assertFalse((home / ".local/share/pi-engram-memory").exists())
            self.assertEqual((root / "settings.json").stat().st_mode & 0o777, 0o600)
            self.assertFalse(list(home.glob(".bootstrap-config-journal-*")))

    def test_dry_run_and_invalid_settings_do_not_write(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw) / "home"
            self.install(self.app(home, dry_run=True))
            self.assertFalse(home.exists())
            p = home / ".pi/agent/settings.json"; p.parent.mkdir(parents=True)
            p.write_text('{"packages": "invalid"}')
            with self.assertRaises(BootstrapError):
                self.install(self.app(home))
            self.assertEqual(p.read_text(), '{"packages": "invalid"}')
            self.assertFalse((p.parent / "AGENTS.md").exists())

    def test_invalid_json_errors_never_echo_contents(self) -> None:
        """load_settings reads every Pi JSON file (auth.json too) through harness_config.read_json."""
        with tempfile.TemporaryDirectory() as raw:
            auth = Path(raw) / "auth.json"
            for content in (b'{"anthropic": {"key": "fixture-secret"', b'{"key": "\xff fixture-secret"}'):
                auth.write_bytes(content)
                with self.assertRaises(ValueError) as caught:
                    load_settings(auth)
                self.assertEqual(str(caught.exception), f"Invalid Pi settings JSON; contents suppressed: {auth}")
                self.assertTrue(caught.exception.__suppress_context__)  # no chained decode error in a traceback
            auth.write_text("[]")
            with self.assertRaisesRegex(ValueError, "^Pi settings must be an object$"):
                load_settings(auth)
            auth.unlink()
            self.assertEqual(load_settings(auth), {})

    def test_symlink_source_is_not_modified(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            repo, home = (Path(raw) / "repo").resolve(), Path(raw) / "home"
            shutil.copytree(REPO / "pi", repo / "pi")
            shutil.copytree(REPO / "skills", repo / "skills")
            shutil.copytree(REPO / "contracts", repo / "contracts")  # the root contract's templates
            self.assertFalse((repo / "codex").exists())
            (home / ".pi").mkdir(parents=True)
            (home / ".pi/agent").symlink_to(repo / "pi/.pi/agent", target_is_directory=True)
            original = (repo / "pi/.pi/agent/settings.json").read_bytes()
            self.install(self.app(home, repo=repo))
            self.assertFalse((home / ".pi/agent").is_symlink())
            self.assertEqual((repo / "pi/.pi/agent/settings.json").read_bytes(), original)
            outside = Path(raw) / "outside"; outside.mkdir()
            foreign = Path(raw) / "foreign"; foreign.mkdir()
            (foreign / ".pi").symlink_to(outside, target_is_directory=True)
            with self.assertRaises(BootstrapError):
                self.install(self.app(foreign))
            self.assertFalse(list(outside.iterdir()))

    def test_merged_settings_are_never_absent_while_replaced(self) -> None:
        """The backup of a merged Pi file is a copy and the file is replaced by one rename."""
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw) / "home"
            settings = home / ".pi/agent/settings.json"
            settings.parent.mkdir(parents=True)
            settings.write_text('{"localKey":"old"}')
            app = self.app(home)
            with watch_replacement(settings) as (present, moved):
                self.install(app)
            self.assertEqual((present, moved), ([True], []))
            self.assertEqual(load_settings(settings)["localKey"], "old")
            self.assertEqual((app.backup_dir / ".pi/agent/settings.json").read_text(), '{"localKey":"old"}')

    def test_discord_skill_only_with_the_discord_component(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            skill = home / ".pi/agent/skills/discord/SKILL.md"
            self.install(self.app(home))
            self.assertFalse(skill.parent.exists())
            self.assertTrue((home / ".pi/agent/skills/implementation/scripts/focused_checks.py").is_file())
            with contextlib.redirect_stdout(io.StringIO()):
                self.app(home).apply_install(components=["pi", "discord"], dependencies=[],
                                             skip_dependency_install=True, deps_only=False)
            self.assertEqual(skill.read_bytes(), (REPO / "skills/discord/SKILL.md").read_bytes())
            (home / ".local/state/loomatic/discord.installed").unlink()
            (home / ".local/state/loomatic/installed.json").unlink()
            app = self.app(home)
            self.install(app)
            self.assertFalse(skill.parent.exists())
            self.assertTrue((app.backup_dir / ".pi/agent/skills/discord/SKILL.md").is_file())

    def test_later_failure_restores_pi_and_wrappers(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw) / "home"; home.mkdir()
            root = home / ".pi/agent"; root.mkdir(parents=True)
            (root / "settings.json").write_text('{"theme":"old"}')
            (root / "AGENTS.md").write_text("old instructions")
            (home / ".local/bin").mkdir(parents=True); (home / ".local/bin/safe-run").write_text("old wrapper")
            app = self.app(home); original = app.sync_component
            def failing(name: str) -> None:
                if name == "git":
                    raise OSError("injected later failure")
                original(name)
            app.sync_component = failing
            with contextlib.redirect_stdout(io.StringIO()), self.assertRaises(OSError):
                app.apply_install(components=["pi", "git"], dependencies=[], skip_dependency_install=True, deps_only=False)
            self.assertEqual((root / "settings.json").read_text(), '{"theme":"old"}')
            self.assertEqual((root / "AGENTS.md").read_text(), "old instructions")
            self.assertEqual((home / ".local/bin/safe-run").read_text(), "old wrapper")
            self.assertFalse((root / "skills/implementation").exists())
            self.assertFalse((root / "prompts/review.md").exists())
            self.assertFalse(list(home.glob(".bootstrap-config-journal-*")))

    def test_web_access_defaults_merge_over_local_keys(self) -> None:
        baseline = load_settings(REPO / "pi/.pi/agent/web-search.json")
        self.assertEqual(baseline["provider"], "duckduckgo")
        self.assertEqual(baseline["webSearch"], {"allowedProviders": ["duckduckgo"]})
        self.assertIs(baseline["allowBrowserCookies"], False)
        self.assertEqual(baseline["toolActivation"], "dynamic")
        # sourceCheck is pointless with DuckDuckGo as the only provider.
        self.assertEqual(baseline["tools"], {"sourceCheck": {"enabled": False}})
        self.assertIn("npm:pi-web-access@0.48.0", BASELINE["packages"])
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw) / "home"
            root = home / ".pi/agent"; root.mkdir(parents=True)
            local = {"braveApiKey": "fixture-local-key", "searchProvider": "exa", "searchRouting": {"providers": ["exa"]},
                     "webSearch": {"enabled": True, "allowedProviders": ["exa"]}, "proxy": "http://proxy.invalid:8080",
                     "toolActivation": "eager", "toolExposure": "deferred",
                     "tools": {"sourceCheck": {"enabled": True, "fixtureOption": 3}, "fetchContent": {"enabled": False}}}
            (root / "web-search.json").write_text(json.dumps(local))
            self.install(self.app(home))
            merged = load_settings(root / "web-search.json")
            self.assertEqual(merged["braveApiKey"], "fixture-local-key")
            self.assertEqual(merged["proxy"], "http://proxy.invalid:8080")
            self.assertEqual(merged["provider"], "duckduckgo")
            self.assertNotIn("searchProvider", merged)
            self.assertNotIn("searchRouting", merged)
            self.assertEqual(merged["webSearch"], {"enabled": True, "allowedProviders": ["duckduckgo"]})
            # The managed activation replaces a local choice like any other managed top-level key; other local keys stay.
            self.assertEqual(merged["toolActivation"], "dynamic")
            self.assertEqual(merged["toolExposure"], "deferred")
            # tools merges key by key: the managed sourceCheck.enabled wins, other local tools and options stay.
            self.assertEqual(merged["tools"], {"sourceCheck": {"enabled": False, "fixtureOption": 3},
                                               "fetchContent": {"enabled": False}})
            self.assertEqual((root / "web-search.json").stat().st_mode & 0o777, 0o600)
            # A second sync is a no-op for the managed activation (no drift on re-install).
            self.install(self.app(home))
            self.assertEqual(load_settings(root / "web-search.json"), merged)

    def test_ask_user_question_guidance_is_short_and_merged_over_local_keys(self) -> None:
        """rpiv-ask-user-question's prompt text comes from ~/.config/rpiv-ask-user-question/config.json: the managed
        `guidance` replaces the package default (and a local guidance) whole; local key bindings stay."""
        baseline = load_settings(REPO / pi_config.ASK_USER_SOURCE)
        self.assertEqual(set(baseline), {"guidance"})
        guidance = baseline["guidance"]
        self.assertEqual(set(guidance), {"description", "promptSnippet", "promptGuidelines"})
        size = len(guidance["description"]) + len(guidance["promptSnippet"]) + sum(map(len, guidance["promptGuidelines"]))
        self.assertLess(size, 1200, "about 200-300 tokens; the package default is about 2,980 characters")
        text = " ".join(guidance["promptGuidelines"])
        for rule in ("never ask what the user or the repository already decided", "One question per decision",
                     "recommendation first", "multiSelect: true only when"):
            self.assertIn(rule, text)
        self.assertIn("npm:@juicesharp/rpiv-ask-user-question@2.16.0", BASELINE["packages"])
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw) / "home"
            target = home / pi_config.ASK_USER_CONFIG
            self.install(self.app(home))
            self.assertEqual(load_settings(target), baseline)
            self.assertEqual(target.stat().st_mode & 0o777, 0o600)
            target.write_text(json.dumps({"collapseKey": "ctrl+}", "notesKey": "т", "guidance": {"promptSnippet": "old"}}))
            for _ in range(2):  # the second sync changes nothing
                self.install(self.app(home))
                self.assertEqual(load_settings(target), {"collapseKey": "ctrl+}", "notesKey": "т", **baseline})

    def test_web_access_activation_is_managed_on_fresh_install(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw) / "home"
            self.install(self.app(home))
            fresh = load_settings(home / ".pi/agent/web-search.json")
            self.assertEqual(fresh["toolActivation"], "dynamic")
            self.assertEqual(fresh["webSearch"], {"allowedProviders": ["duckduckgo"]})
            self.assertEqual(fresh["tools"], {"sourceCheck": {"enabled": False}})
            self.assertNotIn("toolExposure", fresh)
            self.assertNotIn("toolNames", fresh)

    def test_full_install_resolves_component_dependency_and_pinned_extensions(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw) / "home"
            app = self.app(home); calls = []; dependencies = []
            app.install_dependency = dependencies.append
            app.runner.run = lambda command, **kwargs: calls.append(command) or RunResult(command, 0)
            with patch("shutil.which", return_value="/fake/pi"), contextlib.redirect_stdout(io.StringIO()):
                app.apply_install(components=["pi"], dependencies=[], skip_dependency_install=False, deps_only=False)
            self.assertEqual(dependencies, ["pi-coding-agent", "worktrunk", "ripgrep", "fd", "jq", "fzf", "gh", "uv", "yq", "shellcheck", "shfmt", "actionlint", "ast-grep", "glab", "timeout", "yamllint"])
            installs = [call for call in calls if "install" in call]
            self.assertEqual([call[-1] for call in installs], [item if isinstance(item, str) else item["source"] for item in BASELINE["packages"] if (item if isinstance(item, str) else item["source"]).startswith("npm:")])
            self.assertTrue(all(call[1] == f"PI_CODING_AGENT_DIR={home / '.pi/agent'}" for call in installs))

    def test_local_package_lockfiles_install_with_npm_ci_once_per_lockfile_and_cutoff(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw) / "home"
            lockfile = REPO / "pi/.pi/agent/packages/pi-render/package-lock.json"
            cutoff = MANIFEST["components"]["pi"]["npm_before"]

            def run(manifest: dict[str, Any] = MANIFEST) -> tuple[list[tuple[list[str], Path | None]], list[str]]:
                app = BootstrapApp(repo_root=REPO, home=home, manifest=manifest, dry_run=False)
                calls: list[tuple[list[str], Path | None]] = []
                logs: list[str] = []
                app.install_dependency = lambda name: None
                app.runner.run = lambda command, **kwargs: calls.append((command, kwargs.get("cwd"))) or RunResult(command, 0)
                app.runner.log = logs.append
                with patch("shutil.which", return_value="/fake/bin/npm"), contextlib.redirect_stdout(io.StringIO()):
                    app.apply_install(components=["pi"], dependencies=[], skip_dependency_install=False, deps_only=False)
                return [(command, cwd) for command, cwd in calls if "ci" in command], logs

            ci, _ = run()
            target = home / ".pi/agent/packages/pi-render"
            self.assertEqual(len(ci), 1)
            command, cwd = ci[0]
            self.assertEqual(cwd, target)
            self.assertEqual(command[2:], ["/fake/bin/npm", "ci", "--omit=dev", "--omit=peer", "--ignore-scripts",
                                           "--no-audit", "--no-fund", "--before", cutoff])
            # The lockfile is synced beside package.json, so npm ci installs exactly it.
            self.assertEqual((target / "package-lock.json").read_bytes(), lockfile.read_bytes())
            stamp = target / "node_modules/.loomatic-lock-sha256"
            digest = hashlib.sha256(lockfile.read_bytes() + b"\0" + cutoff.encode()).hexdigest()
            self.assertEqual(stamp.read_text().strip(), digest)
            ci, logs = run()
            self.assertEqual(ci, [])
            self.assertIn("Pi package pi-render: dependencies match its lockfile", logs)
            # A new cutoff (or lockfile) runs it again.
            moved = json.loads(json.dumps(MANIFEST))
            moved["components"]["pi"]["npm_before"] = "2026-12-01T00:00:00Z"
            ci, _ = run(moved)
            self.assertEqual(len(ci), 1)
            self.assertEqual(ci[0][0][-1], "2026-12-01T00:00:00Z")
            # Without a cutoff the install stops before npm runs.
            missing = json.loads(json.dumps(MANIFEST))
            del missing["components"]["pi"]["npm_before"]
            stamp.unlink()
            with self.assertRaisesRegex(BootstrapError, "npm_before"):
                run(missing)

    def test_retired_npm_copy_is_removed_only_when_exact_and_unreferenced(self) -> None:
        def run(settings: dict[str, Any], version: str | None, removes: bool = True) -> tuple[list[list[str]], list[str], Path]:
            raw = tempfile.mkdtemp()
            self.addCleanup(shutil.rmtree, raw, True)
            home = Path(raw) / "home"
            agent = home / ".pi/agent"
            agent.mkdir(parents=True)
            (agent / "settings.json").write_text(json.dumps(settings))
            copy = agent / "npm/node_modules/old-pkg"
            if version:
                copy.mkdir(parents=True)
                (copy / "package.json").write_text(json.dumps({"name": "old-pkg", "version": version}))
            app = self.app(home)
            calls: list[list[str]] = []
            logs: list[str] = []

            def fake(command: list[str], **kwargs: Any) -> RunResult:
                calls.append(command)
                if removes and "remove" in command:
                    shutil.rmtree(copy)
                # pi remove exits 1 once settings no longer list the package, after uninstalling it.
                return RunResult(command, 1 if "remove" in command else 0)
            app.runner.run = fake
            app.runner.log = logs.append
            with patch("shutil.which", return_value="/fake/pi"), patch.object(bootstrap_pi, "retired_settings", return_value=retired):
                app.install_pi_extensions()
            return [call for call in calls if "remove" in call], logs, copy

        retired = pi_config.RetiredSettings(packages=("npm:old-pkg@1.0.0",))
        removed, logs, copy = run({"packages": ["./packages/pi-render"]}, "1.0.0")
        self.assertEqual(len(removed), 1)
        self.assertEqual(removed[0][2:], ["/fake/pi", "remove", "npm:old-pkg@1.0.0"])
        self.assertTrue(removed[0][1].startswith("PI_CODING_AGENT_DIR="))
        self.assertFalse(copy.exists())
        self.assertFalse([line for line in logs if line.startswith("Warning")])
        # A copy pi remove leaves behind is reported, never an error.
        removed, logs, copy = run({"packages": []}, "1.0.0", removes=False)
        self.assertTrue(copy.exists())
        self.assertTrue(any("stays inert" in line for line in logs), logs)
        # A kept settings entry (the user's options), another version or no copy: nothing runs.
        for settings, version in (({"packages": [{"source": "npm:old-pkg@1.0.0", "themes": []}]}, "1.0.0"),
                                  ({"packages": ["npm:old-pkg"]}, "1.0.0"),
                                  ({"packages": []}, "0.9.0"), ({"packages": []}, None)):
            removed, logs, copy = run(settings, version)
            self.assertEqual(removed, [], (settings, version))
            self.assertEqual(copy.exists(), bool(version))

    def test_skipped_dependencies_sync_local_package_files_and_report_the_npm_step(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw) / "home"
            app = self.app(home)
            calls: list[list[str]] = []
            logs: list[str] = []
            app.runner.run = lambda command, **kwargs: calls.append(command) or RunResult(command, 0)
            app.runner.log = logs.append
            self.install(app)
            self.assertFalse([call for call in calls if "ci" in call])
            self.assertTrue(any(line.startswith("Skipped npm ci for local Pi packages (pi-render)") for line in logs), logs)
            target = home / ".pi/agent/packages/pi-render"
            self.assertEqual({str(p.relative_to(target)) for p in target.rglob("*") if p.is_file()},
                             {"package.json", "package-lock.json", "README.md", "NOTICE", "index.ts",
                              "src/chrome.ts", "src/diff.ts", "src/highlight.ts", "src/renderers.ts", "src/view.ts"})
            self.assertFalse((target / "node_modules").exists())

    def test_models_that_left_the_plan_are_removed_on_sync(self) -> None:
        retired = ("openai/gpt-6.1-sol", "openai/gpt-6-astra", "openai/gpt-6-luna", "zai/glm-5.3", "zai/glm-5.3-flash",
                   "zai/glm-5.3-highspeed")
        current = {"enabledModels": [*retired, "local/model"],
                   "modelThinkingLevels": {**{model: "high" for model in retired}, "local/model": "low"}}
        result = merge_settings(current, BASELINE)
        for model in retired:
            self.assertNotIn(model, result["enabledModels"])
            self.assertNotIn(model, result["modelThinkingLevels"])
        self.assertIn("local/model", result["enabledModels"])
        self.assertIn("openai-codex/gpt-6-luna", result["enabledModels"])

    def test_curated_picker_drops_old_entries_and_adds_openrouter_ones(self) -> None:
        # The dropped entries leave on sync (at any level), the OpenRouter additions arrive at high.
        dropped = ("openai/gpt-5.6-terra", "anthropic/claude-opus-5", "anthropic/claude-sonnet-5",
                   "anthropic/claude-fable-5", "openrouter/xiaomi/mimo-v2.6-flash", "openrouter/qwen/qwen3-coder-next")
        added = ("openrouter/openai/gpt-6.2-sol", "openrouter/anthropic/claude-opus-5.5",
                 "openrouter/anthropic/claude-haiku-5.5", "openrouter/google/gemini-4-neon",
                 "openrouter/google/gemini-3.8-flash")
        self.assertTrue(set(dropped) <= set(pi_config.retired_settings().models))
        current = {"enabledModels": [*dropped, "local/model"],
                   "modelThinkingLevels": {**dict.fromkeys(dropped, "high"), "openrouter/qwen/qwen3-coder-next": "off",
                                           "local/model": "low"}}
        result = merge_settings(current, BASELINE)
        for model in dropped:
            self.assertNotIn(model, BASELINE["enabledModels"])
            self.assertNotIn(model, result["enabledModels"])
            self.assertNotIn(model, result["modelThinkingLevels"])
        for model in added:
            self.assertIn(model, result["enabledModels"])
            self.assertEqual(result["modelThinkingLevels"][model], "high")
        self.assertEqual(result["modelThinkingLevels"]["local/model"], "low")
        self.assertEqual(merge_settings(result, BASELINE), result)

    def test_retired_settings_drop_only_formerly_managed_entries(self) -> None:
        declared = pi_config.retired_settings()
        # The former RETIRED_MODELS live in pi/retired-settings.toml, and the declared list never clashes.
        self.assertTrue({"openai/gpt-6.1-sol", "openai/gpt-6-astra"} <= set(declared.models))
        merge_settings({}, BASELINE, declared)
        web = load_settings(REPO / "pi/.pi/agent/web-search.json")
        pi_config.merge_web_access({}, web, declared)
        retired = pi_config.RetiredSettings(
            keys=((("oldKey",), ("former",)), (("changedKey",), ("former",))), models=("old/model",),
            skills=("-~/old/skills",), packages=("npm:old-pkg@1.0.0", {"source": "./packages/old", "extensions": []},
                                                 {"source": "./packages/old2", "extensions": []}),
            web_search_keys=((("oldSearch",), ("x",)), (("keptSearch",), ("x",))))
        current = {"oldKey": "former", "changedKey": "mine", "enabledModels": ["old/model", "local/model"],
                   "modelThinkingLevels": {"old/model": "low", "local/model": "low"},
                   "skills": ["-~/old/skills", "~/local/skills"],
                   "packages": ["npm:old-pkg@1.0.0", {"source": "./packages/old", "extensions": []},
                                {"source": "./packages/old2", "extensions": ["mine"]}, "npm:user@2"]}
        result = merge_settings(current, BASELINE, retired)
        self.assertNotIn("oldKey", result)
        self.assertEqual(result["changedKey"], "mine")
        self.assertNotIn("old/model", result["enabledModels"])
        self.assertNotIn("old/model", result["modelThinkingLevels"])
        self.assertEqual(result["modelThinkingLevels"]["local/model"], "low")
        self.assertEqual(result["skills"], ["~/local/skills", *BASELINE["skills"]])
        sources = [item if isinstance(item, str) else item["source"] for item in result["packages"]]
        self.assertNotIn("npm:old-pkg@1.0.0", sources)
        self.assertNotIn("./packages/old", sources)
        # A changed entry (other options) and a user's own package stay.
        self.assertIn({"source": "./packages/old2", "extensions": ["mine"]}, result["packages"])
        self.assertIn("npm:user@2", sources)
        self.assertEqual(merge_settings(result, BASELINE, retired), result)
        searched = pi_config.merge_web_access({"oldSearch": "x", "keptSearch": "mine"}, web, retired)
        self.assertNotIn("oldSearch", searched)
        self.assertEqual(searched["keptSearch"], "mine")
        # Nothing may be both managed and retired.
        for clash in (pi_config.RetiredSettings(keys=((("defaultModel",), (BASELINE["defaultModel"],)),)),
                      pi_config.RetiredSettings(models=(BASELINE["enabledModels"][0],)),
                      pi_config.RetiredSettings(skills=(BASELINE["skills"][0],)),
                      pi_config.RetiredSettings(packages=("npm:pi-web-access@0.47.0",))):
            with self.assertRaisesRegex(ValueError, "both managed and retired"):
                merge_settings(current, BASELINE, clash)
        with self.assertRaisesRegex(ValueError, "both managed and retired"):
            pi_config.merge_web_access({}, web, pi_config.RetiredSettings(web_search_keys=((("provider",), ("x",)),)))
        with tempfile.TemporaryDirectory() as raw:
            data = Path(raw) / "retired.toml"
            lists = 'keys = []\nskills = []\nweb_search_keys = []\n'
            for bad in ('keys = []\nmodels = []\nskills = []\npackages = []\nweb_search_keys = []\n',
                        lists + 'models = [1]\npackages = []\nmodels_json = []\n',
                        lists + 'models = []\npackages = [{extensions = []}]\nmodels_json = []\n',
                        lists + 'models = []\npackages = []\nmodels_json = [{provider = "p", id = "m"}]\n',
                        lists + 'models = []\npackages = []\nmodels_json = [{provider = "p", id = "m", values = []}]\n',
                        lists + 'models = []\npackages = []\n'
                        'models_json = [{provider = "p", id = "m", values = [{id = "other"}]}]\n'):
                data.write_text(bad)
                with self.assertRaises(ValueError):
                    pi_config.retired_settings(data)
            # Through a real sync (the bootstrap calls merge_settings(current, baseline)): the default list is read.
            home = Path(raw) / "home"
            root = home / ".pi/agent"; root.mkdir(parents=True)
            (root / "settings.json").write_text(json.dumps({"oldKey": "former", "changedKey": "mine",
                                                            "packages": ["npm:old-pkg@1.0.0", "npm:user@2"]}))
            with patch.object(pi_config, "retired_settings", return_value=retired):
                self.install(self.app(home))
            installed = load_settings(root / "settings.json")
            self.assertNotIn("oldKey", installed)
            self.assertEqual(installed["changedKey"], "mine")
            self.assertIn("npm:user@2", installed["packages"])
            self.assertNotIn("npm:old-pkg@1.0.0", installed["packages"])
            data.write_text(lists + 'models = []\npackages = []\n'
                            'models_json = [{provider = "p", id = "m", values = [{id = "m", name = "M"}]}]\n')
            self.assertEqual(pi_config.retired_settings(data).models_json,
                             ({"provider": "p", "id": "m", "values": [{"id": "m", "name": "M"}]},))

    def test_a_local_provider_the_baseline_does_not_ship_survives_sync_with_its_own_key(self) -> None:
        # A machine-local provider (here a second OpenRouter key, as the baseline once shipped it) is the user's:
        # sync keeps its models.json entry, its picker entries and levels and its auth.json credential, and
        # never syncs its key; the entry's own apiKey reference loads it, only where that variable is set.
        for name in ("settings.json", "models.json"):
            self.assertNotIn("openrouter-alt", (REPO / "pi/.pi/agent" / name).read_text())
        retired = pi_config.retired_settings()
        self.assertFalse([model for model in retired.models if model.startswith("openrouter-alt/")])
        self.assertFalse([entry for entry in retired.models_json if entry["provider"] == "openrouter-alt"])
        local_provider = {"name": "OpenRouter (local key)", "api": "openai-completions",
                          "baseUrl": "https://openrouter.ai/api/v1", "apiKey": "$OPENROUTER_ALT_API_KEY",
                          "models": [{"id": "google/gemini-4-neon", "name": "Gemini 4 Neon", "reasoning": True,
                                      "input": ["text"], "contextWindow": 1048576, "maxTokens": 65536,
                                      "cost": {"input": 1, "output": 1, "cacheRead": 0, "cacheWrite": 0}}]}
        ref = "openrouter-alt/google/gemini-4-neon"
        credential = {"type": "api_key", "key": "fixture-local-credential"}
        with tempfile.TemporaryDirectory() as raw, patch.dict("os.environ", {"OPENROUTER_ALT_API_KEY": "fixture-alt"}):
            home = Path(raw)
            agent = home / ".pi/agent"
            agent.mkdir(parents=True)
            (agent / "models.json").write_text(json.dumps({"providers": {"openrouter-alt": local_provider}}))
            (agent / "settings.json").write_text(json.dumps({"enabledModels": [ref], "modelThinkingLevels": {ref: "medium"}}))
            (agent / "auth.json").write_text(json.dumps({"openrouter-alt": credential}))
            (agent / "auth.json").chmod(0o600)
            self.assertNotIn("openrouter-alt", load_api_keys(home))
            for _ in range(2):
                self.install(self.app(home))
                models = load_settings(agent / "models.json")
                self.assertEqual(models["providers"]["openrouter-alt"], local_provider)
                self.assertIn("openrouter", models["providers"])
                settings = load_settings(agent / "settings.json")
                self.assertIn(ref, settings["enabledModels"])
                self.assertEqual(settings["modelThinkingLevels"][ref], "medium")
                self.assertEqual(load_settings(agent / "auth.json")["openrouter-alt"], credential)

    def test_retired_models_json_models_drop_only_while_unchanged(self) -> None:
        baseline = load_settings(REPO / "pi/.pi/agent/models.json")
        declared = pi_config.retired_settings()
        pi_config.merge_models({}, baseline, declared)  # the declared list never clashes
        former = {"id": "old/model", "name": "Old", "contextWindow": 1000, "cost": {"input": 0.1}}
        older = {**former, "name": "Old (v1)"}
        retired = pi_config.RetiredSettings(models_json=(
            {"provider": "openrouter", "id": "old/model", "values": [former, older]},
            {"provider": "openrouter", "id": "changed/model", "values": [{"id": "changed/model", "name": "C"}]},
            {"provider": "openrouter", "id": "extended/model", "values": [{"id": "extended/model", "name": "E"}]},
            {"provider": "gone", "id": "gone/model", "values": [{"id": "gone/model", "name": "G"}]},
            {"provider": "absent", "id": "absent/model", "values": [{"id": "absent/model"}]}))
        current = {"providers": {
            "openrouter": {"apiKey": "opaque-local-credential", "models": [
                former, {"id": "changed/model", "name": "Mine"}, {"id": "extended/model", "name": "E", "headers": {}},
                {"id": "local/model"}]},
            # A provider the baseline dropped: its retired model goes, the provider and its keys stay.
            "gone": {"baseUrl": "https://example.invalid", "models": [{"id": "gone/model", "name": "G"}]}}}
        result = pi_config.merge_models(current, baseline, retired)
        ids = [model["id"] for model in result["providers"]["openrouter"]["models"]]
        self.assertNotIn("old/model", ids)
        # A locally changed or extended model and a user's own model stay.
        self.assertIn({"id": "changed/model", "name": "Mine"}, result["providers"]["openrouter"]["models"])
        self.assertIn({"id": "extended/model", "name": "E", "headers": {}}, result["providers"]["openrouter"]["models"])
        self.assertIn("local/model", ids)
        self.assertEqual(result["providers"]["openrouter"]["apiKey"], "opaque-local-credential")
        self.assertEqual(result["providers"]["gone"], {"baseUrl": "https://example.invalid", "models": []})
        self.assertNotIn("absent", result["providers"])
        # Any formerly managed table matches; a number of another JSON type does not.
        for installed, dropped in ((older, True), ({**former, "contextWindow": 1000.0}, False)):
            got = pi_config.merge_models({"providers": {"openrouter": {"models": [installed]}}}, baseline, retired)
            self.assertEqual(installed in got["providers"]["openrouter"]["models"], not dropped, installed)
        self.assertEqual(pi_config.merge_models(result, baseline, retired), result)
        # A model the baseline still manages cannot be retired.
        managed = baseline["providers"]["openrouter"]["models"][0]
        clash = pi_config.RetiredSettings(models_json=({"provider": "openrouter", "id": managed["id"],
                                                        "values": [managed]},))
        with self.assertRaisesRegex(ValueError, "both managed and retired"):
            pi_config.merge_models({}, baseline, clash)
        # Through a real sync (the bootstrap calls merge_models(current, baseline)): the default list is read.
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw) / "home"
            root = home / ".pi/agent"; root.mkdir(parents=True)
            (root / "models.json").write_text(json.dumps(current))
            with patch.object(pi_config, "retired_settings", return_value=retired):
                self.install(self.app(home))
            installed = load_settings(root / "models.json")
            ids = [model["id"] for model in installed["providers"]["openrouter"]["models"]]
            self.assertNotIn("old/model", ids)
            self.assertIn("changed/model", ids)
            self.assertEqual(installed["providers"]["gone"]["models"], [])

    def test_all_provider_choices_survive_sync_with_native_defaults_first(self) -> None:
        current = {"enabledModels": ["anthropic/*", "anthropic/claude-sonnet-5-5", "openrouter/x-ai/grok-4.7", "local/model"], "modelThinkingLevels": {"anthropic/claude-sonnet-5-5": "high", "openrouter/x-ai/grok-4.7": "high", "local/model": "low"}}
        result = merge_settings(current, BASELINE)
        self.assertIn("anthropic/*", result["enabledModels"])
        self.assertIn("anthropic/claude-sonnet-5-5", result["enabledModels"])
        self.assertEqual(result["modelThinkingLevels"]["anthropic/claude-sonnet-5-5"], "high")
        self.assertIn("openrouter/x-ai/grok-4.7", result["enabledModels"])
        self.assertEqual(result["modelThinkingLevels"]["openrouter/x-ai/grok-4.7"], "high")
        self.assertLess(result["enabledModels"].index("anthropic/*"), result["enabledModels"].index("openrouter/x-ai/grok-4.7"))
        self.assertLess(result["enabledModels"].index("anthropic/claude-opus-5-5"), result["enabledModels"].index("openrouter/x-ai/grok-4.7"))
        self.assertEqual(result["enabledModels"].count("openai-codex/gpt-6-luna"), 1)
        self.assertEqual(result["enabledModels"].count("openrouter/anthropic/claude-opus-5.5"), 1)
        self.assertEqual(merge_settings(result, BASELINE), result)
        self.assertEqual(result["modelThinkingLevels"]["openai-codex/gpt-6-luna"], "high")
        self.assertIn("local/model", result["enabledModels"])
        self.assertEqual(result["modelThinkingLevels"]["local/model"], "low")

    def test_api_key_sync_rotation_preservation_permissions_and_dry_run(self) -> None:
        with tempfile.TemporaryDirectory() as raw, patch.dict("os.environ", {"OPENROUTER_API_KEY": "fixture-router", "OPENROUTER_ALT_API_KEY": "fixture-router-alt", "ANTHROPIC_API_KEY": "fixture-anthropic", "ZAI_API_KEY": "fixture-zai"}):
            home = Path(raw) / "home"
            self.install(self.app(home, dry_run=True))
            self.assertFalse(home.exists())
            auth = home / ".pi/agent/auth.json"
            auth.parent.mkdir(parents=True)
            original = {"openai": {"type": "oauth", "refresh": "fixture-openai"}, "openai-codex": {"type": "oauth", "refresh": "fixture-oauth"}, "anthropic": {"type": "api_key", "key": "!old-command", "env": {"CUSTOM": "preserved"}}}
            auth.write_text(json.dumps(original)); auth.chmod(0o644)
            self.install(self.app(home, dry_run=True))
            self.assertEqual(load_settings(auth), original)
            output = io.StringIO()
            with contextlib.redirect_stdout(output):
                self.app(home).apply_install(components=["pi"], dependencies=[], skip_dependency_install=True, deps_only=False)
            updated = load_settings(auth)
            self.assertEqual(updated["openai"], original["openai"])
            self.assertEqual(updated["openai-codex"], original["openai-codex"])
            self.assertEqual(updated["anthropic"], {**original["anthropic"], "key": "fixture-anthropic"})
            self.assertEqual(updated["openrouter"], {"type": "api_key", "key": "fixture-router"})
            self.assertNotIn("openrouter-alt", updated)  # a variable no shipped provider names is never synced
            self.assertEqual(updated["zai"], {"type": "api_key", "key": "fixture-zai"})
            self.assertEqual(auth.stat().st_mode & 0o777, 0o600)
            self.assertNotIn("fixture-anthropic", output.getvalue())
            self.assertNotIn("fixture-router", output.getvalue())
            self.assertNotIn("fixture-zai", output.getvalue())
            before = auth.stat().st_mtime_ns
            self.install(self.app(home))
            self.assertEqual(auth.stat().st_mtime_ns, before)
            with patch.dict("os.environ", {"ANTHROPIC_API_KEY": "fixture-rotated", "OPENROUTER_API_KEY": "", "ZAI_API_KEY": ""}):
                self.install(self.app(home))
            self.assertEqual(load_settings(auth)["anthropic"]["key"], "fixture-rotated")
            self.assertEqual(load_settings(auth)["openrouter"], updated["openrouter"])
            self.assertEqual(load_settings(auth)["zai"], updated["zai"])
            for blank in ("", "   ", "replace-me"):
                before = auth.read_bytes()
                with patch.dict("os.environ", {"ANTHROPIC_API_KEY": blank, "OPENROUTER_API_KEY": blank, "ZAI_API_KEY": blank}):
                    self.install(self.app(home))
                self.assertEqual(auth.read_bytes(), before)
            self.assertFalse(list(home.glob(".local/state/loomatic/backups/*/.pi/agent/auth.json*")))
            self.assertFalse(list(home.glob(".bootstrap-config-journal-*")))

    @unittest.skipUnless(shutil.which("zsh"), "zsh required for secrets file loading")
    def test_api_keys_reload_guarded_target_secrets_without_leaking_output(self) -> None:
        with tempfile.TemporaryDirectory() as raw, patch.dict("os.environ", {"ZSH_SECRETS_CONFIG_LOADED": "1", "ANTHROPIC_API_KEY": "fixture-stale"}):
            home = Path(raw)
            secrets = home / ".config/zsh/secrets.zsh"
            secrets.parent.mkdir(parents=True)
            secrets.write_text('[[ -n "${ZSH_SECRETS_CONFIG_LOADED:-}" ]] && return\nexport ZSH_SECRETS_CONFIG_LOADED=1\nexport OPENROUTER_API_KEY="fixture-file-router"\nexport OPENROUTER_ALT_API_KEY="fixture-file-router-alt"\nexport ANTHROPIC_API_KEY="fixture-file-anthropic"\nexport ZAI_API_KEY="fixture-file-zai"\necho "fixture-private-output"\n')
            self.assertEqual(load_api_keys(home), {"openrouter": "fixture-file-router", "anthropic": "fixture-file-anthropic", "zai": "fixture-file-zai"})
            self.install(self.app(home))
            self.assertEqual(load_settings(home / ".pi/agent/auth.json")["anthropic"]["key"], "fixture-file-anthropic")
            secrets.write_text('echo "fixture-private-failure" >&2\nreturn 1\n')
            with self.assertRaisesRegex(ValueError, "output suppressed") as error:
                load_api_keys(home)
            self.assertNotIn("fixture-private-failure", str(error.exception))

    def test_api_auth_invalid_json_and_symlinks_fail_before_writes(self) -> None:
        with tempfile.TemporaryDirectory() as raw, patch.dict("os.environ", {"ANTHROPIC_API_KEY": "fixture-api"}):
            home = Path(raw) / "home"
            auth = home / ".pi/agent/auth.json"
            auth.parent.mkdir(parents=True)
            auth.write_text('invalid-json')
            with self.assertRaises(BootstrapError):
                self.install(self.app(home))
            self.assertEqual(auth.read_text(), 'invalid-json')
            self.assertFalse((auth.parent / "settings.json").exists())
            outside = Path(raw) / "outside.json"; outside.write_text('{}')
            auth.unlink(); auth.symlink_to(outside)
            with self.assertRaises(BootstrapError):
                self.install(self.app(home))
            self.assertEqual(outside.read_text(), '{}')
            self.assertTrue(auth.is_symlink())

    def test_api_auth_failure_rolls_back_new_and_existing_credentials(self) -> None:
        for existing in (False, True):
            with self.subTest(existing=existing), tempfile.TemporaryDirectory() as raw, patch.dict("os.environ", {"ANTHROPIC_API_KEY": "fixture-new"}):
                home = Path(raw) / "home"
                auth = home / ".pi/agent/auth.json"
                if existing:
                    auth.parent.mkdir(parents=True)
                    auth.write_text('{"anthropic":{"type":"api_key","key":"fixture-old"}}'); auth.chmod(0o600)
                    before = auth.read_bytes()
                app = self.app(home)
                sync = app.sync_component
                def fail(name: str) -> None:
                    if name == "git":
                        raise OSError("injected after auth sync")
                    sync(name)
                app.sync_component = fail
                with contextlib.redirect_stdout(io.StringIO()), self.assertRaises(OSError):
                    app.apply_install(components=["pi", "git"], dependencies=[], skip_dependency_install=True, deps_only=False)
                if existing:
                    self.assertEqual(auth.read_bytes(), before)
                    self.assertEqual(auth.stat().st_mode & 0o777, 0o600)
                else:
                    self.assertFalse(auth.exists())
                self.assertFalse(list(home.glob(".bootstrap-config-journal-*")))

    def test_skill_exclusions_merge_with_local_entries(self) -> None:
        managed = ["-~/.agents/skills/use-railway", "-~/.pi/agent/skills/use-railway"]
        self.assertEqual(BASELINE["skills"], managed)
        current = {"skills": ["~/local/skills", "-~/.agents/skills/use-railway"]}
        result = merge_settings(current, BASELINE)
        self.assertEqual(result["skills"], ["~/local/skills", *managed])
        self.assertEqual(merge_settings(result, BASELINE)["skills"], result["skills"])
        self.assertEqual(merge_settings({}, BASELINE)["skills"], managed)
        with self.assertRaises(ValueError):
            merge_settings({"skills": "invalid"}, BASELINE)

    def test_local_package_entries_are_deduplicated_and_keep_filters(self) -> None:
        current = {"packages": [{"source": "./packages/engram-memory", "skills": ["./skills"]},
                                 "./packages/engram-memory", "npm:unrelated@7"]}
        before = json.dumps(current, sort_keys=True)
        result = merge_settings(current, BASELINE)
        values = [v if isinstance(v, str) else v["source"] for v in result["packages"]]
        self.assertEqual(values.count("./packages/engram-memory"), 1)
        self.assertIn({"source": "./packages/engram-memory", "skills": ["./skills"]}, result["packages"])
        self.assertIn("npm:unrelated@7", values)
        self.assertEqual(json.dumps(current, sort_keys=True), before)
        self.assertEqual(merge_settings(result, BASELINE), result)

    def test_local_packages_sync_only_owned_files_and_launcher_uses_local_cli(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            repo, home = Path(raw).resolve() / "repo", Path(raw).resolve() / "home"
            shutil.copytree(REPO / "pi", repo / "pi")
            shutil.copytree(REPO / "skills", repo / "skills")
            shutil.copytree(REPO / "contracts", repo / "contracts")  # the root contract's templates
            package = repo / "pi/.pi/agent/packages/engram-memory"
            for name in ("node_modules/fake/index.js", "cli/__pycache__/fake.pyc", ".npmrc", "repositories.json"):
                path = package / name
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text("not a managed source")
            self.install(self.app(home, repo=repo))
            target = home / ".pi/agent/packages/engram-memory"
            self.assertEqual({str(p.relative_to(target)) for p in target.rglob("*") if p.is_file()},
                             {"package.json", "README.md", "cli/engram_memory.py", "extensions/engram.ts", "skills/engram-memory/SKILL.md",
                              *(f"cli/engram_app/{name}" for name in engram_config.APP_MODULES)})
            # A stale registry CLI must never be selected by the launcher.
            stale = home / ".pi/agent/npm/node_modules/@whirmill/pi-engram-memory/cli/engram_memory.py"
            stale.parent.mkdir(parents=True)
            stale.write_text('raise RuntimeError("stale registry CLI selected")\n')
            # HOME is the install's: the launcher runs on the interpreter that install recorded there.
            env = {**os.environ, "HOME": str(home), "PI_CODING_AGENT_DIR": str(home / ".pi/agent"),
                   "PI_ENGRAM_HOME": str(home / "memory-data")}
            result = subprocess.run([str(home / ".local/bin/pi-memory"), "status"],
                                    cwd=home, env=env, capture_output=True, text=True)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertFalse(json.loads(result.stdout)["enabled"])
            self.assertFalse((home / "memory-data").exists())
            # Source edits replace managed runtime files, with conflict backups;
            # private registry caches and memory/activation files are not managed.
            storage = home / ".local/share/pi-engram-memory"
            storage.mkdir(parents=True)
            for name in ("repositories.json", "memory.json", "personal/data/engram.db"):
                path = storage / name
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_bytes(b"opaque-user-state")
            cli = target / "cli/engram_memory.py"
            cli.write_text("local runtime edit")
            app = self.app(home, repo=repo)
            self.install(app)
            self.assertEqual(cli.read_bytes(), (package / "cli/engram_memory.py").read_bytes())
            backups = list(app.backup_dir.glob(".pi/agent/packages/engram-memory/cli/engram_memory.py*"))
            self.assertEqual(len(backups), 1)
            self.assertEqual(backups[0].read_text(), "local runtime edit")
            self.assertIn("stale registry CLI selected", stale.read_text())
            for path in storage.rglob("*"):
                if path.is_file():
                    self.assertEqual(path.read_bytes(), b"opaque-user-state")

    def test_repo_backed_package_symlinks_obey_allowlist_and_rollback(self) -> None:
        for relative in (".pi", ".pi/agent", ".pi/agent/packages", ".pi/agent/packages/engram-memory",
                         ".pi/agent/packages/engram-memory/cli"):
            for failing in (False, True):
                with self.subTest(relative=relative, failing=failing), tempfile.TemporaryDirectory() as raw:
                    repo, home = (Path(raw) / "repo").resolve(), Path(raw) / "home"
                    shutil.copytree(REPO / "pi", repo / "pi")
                    shutil.copytree(REPO / "skills", repo / "skills")
                    shutil.copytree(REPO / "contracts", repo / "contracts")  # the root contract's templates
                    packages = repo / "pi/.pi/agent/packages"
                    for name in ("engram-memory",):
                        for extra in ("node_modules/fixture/index.js", "cli/__pycache__/fixture.pyc", ".npmrc"):
                            path = packages / name / extra
                            path.parent.mkdir(parents=True, exist_ok=True)
                            path.write_bytes(b"unlisted checkout content")
                    unrelated = packages / "unrelated/local-note"
                    unrelated.parent.mkdir(parents=True)
                    unrelated.write_text("unrelated package")
                    link = home / relative
                    link.parent.mkdir(parents=True)
                    link.symlink_to(repo / "pi" / relative, target_is_directory=True)
                    before = {str(p): p.read_bytes() for p in packages.rglob("*") if p.is_file()}
                    app = self.app(home, repo=repo)
                    if failing:
                        shutil.copytree(REPO / "git", repo / "git")
                        sync = app.sync_component
                        def fail(name: str) -> None:
                            if name == "git":
                                raise OSError("injected after package link materialization")
                            sync(name)
                        app.sync_component = fail
                        with contextlib.redirect_stdout(io.StringIO()), self.assertRaises(OSError):
                            app.apply_install(components=["pi", "git"], dependencies=[], skip_dependency_install=True, deps_only=False)
                        self.assertTrue(link.is_symlink())
                    else:
                        self.install(app)
                        self.assertFalse(link.is_symlink())
                        for name in ("engram-memory",):
                            target = home / ".pi/agent/packages" / name
                            self.assertTrue((target / "package.json").is_file())
                            self.assertFalse((target / "node_modules").exists())
                            self.assertFalse((target / "cli/__pycache__").exists())
                            self.assertFalse((target / ".npmrc").exists())
                        if relative in (".pi", ".pi/agent", ".pi/agent/packages"):
                            self.assertEqual((home / ".pi/agent/packages/unrelated/local-note").read_text(), "unrelated package")
                    self.assertEqual({str(p): p.read_bytes() for p in packages.rglob("*") if p.is_file()}, before)

    def test_repo_backed_skills_symlink_rollback_preserves_checkout(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            repo, home = (Path(raw) / "repo").resolve(), Path(raw) / "home"
            shutil.copytree(REPO / "pi", repo / "pi")
            shutil.copytree(REPO / "skills", repo / "skills")
            shutil.copytree(REPO / "contracts", repo / "contracts")
            shutil.copytree(REPO / "git", repo / "git")
            link = home / ".pi/agent/skills"
            link.parent.mkdir(parents=True)
            link.symlink_to(repo / "skills", target_is_directory=True)
            before = {str(p): p.read_bytes() for p in (repo / "skills").rglob("*") if p.is_file()}
            app = self.app(home, repo=repo)
            sync = app.sync_component
            def fail_before_pi(name: str) -> None:
                if name == "git":
                    raise OSError("injected before pi materialization")
                sync(name)
            app.sync_component = fail_before_pi
            with contextlib.redirect_stdout(io.StringIO()), self.assertRaises(OSError):
                app.apply_install(components=["git", "pi"], dependencies=[], skip_dependency_install=True, deps_only=False)
            self.assertTrue(link.is_symlink())
            self.assertEqual({str(p): p.read_bytes() for p in (repo / "skills").rglob("*") if p.is_file()}, before)

    def test_foreign_local_package_symlink_fails_before_sync(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw) / "home"
            outside = Path(raw) / "foreign-cli.py"
            outside.write_text("private local source")
            cli = home / ".pi/agent/packages/engram-memory/cli/engram_memory.py"
            cli.parent.mkdir(parents=True)
            cli.symlink_to(outside)
            with self.assertRaises(BootstrapError):
                self.install(self.app(home))
            self.assertTrue(cli.is_symlink())
            self.assertEqual(outside.read_text(), "private local source")
            self.assertFalse((home / ".pi/agent/settings.json").exists())

    def test_local_package_sources_are_rolled_back_on_later_failure(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw) / "home"
            package = home / ".pi/agent/packages/pi-subagent-policy"
            package.mkdir(parents=True)
            (package / "index.ts").write_text("local modified source")
            (package / "local-note").write_text("preserve this")
            app = self.app(home)
            sync = app.sync_component
            def fail(name: str) -> None:
                if name == "git":
                    raise OSError("injected after local package sync")
                sync(name)
            app.sync_component = fail
            with contextlib.redirect_stdout(io.StringIO()), self.assertRaises(OSError):
                app.apply_install(components=["pi", "git"], dependencies=[], skip_dependency_install=True, deps_only=False)
            self.assertEqual((package / "index.ts").read_text(), "local modified source")
            self.assertEqual((package / "local-note").read_text(), "preserve this")
            self.assertFalse((package / "policy.ts").exists())
            self.assertFalse((home / ".pi/agent/packages/engram-memory/cli/engram_memory.py").exists())

    def test_retirement_fingerprint_preservation_and_rollback(self) -> None:
        for modified, failing in ((False, False), (True, False), (False, True)):
            with self.subTest(modified=modified, failing=failing), tempfile.TemporaryDirectory() as raw:
                repo, home = Path(raw) / "repo", Path(raw) / "home"
                shutil.copytree(REPO / "pi", repo / "pi")
                shutil.copytree(REPO / "skills", repo / "skills")
                shutil.copytree(REPO / "contracts", repo / "contracts")  # the root contract's templates
                old = home / ".pi/agent/packages/former-package"
                old.mkdir(parents=True); (old / "index.ts").write_bytes(b"owned fixture")
                manifest = {"pi": {"~/.pi/agent/packages/former-package": {"index.ts": hashlib.sha256(b"owned fixture").hexdigest()}}}
                (repo / "config").mkdir()
                (repo / "config/retired-paths.json").write_text(json.dumps(manifest))
                if modified:
                    (old / "custom").write_text("unknown local work")
                app = self.app(home, repo=repo)
                if failing:
                    shutil.copytree(REPO / "git", repo / "git")
                    original = app.sync_component
                    def fail(name: str) -> None:
                        if name == "git":
                            raise OSError("injected after retirement")
                        original(name)
                    app.sync_component = fail
                    with contextlib.redirect_stdout(io.StringIO()), self.assertRaises(OSError):
                        app.apply_install(components=["pi", "git"], dependencies=[], skip_dependency_install=True, deps_only=False)
                    self.assertEqual((old / "index.ts").read_bytes(), b"owned fixture")
                    self.assertFalse(list(home.glob(".bootstrap-config-journal-*")))
                else:
                    self.install(app)
                    self.assertEqual(old.exists(), modified)
                    if modified:
                        self.assertEqual((old / "custom").read_text(), "unknown local work")
                    else:
                        backups = list(app.backup_dir.glob(".pi/agent/packages/former-package*"))
                        self.assertEqual(len(backups), 1)
                        self.assertEqual((backups[0] / "index.ts").read_bytes(), b"owned fixture")

    def test_pi_sources_are_independent_of_codex(self) -> None:
        forbidden = ("codex/.codex", "~/.codex", "$HOME/.codex", "CODEX_HOME", "references/shared", "shared_references")
        sources = [path for path in (REPO / "pi").rglob("*") if path.is_file() and path.name != "PROVENANCE.md"]
        self.assertTrue(sources)
        for path in sources:
            text = path.read_text(errors="ignore")
            for needle in forbidden:
                self.assertNotIn(needle, text, f"{path.relative_to(REPO)} references {needle}")
            self.assertFalse(path.is_symlink() and not path.resolve().is_relative_to((REPO / "pi").resolve()), path)
        with tempfile.TemporaryDirectory() as raw:
            for source, _, _ in source_roots(REPO, Path(raw)):
                self.assertTrue(any(source.resolve().is_relative_to((REPO / root).resolve()) for root in ("pi", "skills")), source)

    def test_root_only_skill_selection(self) -> None:
        selection = skill_selection.load(REPO)
        self.assertFalse((REPO / "pi/.pi/agent/packages/pi-subagent-policy").exists())
        self.assertFalse(any("subagent" in str(item) for item in BASELINE["packages"]))
        for name in selection.every():
            self.assertTrue((REPO / "skills" / name / "SKILL.md").is_file(), name)
        # One shared selection: the former per-harness manifests are gone.
        for former in ("pi/selection.toml", "claude/selection.toml", "antigravity/selection.toml",
                       "codex/.codex/skill-selection.toml"):
            self.assertFalse((REPO / former).exists(), former)

    def test_project_resources_are_not_synced_globally(self) -> None:
        resources = REPO / "pi/project-resources"
        skills = sorted(path.parent.name for path in resources.glob("*/SKILL.md"))
        self.assertEqual(skills, ["azure-devops-pipeline-triage", "sentry-triage"])
        for name in skills:
            head = (resources / name / "SKILL.md").read_text().split("---")[1]
            self.assertIn(f"name: {name}\n", head)
            self.assertIn("description: ", head)
        whitelist = skill_selection.load(REPO).every()
        self.assertFalse(set(skills) & set(whitelist))
        with tempfile.TemporaryDirectory() as raw:
            for source, _, _ in source_roots(REPO, Path(raw)):
                self.assertFalse(source.resolve().is_relative_to(resources.resolve()), source)

    def test_worktrunk_archives_and_profile_whitelist(self) -> None:
        installer = MANIFEST["dependencies"]["worktrunk"]["installers"]["default"]
        self.assertEqual(installer["version"], "0.84.0")
        self.assertEqual(set(installer["urls"]), {"darwin-arm64", "darwin-x64", "linux-arm64", "linux-x64"})
        self.assertEqual(set(installer["sha256"]), set(installer["urls"].values()))
        self.assertTrue(all(len(value) == 64 for value in installer["sha256"].values()))
        with tempfile.TemporaryDirectory() as raw:
            roots = source_roots(REPO, Path(raw))
        self.assertFalse(any("subagent" in str(source) for source, _, _ in roots))
        self.assertEqual(len([source for source, _, _ in roots if source.parent.name == "agents"]), 0)
        self.assertFalse((REPO / "pi/.pi/agent/pi-subagent/config.json").exists())

    def test_shell_tools_check_accepts_the_floor_or_newer(self) -> None:
        from check_agent_shell_tools import accepted_version
        semgrep = MANIFEST["dependencies"]["semgrep"]
        minimum = semgrep["minimum_version"]
        major, minor, patch = (int(part) for part in minimum.split("."))
        self.assertEqual(accepted_version("semgrep", semgrep, f"{minimum}\n"), minimum)
        self.assertEqual(accepted_version("semgrep", semgrep, f"{major}.{minor + 1}.0"), f"{major}.{minor + 1}.0")
        self.assertIsNone(accepted_version("semgrep", semgrep, f"{major}.{minor - 1}.{patch}"))
        self.assertIsNone(accepted_version("semgrep", semgrep, "not semgrep"))
        # Homebrew-owned agent-shell tools accept their floor or newer, in their own output format.
        outputs = {"uv": "uv {} (Homebrew 2026-10-20)", "yq": "yq (https://github.com/mikefarah/yq/) version v{}",
                   "shellcheck": "ShellCheck - shell script analysis tool\nversion: {}\nlicense: GPLv3",
                   "shfmt": "{}", "actionlint": "{}\ninstalled by building from source", "ast-grep": "ast-grep {}",
                   "glab": "glab {} (89d0008af)"}
        self.assertEqual(set(outputs), set(MANIFEST["aliases"]["dependencies"]["agent-shell"]))
        for name, template in outputs.items():
            config = MANIFEST["dependencies"][name]
            major, minor, patch = (int(part) for part in config["minimum_version"].split("."))
            self.assertEqual(accepted_version(name, config, template.format(config["minimum_version"])), config["minimum_version"], name)
            self.assertEqual(accepted_version(name, config, template.format(f"{major}.{minor + 1}.0")), f"{major}.{minor + 1}.0", name)
            older = f"{major}.{minor}.{patch - 1}" if patch else f"{major}.{minor - 1}.0" if minor else f"{major - 1}.0.0"
            self.assertIsNone(accepted_version(name, config, template.format(older)), name)
        self.assertEqual(accepted_version("shfmt", MANIFEST["dependencies"]["shfmt"], "v3.14.1"), "3.14.1")

    def test_semgrep_version_probe_skips_the_update_check_and_reads_the_version_line(self) -> None:
        # semgrep 1.186.0 --version, as seen live: the version on stdout, then (from a network check) an update
        # notice on stderr. The probe turns the check and metrics off, and still accepts the notice's shape.
        config = MANIFEST["dependencies"]["semgrep"]
        self.assertEqual(config["version_command"], ["env", "SEMGREP_ENABLE_VERSION_CHECK=0",
                                                     "SEMGREP_SEND_METRICS=off", "semgrep", "--version"])
        notice = "\\nA new version of Semgrep is available. See https://semgrep.dev/docs/upgrading\\n"
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            seen = home / "seen"
            semgrep = home / "bin/semgrep"
            semgrep.parent.mkdir()
            for always_notice in (True, False):
                checks = "true" if always_notice else '[ "$SEMGREP_ENABLE_VERSION_CHECK" != 0 ]'
                semgrep.write_text(
                    "#!/bin/sh\n"
                    f"echo \"$SEMGREP_ENABLE_VERSION_CHECK $SEMGREP_SEND_METRICS\" > '{seen}'\n"
                    "printf '1.186.0\\n'\n"
                    f"if {checks}; then\n"
                    f"  printf '{notice}' >&2\nfi\n")
                semgrep.chmod(0o755)
                app = self.app(home)
                with contextlib.redirect_stdout(io.StringIO()):
                    self.assertTrue(app.dependency_command_check_passes(
                        {**config, "_resolved_detect_command": str(semgrep)}), always_notice)
                self.assertEqual(seen.read_text(), "0 off\n")
        self.assertIsNone(re.search(config["version_regex"], "1.185.0\n" + notice))
        self.assertIsNone(re.search(config["version_regex"], "semgrep 1.186.0.1\n"))

    def test_homebrew_retires_a_shadowing_pinned_link(self) -> None:
        def executable(path: Path, version: str) -> None:
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(f"#!/bin/sh\necho 'glab {version} (fixture)'\n"); path.chmod(0o755)
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            app = self.app(home)
            config = MANIFEST["dependencies"]["glab"]
            pinned = home / ".local/share/glab/1.131.0/bin/glab"
            executable(pinned, "1.131.0")
            link = home / ".local/bin/glab"; link.parent.mkdir(parents=True)
            link.symlink_to(pinned)
            brew_bin, other_bin = home / "brew/bin", home / "other/bin"
            executable(brew_bin / "brew", "0")
            executable(other_bin / "glab", "9.9.9")
            calls = []
            app.select_dependency_installer = lambda config: ("brew", config["installers"]["brew"])
            path = os.pathsep.join([str(home / ".local/bin"), str(other_bin), str(brew_bin)])
            with patch.dict("os.environ", {"PATH": path}), contextlib.redirect_stdout(io.StringIO()):
                # Another glab on PATH is not Homebrew's: install, and keep the link while brew provides none.
                app.run_dependency_installer = lambda *args: calls.append("noop")
                app.retire_shadowing_archive_link("glab", config)
                self.assertTrue(link.is_symlink())
                # A Homebrew copy below the floor does not replace a working pinned one.
                app.run_dependency_installer = lambda *args: (calls.append("old"), executable(brew_bin / "glab", "1.0.0"))
                app.retire_shadowing_archive_link("glab", config)
                self.assertTrue(link.is_symlink())
                app.run_dependency_installer = lambda *args: (calls.append("brew"), executable(brew_bin / "glab", "1.131.0"))
                app.retire_shadowing_archive_link("glab", config)
                self.assertFalse(link.exists() or link.is_symlink())
                self.assertTrue(pinned.exists())
                self.assertEqual(calls, ["noop", "old", "brew"])
                # Unmanaged, edited or traversing links and archive-only platforms are left alone.
                for destination in (brew_bin / "glab", home / ".local/share/glab/../custom/bin/glab",
                                    home / ".local/share/glab/1.131.0/other/glab"):
                    link.symlink_to(destination)
                    app.retire_shadowing_archive_link("glab", config)
                    self.assertTrue(link.is_symlink(), destination)
                    link.unlink()
                link.symlink_to(pinned)
                app.select_dependency_installer = lambda config: ("default", config["installers"]["default"])
                app.retire_shadowing_archive_link("glab", config)
                self.assertTrue(link.is_symlink())
            self.assertEqual(calls, ["noop", "old", "brew"])

    def test_raw_binary_release_installs_and_links_the_executable(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            app = self.app(home)
            install = dict(url="https://example.invalid/shfmt_v3_darwin_arm64", name="shfmt", version="3.14.1",
                           binary_path="shfmt", command="shfmt", ignore_detected_command=True, raw_binary=True)
            app.manifest_digest_for_url = lambda url: "0" * 64
            with patch("bootstrap_downloads.fetch", return_value=b"#!/bin/sh\necho v3.14.1\n") as fetch, \
                    patch("bootstrap_downloads.extract_archive", side_effect=AssertionError("raw binary was unpacked")), \
                    contextlib.redirect_stdout(io.StringIO()):
                app.install_archive_release(**install)
                app.install_archive_release(**install)
            fetch.assert_called_once()
            binary = home / ".local/share/shfmt/3.14.1/shfmt"
            self.assertEqual(binary.read_bytes(), b"#!/bin/sh\necho v3.14.1\n")
            self.assertTrue(os.access(binary, os.X_OK))
            self.assertEqual((home / ".local/bin/shfmt").resolve(), binary)
            with patch("bootstrap_downloads.fetch", return_value=b"x"), contextlib.redirect_stdout(io.StringIO()):
                with self.assertRaises(BootstrapError):
                    app.install_archive_release(**{**install, "version": "9.9.9", "binary_path": "../escape"})
            self.assertFalse((home / ".local/share/shfmt/escape").exists())

    def test_shell_cli_pins_platform_dispatch_and_optional_semgrep(self) -> None:
        from bootstrap_manifest import validate_manifest
        from copy import deepcopy
        self.assertEqual(validate_manifest(MANIFEST), [])
        tools = MANIFEST["aliases"]["dependencies"]["agent-shell"]
        self.assertEqual(tools, ["uv", "yq", "shellcheck", "shfmt", "actionlint", "ast-grep", "glab"])
        for defaults in MANIFEST["defaults"]["dependencies"].values():
            self.assertNotIn("semgrep", defaults)
        self.assertFalse(any("semgrep" in names for names in MANIFEST["aliases"]["dependencies"].values()))
        with tempfile.TemporaryDirectory() as raw:
            app = self.app(Path(raw))
            for name in tools:
                config = MANIFEST["dependencies"][name]
                installer = config["installers"]["default"]
                self.assertEqual(set(installer["urls"]), {"darwin-arm64", "darwin-x64", "linux-arm64", "linux-x64"})
                self.assertEqual(set(installer["sha256"]), set(installer["urls"].values()))
                self.assertEqual(installer["version"], config["minimum_version"])
                self.assertEqual(config["detect_commands"], [name])
                self.assertEqual(config["installers"]["brew"], {"method": "package", "package": name})
                for host in installer["urls"]:
                    calls = []
                    app.install_archive_release = lambda **kwargs: calls.append(kwargs)
                    app.download_url_for_host = lambda config, host=host: config["urls"][host]
                    app.value_for_host = lambda values, *, description, host=host: values[host]
                    app.run_dependency_installer(name, "default", installer)
                    self.assertEqual(calls[0]["binary_path"], installer["binary_paths"][host])
                    self.assertEqual(calls[0]["url"], installer["urls"][host])
                    self.assertEqual(calls[0]["command"], name)
                    self.assertTrue(calls[0]["ignore_detected_command"])
                    self.assertEqual(calls[0]["raw_binary"], name == "shfmt")
            semgrep = MANIFEST["dependencies"]["semgrep"]
            self.assertEqual(semgrep["requires"], ["uv"])
            self.assertEqual(semgrep["installers"]["default"]["package"], "semgrep==1.186.0")
            calls = []
            app.runner.run = lambda command, **kwargs: calls.append(command)
            with patch("shutil.which", return_value="/fixture/uv"):
                app.run_dependency_installer("semgrep", "default", semgrep["installers"]["default"])
            self.assertEqual(calls[0], ["env", f"UV_TOOL_BIN_DIR={app.home / '.local/bin'}", f"UV_TOOL_DIR={app.home / '.local/share/uv/tools'}", "/fixture/uv", "tool", "install", "--force", "--no-progress", "--python", "3.13", "semgrep==1.186.0"])
        for field, value in (("package", "semgrep"), ("python", "latest")):
            invalid = deepcopy(MANIFEST)
            invalid["dependencies"]["semgrep"]["installers"]["default"][field] = value
            self.assertTrue(validate_manifest(invalid))
        invalid = deepcopy(MANIFEST)
        invalid["dependencies"]["semgrep"]["requires"] = []
        self.assertTrue(validate_manifest(invalid))

    def test_pi_dependency_requires_node_24_or_managed_shim(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw)
            cli = home / ".local/lib/node_modules/@earendil-works/pi-coding-agent/dist/bundle/cli.js"
            cli.parent.mkdir(parents=True); cli.write_text("#!/usr/bin/env node\n")
            shim = home / ".local/bin/pi"; shim.parent.mkdir(parents=True)
            shim.symlink_to(cli)  # npm's own link into the managed package
            app = self.app(home)
            def run(command: list[str], **kwargs):
                output = "v26.11.1" if command[0] == "/managed/node" else "v22.19.0" if command[-1] == "--version" and command[0] == "/shell/node" else "1.9.1"
                return subprocess.CompletedProcess(command, 0, stdout=output, stderr="")
            app.runner.run = run
            # Without a node_version pin, any Node >= 24 in the shim qualifies (the pinned case is in test_bootstrap_npm_prefix).
            config = {key: value for key, value in MANIFEST["dependencies"]["pi-coding-agent"].items() if key != "node_version"}
            with patch("shutil.which", side_effect=lambda name: "/shell/node" if name == "node" else "/fake/pi"):
                self.assertFalse(app.is_dependency_present("pi-coding-agent", config))  # the PATH Node is too old
                shim.unlink()
                # The shim's header names its owner: loomatic is ours, the name before the rename no longer is.
                for owner, ours in (("loomatic", True), ("dotfiles", False)):
                    shim.write_text(f'#!/usr/bin/env bash\n# Managed Pi CLI shim by {owner} bootstrap.\nexec /managed/node {cli} "$@"\n')
                    app.invalidate_dependency_probe("pi-coding-agent")
                    self.assertEqual(app.is_dependency_present("pi-coding-agent", config), ours, owner)
                # A shim onto a Pi outside the managed package (an nvm global) is not the managed copy.
                shim.write_text('#!/usr/bin/env bash\n# Managed Pi CLI shim by loomatic bootstrap.\nexec /managed/node /managed/pi "$@"\n')
                app.invalidate_dependency_probe("pi-coding-agent")
                self.assertFalse(app.is_dependency_present("pi-coding-agent", config))


    def test_pi_dependency_is_exactly_the_pin(self) -> None:
        config = {key: value for key, value in MANIFEST["dependencies"]["pi-coding-agent"].items() if key != "node_version"}
        self.assertEqual(config["pinned_version"], "1.9.1")
        self.assertTrue(config["managed_only"])
        self.assertEqual(config["installers"]["default"]["package"], "@earendil-works/pi-coding-agent@1.9.1")
        for reported, managed, exact in (("1.9.1", True, True), ("1.9.1", False, False), ("1.9.0", True, False), ("1.8.0", True, False),
                                         ("1.6.1", True, False), ("1.5.9", True, False), ("1.7.0", True, False)):
            with self.subTest(reported=reported, managed=managed), tempfile.TemporaryDirectory() as raw:
                app = self.app(Path(raw))
                if managed:
                    cli = app.home / ".local/lib/node_modules/@earendil-works/pi-coding-agent/dist/bundle/cli.js"
                    cli.parent.mkdir(parents=True); cli.write_text("#!/usr/bin/env node\n")
                    (app.home / ".local/bin").mkdir(parents=True)
                    # The managed Pi is the Node-pinning shim, not npm's bare link.
                    (app.home / ".local/bin/pi").write_text(
                        f'#!/usr/bin/env bash\n# Managed Pi CLI shim by loomatic bootstrap.\nexec /shell/node {cli} "$@"\n')
                app.runner.run = lambda command, **kwargs: subprocess.CompletedProcess(
                    command, 0, stdout="v24.11.0" if command[-1] == "--version" and command[0] == "/shell/node" else f"{reported}\n", stderr="")
                # The Homebrew formula's pi at the same version never satisfies the pin.
                with patch("shutil.which", side_effect=lambda name: "/shell/node" if name == "node" else "/opt/homebrew/bin/pi"):
                    self.assertEqual(app.is_dependency_present("pi-coding-agent", config), exact)


SAFE_RUN = REPO / "pi/bin/safe-run"
# The stores safe-run masks: (path under HOME, created as a directory). Names only; the test home holds empty stand-ins.
SAFE_RUN_SECRETS = (
    (".ssh", True), (".gnupg", True), ("Library/Keychains", True), (".aws", True), (".netrc", False),
    (".config/gh", True), (".config/glab-cli", True), (".config/zsh/secrets.zsh", False), (".kube", True),
    (".azure", True), (".docker/config.json", False), (".pi/agent/auth.json", False), (".codex/auth.json", False),
    (".claude/.credentials.json", False), (".claude.json", False),
)


class SafeRunTests(unittest.TestCase):
    """pi/bin/safe-run: the private TMPDIR and the masked secret stores, through --dry-run (no sandbox runs)."""

    def setUp(self) -> None:
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name).resolve()
        self.home = self.root / "home"
        for name, is_dir in SAFE_RUN_SECRETS:
            target = self.home / name
            if is_dir:
                target.mkdir(parents=True)
            else:
                target.parent.mkdir(parents=True, exist_ok=True)
                target.touch()
        (self.root / "tmp").mkdir()
        self.bin = self.root / "bin"
        self.bin.mkdir()

    def dry_run(self, *options: str, system: str | None = None) -> list[str]:
        path = os.environ.get("PATH", "")
        if system:  # a fake uname picks the backend; --dry-run never starts it
            (self.bin / "uname").write_text(f"#!/bin/sh\necho {system}\n")
            (self.bin / "uname").chmod(0o755)
            path = f"{self.bin}:{path}"
        env = {"PATH": path, "HOME": str(self.home), "TMPDIR": f"{self.root / 'tmp'}/"}
        result = subprocess.run(["bash", str(SAFE_RUN), "--dry-run", *options, "--", "true"], env=env,
                                capture_output=True, text=True, check=True, cwd=self.root)
        self.assertEqual(list((self.root / "tmp").iterdir()), [], "the private directory is removed after the run")
        return shlex.split(result.stdout)

    def private_dir(self, argv: list[str]) -> str:
        values = [word.removeprefix("TMPDIR=") for word in argv if word.startswith("TMPDIR=")]
        self.assertEqual(len(values), 1, argv)
        self.assertRegex(values[0], rf"^{self.root / 'tmp'}/saferun\.[A-Za-z0-9]{{6}}$")
        return values[0]

    def test_seatbelt_profile_sets_tmpdir_and_masks_the_stores(self) -> None:
        argv = self.dry_run("--temp-home", system="Darwin")
        self.assertEqual(argv[:2], ["sandbox-exec", "-p"])
        profile, command = argv[2], argv[3:]
        private = self.private_dir(argv)
        self.assertEqual(command, ["env", f"TMPDIR={private}", f"HOME={private}/home", "true"])
        self.assertIn(f'(subpath "{private}")', profile)
        self.assertIn('(subpath "/private/tmp")(subpath "/tmp")', profile)  # the shared /tmp, as the header says
        for name, _ in SAFE_RUN_SECRETS:
            target = self.home / name
            self.assertIn(f'(deny file-read* (subpath "{target}"))(deny file-write* (subpath "{target}"))', profile)
        trusted = self.dry_run("--trust-home", system="Darwin")
        self.assertNotIn("deny file-read*", trusted[2])
        self.assertEqual(trusted[3:], ["env", f"TMPDIR={self.private_dir(trusted)}", "true"])

    def test_bwrap_arguments_set_tmpdir_and_mask_the_stores(self) -> None:
        argv = self.dry_run(system="Linux")
        self.assertEqual(argv[0], "bwrap")
        private = self.private_dir(argv)
        self.assertEqual(argv[-3:], ["env", f"TMPDIR={private}", "true"])
        joined = shlex.join(argv)
        self.assertIn(shlex.join(["--tmpfs", "/tmp", "--bind", private, private]), joined)
        for name, is_dir in SAFE_RUN_SECRETS:
            target = str(self.home / name)
            mask = ["--tmpfs", target] if is_dir else ["--ro-bind", "/dev/null", target]
            self.assertIn(shlex.join(mask), joined)
        self.assertNotIn(str(self.home), shlex.join(self.dry_run("--trust-home", system="Linux")))

    def test_help_names_what_is_writable_and_masked(self) -> None:
        text = subprocess.run(["bash", str(SAFE_RUN), "--help"], capture_output=True, text=True, check=True).stdout
        for phrase in ("TMPDIR", "SHARED system /tmp", "private, empty tmpfs", "--trust-home", "not a confidentiality"):
            self.assertIn(phrase, text)
        words = text.replace("#", " ").split()
        for name, _ in SAFE_RUN_SECRETS:
            self.assertIn(name, words)

    @unittest.skipUnless(shutil.which("sandbox-exec"), "macOS Seatbelt only")
    def test_seatbelt_run_writes_tmpdir_and_cannot_read_a_masked_file(self) -> None:
        env = {"PATH": os.environ.get("PATH", ""), "HOME": str(self.home), "TMPDIR": str(self.root / "tmp")}
        script = 'touch "$TMPDIR/x" && echo tmp-ok; cat "$HOME/.claude.json" 2>/dev/null || echo masked'
        result = subprocess.run(["bash", str(SAFE_RUN), "--", "sh", "-c", script], env=env, capture_output=True,
                                text=True, cwd=self.root)
        if "sandbox_apply" in result.stderr:
            self.skipTest("already inside a sandbox that forbids nesting")
        self.assertEqual(result.stdout.split(), ["tmp-ok", "masked"], result.stderr)

    def test_a_safe_run_masks_the_secrets_and_has_no_network(self) -> None:
        """D9 smoke test: a real safe-run (Seatbelt, or bubblewrap on Linux) cannot read a secret store under HOME nor
        connect to a listener on this machine's loopback, which the same command reaches outside it and with
        --network. Hermetic: a fixture secret and a local listener, nothing leaves the machine."""
        if not (shutil.which("sandbox-exec") if sys.platform == "darwin" else shutil.which("bwrap")):
            self.skipTest("no sandbox backend here (sandbox-exec on macOS, bwrap on Linux)")
        (self.home / ".config/zsh/secrets.zsh").write_text("export FIXTURE_TOKEN=fixture-secret-value\n")
        listener = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        self.addCleanup(listener.close)
        listener.bind(("127.0.0.1", 0))
        listener.listen(8)
        port = listener.getsockname()[1]
        probe = (f"import socket\ntry:\n    socket.create_connection(('127.0.0.1', {port}), 2).close()\n"
                 "    print('net-ok')\nexcept OSError:\n    print('no-network')\n")
        script = f'cat "$HOME/.config/zsh/secrets.zsh" 2>/dev/null || echo masked; {shlex.quote(sys.executable)} -c {shlex.quote(probe)}'
        env = {"PATH": os.environ.get("PATH", ""), "HOME": str(self.home), "TMPDIR": str(self.root / "tmp")}

        def run(*options: str) -> list[str]:
            result = subprocess.run(["bash", str(SAFE_RUN), *options, "--", "sh", "-c", script], env=env,
                                    capture_output=True, text=True, cwd=self.root, timeout=60)
            if "sandbox_apply" in result.stderr or "bwrap:" in result.stderr:
                self.skipTest(f"the sandbox cannot start here: {result.stderr.strip()[:200]}")
            return result.stdout.split()

        outside = subprocess.run(["sh", "-c", script], env=env, capture_output=True, text=True, timeout=60).stdout
        self.assertEqual(outside.split(), ["export", "FIXTURE_TOKEN=fixture-secret-value", "net-ok"])
        self.assertEqual(run(), ["masked", "no-network"])
        self.assertEqual(run("--network"), ["masked", "net-ok"])

    def test_seatbelt_masks_symlinked_secret_dirs_and_files(self) -> None:
        """carbon-b F9: Seatbelt evaluates denies against kernel-resolved real paths, so symlinked secret dirs and
        files under $HOME must have their resolved targets denied in the Seatbelt profile."""
        vault = self.root / "vault"
        real_ssh = vault / "real-ssh"
        real_ssh.mkdir(parents=True)
        (real_ssh / "id_ed25519").write_text("SECRET-SSH-KEY\n")
        real_netrc = vault / "real-netrc"
        real_netrc.write_text("machine example.invalid login u password SECRET\n")
        shutil.rmtree(self.home / ".ssh")
        (self.home / ".ssh").symlink_to(real_ssh, target_is_directory=True)
        (self.home / ".netrc").unlink()
        (self.home / ".netrc").symlink_to(real_netrc)

        argv = self.dry_run(system="Darwin")
        self.assertEqual(argv[:2], ["sandbox-exec", "-p"])
        profile = argv[2]
        for label, resolved in (("symlinked .ssh dir", real_ssh), ("symlinked .netrc file", real_netrc)):
            with self.subTest(target=label):
                escaped = re.escape(str(resolved))
                self.assertRegex(profile, rf'\(deny file-read\* \((?:subpath|literal) "{escaped}"\)\)')
                self.assertRegex(profile, rf'\(deny file-write\* \((?:subpath|literal) "{escaped}"\)\)')

    def test_masks_antigravity_vast_colab_and_hf_stores(self) -> None:
        """carbon-b F9: safe-run must mask Antigravity, Vast, Colab and HuggingFace credential stores
        on both Darwin (Seatbelt) and Linux (bwrap), whether at directory or credential-file granularity."""
        extra_files = (
            ".gemini/oauth_creds.json",
            ".gemini/google_accounts.json",
            ".config/vastai/vast_api_key",
            ".config/colab-cli/token.json",
            ".cache/huggingface/token",
        )
        for rel in extra_files:
            path = self.home / rel
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text("secret-fixture\n")

        darwin_profile = self.dry_run(system="Darwin")[2]
        linux_argv = self.dry_run(system="Linux")
        linux_tmpfs = {linux_argv[i + 1] for i in range(len(linux_argv) - 1) if linux_argv[i] == "--tmpfs"}
        linux_devnull = {linux_argv[i + 2] for i in range(len(linux_argv) - 2)
                         if linux_argv[i] == "--ro-bind" and linux_argv[i + 1] == "/dev/null"}
        for rel in extra_files:
            target = self.home / rel
            # Either the secret file itself or a parent directory under $HOME must be masked.
            ancestors: list[Path] = []
            cur = target
            while cur != self.home:
                ancestors.append(cur)
                cur = cur.parent
            with self.subTest(backend="Darwin", secret=rel):
                read_denied = any(
                    re.search(rf'\(deny file-read\* \((?:subpath|literal) "{re.escape(str(p))}"\)\)', darwin_profile)
                    for p in ancestors
                )
                write_denied = any(
                    re.search(rf'\(deny file-write\* \((?:subpath|literal) "{re.escape(str(p))}"\)\)', darwin_profile)
                    for p in ancestors
                )
                self.assertTrue(read_denied and write_denied, f"Seatbelt profile did not mask {rel}")
            with self.subTest(backend="Linux", secret=rel):
                file_masked = str(target) in linux_devnull
                dir_masked = any(str(p) in linux_tmpfs for p in ancestors[1:])
                self.assertTrue(file_masked or dir_masked, f"bwrap args did not mask {rel}")

    @unittest.skipUnless(shutil.which("sandbox-exec"), "macOS Seatbelt only")
    def test_seatbelt_run_cannot_read_symlinked_secret_stores(self) -> None:
        """carbon-b F9 (live macOS Seatbelt): symlinked ~/.ssh and ~/.netrc must be unreadable inside safe-run."""
        vault = self.root / "live-vault"
        real_ssh = vault / "real-ssh"
        real_ssh.mkdir(parents=True)
        (real_ssh / "id_ed25519").write_text("SECRET-SSH-KEY\n")
        real_netrc = vault / "real-netrc"
        real_netrc.write_text("SECRET-NETRC\n")
        shutil.rmtree(self.home / ".ssh")
        (self.home / ".ssh").symlink_to(real_ssh, target_is_directory=True)
        (self.home / ".netrc").unlink()
        (self.home / ".netrc").symlink_to(real_netrc)
        env = {"PATH": os.environ.get("PATH", ""), "HOME": str(self.home), "TMPDIR": str(self.root / "tmp")}
        script = (
            'cat "$HOME/.ssh/id_ed25519" 2>/dev/null || echo ssh-link-masked; '
            'cat "$HOME/.netrc" 2>/dev/null || echo netrc-link-masked; '
            f'cat {shlex.quote(str(real_ssh / "id_ed25519"))} 2>/dev/null || echo ssh-target-masked; '
            f'cat {shlex.quote(str(real_netrc))} 2>/dev/null || echo netrc-target-masked'
        )
        result = subprocess.run(["bash", str(SAFE_RUN), "--", "sh", "-c", script], env=env, capture_output=True,
                                text=True, cwd=self.root)
        if "sandbox_apply" in result.stderr:
            self.skipTest("already inside a sandbox that forbids nesting")
        self.assertEqual(
            result.stdout.split(),
            ["ssh-link-masked", "netrc-link-masked", "ssh-target-masked", "netrc-target-masked"],
            result.stderr,
        )

if __name__ == "__main__":
    unittest.main()
