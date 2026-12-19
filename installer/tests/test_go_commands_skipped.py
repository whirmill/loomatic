"""A component whose Go commands this run cannot build (no pinned Go) still syncs its other files (owner decision, #308).

For each component that builds a helper command (the helpers' switchover): rex (macOS), herdr, worktrunk, agent-shell
and browser-debug; and git, which builds forge-task (the forge switchover, #307). A configuration-only sync into a temporary home without the pinned Go syncs the component's
configuration, skips its Go commands with one line naming the explicit install, keeps the former command in place, and
marks and records the component as it would otherwise; an optional skill bound to it stays where the home had the
component. (A component that is nothing but its Go commands, discord, is stopped whole: test_discord_bot_command.py.)
"""
from __future__ import annotations

import contextlib
import io
import json
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from bootstrap import BootstrapApp, load_manifest
from bootstrap_platforms.macos import MacOSPlatform
from fixture_tree import fixture_repo

REPO = fixture_repo()  # never the checkout's trees (#228)
MANIFEST = load_manifest(REPO / "installer/manifest.toml")
FORMER = b"#!/usr/bin/env python3\n# the former command\n"
RECORD = ".local/state/loomatic/installed.json"


class GoCommandsSkippedTests(unittest.TestCase):
    def sync(self, home: Path, components: list[str], *, darwin: bool = False) -> tuple[BootstrapApp, str]:
        app = BootstrapApp(repo_root=REPO, home=home, manifest=MANIFEST, dry_run=False)
        if darwin:
            app.platform = MacOSPlatform(key="darwin")  # as detect_platform sets it
        output = io.StringIO()
        with patch.object(app.runner, "run"), contextlib.redirect_stdout(output):
            app.apply_install(components=components, dependencies=[], skip_dependency_install=True, deps_only=False)
        return app, output.getvalue()

    def former(self, home: Path, command: str) -> Path:
        target = home / ".local/bin" / command
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_bytes(FORMER)
        target.chmod(0o755)
        return target

    def has(self, home: Path, name: str) -> None:
        """The home has component name: its installed marker."""
        marker = home / f".local/state/loomatic/{name}.installed"
        marker.parent.mkdir(parents=True, exist_ok=True)
        marker.write_text(f"{name} installed by loomatic bootstrap\n")

    def assert_skipped(self, app: BootstrapApp, output: str, home: Path, name: str, command: Path,
                       names: str | None = None) -> None:
        lines = [line for line in output.splitlines() if f"{name}: its Go commands" in line]
        self.assertEqual(len(lines), 1, output[-3000:])
        self.assertTrue(lines[0].startswith(f"[bootstrap] Configuration only: {name}: its Go commands "
                                            f"{names or command.name} not built: they build with the pinned Go "),
                        lines[0])
        self.assertTrue(lines[0].endswith(f"installer/sync.py install --yes --components {name}"), lines[0])
        self.assertEqual(command.read_bytes(), FORMER)  # the former command stays in place
        self.assertNotIn(name, app.stopped_components)
        self.assertIn(name, json.loads((home / RECORD).read_text())["components"])

    def test_rex_syncs_its_configuration_and_shim_and_skips_rex_app_settings(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            command = self.former(home, "rex-app-settings")
            app, output = self.sync(home, ["rex"], darwin=True)
            self.assert_skipped(app, output, home, "rex", command)
            for source, target in (("dotfiles/rex/.config/rex/init.lua", ".config/rex/init.lua"),
                                   ("dotfiles/rex/.config/rex/app-settings.toml", ".config/rex/app-settings.toml"),
                                   ("tools/helpers/bin/rex", ".local/bin/rex")):
                self.assertEqual((home / target).read_bytes(), (REPO / source).read_bytes(), target)
            self.assertTrue((home / ".local/state/loomatic/rex.installed").is_file())

    def test_herdr_syncs_its_configuration_and_launchers_and_skips_via_egress(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            command = self.former(home, "via-egress")
            # herdr-service and herdr-job, links to the loomux binary (#310): the former launchers stay too.
            launchers = [self.former(home, launcher) for launcher in ("herdr-service", "herdr-job")]
            app, output = self.sync(home, ["herdr"])
            self.assert_skipped(app, output, home, "herdr", command, "loomux, herdr-service, herdr-job, via-egress")
            self.assertEqual((home / ".config/herdr/config.toml").read_bytes(),
                             (REPO / "dotfiles/herdr/.config/herdr/config.toml").read_bytes())
            for launcher in launchers:
                self.assertEqual(launcher.read_bytes(), FORMER, launcher.name)
            self.assertFalse((home / ".local/bin/loomux").exists())
            self.assertTrue((home / ".local/state/loomatic/herdr.installed").is_file())

    def test_herdr_keeps_a_former_plugin_until_loomux_builds(self) -> None:
        """A mux-era home's Herdr plugins (their Python script and the manifest that runs it, #310) stay as they are
        while loomux cannot build: the new manifests run only ~/.local/bin/loomux. A plugin the home lacks is installed."""
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            plugins = home / ".local/share/herdr/plugins"
            former = {"herdr-plugin.toml": b'[[events]]\ncommand = "python3 autoname.py"\n',
                      "autoname.py": b"# the former plugin\n"}
            (plugins / "autoname").mkdir(parents=True)
            for name, data in former.items():
                (plugins / "autoname" / name).write_bytes(data)
            app, output = self.sync(home, ["herdr"])
            self.assertEqual({path.name: path.read_bytes() for path in (plugins / "autoname").iterdir()}, former)
            self.assertIn(f"[bootstrap] {plugins / 'autoname'} stays as it is: its files run loomux, herdr-service, "
                          "herdr-job, via-egress, not built", output)
            laneguard = REPO / "tools/loomux/herdr-plugins/laneguard"
            self.assertEqual(sorted(path.name for path in (plugins / "laneguard").iterdir()),
                             sorted(path.name for path in laneguard.iterdir()))
            self.assertFalse((home / ".local/bin/loomux").exists())

    def test_worktrunk_syncs_its_configuration_and_hooks_and_skips_wt_hydrate(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            command = self.former(home, "wt-hydrate")
            app, output = self.sync(home, ["worktrunk"])
            self.assert_skipped(app, output, home, "worktrunk", command)
            self.assertEqual((home / ".config/worktrunk/config.toml").read_bytes(),
                             (REPO / "dotfiles/worktrunk/.config/worktrunk/config.toml").read_bytes())
            hooks = json.loads((home / ".claude/settings.json").read_text())["hooks"]
            self.assertIn("WorktreeCreate", hooks)
            self.assertTrue((home / ".codex/hooks.json").is_file())

    def test_agent_shell_keeps_its_marker_and_skips_focused_checks(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            self.has(home, "agent-shell")
            command = self.former(home, "focused-checks")
            app, output = self.sync(home, ["agent-shell"])
            self.assert_skipped(app, output, home, "agent-shell", command)
            self.assertTrue((home / ".local/state/loomatic/agent-shell.installed").is_file())

    def test_browser_debug_keeps_its_skill_where_the_home_has_it_and_skips_browser_session(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            self.has(home, "browser-debug")
            command = self.former(home, "browser-session")
            app, output = self.sync(home, ["claude", "browser-debug"])
            self.assert_skipped(app, output, home, "browser-debug", command)
            self.assertEqual((home / ".claude/skills/browser-debug/SKILL.md").read_bytes(),
                             (REPO / "skills/browser-debug/SKILL.md").read_bytes())
            self.assertTrue((home / ".local/state/loomatic/browser-debug.installed").is_file())

    def test_git_syncs_its_configuration_and_scripts_and_skips_forge_task(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            command = self.former(home, "forge-task")
            # git-ff-default (the post-merge loop's other command there), a link to the loomux binary (#310): the
            # former Python launcher stays.
            former_ff = self.former(home, "git-ff-default")
            app, output = self.sync(home, ["git"])
            self.assert_skipped(app, output, home, "git", command, "loomux, git-ff-default, forge-task")
            for source, target in (("dotfiles/git/.gitconfig", ".gitconfig"),
                                   ("tools/helpers/bin/agent-aware-ssh-sign", ".local/bin/agent-aware-ssh-sign")):
                self.assertEqual((home / target).read_bytes(), (REPO / source).read_bytes(), target)
            self.assertEqual(former_ff.read_bytes(), FORMER)

    def test_a_home_without_browser_debug_gets_no_skill_without_its_command(self) -> None:
        # No skill without its command: a run that brings browser-debug to a home that did not have it, and cannot build
        # browser-session, leaves its skill off (go_unready) while the component's own step goes on.
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            app = BootstrapApp(repo_root=REPO, home=home, manifest=MANIFEST, dry_run=False)
            app.skip_dependency_install = True
            with contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(app.go_unready(["claude", "browser-debug"]), {"browser-debug"})
            self.assertEqual(app.stopped_components, set())  # not stopped: only its Go commands are skipped
            self.has(home, "browser-debug")
            self.assertEqual(app.go_unready(["browser-debug"]), set())  # a home that has it keeps its skill


if __name__ == "__main__":
    unittest.main()
