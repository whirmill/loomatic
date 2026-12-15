#!/usr/bin/env python3
"""Hermetic coverage for the opt-in posting component.

A pinned uv tool with a resolution cutoff, satisfied only by the bootstrap-managed copy behind ~/.local/bin, that
syncs one managed config to the same path on macOS and Linux. Posting has no --version, so its pin is read through
its managed environment's interpreter. uv is faked; every home is temporary.
"""
from __future__ import annotations

import re
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from bootstrap import BootstrapApp, load_manifest
from bootstrap_manifest import validate_manifest
from gate_python import system_path

ROOT = Path(__file__).resolve().parents[2]
CUTOFF = "2026-12-01T00:00:00Z"
# name: (pin, commands uv links, config source, config target)
TOOLS = {
    "posting": ("2.11.1", ["posting"], "dotfiles/posting/.config/posting/config.yaml", "~/.config/posting/config.yaml"),
}


def ensure(condition: bool, message: str) -> None:
    if not condition:
        raise AssertionError(message)


def executable(path: Path, text: str) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text)
    path.chmod(0o755)


def manifest() -> dict:
    return load_manifest(ROOT / "installer/manifest.toml")


class PostingBootstrapTests(unittest.TestCase):
    def test_manifest_pins_and_opt_in_selection(self) -> None:
        data = manifest()
        ensure(not validate_manifest(data), f"invalid manifest: {validate_manifest(data)}")
        for name, (pin, _, source, target) in TOOLS.items():
            for platform, names in data["defaults"]["components"].items():
                ensure(name not in names, f"{name} is a {platform} default component")
            for platform, names in data["defaults"]["dependencies"].items():
                ensure(name not in names, f"{name} is a {platform} default dependency")
            for alias, names in data["aliases"]["dependencies"].items():
                ensure(name not in names, f"{name} is in the {alias} alias")
            component, config = data["components"][name], data["dependencies"][name]
            ensure(component["kind"] == "sync" and component["dependencies"] == [name], f"{name} component: {component}")
            ensure(component["installed_marker"] == f"~/.local/state/loomatic/{name}.installed"
                   and component["targets"] == [target], f"{name} marker/targets")
            roots = component["sync_roots"]
            ensure(len(roots) == 1 and roots[0]["source"] == source and roots[0]["target"] == target
                   and roots[0]["type"] == "file" and roots[0]["backup"] and "platform" not in roots[0],
                   f"{name} sync roots: {roots}")
            installer = config["installers"]["default"]
            ensure(set(config["installers"]) == {"default"} and installer["method"] == "uv-tool", f"{name} installer")
            ensure(config["pinned_version"] == pin and config["managed_only"] and config["requires"] == ["uv"],
                   f"{name} pin drifted")
            ensure(installer["package"] == f"{name}=={pin}" and installer["python"] == "3.13"
                   and installer["exclude_newer"] == CUTOFF, f"{name} uv tool pin: {installer}")
        # Posting has no --version: its managed environment's Python reads the distribution's version.
        posting = data["dependencies"]["posting"]
        ensure(posting["version_command"][0] == "~/.local/share/uv/tools/posting/bin/python", "posting version probe")
        ensure(posting["detect_commands"] == ["posting"], "posting detect command")
        match = re.search(posting["version_regex"], "2.11.1\n")
        ensure(bool(match) and match.group(1) == TOOLS["posting"][0], "posting version regex")
        with tempfile.TemporaryDirectory() as raw:
            app = BootstrapApp(repo_root=ROOT, home=Path(raw), manifest=data, dry_run=True)
            for name in TOOLS:
                ensure(app.component_dependencies([name]) == [name], f"{name} does not bring its dependency")

    def test_managed_configs_keep_their_guards(self) -> None:
        posting = (ROOT / TOOLS["posting"][2]).read_text()
        for line in ("theme: dracula", "use_host_environment: false", "hide_secrets_in_value_preview: true"):
            ensure(line in posting, f"posting config lost {line!r}")

    def test_configs_sync_to_the_same_path_on_both_platforms(self) -> None:
        data = manifest()
        for platform in ("darwin", "linux"):
            for name, (_, _, source, target) in TOOLS.items():
                with tempfile.TemporaryDirectory() as raw:
                    home = Path(raw).resolve()
                    app = BootstrapApp(repo_root=ROOT, home=home, manifest=data, dry_run=False)
                    app.platform.key = platform
                    ensure(name not in app.installed_opt_in_components(), f"{name} counted as installed on a fresh home")
                    local = home / target[2:]
                    local.parent.mkdir(parents=True)
                    local.write_text("local\n")
                    app.sync_component(name)
                    ensure(local.read_text() == (ROOT / source).read_text(), f"{name} config not synced on {platform}")
                    ensure(not local.is_symlink(), f"{name} config is a link on {platform}")
                    backups = [path for path in app.backup_dir.rglob(local.name) if path.is_file()]
                    ensure([path.read_text() for path in backups] == ["local\n"], f"{name} local config not backed up")
                    ensure(app.installed_opt_in_components() == [name], f"the synced config does not mark {name}")

    def test_uv_tools_install_exactly_and_only_the_managed_copy_counts(self) -> None:
        data = manifest()
        uv_floor = data["dependencies"]["uv"]["minimum_version"]
        for name, (pin, commands, _, _) in TOOLS.items():
            config = data["dependencies"][name]
            detect = config["detect_commands"][0]

            def version_script(version: str) -> str:
                # posting is read through the environment's python.
                return f"#!/bin/sh\necho {version}\n"

            with tempfile.TemporaryDirectory() as raw:
                home = Path(raw).resolve()
                brew = home / "brew/bin"
                executable(brew / "uv", f"#!/bin/sh\necho 'uv {uv_floor}'\n")
                foreign = home / ".local/bin" / detect
                executable(foreign, version_script("0.0.1"))
                app = BootstrapApp(repo_root=ROOT, home=home, manifest=data, dry_run=False)
                real_run = app.runner.run
                installs: list[list[str]] = []
                tool = home / ".local/share/uv/tools" / name

                def fake_run(command: list[str], **kwargs: object) -> object:
                    if "tool" in command and "install" in command:
                        installs.append(command)
                        ensure(not foreign.exists() and not foreign.is_symlink(), f"uv --force would overwrite the foreign {detect}")
                        executable(tool / "bin/python", version_script(pin))
                        for command_name in commands:
                            executable(tool / "bin" / command_name, version_script(pin))
                            (home / ".local/bin" / command_name).symlink_to(tool / "bin" / command_name)
                        return subprocess.CompletedProcess(command, 0, "", "")
                    return real_run(command, **kwargs)

                with patch.object(app.runner, "run", side_effect=fake_run), patch(
                        "bootstrap_downloads.fetch", side_effect=AssertionError("unexpected download")), patch.dict(
                        "os.environ", {"PATH": system_path(home / '.local/bin', brew)}):
                    ensure(not app.is_dependency_present(name, config), f"a foreign {detect} satisfied the {name} pin")
                    app.install_dependency(name)
                    app.invalidate_dependency_probe(name)
                    report = app.pin_report(name)
                    app.invalidate_dependency_probe(name)
                    app.install_dependency(name)  # on the pin: nothing to do
                    ensure(len(installs) == 1, f"{name} installs: {installs}")
                    tail = installs[0][installs[0].index("tool"):]
                    ensure(tail == ["tool", "install", "--force", "--no-progress", "--python", "3.13",
                                    "--exclude-newer", CUTOFF, f"{name}=={pin}"], f"{name} uv command: {tail}")
                    ensure(f"UV_TOOL_BIN_DIR={home / '.local/bin'}" in installs[0]
                           and f"UV_TOOL_DIR={home / '.local/share/uv/tools'}" in installs[0], f"{name} uv directories")
                    ensure(report["exact"] and report["version"] == pin, f"{name} pin report: {report}")
                    backups = [path for path in app.backup_dir.rglob(detect) if path.is_file()]
                    ensure([path.read_text() for path in backups] == [version_script("0.0.1")], f"foreign {detect} not backed up")
                    # Another version in the managed environment is off the pin, older or newer.
                    executable(tool / "bin/python", version_script("2.10.0"))
                    executable(tool / "bin" / commands[0], version_script("2.10.0"))
                    app.invalidate_dependency_probe(name)
                    ensure(not app.is_dependency_present(name, config), f"{name} off the pin counted as present")
                    if name == "posting":
                        # The interpreter, not the command, holds the version: a missing environment is no pin.
                        (tool / "bin/python").unlink()
                        app.invalidate_dependency_probe(name)
                        ensure(not app.is_dependency_present(name, config), "posting without its environment counted")


if __name__ == "__main__":
    unittest.main()
