#!/usr/bin/env python3
"""Hermetic regressions for the general toolkit dependencies: which are defaults, how each installs.

Package-manager tools install only when missing and keep any installed version; release tools are exact,
SHA-256-verified pins. Downloads and package managers are faked; every home is temporary.
"""
from __future__ import annotations

import contextlib
import io
import json
import subprocess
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
    "tree": dict.fromkeys(MANAGERS, "tree"),
    "pv": dict.fromkeys(MANAGERS, "pv"),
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

    def test_gitleaks_is_an_exact_default_release_pin(self) -> None:
        data = manifest()
        config = data["dependencies"]["gitleaks"]
        for platform, defaults in data["defaults"]["dependencies"].items():
            ensure("gitleaks" in defaults and "yamllint" in defaults, f"gitleaks or yamllint is not a default on {platform}")
        ensure(config["pinned_version"] == "8.30.1" and config["managed_only"] is True, "gitleaks pin")
        default = config["installers"]["default"]
        ensure(set(config["installers"]) == {"default"} and default["method"] == "archive-release", "gitleaks installer")
        ensure(set(default["urls"]) == {"darwin-arm64", "darwin-x64", "linux-x64", "linux-arm64"}, "gitleaks platforms")
        ensure(all(url.startswith("https://github.com/gitleaks/gitleaks/releases/download/v8.30.1/gitleaks_8.30.1_")
                   for url in default["urls"].values()), f"gitleaks URLs: {default['urls']}")
        ensure(set(default["sha256"]) == set(default["urls"].values()), "gitleaks digests do not match its URLs")
        body = b"#!/bin/sh\necho 8.30.1\n"
        buffer = io.BytesIO()
        with tarfile.open(fileobj=buffer, mode="w:gz") as archive:
            info = tarfile.TarInfo("gitleaks")
            info.size, info.mode = len(body), 0o755
            archive.addfile(info, io.BytesIO(body))
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            # A hand-placed gitleaks in ~/.local/bin is not the managed copy: it moves to the backup.
            foreign = home / ".local/bin/gitleaks"
            foreign.parent.mkdir(parents=True)
            foreign.write_bytes(body)
            foreign.chmod(0o755)
            app = BootstrapApp(repo_root=ROOT, home=home, manifest=data, dry_run=False)
            app.platform.key = "darwin"
            with patch("os.uname", return_value=SimpleNamespace(machine="arm64")), patch(
                    "bootstrap_downloads.fetch", return_value=buffer.getvalue()) as download, patch.dict(
                    "os.environ", {"PATH": system_path(home / ".local/bin")}):
                app.install_dependency("gitleaks")
                app.invalidate_dependency_probe("gitleaks")
                ensure(app.pin_report("gitleaks")["exact"], "gitleaks pin not satisfied after install")
            url = default["urls"]["darwin-arm64"]
            download.assert_called_once_with(url, sha256=default["sha256"][url])
            ensure(foreign.resolve() == home / ".local/share/gitleaks/8.30.1/gitleaks", "gitleaks not linked")
            ensure(len(list(app.backup_dir.rglob("gitleaks"))) == 1, "the hand-placed gitleaks was not backed up")
            for output, exact in (("8.30.1\n", True), ("v8.30.1\n", True), ("8.30.0\n", False)):
                with patch.object(app.runner, "run", return_value=SimpleNamespace(returncode=0, stdout=output, stderr="")):
                    ensure(app.dependency_command_check_passes(config) == exact, f"gitleaks probe for {output!r}")

    def test_yamllint_is_a_standalone_pinned_uv_tool(self) -> None:
        data = manifest()
        config = data["dependencies"]["yamllint"]
        ensure(config["pinned_version"] == "1.38.0" and config["managed_only"] is True and config["requires"] == ["uv"],
               f"yamllint pin: {config}")
        ensure(config["installers"] == {"default": {"method": "uv-tool", "package": "yamllint==1.38.0", "python": "3.13",
                                                    "exclude_newer": "2026-01-14T00:00:00Z"}},
               f"yamllint installer: {config['installers']}")
        with tempfile.TemporaryDirectory() as raw:
            app = BootstrapApp(repo_root=ROOT, home=Path(raw), manifest=data, dry_run=False)
            for output, exact in (("yamllint 1.38.0\n", True), ("yamllint 1.37.1\n", False)):
                with patch.object(app.runner, "run", return_value=SimpleNamespace(returncode=0, stdout=output, stderr="")):
                    ensure(app.dependency_command_check_passes(config) == exact, f"yamllint probe for {output!r}")

    def test_chafa_and_yaml_tools_are_retired_with_a_once_only_notice(self) -> None:
        data = manifest()
        ensure(not {"chafa", "yaml-tools"} & set(data["dependencies"]), "chafa or yaml-tools is still a dependency")
        for name, config in data["dependencies"].items():
            for installer in config.get("installers", {}).values():
                ensure(installer.get("method") != "python-user", f"{name} still installs with pip --user")
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw).resolve()
            home, system = root / "home", root / "usr/bin"
            system.mkdir(parents=True)
            for command in ("chafa", "yamllint"):
                (system / command).write_text("#!/bin/sh\n")
                (system / command).chmod(0o755)
            user_site = root / "user-site"
            (user_site / "yamllint").mkdir(parents=True)
            app = BootstrapApp(repo_root=ROOT, home=home, manifest=data, dry_run=False)
            record = app.install_record_path()
            record.parent.mkdir(parents=True)
            record.write_text(json.dumps({"format": 1, "components": ["zsh"], "dependencies": ["git", "chafa", "yaml-tools"]}))

            def notices(installers: list[str]) -> list[str]:
                output = io.StringIO()
                with contextlib.redirect_stdout(output), patch.dict("os.environ", {"PATH": str(system)}), \
                        patch.object(app.platform, "available_installers", return_value=installers), \
                        patch("site.getusersitepackages", return_value=str(user_site)), \
                        patch("subprocess.run", side_effect=AssertionError("a process ran")):
                    app.report_retired_packages()
                return [line.split("remove them with: ", 1)[1] for line in output.getvalue().splitlines()
                        if "remove them with: " in line]

            pip = notices(["brew"])[-1]
            ensure(notices(["brew"])[0] == "brew uninstall chafa" and "-m pip uninstall --break-system-packages yamllint PyYAML" in pip,
                   f"macOS: {notices(['brew'])}")
            ensure(notices(["apt-get"])[:2] == ["sudo apt-get remove chafa", "sudo apt-get remove yamllint python3-yaml"],
                   f"apt: {notices(['apt-get'])}")
            ensure(notices(["pacman"])[:2] == ["sudo pacman -Rs chafa", "sudo pacman -Rs yamllint python-yaml"],
                   f"pacman: {notices(['pacman'])}")
            with contextlib.redirect_stdout(io.StringIO()):
                app.write_install_record(components=["zsh"], dependencies=["git"], advance=False)
            ensure(notices(["brew"]) == [], "the notice repeats after the record dropped chafa and yaml-tools")
        ensure(subprocess.run(["git", "grep", "-l", "-E", r"^[[:space:]]*(import yaml|from yaml import)", "--", "*.py",
                               ":!scripts/test_*"], cwd=ROOT,
                              capture_output=True, text=True).stdout == "", "a script imports PyYAML, which no default installs")


if __name__ == "__main__":
    unittest.main()
