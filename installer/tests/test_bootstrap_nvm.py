#!/usr/bin/env python3
"""Hermetic tests for nvm pin enforcement and manifest pinning (issue #58)."""
from __future__ import annotations

import contextlib
import io
import os
import shlex
import tempfile
import unittest
from collections.abc import Iterator
from pathlib import Path
from unittest.mock import patch

from bootstrap import BootstrapApp, load_manifest
from bootstrap_manifest import validate_manifest
from gate_python import system_path

REPO = Path(__file__).resolve().parents[2]
MANIFEST = load_manifest(REPO / "installer/manifest.toml")
NVM_CONFIG = MANIFEST["dependencies"]["nvm"]
NVM_INSTALLER = NVM_CONFIG["installers"]["default"]

# Previous v0.41.0 pin values; the v0.42.0 bump must update both revision and digest.
PREVIOUS_V0410_REVISION = "4e8758a801eea9479b32a904f31093e410ddaba4"
PREVIOUS_V0410_SHA256 = "045932fe05f0d4247c946f2ec0ec4026dbfd8ce88a5f67ea28d8ea833227f48b"


def manifest_nvm_pin() -> str:
    return str(NVM_INSTALLER["version"]).lstrip("v")


def next_minor_version(version: str) -> str:
    major, minor, *_rest = version.split(".")
    return f"{int(major)}.{int(minor) + 1}.0"


def fake_nvm_sh(version: str, *, marker: str = "") -> str:
    comment = f"# {marker}\n" if marker else ""
    return (
        f"{comment}"
        "nvm() {\n"
        '  if [ "${1-}" = "--version" ] || [ "${1-}" = "-v" ]; then\n'
        f"    printf '%s\\n' {shlex.quote(version)}\n"
        "    return 0\n"
        "  fi\n"
        "  return 0\n"
        "}\n"
    )


def fake_install_script(log_path: Path, installed_version: str) -> bytes:
    """A hermetic nvm install.sh stand-in that records env vars and writes a pinned fake nvm.sh."""
    return (
        "#!/usr/bin/env bash\n"
        "set -eu\n"
        f"cat > {shlex.quote(str(log_path))} <<EOF\n"
        "PROFILE=${PROFILE-}\n"
        "NVM_DIR=${NVM_DIR-}\n"
        "EOF\n"
        'mkdir -p "$NVM_DIR"\n'
        'rm -f "$NVM_DIR/nvm.sh"\n'
        'cat > "$NVM_DIR/nvm.sh" <<\'NVM_EOF\'\n'
        f"{fake_nvm_sh(installed_version)}"
        "NVM_EOF\n"
        'chmod 644 "$NVM_DIR/nvm.sh"\n'
    ).encode("utf-8")


def parse_env_log(log_path: Path) -> dict[str, str]:
    values: dict[str, str] = {}
    for line in log_path.read_text(encoding="utf-8").splitlines():
        key, _, value = line.partition("=")
        values[key] = value
    return values


def write_executable(path: Path, body: str) -> Path:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(body, encoding="utf-8")
    path.chmod(0o755)
    return path


class BootstrapNvmTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.base = Path(self.tmp.name).resolve()
        self.home = self.base / "home"
        self.home.mkdir()
        self.caller_home = self.base / "caller-home"
        self.caller_home.mkdir()
        self.tools = self.base / "tools/bin"
        # nvm requires curl; keep curl present hermetically so no package manager runs.
        write_executable(self.tools / "curl", "#!/bin/sh\nexit 0\n")
        self.log_path = self.base / "nvm-installer.log"

    def tearDown(self) -> None:
        nvm_script = self.home / ".nvm/nvm.sh"
        if nvm_script.exists():
            with contextlib.suppress(OSError):
                nvm_script.chmod(0o644)
        self.tmp.cleanup()

    def write_nvm(self, content: str, *, home: Path | None = None) -> Path:
        target = (home or self.home) / ".nvm/nvm.sh"
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(content, encoding="utf-8")
        return target

    def app(self, *, home: Path | None = None, dry_run: bool = False) -> BootstrapApp:
        return BootstrapApp(repo_root=REPO, home=home or self.home, manifest=MANIFEST, dry_run=dry_run)

    @contextlib.contextmanager
    def isolated_env(self) -> Iterator[None]:
        env = dict(os.environ)
        env["PATH"] = system_path(self.tools)
        env["HOME"] = str(self.caller_home)
        env.pop("NVM_DIR", None)
        with patch.dict("os.environ", env, clear=True), \
                patch("urllib.request.urlopen", side_effect=AssertionError("unexpected network call")):
            yield

    def test_manifest_pins_nvm_v0420_with_immutable_revision_and_digest(self) -> None:
        self.assertEqual(validate_manifest(MANIFEST), [])
        self.assertEqual(NVM_CONFIG["requires"], ["curl"])
        self.assertEqual(NVM_INSTALLER["method"], "nvm-install-script")
        self.assertEqual(NVM_INSTALLER["version"], "v0.42.0")

        revision = str(NVM_INSTALLER.get("revision", ""))
        sha256 = str(NVM_INSTALLER.get("sha256", ""))
        url = str(NVM_INSTALLER.get("url", ""))

        self.assertRegex(revision, r"^[0-9a-f]{40}$")
        self.assertNotEqual(revision, PREVIOUS_V0410_REVISION)
        self.assertRegex(sha256, r"^[0-9a-f]{64}$")
        self.assertNotEqual(sha256, PREVIOUS_V0410_SHA256)
        self.assertEqual(url, f"https://raw.githubusercontent.com/nvm-sh/nvm/{revision}/install.sh")

    def test_older_nvm_is_not_present_and_runs_pinned_installer(self) -> None:
        pin = manifest_nvm_pin()
        # Includes 0.9.0 to catch lexicographical version comparisons ("0.9.0" > "0.42.0" as strings).
        cases = (("0.40.6", "darwin"), ("0.40.6", "linux"), ("0.9.0", "linux"))
        for index, (version, platform) in enumerate(cases):
            with self.subTest(version=version, platform=platform):
                home = self.base / f"home-older-{index}-{platform}"
                home.mkdir()
                log_path = self.base / f"nvm-older-{index}-{platform}.log"
                self.write_nvm(fake_nvm_sh(version), home=home)
                app = self.app(home=home)
                app.platform.key = platform
                script = fake_install_script(log_path, pin)

                with self.isolated_env(), \
                        patch("bootstrap_downloads.fetch", return_value=script) as fetch, \
                        contextlib.redirect_stdout(io.StringIO()):
                    self.assertFalse(app.is_dependency_present("nvm", NVM_CONFIG))
                    app.install_dependency("nvm")
                    app.invalidate_dependency_probe("nvm")
                    present_after = app.is_dependency_present("nvm", NVM_CONFIG)

                fetch.assert_called_once_with(NVM_INSTALLER["url"], sha256=NVM_INSTALLER["sha256"])
                self.assertTrue(log_path.is_file(), "nvm installer script did not run")
                logged = parse_env_log(log_path)
                self.assertEqual(logged.get("PROFILE"), "/dev/null")
                self.assertEqual(logged.get("NVM_DIR"), str(home / ".nvm"))
                self.assertTrue(present_after)

    def test_nvm_at_or_above_pin_is_left_alone(self) -> None:
        pin = manifest_nvm_pin()
        above = next_minor_version(pin)
        for label, version in (("at-pin", pin), ("above-pin", above)):
            with self.subTest(label=label, version=version):
                home = self.base / f"home-{label}"
                home.mkdir()
                nvm_script = self.write_nvm(fake_nvm_sh(version, marker=f"keep-{label}"), home=home)
                original = nvm_script.read_bytes()
                app = self.app(home=home)

                with self.isolated_env(), \
                        patch("bootstrap_downloads.fetch", side_effect=AssertionError("should not download")), \
                        contextlib.redirect_stdout(io.StringIO()):
                    self.assertTrue(app.is_dependency_present("nvm", NVM_CONFIG))
                    app.install_dependency("nvm")

                self.assertEqual(nvm_script.read_bytes(), original)

    def test_broken_nvm_script_triggers_installer(self) -> None:
        pin = manifest_nvm_pin()
        cases = (
            ("syntax-error", "if then fi ((\n"),
            ("empty", ""),
            ("failing-version", "nvm() { return 1; }\n"),
            ("unparseable-version", "nvm() { printf 'not-a-version\\n'; }\n"),
        )
        for label, body in cases:
            with self.subTest(case=label):
                home = self.base / f"home-broken-{label}"
                home.mkdir()
                log_path = self.base / f"nvm-broken-{label}.log"
                self.write_nvm(body, home=home)
                app = self.app(home=home)
                script = fake_install_script(log_path, pin)

                with self.isolated_env(), \
                        patch("bootstrap_downloads.fetch", return_value=script) as fetch, \
                        contextlib.redirect_stdout(io.StringIO()):
                    self.assertFalse(app.is_dependency_present("nvm", NVM_CONFIG))
                    app.install_dependency("nvm")
                    app.invalidate_dependency_probe("nvm")
                    present_after = app.is_dependency_present("nvm", NVM_CONFIG)

                fetch.assert_called_once_with(NVM_INSTALLER["url"], sha256=NVM_INSTALLER["sha256"])
                self.assertTrue(log_path.is_file(), f"nvm installer did not run for {label}")
                logged = parse_env_log(log_path)
                self.assertEqual(logged.get("PROFILE"), "/dev/null")
                self.assertEqual(logged.get("NVM_DIR"), str(home / ".nvm"))
                self.assertTrue(present_after)

    def test_unreadable_nvm_script_triggers_installer(self) -> None:
        pin = manifest_nvm_pin()
        nvm_script = self.write_nvm(fake_nvm_sh(pin))
        nvm_script.chmod(0o000)
        if os.access(nvm_script, os.R_OK):
            nvm_script.chmod(0o644)
            self.skipTest("running as a user that reads mode-000 files")

        app = self.app()
        script = fake_install_script(self.log_path, pin)
        try:
            with self.isolated_env(), \
                    patch("bootstrap_downloads.fetch", return_value=script) as fetch, \
                    contextlib.redirect_stdout(io.StringIO()):
                self.assertFalse(app.is_dependency_present("nvm", NVM_CONFIG))
                app.install_dependency("nvm")
                app.invalidate_dependency_probe("nvm")
                present_after = app.is_dependency_present("nvm", NVM_CONFIG)
        finally:
            if nvm_script.exists():
                with contextlib.suppress(OSError):
                    nvm_script.chmod(0o644)

        fetch.assert_called_once_with(NVM_INSTALLER["url"], sha256=NVM_INSTALLER["sha256"])
        self.assertTrue(self.log_path.is_file(), "nvm installer did not run for unreadable nvm.sh")
        logged = parse_env_log(self.log_path)
        self.assertEqual(logged.get("PROFILE"), "/dev/null")
        self.assertEqual(logged.get("NVM_DIR"), str(self.home / ".nvm"))
        self.assertTrue(present_after)

    def test_dry_run_runs_nothing(self) -> None:
        scenarios = (
            ("missing", None),
            ("older", fake_nvm_sh("0.40.6", marker="keep-dry-run-older")),
            ("broken", "if then fi ((\n"),
        )
        for label, body in scenarios:
            with self.subTest(case=label):
                home = self.base / f"home-dry-{label}"
                home.mkdir()
                nvm_script = self.write_nvm(body, home=home) if body is not None else home / ".nvm/nvm.sh"
                original = nvm_script.read_bytes() if body is not None else None
                app = self.app(home=home, dry_run=True)

                with self.isolated_env(), \
                        patch("bootstrap_downloads.fetch", side_effect=AssertionError("dry run fetched")) as fetch, \
                        contextlib.redirect_stdout(io.StringIO()):
                    app.install_dependency("nvm")

                fetch.assert_not_called()
                if original is None:
                    self.assertFalse(nvm_script.exists())
                else:
                    self.assertEqual(nvm_script.read_bytes(), original)

        # Calling the installer dispatch directly under dry_run also fetches and runs nothing.
        home = self.base / "home-dry-direct"
        home.mkdir()
        nvm_script = self.write_nvm(fake_nvm_sh("0.40.6", marker="keep-dry-direct"), home=home)
        original = nvm_script.read_bytes()
        app = self.app(home=home, dry_run=True)
        with self.isolated_env(), \
                patch("bootstrap_downloads.fetch", side_effect=AssertionError("dry run fetched")) as fetch, \
                contextlib.redirect_stdout(io.StringIO()):
            app.run_dependency_installer("nvm", "default", NVM_INSTALLER)
        fetch.assert_not_called()
        self.assertEqual(nvm_script.read_bytes(), original)

    def test_missing_nvm_runs_pinned_installer(self) -> None:
        pin = manifest_nvm_pin()
        app = self.app()
        script = fake_install_script(self.log_path, pin)

        with self.isolated_env(), \
                patch("bootstrap_downloads.fetch", return_value=script) as fetch, \
                contextlib.redirect_stdout(io.StringIO()):
            self.assertFalse(app.is_dependency_present("nvm", NVM_CONFIG))
            app.install_dependency("nvm")
            app.invalidate_dependency_probe("nvm")
            present_after = app.is_dependency_present("nvm", NVM_CONFIG)

        fetch.assert_called_once_with(NVM_INSTALLER["url"], sha256=NVM_INSTALLER["sha256"])
        self.assertTrue(self.log_path.is_file(), "nvm installer did not run when ~/.nvm/nvm.sh was absent")
        logged = parse_env_log(self.log_path)
        self.assertEqual(logged.get("PROFILE"), "/dev/null")
        self.assertEqual(logged.get("NVM_DIR"), str(self.home / ".nvm"))
        self.assertTrue(present_after)


if __name__ == "__main__":
    unittest.main()
