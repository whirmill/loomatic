#!/usr/bin/env python3
"""Hermetic regressions for the general toolkit dependencies: which are defaults, how each installs.

Package-manager tools install only when missing and keep any installed version; release tools are exact,
SHA-256-verified pins. Downloads and package managers are faked; every home is temporary.
"""
from __future__ import annotations

import io
import tarfile
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

from bootstrap import BootstrapApp, load_manifest
from bootstrap_manifest import validate_manifest
from gate_python import system_path

ROOT = Path(__file__).resolve().parents[1]
MANAGERS = {"brew", "apt-get", "dnf", "yay", "pacman"}
# Default tools from the native package manager: dependency -> its package on each manager.
PACKAGE_DEFAULTS = {
    "btop": dict.fromkeys(MANAGERS, "btop"),
}


def ensure(condition: bool, message: str) -> None:
    if not condition:
        raise AssertionError(message)


def manifest() -> dict:
    return load_manifest(ROOT / "config/bootstrap.toml")


class ToolkitBootstrapTests(unittest.TestCase):
    def test_package_manager_defaults(self) -> None:
        data = manifest()
        ensure(not validate_manifest(data), f"manifest issues: {validate_manifest(data)}")
        for name, packages in PACKAGE_DEFAULTS.items():
            config = data["dependencies"][name]
            for platform, defaults in data["defaults"]["dependencies"].items():
                ensure(name in defaults, f"{name} is not a default on {platform}")
            for alias in ("base", "full"):
                ensure(name in data["aliases"]["dependencies"][alias], f"{name} missing from the {alias} alias")
            installers = config["installers"]
            ensure({key: value.get("package") for key, value in installers.items()} == packages,
                   f"{name} packages: {installers}")
            ensure(all(value["method"] == "package" for value in installers.values()), f"{name} methods: {installers}")
            # Installed only when missing; any version is kept (no pin, no floor) and --skip-package honors it.
            ensure(not {"pinned_version", "minimum_version", "managed_only"} & set(config), f"{name} is version-bound")
            ensure(config.get("skip_with_package_flag") is True and config["detect_commands"] == [name], f"{name} probe")
            with tempfile.TemporaryDirectory() as raw:
                app = BootstrapApp(repo_root=ROOT, home=Path(raw), manifest=data, dry_run=False)
                for platform, available in (("darwin", ["brew"]), ("linux", ["apt-get"]), ("linux", ["pacman"])):
                    app.platform.key = platform
                    with patch.object(app.platform, "available_installers", return_value=available):
                        ensure(app.select_dependency_installer(config)[0] == available[0], f"{name} on {available}")

    def test_lazygit_installs_its_pinned_release_where_apt_has_no_package(self) -> None:
        data = manifest()
        config = data["dependencies"]["lazygit"]
        installers = config["installers"]
        ensure(set(installers) == {"brew", "dnf", "yay", "pacman", "default"}, f"lazygit installers: {sorted(installers)}")
        default = installers["default"]
        ensure(default["method"] == "archive-release" and default["version"] == "0.67.0", f"lazygit release: {default}")
        ensure(set(default["urls"]) == {"darwin-arm64", "darwin-x64", "linux-x64", "linux-arm64"}, "lazygit platforms")
        ensure(set(default["sha256"]) == set(default["urls"].values()), "lazygit digests do not match its URLs")
        ensure(not {"pinned_version", "managed_only"} & set(config), "an installed lazygit of any version is kept")
        with tempfile.TemporaryDirectory() as raw:
            app = BootstrapApp(repo_root=ROOT, home=Path(raw), manifest=data, dry_run=False)
            for platform, available, expected in (("linux", ["apt-get"], "default"), ("linux", [], "default"),
                                                  ("linux", ["dnf"], "dnf"), ("linux", ["pacman"], "pacman"),
                                                  ("darwin", ["brew"], "brew"), ("darwin", [], "default")):
                app.platform.key = platform
                with patch.object(app.platform, "available_installers", return_value=available):
                    ensure(app.select_dependency_installer(config)[0] == expected, f"lazygit on {platform} {available}")
        url = default["urls"]["linux-x64"]
        body = b"#!/bin/sh\necho 'version=0.67.0'\n"
        buffer = io.BytesIO()
        with tarfile.open(fileobj=buffer, mode="w:gz") as archive:
            info = tarfile.TarInfo("lazygit")
            info.size, info.mode = len(body), 0o755
            archive.addfile(info, io.BytesIO(body))
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            app = BootstrapApp(repo_root=ROOT, home=home, manifest=data, dry_run=False)
            app.platform.key = "linux"
            with patch.object(app.platform, "available_installers", return_value=["apt-get"]), patch(
                    "os.uname", return_value=SimpleNamespace(machine="x86_64")), patch(
                    "bootstrap_downloads.fetch", return_value=buffer.getvalue()) as download, patch.object(
                    app.runner, "run", side_effect=AssertionError("apt-get ran")), patch.dict(
                    "os.environ", {"PATH": system_path(home / ".local/bin")}):
                app.install_dependency("lazygit")
            download.assert_called_once_with(url, sha256=default["sha256"][url])
            link = home / ".local/bin/lazygit"
            ensure(link.is_symlink() and link.resolve() == home / ".local/share/lazygit/0.67.0/lazygit", "lazygit not linked")


if __name__ == "__main__":
    unittest.main()
