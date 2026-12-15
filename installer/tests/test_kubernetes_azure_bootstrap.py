#!/usr/bin/env python3
"""Hermetic regressions for the opt-in kubernetes-azure component.

kubectl, helm, kubelogin, k9s, stern and argocd are pinned archive-release artifacts and azure-cli a
pinned uv tool; each is satisfied only by its bootstrap-managed copy behind
~/.local/bin. Downloads and uv are faked; every home is temporary.
"""
from __future__ import annotations

import io
import os
import subprocess
import tarfile
import tempfile
import unittest
import zipfile
from copy import deepcopy
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

from bootstrap import BootstrapApp, load_manifest
from bootstrap_manifest import validate_manifest
from gate_python import system_path

ROOT = Path(__file__).resolve().parents[2]
PINS = {"kubectl": "1.37.4", "helm": "4.3.3", "kubelogin": "0.2.22", "k9s": "0.60.0", "stern": "1.35.0",
        "argocd": "3.6.6", "azure-cli": "2.94.1"}
ARCHIVES = ("kubectl", "helm", "kubelogin", "k9s", "stern", "argocd")
PLATFORMS = {"darwin-arm64": ("darwin", "arm64"), "darwin-x64": ("darwin", "x86_64"),
             "linux-x64": ("linux", "x86_64"), "linux-arm64": ("linux", "aarch64")}
# Real version output of the pinned artifacts (darwin-arm64).
OUTPUTS = {
    "kubectl": "Client Version: v{v}\nKustomize Version: v5.8.1\n",
    "helm": "v{v}+gcd79a89\n",
    "kubelogin": "kubelogin version \ngit hash: v{v}/f341e3167eb2c077fd95f73b3c454236262299ce\n"
                 "Go version: go1.26.10\nBuild time: 2026-10-24T04:18:44Z\nPlatform: darwin/arm64\n",
    "k9s": "Version              v{v}\nCommit               04f008ac9822ce10cac1483a45e372ae75a6208d\n"
           "Date                 2026-12-06T17:14:25Z\n",
    "stern": "version: {v}\ncommit: 37fcd4cfc29f61dcd1cdfdb68de8a75e8b33c5fe\nbuilt at: 2026-10-22T13:52:12Z\n",
    "argocd": "argocd: v{v}+3d73af9\n",
    "azure-cli": '{{\n  "azure-cli": "{v}",\n  "azure-cli-core": "{v}",\n  "azure-cli-telemetry": "1.1.0",\n  "extensions": {{}}\n}}\n',
}
COMMANDS = {"kubectl": "kubectl", "helm": "helm", "kubelogin": "kubelogin", "k9s": "k9s", "stern": "stern",
            "argocd": "argocd", "azure-cli": "az"}
# az extensions the component pins on top of the toolchain (exact, pre-release allowed).
EXTENSIONS = {"az-log-analytics": ("log-analytics", "1.0.0b3")}
COMPONENT = [*PINS, *EXTENSIONS]


def ensure(condition: bool, message: str) -> None:
    if not condition:
        raise AssertionError(message)


def manifest() -> dict:
    return load_manifest(ROOT / "installer/manifest.toml")


def script(name: str, version: str) -> bytes:
    body = OUTPUTS[name].format(v=version)
    return f"#!/bin/sh\ncat <<'EOF'\n{body}EOF\n".encode()


def artifact(name: str, platform: str, version: str) -> bytes:
    """The release artifact layout the manifest names: a raw binary (kubectl, argocd), a zip (kubelogin) or a
    tarball (helm, k9s, stern) holding the binary at its binary path."""
    data = script(name, version)
    installer = manifest()["dependencies"][name]["installers"]["default"]
    if installer.get("raw_binary"):
        return data
    member = installer.get("binary_path") or installer["binary_paths"][platform]
    buffer = io.BytesIO()
    if installer["urls"][platform].endswith(".zip"):
        with zipfile.ZipFile(buffer, "w") as archive:
            archive.writestr(member, data)
    else:
        with tarfile.open(fileobj=buffer, mode="w:gz") as archive:
            info = tarfile.TarInfo(member)
            info.size, info.mode = len(data), 0o755
            archive.addfile(info, io.BytesIO(data))
    return buffer.getvalue()


def executable(path: Path, data: bytes) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_bytes(data)
    path.chmod(0o755)


class KubernetesAzureBootstrapTests(unittest.TestCase):
    def test_component_and_pins_are_declared(self) -> None:
        data = manifest()
        ensure(not validate_manifest(data), f"manifest issues: {validate_manifest(data)}")
        component = data["components"]["kubernetes-azure"]
        ensure(component["kind"] == "dependencies", "kubernetes-azure must only install dependencies")
        ensure(component["dependencies"] == COMPONENT, f"component dependencies: {component['dependencies']}")
        ensure(data["aliases"]["dependencies"]["kubernetes-azure"] == COMPONENT, "alias drifted from the component")
        for platform, defaults in data["defaults"]["components"].items():
            ensure("kubernetes-azure" not in defaults, f"kubernetes-azure is a default on {platform}; it is opt-in")
        for platform, defaults in data["defaults"]["dependencies"].items():
            ensure(not set(COMPONENT) & set(defaults), f"a kubernetes-azure dependency is a default on {platform}")
        for name, pinned in PINS.items():
            config = data["dependencies"][name]
            ensure(config["pinned_version"] == pinned and "minimum_version" not in config, f"{name} is not pinned exactly")
            ensure(config.get("managed_only") is True, f"{name} accepts unmanaged copies")
            ensure(set(config["installers"]) == {"default"}, f"{name} must use one installer everywhere")
            installer = config["installers"]["default"]
            if name == "azure-cli":
                ensure(installer["method"] == "uv-tool" and installer["package"] == "azure-cli==2.94.1", "azure-cli installer")
                ensure(installer["python"] == "3.13" and installer["exclude_newer"] == "2026-12-09T00:00:00Z", "azure-cli resolution")
                ensure(config["requires"] == ["uv"], "azure-cli must require uv")
                continue
            ensure(installer["method"] == "archive-release" and installer["version"] == pinned, f"{name} installer")
            ensure(set(installer["urls"]) == set(PLATFORMS), f"{name} lacks a platform artifact")
            ensure(set(installer["sha256"]) == set(installer["urls"].values()), f"{name} digests do not match its URLs")
        kubectl = data["dependencies"]["kubectl"]["installers"]["default"]["urls"]
        ensure(kubectl["linux-x64"] == "https://dl.k8s.io/release/v1.37.4/bin/linux/amd64/kubectl", "kubectl URL")
        helm = data["dependencies"]["helm"]["installers"]["default"]["urls"]
        ensure(helm["darwin-x64"] == "https://get.helm.sh/helm-v4.3.3-darwin-amd64.tar.gz", "helm URL")
        kubelogin = data["dependencies"]["kubelogin"]["installers"]["default"]["urls"]
        ensure(all(url.startswith("https://github.com/Azure/kubelogin/releases/download/v0.2.22/") for url in kubelogin.values()),
               "kubelogin must come from Azure/kubelogin")
        for name, repo in (("k9s", "derailed/k9s"), ("stern", "stern/stern"), ("argocd", "argoproj/argo-cd")):
            urls = data["dependencies"][name]["installers"]["default"]["urls"].values()
            ensure(all(url.startswith(f"https://github.com/{repo}/releases/download/v{PINS[name]}/") for url in urls),
                   f"{name} must come from {repo}'s v{PINS[name]} release")

    def test_version_probes_are_exact(self) -> None:
        data = manifest()
        with tempfile.TemporaryDirectory() as raw:
            app = BootstrapApp(repo_root=ROOT, home=Path(raw), manifest=data, dry_run=False)
            for name, pinned in PINS.items():
                config = data["dependencies"][name]
                major, minor, patch_level = pinned.split(".")
                for version, exact in ((pinned, True), (f"{major}.{minor}.{int(patch_level) + 1}", False),
                                       (f"{major}.{int(minor) + 1}.0", False)):
                    result = SimpleNamespace(returncode=0, stdout=OUTPUTS[name].format(v=version), stderr="")
                    with patch.object(app.runner, "run", return_value=result):
                        ensure(app.dependency_command_check_passes(config) == exact, f"{name} probe for {version}")
            # The env prefix keeps the probed az, not the PATH one.
            config = {**data["dependencies"]["azure-cli"], "_resolved_detect_command": "/home/x/.local/bin/az"}
            result = SimpleNamespace(returncode=0, stdout=OUTPUTS["azure-cli"].format(v="2.94.1"), stderr="")
            with patch.object(app.runner, "run", return_value=result) as run:
                ensure(app.dependency_command_check_passes(config), "az probe failed")
            ensure(run.call_args.args[0] == ["env", "AZURE_CORE_COLLECT_TELEMETRY=no", "/home/x/.local/bin/az",
                                             "version", "--output", "json"], f"az probe command: {run.call_args.args[0]}")

    def test_archive_pins_replace_unmanaged_copies(self) -> None:
        data = manifest()
        for name in ARCHIVES:
            installer = data["dependencies"][name]["installers"]["default"]
            command = COMMANDS[name]
            for platform, (os_key, machine) in PLATFORMS.items():
                url = installer["urls"][platform]
                with tempfile.TemporaryDirectory() as raw:
                    home = Path(raw).resolve()
                    # Homebrew already has the exact pin, and a hand-placed copy sits in ~/.local/bin.
                    brew = home / "brew/bin"
                    executable(brew / command, script(name, PINS[name]))
                    local = home / ".local/bin" / command
                    executable(local, script(name, PINS[name]))
                    app = BootstrapApp(repo_root=ROOT, home=home, manifest=data, dry_run=False)
                    app.platform.key = os_key
                    with patch("os.uname", return_value=SimpleNamespace(machine=machine)), patch(
                        "bootstrap_downloads.fetch", return_value=artifact(name, platform, PINS[name])
                    ) as download, patch.dict("os.environ", {"PATH": system_path(home / '.local/bin', brew)}):
                        before = app.pin_report(name)
                        ensure(not before["exact"] and before["unmanaged"], f"{name} {platform}: unmanaged copy accepted: {before}")
                        app.install_dependency(name)
                        download.assert_called_once_with(url, sha256=installer["sha256"][url])
                        app.invalidate_dependency_probe(name)
                        report = app.pin_report(name)
                        app.invalidate_dependency_probe(name)
                        app.install_dependency(name)
                        ensure(download.call_count == 1, f"{name} {platform}: the managed pin was reinstalled")
                    binary_path = installer.get("binary_path") or installer["binary_paths"][platform]
                    installed = home / ".local/share" / name / PINS[name] / binary_path
                    ensure(local.is_symlink() and local.resolve() == installed, f"{name} {platform} not linked from its version dir")
                    ensure(os.access(installed, os.X_OK), f"{name} {platform} is not executable")
                    ensure(report["exact"] and report["version"] == PINS[name], f"{name} {platform} pin report: {report}")
                    # Only copies inside this temporary home count: a runner may ship its own (/usr/bin/kubectl).
                    shadowed = [path for path in report["shadowed"] if path.startswith(str(home))]
                    ensure(shadowed == [str(brew / command)], f"{name} {platform}: Homebrew copy not reported: {report}")
                    backups = list(app.backup_dir.rglob(command))
                    ensure(len(backups) == 1 and backups[0].read_bytes() == script(name, PINS[name]),
                           f"{name} {platform}: the hand-placed copy was not backed up")

    def test_azure_cli_uv_tool_is_pinned_and_managed(self) -> None:
        data = manifest()
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            brew = home / "brew/bin"
            executable(brew / "az", script("azure-cli", "2.94.1"))
            # A uv at the floor, so the prerequisite is present and never downloaded.
            executable(brew / "uv", f"#!/bin/sh\necho 'uv {data['dependencies']['uv']['minimum_version']}'\n".encode())
            foreign = home / ".local/bin/az"
            executable(foreign, script("azure-cli", "2.89.0"))
            app = BootstrapApp(repo_root=ROOT, home=home, manifest=data, dry_run=False)
            real_run = app.runner.run
            installs: list[list[str]] = []

            def fake_run(command: list[str], **kwargs: object) -> object:
                if "tool" in command and "install" in command:
                    installs.append(command)
                    tool = home / ".local/share/uv/tools/azure-cli/bin/az"
                    executable(tool, script("azure-cli", "2.94.1"))
                    link = home / ".local/bin/az"
                    ensure(not link.exists() and not link.is_symlink(), "uv --force would overwrite the foreign az")
                    link.symlink_to(tool)
                    return subprocess.CompletedProcess(command, 0, "", "")
                return real_run(command, **kwargs)

            with patch.object(app.runner, "run", side_effect=fake_run), patch(
                    "bootstrap_downloads.fetch", side_effect=AssertionError("unexpected download")), patch.dict(
                    "os.environ", {"PATH": system_path(home / '.local/bin', brew)}):
                app.install_dependency("azure-cli")
                app.invalidate_dependency_probe("azure-cli")
                report = app.pin_report("azure-cli")
                app.invalidate_dependency_probe("azure-cli")
                app.install_dependency("azure-cli")
            ensure(len(installs) == 1, f"azure-cli installs: {installs}")
            tail = installs[0][installs[0].index("tool"):]
            ensure(tail == ["tool", "install", "--force", "--no-progress", "--python", "3.13",
                            "--exclude-newer", "2026-12-09T00:00:00Z", "--with", "pip", "azure-cli==2.94.1"],
                   f"uv command: {tail}")
            ensure(f"UV_TOOL_BIN_DIR={home / '.local/bin'}" in installs[0], "uv links outside ~/.local/bin")
            ensure(report["exact"] and report["version"] == "2.94.1", f"azure-cli pin report: {report}")
            shadowed = [path for path in report["shadowed"] if path.startswith(str(home))]  # not a runner's /usr/bin/az
            ensure(shadowed == [str(brew / "az")], f"Homebrew az not reported: {report}")
            backups = list(app.backup_dir.rglob("az"))
            ensure(len(backups) == 1 and backups[0].read_bytes() == script("azure-cli", "2.89.0"), "foreign az not backed up")
        with tempfile.TemporaryDirectory() as raw:
            # Homebrew's exact az alone does not satisfy the pin.
            home = Path(raw).resolve()
            executable(home / "brew/bin/az", script("azure-cli", "2.94.1"))
            app = BootstrapApp(repo_root=ROOT, home=home, manifest=data, dry_run=False)
            with patch.dict("os.environ", {"PATH": system_path(home / 'brew/bin')}):
                report = app.pin_report("azure-cli")
            ensure(not report["exact"] and report["unmanaged"] and report["version"] == "2.94.1", f"brew az accepted: {report}")

    def test_az_extension_is_pinned_exactly(self) -> None:
        data = manifest()
        config = data["dependencies"]["az-log-analytics"]
        installer = config["installers"]["default"]
        ensure(config["pinned_version"] == "1.0.0b3" and config["requires"] == ["azure-cli"], "extension pin")
        ensure(installer["method"] == "az-extension" and installer["extension"] == "log-analytics", "extension installer")
        ensure(installer["url"] == "https://azcliprod.blob.core.windows.net/cli-extensions/log_analytics-1.0.0b3-py2.py3-none-any.whl"
               and installer["sha256"] == "d35a34b5d1a1e9823fd99e770f9f8653b8cb4783a5a961e25b3fd1e62436f7a9", "extension wheel")
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            executable(home / ".local/bin/az", b"#!/bin/sh\nexit 0\n")
            app = BootstrapApp(repo_root=ROOT, home=home, manifest=data, dry_run=False)
            # `az extension show --query version -o tsv` prints the bare version; a pre-release pin matches exactly.
            for shown, exact in (("1.0.0b3", True), ("1.0.0b1", False), ("1.0.0", False), ("1.0.0b30", False)):
                with patch.object(app.runner, "run", return_value=SimpleNamespace(returncode=0, stdout=f"{shown}\n", stderr="")):
                    app.invalidate_dependency_probe("az-log-analytics")
                    ensure(app.is_dependency_present("az-log-analytics", config) == exact, f"extension probe for {shown}")
            commands: list[list[str]] = []

            def fake_run(command: list[str], **kwargs: object) -> object:
                commands.append(command)
                if "add" in command:
                    wheel = Path(command[command.index("--source") + 1])
                    ensure(wheel.name == "log_analytics-1.0.0b3-py2.py3-none-any.whl" and wheel.read_bytes() == b"wheel",
                           f"az got {wheel}")
                return subprocess.CompletedProcess(command, 0, "1.0.0b1\n", "")

            with patch.object(app.runner, "run", side_effect=fake_run), patch("bootstrap_downloads.fetch", return_value=b"wheel") as fetch:
                app.run_dependency_installer("az-log-analytics", "default", installer)
            ensure(fetch.call_args.kwargs["sha256"] == installer["sha256"], "the wheel was not verified")
            az = str(home / ".local/bin/az")
            tails = [command[command.index(az) + 1:] for command in commands if az in command]
            ensure(["extension", "remove", "--name", "log-analytics"] in tails, f"old version not removed: {tails}")
            ensure(tails[-1][:3] == ["extension", "add", "--source"] and tails[-1][-1] == "--yes", f"add: {tails}")
            ensure(all(command[:2] == ["env", "AZURE_CORE_COLLECT_TELEMETRY=no"] for command in commands if az in command),
                   "az ran with telemetry")
        with tempfile.TemporaryDirectory() as raw:
            # An az installed before `--with pip` has no pip: azure-cli is reinstalled first.
            home = Path(raw).resolve()
            tool = home / ".local/share/uv/tools/azure-cli/bin"
            executable(tool / "az", b"#!/bin/sh\nexit 0\n")
            executable(tool / "python", b"#!/bin/sh\nexit 1\n")
            (home / ".local/bin").mkdir(parents=True)
            (home / ".local/bin/az").symlink_to(tool / "az")
            app = BootstrapApp(repo_root=ROOT, home=home, manifest=data, dry_run=False)
            order: list[str] = []

            def fake_run(command: list[str], **kwargs: object) -> object:
                if command[-3:] == ["-m", "pip", "--version"]:
                    order.append("pip-check")
                    return subprocess.CompletedProcess(command, 1, "", "No module named pip")
                order.append("uv" if "tool" in command else " ".join(command[command.index(str(home / ".local/bin/az")) + 1:][:2])
                             if str(home / ".local/bin/az") in command else command[0])
                return subprocess.CompletedProcess(command, 1 if "show" in command else 0, "", "")

            with patch.object(app.runner, "run", side_effect=fake_run), patch("bootstrap_downloads.fetch", return_value=b"wheel"):
                app.run_dependency_installer("az-log-analytics", "default", installer)
            ensure(order[:2] == ["pip-check", "uv"] and order[-1] == "extension add", f"pip not restored first: {order}")

    def test_component_selection_installs_its_dependencies(self) -> None:
        data = manifest()
        with tempfile.TemporaryDirectory() as raw:
            app = BootstrapApp(repo_root=ROOT, home=Path(raw), manifest=data, dry_run=True)
            installs: list[str] = []
            app.platform.available_installers = lambda: []
            app.is_dependency_present = lambda name, config: False
            app.install_dependency = lambda name: installs.append(name)
            app.print_next_steps = lambda selected: None
            app.apply_install(components=["kubernetes-azure"], dependencies=[], skip_dependency_install=False, deps_only=False)
            ensure(installs == COMPONENT, f"kubernetes-azure installed {installs}")
            installs.clear()
            app.apply_install(components=["kubernetes-azure"], dependencies=[], skip_dependency_install=True, deps_only=False)
            ensure(installs == [], f"--skip-dependency-install still installed {installs}")
            ensure(app.resolve_dependencies("kubernetes-azure") == COMPONENT, "alias does not select the toolchain")
        # It syncs no files: an install with dependencies writes its installed marker, so --changed-since sees it.
        with tempfile.TemporaryDirectory() as raw:
            app = BootstrapApp(repo_root=ROOT, home=Path(raw), manifest=data, dry_run=False)
            marker = Path(raw) / data["components"]["kubernetes-azure"]["installed_marker"][2:]
            app.skip_dependency_install = True
            app.sync_component("kubernetes-azure")
            ensure(not marker.exists(), "a files-only run wrote the kubernetes-azure marker")
            app.skip_dependency_install = False
            app.sync_component("kubernetes-azure")
            ensure(marker.is_file(), "the kubernetes-azure install wrote no marker")
            ensure("kubernetes-azure" in app.installed_opt_in_components(), "the marker does not mark it installed")

    def test_validator_rejects_loose_pins(self) -> None:
        broken = []
        for mutate in (
            lambda d: d["dependencies"]["azure-cli"]["installers"]["default"].__setitem__("package", "azure-cli==2.93.0"),
            lambda d: d["dependencies"]["azure-cli"]["installers"]["default"].pop("exclude_newer"),
            lambda d: d["dependencies"]["azure-cli"]["installers"]["default"].__setitem__("exclude_newer", "2026-09-02"),
            lambda d: d["dependencies"]["helm"]["installers"].__setitem__("brew", {"method": "package", "package": "helm"}),
            lambda d: d["dependencies"]["kubectl"].pop("pinned_version"),
            lambda d: d["dependencies"]["k9s"]["installers"].__setitem__("brew", {"method": "package", "package": "k9s"}),
            lambda d: d["dependencies"]["stern"]["installers"]["default"].__setitem__("version", "1.34.0"),
            lambda d: d["dependencies"]["argocd"]["installers"]["default"]["sha256"].popitem(),
            lambda d: d["dependencies"]["kubelogin"]["installers"]["default"]["urls"].__setitem__(
                "linux-x64", "https://github.com/Azure/kubelogin/releases/latest/download/kubelogin-linux-amd64.zip"),
            lambda d: d["components"]["kubernetes-azure"].__setitem__("dependencies", ["kubectl", "kubectx"]),
            lambda d: d["components"]["kubernetes-azure"].__setitem__("dependencies", []),
            lambda d: d["dependencies"]["az-log-analytics"]["installers"]["default"].pop("sha256"),
            lambda d: d["dependencies"]["az-log-analytics"]["installers"]["default"].__setitem__("version", "1.0.0b2"),
            lambda d: d["dependencies"]["az-log-analytics"].__setitem__("pinned_version", "1.0.0-beta"),
        ):
            invalid = deepcopy(manifest())
            mutate(invalid)
            broken.append(bool(validate_manifest(invalid)))
        ensure(all(broken), f"invalid kubernetes-azure manifests were accepted: {broken}")


if __name__ == "__main__":
    unittest.main()
