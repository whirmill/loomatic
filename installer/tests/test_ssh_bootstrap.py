#!/usr/bin/env python3
"""The ssh component ships a neutral SSH baseline: no SSH agent is forced on any host, and no ~/.ssh/config.macos is
seeded any more (a copy earlier installs seeded is removed by hand: docs/cleanup.md)."""
from __future__ import annotations

import contextlib
import io
import os
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

from bootstrap import BootstrapApp, load_manifest
from bootstrap_platforms.linux import LinuxPlatform
from bootstrap_platforms.macos import MacOSPlatform

REPO = Path(__file__).resolve().parents[2]

TEMPLATE = "ssh/.ssh/config.macos.example"  # the macOS template earlier installs copied (Linux got an empty file)

def active_lines(path: Path) -> list[str]:
    return [line.strip() for line in path.read_text(encoding="utf-8").splitlines()
            if line.strip() and not line.lstrip().startswith("#")]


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

    def test_templates_force_no_agent_and_no_personal_alias(self) -> None:
        hosts = {"dotfiles/ssh/.ssh/config": {"*"}, "dotfiles/ssh/.ssh/config.local.example": {"example-ec2"}}
        for relative, expected in hosts.items():
            with self.subTest(relative):
                lines = active_lines(REPO / relative)
                self.assertFalse([line for line in lines if line.lower().startswith("identityagent")
                                  and line.split(None, 1)[1].strip('"').lower() != "none"], lines)
                self.assertFalse([line for line in lines if "1password" in line.lower()], lines)
                named = {host for line in lines if line.lower().startswith("host ") for host in line.split()[1:]}
                self.assertEqual(named, expected)
        self.assertFalse((REPO / TEMPLATE).exists())

    def test_fresh_install_seeds_no_platform_ssh_config(self) -> None:
        for platform in (MacOSPlatform(), LinuxPlatform()):
            with self.subTest(platform=platform.key):
                shutil.rmtree(self.home)
                self.home.mkdir()
                self.install(platform)
                self.assertEqual((self.home / ".ssh/config").read_bytes(), (REPO / "dotfiles/ssh/.ssh/config").read_bytes())
                self.assertTrue((self.home / ".ssh/config.local").exists())
                self.assertFalse((self.home / ".ssh/config.macos").exists())

    @unittest.skipUnless(shutil.which("ssh"), "needs OpenSSH")
    def test_installed_config_uses_no_agent_override(self) -> None:
        self.install(MacOSPlatform())
        config = self.home / ".ssh/config"
        text = config.read_text(encoding="utf-8").replace("~/.ssh/", f"{self.home / '.ssh'}/")
        config.write_text(text, encoding="utf-8")
        for host in ("github.com", "example.org"):
            with self.subTest(host=host):
                output = subprocess.run(["ssh", "-G", "-F", str(config), host], env=os.environ | {"HOME": str(self.home)},
                                        check=True, capture_output=True, text=True).stdout
                values = dict(line.split(" ", 1) for line in output.splitlines() if " " in line)
                self.assertNotIn("identityagent", values)
                self.assertEqual(values.get("hostname"), host)



if __name__ == "__main__":
    unittest.main()
