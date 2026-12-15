#!/usr/bin/env python3
"""Hermetic Claude baseline, preservation, installation and failure regressions."""
from __future__ import annotations

import contextlib
import hashlib
import io
import json
import os
import sys
import shutil
import tempfile
import tomllib
import unittest
from collections.abc import Iterator
from pathlib import Path
from types import SimpleNamespace
from typing import Any
from unittest.mock import patch

sys.dont_write_bytecode = True  # importing the runtime check below must not write into scripts/

import check_claude_runtime
import claude_config
import retired_paths
import skill_selection
from bootstrap import BootstrapApp, BootstrapError
from gate_python import system_path
from harness_config import HOOK_PYTHON

REPO = Path(__file__).resolve().parents[1]
MANIFEST = tomllib.loads((REPO / "config/bootstrap.toml").read_text())
TOOLBELT = [*MANIFEST["aliases"]["dependencies"]["agent-search"], *MANIFEST["aliases"]["dependencies"]["agent-shell"],
            *MANIFEST["aliases"]["dependencies"]["agent-checks"]]
BASELINE = claude_config.read_settings(REPO / "claude/.claude/settings.json")
# The never-used Claude Code tools the baseline removes from every session's context, and the skills left
# without their tool (RemoteTrigger backs /schedule, per the tools reference).
LEAN_TOOLS_DENY = ["RemoteTrigger", "ShareOnboardingGuide", "PublishPlugin", "DesignSync", "PushNotification"]
LEAN_TOOLS_OFF_SKILLS = ["schedule"]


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


class ClaudeBootstrapTests(unittest.TestCase):
    def setUp(self) -> None:
        environment = patch.dict(os.environ, {"CLAUDE_CONFIG_DIR": ""})
        environment.start()
        self.addCleanup(environment.stop)

    def app(self, home: Path, *, dry_run: bool = False) -> BootstrapApp:
        return BootstrapApp(repo_root=REPO, home=home, manifest=MANIFEST, dry_run=dry_run)

    def install(self, app: BootstrapApp, *, skip: bool = True) -> None:
        with contextlib.redirect_stdout(io.StringIO()):
            app.apply_install(components=["claude"], dependencies=[], skip_dependency_install=skip, deps_only=False)

    def test_selected_skills_list_every_source_file(self) -> None:
        """A script a selected skill names is installed too; agents/ is Codex metadata. The
        selection is shared by every harness (skills/selection.toml), the optional skills included."""
        selection = skill_selection.load(REPO)
        for name, files in ((name, selection.files(name)) for name in selection.every()):
            root = REPO / "skills" / name
            sources = {path.relative_to(root).as_posix() for path in root.rglob("*")
                       if path.is_file() and not {"__pycache__", "agents"} & set(path.relative_to(root).parts)
                       and path.name != ".DS_Store"}
            with self.subTest(skill=name):
                self.assertEqual(set(files), sources)

    def test_native_contract_and_exact_whitelist(self) -> None:
        self.assertEqual(BASELINE["model"], "opus")
        # A starting effort a lane's --effort changes, and a cap; no CLAUDE_CODE_EFFORT_LEVEL, which outranks --effort.
        self.assertEqual(BASELINE["effortLevel"], "high")
        self.assertNotIn("CLAUDE_CODE_EFFORT_LEVEL", BASELINE["env"])
        self.assertEqual(BASELINE["maxEffortLevel"], "high")
        self.assertEqual(BASELINE["forceLoginMethod"], "claudeai")
        self.assertEqual(BASELINE["permissions"], {
            "defaultMode": "bypassPermissions", "allow": ["Bash(gh pr merge *)"], "deny": ["Agent", *LEAN_TOOLS_DENY]
        })
        self.assertEqual(BASELINE["fallbackModel"], [])
        self.assertFalse(BASELINE["fastMode"])
        self.assertFalse(BASELINE["autoMemoryEnabled"])
        # Commits and PRs carry only the user's identity: no co-author or PR footer.
        self.assertIs(BASELINE["attribution"], False)
        self.assertEqual(BASELINE["env"]["ANTHROPIC_API_KEY"], "")
        self.assertEqual(BASELINE["env"]["ANTHROPIC_AUTH_TOKEN"], "")
        # No feedback survey and no built-in Explore/Plan agents (the root contract forbids native subagents).
        self.assertEqual(BASELINE["env"]["CLAUDE_CODE_DISABLE_FEEDBACK_SURVEY"], "1")
        self.assertEqual(BASELINE["env"]["CLAUDE_CODE_DISABLE_EXPLORE_PLAN_AGENTS"], "1")
        # Bundled skills stay typable as /name: skillOverrides hides them from the model, the kill switch would
        # remove /loop, /simplify, /code-review and the like (docs/claude-code.md).
        self.assertNotIn("disableBundledSkills", BASELINE)
        self.assertEqual(BASELINE["pluginConfigs"]["cc-plugin-agents-md@builtin"]["options"]["instructionFiles"], "claude-md-and-agents-md")
        for platform in ("darwin", "linux", "default"):
            self.assertIn("claude", MANIFEST["defaults"]["components"][platform])
        pairs = claude_config.source_files(REPO, Path("/temporary/home"))
        self.assertTrue(all(source.is_file() for source, _ in pairs))
        self.assertTrue(all(target.is_relative_to("/temporary/home/.claude") for _, target in pairs))
        self.assertFalse(any("engram" in str(target) for _, target in pairs))
        self.assertEqual(len(pairs), len({target for _, target in pairs}))
        # The shared method skills of skills/selection.toml; discord only where its component is installed.
        self.assertEqual({target.relative_to("/temporary/home/.claude/skills").parts[0] for _, target in pairs
                          if target.is_relative_to("/temporary/home/.claude/skills")},
                         set(skill_selection.load(REPO).skills))
        self.assertTrue(all(source.is_relative_to(REPO / "skills") for source, _ in pairs if "/skills/" in str(source)))
        for source, _ in pairs:
            if "/skills/" in str(source) and source.suffix == ".md":
                text = source.read_text()
                for directive in ("Default Sol/high", "Astra/high", "agent:council", "subagent.skills", "ROUTING.md"):
                    self.assertNotIn(directive, text, f"Non-native Claude routing in {source}")
        self.assertFalse(any("/agents/" in str(target) for _, target in pairs))
        self.assertFalse((REPO / "claude/.claude/agents").exists())

    def test_discord_skill_follows_the_discord_component(self) -> None:
        """The optional discord skill comes with the discord component (selected in the run, or installed before) and
        goes, as an exact copy, once the component is no longer installed; an edited copy stays."""
        source = (REPO / "skills/discord/SKILL.md").read_bytes()
        for edited in (False, True):
            with self.subTest(edited=edited), tempfile.TemporaryDirectory() as raw:
                home = Path(raw).resolve()
                skill = home / ".claude/skills/discord/SKILL.md"
                self.install(self.app(home))
                self.assertFalse(skill.parent.exists(), "discord skill without the discord component")
                with contextlib.redirect_stdout(io.StringIO()):
                    self.app(home).apply_install(components=["claude", "discord"], dependencies=[],
                                                 skip_dependency_install=True, deps_only=False)
                self.assertEqual(skill.read_bytes(), source)
                self.install(self.app(home))  # installed before: its marker keeps the skill
                self.assertEqual(skill.read_bytes(), source)
                if edited:
                    skill.write_bytes(source + b"local note\n")
                (home / ".local/state/loomatic/discord.installed").unlink()
                (home / ".local/state/loomatic/installed.json").unlink()
                app = self.app(home)
                self.install(app)
                self.assertEqual(skill.exists(), edited)
                self.assertEqual((app.backup_dir / ".claude/skills/discord/SKILL.md").is_file(), not edited)
                self.assertTrue((home / ".claude/skills/implementation/SKILL.md").is_file())

    def test_fresh_repeat_and_local_preservation(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            root = home / ".claude"
            root.mkdir()
            custom = {"theme": "dark", "hooks": {"Stop": [{"hooks": [{"type": "command", "command": "local-notify"}]}]},
                      "env": {"LOCAL_ONLY": "yes", "ANTHROPIC_API_KEY": "opaque-fixture"},
                      "permissions": {"defaultMode": "acceptEdits", "allow": ["Bash(git status *)"], "deny": ["Read(secret)"]},
                      "pluginConfigs": {"local@local": {"options": {"local": True}}, "cc-plugin-agents-md@builtin": {"options": {"other": True}}},
                      "enabledPlugins": {"local@local": True}, "modelSettings": {"local-model": {"effortLevel": "medium"}},
                      "model": "sonnet", "fallbackModel": ["haiku"]}
            settings = root / "settings.json"
            settings.write_text(json.dumps(custom))
            protected = {".claude.json": b"opaque trust fixture", ".claude/.credentials.json": b"opaque auth fixture",
                         ".claude/projects/project/memory/MEMORY.md": b"local memory",
                         ".claude/projects/project/session.jsonl": b"local session",
                         ".claude/hooks/herdr-agent-state.sh": b"local hook",
                         ".claude/skills/custom/SKILL.md": b"local skill",
                         ".claude/skills/browser-debug/local-note": b"local addition",
                         ".claude/agents/custom.md": b"local agent", ".claude/settings.local.json": b"local settings"}
            for name, body in protected.items():
                path = home / name
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_bytes(body)
            self.install(self.app(home))
            first = claude_config.read_settings(settings)
            lane_hook = claude_config.lane_guard_hooks(home, "claude")["PreToolUse"]
            notify = claude_config.notify_hooks(home)
            self.assertEqual(first, {**claude_config.merge_settings(custom, BASELINE),
                                     "hooks": {"Stop": custom["hooks"]["Stop"],
                                               "PreToolUse": [lane_hook, notify["PreToolUse"],
                                                              claude_config.foreground_advice_hooks(home)["PreToolUse"]],
                                               "Notification": [notify["Notification"]]}})
            # Local hooks stay; the managed groups are the lane authority guard on Bash and the root notifier's two.
            self.assertEqual(notify["PreToolUse"]["matcher"], "^AskUserQuestion$")
            self.assertEqual(notify["Notification"]["matcher"], "permission_prompt")
            self.assertIn(f"'{home}/.local/lib/mux/mux_notify.py' hook claude",
                          notify["PreToolUse"]["hooks"][0]["command"])
            self.assertEqual(first["hooks"]["Stop"][:1], custom["hooks"]["Stop"])
            self.assertEqual(lane_hook["matcher"], "^Bash$")
            self.assertIn(f"'{home}/.local/lib/mux/lane_authority.py' claude", lane_hook["hooks"][0]["command"])
            self.assertEqual(first["permissions"]["allow"], custom["permissions"]["allow"] + ["Bash(gh pr merge *)"])
            self.assertEqual(first["permissions"]["deny"], custom["permissions"]["deny"] + BASELINE["permissions"]["deny"])
            self.assertEqual(first["env"]["LOCAL_ONLY"], "yes")
            self.assertEqual(first["env"]["ANTHROPIC_API_KEY"], "")
            self.assertEqual(first["pluginConfigs"]["local@local"], custom["pluginConfigs"]["local@local"])
            self.assertTrue(first["pluginConfigs"]["cc-plugin-agents-md@builtin"]["options"]["other"])
            self.assertEqual(settings.stat().st_mode & 0o777, 0o600)
            before = {path: (path.read_bytes(), path.stat().st_mtime_ns) for path in claude_config.paths(REPO, home)}
            self.install(self.app(home))
            self.assertEqual(before, {path: (path.read_bytes(), path.stat().st_mtime_ns) for path in before})
            self.assertEqual(claude_config.plan(REPO, home), [])
            for name, body in protected.items():
                self.assertEqual((home / name).read_bytes(), body)
            # browser-debug is optional (its component is not installed here): only the local file stays.
            self.assertFalse((root / "skills/browser-debug/SKILL.md").exists())
            checks = root / "skills/implementation/scripts/focused_checks.py"
            self.assertEqual(checks.read_bytes(), (REPO / "skills/implementation/scripts/focused_checks.py").read_bytes())
            forge = root / "skills/forge-pr-workflow/scripts/forge_task.py"
            self.assertEqual(forge.read_bytes(), (REPO / "skills/forge-pr-workflow/scripts/forge_task.py").read_bytes())
            self.assertEqual(forge.stat().st_mode & 0o777, 0o755)
            self.assertFalse((home / ".pi").exists())
            # Under ~/.local the install writes only its record, beside its backups, and the link to
            # the interpreter its hooks run on (HOOK_PYTHON).
            backups = home / ".local/state/loomatic/backups"
            self.assertEqual(sorted(str(path.relative_to(home)) for path in (home / ".local").rglob("*")
                                    if (path.is_file() or path.is_symlink()) and not path.is_relative_to(backups)),
                             sorted([HOOK_PYTHON, ".local/state/loomatic/installed.json"]))
            self.assertTrue(os.path.samefile(home / HOOK_PYTHON, sys.executable))

    def test_retired_settings_drop_only_formerly_managed_values(self) -> None:
        retired = claude_config.RetiredSettings(
            keys=((("env", "OLD_FLAG"), ("1",)), (("oldMode",), (True,)), (("oldPlugin", "options", "on"), (True,)),
                  (("changedKey",), ("former",)), (("typed",), (True,))),
            allow=frozenset({"Bash(old *)"}), deny=frozenset({"Read(old)"}))
        current = {"env": {"OLD_FLAG": "1", "LOCAL_ONLY": "yes"}, "oldMode": True,
                   "oldPlugin": {"options": {"on": True}}, "changedKey": "mine", "typed": 1,
                   "permissions": {"allow": ["Bash(old *)", "Bash(git status *)"], "deny": ["Read(old)", "Read(secret)"]}}
        merged = claude_config.merge_settings(current, BASELINE, retired)
        # Exact former values go, and an object the removal empties goes with them.
        self.assertNotIn("OLD_FLAG", merged["env"])
        self.assertNotIn("oldMode", merged)
        self.assertNotIn("oldPlugin", merged)
        # A changed value (or 1 where true was managed) and every unrelated key or rule stay.
        self.assertEqual(merged["changedKey"], "mine")
        self.assertEqual(merged["typed"], 1)
        self.assertEqual(merged["env"]["LOCAL_ONLY"], "yes")
        self.assertEqual(merged["permissions"]["allow"], ["Bash(git status *)", "Bash(gh pr merge *)"])
        self.assertEqual(merged["permissions"]["deny"], ["Read(secret)", *BASELINE["permissions"]["deny"]])
        self.assertEqual(merged, claude_config.merge_settings(merged, BASELINE, retired))
        self.assertEqual(claude_config.merge_settings(current, BASELINE),
                         claude_config.merge_settings(current, BASELINE, claude_config.RetiredSettings()))
        # Nothing may be both managed and retired.
        for clash in (claude_config.RetiredSettings(keys=((("model",), ("opus",)),)),
                      claude_config.RetiredSettings(deny=frozenset({"Agent"}))):
            with self.assertRaisesRegex(ValueError, "both managed and retired"):
                claude_config.merge_settings(current, BASELINE, clash)

    def test_retired_settings_file_shape_and_sync(self) -> None:
        declared = claude_config.retired_settings(REPO / claude_config.RETIRED_SETTINGS)
        claude_config.merge_settings({}, BASELINE, declared)  # the declared list never clashes with the baseline
        with tempfile.TemporaryDirectory() as raw:
            data = Path(raw) / "retired.toml"
            data.write_text('allow = ["Bash(old *)"]\ndeny = []\n[[keys]]\npath = ["env", "OLD"]\nvalues = ["1", "2"]\n')
            self.assertEqual(claude_config.retired_settings(data), claude_config.RetiredSettings(
                keys=((("env", "OLD"), ("1", "2")),), allow=frozenset({"Bash(old *)"})))
            for bad in ('keys = []\nallow = []\n', 'keys = [{path = [], values = ["1"]}]\nallow = []\ndeny = []\n',
                        'keys = [{path = ["x"], values = []}]\nallow = []\ndeny = []\n',
                        'keys = [1]\nallow = []\ndeny = []\n', 'keys = []\nallow = [1]\ndeny = []\n'):
                data.write_text(bad)
                with self.assertRaises(ValueError):
                    claude_config.retired_settings(data)
            # Through a real sync: the former value goes, the changed one stays, the rest is untouched.
            home = Path(raw, "home").resolve()
            (home / ".claude").mkdir(parents=True)
            settings = home / ".claude/settings.json"
            settings.write_text(json.dumps({"env": {"OLD": "2", "KEEP": "x"}, "permissions": {"allow": ["Bash(old *)"]}}))
            fixture = claude_config.RetiredSettings(keys=((("env", "OLD"), ("1", "2")),),
                                                    allow=frozenset({"Bash(old *)"}))
            with patch.object(claude_config, "retired_settings", return_value=fixture):
                self.install(self.app(home))
                installed = claude_config.read_settings(settings)
                self.assertNotIn("OLD", installed["env"])
                self.assertEqual(installed["env"]["KEEP"], "x")
                self.assertEqual(installed["permissions"]["allow"], ["Bash(gh pr merge *)"])
                installed["env"]["OLD"] = "3"
                settings.write_text(json.dumps(installed))
                self.install(self.app(home))
                self.assertEqual(claude_config.read_settings(settings)["env"]["OLD"], "3")

    def test_retires_exact_renamed_skill_and_preserves_modified(self) -> None:
        old = b"former managed skill\n"
        for modified in (False, True):
            with self.subTest(modified=modified), tempfile.TemporaryDirectory() as raw:
                home = Path(raw).resolve()
                skill = home / ".claude/skills/github-pr-workflow"
                skill.mkdir(parents=True)
                (skill / "SKILL.md").write_bytes(old)
                if modified:
                    (skill / "notes.md").write_text("local addition")
                retired = {"claude": {"~/.claude/skills/github-pr-workflow": {"SKILL.md": hashlib.sha256(old).hexdigest()}}}
                app = self.app(home)
                with patch.object(retired_paths, "load", return_value=retired):
                    self.install(app)
                self.assertEqual(skill.exists(), modified)
                self.assertTrue((home / ".claude/skills/forge-pr-workflow/SKILL.md").is_file())
                self.assertEqual((app.backup_dir / ".claude/skills/github-pr-workflow/SKILL.md").is_file(), not modified)

    def test_dry_run_and_invalid_settings_write_nothing(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw) / "home"
            self.install(self.app(home, dry_run=True))
            self.assertFalse(home.exists())
            root = home / ".claude"
            root.mkdir(parents=True)
            for body in ('{broken secret fixture', '[]', '{"permissions":[]}', '{"permissions":{"allow":[false]}}', '{"env": {"LOCAL": false}}',
                         '{"pluginConfigs":{"cc-plugin-agents-md@builtin":42}}', '{"apiKeyHelper":"local-command"}'):
                with self.subTest(body=body):
                    (root / "settings.json").write_text(body)
                    with self.assertRaises(BootstrapError) as caught:
                        self.install(self.app(home))
                    self.assertNotIn("secret fixture", str(caught.exception))
                    self.assertEqual((root / "settings.json").read_text(), body)
                    self.assertFalse((root / "CLAUDE.md").exists())
                    self.assertFalse((root / "agents").exists())

    def test_refuses_symlink_targets_and_ancestors_without_writes(self) -> None:
        for relative in (".claude", ".claude/settings.json", ".claude/skills", ".claude/skills/review/SKILL.md"):
            with self.subTest(relative=relative), tempfile.TemporaryDirectory() as raw:
                home = Path(raw) / "home"
                home.mkdir()
                outside = Path(raw) / "outside"
                outside.mkdir()
                (outside / "sentinel").write_text("untouched")
                target = home / relative
                target.parent.mkdir(parents=True, exist_ok=True)
                destination = outside if relative in {".claude", ".claude/skills"} else outside / "missing"
                target.symlink_to(destination)
                with self.assertRaises(BootstrapError):
                    self.install(self.app(home))
                self.assertTrue(target.is_symlink())
                self.assertEqual(list(outside.iterdir()), [outside / "sentinel"])
                self.assertEqual((outside / "sentinel").read_text(), "untouched")

    def test_external_config_dir_is_not_silently_ignored(self) -> None:
        with tempfile.TemporaryDirectory() as raw, patch.dict(os.environ, {"CLAUDE_CONFIG_DIR": raw + "/other"}):
            home = Path(raw) / "home"
            with self.assertRaises(BootstrapError):
                self.install(self.app(home))
            self.assertFalse(home.exists())

    def test_managed_settings_are_never_absent_while_replaced(self) -> None:
        """The backup of a managed file is a copy and the file is replaced by one rename."""
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            settings = home / ".claude/settings.json"
            settings.parent.mkdir()
            settings.write_text('{"theme":"local"}')
            settings.chmod(0o640)
            app = self.app(home)
            with watch_replacement(settings) as (present, moved):
                self.install(app)
            self.assertEqual((present, moved), ([True], []))
            self.assertEqual(json.loads(settings.read_text())["theme"], "local")
            backup = app.backup_dir / ".claude/settings.json"
            self.assertEqual(backup.read_text(), '{"theme":"local"}')
            self.assertEqual(backup.stat().st_mode & 0o777, 0o640)

    def test_failed_later_phase_restores_config_and_keeps_runtime(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            root = home / ".claude"
            root.mkdir()
            (root / "CLAUDE.md").write_text("local instructions")
            (root / "settings.json").write_text('{"theme":"local"}')
            (root / "runtime-state").write_text("opaque runtime fixture")
            # An exact retired skill is moved to the backup, so rollback must bring it back.
            (root / "skills/github-pr-workflow").mkdir(parents=True)
            (root / "skills/github-pr-workflow/SKILL.md").write_bytes(b"old")
            retired = {"claude": {"~/.claude/skills/github-pr-workflow": {"SKILL.md": hashlib.sha256(b"old").hexdigest()}}}
            before = {str(path.relative_to(home)): path.read_bytes() for path in home.rglob("*") if path.is_file()}
            app = self.app(home)
            with patch.object(retired_paths, "load", return_value=retired), \
                    patch.object(app, "ensure_local_templates", side_effect=OSError("injected failure")):
                with self.assertRaises(OSError):
                    self.install(app)
            after = {str(path.relative_to(home)): path.read_bytes() for path in home.rglob("*") if path.is_file()}
            self.assertEqual(after, before)
            self.assertFalse(list(home.glob(".bootstrap-config-journal-*")))
            self.assertFalse(app.backup_dir.exists())

    def test_component_selects_cli_worktrunk_and_toolbelt_only_without_skip(self) -> None:
        for skip in (True, False):
            with self.subTest(skip=skip), tempfile.TemporaryDirectory() as raw:
                app = self.app(Path(raw))
                with patch.object(app, "install_dependency") as install:
                    self.install(app, skip=skip)
                self.assertEqual([call.args[0] for call in install.call_args_list], [] if skip else ["claude-code", "worktrunk", *TOOLBELT])

    def test_same_pinned_artifact_on_macos_and_linux(self) -> None:
        config = MANIFEST["dependencies"]["claude-code"]
        default = config["installers"]["default"]
        self.assertEqual(config["pinned_version"], "2.1.341")
        with tempfile.TemporaryDirectory() as raw:
            app = self.app(Path(raw).resolve())
            for platform, available in (("darwin", ["brew"]), ("linux", ["apt-get", "brew"])):
                app.platform.key = platform
                with patch.object(app.platform, "available_installers", return_value=available):
                    self.assertEqual(app.select_dependency_installer(config)[0], "default")
            for platform, machine, asset in (("darwin", "arm64", "darwin-arm64"), ("darwin", "x86_64", "darwin-x64"),
                                             ("linux", "x86_64", "linux-x64"), ("linux", "aarch64", "linux-arm64")):
                app.platform.key = platform
                with self.subTest(platform=platform, machine=machine), patch(
                        "os.uname", return_value=SimpleNamespace(machine=machine)):
                    url = app.download_url_for_host(default)
                    self.assertEqual(url, f"https://downloads.claude.ai/claude-code-releases/2.1.341/{asset}/claude")
                    self.assertEqual(len(app.manifest_digest_for_url(url)), 64)
            app.platform.key = "darwin"
            binary = b"#!/bin/sh\necho '2.1.341 (Claude Code)'\n"
            with patch("shutil.which", return_value=None), patch(
                    "os.uname", return_value=SimpleNamespace(machine="arm64")), patch(
                    "bootstrap_downloads.fetch", return_value=binary) as fetch, contextlib.redirect_stdout(io.StringIO()):
                app.install_dependency("claude-code")
            url = default["urls"]["darwin-arm64"]
            fetch.assert_called_once_with(url, sha256=default["sha256"][url])
            installed = app.home / ".local/share/claude-code/2.1.341/claude"
            self.assertEqual(installed.read_bytes(), binary)
            self.assertEqual(installed.stat().st_mode & 0o777, 0o755)
            self.assertEqual((app.home / ".local/bin/claude").resolve(), installed)

    def test_other_versions_are_replaced_and_the_cask_is_left_shadowed(self) -> None:
        # managed_only: the cask at the exact pin is not the managed copy either.
        for found, replaced in (("2.1.341", True), ("2.1.326", True), ("2.1.400", True)):
            with self.subTest(found=found), tempfile.TemporaryDirectory() as raw:
                home = Path(raw).resolve()
                app = self.app(home)
                app.platform.key = "darwin"
                cask = home / "homebrew/bin/claude"
                cask.parent.mkdir(parents=True)
                cask.write_text(f"#!/bin/sh\necho '{found} (Claude Code)'\n")
                cask.chmod(0o755)
                output = io.StringIO()
                with patch("os.uname", return_value=SimpleNamespace(machine="arm64")), patch(
                        "bootstrap_downloads.fetch", return_value=b"#!/bin/sh\necho '2.1.341 (Claude Code)'\n") as fetch, patch.dict(
                        "os.environ", {"PATH": system_path(home / '.local/bin', cask.parent)}), contextlib.redirect_stdout(output):
                    app.install_dependency("claude-code")
                self.assertEqual(fetch.called, replaced)
                self.assertTrue(cask.is_file())  # never uninstalled
                if replaced:
                    managed = ", not the managed copy" if found == "2.1.341" else ""
                    self.assertIn(f"found {found} at {cask}{managed}", output.getvalue())
                    self.assertIn(f"{cask} stays installed, shadowed by {home / '.local/bin/claude'}", output.getvalue())
                    self.assertTrue((home / ".local/bin/claude").is_symlink())

    def drift(self, home: Path, settings: Any = None,
              retired: claude_config.RetiredSettings | None = None) -> dict[str, Any]:
        """settings_drift of home's settings.json (written first unless settings is None) against the baseline."""
        retired = claude_config.RetiredSettings() if retired is None else retired
        if settings is not None:
            (home / ".claude").mkdir(parents=True, exist_ok=True)
            (home / ".claude/settings.json").write_text(settings if isinstance(settings, str) else json.dumps(settings))
        # Through JSON, as the machine report's probe receives it.
        spec = json.loads(json.dumps(claude_config.managed_projection(BASELINE, retired)))
        return claude_config.settings_drift(home, spec)

    CLEAN = {"file": "ok", "blockers": [], "leaves": {}, "rules": {}, "retired": [], "hooks": {}}

    def test_managed_drift_ignores_local_additions_and_follows_sync(self) -> None:
        """The machine report's view of ~/.claude/settings.json: what a sync manages, never the local rest."""
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            self.assertEqual(self.drift(home)["file"], "absent")
            rex = {"hooks": [{"type": "command", "command": "rex-session-start"}]}
            local = {"theme": "dark", "enabledPlugins": {"local@local": True},
                     "permissions": {"allow": ["Bash(git status *)"], "deny": ["Read(secret)"]},
                     "env": {"LOCAL_ONLY": "yes"}, "hooks": {"SessionStart": [rex],
                                                            "PreToolUse": [{"matcher": "Edit", **rex}]},
                     "pluginConfigs": {"local@local": {"options": {"on": True}}}}
            before = self.drift(home, local)
            self.assertEqual(before["leaves"]["model"], "missing")
            self.assertEqual(before["rules"]["deny"], BASELINE["permissions"]["deny"])
            self.assertEqual(before["hooks"], {"PreToolUse": "missing"})
            self.install(self.app(home))
            self.assertEqual(self.drift(home), self.CLEAN)  # extra rules, hooks, plugins and env: never named
            # Whatever a machine holds, the sync's result is clean (the projection states merge_settings' rules).
            for current in ({}, local, {"model": "sonnet", "permissions": {"deny": ["Agent"], "defaultMode": "x"}},
                            {"env": {"ANTHROPIC_API_KEY": "opaque"}, "fallbackModel": {"x": 1}}):
                (home / ".claude/settings.json").write_text(json.dumps(current))
                self.install(self.app(home))
                self.assertEqual(self.drift(home), self.CLEAN, current)

    def test_managed_drift_names_changed_leaves_and_missing_rules(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            self.install(self.app(home))
            synced = claude_config.read_settings(home / ".claude/settings.json")
            changed = json.loads(json.dumps(synced))
            changed["model"] = "sonnet"
            changed["fastMode"] = 0  # 0 is not false
            del changed["skillOverrides"]["schedule"]
            changed["permissions"]["deny"].remove("Agent")
            drift = self.drift(home, changed)
            self.assertEqual(drift["leaves"], {"model": "differs", "fastMode": "differs",
                                               "skillOverrides.schedule": "missing"})
            self.assertEqual(drift["rules"], {"deny": ["Agent"]})
            self.assertEqual(drift["blockers"], [])
            self.install(self.app(home))
            self.assertEqual(self.drift(home), self.CLEAN)

    def test_managed_drift_hook_order_follows_the_merge(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            self.install(self.app(home))
            synced = claude_config.read_settings(home / ".claude/settings.json")
            group = synced["hooks"]["PreToolUse"][0]
            local = {"matcher": "Edit", "hooks": [{"type": "command", "command": "local-check"}]}
            # The managed group's place among local groups is the user's: a sync keeps it.
            moved = {**synced, "hooks": {"PreToolUse": [local, group]}}
            self.assertEqual(self.drift(home, moved)["hooks"], {})
            # Inside the group, the hooks are exactly the managed ones, in their order, in one group.
            for groups in ([{**group, "hooks": [local["hooks"][0], *group["hooks"]]}],
                           [{**group, "hooks": [*group["hooks"], local["hooks"][0]]}],
                           [{**group, "matcher": "Bash"}], [{**group, "hooks": [{**group["hooks"][0], "timeout": 5}]}],
                           [group, group]):
                drift = self.drift(home, {**synced, "hooks": {"PreToolUse": groups}})
                self.assertEqual(drift["hooks"], {"PreToolUse": "changed"}, groups)
                self.install(self.app(home))
                self.assertEqual(self.drift(home), self.CLEAN, groups)
            self.assertEqual(self.drift(home, {**synced, "hooks": {"PreToolUse": [local]}})["hooks"],
                             {"PreToolUse": "missing"})
            # The hook commands name the home of the machine they run on: a group naming another home is not the
            # managed one there (a sync adds the managed group and leaves that one as a local group).
            elsewhere = Path(raw, "elsewhere").resolve()
            shutil.copytree(home / ".claude", elsewhere / ".claude")
            self.assertEqual(self.drift(elsewhere)["hooks"], {"PreToolUse": "missing"})

    def test_managed_drift_names_retired_settings_still_present(self) -> None:
        retired = claude_config.RetiredSettings(keys=((("env", "OLD_FLAG"), ("1",)), (("oldMode",), (True,))),
                                                allow=frozenset({"Bash(old *)"}), deny=frozenset({"Read(old)"}))
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            self.install(self.app(home))
            synced = claude_config.read_settings(home / ".claude/settings.json")
            stale = json.loads(json.dumps(synced))
            stale["env"]["OLD_FLAG"] = "1"
            stale["oldMode"] = "changed by the user"  # not a formerly managed value: local, never named
            stale["permissions"]["allow"].append("Bash(old *)")
            drift = self.drift(home, stale, retired)
            self.assertEqual(drift["retired"], ["env.OLD_FLAG", "permissions.allow Bash(old *)"])
            self.assertEqual((drift["leaves"], drift["hooks"]), ({}, {}))
            with patch.object(claude_config, "retired_settings", return_value=retired):
                self.install(self.app(home))
            self.assertEqual(self.drift(home, None, retired), self.CLEAN)
            with self.assertRaisesRegex(ValueError, "both managed and retired"):
                claude_config.managed_projection(BASELINE, claude_config.RetiredSettings(keys=((("model",), ("x",)),)))

    def test_managed_drift_never_discloses_a_value(self) -> None:
        secret = "sk-ant-FIXTURE-never-disclosed"
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            self.install(self.app(home))
            synced = claude_config.read_settings(home / ".claude/settings.json")
            leaky = {**synced, "apiKeyHelper": f"echo {secret}",
                     "env": {**synced["env"], "ANTHROPIC_API_KEY": secret, "LOCAL_TOKEN": secret, "BAD": 1}}
            drift = self.drift(home, leaky)
            self.assertNotIn(secret, json.dumps(drift))
            self.assertEqual(drift["leaves"], {"env.ANTHROPIC_API_KEY": "differs"})  # the name only
            self.assertEqual(drift["blockers"], ["apiKeyHelper is set", "env.BAD is not a string"])
            # Unreadable JSON: the decoder's message would quote the file.
            drift = self.drift(home, '{"env": {"ANTHROPIC_API_KEY": "' + secret + '"} oops')
            self.assertEqual(drift, {**self.CLEAN, "file": "unreadable"})
            self.assertEqual(self.drift(home, [secret])["file"], "not an object")
            for shape, blocker in (({"permissions": [secret]}, "permissions must be an object"),
                                   ({"env": secret}, "env must be an object"),
                                   ({"hooks": {"PreToolUse": secret}}, "hooks.PreToolUse must be an array of objects")):
                drift = self.drift(home, shape)
                self.assertEqual(drift["blockers"].count(blocker), 1, drift["blockers"])
                self.assertNotIn(secret, json.dumps(drift))
            # A null hooks is no hooks to merge_hooks: missing, not a blocker.
            drift = self.drift(home, {**synced, "hooks": None})
            self.assertEqual((drift["blockers"], drift["hooks"]), ([], {"PreToolUse": "missing"}))

    def test_settings_turn_background_updates_off(self) -> None:
        baseline = json.loads((REPO / "claude/.claude/settings.json").read_text())
        # Documented switch (code.claude.com/docs/en/setup#disable-auto-updates); autoUpdates
        # is a ~/.claude.json preference, not a settings.json key.
        self.assertEqual(baseline["env"]["DISABLE_AUTOUPDATER"], "1")
        # One renderer on every machine (unset, Claude picks it per machine): fullscreen.
        self.assertEqual(baseline["tui"], "fullscreen")
        self.assertNotIn("autoUpdates", baseline)

    def test_lean_context_baseline(self) -> None:
        """No dynamic workflows; Claude Code's own and the synced skills hidden from the model, still
        typable as /name; every shared Loomatic skill stays listed (finish-pr hides itself, as before)."""
        self.assertIs(BASELINE["enableWorkflows"], False)
        overrides = BASELINE["skillOverrides"]
        self.assertTrue(overrides)
        # A model-only skill cannot be typed as /name: hidden, it would be unreachable; listed by name only.
        self.assertEqual({name for name, value in overrides.items() if value == "name-only"}, {"keybindings-help"})
        self.assertEqual({name for name, value in overrides.items() if value not in ("user-invocable-only", "name-only")},
                         set(LEAN_TOOLS_OFF_SKILLS))
        self.assertTrue(all(overrides[name] == "off" for name in LEAN_TOOLS_OFF_SKILLS))
        shared = set(skill_selection.load(REPO).every())
        self.assertFalse(shared & set(overrides), "a shared skill is hidden from the model")
        # Hidden while workflows are on, workflow-authoring moves its whole reference into the Workflow tool.
        self.assertNotIn("workflow-authoring", overrides)
        # A synced skill is keyed by its plain and its anthropic-skills: name; both hide it.
        synced = {name.removeprefix("anthropic-skills:") for name in overrides if name.startswith("anthropic-skills:")}
        self.assertTrue(synced and synced <= set(overrides))
        # Connectors, Chrome and the git instructions are per launch (env.zsh, lane), never baseline keys.
        for key in ("disableClaudeAiConnectors", "syncClaudeAiSkills", "disableBundledSkills", "includeGitInstructions"):
            self.assertNotIn(key, BASELINE)
        for name in ("ENABLE_CLAUDEAI_MCP_SERVERS", "CLAUDE_CODE_ENABLE_CFC", "CLAUDE_CODE_DISABLE_ARTIFACT",
                     "CLAUDE_CODE_SEND_FEEDBACK"):
            self.assertNotIn(name, BASELINE["env"])
        # The user's own overrides survive the merge; a baseline name takes the baseline value.
        merged = claude_config.merge_settings({"skillOverrides": {"my-skill": "off", "loop": "on"}}, BASELINE)
        self.assertEqual(merged["skillOverrides"]["my-skill"], "off")
        self.assertEqual(merged["skillOverrides"]["loop"], "user-invocable-only")

    def test_lean_tools_baseline(self) -> None:
        """The never-used tools denied by bare name (which removes them from context); Artifact and
        feedback drafts are off per launch (env.zsh, lane), never in a settings file, so claude-full can have
        them back; the tools in use stay; a skill left without its tool is off, the ones claude-full needs are not."""
        # A settings file's enableArtifact: false (or disableArtifact) can never be turned back on by a launch.
        for key in ("enableArtifact", "disableArtifact", "feedbackDrafts"):
            self.assertNotIn(key, BASELINE)
        deny = BASELINE["permissions"]["deny"]
        self.assertEqual(deny[1:], LEAN_TOOLS_DENY)
        self.assertFalse({"ScheduleWakeup", "CronCreate", "CronDelete", "CronList", "SendMessage", "ListAgents",
                          "ReportFindings", "NotebookEdit", "McpTaskCheck", "Artifact", "SendFeedback"} & set(deny))
        # A core tool is never denied by the lean baseline.
        self.assertFalse({"Bash", "Read", "Edit", "Write", "Skill", "ToolSearch", "WebFetch", "WebSearch", "Monitor",
                          "TaskStop", "EnterWorktree", "ExitWorktree"} & set(deny))
        # The user's own deny rules stay next to the baseline's, and a baseline rule is not duplicated.
        merged = claude_config.merge_settings({"permissions": {"deny": ["PushNotification", "Read(secret)"]}}, BASELINE)
        self.assertEqual(merged["permissions"]["deny"].count("PushNotification"), 1)
        self.assertIn("Read(secret)", merged["permissions"]["deny"])
        # Skills claude-full needs keep their values: unlisted by the switch itself, or typed (/loop on local tools).
        overrides = BASELINE["skillOverrides"]
        for name in ("artifact-design", "artifact-capabilities", "artifact-diagramming", "design", "design-sync"):
            self.assertNotIn(name, overrides)
        self.assertEqual(overrides["loop"], "user-invocable-only")
        # Not a managed key elsewhere: the retired list never names what the baseline now manages.
        claude_config.merge_settings({}, BASELINE, claude_config.retired_settings(REPO / claude_config.RETIRED_SETTINGS))

    def test_runtime_skill_probe_reads_the_context_table(self) -> None:
        """The skill drift probe itself runs the installed claude (check_claude_runtime.py, check_all --changed);
        here only its reading of `/context` output."""
        sample = ("## Context Usage\n\n### Memory Files\n\n| Type | Path | Tokens |\n|---|---|---|\n| User | x | 1 |\n\n"
                  "### Skills\n\n| Skill | Source | Tokens |\n|-------|--------|--------|\n"
                  "| loop | Built-in | ~40 |\n| docs | claude.ai sync | ~90 |\n\n### Other\n\n| a | b | c |\n")
        self.assertEqual(check_claude_runtime.listed_skills(sample), ["loop", "docs"])
        self.assertEqual(check_claude_runtime.listed_skills("## Context Usage\n\n| System prompt | 1.9k | 0.2% |\n"), [])

    def test_synced_skills_are_covered(self) -> None:
        """The four skills claude.ai began syncing are hidden under both names, as managed leaves; the
        runtime check reads the synced names offline (the organization's sync manifest, names only) and names any
        synced skill the baseline does not cover."""
        overrides = BASELINE["skillOverrides"]
        leaves = {tuple(path): value for path, value in claude_config.managed_projection(BASELINE)["leaves"]}
        for name in ("built-in-browser", "chrome-browser", "computer-use", "deep-research"):
            for key in (name, f"anthropic-skills:{name}"):
                self.assertEqual(overrides[key], "user-invocable-only")
                self.assertEqual(leaves[("skillOverrides", key)], "user-invocable-only")
        with tempfile.TemporaryDirectory() as raw:
            config = Path(raw)
            self.assertEqual(check_claude_runtime.synced_skills(config, "org"), [])

            def bucket(name: str, manifest: object) -> None:
                (config / "skills/synced" / name).mkdir(parents=True)
                (config / "skills/synced" / name / "manifest.json").write_text(json.dumps(manifest))
            bucket("org_account", {"lastUpdated": 1, "skills": [{"name": "pdf", "description": "x"}, {"name": "new"}]})
            bucket("other_account", {"skills": [{"name": "stale"}]})
            bucket("broken_account", {"skills": "nope"})
            (config / "skills/synced/unreadable_account").mkdir()
            (config / "skills/synced/unreadable_account/manifest.json").write_text("{")
            # The signed-in organization's bucket wins; without one, every readable bucket counts.
            self.assertEqual(check_claude_runtime.synced_skills(config, "org"), ["new", "pdf"])
            self.assertEqual(check_claude_runtime.synced_skills(config, None), ["new", "pdf", "stale"])
            self.assertEqual(check_claude_runtime.synced_skills(config, "gone"), ["new", "pdf", "stale"])
        # Both names are needed; any value covers (a value other than user-invocable-only is a decision to keep it).
        self.assertEqual(check_claude_runtime.uncovered(overrides, ["deep-research", "pdf"]), [])
        self.assertEqual(check_claude_runtime.uncovered({"new": "on", "anthropic-skills:new": "on", "half": "off"},
                                                        ["half", "new", "other"]),
                         ["anthropic-skills:half", "anthropic-skills:other"])
        # Every synced skill the baseline names is covered under both its names.
        self.assertEqual(check_claude_runtime.uncovered(overrides, sorted(
            name.removeprefix("anthropic-skills:") for name in overrides if name.startswith("anthropic-skills:"))), [])

    def test_runtime_reachability_probe_reads_the_stream(self) -> None:
        """The same `/context` run, as stream-json, gives the init message's slash commands; a skill hidden
        with user-invocable-only that is listed to the model but is not a slash command is unreachable. Its
        tools; a tool the settings deny by bare name must not be among them."""
        table = "## Context Usage\n\n### Skills\n\n| Skill | Source | Tokens |\n|---|---|---|\n| loop | Built-in | ~1 |\n"
        stream = "\n".join([
            json.dumps({"type": "system", "subtype": "hook_started"}),
            json.dumps({"type": "system", "subtype": "init", "skills": ["loop"], "slash_commands": ["loop", "init"],
                        "tools": ["Bash", "CronList"]}),
            json.dumps({"type": "assistant", "message": {"content": [{"type": "text", "text": table}]}}),
            json.dumps({"type": "result", "subtype": "success"}), ""])
        self.assertEqual(check_claude_runtime.read_stream(stream), (table, {"loop", "init"}, {"Bash", "CronList"}))
        settings = {"permissions": {"deny": ["Agent", "CronList", "Bash(rm *)", "Bash"]}}
        self.assertEqual(check_claude_runtime.offered_denied(settings, {"Bash", "CronList", "Read"}), ["CronList", "Bash"])
        self.assertEqual(check_claude_runtime.offered_denied(BASELINE, {"Bash", "Read", "ReportFindings"}), [])
        overrides = {"loop": "user-invocable-only", "keys": "user-invocable-only", "help": "name-only"}
        self.assertEqual(check_claude_runtime.unreachable(overrides, ["loop", "keys", "help", "new"], {"loop"}),
                         ["keys"])


if __name__ == "__main__":
    unittest.main()
