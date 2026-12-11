#!/usr/bin/env python3
"""Validate package-list batching without invoking package managers."""
from __future__ import annotations

import io
import unittest
from contextlib import redirect_stdout
from pathlib import Path
from unittest.mock import patch

from bootstrap import BootstrapApp, BootstrapError
from bootstrap_platforms.linux import LinuxPlatform
from bootstrap_platforms.macos import MacOSPlatform


class PackageBatchingTests(unittest.TestCase):
    def test_package_argv(self) -> None:
        cases = (
            (LinuxPlatform(), "apt-get", ["sudo", "apt-get", "install", "-y"]),
            (LinuxPlatform(), "dnf", ["sudo", "dnf", "install", "-y"]),
            (LinuxPlatform(), "pacman", ["sudo", "pacman", "-S", "--noconfirm"]),
            (LinuxPlatform(), "yay", ["yay", "-S", "--noconfirm"]),
            (LinuxPlatform(), "brew", ["brew", "install"]),
            (MacOSPlatform(), "brew", ["brew", "install"]),
        )
        for platform, installer, prefix in cases:
            assert platform.install_packages_command(installer, ["one", "two"]) == [*prefix, "one", "two"]
            assert platform.install_command(installer, "one") == [*prefix, "one"]

    def test_one_transaction_and_prepare_once(self) -> None:
        app = BootstrapApp(repo_root=Path("/repo"), home=Path("/home"), manifest={}, dry_run=False)
        app.platform = LinuxPlatform()
        calls: list[list[str]] = []
        app.runner.run = lambda command, **_kwargs: calls.append(command)  # type: ignore[method-assign]
        config = {"method": "package-list", "packages": ["one", "two", "three"]}
        app.run_dependency_installer("test", "apt-get", config)
        app.run_dependency_installer("test", "apt-get", config)
        assert calls == [
            ["sudo", "apt-get", "update"],
            ["sudo", "apt-get", "install", "-y", "one", "two", "three"],
            ["sudo", "apt-get", "install", "-y", "one", "two", "three"],
        ]

    def test_failure_stops_transaction(self) -> None:
        app = BootstrapApp(repo_root=Path("/repo"), home=Path("/home"), manifest={}, dry_run=False)
        app.platform = LinuxPlatform()
        calls: list[list[str]] = []

        def run(command: list[str], **_kwargs: object) -> None:
            calls.append(command)
            if command[2] == "install":
                raise BootstrapError("installer failed")

        app.runner.run = run  # type: ignore[method-assign]
        try:
            app.run_dependency_installer("test", "apt-get", {"method": "package-list", "packages": ["one", "two"]})
        except BootstrapError as error:
            assert str(error) == "installer failed"
        else:
            raise AssertionError("installer failure was swallowed")
        assert len(calls) == 2 and calls[-1][-2:] == ["one", "two"]

    def test_dry_run_never_installs(self) -> None:
        app = BootstrapApp(repo_root=Path("/repo"), home=Path("/home"), manifest={}, dry_run=True)
        app.platform = LinuxPlatform()
        with patch("subprocess.run", side_effect=AssertionError("external command started")):
            with redirect_stdout(io.StringIO()) as output:
                app.run_dependency_installer("test", "apt-get", {"method": "package-list", "packages": ["one", "two"]})
        assert "apt-get update" in output.getvalue()
        assert "apt-get install -y one two" in output.getvalue()


if __name__ == "__main__":
    unittest.main()
