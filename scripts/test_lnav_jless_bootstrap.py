#!/usr/bin/env python3
"""Hermetic coverage for the opt-in lnav and jless release pins."""
from __future__ import annotations

import io
import os
import tempfile
import unittest
import zipfile
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

from bootstrap import BootstrapApp, load_manifest
from bootstrap_manifest import validate_manifest
from gate_python import system_path

ROOT = Path(__file__).resolve().parents[1]
PINS = {"lnav": "0.14.1", "jless": "0.9.0"}
PLATFORMS = {"darwin-arm64": ("darwin", "arm64"), "linux-x64": ("linux", "x86_64")}
COMMANDS = {name: name for name in PINS}


def ensure(condition: bool, message: str) -> None:
    if not condition:
        raise AssertionError(message)


def artifact(name: str, version: str) -> bytes:
    output = f"{name} {version}\n"
    script = f"#!/bin/sh\nprintf '%s' '{output}'\n".encode()
    member = f"lnav-{version}/lnav" if name == "lnav" else "jless"
    buffer = io.BytesIO()
    with zipfile.ZipFile(buffer, "w") as archive:
        archive.writestr(member, script)
    return buffer.getvalue()


def manifest() -> dict:
    return load_manifest(ROOT / "config/bootstrap.toml")


class LnavJlessBootstrapTests(unittest.TestCase):
    def test_manifest_and_opt_in_selection(self) -> None:
        data = manifest()
        ensure(not validate_manifest(data), f"invalid manifest: {validate_manifest(data)}")
        component = data["components"]["lnav-jless"]
        ensure(component["kind"] == "dependencies" and component["dependencies"] == list(PINS),
               f"component: {component}")
        ensure(component["installed_marker"] == "~/.local/state/loomatic/lnav-jless.installed",
               "dependency-only component marker drifted")
        for platform, names in data["defaults"]["components"].items():
            ensure("lnav-jless" not in names, f"component is a {platform} default")
        for platform, names in data["defaults"]["dependencies"].items():
            ensure(not set(PINS) & set(names), f"tool is a {platform} default")
        for alias, names in data["aliases"]["dependencies"].items():
            ensure(not set(PINS) & set(names), f"tool is in {alias}")
        for name, version in PINS.items():
            config = data["dependencies"][name]
            installer = config["installers"]["default"]
            ensure(config["pinned_version"] == version and config["managed_only"], f"{name} pin drifted")
            ensure(installer["method"] == "archive-release" and installer["version"] == version,
                   f"{name} installer: {installer}")
            ensure(set(installer["urls"]) == set(installer["binary_paths"]) == set(PLATFORMS),
                   f"{name} platform coverage: {installer}")
            ensure(set(installer["sha256"]) == set(installer["urls"].values()), f"{name} digest map")
            ensure(len(installer["sha256"]) == 2 and all(len(value) == 64 for value in installer["sha256"].values()),
                   f"{name} requires SHA-256 on every release URL")
        with tempfile.TemporaryDirectory() as raw:
            app = BootstrapApp(repo_root=ROOT, home=Path(raw), manifest=data, dry_run=True)
            ensure(app.component_dependencies(["lnav-jless"]) == list(PINS), "component does not select both tools")
            installs: list[str] = []
            synced: list[str] = []
            app.platform.available_installers = lambda: []
            app.is_dependency_present = lambda name, config: False
            app.install_dependency = lambda name: installs.append(name)
            app.sync_component = lambda name: synced.append(name)
            app.print_next_steps = lambda selected: None
            app.apply_install(components=["lnav-jless"], dependencies=[], skip_dependency_install=False, deps_only=False)
            ensure(installs == list(PINS) and synced == ["lnav-jless"], f"dry-run selection: {installs}, {synced}")
            installs.clear()
            app.apply_install(components=["lnav-jless"], dependencies=[], skip_dependency_install=True, deps_only=False)
            ensure(not installs, "--skip-dependency-install installed a tool")

    def test_archives_install_on_requested_platforms(self) -> None:
        data = manifest()
        for host, (platform, machine) in PLATFORMS.items():
            for name, version in PINS.items():
                config = data["dependencies"][name]
                installer = config["installers"]["default"]
                url = installer["urls"][host]
                with tempfile.TemporaryDirectory() as raw:
                    home = Path(raw).resolve()
                    app = BootstrapApp(repo_root=ROOT, home=home, manifest=data, dry_run=False)
                    app.platform.key = platform
                    with patch("shutil.which", return_value=None), \
                         patch("os.uname", return_value=SimpleNamespace(machine=machine)), \
                         patch("bootstrap_downloads.fetch", return_value=artifact(name, version)) as download:
                        app.install_dependency(name)
                    download.assert_called_once_with(url, sha256=installer["sha256"][url])
                    installed = home / f".local/share/{name}/{version}/{installer['binary_paths'][host]}"
                    target = home / f".local/bin/{COMMANDS[name]}"
                    ensure(target.is_symlink() and target.resolve() == installed, f"{name} was not linked on {host}")
                    ensure(os.access(target, os.X_OK), f"{name} is not executable on {host}")
                    with patch.dict(os.environ, {"PATH": system_path(home / '.local/bin')}):
                        app.invalidate_dependency_probe(name)
                        ensure(app.is_dependency_present(name, config), f"{name} pin probe failed on {host}")

    def test_dependency_component_marker(self) -> None:
        data = manifest()
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            app = BootstrapApp(repo_root=ROOT, home=home, manifest=data, dry_run=False)
            app.sync_component("lnav-jless")
            marker = home / ".local/state/loomatic/lnav-jless.installed"
            ensure(marker.read_text() == "lnav-jless installed by loomatic bootstrap\n", "component marker missing")
            ensure(app.installed_opt_in_components() == ["lnav-jless"], "installed component was not detected")
            # Only its existence counts, and the next install rewrites a marker whose text differs.
            marker.write_text("lnav-jless installed\n")
            ensure(app.installed_opt_in_components() == ["lnav-jless"], "a marker with other text was not recognised")
            app.sync_component("lnav-jless")
            ensure(marker.read_text() == "lnav-jless installed by loomatic bootstrap\n", "the marker was not rewritten")


if __name__ == "__main__":
    unittest.main()
