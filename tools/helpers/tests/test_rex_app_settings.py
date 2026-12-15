#!/usr/bin/env python3
"""rex-app-settings applies [mac]/[ios] Rex.app settings through client actions; a fake rex CLI."""
from __future__ import annotations

import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from gate_python import system_path

ROOT = Path(__file__).resolve().parents[3]
TOOL = ROOT / "tools/helpers/bin/rex-app-settings"
MANAGED = ROOT / "dotfiles/rex/.config/rex/app-settings.toml"

FAKE_REX = """#!/bin/sh
# client ls --json prints $FAKE_CLIENTS; `-C ID do ACTION --args JSON` is logged, or refused like Rex.app.
if [ "$1" = client ]; then printf '%s\\n' "$FAKE_CLIENTS"; exit 0; fi
if [ "$1" = -C ] && [ "$3" = do ]; then
  if [ -n "${FAKE_REFUSE:-}" ]; then
    echo "Error: Rex.app is not accepting actions. Turn on Remote Control in its Settings under General." >&2
    exit 0
  fi
  printf '%s %s %s\\n' "$2" "$4" "$6" >> "$FAKE_LOG"
  exit 0
fi
exit 2
"""

MAC = "client:aaa-mac1"
IOS = "client:bbb-ios2"
CLIENTS = {"clients": [
    {"client_id": MAC, "info": {"kind": "app", "platform": "macos"}},
    {"client_id": IOS, "info": {"kind": "app", "platform": "ios"}},
    {"client_id": "client:ccc-cli", "info": {"kind": "cli", "platform": "macos"}},
    {"client_id": "client:ddd-unknown"},
]}


class RexAppSettingsTest(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = Path(tempfile.mkdtemp(prefix="rex app settings "))
        self.addCleanup(shutil.rmtree, self.tmp, True)
        bin_dir = self.tmp / "bin"
        bin_dir.mkdir()
        (bin_dir / "rex").write_text(FAKE_REX)
        (bin_dir / "rex").chmod(0o755)
        self.log = self.tmp / "log"
        self.settings = self.tmp / "app-settings.toml"
        self.settings.write_text('[mac]\n"terminal.typography.size" = 15\n"themes.dark.palette" = "x y"\n'
                                 '[ios]\n"terminal.typography.size" = 13\n')
        self.base = {"PATH": system_path(bin_dir), "HOME": str(self.tmp), "FAKE_LOG": str(self.log),
                     "FAKE_CLIENTS": json.dumps(CLIENTS), "REX_APP_SETTINGS": str(self.settings)}

    def run_tool(self, *args: str, **env: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run([sys.executable, str(TOOL), *args], env={**self.base, **env}, text=True,
                              capture_output=True, check=False)

    def logged(self) -> list[str]:
        return self.log.read_text().splitlines() if self.log.exists() else []

    def test_managed_file_sets_the_terminal_font(self) -> None:
        done = self.run_tool("show", REX_APP_SETTINGS=str(MANAGED))
        self.assertEqual(done.returncode, 0, done.stderr)
        mac = json.loads(done.stdout)["mac"]
        self.assertEqual(mac["terminal.typography.font"], "CaskaydiaCove Nerd Font Mono")
        self.assertEqual(mac["terminal.typography.size"], 15)

    def test_apply_per_platform_and_only_to_apps(self) -> None:
        done = self.run_tool("apply")
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(self.logged(), [
            f'{MAC} client.setting.terminal.typography.size {{"value": 15}}',
            f'{MAC} client.setting.themes.dark.palette {{"value": "x y"}}',
            f'{IOS} client.setting.terminal.typography.size {{"value": 13}}',
        ])

    def test_client_filter_and_dry_run(self) -> None:
        done = self.run_tool("apply", "--client", "ios2", "--dry-run")
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(done.stdout, f"{IOS}: would set terminal.typography.size = 13\n")
        self.assertEqual(self.logged(), [])
        done = self.run_tool("apply", "--client", "nope")
        self.assertEqual(done.returncode, 3)
        self.assertIn("no connected Rex app with an ID ending in nope", done.stderr)

    def test_remote_control_off_stops_that_app(self) -> None:
        done = self.run_tool("apply", FAKE_REFUSE="1")
        self.assertEqual(done.returncode, 1)
        self.assertEqual(self.logged(), [])
        # One refusal per app, not one per setting.
        self.assertEqual(done.stderr.count("Turn on Remote Control"), 2)

    def test_no_apps_and_bad_files(self) -> None:
        done = self.run_tool("apply", FAKE_CLIENTS='{"clients": []}')
        self.assertEqual(done.returncode, 3)
        self.settings.write_text('[mac]\n"x" = [1]\n')
        self.assertIn("must be a string, number or boolean", self.run_tool("show").stderr)
        self.settings.unlink()
        done = self.run_tool("apply")
        self.assertEqual(done.returncode, 1)
        self.assertIn("is missing: sync the rex component", done.stderr)
        done = self.run_tool("apply", PATH=system_path(), REX_APP_SETTINGS=str(MANAGED))
        self.assertIn("rex is not on PATH", done.stderr)
        self.assertTrue(os.access(TOOL, os.X_OK))


if __name__ == "__main__":
    unittest.main()
