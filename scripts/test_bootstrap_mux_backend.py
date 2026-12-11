#!/usr/bin/env python3
"""`install --mux-backend rex|herdr` and the TUI's choice: this machine's backend outside a Rex or Herdr session,
written only when asked (journaled, backed up, other keys kept), never breaking --yes or --changed-since
(issue #142, phase 1; temporary homes)."""
from __future__ import annotations

import contextlib
import io
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

sys.dont_write_bytecode = True

from bootstrap import BootstrapApp, BootstrapError
from bootstrap_app.overlay import OVERLAY_MANIFEST, configured_mux_backend
from bootstrap_tui import BootstrapTUI

REPO = Path(__file__).resolve().parents[1]
SINGLE = {"components": {"single": {"kind": "sync", "sync_roots": [{"source": "source", "target": "~/.managed",
                                                                     "type": "file"}]}}}
CONFIG = ".config/mux/config.toml"


class MuxBackendInstallTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name).resolve()
        self.home = self.root / "home"
        self.home.mkdir()
        self.repo = self.root / "repo"
        (self.repo / "mux/lib").mkdir(parents=True)
        # The checkout's own `mux backend set` editor, as the bootstrap loads it from repo_root.
        (self.repo / "mux/lib/mux_dispatch").symlink_to(REPO / "mux/lib/mux_dispatch")
        (self.repo / "source").write_text("managed\n")
        environment = patch.dict(os.environ, {"CLAUDE_CONFIG_DIR": ""})
        environment.start()
        self.addCleanup(environment.stop)
        os.environ.pop("XDG_CONFIG_HOME", None)
        self.config = self.home / CONFIG

    def app(self, *, dry_run: bool = False) -> BootstrapApp:
        return BootstrapApp(repo_root=self.repo, home=self.home, manifest=SINGLE, dry_run=dry_run)

    def install(self, app: BootstrapApp, backend: str | None) -> str:
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            if backend is not None:
                app.set_mux_backend(backend)
            app.apply_install(components=["single"], dependencies=[], skip_dependency_install=True, deps_only=False)
        return output.getvalue()

    def test_the_choice_is_written_with_other_keys_kept_and_a_backup(self) -> None:
        output = self.install(self.app(), "herdr")
        self.assertIn(f"Writing the mux backend choice to {self.config}", output)
        self.assertEqual(self.config.read_text(), 'backend = "herdr"\n')
        self.assertEqual(self.config.stat().st_mode & 0o777, 0o644)
        self.assertEqual(configured_mux_backend(self.home), "herdr")
        self.config.write_text('# mine\nbackend = "herdr"\nother = 1\n')
        self.config.chmod(0o600)
        self.install(self.app(), "rex")
        self.assertEqual(self.config.read_text(), '# mine\nbackend = "rex"\nother = 1\n')
        self.assertEqual(self.config.stat().st_mode & 0o777, 0o600)  # never looser than the file it replaces
        backups = [path.read_text() for path in (self.home / ".local/state/loomatic/backups").rglob("config.toml")]
        self.assertIn('# mine\nbackend = "herdr"\nother = 1\n', backups)
        output = self.install(self.app(), "rex")
        self.assertIn("already sets backend", output)
        self.assertNotIn("Writing the mux backend choice", output)

    def test_without_the_flag_nothing_is_written_and_the_next_step_says_how(self) -> None:
        output = self.install(self.app(), None)
        self.assertFalse(self.config.exists())
        self.assertNotIn("mux backend set", output)  # the single component is not mux
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            self.app().print_next_steps({"mux"})
        self.assertIn("mux backend set rex|herdr", output.getvalue())
        self.assertIn("on Linux, Herdr is the local terminal UI and Rex a server", output.getvalue())
        self.assertFalse(self.config.exists())
        self.config.parent.mkdir(parents=True)
        self.config.write_text('backend = "rex"\n')
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            self.app().print_next_steps({"mux"})
        self.assertNotIn("mux backend set", output.getvalue())

    def test_a_dry_run_or_a_failed_install_leaves_the_file_as_it_was(self) -> None:
        self.install(self.app(dry_run=True), "rex")
        self.assertFalse(self.config.parent.exists())
        app = self.app()
        with quiet():
            app.set_mux_backend("rex")
        with patch.object(app, "sync_component", side_effect=OSError("injected failure")):
            with self.assertRaisesRegex(OSError, "injected"), quiet():
                app.apply_install(components=["single"], dependencies=[], skip_dependency_install=True,
                                  deps_only=False)
        self.assertFalse((self.home / ".config").exists())
        self.config.parent.mkdir(parents=True)
        self.config.write_text('backend = "herdr"\n')
        app = self.app()
        with quiet():
            app.set_mux_backend("rex")
        with patch.object(app, "sync_component", side_effect=OSError("injected failure")):
            with self.assertRaisesRegex(OSError, "injected"), quiet():
                app.apply_install(components=["single"], dependencies=[], skip_dependency_install=True,
                                  deps_only=False)
        self.assertEqual(self.config.read_text(), 'backend = "herdr"\n')

    def test_refusals_happen_before_anything_is_written(self) -> None:
        app = self.app()
        with self.assertRaisesRegex(BootstrapError, "expected one of rex, herdr"):
            app.set_mux_backend("tmux")
        self.config.parent.mkdir(parents=True)
        self.config.write_text("backend = \n")
        with self.assertRaisesRegex(BootstrapError, "cannot read"):
            app.set_mux_backend("rex")
        self.config.unlink()
        self.config.symlink_to(self.root / "elsewhere.toml")
        with self.assertRaisesRegex(BootstrapError, "symlink"):
            app.set_mux_backend("rex")
        self.config.unlink()
        overlay = self.root / "overlay"
        overlay.mkdir()
        (overlay / OVERLAY_MANIFEST).write_text('format = 1\n[files]\n"~/.config/mux/config.toml" = "mux.toml"\n')
        (overlay / "mux.toml").write_text('backend = "herdr"\n')
        with quiet():
            app.set_overlay(overlay, None)
        with self.assertRaisesRegex(BootstrapError, "both write"):
            app.set_mux_backend("rex")
        self.assertFalse(self.config.exists())

    def test_xdg_config_home_is_honoured_inside_the_home_only(self) -> None:
        with patch.dict(os.environ, {"XDG_CONFIG_HOME": str(self.home / "xdg")}):
            self.install(self.app(), "herdr")
            self.assertEqual((self.home / "xdg/mux/config.toml").read_text(), 'backend = "herdr"\n')
            self.assertEqual(configured_mux_backend(self.home), "herdr")
        self.assertFalse(self.config.exists())
        with patch.dict(os.environ, {"XDG_CONFIG_HOME": str(self.root / "outside")}):
            with self.assertRaisesRegex(BootstrapError, "outside --home"):
                self.app().set_mux_backend("rex")


def quiet() -> contextlib.AbstractContextManager[object]:
    return contextlib.redirect_stdout(io.StringIO())


class MuxBackendCommandLineTests(unittest.TestCase):
    """The real command line: --yes with no flag writes nothing; the flag writes it; --deps-only refuses it."""

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.home = Path(self.tmp.name).resolve() / "home"
        self.home.mkdir()

    def run_bootstrap(self, *args: str) -> subprocess.CompletedProcess[str]:
        env = {key: value for key, value in os.environ.items()
               if not key.startswith(("XDG_", "LOOMATIC_")) and key != "CODEX_HOME"}
        env.update(HOME=str(self.home), CLAUDE_CONFIG_DIR="")
        return subprocess.run([sys.executable, str(REPO / "scripts/bootstrap.py"), "install", "--yes",
                               "--skip-dependency-install", "--home", str(self.home), *args],
                              capture_output=True, text=True, env=env, timeout=300)

    def test_the_flag_is_optional_and_explicit(self) -> None:
        config = self.home / CONFIG
        done = self.run_bootstrap("--components", "mux")
        self.assertEqual(done.returncode, 0, done.stderr + done.stdout[-2000:])
        self.assertFalse(config.exists())
        self.assertIn("mux backend set rex|herdr", done.stdout)
        done = self.run_bootstrap("--components", "mux", "--mux-backend", "herdr")
        self.assertEqual(done.returncode, 0, done.stderr + done.stdout[-2000:])
        self.assertEqual(config.read_text(), 'backend = "herdr"\n')
        self.assertNotIn("mux backend set rex|herdr", done.stdout)
        # A later --yes run without the flag keeps the choice.
        done = self.run_bootstrap("--components", "mux")
        self.assertEqual((done.returncode, config.read_text()), (0, 'backend = "herdr"\n'), done.stderr)
        done = self.run_bootstrap("--deps-only", "--mux-backend", "rex")
        self.assertEqual(done.returncode, 1)
        self.assertIn("--mux-backend writes ~/.config/mux/config.toml; --deps-only writes no file", done.stderr)
        done = self.run_bootstrap("--components", "mux", "--mux-backend", "tmux")
        self.assertEqual(done.returncode, 2)
        self.assertIn("invalid choice: 'tmux'", done.stderr)
        self.assertEqual(config.read_text(), 'backend = "herdr"\n')


class MuxBackendTUITests(unittest.TestCase):
    ITEMS = [{"name": "mux", "section": "component", "group": "shell"},
             {"name": "zsh", "section": "component", "group": "shell"}]

    def tui(self, *, offer: bool, selected: list[str]) -> BootstrapTUI:
        return BootstrapTUI(items=self.ITEMS, component_defaults=selected, dependency_defaults=[],
                            context={"os": "linux", "package_manager": "apt"}, offer_mux_backend=offer)

    def test_the_choice_cycles_from_unset_and_is_never_forced(self) -> None:
        tui = self.tui(offer=True, selected=["mux", "zsh"])
        self.assertIsNone(tui.mux_backend)
        lines = tui.mux_backend_lines()
        self.assertIn("Mux backend outside sessions: not set (m to choose; nothing is written)", lines)
        self.assertTrue(any("On Linux, Herdr is the local terminal UI and Rex a server" in line for line in lines))
        seen = []
        for _ in range(3):
            tui.cycle_mux_backend()
            seen.append(tui.mux_backend)
        self.assertEqual(seen, ["rex", "herdr", None])

    def test_no_choice_without_the_offer_or_without_mux(self) -> None:
        for tui in (self.tui(offer=False, selected=["mux"]), self.tui(offer=True, selected=["zsh"])):
            tui.cycle_mux_backend()
            self.assertIsNone(tui.mux_backend)
            self.assertEqual(tui.mux_backend_lines(), [])


if __name__ == "__main__":
    unittest.main()
