#!/usr/bin/env python3
"""The ssh component ships a neutral SSH baseline: no SSH agent is forced on any host, no ~/.ssh/config.macos is
seeded any more, and the copy earlier installs seeded is retired only while it is unmodified."""
from __future__ import annotations

import contextlib
import hashlib
import io
import os
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

import retired_paths
from bootstrap import BootstrapApp, load_manifest
from bootstrap_platforms.linux import LinuxPlatform
from bootstrap_platforms.macos import MacOSPlatform

REPO = Path(__file__).resolve().parents[2]

TEMPLATE = "ssh/.ssh/config.macos.example"  # the macOS template earlier installs copied (Linux got an empty file)
EMPTY = hashlib.sha256(b"").hexdigest()
# SHA-256 of every revision the template had, by the commit that wrote it, read from the full history before it
# was squashed: frozen literals, so the retired-paths list stays proven in a clone without that history.
SEEDED = {"b1acd01fffdea446a540a19e06188d8092709d45": "c76ea01e4c270b369ae290c96e084fc0f3efa0e4c7aeee2ca74d09a4939e2cf3"}


def active_lines(path: Path) -> list[str]:
    return [line.strip() for line in path.read_text(encoding="utf-8").splitlines()
            if line.strip() and not line.lstrip().startswith("#")]


class SshBootstrapTests(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        # Resolved: macOS temporary directories sit behind the /var link, which fingerprint retirement refuses.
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

    def test_seeded_copies_are_retired_and_an_edited_one_stays(self) -> None:
        for platform in (MacOSPlatform(), LinuxPlatform()):
            with self.subTest(platform=platform.key):
                shutil.rmtree(self.home)
                (self.home / ".ssh").mkdir(parents=True)
                seeded = self.home / ".ssh/config.macos"
                seeded.write_bytes(b"")
                app, _ = self.install(platform)
                self.assertFalse(seeded.exists(), "the seeded copy was not retired")
                self.assertEqual((app.backup_dir / ".ssh/config.macos").read_bytes(), b"")
        shutil.rmtree(self.home)
        (self.home / ".ssh").mkdir(parents=True)
        edited = b"Host extra\n  User me\n"
        (self.home / ".ssh/config.macos").write_bytes(edited)
        _, output = self.install(MacOSPlatform())
        self.assertEqual((self.home / ".ssh/config.macos").read_bytes(), edited)
        self.assertIn(f"Preserving modified retired path {self.home / '.ssh/config.macos'}", output)

    def test_every_seeded_revision_is_fingerprinted(self) -> None:
        listed = set(retired_paths.load(REPO)["ssh"]["~/.ssh/config.macos"])
        self.assertIn(EMPTY, listed)
        self.assertLessEqual(set(SEEDED.values()), listed)  # the frozen digests: proven with or without history
        # Where the template's history is in the clone, each revision's blob is one of the frozen digests.
        log = subprocess.run(["git", "log", "--format=%H", "--", TEMPLATE], cwd=REPO, capture_output=True, text=True)
        revisions = [line for line in log.stdout.split() if line]
        digests = {}
        for revision in revisions if log.returncode == 0 else []:
            shown = subprocess.run(["git", "show", f"{revision}:{TEMPLATE}"], cwd=REPO, capture_output=True)
            if shown.returncode == 0:  # the deleting commit has no blob
                digests[revision] = hashlib.sha256(shown.stdout).hexdigest()
        self.assertLessEqual(set(digests.values()), set(SEEDED.values()), digests)


if __name__ == "__main__":
    unittest.main()
