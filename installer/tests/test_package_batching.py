#!/usr/bin/env python3
"""Package-manager steps (git and zsh's `package` installers) without invoking package managers."""
from __future__ import annotations

import io
import os
import subprocess
import unittest
from contextlib import redirect_stdout
from pathlib import Path
from unittest.mock import patch

from bootstrap import BootstrapApp, BootstrapError
from runner import Runner
from bootstrap_platforms.linux import LinuxPlatform
from bootstrap_platforms.macos import MacOSPlatform


class PackageBatchingTests(unittest.TestCase):
    def setUp(self) -> None:
        # An interactive run, where sudo prompts as always (test_bootstrap_sudo.py covers unattended runs).
        terminal = patch("bootstrap_app.dependencies.stdin_is_terminal", return_value=True)
        terminal.start()
        self.addCleanup(terminal.stop)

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

    def test_prepare_once(self) -> None:
        # The several-package transaction of the package-list method retired with it: no dependency used it (#171, 8d).
        app = BootstrapApp(repo_root=Path("/repo"), home=Path("/home"), manifest={}, dry_run=False)
        app.platform = LinuxPlatform()
        calls: list[list[str]] = []
        app.runner.run = lambda command, **_kwargs: calls.append(command)  # type: ignore[method-assign]
        config = {"method": "package", "package": "one"}
        app.run_dependency_installer("test", "apt-get", config)
        app.run_dependency_installer("test", "apt-get", config)
        assert calls == [
            ["sudo", "apt-get", "update"],
            ["sudo", "apt-get", "install", "-y", "one"],
            ["sudo", "apt-get", "install", "-y", "one"],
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
            app.run_dependency_installer("test", "apt-get", {"method": "package", "package": "one"})
        except BootstrapError as error:
            assert str(error) == "installer failed"
        else:
            raise AssertionError("installer failure was swallowed")
        assert len(calls) == 2 and calls[-1][-1:] == ["one"]

    def test_dry_run_never_installs(self) -> None:
        app = BootstrapApp(repo_root=Path("/repo"), home=Path("/home"), manifest={}, dry_run=True)
        app.platform = LinuxPlatform()
        with patch("subprocess.run", side_effect=AssertionError("external command started")):
            with redirect_stdout(io.StringIO()) as output:
                app.run_dependency_installer("test", "apt-get", {"method": "package", "package": "one"})
        assert "apt-get update" in output.getvalue()
        assert "apt-get install -y one" in output.getvalue()

    def test_arch_update_command_never_runs_partial_upgrade(self) -> None:
        # Regression (fable-b #15): `pacman -Sy` / `yay -Sy` followed by `-S <pkg>` is an unsupported
        # partial upgrade on Arch Linux; update_command must either be None or include full upgrade (-Syu).
        platform = LinuxPlatform()
        for installer in ("pacman", "yay"):
            with self.subTest(installer=installer):
                cmd = platform.update_command(installer)
                if cmd is not None:
                    self.assertNotIn(
                        "-Sy",
                        cmd,
                        f"{installer} update_command runs a partial upgrade (-Sy without u): {cmd!r}",
                    )

    def test_linux_package_commands_omit_sudo_when_running_as_root(self) -> None:
        # Regression (fable-b #15): when euid == 0 (e.g. a Linux container without sudo), LinuxPlatform
        # must not prefix apt-get, dnf, or pacman commands with sudo.
        platform = LinuxPlatform()
        with patch("os.geteuid", return_value=0):
            for installer in ("apt-get", "dnf", "pacman"):
                with self.subTest(installer=installer):
                    update = platform.update_command(installer)
                    if update is not None:
                        self.assertNotIn("sudo", update, f"root {installer} update_command used sudo: {update!r}")
                    install = platform.install_packages_command(installer, ["curl"])
                    self.assertNotIn("sudo", install, f"root {installer} install_packages_command used sudo: {install!r}")


class BrewNoAskTests(unittest.TestCase):
    """Homebrew 7 asks before installing unless HOMEBREW_NO_ASK is set; the runner sets it for brew only."""

    def run_env(self, command: list[str], env: dict[str, str] | None) -> object:
        with patch("runner.subprocess.run",
                   return_value=subprocess.CompletedProcess(command, 0, "", "")) as run, redirect_stdout(io.StringIO()):
            Runner(dry_run=False).run(command, env=env)
        return run.call_args.kwargs["env"]

    def test_brew_gets_no_ask(self) -> None:
        for command in (["brew", "install", "redis"], ["/opt/homebrew/bin/brew", "install", "--cask", "x"]):
            env = self.run_env(command, None)
            assert env["HOMEBREW_NO_ASK"] == "1"
            assert env["PATH"] == os.environ["PATH"]

    def test_caller_env_is_kept(self) -> None:
        assert self.run_env(["brew", "install", "x"], {"PATH": "/bin", "A": "b"}) == {
            "PATH": "/bin", "A": "b", "HOMEBREW_NO_ASK": "1"}

    def test_other_commands_unchanged(self) -> None:
        assert self.run_env(["yay", "-S", "x"], None) is None
        assert self.run_env(["git", "status"], {"A": "b"}) == {"A": "b"}


if __name__ == "__main__":
    unittest.main()
