#!/usr/bin/env python3
"""The zsh component's platform-scoped files: an empty ~/.hushlogin on macOS only (#275), so login(1) prints no
"Last login" line when a terminal opens a login shell. Temporary homes; the component's file sync runs in process."""
from __future__ import annotations

import contextlib
import io
import tempfile
import unittest
from pathlib import Path

from bootstrap import BootstrapApp, load_manifest
from fixture_tree import fixture_repo

REPO = fixture_repo()  # never the checkout's trees (#228)
MANIFEST = load_manifest(REPO / "installer/manifest.toml")


class ZshHushloginTests(unittest.TestCase):
    def sync(self, platform: str, existing: bytes | None = None) -> Path:
        """The temporary home after the zsh component's file sync on platform; existing seeds ~/.hushlogin first."""
        raw = tempfile.TemporaryDirectory()
        self.addCleanup(raw.cleanup)
        home = Path(raw.name).resolve()
        if existing is not None:
            (home / ".hushlogin").write_bytes(existing)
        app = BootstrapApp(repo_root=REPO, home=home, manifest=MANIFEST, dry_run=False)
        app.platform.key = platform
        with contextlib.redirect_stdout(io.StringIO()):
            app.sync_component_files("zsh")
        self.assertTrue((home / ".zshrc").is_file(), "the zsh component's other files synced")
        self.backup_dir = app.backup_dir
        return home

    def test_macos_sync_places_an_empty_hushlogin(self) -> None:
        hushlogin = self.sync("darwin") / ".hushlogin"
        self.assertTrue(hushlogin.is_file() and not hushlogin.is_symlink(), "macOS sync placed no ~/.hushlogin")
        self.assertEqual(hushlogin.read_bytes(), b"")

    def test_linux_sync_places_no_hushlogin(self) -> None:
        self.assertFalse((self.sync("linux") / ".hushlogin").exists(), "a Linux sync placed ~/.hushlogin")

    def test_macos_sync_backs_up_a_non_empty_hushlogin(self) -> None:
        home = self.sync("darwin", existing=b"user text\n")
        self.assertEqual((home / ".hushlogin").read_bytes(), b"")
        self.assertEqual((self.backup_dir / ".hushlogin").read_bytes(), b"user text\n", "no backup of the user's file")

    def test_linux_sync_leaves_a_user_hushlogin_alone(self) -> None:
        self.assertEqual((self.sync("linux", existing=b"mine\n") / ".hushlogin").read_bytes(), b"mine\n")


if __name__ == "__main__":
    unittest.main()
