#!/usr/bin/env python3
"""Hermetic regressions for the language-server dependencies Neovim runs.

The defaults (bash, Docker, Compose, YAML, TOML, HTML/CSS/ESLint/JSON, Python, Lua, Markdown,
JS/TS, StyLua) install on every machine; the stack-specific ones (Rust, Go, Terraform, SQL,
Tailwind) are opt-in. Downloads, npm, go and rustup are faked; every home is temporary.
"""
from __future__ import annotations

import gzip
import io
import os
import subprocess
import sys
import tarfile
import tempfile
import unittest
import zipfile
from copy import deepcopy
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

import bootstrap_pins
from bootstrap import BootstrapApp, load_manifest
from bootstrap_journal import BootstrapError
from bootstrap_manifest import validate_manifest
from gate_python import system_path

ROOT = Path(__file__).resolve().parents[1]
PLATFORMS = {"darwin-arm64": ("darwin", "arm64"), "darwin-x64": ("darwin", "x86_64"),
             "linux-x64": ("linux", "x86_64"), "linux-arm64": ("linux", "aarch64")}
DEFAULT_SERVERS = ["lsp-markdown", "lsp-web", "lsp-js-ts", "lsp-lua", "lsp-python", "lsp-bash", "lsp-docker",
                   "lsp-compose", "lsp-yaml", "lsp-toml", "stylua"]
OPT_IN_SERVERS = ["lsp-rust", "lsp-go", "lsp-terraform", "lsp-sql", "lsp-tailwind"]
# npm packages, exact, with the npm --before cutoff (the day after each publish).
NPM_PINS = {
    "lsp-web": ("vscode-langservers-extracted@4.10.0", "2024-05-09T00:00:00Z"),
    "lsp-bash": ("bash-language-server@5.8.1", "2026-09-20T00:00:00Z"),
    "lsp-docker": ("dockerfile-language-server-nodejs@0.15.0", "2025-10-16T00:00:00Z"),
    "lsp-compose": ("@microsoft/compose-language-service@1.0.0", "2026-07-30T00:00:00Z"),
    "lsp-yaml": ("yaml-language-server@2.0.0", "2026-10-17T00:00:00Z"),
    "lsp-tailwind": ("@tailwindcss/language-server@0.16.0", "2026-07-18T00:00:00Z"),
}
# Exact release pins and the real version output of their darwin-arm64 artifacts.
ARCHIVE_PINS = {
    "lsp-toml": ("taplo", "0.10.0", "taplo {v}\n"),
    "stylua": ("stylua", "2.6.0", "stylua {v}\n"),
    "lsp-terraform": ("terraform-ls", "0.39.1", "{v}\n"),
    "lsp-sql": ("postgres-language-server", "0.28.2", "Version: {v}\n"),
}
GOPLS_OUTPUT = "golang.org/x/tools/gopls v{v}\n    golang.org/x/tools/gopls@v{v} h1:fixture=\n"


def ensure(condition: bool, message: str) -> None:
    if not condition:
        raise AssertionError(message)


def manifest() -> dict:
    return load_manifest(ROOT / "config/bootstrap.toml")


def script(output: str) -> bytes:
    return f"#!/bin/sh\ncat <<'EOF'\n{output}EOF\n".encode()


def artifact(installer: dict, platform: str, data: bytes) -> bytes:
    """The release layout the installer expects: a (gzip-compressed) raw binary, a zip or a tarball."""
    url = installer["urls"][platform]
    member = installer.get("binary_path") or installer["binary_paths"][platform]
    if installer.get("raw_binary"):
        return gzip.compress(data) if url.endswith(".gz") else data
    buffer = io.BytesIO()
    if url.endswith(".zip"):
        with zipfile.ZipFile(buffer, "w") as archive:
            archive.writestr(member, data)
    else:
        with tarfile.open(fileobj=buffer, mode="w:gz") as archive:
            info = tarfile.TarInfo(member)
            info.size, info.mode = len(data), 0o755
            archive.addfile(info, io.BytesIO(data))
    return buffer.getvalue()


class LanguageServerBootstrapTests(unittest.TestCase):
    def test_defaults_and_opt_ins_are_split(self) -> None:
        data = manifest()
        ensure(not validate_manifest(data), f"manifest issues: {validate_manifest(data)}")
        aliases = data["aliases"]["dependencies"]
        ensure(aliases["lsp"] == DEFAULT_SERVERS, f"lsp alias: {aliases['lsp']}")
        ensure(aliases["lsp-extra"] == OPT_IN_SERVERS, f"lsp-extra alias: {aliases['lsp-extra']}")
        for platform, defaults in data["defaults"]["dependencies"].items():
            ensure(set(DEFAULT_SERVERS) <= set(defaults), f"a default language server is missing on {platform}")
            ensure(not set(OPT_IN_SERVERS) & set(defaults), f"an opt-in language server is a default on {platform}")
        ensure(set(DEFAULT_SERVERS) <= set(aliases["full"]), "full alias lacks a default language server")
        ensure("lsp-svg" not in data["dependencies"], "lsp-svg is now lsp-web (the whole vscode-langservers-extracted)")
        # One npm package gives html, cssls, eslint and jsonls: one dependency, never four.
        packages = [installer.get("package", "") for config in data["dependencies"].values()
                    for installer in config.get("installers", {}).values()]
        ensure(sum(package.startswith("vscode-langservers-extracted@") for package in packages) == 1,
               "vscode-langservers-extracted is installed by more than one dependency")

    def test_npm_language_servers_are_exact_with_cutoff_and_nvm(self) -> None:
        data = manifest()
        for name, config in data["dependencies"].items():
            for installer in config.get("installers", {}).values():
                if installer.get("method") == "npm-global":
                    # A fresh host has no npm until nvm installs Node: every npm tool requires nvm.
                    ensure("nvm" in config.get("requires", []), f"{name} installs with npm but does not require nvm")
        for name, (package, before) in NPM_PINS.items():
            installer = data["dependencies"][name]["installers"]
            ensure(set(installer) == {"default"}, f"{name} installers: {sorted(installer)}")
            ensure(installer["default"] == {"method": "npm-global", "package": package, "before": before},
                   f"{name} npm pin: {installer['default']}")

    def test_archive_pins_install_and_probe_exactly(self) -> None:
        data = manifest()
        for name, (command, version, output) in ARCHIVE_PINS.items():
            config = data["dependencies"][name]
            ensure(config["pinned_version"] == version and config.get("managed_only") is True, f"{name} pin")
            installer = config["installers"]["default"]
            ensure(set(config["installers"]) == {"default"} and installer["method"] == "archive-release", f"{name} installer")
            ensure(set(installer["urls"]) == set(PLATFORMS), f"{name} lacks a platform artifact")
            ensure(set(installer["sha256"]) == set(installer["urls"].values()), f"{name} digests do not match its URLs")
            for platform, (os_key, machine) in PLATFORMS.items():
                url = installer["urls"][platform]
                with tempfile.TemporaryDirectory() as raw:
                    home = Path(raw).resolve()
                    app = BootstrapApp(repo_root=ROOT, home=home, manifest=data, dry_run=False)
                    app.platform.key = os_key
                    body = script(output.format(v=version))
                    with patch("os.uname", return_value=SimpleNamespace(machine=machine)), patch(
                        "bootstrap_downloads.fetch", return_value=artifact(installer, platform, body)
                    ) as download, patch.dict("os.environ", {"PATH": system_path(home / ".local/bin")}):
                        app.install_dependency(name)
                        download.assert_called_once_with(url, sha256=installer["sha256"][url])
                        app.invalidate_dependency_probe(name)
                        ensure(app.pin_report(name)["exact"], f"{name} {platform}: pin not satisfied after install")
                    installed = home / ".local/share" / installer["name"] / version / installer["binary_path"]
                    link = home / ".local/bin" / command
                    ensure(link.is_symlink() and link.resolve() == installed, f"{name} {platform} not linked")
                    ensure(installed.read_bytes() == body and os.access(installed, os.X_OK),
                           f"{name} {platform}: the installed binary is not the (decompressed) release")
            with tempfile.TemporaryDirectory() as raw:
                app = BootstrapApp(repo_root=ROOT, home=Path(raw), manifest=data, dry_run=False)
                for found, exact in ((version, True), ("0.0.1", False)):
                    result = SimpleNamespace(returncode=0, stdout=output.format(v=found), stderr="")
                    with patch.object(app.runner, "run", return_value=result):
                        ensure(app.dependency_command_check_passes(config) == exact, f"{name} probe for {found}")

    def test_a_corrupt_gzip_binary_installs_nothing(self) -> None:
        data = manifest()
        installer = data["dependencies"]["lsp-toml"]["installers"]["default"]
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            app = BootstrapApp(repo_root=ROOT, home=home, manifest=data, dry_run=False)
            app.platform.key = "linux"
            with patch("os.uname", return_value=SimpleNamespace(machine="x86_64")), patch(
                    "bootstrap_downloads.fetch", return_value=b"not gzip"), patch.dict(
                    "os.environ", {"PATH": system_path(home / ".local/bin")}):
                with self.assertRaises(BootstrapError) as raised:
                    app.install_dependency("lsp-toml")
            ensure("not a gzip-compressed executable" in str(raised.exception), str(raised.exception))
            ensure(not (home / ".local/share/taplo" / installer["version"]).exists(), "a partial taplo was left behind")
            ensure(not (home / ".local/bin/taplo").exists(), "a broken taplo was linked")

    def test_gopls_is_go_installed_at_its_exact_module_version(self) -> None:
        data = manifest()
        config = data["dependencies"]["lsp-go"]
        ensure(config["pinned_version"] == "0.25.0" and config["installers"] == {"default": {
            "method": "go-install", "package": "golang.org/x/tools/gopls@v0.25.0", "version": "0.25.0"}},
            f"lsp-go: {config}")
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            go_bin = home / "go-sdk/bin"
            go_bin.mkdir(parents=True)
            go = go_bin / "go"
            go.write_text("#!/bin/sh\nexit 0\n")
            go.chmod(0o755)
            app = BootstrapApp(repo_root=ROOT, home=home, manifest=data, dry_run=False)
            app.is_dependency_present = lambda name, dep: False
            app.select_dependency_installer = lambda dep: ("default", dict(dep["installers"]["default"]))
            with patch.dict("os.environ", {"PATH": system_path(go_bin)}), patch.object(app.runner, "run") as run:
                with self.assertRaises(BootstrapError):  # the faked presence probe never passes afterwards
                    app.install_dependency("lsp-go")
            ensure(run.call_args_list[0].args[0] == ["env", f"GOBIN={home / '.local/bin'}", str(go), "install",
                                                     "golang.org/x/tools/gopls@v0.25.0"],
                   f"go install command: {run.call_args_list}")
            # Without Go nothing runs and the error says what to install.
            with patch.dict("os.environ", {"PATH": system_path()}), patch("shutil.which", return_value=None), \
                    patch.object(app.runner, "run") as run:
                with self.assertRaises(BootstrapError) as raised:
                    app.run_dependency_installer("lsp-go", "default", config["installers"]["default"])
            ensure(not run.called and "install Go first" in str(raised.exception), str(raised.exception))
            for found, exact in (("0.25.0", True), ("0.18.1", False)):
                result = SimpleNamespace(returncode=0, stdout=GOPLS_OUTPUT.format(v=found), stderr="")
                with patch.object(app.runner, "run", return_value=result):
                    ensure(app.dependency_command_check_passes(config) == exact, f"gopls probe for {found}")
        source = bootstrap_pins.upstream_source("lsp-go", config)
        ensure(source.url == "https://proxy.golang.org/golang.org/x/tools/gopls/@latest", f"gopls upstream: {source}")
        upper = bootstrap_pins.upstream_source("x", {"installers": {"default": {
            "method": "go-install", "package": "github.com/BurntSushi/toml/cmd/tomlv@v1.0.0"}}})
        ensure(upper.url == "https://proxy.golang.org/github.com/!burnt!sushi/toml/cmd/tomlv/@latest", upper.url or "")

    def test_rust_analyzer_comes_from_rustup_everywhere(self) -> None:
        data = manifest()
        config = data["dependencies"]["lsp-rust"]
        ensure(config["installers"] == {"default": {"method": "rust-analyzer"}}, f"lsp-rust installers: {config['installers']}")
        with tempfile.TemporaryDirectory() as raw:
            app = BootstrapApp(repo_root=ROOT, home=Path(raw), manifest=data, dry_run=False)
            for platform, installers in (("darwin", ["brew"]), ("linux", ["apt-get"]), ("linux", ["pacman"])):
                app.platform.key = platform
                with patch.object(app.platform, "available_installers", return_value=installers):
                    ensure(app.select_dependency_installer(config)[0] == "default", f"lsp-rust on {platform} {installers}")
                with patch("shutil.which", return_value="/fixture/bin/rustup"), patch.object(app.runner, "run") as run:
                    app.run_dependency_installer("lsp-rust", "default", config["installers"]["default"])
                ensure(run.call_args.args[0] == ["/fixture/bin/rustup", "component", "add", "rust-analyzer"],
                       f"rustup command: {run.call_args}")
                with patch("shutil.which", return_value=None), patch.object(app.runner, "run") as run:
                    with self.assertRaises(BootstrapError) as raised:
                        app.run_dependency_installer("lsp-rust", "default", config["installers"]["default"])
                ensure(not run.called and "install rustup first" in str(raised.exception), str(raised.exception))

    def test_validator_rejects_a_loose_language_server(self) -> None:
        data = manifest()
        for mutate in (
            lambda deps: deps["lsp-toml"]["installers"]["default"]["urls"].__setitem__(
                "linux-x64", "https://github.com/tamasfe/taplo/releases/latest/download/taplo-linux-x86_64.gz"),
            lambda deps: deps["stylua"]["installers"].__setitem__("brew", {"method": "package", "package": "stylua"}),
            lambda deps: deps["lsp-go"]["installers"]["default"].__setitem__("version", "0.24.0"),
            lambda deps: deps["lsp-sql"]["installers"]["default"]["sha256"].popitem(),
        ):
            invalid = deepcopy(data)
            mutate(invalid["dependencies"])
            ensure(bool(validate_manifest(invalid)), "a loose language-server pin was accepted")

    def test_doctor_reports_opt_in_servers_without_installing_them(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            names = ",".join(OPT_IN_SERVERS)
            result = subprocess.run([sys.executable, str(ROOT / "scripts/bootstrap.py"), "doctor", "--home", raw,
                                     "--components", "none", "--dependencies", "lsp-extra", "--format", "json"],
                                    capture_output=True, text=True, check=True,
                                    env={**os.environ, "PATH": system_path()})
            import json
            report = json.loads(result.stdout)
            ensure(set(report["dependencies"]) == set(names.split(",")), f"doctor reported {sorted(report['dependencies'])}")
            ensure(all(entry["installable"] for entry in report["dependencies"].values()), f"doctor: {report['dependencies']}")


if __name__ == "__main__":
    unittest.main()
