#!/usr/bin/env python3
"""Codex's update checks and the app-server daemon's package pin (the codex component), hermetic.

The Codex CLI itself comes from installer/mise.toml since #171 (test_package_lists.py); these tests kept from
test_codex_cli_dependency.py cover what the codex component still does around it.
"""
from __future__ import annotations

import contextlib
import io
import json
import tempfile
import tomllib
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

from bootstrap import BootstrapApp, BootstrapError
from gate_python import system_path
from fixture_tree import fixture_repo

REPO = fixture_repo()  # never the checkout's trees (#228)
MANIFEST = tomllib.loads((REPO / "installer/manifest.toml").read_text())
# Where an explicit install puts the pinned codex-package (mise's install of aqua:openai/codex), linked from
# ~/.local/bin/codex.
MISE_PACKAGE = ".local/share/mise/installs/aqua-openai-codex/0.177.1"


class CodexUpdateCheckTests(unittest.TestCase):
    def app(self, home: Path) -> BootstrapApp:
        return BootstrapApp(repo_root=REPO, home=home, manifest=MANIFEST, dry_run=False)

    def test_update_checks_are_off(self) -> None:
        # codex-rs/config/src/config_toml.rs: check_for_update_on_startup gates the CLI update prompt.
        baseline = tomllib.loads((REPO / "dotfiles/codex/.codex/config.toml").read_text())
        self.assertIs(baseline["check_for_update_on_startup"], False)
        # codex-rs/app-server-daemon/README.md: the daemon updater reads updater.autoUpdateEnabled.
        with tempfile.TemporaryDirectory() as raw:
            app = self.app(Path(raw))
            target = app.home / ".codex/app-server-daemon/settings.json"
            with contextlib.redirect_stdout(io.StringIO()):
                app.disable_codex_daemon_updater()
            self.assertEqual(json.loads(target.read_text()), {"updater": {"autoUpdateEnabled": False}})
            self.assertEqual(target.stat().st_mode & 0o777, 0o600)
            target.write_text(json.dumps({"remoteControlEnabled": True, "shutdownGraceSeconds": 30,
                                          "updater": {"autoUpdateEnabled": True, "updateIntervalMinutes": 120}}))
            with contextlib.redirect_stdout(io.StringIO()):
                app.disable_codex_daemon_updater()
            self.assertEqual(json.loads(target.read_text()), {"remoteControlEnabled": True, "shutdownGraceSeconds": 30,
                                                              "updater": {"autoUpdateEnabled": False, "updateIntervalMinutes": 120}})
            before = target.stat().st_mtime_ns
            app.disable_codex_daemon_updater()  # idempotent: no rewrite
            self.assertEqual(target.stat().st_mtime_ns, before)
            for invalid in ("not json", "[]", '{"updater": true}'):
                target.write_text(invalid)
                with self.assertRaises(BootstrapError):
                    app.disable_codex_daemon_updater()
                self.assertEqual(target.read_text(), invalid)
            target.unlink()
            target.symlink_to(app.home / "elsewhere.json")
            with self.assertRaises(BootstrapError):
                app.disable_codex_daemon_updater()

FAKE_DAEMON_UPDATE = """#!/bin/sh
# Simulates `codex app-server daemon update --from-cli --yes` from a pinned package.
echo "$CODEX_HOME $*" > "$CODEX_HOME/../update-args"
[ -f "$CODEX_HOME/../fail" ] && { echo "daemon update refused" >&2; exit 1; }
root="$CODEX_HOME/packages/app-server-daemon"
release="$root/releases/local-abc-aarch64-apple-darwin"
mkdir -p "$release/bin"
printf '{"version": "0.177.1"}' > "$release/codex-package.json"
ln -sfn "$release" "$root/current"
rm -f "$root/auto-update-version"
"""


class CodexDaemonPinTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.home = Path(self.tmp.name).resolve()
        self.app = BootstrapApp(repo_root=REPO, home=self.home, manifest=MANIFEST, dry_run=False)
        self.codex = self.home / ".codex"
        # Never reach a real codex on the host PATH: only fixture packages may run.
        self.path = patch.dict("os.environ", {"PATH": system_path()})
        self.path.start()

    def tearDown(self) -> None:
        self.path.stop()
        self.tmp.cleanup()

    def daemon(self, version: str = "0.170.0", *, latest: bool = True, legacy: bool = False) -> Path:
        root = self.codex / ("packages/standalone" if legacy else "packages/app-server-daemon")
        release = root / f"releases/{version}-aarch64-apple-darwin"
        (release / "bin").mkdir(parents=True)
        (release / "codex-package.json").write_text(json.dumps({"version": version, "target": "aarch64-apple-darwin"}))
        (root / "current").symlink_to(release)
        if latest:
            (root / "auto-update-version").write_text(f"{version}-aarch64-apple-darwin\n")
        state = self.codex / "app-server-daemon"
        state.mkdir(parents=True, exist_ok=True)
        (state / ("app-server.pid" if legacy else "daemon-updater.pid")).write_text("{}")
        return release

    def pinned_package(self) -> Path:
        package = self.home / MISE_PACKAGE
        (package / "bin").mkdir(parents=True)
        (package / "codex-package.json").write_text(json.dumps({"version": "0.177.1"}))
        (package / "bin/codex").write_text(FAKE_DAEMON_UPDATE)
        (package / "bin/codex").chmod(0o755)
        (self.home / ".local/bin").mkdir(parents=True)
        (self.home / ".local/bin/codex").symlink_to(package / "bin/codex")
        return package

    def pin(self, *, real: bool = True) -> str:
        output = io.StringIO()
        account = SimpleNamespace(pw_dir=str(self.home if real else self.home / "elsewhere"))
        with patch("pwd.getpwuid", return_value=account), contextlib.redirect_stdout(output):
            self.app.pin_codex_daemon()
        return output.getvalue()

    def test_no_daemon_is_left_alone_and_never_started(self) -> None:
        self.pinned_package()
        (self.codex / "app-server-daemon").mkdir(parents=True)
        (self.codex / "app-server-daemon/settings.json").write_text('{"updater": {"autoUpdateEnabled": false}}')
        self.assertIsNone(self.app.codex_daemon_state())
        self.assertEqual(self.pin(), "")
        self.assertFalse((self.home / "update-args").exists())

    def test_latest_channel_daemon_is_backed_up_and_pinned_once(self) -> None:
        old = self.daemon()
        package = self.pinned_package()
        # The pinned package is the one ~/.local/bin/codex links into (mise's install of the installer/mise.toml pin).
        self.assertEqual(self.app.pinned_codex_package(), package)
        state = self.app.codex_daemon_state()
        self.assertEqual((state["version"], state["follows_latest"], state["exact"]), ("0.170.0", True, False))
        log = self.pin()
        self.assertEqual((self.home / "update-args").read_text().split(),
                         [str(self.codex), "app-server", "daemon", "update", "--from-cli", "--yes"])
        self.assertIn(f"Pinning the Codex app-server daemon package (0.170.0 on the latest channel) to 0.177.1 from {package}", log)
        self.assertIn("Codex app-server daemon package pinned: 0.177.1", log)
        state = self.app.codex_daemon_state()
        self.assertEqual((state["version"], state["follows_latest"], state["exact"]), ("0.177.1", False, True))
        backup = self.app.backup_dir / ".codex/packages/app-server-daemon"
        self.assertTrue((backup / "releases" / old.name / "codex-package.json").is_file())
        self.assertTrue((backup / "current").is_symlink())
        self.assertTrue(old.is_dir())  # the bootstrap itself removes nothing
        (self.home / "update-args").unlink()
        self.assertEqual(self.pin(), "")  # idempotent
        self.assertFalse((self.home / "update-args").exists())

    def test_pinned_version_still_on_the_latest_channel_is_reselected(self) -> None:
        self.daemon("0.177.1", latest=True)
        self.pinned_package()
        self.assertFalse(self.app.codex_daemon_state()["exact"])
        self.pin()
        self.assertTrue(self.app.codex_daemon_state()["exact"])

    def test_legacy_daemon_on_the_standalone_package_is_migrated(self) -> None:
        self.daemon("0.177.1", latest=True, legacy=True)
        self.pinned_package()
        state = self.app.codex_daemon_state()
        self.assertEqual(state["package"], str(self.codex / "packages/standalone"))
        self.assertFalse(state["exact"])
        self.pin()
        self.assertTrue(self.app.codex_daemon_state()["exact"])

    def test_temporary_home_dry_run_files_only_and_missing_package_do_not_run(self) -> None:
        self.daemon()
        self.assertIn("only the real home's daemon is changed", self.pin(real=False))
        self.app.runner.dry_run = True
        self.assertIn("Would pin the Codex app-server daemon package", self.pin())
        self.app.runner.dry_run = False
        self.app.skip_dependency_install = True
        self.assertIn("files-only syncs leave the daemon alone", self.pin())
        self.app.skip_dependency_install = False
        self.assertIn("WARNING: no complete Codex 0.177.1 package", self.pin())
        self.assertFalse((self.home / "update-args").exists())
        self.assertFalse(self.app.backup_dir.exists())

    def test_failure_keeps_the_backup_and_says_how_to_restore(self) -> None:
        self.daemon()
        self.pinned_package()
        (self.home / "fail").write_text("")
        log = self.pin()
        backup = self.app.backup_dir / ".codex/packages/app-server-daemon"
        self.assertIn("WARNING: pinning the Codex app-server daemon package failed (exit 1; now 0.170.0): daemon update refused", log)
        self.assertIn(f"cp -a {backup} {self.codex / 'packages/app-server-daemon'}", log)
        self.assertTrue((backup / "current").is_symlink())

    def test_doctor_reports_the_daemon_package_next_to_the_codex_pin(self) -> None:
        self.daemon()
        with patch("shutil.which", return_value=None), contextlib.redirect_stdout(io.StringIO()):
            report = self.app.doctor(components=["codex"], dependencies=[], probe_installers=False)
        daemon = report["components"]["codex"]["daemon"]
        self.assertEqual((daemon["version"], daemon["exact"]), ("0.170.0", False))
        from bootstrap import print_doctor
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            print_doctor(report, "text")
        self.assertIn("app-server daemon package: 0.170.0, latest channel at", output.getvalue())
        self.assertIn("(not pinned; the codex component pins it)", output.getvalue())


if __name__ == "__main__":
    unittest.main()
