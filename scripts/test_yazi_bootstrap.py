#!/usr/bin/env python3
"""Hermetic bootstrap and config checks for the opt-in yazi component."""
from __future__ import annotations

import contextlib
import io
import re
import tempfile
import unittest
import zipfile
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

import tomllib

from bootstrap import BootstrapApp, load_manifest
from bootstrap_manifest import validate_manifest
from gate_python import system_path

ROOT = Path(__file__).resolve().parents[1]
PIN = "26.9.1"
HOSTS = {
    "darwin-arm64": ("aarch64-apple-darwin", "darwin", "arm64"),
    "darwin-x64": ("x86_64-apple-darwin", "darwin", "x86_64"),
    "linux-x64": ("x86_64-unknown-linux-gnu", "linux", "x86_64"),
    "linux-arm64": ("aarch64-unknown-linux-gnu", "linux", "aarch64"),
}


def ensure(condition: bool, message: str) -> None:
    if not condition:
        raise AssertionError(message)


# `yazi --version` of the pinned 26.9.1 release (macOS arm64), as printed live.
VERSION_OUTPUT = ("Yazi\n    Version: 26.9.1 (8dd895c 2026-09-01)\n    Debug  : false\n"
                  "    Triple : aarch64-apple-darwin (macos-aarch64)\n    Rustc  : 1.98.0 (88d9e12a 2026-08-18)\n\n")


def zip_fixture(triple: str) -> bytes:
    import io

    output = io.BytesIO()
    path = f"yazi-{triple}/yazi"
    with zipfile.ZipFile(output, "w") as archive:
        item = zipfile.ZipInfo(path)
        item.external_attr = 0o100755 << 16
        archive.writestr(item, f"#!/bin/sh\nprintf '%s' '{VERSION_OUTPUT}'\n")
    return output.getvalue()


class YaziBootstrapTests(unittest.TestCase):
    def test_pin_selection_sync_and_optional_previews(self) -> None:
        manifest = load_manifest(ROOT / "config/bootstrap.toml")
        issues = validate_manifest(manifest)
        ensure(not issues, f"manifest issues: {issues}")
        component = manifest["components"]["yazi"]
        dependency = manifest["dependencies"]["yazi"]
        default = dependency["installers"]["default"]
        ensure(component["kind"] == "sync" and component["dependencies"] == ["yazi"], f"component: {component}")
        ensure(component["installed_marker"] == "~/.local/state/loomatic/yazi.installed", "wrong marker")
        ensure(not any(name in manifest["dependencies"] for name in ("poppler", "7zip")), "optional preview tools became bootstrap dependencies")
        for platform, names in manifest["defaults"]["components"].items():
            ensure("yazi" not in names, f"yazi is a {platform} default component")
        for platform, names in manifest["defaults"]["dependencies"].items():
            ensure("yazi" not in names, f"yazi is a {platform} default dependency")
        for alias, names in manifest["aliases"]["dependencies"].items():
            ensure("yazi" not in names, f"yazi is in the {alias} dependency alias")
        ensure(dependency["pinned_version"] == default["version"] == PIN and dependency["managed_only"], "yazi pin drifted")
        ensure(default["method"] == "archive-release", f"unexpected installer: {default}")
        ensure(re.search(dependency["version_regex"], VERSION_OUTPUT).group(1) == PIN,
               "yazi version regex rejects the release's two-line output")
        ensure(re.search(dependency["version_regex"], "Yazi 26.9.1 (x86_64-unknown-linux-gnu)\n").group(1) == PIN,
               "yazi version regex rejects the one-line output")
        for other in ("Version: 26.9.1\n", "Yazi\nDebug: false\nVersion: 26.9.1\n", "ya\n    Version: 26.9.1\n"):
            ensure(re.search(dependency["version_regex"], other) is None, f"yazi version regex accepts {other!r}")
        ensure(set(default["urls"]) == set(default["binary_paths"]) == set(HOSTS), "platform assets are incomplete")
        ensure(set(default["sha256"]) == set(default["urls"].values()), "a release URL lacks a digest")
        for host, (triple, _, _) in HOSTS.items():
            url = f"https://github.com/sxyazi/yazi/releases/download/v{PIN}/yazi-{triple}.zip"
            ensure(default["urls"][host] == url, f"wrong URL for {host}: {default['urls'][host]}")
            ensure(default["binary_paths"][host] == f"yazi-{triple}/yazi", f"wrong binary path for {host}")
            ensure(re.fullmatch(r"[0-9a-f]{64}", default["sha256"][url]), f"invalid checksum for {host}")

        source = ROOT / "yazi/.config/yazi/yazi.toml"
        config = tomllib.loads(source.read_text())
        opener = config["opener"]["edit"]
        ensure(len(opener) == 1 and opener[0]["run"] == 'nvim "$@"' and opener[0]["block"], f"nvim opener: {opener}")
        roots = component["sync_roots"]
        ensure(roots == [{"source": "yazi/.config/yazi/yazi.toml", "target": "~/.config/yazi/yazi.toml",
                          "type": "file", "backup": True}], f"sync roots: {roots}")

        for host in ("darwin-arm64", "linux-x64"):
            triple, platform, machine = HOSTS[host]
            with tempfile.TemporaryDirectory(prefix="yazi-bootstrap-") as raw:
                home = Path(raw).resolve()
                app = BootstrapApp(repo_root=ROOT, home=home, manifest=manifest, dry_run=False)
                app.platform.key = platform
                ensure(app.component_dependencies(["yazi"]) == ["yazi"], "selecting yazi did not select only its binary")
                ensure("yazi" not in app.installed_opt_in_components(), "yazi appeared installed in a fresh home")
                with contextlib.redirect_stdout(io.StringIO()):
                    app.sync_component("yazi")
                target = home / ".config/yazi/yazi.toml"
                ensure(target.read_text() == source.read_text(), f"config did not sync on {platform}")
                if platform == "darwin":
                    ensure(app.installed_opt_in_components() == ["yazi"], "synced config did not mark yazi installed")
                url = default["urls"][host]
                with patch("shutil.which", return_value=None), patch("os.uname", return_value=SimpleNamespace(machine=machine)), \
                        patch("bootstrap_downloads.fetch", return_value=zip_fixture(triple)) as download, \
                        contextlib.redirect_stdout(io.StringIO()):
                    app.install_dependency("yazi")
                download.assert_called_once_with(url, sha256=default["sha256"][url])
                installed = home / f".local/share/yazi/{PIN}/yazi-{triple}/yazi"
                link = home / ".local/bin/yazi"
                ensure(link.is_symlink() and link.resolve() == installed, f"yazi link incorrect on {platform}")
                with patch.dict("os.environ", {"PATH": system_path(home / '.local/bin')}):
                    app.invalidate_dependency_probe("yazi")
                    ensure(app.is_dependency_present("yazi", dependency), f"managed yazi pin missing on {platform}")


if __name__ == "__main__":
    unittest.main()
