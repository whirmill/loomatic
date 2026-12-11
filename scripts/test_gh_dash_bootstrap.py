#!/usr/bin/env python3
from __future__ import annotations

import re
import subprocess
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

from bootstrap import BootstrapApp, load_manifest
from gate_python import system_path


ROOT = Path(__file__).resolve().parents[1]
CONFIG_PATH = ROOT / "gh-dash/.config/gh-dash/config.yml"
PAGER_PATH = ROOT / "gh-dash/bin/gh-dash-diff-pager"


def ensure(condition: bool, message: str) -> None:
    if not condition:
        raise AssertionError(message)


def version_fixture() -> bytes:
    return b"#!/bin/sh\necho 'gh-dash version dev'\necho 'module version: v4.27.0, checksum: fixture'\n"


class GhDashBootstrapTests(unittest.TestCase):
    def test_gh_dash_opt_in_pin_config_and_pager(self) -> None:
        manifest = load_manifest(ROOT / "config/bootstrap.toml")
        component = manifest["components"]["gh-dash"]
        dependency = manifest["dependencies"]["gh-dash"]
        installer = dependency["installers"]["default"]

        for platform, names in manifest["defaults"]["components"].items():
            ensure("gh-dash" not in names, f"gh-dash is a {platform} default component")
        for platform, names in manifest["defaults"]["dependencies"].items():
            ensure("gh-dash" not in names, f"gh-dash is a {platform} default dependency")
        for alias, names in manifest["aliases"]["dependencies"].items():
            ensure("gh-dash" not in names, f"gh-dash is in the {alias} dependency alias")

        ensure(component["kind"] == "sync" and component["dependencies"] == ["gh", "gh-dash"], "component dependencies")
        ensure(component["installed_marker"] == "~/.local/state/loomatic/gh-dash.installed", "component marker")
        ensure(dependency["pinned_version"] == installer["version"] == "4.27.0", "gh-dash pin")
        ensure(dependency["managed_only"] and installer["method"] == "archive-release", "managed binary pin")
        ensure(installer["raw_binary"] and installer["command"] == "gh-dash", "raw binary installer")
        ensure(re.search(dependency["version_regex"], "module version: v4.27.0, checksum: x").group(1) == "4.27.0",
               "version probe does not match the upstream binary")

        assets = {
            "darwin-arm64": (
                "https://github.com/dlvhdr/gh-dash/releases/download/v4.27.0/gh-dash_v4.27.0_darwin-arm64",
                "ed00ad658134bbdd1bbc30ab695a83c0e679c3c5576b834c43477921ed8a1e21",
                "arm64",
            ),
            "linux-x64": (
                "https://github.com/dlvhdr/gh-dash/releases/download/v4.27.0/gh-dash_v4.27.0_linux-amd64",
                "45f9765e1870e4b81c05b4ee7e87449a8222bf589b69f354484709377275ee5f",
                "x86_64",
            ),
        }
        ensure(set(installer["urls"]) == set(assets), "platform asset set")
        ensure(set(installer["sha256"]) == {url for url, _, _ in assets.values()}, "release digest URL set")
        for host, (url, digest, _) in assets.items():
            ensure(installer["urls"][host] == url and installer["sha256"][url] == digest, f"release pin for {host}")

        roots = {(root.get("platform"), root["source"], root["target"]) for root in component["sync_roots"]}
        ensure(roots == {
            (None, "gh-dash/.config/gh-dash/config.yml", "~/.config/gh-dash/config.yml"),
            (None, "gh-dash/bin/gh-dash-diff-pager", "~/.local/bin/gh-dash-diff-pager"),
        }, f"sync roots: {roots}")

        config = CONFIG_PATH.read_text()
        ensure("author:@me" in config and "involves:@me" in config, "missing your PR and issue sections")
        ensure("review-requested:@me" in config, "missing review-requested PR section")
        ensure("assignee:@me" in config and "mentions:@me" in config, "missing assigned/mentioned issue sections")
        ensure("repo:" not in config and "org:" not in config, "a section is tied to one repository or owner")
        # Sections span repositories, so the PR list keeps its repository column (gh-dash shows it by default).
        ensure("repoName" not in config, "the PR list hides or reconfigures the repository column")
        ensure("this repository" not in component["description"], "the description ties the dashboard to one repository")
        filters = [line.split("filters:", 1)[1] for line in config.splitlines() if "filters:" in line]
        ensure(len(filters) == 5 and all("@me" in line for line in filters), f"a section is not relative to you: {filters}")
        ensure("smartFilteringAtLaunch: false" in config, "review-requested filter is narrowed by launch directory")
        ensure("project:" not in config.lower() and "token" not in config.lower(), "unsupported project filter or secret in config")
        ensure('"#F8F8F2"' in config and '"#44475A"' in config, "Dracula palette drifted")

        with tempfile.TemporaryDirectory(prefix="gh-dash-pager-") as raw:
            temp = Path(raw)
            bindir = temp / "bin"
            bindir.mkdir()
            marker = temp / "called"
            for command in ("delta", "less"):
                stub = bindir / command
                stub.write_text(f"#!/bin/sh\nprintf '{command} %s\\n' \"$*\" >> '{marker}'\ncat >/dev/null\n")
                stub.chmod(0o755)
            for present, expected in ((True, "delta --paging always"), (False, "less ")):
                if not present:
                    (bindir / "delta").unlink()
                subprocess.run([str(PAGER_PATH)], input=b"diff", env={"PATH": system_path(bindir)}, check=True)
                ensure(expected in marker.read_text(), f"diff pager did not select {expected}")
                marker.write_text("")

        for platform, host in (("darwin", "darwin-arm64"), ("linux", "linux-x64")):
            with tempfile.TemporaryDirectory(prefix="gh-dash-home-") as raw:
                home = Path(raw).resolve()
                app = BootstrapApp(repo_root=ROOT, home=home, manifest=manifest, dry_run=False)
                app.platform.key = platform
                ensure(app.component_dependencies(["gh-dash"]) == ["gh", "gh-dash"], "component does not select gh and binary")
                ensure("gh-dash" not in app.installed_opt_in_components(), "gh-dash marked installed in fresh home")
                # gh-dash writes a default config when it has none: that opts no home in.
                (home / ".config/gh-dash").mkdir(parents=True)
                (home / ".config/gh-dash/config.yml").write_text("prSections: []\n")
                ensure("gh-dash" not in app.installed_opt_in_components(), "gh-dash's own config marked it installed")
                app.sync_component("gh-dash")
                marker = home / ".local/state/loomatic/gh-dash.installed"
                ensure(marker.is_file(), f"the sync wrote no installed marker on {platform}")
                ensure((home / ".config/gh-dash/config.yml").read_text() == config, f"config not synced on {platform}")
                synced_pager = home / ".local/bin/gh-dash-diff-pager"
                ensure(synced_pager.read_text() == PAGER_PATH.read_text(), f"pager not synced on {platform}")
                ensure(synced_pager.stat().st_mode & 0o111, f"pager is not executable on {platform}")

                url = installer["urls"][host]
                machine = assets[host][2]
                with patch("shutil.which", return_value=None), patch(
                    "os.uname", return_value=SimpleNamespace(machine=machine)
                ), patch("bootstrap_downloads.fetch", return_value=version_fixture()) as download:
                    app.install_dependency("gh-dash")
                download.assert_called_once_with(url, sha256=installer["sha256"][url])
                target = home / ".local/bin/gh-dash"
                installed = home / ".local/share/gh-dash/4.27.0/gh-dash"
                ensure(target.is_symlink() and target.resolve() == installed, f"managed binary not linked on {platform}")
                ensure(installed.stat().st_mode & 0o111, f"installed binary is not executable on {platform}")
                with patch.dict("os.environ", {"PATH": system_path(home / '.local/bin')}):
                    app.invalidate_dependency_probe("gh-dash")
                    ensure(app.is_dependency_present("gh-dash", dependency), f"pin probe failed on {platform}")
                ensure(app.installed_opt_in_components() == ["gh-dash"], f"the state file is not the marker on {platform}")


if __name__ == "__main__":
    unittest.main()
