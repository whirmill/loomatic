#!/usr/bin/env python3
"""Herdr preferences sync never owns runtime sessions or installed integrations."""
from __future__ import annotations

import contextlib
import io
import os
import subprocess
import sys
import tempfile
import tomllib
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

import bytecode_snapshot
from bootstrap import BootstrapApp, load_manifest
from fixture_tree import fixture_repo, provide_fake_go, runs_go

REPO = fixture_repo()  # never the checkout's trees (#228)
MANIFEST = load_manifest(REPO / "installer/manifest.toml")
SOURCE = REPO / "dotfiles/herdr/.config/herdr/config.toml"


class HerdrBootstrapTests(unittest.TestCase):
    def app(self, home: Path, *, dry_run: bool = False) -> BootstrapApp:
        return BootstrapApp(repo_root=REPO, home=home, manifest=MANIFEST, dry_run=dry_run)

    def install(self, app: BootstrapApp, components: tuple[str, ...] = ("herdr",)) -> None:
        with contextlib.redirect_stdout(io.StringIO()):
            app.apply_install(components=list(components), dependencies=[], skip_dependency_install=True,
                              deps_only=False)

    def test_user_selected_native_preferences(self) -> None:
        config = tomllib.loads(SOURCE.read_text())
        self.assertEqual(config["ui"]["status_indicators"], "symbols")
        # In-app delivery is the user's saved choice: it also reaches SSH sessions.
        self.assertEqual(config["ui"]["toast"], {"delivery": "herdr"})
        self.assertNotIn("terminal-notifier", str(MANIFEST["components"]["herdr"]))
        self.assertEqual(config["theme"], {"name": "dracula", "auto_switch": False})
        self.assertFalse(config["onboarding"])
        # Exact preferences imported from Herdr, not earlier proposed defaults.
        # In particular, do not turn sound back on when the user did not save it.
        self.assertNotIn("sound", config["ui"])
        for section in ("session", "terminal", "update"):
            self.assertNotIn(section, config)
        # Keys stay native: the on-demand layout commands are retired with herdr-layout (#251).
        self.assertNotIn("keys", config)
        # One backend per machine (#239): herdr is the backend of a machine that chooses it, no default.
        for platform in ("darwin", "linux", "default"):
            self.assertNotIn("herdr", MANIFEST["defaults"]["components"][platform])
        for field in ("pane_borders", "pane_gaps", "pane_scrollbars", "hide_tab_bar_when_single_tab"):
            self.assertNotIn(field, config["ui"], "Keep native layout defaults")
        # The sidebar keeps Herdr's default rows; only Pi's entry adds its activity (herdr-status.ts).
        self.assertEqual(set(config["ui"]["sidebar"]), {"agents"})
        self.assertEqual(config["ui"]["sidebar"]["agents"], {"rows_by_agent": {"pi": [
            ["state_icon", "machine", "workspace", "tab"], ["agent"], [{"token": "$activity", "dim": True}]]}})

    def test_sync_backup_repeat_and_runtime_preservation(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            root = home / ".config/herdr"
            root.mkdir(parents=True)
            config = root / "config.toml"
            config.write_text("onboarding = false\n")
            protected = {"sessions/example/state.json": b"opaque session", "machines.json": b"opaque local machines",
                         "herdr.log": b"local log", "custom-hook.sh": b"local integration"}
            for name, body in protected.items():
                path = root / name
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_bytes(body)
            provide_fake_go(home, REPO)  # via-egress is a Go command (#308): the pinned Go, stood in for
            app = self.app(home)
            ran: list[list[str]] = []
            with patch.object(app.runner, "run", side_effect=lambda command, **kwargs: runs_go(command, **kwargs)
                              or ran.append(command)):
                self.install(app)
            self.assertEqual(ran, [])  # No launch/reload/stop, notifications or sound: only via-egress's go build.
            self.assertEqual(config.read_bytes(), SOURCE.read_bytes())
            self.assertFalse(config.is_symlink())
            expected_shebang = b"#!" + os.fsencode(home / ".local/lib/loomatic/python3") + b"\n"
            for name in ("herdr-service", "herdr-job"):
                tool = home / ".local/bin" / name
                source = (REPO / "tools/mux/bin" / name).read_bytes()
                self.assertTrue(source.startswith(b"#!/usr/bin/env python3\n"), name)
                self.assertEqual(tool.read_bytes(), expected_shebang + source.removeprefix(b"#!/usr/bin/env python3\n"))
                self.assertTrue(os.access(tool, os.X_OK))
            # via-egress: its go sync root's build (the stand-in go's output), never a Python launcher.
            egress = home / ".local/bin/via-egress"
            self.assertEqual(egress.read_bytes(), b"fixture go build\n")
            self.assertTrue(os.access(egress, os.X_OK))
            self.assertEqual((app.backup_dir / ".config/herdr/config.toml").read_text(), "onboarding = false\n")
            for name, body in protected.items():
                self.assertEqual((root / name).read_bytes(), body)
            self.install(self.app(home))
            self.assertEqual(config.read_bytes(), SOURCE.read_bytes())
            for name, body in protected.items():
                self.assertEqual((root / name).read_bytes(), body)

    def test_lane_runs_the_installed_mux_engine(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            app = self.app(home)
            with patch.object(app.runner, "run"):
                self.install(app, ("herdr", "mux"))  # lane runs the mux component's engine
            self.assertTrue((home / ".local/bin/lane").is_file())

            def tree(root: Path) -> dict[str, bytes]:
                return {str(path.relative_to(root)): path.read_bytes() for path in root.rglob("*")
                        if path.is_file() and "__pycache__" not in path.parts}

            installed = home / ".local/lib/mux/mux_lane"
            self.assertEqual(tree(installed), tree(REPO / "tools/mux/lib/mux_lane"))
            # The installed launcher finds the installed package, not the repository's.
            before = bytecode_snapshot.snapshot(home / ".local/lib/mux")
            shown = subprocess.run([sys.executable, str(home / ".local/bin/lane"), "help"],
                                   capture_output=True, text=True, timeout=30)
            self.assertEqual(shown.returncode, 0, shown.stderr)
            self.assertEqual(bytecode_snapshot.written(before, home / ".local/lib/mux"), [])

    def test_plugins_are_synced_and_linked_only_for_the_real_home(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            provide_fake_go(home, REPO)  # via-egress is a Go command (#308): the pinned Go, stood in for
            app = self.app(home)
            ran: list[list[str]] = []
            with patch.object(app.runner, "run", side_effect=lambda command, **kwargs: runs_go(command, **kwargs)
                              or ran.append(command)):
                self.install(app)
            self.assertEqual(ran, [])  # a temporary home never touches the live Herdr server
            with patch.dict(os.environ, {"HOME": str(home)}), patch.object(app.runner, "run") as run:
                app.link_herdr_plugins()  # HOME pointing at it does not make it the real home
                run.assert_not_called()
            plugins = [home / f".local/share/herdr/plugins/{name}" for name in ("autoname", "laneguard")]
            for plugin in plugins:
                self.assertEqual((plugin / "herdr-plugin.toml").read_bytes(),
                                 (REPO / f"tools/mux/herdr-plugins/{plugin.name}/herdr-plugin.toml").read_bytes())
                self.assertTrue((plugin / f"{plugin.name}.py").is_file())
            # The event client is the mux component's (~/.local/lib/mux): the herdr component no longer installs it.
            self.assertFalse((home / ".local/lib/herdr/herdr_events.py").exists())
            # Each root is linked (as loomatic.*).
            calls = [["herdr", "plugin", "link", str(plugin)] for plugin in plugins]
            for code, message in ((0, None), (1, "Herdr server not reachable"), (124, "Herdr server not reachable")):
                real = SimpleNamespace(pw_dir=str(home))
                with self.subTest(code=code), patch("pwd.getpwuid", return_value=real), \
                        patch("shutil.which", return_value="/usr/bin/herdr"), \
                        patch.object(app.runner, "run", return_value=SimpleNamespace(returncode=code)) as run, \
                        patch.object(app.runner, "log") as log:
                    app.link_herdr_plugins()
                    self.assertEqual([call.args[0] for call in run.call_args_list], calls)
                    # Bounded like a probe: no stdin, stopped after LOOMATIC_PROBE_TIMEOUT.
                    self.assertTrue(all(call.kwargs.get("probe") for call in run.call_args_list))
                    logged = " ".join(str(call.args[0]) for call in log.call_args_list)
                    self.assertEqual(message is not None and message in logged, message is not None)
            # A server that does not answer: the real runner stops the link and the sync goes on.
            fake = home / "fake-bin/herdr"
            fake.parent.mkdir()
            fake.write_text("#!/bin/sh\nsleep 5\n")
            fake.chmod(0o755)
            with patch("pwd.getpwuid", return_value=SimpleNamespace(pw_dir=str(home))), \
                    patch.dict(os.environ, {"PATH": f"{fake.parent}:{os.environ['PATH']}", "LOOMATIC_PROBE_TIMEOUT": "0.3"}), \
                    patch.object(app.runner, "log") as log:
                app.link_herdr_plugins()
            logged = [str(call.args[0]) for call in log.call_args_list]
            for plugin in plugins:
                self.assertIn(f"Probe timed out after 0.3s and counts as not present: herdr plugin link {plugin}", logged)
                self.assertIn(f"Herdr server not reachable; link the plugin later: herdr plugin link {plugin}", logged)

    def test_component_selects_only_herdr_without_desktop_helper(self) -> None:
        for platform in ("darwin", "linux"):
            with self.subTest(platform=platform), tempfile.TemporaryDirectory() as raw:
                provide_fake_go(Path(raw), REPO)  # via-egress is a Go command (#308): the pinned Go, stood in for
                app = self.app(Path(raw))
                app.platform.key = platform
                # The herdr TUI is the component's package step (installer/mise.toml), never a dependency or the app.
                steps: list[dict[str, list[str]]] = []
                with patch.object(app, "install_package_lists",
                                     side_effect=lambda components: steps.append(app.package_selection(components))), \
                        contextlib.redirect_stdout(io.StringIO()):
                    app.apply_install(components=["herdr"], dependencies=[], skip_dependency_install=False, deps_only=False)
                # The go key comes with via-egress, a Go command since #308.
                self.assertEqual([step["mise"] for step in steps], [["github:herdrdev/herdr", "go"]])
                self.assertEqual([step["brew"] + step["distro"] for step in steps], [["mise"]])

    def test_dry_run_does_not_create_home(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw) / "home"
            self.install(self.app(home, dry_run=True))
            self.assertFalse(home.exists())


if __name__ == "__main__":
    unittest.main()
