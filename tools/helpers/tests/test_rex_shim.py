#!/usr/bin/env python3
"""The rex shim runs the CLI matching the server: $REX_BIN_DIR, $REX_APP, the server copy, then the app bundles."""
from __future__ import annotations

import os
import subprocess
import tempfile
import unittest
from pathlib import Path
from gate_python import system_path

ROOT = Path(__file__).resolve().parents[3]
SHIM = ROOT / "tools/helpers/bin/rex"
BUNDLED = "Contents/Helpers/Rex Server.rex/Contents/MacOS/rex"
# Where Rex.app installs the server it runs (and REX_BIN_DIR points), under HOME.
SERVER_COPY = "Library/Application Support/com.superlogical.rex/RexServer/Versions/Current/Rex Server.app/Contents/MacOS/rex"


def fake_cli(path: Path, name: str) -> Path:
    """An executable that prints its name and arguments, one per line."""
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(f'#!/bin/sh\necho {name}\nfor a in "$@"; do echo "$a"; done\n')
    path.chmod(0o755)
    return path


class RexShimTest(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = Path(tempfile.mkdtemp(prefix="rex shim "))
        self.addCleanup(lambda: subprocess.run(["rm", "-rf", str(self.tmp)], check=False))
        self.home = self.tmp / "home"
        self.home.mkdir()
        # A copy whose system location is inside the test, so the real /Applications/Rex.app never answers.
        self.system = self.tmp / "System Applications/Rex.app"
        self.shim = self.tmp / "bin/rex"
        self.shim.parent.mkdir()
        text = SHIM.read_text()
        self.assertEqual(text.count('"/Applications/Rex.app/'), 1)
        self.shim.write_text(text.replace('"/Applications/Rex.app/', f'"{self.system}/'))
        self.shim.chmod(0o755)

    def run_shim(self, *args: str, **env: str) -> subprocess.CompletedProcess[str]:
        base = {"PATH": system_path(), "HOME": str(self.home)}
        return subprocess.run([str(self.shim), *args], env={**base, **env}, text=True, capture_output=True, check=False)

    def lines(self, *args: str, **env: str) -> list[str]:
        done = self.run_shim(*args, **env)
        self.assertEqual(done.returncode, 0, done.stderr)
        return done.stdout.splitlines()

    def test_rex_bin_dir_wins_and_passes_arguments_verbatim(self) -> None:
        fake_cli(self.system / BUNDLED, "system")
        fake_cli(self.tmp / "rex bin/rex", "server")
        self.assertEqual(self.lines("capture", "--trim", "a b", "", REX_BIN_DIR=str(self.tmp / "rex bin")),
                         ["server", "capture", "--trim", "a b", ""])

    def test_order_rex_app_then_server_copy_then_user_then_system(self) -> None:
        fake_cli(self.system / BUNDLED, "system")
        self.assertEqual(self.lines("ls"), ["system", "ls"])
        fake_cli(self.home / "Applications/Rex.app" / BUNDLED, "user")
        self.assertEqual(self.lines("ls"), ["user", "ls"])
        fake_cli(self.home / SERVER_COPY, "server")
        self.assertEqual(self.lines("ls"), ["server", "ls"])
        fake_cli(self.tmp / "Custom Rex.app" / BUNDLED, "custom")
        self.assertEqual(self.lines("ls", REX_APP=str(self.tmp / "Custom Rex.app")), ["custom", "ls"])
        # A REX_BIN_DIR without a CLI (a stale variable) falls through.
        self.assertEqual(self.lines("ls", REX_BIN_DIR=str(self.tmp / "missing")), ["server", "ls"])

    def test_never_runs_itself_again(self) -> None:
        fake_cli(self.system / BUNDLED, "system")
        self.assertEqual(self.lines("ls", REX_BIN_DIR=str(self.shim.parent)), ["system", "ls"])
        link = self.tmp / "linked/rex"
        link.parent.mkdir()
        os.symlink(self.shim, link)
        self.assertEqual(self.lines("ls", REX_BIN_DIR=str(link.parent)), ["system", "ls"])

    def test_missing_rex_app_fails_clearly(self) -> None:
        done = self.run_shim("ls")
        self.assertEqual(done.returncode, 127)
        self.assertEqual(done.stdout, "")
        self.assertIn("no Rex CLI found", done.stderr)


if __name__ == "__main__":
    unittest.main()
