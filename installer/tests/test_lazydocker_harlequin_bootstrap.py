#!/usr/bin/env python3
"""Hermetic coverage for the opt-in lazydocker and harlequin components.

lazydocker is a SHA-256-pinned release archive behind a dependency-only component; harlequin is a pinned uv tool
with its PostgreSQL adapter and a managed config synced to its per-platform user config path. Downloads and uv are
faked; every home is temporary.
"""
from __future__ import annotations

import io
import os
import re
import subprocess
import tarfile
import tempfile
import tomllib
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

from bootstrap import BootstrapApp, load_manifest
from bootstrap_manifest import validate_manifest
from gate_python import system_path

ROOT = Path(__file__).resolve().parents[2]
CUTOFF = "2026-12-01T00:00:00Z"
LAZYDOCKER = "0.25.2"
HARLEQUIN = "2.18.0"
ADAPTER = "harlequin-postgres==1.6.0"
PLATFORMS = {"darwin-arm64": ("darwin", "arm64"), "darwin-x64": ("darwin", "x86_64"),
             "linux-x64": ("linux", "x86_64"), "linux-arm64": ("linux", "aarch64")}
CONFIG_SOURCE = "dotfiles/harlequin/.config/harlequin/config.toml"
CONFIG_TARGETS = {"darwin": "~/Library/Application Support/harlequin/config.toml",
                  "linux": "~/.config/harlequin/config.toml"}


def ensure(condition: bool, message: str) -> None:
    if not condition:
        raise AssertionError(message)


def executable(path: Path, text: str) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text)
    path.chmod(0o755)


def manifest() -> dict:
    return load_manifest(ROOT / "installer/manifest.toml")


def lazydocker_output(version: str) -> str:
    return f"Version: {version}\nDate: 2026-04-19T02:51:21Z\nBuildSource: binaryRelease\nOS: linux\nArch: amd64\n"


def harlequin_output(version: str, postgres: str | None) -> str:
    adapters = [f"  - duckdb, version {version}", f"  - sqlite, version {version}"]
    if postgres:
        adapters.append(f"  - postgres, version {postgres}")
    return f"harlequin, version {version}\n\nInstalled Adapters:\n" + "\n".join(adapters) + "\n"


def printing(output: str) -> str:
    return "#!/bin/sh\ncat <<'EOF'\n" + output + "EOF\n"


def artifact(version: str) -> bytes:
    script = printing(lazydocker_output(version)).encode()
    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode="w:gz") as archive:
        for name, data, mode in (("LICENSE", b"license\n", 0o644), ("lazydocker", script, 0o755)):
            info = tarfile.TarInfo(name)
            info.size, info.mode = len(data), mode
            archive.addfile(info, io.BytesIO(data))
    return buffer.getvalue()


class LazydockerHarlequinBootstrapTests(unittest.TestCase):
    def test_manifest_pins_and_opt_in_selection(self) -> None:
        data = manifest()
        ensure(not validate_manifest(data), f"invalid manifest: {validate_manifest(data)}")
        for name in ("lazydocker", "harlequin"):
            for platform, names in data["defaults"]["components"].items():
                ensure(name not in names, f"{name} is a {platform} default component")
            for platform, names in data["defaults"]["dependencies"].items():
                ensure(name not in names, f"{name} is a {platform} default dependency")
            for alias, names in data["aliases"]["dependencies"].items():
                ensure(name not in names, f"{name} is in the {alias} alias")
            component = data["components"][name]
            ensure(component["dependencies"] == [name], f"{name} component dependencies: {component}")
            ensure(component["installed_marker"] == f"~/.local/state/loomatic/{name}.installed", f"{name} marker")
            ensure(data["dependencies"][name]["managed_only"], f"{name} is not managed-only")

        lazydocker, config = data["components"]["lazydocker"], data["dependencies"]["lazydocker"]
        ensure(lazydocker["kind"] == "dependencies" and lazydocker["targets"] == [lazydocker["installed_marker"]],
               f"lazydocker component: {lazydocker}")
        installer = config["installers"]["default"]
        ensure(config["pinned_version"] == LAZYDOCKER and installer["method"] == "archive-release"
               and installer["version"] == LAZYDOCKER, f"lazydocker pin: {installer}")
        ensure(set(installer["urls"]) == set(installer["binary_paths"]) == set(PLATFORMS),
               f"lazydocker platform coverage: {installer}")
        ensure(set(installer["sha256"]) == set(installer["urls"].values())
               and all(re.fullmatch(r"[0-9a-f]{64}", value) for value in installer["sha256"].values()),
               "lazydocker requires SHA-256 on every release URL")
        ensure(all(url.startswith(f"https://github.com/jesseduffield/lazydocker/releases/download/v{LAZYDOCKER}/")
                   for url in installer["urls"].values()), "lazydocker URLs are not the upstream release")
        match = re.search(config["version_regex"], lazydocker_output(LAZYDOCKER))
        ensure(bool(match) and match.group(1) == LAZYDOCKER, "lazydocker version regex")

        harlequin, config = data["components"]["harlequin"], data["dependencies"]["harlequin"]
        ensure(harlequin["kind"] == "sync" and sorted(harlequin["targets"]) == sorted(CONFIG_TARGETS.values()),
               f"harlequin component: {harlequin}")
        roots = {root["platform"]: root for root in harlequin["sync_roots"]}
        ensure(len(harlequin["sync_roots"]) == 2 and set(roots) == set(CONFIG_TARGETS), f"harlequin roots: {roots}")
        for platform, root in roots.items():
            ensure(root["source"] == CONFIG_SOURCE and root["target"] == CONFIG_TARGETS[platform]
                   and root["type"] == "file" and root["backup"], f"harlequin {platform} root: {root}")
        installer = config["installers"]["default"]
        ensure(set(config["installers"]) == {"default"} and installer["method"] == "uv-tool"
               and config["requires"] == ["uv"], "harlequin installer")
        ensure(config["pinned_version"] == HARLEQUIN and installer["package"] == f"harlequin=={HARLEQUIN}"
               and installer["python"] == "3.13" and installer["exclude_newer"] == CUTOFF
               and installer["with"] == [ADAPTER], f"harlequin uv tool pin: {installer}")
        # --version lists the adapters: the pin holds only with the PostgreSQL adapter at its own pin.
        adapter_pin = ADAPTER.partition("==")[2]
        match = re.search(config["version_regex"], harlequin_output(HARLEQUIN, adapter_pin))
        ensure(bool(match) and match.group(1) == HARLEQUIN, "harlequin version regex")
        for postgres in (None, "1.5.2"):
            ensure(not re.search(config["version_regex"], harlequin_output(HARLEQUIN, postgres)),
                   f"harlequin pin holds with the adapter at {postgres}")

        with tempfile.TemporaryDirectory() as raw:
            app = BootstrapApp(repo_root=ROOT, home=Path(raw), manifest=data, dry_run=True)
            ensure(sorted(app.component_dependencies(["lazydocker", "harlequin"])) == ["harlequin", "lazydocker"],
                   "components do not bring their dependencies")
            installs: list[str] = []
            synced: list[str] = []
            app.platform.available_installers = lambda: []
            app.is_dependency_present = lambda name, config: False
            app.install_dependency = lambda name: installs.append(name)
            app.sync_component = lambda name: synced.append(name)
            app.print_next_steps = lambda selected: None
            app.apply_install(components=["lazydocker", "harlequin"], dependencies=[], skip_dependency_install=False,
                              deps_only=False)
            ensure(sorted(installs) == ["harlequin", "lazydocker"] and sorted(synced) == ["harlequin", "lazydocker"],
                   f"dry-run selection: {installs}, {synced}")
            installs.clear()
            app.apply_install(components=["lazydocker", "harlequin"], dependencies=[], skip_dependency_install=True,
                              deps_only=False)
            ensure(not installs, "--skip-dependency-install installed a tool")

    def test_managed_harlequin_config_is_loopback_postgres_without_credentials(self) -> None:
        text = (ROOT / CONFIG_SOURCE).read_text()
        config = tomllib.loads(text)
        ensure(config == {"default_profile": "local",
                          "profiles": {"local": {"adapter": "postgres", "host": "127.0.0.1", "theme": "dracula"}}},
               f"harlequin config: {config}")
        # The exact table above admits no user, password, passfile or conn_str key; no URL hides in a comment either.
        ensure("://" not in text, "harlequin config holds a connection URL")

    def test_lazydocker_archive_installs_on_every_platform(self) -> None:
        data = manifest()
        config = data["dependencies"]["lazydocker"]
        installer = config["installers"]["default"]
        for host, (platform, machine) in PLATFORMS.items():
            url = installer["urls"][host]
            with tempfile.TemporaryDirectory() as raw:
                home = Path(raw).resolve()
                app = BootstrapApp(repo_root=ROOT, home=home, manifest=data, dry_run=False)
                app.platform.key = platform
                with patch("shutil.which", return_value=None), \
                     patch.dict(os.environ, {"PATH": system_path(home / ".local/bin")}), \
                     patch("os.uname", return_value=SimpleNamespace(machine=machine)), \
                     patch("bootstrap_downloads.fetch", return_value=artifact(LAZYDOCKER)) as download:
                    app.install_dependency("lazydocker")
                download.assert_called_once_with(url, sha256=installer["sha256"][url])
                installed = home / f".local/share/lazydocker/{LAZYDOCKER}/lazydocker"
                target = home / ".local/bin/lazydocker"
                ensure(target.is_symlink() and target.resolve() == installed, f"lazydocker was not linked on {host}")
                ensure(os.access(target, os.X_OK), f"lazydocker is not executable on {host}")
                with patch.dict(os.environ, {"PATH": system_path(home / ".local/bin")}):
                    app.invalidate_dependency_probe("lazydocker")
                    ensure(app.is_dependency_present("lazydocker", config), f"lazydocker pin probe failed on {host}")
                    executable(installed, printing(lazydocker_output("0.25.0")))
                    app.invalidate_dependency_probe("lazydocker")
                    ensure(not app.is_dependency_present("lazydocker", config), f"an older lazydocker held on {host}")
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            app = BootstrapApp(repo_root=ROOT, home=home, manifest=data, dry_run=False)
            app.sync_component("lazydocker")
            marker = home / ".local/state/loomatic/lazydocker.installed"
            ensure(marker.is_file(), "lazydocker component marker missing")
            ensure(app.installed_opt_in_components() == ["lazydocker"], "installed lazydocker was not detected")

    def test_harlequin_config_syncs_to_the_platform_path(self) -> None:
        data = manifest()
        for platform, target in CONFIG_TARGETS.items():
            with tempfile.TemporaryDirectory() as raw:
                home = Path(raw).resolve()
                app = BootstrapApp(repo_root=ROOT, home=home, manifest=data, dry_run=False)
                app.platform.key = platform
                ensure("harlequin" not in app.installed_opt_in_components(), "harlequin counted on a fresh home")
                local = home / target[2:]
                local.parent.mkdir(parents=True)
                local.write_text("local\n")
                app.sync_component("harlequin")
                ensure(local.read_text() == (ROOT / CONFIG_SOURCE).read_text(), f"config not synced on {platform}")
                ensure(not local.is_symlink(), f"config is a link on {platform}")
                other = home / next(path for key, path in CONFIG_TARGETS.items() if key != platform)[2:]
                ensure(not other.exists(), f"the other platform's path was written on {platform}")
                backups = [path for path in app.backup_dir.rglob(local.name) if path.is_file()]
                ensure([path.read_text() for path in backups] == ["local\n"], f"local config not backed up on {platform}")
                ensure(app.installed_opt_in_components() == ["harlequin"], f"the sync does not mark harlequin on {platform}")

    def test_harlequin_installs_exactly_with_its_adapter(self) -> None:
        data = manifest()
        config = data["dependencies"]["harlequin"]
        uv_floor = data["dependencies"]["uv"]["minimum_version"]
        adapter_pin = ADAPTER.partition("==")[2]
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            brew = home / "brew/bin"
            executable(brew / "uv", f"#!/bin/sh\necho 'uv {uv_floor}'\n")
            foreign = home / ".local/bin/harlequin"
            executable(foreign, printing(harlequin_output("1.25.0", None)))
            app = BootstrapApp(repo_root=ROOT, home=home, manifest=data, dry_run=False)
            real_run = app.runner.run
            installs: list[list[str]] = []
            tool = home / ".local/share/uv/tools/harlequin"

            def fake_run(command: list[str], **kwargs: object) -> object:
                if "tool" in command and "install" in command:
                    installs.append(command)
                    ensure(not foreign.exists() and not foreign.is_symlink(), "uv --force would overwrite a foreign harlequin")
                    for name in ("harlequin", "hsql"):
                        executable(tool / "bin" / name, printing(harlequin_output(HARLEQUIN, adapter_pin)))
                        (home / ".local/bin" / name).symlink_to(tool / "bin" / name)
                    return subprocess.CompletedProcess(command, 0, "", "")
                return real_run(command, **kwargs)

            with patch.object(app.runner, "run", side_effect=fake_run), patch(
                    "bootstrap_downloads.fetch", side_effect=AssertionError("unexpected download")), patch.dict(
                    "os.environ", {"PATH": system_path(home / ".local/bin", brew)}):
                ensure(not app.is_dependency_present("harlequin", config), "a foreign harlequin satisfied the pin")
                app.install_dependency("harlequin")
                app.invalidate_dependency_probe("harlequin")
                report = app.pin_report("harlequin")
                app.invalidate_dependency_probe("harlequin")
                app.install_dependency("harlequin")  # on the pin: nothing to do
                ensure(len(installs) == 1, f"harlequin installs: {installs}")
                tail = installs[0][installs[0].index("tool"):]
                ensure(tail == ["tool", "install", "--force", "--no-progress", "--python", "3.13",
                                "--exclude-newer", CUTOFF, "--with", ADAPTER, f"harlequin=={HARLEQUIN}"],
                       f"harlequin uv command: {tail}")
                ensure(f"UV_TOOL_BIN_DIR={home / '.local/bin'}" in installs[0]
                       and f"UV_TOOL_DIR={home / '.local/share/uv/tools'}" in installs[0], "harlequin uv directories")
                ensure(report["exact"] and report["version"] == HARLEQUIN, f"harlequin pin report: {report}")
                backups = [path for path in app.backup_dir.rglob("harlequin") if path.is_file()]
                ensure(len(backups) == 1 and "1.25.0" in backups[0].read_text(), "foreign harlequin not backed up")
                # The adapter missing or off its pin breaks the pin, so the next install reapplies both.
                for postgres in (None, "1.5.2"):
                    executable(tool / "bin/harlequin", printing(harlequin_output(HARLEQUIN, postgres)))
                    app.invalidate_dependency_probe("harlequin")
                    ensure(not app.is_dependency_present("harlequin", config), f"adapter {postgres} held the pin")


if __name__ == "__main__":
    unittest.main()
