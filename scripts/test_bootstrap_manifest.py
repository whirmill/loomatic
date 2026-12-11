#!/usr/bin/env python3
from __future__ import annotations

import contextlib
import io
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

from bootstrap_journal import PROBE_TIMED_OUT, PROBE_TIMEOUT_ENV, Runner
from bootstrap_manifest import validate_manifest
from bootstrap import BootstrapApp, load_manifest
from gate_python import system_path


def ensure(condition: bool, message: str) -> None:
    if not condition:
        raise AssertionError(message)


def installer(method: str, url: str, sha256: object) -> dict[str, object]:
    return {"method": method, "url": url, "sha256": sha256}


def herdr_fixture(version: str) -> bytes:
    return f"#!/bin/sh\necho 'herdr {version}'\n".encode()


def rex_tarball(version: str) -> bytes:
    """A tar.gz with one executable `rex` that reports `version`, as the official Linux tarball lays it out."""
    import tarfile
    script = f"#!/bin/sh\necho 'rex {version}'\necho 'commit: fixture'\n".encode()
    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode="w:gz") as archive:
        info = tarfile.TarInfo("rex")
        info.size, info.mode = len(script), 0o755
        archive.addfile(info, io.BytesIO(script))
    return buffer.getvalue()


def glow_tarball(directory: str, version: str) -> bytes:
    """A tar.gz laid out like glow's release archive: `<directory>/glow` reporting `version`, plus a README."""
    import tarfile
    script = f"#!/bin/sh\necho 'glow version {version} (fixture)'\n".encode()
    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode="w:gz") as archive:
        for name, data, mode in ((f"{directory}/README.md", b"# glow\n", 0o644), (f"{directory}/glow", script, 0o755)):
            info = tarfile.TarInfo(name)
            info.size, info.mode = len(data), mode
            archive.addfile(info, io.BytesIO(data))
    return buffer.getvalue()


HARNESS_PINS = {"claude-code":"2.1.341", "codex-cli": "0.177.1", "pi-coding-agent": "1.9.1",
                "antigravity-cli": "1.5.28", "herdr": "0.9.5", "worktrunk": "0.84.0"}


# The editor tools without a managed pin install exact versions too, as found on the
# reference machine; only presence is probed, so an installed copy of any version is kept.
EXACT_TOOL_PINS = {
    "lsp-svg": ["vscode-langservers-extracted@4.10.0"],
    "lsp-js-ts": ["typescript@7.0.2", "typescript-language-server@5.3.0"],
    "lsp-python": ["basedpyright@1.39.9"],
    "yaml-tools": ["yamllint==1.38.0", "PyYAML==6.0.3"],
}


def fake_command(directory: Path, name: str, body: str) -> Path:
    path = directory / name
    path.write_text("#!/bin/sh\n" + body)
    path.chmod(0o755)
    return path


@contextlib.contextmanager
def stdin_that_never_ends():
    """Make fd 0 a pipe nobody writes to: a probe that inherited it would block on a read."""
    read_end, write_end = os.pipe()
    saved = os.dup(0)
    os.dup2(read_end, 0)
    try:
        yield
    finally:
        os.dup2(saved, 0)
        for fd in (saved, read_end, write_end):
            os.close(fd)


class BootstrapManifestTests(unittest.TestCase):
    def test_repository_manifest_is_supply_chain_ready(self) -> None:
        root = Path(__file__).resolve().parents[1]
        manifest = load_manifest(root / "config/bootstrap.toml")
        ensure(manifest["dependencies"]["playwright-cli"]["requires"] == ["nvm"], "Focused browser bootstrap lacks npm prerequisite")
        issues = validate_manifest(manifest)
        ensure(not issues, f"repository manifest has supply-chain issues: {issues}")

    def test_antigen_is_pinned_and_checksum_verified(self) -> None:
        root = Path(__file__).resolve().parents[1]
        installer_config = load_manifest(root / "config/bootstrap.toml")["dependencies"]["antigen"]["installers"]["default"]
        revision = installer_config["revision"]
        ensure(installer_config["method"] == "download-file", "Antigen does not use the verified file installer")
        ensure(len(revision) == 40, "Antigen is not pinned to an immutable commit")
        ensure(revision in installer_config["url"], "Antigen URL does not use its pinned commit")
        ensure(len(installer_config["sha256"]) == 64, "Antigen does not have a SHA-256 digest")

    def test_herdr_defaults_and_platform_installers(self) -> None:
        root = Path(__file__).resolve().parents[1]
        manifest = load_manifest(root / "config/bootstrap.toml")
        config = manifest["dependencies"]["herdr"]
        ensure(config["pinned_version"] == "0.9.5", "herdr pin drifted")
        for platform in ("darwin", "linux", "default"):
            ensure("herdr" in manifest["defaults"]["dependencies"][platform], f"herdr missing from {platform} defaults")
        for alias in ("base", "full"):
            ensure("herdr" in manifest["aliases"]["dependencies"][alias], f"herdr missing from {alias}")
        with tempfile.TemporaryDirectory() as raw:
            app = BootstrapApp(repo_root=root, home=Path(raw), manifest=manifest, dry_run=True)
            ensure(app.resolve_dependencies("herdr") == ["herdr"], "herdr cannot be selected explicitly")
            # The same official artifact on every platform, never Homebrew.
            for platform, available in (("darwin", ["brew"]), ("linux", ["apt-get", "brew"]), ("linux", ["pacman"]), ("linux", [])):
                app.platform.key = platform
                with patch.object(app.platform, "available_installers", return_value=available):
                    selected = app.select_dependency_installer(config)
                    ensure(selected is not None and selected[0] == "default", f"herdr installer on {platform} {available}")
            default = config["installers"]["default"]
            ensure(default["version"] == "0.9.5" and default["raw_binary"], "herdr release pin drifted")
            for platform, machine, asset in (("darwin", "arm64", "macos-aarch64"), ("darwin", "x86_64", "macos-x86_64"),
                                             ("linux", "x86_64", "linux-x86_64"), ("linux", "aarch64", "linux-aarch64"),
                                             ("linux", "arm64", "linux-aarch64")):
                app.platform.key = platform
                with patch("os.uname", return_value=SimpleNamespace(machine=machine)):
                    url = app.download_url_for_host(default)
                    ensure(url.endswith(f"/v0.9.5/herdr-{asset}"), f"wrong herdr asset for {platform} {machine}")
                    ensure(len(app.manifest_digest_for_url(url)) == 64, "herdr asset lacks digest")
            with patch("os.uname", return_value=SimpleNamespace(machine="riscv64")):
                try:
                    app.download_url_for_host(default)
                except Exception as error:
                    ensure("No download URL configured" in str(error), f"unclear unsupported architecture error: {error}")
                else:
                    raise AssertionError("unsupported herdr architecture was accepted")

    def test_herdr_download_exact_version_and_replacement(self) -> None:
        root = Path(__file__).resolve().parents[1]
        manifest = load_manifest(root / "config/bootstrap.toml")
        config = manifest["dependencies"]["herdr"]
        default = config["installers"]["default"]
        url = default["urls"]["linux-x64"]
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            app = BootstrapApp(repo_root=root, home=home, manifest=manifest, dry_run=False)
            app.platform.key = "linux"
            with patch("shutil.which", return_value=None), patch(
                "os.uname", return_value=SimpleNamespace(machine="x86_64")
            ), patch("bootstrap_downloads.fetch", return_value=herdr_fixture("0.9.5")) as download:
                app.install_dependency("herdr")
                download.assert_called_once_with(url, sha256=default["sha256"][url])
                target = home / ".local/bin/herdr"
                installed = home / ".local/share/herdr/0.9.5/herdr"
                ensure(target.is_symlink() and target.resolve() == installed, "herdr was not linked from its version directory")
                ensure(installed.stat().st_mode & 0o755 == 0o755, "herdr is not executable")
                app.invalidate_dependency_probe("herdr")
                app.install_dependency("herdr")
                ensure(download.call_count == 1, "the pinned user-local herdr was replaced")
        # managed_only: even a plain ~/.local/bin/herdr at 0.9.5 (box2's) is not the managed copy.
        for found, replaced in (("0.9.5", True), ("0.9.4", True), ("0.9.6", True)):
            with tempfile.TemporaryDirectory() as raw:
                home = Path(raw).resolve()
                # A previous plain-file install (or any other copy) in ~/.local/bin.
                existing = home / ".local/bin/herdr"
                existing.parent.mkdir(parents=True)
                existing.write_bytes(herdr_fixture(found))
                existing.chmod(0o755)
                app = BootstrapApp(repo_root=root, home=home, manifest=manifest, dry_run=False)
                app.platform.key = "darwin"
                brew = home / "brew/bin"
                brew.mkdir(parents=True)
                (brew / "herdr").write_bytes(herdr_fixture("0.9.6"))
                (brew / "herdr").chmod(0o755)
                with patch("os.uname", return_value=SimpleNamespace(machine="arm64")), patch(
                    "bootstrap_downloads.fetch", return_value=herdr_fixture("0.9.5")
                ) as download, patch.dict("os.environ", {"PATH": system_path(home / '.local/bin', brew)}):
                    app.install_dependency("herdr")
                    app.invalidate_dependency_probe("herdr")
                    report = app.pin_report("herdr")
                ensure(download.called == replaced, f"herdr {found}: replaced={download.called}")
                ensure(report["exact"] and report["version"] == "0.9.5", f"herdr pin report: {report}")
                ensure(report["shadowed"] == [str(brew / "herdr")], f"the Homebrew-style copy is not reported: {report}")
                ensure(app.is_dependency_present("herdr", config), f"herdr {found} did not end on the pin")
                backups = list(app.backup_dir.rglob("herdr")) if app.backup_dir.exists() else []
                ensure(bool(backups) == replaced, f"herdr {found}: the replaced copy was not backed up")
                if replaced:
                    ensure(backups[0].read_bytes() == herdr_fixture(found), "the backup is not the replaced copy")
                    url = default["urls"]["darwin-arm64"]
                    download.assert_called_once_with(url, sha256=default["sha256"][url])

    def test_rex_is_a_linux_only_pin_disjoint_from_the_darwin_shim(self) -> None:
        root = Path(__file__).resolve().parents[1]
        manifest = load_manifest(root / "config/bootstrap.toml")
        config = manifest["dependencies"]["rex"]
        default = config["installers"]["default"]
        commit = default["release_commit"]
        ensure(config["pinned_version"] == default["version"] == "1.0.1" and config["managed_only"], "rex pin drifted")
        ensure(re.search(config["version_regex"], "rex 1.0.1\ncommit: x\n").group(1) == "1.0.1", "rex version regex")
        ensure("rex" in manifest["defaults"]["dependencies"]["linux"], "rex missing from the Linux defaults")
        for platform in ("darwin", "default"):
            ensure("rex" not in manifest["defaults"]["dependencies"][platform], f"rex pinned on {platform}")
        # The two writers of ~/.local/bin/rex never meet: the shim syncs on darwin only, the pin downloads on Linux only.
        shim = [root for root in manifest["components"]["rex"]["sync_roots"] if root["target"] == "~/.local/bin/rex"]
        ensure(len(shim) == 1 and shim[0].get("platform") == "darwin", f"the rex shim is not darwin-only: {shim}")
        # On Linux the rex component is a default for its rex skill setup only: it syncs no file there and pulls the
        # pin (linux-only), never the macOS cask; on a Mac it pulls the cask, never the pin.
        ensure("rex" in manifest["defaults"]["components"]["linux"], "the rex component is not a Linux default")
        ensure(all(root.get("platform") == "darwin" for root in manifest["components"]["rex"]["sync_roots"]),
               "a rex sync root installs on Linux")
        ensure(config["platforms"] == ["linux"], f"the rex pin is not linux-only: {config.get('platforms')}")
        ensure(manifest["components"]["rex"]["dependencies"] == ["rex-app", "rex"], "rex component dependencies")
        ensure(set(default["urls"]) == set(default["binary_paths"]) == {"linux-x64", "linux-arm64"},
               f"rex downloads outside Linux: {default['urls']}")
        for url in default["urls"].values():
            ensure(f"/{commit}/" in url and len(default["sha256"][url]) == 64, f"rex URL not commit-exact: {url}")
        # The validator: a commit-addressed URL needs the installer's release_commit; anything else is floating.
        base = {"dependencies": {"tool": {"pinned_version": "1.0.1", "version_command": ["tool", "version"],
                                          "version_regex": r"tool ([0-9.]+)", "installers": {"default": {
            "method": "archive-release", "name": "tool", "version": "1.0.1", "command": "tool",
            "url": f"https://example.test/stable/{'a' * 40}/tool.tar.gz", "sha256": "b" * 64}}}}}
        ensure(any("not version-exact" in issue for issue in validate_manifest(base)), "a commit URL without release_commit passed")
        base["dependencies"]["tool"]["installers"]["default"]["release_commit"] = "a" * 40
        ensure(not validate_manifest(base), f"a commit-exact URL was refused: {validate_manifest(base)}")
        base["dependencies"]["tool"]["installers"]["default"]["release_commit"] = "c" * 40
        ensure(any("not version-exact" in issue for issue in validate_manifest(base)), "another commit's URL passed")
        base["dependencies"]["tool"]["installers"]["default"]["release_commit"] = "HEAD"
        ensure(any("40-hex commit" in issue for issue in validate_manifest(base)), "a symbolic release_commit passed")
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            app = BootstrapApp(repo_root=root, home=home, manifest=manifest, dry_run=True)
            app.platform.key = "darwin"
            with patch("os.uname", return_value=SimpleNamespace(machine="arm64")):
                try:
                    app.download_url_for_host(default)
                except Exception as error:
                    ensure("No download URL configured" in str(error), f"unclear darwin refusal: {error}")
                else:
                    raise AssertionError("rex has a darwin download")
            app.platform.key = "linux"
            for machine, asset in (("x86_64", "rex-linux-amd64.tar.gz"), ("aarch64", "rex-linux-arm64.tar.gz")):
                with patch("os.uname", return_value=SimpleNamespace(machine=machine)):
                    ensure(app.download_url_for_host(default).endswith(f"/{commit}/{asset}"), f"rex asset for {machine}")
        # Linux: the copy `rex server install` wrote to ~/.local/bin/rex moves to the backup and the pin is linked; the
        # systemd units (ExecStart ~/.local/bin/rex) are never touched.
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            existing = home / ".local/bin/rex"
            existing.parent.mkdir(parents=True)
            existing.write_text("#!/bin/sh\necho 'rex 1.0.1'\n")
            existing.chmod(0o755)
            unit = home / ".config/systemd/user/rex.service"
            unit.parent.mkdir(parents=True)
            unit.write_text("[Service]\nExecStart=%h/.local/bin/rex server run\n")
            before = unit.read_bytes()
            app = BootstrapApp(repo_root=root, home=home, manifest=manifest, dry_run=False)
            app.platform.key = "linux"
            url = default["urls"]["linux-x64"]
            with patch("os.uname", return_value=SimpleNamespace(machine="x86_64")), patch(
                "bootstrap_downloads.fetch", return_value=rex_tarball("1.0.1")
            ) as download, patch.dict("os.environ", {"PATH": system_path(home / '.local/bin')}), patch(
                "subprocess.run", wraps=subprocess.run
            ) as runs:
                app.install_dependency("rex")
                download.assert_called_once_with(url, sha256=default["sha256"][url])
                app.invalidate_dependency_probe("rex")
                ensure(app.is_dependency_present("rex", config), "rex did not end on the pin")
            installed = home / ".local/share/rex/1.0.1/rex"
            ensure(existing.is_symlink() and existing.resolve() == installed, "rex was not linked from its version directory")
            ensure(unit.read_bytes() == before, "the rex systemd unit was changed")
            ensure(not any("systemctl" in " ".join(map(str, call.args[0])) for call in runs.call_args_list
                           if call.args and isinstance(call.args[0], (list, tuple))), "systemctl was run")
            backups = list(app.backup_dir.rglob("rex")) if app.backup_dir.exists() else []
            ensure(any(b.is_file() and b.read_text().startswith("#!/bin/sh") for b in backups), "the replaced rex was not backed up")

    def test_glow_is_an_opt_in_exact_pin_with_a_native_config_path(self) -> None:
        root = Path(__file__).resolve().parents[1]
        manifest = load_manifest(root / "config/bootstrap.toml")
        component, config = manifest["components"]["glow"], manifest["dependencies"]["glow"]
        default = config["installers"]["default"]
        # Opt-in everywhere: no default component, default dependency or alias names it.
        for platform, names in manifest["defaults"]["components"].items():
            ensure("glow" not in names, f"glow is a {platform} default component")
        for platform, names in manifest["defaults"]["dependencies"].items():
            ensure("glow" not in names, f"glow is a {platform} default dependency")
        for alias, names in manifest["aliases"]["dependencies"].items():
            ensure("glow" not in names, f"glow is in the {alias} alias")
        ensure(component["kind"] == "sync" and component["dependencies"] == ["glow"], f"glow component: {component}")
        # Never the config: glow writes it itself on first launch, which would opt a Homebrew glow's home in.
        ensure(component["installed_marker"] == "~/.local/state/loomatic/glow.installed", "glow marker")
        ensure(component["installed_marker"] not in component["targets"], "glow marker is a path glow can write")
        # Exact pin, one managed archive installer, SHA-256 per URL for both OSes and both architectures.
        ensure(config["pinned_version"] == default["version"] == "3.1.0" and config["managed_only"], "glow pin drifted")
        ensure(set(config["installers"]) == {"default"} and default["method"] == "archive-release", "glow installer")
        ensure(re.search(config["version_regex"], "glow version 3.1.0 (6ede681)\n").group(1) == "3.1.0", "glow version regex")
        hosts = {"darwin-arm64": "Darwin_arm64", "darwin-x64": "Darwin_x86_64",
                 "linux-x64": "Linux_x86_64", "linux-arm64": "Linux_arm64"}
        ensure(set(default["urls"]) == set(default["binary_paths"]) == set(hosts), f"glow hosts: {default['urls']}")
        for host, asset in hosts.items():
            url = default["urls"][host]
            ensure(url == f"https://github.com/charmbracelet/glow/releases/download/v3.1.0/glow_3.1.0_{asset}.tar.gz",
                   f"glow URL for {host}: {url}")
            ensure(len(default["sha256"][url]) == 64, f"glow {host} lacks a digest")
            ensure(default["binary_paths"][host] == f"glow_3.1.0_{asset}/glow", f"glow binary path for {host}")
        # One config source, synced to glow's native path on each platform.
        roots = {root_["platform"]: (root_["source"], root_["target"]) for root_ in component["sync_roots"]}
        ensure(roots == {"darwin": ("glow/.config/glow/glow.yml", "~/Library/Preferences/glow/glow.yml"),
                         "linux": ("glow/.config/glow/glow.yml", "~/.config/glow/glow.yml")}, f"glow roots: {roots}")
        source = (root / "glow/.config/glow/glow.yml").read_text()
        ensure(re.search(r'(?m)^style: "dracula"$', source) and re.search(r"(?m)^loadRemoteImages: false$", source),
               "glow config lost its style or the remote-image guard")
        for platform, machine, asset in (("darwin", "arm64", "Darwin_arm64"), ("linux", "aarch64", "Linux_arm64")):
            with tempfile.TemporaryDirectory() as raw:
                home = Path(raw).resolve()
                app = BootstrapApp(repo_root=root, home=home, manifest=manifest, dry_run=False)
                app.platform.key = platform
                ensure(app.component_dependencies(["glow"]) == ["glow"], "glow does not bring its dependency")
                ensure("glow" not in app.installed_opt_in_components(), "glow counted as installed on a fresh home")
                native, other = roots[platform][1], roots["linux" if platform == "darwin" else "darwin"][1]
                # A glow installed elsewhere (Homebrew) writes its config on first launch: that opts no home in.
                (home / native[2:]).parent.mkdir(parents=True)
                (home / native[2:]).write_text("# glow's own default\n")
                ensure("glow" not in app.installed_opt_in_components(), f"glow's own config marked it on {platform}")
                # A dry run writes no marker either.
                dry = BootstrapApp(repo_root=root, home=home, manifest=manifest, dry_run=True)
                dry.platform.key = platform
                with contextlib.redirect_stdout(io.StringIO()):
                    dry.sync_component("glow")
                ensure("glow" not in app.installed_opt_in_components(), f"a dry run marked glow on {platform}")
                with contextlib.redirect_stdout(io.StringIO()):
                    app.sync_component("glow")
                ensure((home / native[2:]).read_text() == source, f"glow config not synced on {platform}")
                ensure(not (home / other[2:]).exists(), f"glow synced the other platform's path on {platform}")
                ensure((home / ".local/state/loomatic/glow.installed").is_file(), f"the sync wrote no marker on {platform}")
                ensure(app.installed_opt_in_components() == ["glow"], f"the install does not mark glow on {platform}")
                url = default["urls"][f"{platform}-arm64"]
                with patch("shutil.which", return_value=None), patch(
                    "os.uname", return_value=SimpleNamespace(machine=machine)
                ), patch("bootstrap_downloads.fetch", return_value=glow_tarball(f"glow_3.1.0_{asset}", "3.1.0")) as download, \
                        contextlib.redirect_stdout(io.StringIO()):
                    app.install_dependency("glow")
                download.assert_called_once_with(url, sha256=default["sha256"][url])
                installed = home / f".local/share/glow/3.1.0/glow_3.1.0_{asset}/glow"
                target = home / ".local/bin/glow"
                ensure(target.is_symlink() and target.resolve() == installed, f"glow not linked on {platform}")
                with patch.dict("os.environ", {"PATH": system_path(home / '.local/bin')}):
                    app.invalidate_dependency_probe("glow")
                    ensure(app.is_dependency_present("glow", config), f"glow did not end on the pin on {platform}")

    def test_harness_pins_are_exact_and_validated(self) -> None:
        from copy import deepcopy
        root = Path(__file__).resolve().parents[1]
        manifest = load_manifest(root / "config/bootstrap.toml")
        for name, pinned in HARNESS_PINS.items():
            config = manifest["dependencies"][name]
            ensure(config.get("pinned_version") == pinned and "minimum_version" not in config, f"{name} is not pinned exactly")
            # Only the bootstrap-managed copy satisfies a harness pin.
            ensure(config.get("managed_only") is True, f"{name} accepts unmanaged copies")
            installers = config["installers"]
            ensure(set(installers) == {"default"}, f"{name} must use one installer on every platform: {sorted(installers)}")
            urls = installers["default"].get("urls", {})
            if installers["default"]["method"] != "npm-global":
                ensure(set(urls) == {"darwin-arm64", "darwin-x64", "linux-x64", "linux-arm64"}, f"{name} lacks a platform artifact")
                ensure(set(installers["default"]["sha256"]) == set(urls.values()), f"{name} digests do not match its URLs")
        with tempfile.TemporaryDirectory() as raw:
            app = BootstrapApp(repo_root=root, home=Path(raw), manifest=manifest, dry_run=False)
            config = manifest["dependencies"]["claude-code"]
            for output, exact in (("2.1.341 (Claude Code)\n", True), ("2.1.340 (Claude Code)\n", False),
                                  ("2.1.333 (Claude Code)\n", False), ("2.2.0 (Claude Code)\n", False)):
                with patch.object(app.runner, "run", return_value=SimpleNamespace(returncode=0, stdout=output, stderr="")):
                    ensure(app.dependency_command_check_passes(config) == exact, f"pin check for {output!r}")
        broken = []
        for mutate in (
            lambda deps: deps["herdr"].__setitem__("minimum_version", "0.9.5"),
            lambda deps: deps["herdr"]["installers"]["default"].__setitem__("version", "0.9.6"),
            lambda deps: deps["pi-coding-agent"]["installers"]["default"].__setitem__("package", "@earendil-works/pi-coding-agent@1.7.0"),
            lambda deps: deps["claude-code"]["installers"].__setitem__("darwin", {"method": "brew-cask", "package": "claude-code"}),
            lambda deps: deps["codex-cli"]["installers"]["default"]["urls"].__setitem__("linux-x64", "https://example.test/latest/codex.tar.gz"),
            lambda deps: deps["worktrunk"].pop("pinned_version"),
            lambda deps: deps["herdr"]["installers"].__setitem__("brew", {"method": "package", "package": "herdr"}),
            lambda deps: deps["pi-coding-agent"]["installers"]["default"].__setitem__(
                "packages", ["@earendil-works/pi-coding-agent@1.9.1", "pi-extra@1.9.1"]),
        ):
            invalid = deepcopy(manifest)
            mutate(invalid["dependencies"])
            broken.append(bool(validate_manifest(invalid)))
        ensure(all(broken), f"invalid pins were accepted: {broken}")

    def test_npm_and_python_user_tools_are_pinned_exactly(self) -> None:
        root = Path(__file__).resolve().parents[1]
        manifest = load_manifest(root / "config/bootstrap.toml")
        dependencies = manifest["dependencies"]
        for name, config in dependencies.items():
            for installer_name, installer in config.get("installers", {}).items():
                packages = installer.get("packages") or [installer.get("package", "")]
                where = f"dependencies.{name}.installers.{installer_name}"
                if installer.get("method") == "npm-global":
                    ensure(all(re.fullmatch(r"(@[a-z0-9._-]+/)?[a-z0-9._-]+@[0-9]+\.[0-9]+\.[0-9]+", package)
                               for package in packages), f"{where} installs an unpinned npm package: {packages}")
                    ensure(bool(installer.get("before")), f"{where} lacks npm's --before cutoff")
                if installer.get("method") == "python-user":
                    ensure(all(re.fullmatch(r"[A-Za-z0-9._-]+==[0-9]+(\.[0-9]+)+", package) for package in packages),
                           f"{where} installs an unpinned Python package: {packages}")
        for name, packages in EXACT_TOOL_PINS.items():
            config = dependencies[name]
            default = config["installers"]["default"]
            ensure((default.get("packages") or [default.get("package")]) == packages, f"{name} pins {default}")
            # A pinned_version would make the probe replace any other version; these keep what is installed.
            ensure("pinned_version" not in config and not config.get("managed_only"), f"{name} must stay presence-probed")
            if name == "yaml-tools":  # The Linux package managers keep the distribution's versions.
                ensure({item["method"] for key, item in config["installers"].items() if key != "default"} == {"package-list"},
                       "yaml-tools package-manager installers changed")
        with tempfile.TemporaryDirectory() as raw:
            app = BootstrapApp(repo_root=root, home=Path(raw), manifest=manifest, dry_run=False)
            app.resolved_dependency_command = lambda command: f"/opt/fixture/bin/{command}"
            app.run_dependency_installer = lambda *args: (_ for _ in ()).throw(AssertionError(f"reinstalled {args[0]}"))
            logged: list[str] = []
            with (patch.object(app.runner, "run", return_value=SimpleNamespace(returncode=0, stdout="", stderr="")),
                  patch.object(app.runner, "log", side_effect=logged.append)):
                for name in EXACT_TOOL_PINS:
                    app.install_dependency(name)
            ensure(all(f"{name} already present" in logged for name in EXACT_TOOL_PINS), f"probe output: {logged}")
            names = ",".join(EXACT_TOOL_PINS)
            result = subprocess.run([sys.executable, str(root / "scripts/bootstrap.py"), "doctor", "--home", raw,
                                     "--components", "none", "--dependencies", names, "--format", "json"],
                                    capture_output=True, text=True, check=True)
            report = json.loads(result.stdout)
            ensure(report["supply_chain"] == {"issues": [], "ok": True}, f"doctor rejects the manifest: {report['supply_chain']}")
            ensure(set(report["dependencies"]) == set(EXACT_TOOL_PINS), f"doctor reported {sorted(report['dependencies'])}")
            ensure(all(entry["installable"] for entry in report["dependencies"].values()), f"doctor: {report['dependencies']}")

    def test_opt_in_components_need_an_installed_marker(self) -> None:
        def manifest(**component: object) -> dict[str, object]:
            base = {"kind": "sync_vast_llm", "targets": ["~/.local/share/vast-llm"]}
            return {"defaults": {"components": {"default": []}}, "components": {"kit": {**base, **component}}}

        ensure(not validate_manifest(manifest(installed_marker="~/.local/state/loomatic/kit.installed")),
               "valid marker was rejected")
        ensure(validate_manifest(manifest()), "opt-in component without installed_marker was accepted")
        # Only the state file the bootstrap writes: a target (a config the tool may write itself), another
        # component's state file or a path outside the state directory could exist without a bootstrap install.
        for marker in ("~/.local/share/vast-llm", "~/.elsewhere", "~/.local/state/loomatic/other.installed",
                       "~/.local/state/loomatic/../kit.installed", "~/.local/state/loomatic/kit", 1):
            ensure(validate_manifest(manifest(installed_marker=marker)), f"marker {marker!r} was accepted")
        deps = {"defaults": {"components": {"default": []}},
                "components": {"kit": {"kind": "dependencies", "installed_marker": "~/.local/state/loomatic/kit.x"}}}
        ensure(any("installed_marker" in issue for issue in validate_manifest(deps)), "dependencies marker not checked")
        # Every opt-in component of the real manifest follows the rule.
        real = load_manifest(Path(__file__).resolve().parents[1] / "config/bootstrap.toml")
        defaults = {name for names in real["defaults"]["components"].values() for name in names}
        for name, component in real["components"].items():
            if name not in defaults:
                ensure(component.get("installed_marker") == f"~/.local/state/loomatic/{name}.installed",
                       f"{name} marker: {component.get('installed_marker')}")
        default = manifest()
        default["defaults"] = {"components": {"default": ["kit"]}}
        ensure(not validate_manifest(default), "default component was asked for a marker")

    def test_local_pi_package_cutoff_is_a_timestamp_on_the_pi_component(self) -> None:
        def manifest(kind: str, value: object) -> dict[str, object]:
            return {"components": {"kit": {"kind": kind, "npm_before": value}}}

        ensure(not validate_manifest(manifest("sync_pi", "2026-11-03T00:00:00Z")), "valid npm_before was rejected")
        for kind, value in (("sync_pi", "2026-11-03"), ("sync_pi", 20261103), ("sync", "2026-11-03T00:00:00Z")):
            ensure(any("npm_before" in issue for issue in validate_manifest(manifest(kind, value))),
                   f"npm_before {value!r} on {kind} was accepted")
        root = Path(__file__).resolve().parents[1]
        pi = load_manifest(root / "config/bootstrap.toml")["components"]["pi"]
        ensure(bool(pi.get("npm_before")), "the pi component lacks the npm_before cutoff its local lockfiles need")

    def test_rejects_missing_or_invalid_digest(self) -> None:
        missing = {"dependencies": {"tool": {"installers": {"default": {"method": "download-binary", "url": "https://example.test/tool"}}}}}
        invalid = {"dependencies": {"tool": {"installers": {"default": installer("download-binary", "https://example.test/tool", "not-a-digest")}}}}
        ensure(validate_manifest(missing), "missing digest was accepted")
        ensure(validate_manifest(invalid), "invalid digest was accepted")

    def test_rejects_floating_urls_and_incomplete_digest_maps(self) -> None:
        floating = {"dependencies": {"tool": {"installers": {"default": installer("download-binary", "https://example.test/main/tool", "a" * 64)}}}}
        mapped = {
            "dependencies": {
                "tool": {
                    "installers": {
                        "default": {
                            "method": "download-binary",
                            "urls": {"linux-x64": "https://example.test/linux", "darwin-x64": "https://example.test/darwin"},
                            "sha256": {"https://example.test/linux": "a" * 64},
                        }
                    }
                }
            }
        }
        ensure(validate_manifest(floating), "floating URL was accepted")
        ensure(validate_manifest(mapped), "incomplete digest map was accepted")

    def test_rejects_nvm_without_immutable_revision(self) -> None:
        payload = {
            "dependencies": {
                "nvm": {
                    "installers": {
                        "default": installer(
                            "nvm-install-script",
                            "https://raw.githubusercontent.com/nvm-sh/nvm/0123456789abcdef0123456789abcdef01234567/install.sh",
                            "a" * 64,
                        )
                    }
                }
            }
        }
        ensure(validate_manifest(payload), "nvm installer without immutable revision was accepted")

    def test_selector_aliases_expand_in_order_without_duplicates(self) -> None:
        manifest = {
            "defaults": {"dependencies": {"default": ["one"]}},
            "aliases": {"dependencies": {"bundle": ["one", "two"], "extra": ["two", "three"]}},
            "dependencies": {name: {} for name in ("one", "two", "three")},
        }
        app = BootstrapApp(repo_root=Path("/repo"), home=Path("/home"), manifest=manifest, dry_run=True)
        ensure(
            app.resolve_dependencies("bundle, extra one") == ["one", "two", "three"],
            "dependency selector aliases did not expand deterministically",
        )

    def test_dependency_references_are_validated(self) -> None:
        unknown = {"dependencies": {"one": {"requires": ["missing"]}}}
        ensure(any("unknown dependency" in issue for issue in validate_manifest(unknown)), "unknown prerequisite accepted")
        cycle = {"dependencies": {"one": {"requires": ["two"]}, "two": {"requires": ["one"]}}}
        ensure(any("cycle" in issue for issue in validate_manifest(cycle)), "prerequisite cycle accepted")
        legacy = {"dependencies": {"one": {"depends_on": ["two"]}, "two": {}}}
        ensure(any("depends_on" in issue for issue in validate_manifest(legacy)), "legacy dependency key accepted")

    def test_install_preflight_is_scoped_and_orders_prerequisites(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw)
            (root / "selected").write_text("selected", encoding="utf-8")
            manifest = {
                "components": {
                    "selected": {"kind": "sync", "sync_roots": [{"source": "selected"}]},
                    "unrelated": {"kind": "sync", "sync_roots": [{"source": "missing"}]},
                },
                "dependencies": {
                    "tool": {"requires": ["prerequisite"]},
                    "prerequisite": {},
                    "unrelated": {},
                },
            }
            app = BootstrapApp(repo_root=root, home=root / "home", manifest=manifest, dry_run=True)
            probes: list[str] = []
            installs: list[str] = []
            installer_probes: list[str] = []
            app.platform.available_installers = lambda: installer_probes.append("called") or []
            app.is_dependency_present = lambda name, config: probes.append(name) or False
            app.install_dependency = lambda name: installs.append(name)
            app.sync_component = lambda name: None
            app.print_next_steps = lambda selected: None
            app.apply_install(components=["selected"], dependencies=[], skip_dependency_install=True, deps_only=False)
            ensure(probes == [], f"skip-dependency install probed dependencies: {probes}")
            ensure(installer_probes == [], f"component-only install probed package managers: {installer_probes}")
            app.apply_install(components=[], dependencies=["tool"], skip_dependency_install=False, deps_only=True)
            ensure(set(probes) == {"tool", "prerequisite"}, f"dependency preflight scope wrong: {probes}")
            ensure(installs == ["tool"], f"unexpected dependency installation: {installs}")
            try:
                app.apply_install(components=["unrelated"], dependencies=[], skip_dependency_install=True, deps_only=False)
            except Exception as error:
                ensure("missing" in str(error), f"selected missing component error unclear: {error}")
            else:
                raise AssertionError("selected missing component did not fail")
            manifest["dependencies"]["tool"]["requires"] = ["absent"]
            try:
                app.apply_install(components=[], dependencies=["tool"], skip_dependency_install=False, deps_only=True)
            except Exception as error:
                ensure("unknown dependency absent" in str(error), f"invalid prerequisite error unclear: {error}")
            else:
                raise AssertionError("unknown prerequisite did not fail")

            zsh_manifest = {
                "components": {"zsh": {"kind": "sync", "sync_roots": [{"source": "selected"}]}},
                "dependencies": {"antigen": {}, "unrelated": {}},
            }
            zsh_app = BootstrapApp(repo_root=root, home=root / "home", manifest=zsh_manifest, dry_run=True)
            zsh_probes: list[str] = []
            zsh_app.is_dependency_present = lambda name, config: zsh_probes.append(name) or True
            zsh_app.sync_component = lambda name: None
            zsh_app.clear_zsh_runtime_artifacts = lambda: None
            zsh_app.ensure_local_templates = lambda selected: None
            zsh_app.print_next_steps = lambda selected: None
            zsh_app.apply_install(components=["zsh"], dependencies=[], skip_dependency_install=True, deps_only=False)
            ensure(zsh_probes == ["antigen", "antigen"], f"zsh implicit Antigen preflight changed: {zsh_probes}")

    def test_nvm_prerequisite_is_installable_in_order(self) -> None:
        root = Path(__file__).resolve().parents[1]
        config = load_manifest(root / "config/bootstrap.toml")
        ensure(config["dependencies"]["nvm"]["requires"] == ["curl"], "nvm prerequisite drifted")
        with tempfile.TemporaryDirectory() as raw:
            ui = BootstrapApp(repo_root=root, home=Path(raw), manifest={"dependencies": {"nvm": {"requires": ["curl"]}, "curl": {}}}, dry_run=True)
            ui.is_dependency_present = lambda name, dep: True
            nvm_item = next(item for item in ui.build_selection_items() if item["name"] == "nvm")
            ensure("Depends on: curl" in nvm_item["meta"], "dependency UI does not display requires")
            app = BootstrapApp(repo_root=root, home=Path(raw), manifest=config, dry_run=True)
            installed: list[str] = []
            app.is_dependency_present = lambda name, dep: False
            app.select_dependency_installer = lambda dep: ("default", {"method": "package"})
            app.run_dependency_installer = lambda name, installer, options: installed.append(name)
            app.install_dependency("nvm")
            ensure(installed == ["curl", "nvm"], f"prerequisite installation order wrong: {installed}")

    def test_retired_opencode_and_fff_mcp_surfaces_are_absent(self) -> None:
        root = Path(__file__).resolve().parents[1]
        manifest_path = root / "config/bootstrap.toml"
        manifest = load_manifest(manifest_path)
        manifest_text = manifest_path.read_text(encoding="utf-8").lower()
        ensure("opencode" not in manifest["components"], "OpenCode remains a bootstrap component")
        ensure("fff-mcp" not in manifest["dependencies"], "FFF MCP remains a bootstrap dependency")
        ensure("fff-mcp" not in manifest_text, "FFF MCP remains in the bootstrap manifest")
        ensure(not (root / "opencode").exists(), "retired OpenCode source tree remains")
        ensure(
            not (root / ".agents/skills/customize-opencode").exists(),
            "retired OpenCode customization skill remains",
        )
        editor = (root / "nvim/.config/nvim/lua/loomatic/plugins/editor.lua").read_text(encoding="utf-8")
        ensure("dmtrKovalenko/fff.nvim" in editor, "fff.nvim editor integration was removed")

    def test_hanging_probes_end_at_the_bound_and_count_as_absent(self) -> None:
        """A version probe reads /dev/null and stops at LOOMATIC_PROBE_TIMEOUT; the run goes on."""
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw)
            tools = root / "bin"
            tools.mkdir()
            # The sleep has a unique duration, to find a leaked grandchild afterwards.
            sleeper = fake_command(tools, "sleeper", "sleep 31.731\necho 'tool 1.0.0'\n")
            reader = fake_command(tools, "reader", 'if read line; then echo "tool 1.0.0"; else exit 3; fi\n')
            good = fake_command(tools, "good", "echo 'tool 1.0.0'\n")
            app = BootstrapApp(repo_root=root, home=root / "home", manifest={"components": {}}, dry_run=False)

            def check(command: Path) -> tuple[bool, float, str]:
                config = {"detect_commands": [command.name], "version_command": [command.name, "--version"],
                          "version_regex": r"tool ([0-9.]+)", "minimum_version": "1.0.0",
                          "_resolved_detect_command": str(command)}
                output = io.StringIO()
                started = time.monotonic()
                with contextlib.redirect_stdout(output):
                    passed = app.dependency_command_check_passes(config)
                return passed, time.monotonic() - started, output.getvalue()

            with patch.dict(os.environ, {PROBE_TIMEOUT_ENV: "0.5"}), stdin_that_never_ends():
                passed, elapsed, output = check(sleeper)
                ensure(not passed, "a hanging probe counted as present")
                # The timeout result below proves the bound fired; a wall-clock lower bound races scheduler timing.
                ensure(elapsed < 10, f"the hanging probe did not end promptly: {elapsed:.2f}s")
                ensure(f"Probe timed out after 0.5s and counts as not present: {sleeper} --version" in output,
                       f"the timeout is not logged by name: {output!r}")
                passed, elapsed, output = check(reader)
                ensure(not passed and elapsed < 0.5 and "timed out" not in output,
                       f"a probe reading stdin did not get /dev/null: {passed}, {elapsed:.2f}s")
                passed, _, _ = check(good)
                ensure(passed, "the run did not go on to the next probe")
            leaked = subprocess.run(["pgrep", "-f", "sleep 31.731"], capture_output=True, text=True)
            ensure(not leaked.stdout.strip(), f"the timed-out probe left its child running: {leaked.stdout}")

    def test_installer_commands_are_not_bounded_by_the_probe_timeout(self) -> None:
        runner = Runner(dry_run=False)
        with patch.dict(os.environ, {PROBE_TIMEOUT_ENV: "0.2"}), contextlib.redirect_stdout(io.StringIO()):
            started = time.monotonic()
            result = runner.run(["sh", "-c", "sleep 0.6; echo installed"], capture_output=True)
            ensure(result.returncode == 0 and result.stdout == "installed\n" and time.monotonic() - started >= 0.6,
                   f"an installer command was cut: {result}")
            probe = runner.run(["sh", "-c", "sleep 5"], capture_output=True, check=False, probe=True)
            ensure(probe.returncode == PROBE_TIMED_OUT, f"the same command as a probe was not bounded: {probe}")

    def test_foreign_command_is_never_absent_while_the_pin_replaces_it(self) -> None:
        """A foreign ~/.local/bin/<command> is copied to the backup and replaced by one rename."""
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw).resolve()
            home = root / "home"
            source = home / ".local/share/tool/1.0.0/tool"
            source.parent.mkdir(parents=True)
            source.write_text("#!/bin/sh\necho pinned\n")
            target = home / ".local/bin/tool"
            target.parent.mkdir(parents=True)
            target.write_text("#!/bin/sh\necho foreign\n")
            target.chmod(0o750)
            app = BootstrapApp(repo_root=root / "repo", home=home, manifest={"components": {}}, dry_run=False)
            present: list[bool] = []
            moved: list[str] = []
            real_replace, real_move = os.replace, shutil.move

            def replace(src: object, dst: object, **kwargs: object) -> None:
                if Path(str(dst)) == target:
                    present.append(target.exists() or target.is_symlink())
                real_replace(src, dst, **kwargs)

            def move(src: object, dst: object, *args: object, **kwargs: object) -> object:
                moved.append(str(src))
                return real_move(src, dst, *args, **kwargs)

            with patch("os.replace", replace), patch("shutil.move", move), contextlib.redirect_stdout(io.StringIO()):
                app.link_user_command(source=source, command="tool", managed_root=source.parent.parent, replace=True)
            ensure((present, moved) == ([True], []), f"the command was absent or moved: {present}, {moved}")
            ensure(target.is_symlink() and target.resolve() == source, "the pin is not linked")
            backup = app.backup_dir / ".local/bin/tool"
            ensure(backup.read_text() == "#!/bin/sh\necho foreign\n" and backup.stat().st_mode & 0o777 == 0o750,
                   "the backup does not hold the foreign command")
            ensure(not list(target.parent.glob(".tool.bootstrap-link")), "the temporary link was left behind")


if __name__ == "__main__":
    unittest.main()
