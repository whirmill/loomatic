#!/usr/bin/env python3
"""The ssh component installs the SSH baseline and seeds config.local, and no ~/.ssh/config.macos any more (a copy
earlier installs seeded is removed by hand: docs/cleanup.md). On the fixture repository (fixture_tree.py); that the
real baseline forces no SSH agent: tests/repo/test_installer_sources.py."""
from __future__ import annotations

import contextlib
import io
import shutil
import tempfile
import unittest
from pathlib import Path

from bootstrap import BootstrapApp, load_manifest
from bootstrap_platforms.linux import LinuxPlatform
from bootstrap_platforms.macos import MacOSPlatform
from fixture_tree import fixture_repo

REPO = fixture_repo()


class SshBootstrapTests(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        # Resolved: macOS temporary directories sit behind the /var link.
        self.home = Path(self._tmp.name).resolve() / "home"
        self.home.mkdir()

    def tearDown(self) -> None:
        self._tmp.cleanup()

    def install(self, platform: object) -> tuple[BootstrapApp, str]:
        app = BootstrapApp(repo_root=REPO, home=self.home, manifest=load_manifest(REPO / "installer/manifest.toml"),
                           dry_run=False)
        app.platform = platform  # type: ignore[assignment]
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            app.apply_install(components=["ssh"], dependencies=[], skip_dependency_install=True, deps_only=False)
        return app, output.getvalue()

    def test_fresh_install_seeds_no_platform_ssh_config(self) -> None:
        for platform in (MacOSPlatform(), LinuxPlatform()):
            with self.subTest(platform=platform.key):
                shutil.rmtree(self.home)
                self.home.mkdir()
                self.install(platform)
                self.assertEqual((self.home / ".ssh/config").read_bytes(), (REPO / "dotfiles/ssh/.ssh/config").read_bytes())
                self.assertTrue((self.home / ".ssh/config.local").exists())
                self.assertFalse((self.home / ".ssh/config.macos").exists())



if __name__ == "__main__":
    unittest.main()
