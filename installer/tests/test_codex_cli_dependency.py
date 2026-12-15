#!/usr/bin/env python3
"""Hermetic Codex CLI dependency selection, installer and preservation regressions."""
from __future__ import annotations

import contextlib
import io
import json
import subprocess
import tarfile
import tempfile
import tomllib
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

from bootstrap import BootstrapApp, BootstrapError
from gate_python import system_path

REPO = Path(__file__).resolve().parents[2]
MANIFEST = tomllib.loads((REPO / "installer/manifest.toml").read_text())
TOOLBELT = [*MANIFEST["aliases"]["dependencies"]["agent-search"], *MANIFEST["aliases"]["dependencies"]["agent-shell"],
            *MANIFEST["aliases"]["dependencies"]["agent-checks"]]
CONFIG = MANIFEST["dependencies"]["codex-cli"]


def package_fixture() -> bytes:
    """A codex-package shaped archive: bin/codex plus a bundled helper."""
    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode="w:gz") as archive:
        for name, body in (("bin/codex", b"#!/bin/sh\necho codex-cli 0.177.1\n"), ("codex-path/rg", b"rg fixture")):
            info = tarfile.TarInfo(name)
            info.size = len(body)
            info.mode = 0o755
            archive.addfile(info, io.BytesIO(body))
    return buffer.getvalue()


class CodexCliDependencyTests(unittest.TestCase):
    def app(self, home: Path) -> BootstrapApp:
        return BootstrapApp(repo_root=REPO, home=home, manifest=MANIFEST, dry_run=False)

    def test_component_selects_cli_worktrunk_and_toolbelt_only_without_skip(self) -> None:
        for skip in (True, False):
            with self.subTest(skip=skip), tempfile.TemporaryDirectory() as raw:
                app = self.app(Path(raw))
                with patch.object(app, "install_dependency") as install, \
                        contextlib.redirect_stdout(io.StringIO()):
                    app.apply_install(components=["codex"], dependencies=[], skip_dependency_install=skip, deps_only=False)
                self.assertEqual([call.args[0] for call in install.call_args_list], [] if skip else ["codex-cli", "worktrunk", *TOOLBELT])

    def test_pins_agree(self) -> None:
        default = CONFIG["installers"]["default"]
        self.assertEqual(set(CONFIG["installers"]), {"default"})  # no brew cask anywhere
        self.assertEqual(default["version"], CONFIG["pinned_version"])
        self.assertEqual(set(default["urls"]), {"darwin-arm64", "darwin-x64", "linux-x64", "linux-arm64"})
        self.assertEqual(set(default["urls"].values()), set(default["sha256"]))
        for url in default["urls"].values():
            self.assertIn(f"/rust-v{default['version']}/codex-package-", url)
            self.assertRegex(default["sha256"][url], r"^[0-9a-f]{64}$")

    def test_platform_installers(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            app = self.app(Path(raw))
            default = CONFIG["installers"]["default"]
            for platform, available in (("darwin", ["brew"]), ("linux", ["apt-get", "brew"])):
                app.platform.key = platform
                with patch.object(app.platform, "available_installers", return_value=available):
                    self.assertEqual(app.select_dependency_installer(CONFIG)[0], "default")
            for platform, machine, triple in (("darwin", "arm64", "aarch64-apple-darwin"), ("darwin", "x86_64", "x86_64-apple-darwin"),
                                              ("linux", "x86_64", "x86_64-unknown-linux-musl"), ("linux", "aarch64", "aarch64-unknown-linux-musl"),
                                              ("linux", "arm64", "aarch64-unknown-linux-musl")):
                app.platform.key = platform
                with patch("os.uname", return_value=SimpleNamespace(machine=machine)):
                    self.assertTrue(app.download_url_for_host(default).endswith(f"/codex-package-{triple}.tar.gz"))

    def test_package_is_verified_kept_whole_and_linked(self) -> None:
        default = CONFIG["installers"]["default"]
        for platform, machine, host in (("linux", "x86_64", "linux-x64"), ("darwin", "arm64", "darwin-arm64")):
            with self.subTest(platform=platform), tempfile.TemporaryDirectory() as raw:
                app = self.app(Path(raw).resolve())
                app.platform.key = platform
                with patch("shutil.which", return_value=None), \
                        patch("os.uname", return_value=SimpleNamespace(machine=machine)), \
                        patch("bootstrap_downloads.fetch", return_value=package_fixture()) as fetch, \
                        contextlib.redirect_stdout(io.StringIO()):
                    app.install_dependency("codex-cli")
                url = default["urls"][host]
                fetch.assert_called_once_with(url, sha256=default["sha256"][url])
                root = app.home / ".local/share/codex" / default["version"]
                self.assertTrue((root / "codex-path/rg").is_file())
                link = app.home / ".local/bin/codex"
                self.assertTrue(link.is_symlink())
                self.assertEqual(link.resolve(), (root / "bin/codex").resolve())

    def test_standalone_link_at_another_version_is_backed_up_and_replaced(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            standalone = home / ".codex/packages/standalone/releases/0.173.0-aarch64-apple-darwin/bin/codex"
            standalone.parent.mkdir(parents=True)
            standalone.write_text("#!/bin/sh\necho 'codex-cli 0.173.0'\n")
            standalone.chmod(0o755)
            link = home / ".local/bin/codex"
            link.parent.mkdir(parents=True)
            link.symlink_to(standalone)
            app = self.app(home)
            app.platform.key = "darwin"
            with patch("os.uname", return_value=SimpleNamespace(machine="arm64")), \
                    patch("bootstrap_downloads.fetch", return_value=package_fixture()), \
                    patch.dict("os.environ", {"PATH": system_path(link.parent)}), \
                    contextlib.redirect_stdout(io.StringIO()):
                app.install_dependency("codex-cli")
            self.assertEqual(link.resolve(), home / ".local/share/codex/0.177.1/bin/codex")
            self.assertTrue(standalone.is_file())  # the standalone package itself is never touched
            backups = list(app.backup_dir.rglob("codex"))
            self.assertTrue(backups and backups[0].is_symlink() and backups[0].resolve() == standalone)

    def test_only_the_managed_pinned_copy_is_preserved(self) -> None:
        # managed_only: the pin counts only behind ~/.local/bin, linked into ~/.local/share/codex/<pin>.
        for output, managed, preserved in ((f"codex-cli {CONFIG['pinned_version']}\n", True, True),
                                           (f"codex-cli {CONFIG['pinned_version']}\n", False, False),
                                           ("codex-cli 0.173.0\n", True, False), ("codex-cli 0.171.0\n", True, False)):
            with self.subTest(output=output, managed=managed), tempfile.TemporaryDirectory() as raw:
                app = self.app(Path(raw))
                if managed:
                    binary = app.home / ".local/share/codex" / CONFIG["pinned_version"] / "bin/codex"
                    binary.parent.mkdir(parents=True)
                    binary.write_text("#!/bin/sh\n")
                    (app.home / ".local/bin").mkdir(parents=True)
                    (app.home / ".local/bin/codex").symlink_to(binary)
                with patch("shutil.which", return_value="/bin/codex"), patch.object(
                    app.runner, "run", return_value=subprocess.CompletedProcess(["codex"], 0, output, "")
                ), patch.object(app, "run_dependency_installer") as install, contextlib.redirect_stdout(io.StringIO()):
                    try:
                        app.install_dependency("codex-cli")
                    except BootstrapError:
                        pass  # the mocked installer leaves the wrong version in place
                self.assertEqual(install.called, not preserved)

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
        package = self.home / ".local/share/codex/0.177.1"
        (package / "bin").mkdir(parents=True)
        (package / "codex-package.json").write_text(json.dumps({"version": "0.177.1"}))
        (package / "bin/codex").write_text(FAKE_DAEMON_UPDATE)
        (package / "bin/codex").chmod(0o755)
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
            report = self.app.doctor(components=[], dependencies=["codex-cli"], probe_installers=False)
        daemon = report["dependencies"]["codex-cli"]["pin"]["daemon"]
        self.assertEqual((daemon["version"], daemon["exact"]), ("0.170.0", False))
        from bootstrap import print_doctor
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            print_doctor(report, "text")
        self.assertIn("app-server daemon package: 0.170.0, latest channel at", output.getvalue())
        self.assertIn("(not pinned; the codex component pins it)", output.getvalue())


if __name__ == "__main__":
    unittest.main()
