"""Dependency installers and their checks."""
from __future__ import annotations

import json
import os
import re
import shutil
import sys
import tempfile
from pathlib import Path
from typing import Any
from urllib.parse import urlsplit

import bootstrap_downloads  # called through the module: one patch point for tests
from bootstrap_journal import BootstrapError, RunResult, shlex_quote
from bootstrap_sync import atomic_write_bytes

from .core import parse_version, version_at_least

# os.uname().machine -> the architecture in herdr-core's release targets (linux-x86_64, linux-aarch64).
HERDR_CORE_ARCHES = {"x86_64": "x86_64", "amd64": "x86_64", "aarch64": "aarch64", "arm64": "aarch64"}

# An install that left package-manager steps for an interactive run (they need sudo, which an unattended run cannot
# use) ends with this status once everything else is synced: EX_TEMPFAIL, which forge-task finish reports as a
# pending post-merge, a warning, not a failure.
PENDING_EXIT = 75
# Package managers that call sudo themselves (an AUR helper asks for the password partway through).
SELF_SUDO_INSTALLERS = frozenset({"yay", "paru"})


def needs_sudo(command: list[str] | None) -> bool:
    return bool(command) and Path(command[0]).name in {"sudo", *SELF_SUDO_INSTALLERS}


def package_list(installer_config: dict[str, Any]) -> list[str] | None:
    """The packages of a package-manager installer ("package", "package-list"), or None for any other method."""
    method = installer_config.get("method")
    if method == "package":
        return [str(installer_config["package"])]
    if method == "package-list":
        return [str(package) for package in installer_config["packages"]]
    return None


def stdin_is_terminal() -> bool:
    """Whether sudo could ask for a password here: stdin is a terminal and this process has a controlling terminal
    (/dev/tty opens), which is where sudo prompts. A terminal on stdin alone is not enough: a job started in its own
    session with a pseudo-terminal as stdin has none, and there sudo fails at once instead of prompting."""
    if sys.stdin is None or not sys.stdin.isatty():
        return False
    try:
        fd = os.open("/dev/tty", os.O_RDWR | os.O_NOCTTY)
    except OSError:
        return False
    os.close(fd)
    return True


class DependenciesMixin:
    def sudo_usable(self) -> bool:
        """Whether a package-manager step that needs sudo may run: in an interactive run (stdin and a controlling
        terminal, stdin_is_terminal) sudo prompts as always; otherwise only when sudo works without a password
        (`sudo -n true`, which never prompts). Asked once per run; never passes or stores a password."""
        if self._sudo_usable is None:
            if stdin_is_terminal():
                self._sudo_usable = True
            elif shutil.which("sudo") is None:
                self._sudo_usable = False
            else:
                result = self.runner.run(["sudo", "-n", "true"], capture_output=True, check=False, probe=True)
                self._sudo_usable = result.returncode == 0
        return self._sudo_usable

    def sudo_blocks(self, installer_name: str, packages: list[str]) -> bool:
        """Whether installer_name's refresh or install step needs sudo and this run cannot use it (sudo_usable). A
        dry run runs nothing, so nothing blocks it; an installer this platform does not know is left to fail when run."""
        try:
            steps = [self.platform.update_command(installer_name),
                     self.platform.install_packages_command(installer_name, packages)]
        except ValueError:
            return False
        return not self.runner.dry_run and any(needs_sudo(step) for step in steps) and not self.sudo_usable()

    def defer_sudo_packages(self, name: str, installer_name: str, packages: list[str]) -> bool:
        """Leave name's package-manager install for an interactive run when its refresh or install step needs sudo
        and this run cannot use it (sudo_blocks); one line now, and the end of the run names every package left and
        the command to run (report_pending_sudo). A dry run runs nothing, so it defers nothing."""
        if not self.sudo_blocks(installer_name, packages):
            return False
        steps = [self.platform.install_packages_command(installer_name, packages)]
        self.pending_sudo[name] = (installer_name, list(packages))
        self.runner.log(f"Not installing {name} now: {' '.join(steps[-1])} needs sudo, which this unattended run "
                        "cannot use (no terminal, and `sudo -n true` fails)")
        return True

    def report_pending_sudo(self) -> None:
        """The one line naming every package left for an interactive run and the command that installs them."""
        if not self.pending_sudo:
            return
        by_installer: dict[str, list[str]] = {}
        waiting = []
        for name, (installer_name, packages) in self.pending_sudo.items():
            if installer_name:
                by_installer.setdefault(installer_name, []).extend(packages)
            else:
                waiting.append(f"{name} (needs {', '.join(packages)})")
        commands = "; ".join(" ".join(self.platform.install_packages_command(installer, list(dict.fromkeys(packages))))
                             for installer, packages in by_installer.items())
        home = "" if self.home == Path.home() else f" --home {shlex_quote(str(self.home))}"
        rerun = f"cd {shlex_quote(str(self.repo_root))} && python3 scripts/bootstrap.py install --yes{home}"
        also = f"; and after them {', '.join(waiting)}" if waiting else ""
        self.runner.log(f"PENDING (needs sudo in an interactive run): {commands}{also}. Everything else is synced; "
                        f"the install record does not count them as installed. Run in a terminal: {rerun}")

    def install_gh_local(self, installer_config: dict[str, Any]) -> None:
        version = str(installer_config["version"])
        url = self.download_url_for_host(installer_config)
        install_dir = self.home / ".local/bin"
        self.ensure_directory(install_dir)

        if self.runner.dry_run:
            self.runner.log(f"Would install verified gh {version} to {install_dir / 'gh'}")
            return

        with tempfile.TemporaryDirectory(prefix="bootstrap-gh-") as tempdir_str:
            tempdir = Path(tempdir_str)
            bootstrap_downloads.extract_archive(bootstrap_downloads.fetch(url, sha256=self.manifest_digest_for_url(url)), tempdir, suffix=url)
            candidates = [path for path in tempdir.rglob("gh") if path.is_file()]
            if len(candidates) != 1:
                raise BootstrapError(f"Verified gh archive must contain exactly one gh binary, found {len(candidates)}")
            gh_binary = candidates[0]
            # One rename over the old copy: gh is never a truncated executable.
            atomic_write_bytes(install_dir / "gh", gh_binary.read_bytes(), mode=0o755)

    def install_herdr_core(self, installer_config: dict[str, Any]) -> None:
        """herdr-core on Linux as releases.herdr.dev/core/install.sh installs it, done the repository's way: the
        release manifest names the build and its SHA-256, the tarball is verified against it before anything is
        written, ~/.local/bin/herdr-core is replaced in one rename, and hc is linked beside it only when no hc
        exists (on PATH or there). Run only while herdr-core is missing: updates are hc update's, never ours, and
        no core server is started."""
        manifest_url = str(installer_config["manifest_url"])
        machine = os.uname().machine.lower()
        arch = HERDR_CORE_ARCHES.get(machine)
        if self.platform.key != "linux" or arch is None:
            raise BootstrapError(f"The bootstrap installs herdr-core on Linux x86_64/aarch64 only, not "
                                 f"{self.platform.key} {machine} (on macOS the Herdr app installs it)")
        selector = f"linux-{arch}"
        bin_dir = self.home / ".local/bin"
        target, hc = bin_dir / "herdr-core", bin_dir / "hc"
        if self.runner.dry_run:
            self.runner.log(f"Would install herdr-core ({selector}) from the build {manifest_url} names, SHA-256 "
                            f"verified, into {target}, and link {hc} only when no hc exists")
            return
        try:
            release = json.loads(bootstrap_downloads.fetch_metadata(manifest_url))
            entry = release["targets"][selector]
            url, digest, version = str(entry["url"]), str(entry["sha256"]).lower(), str(release.get("version", "?"))
        except (OSError, ValueError, KeyError, TypeError) as error:
            raise BootstrapError(f"{manifest_url} names no usable herdr-core build for {selector}: {error}") from error
        if not re.fullmatch(r"[0-9a-f]{64}", digest):
            raise BootstrapError(f"{manifest_url} gives no SHA-256 for the {selector} build; nothing was installed")
        origin = urlsplit(manifest_url).netloc
        if urlsplit(url).scheme != "https" or urlsplit(url).netloc != origin:
            raise BootstrapError(f"Refusing the herdr-core build at {url}: only https on {origin}, where its "
                                 "release manifest is, is accepted; nothing was installed")
        with tempfile.TemporaryDirectory(prefix="bootstrap-herdr-core-") as tempdir_str:
            tempdir = Path(tempdir_str)
            try:
                bootstrap_downloads.extract_archive(bootstrap_downloads.fetch(url, sha256=digest), tempdir, suffix=url)
            except (OSError, ValueError) as error:
                raise BootstrapError(f"herdr-core {version}: {error}; nothing was installed") from error
            binary = tempdir / "herdr-core"
            if binary.is_symlink() or not binary.is_file():
                raise BootstrapError(f"The herdr-core {version} archive has no herdr-core binary at its top level")
            self.ensure_directory(bin_dir)
            if target.exists() or target.is_symlink():
                # Reached only when that copy fails its probe (a working herdr-core is never replaced).
                self.backup_path(target)
            atomic_write_bytes(target, binary.read_bytes(), mode=0o755)
        self.runner.log(f"herdr-core {version} installed into {target}; it updates itself (hc update)")
        if shutil.which("hc") is None and not os.path.lexists(hc):
            hc.symlink_to("herdr-core")
            self.runner.log(f"Linked {hc} -> herdr-core")
        elif not (hc.is_symlink() and os.readlink(hc) == "herdr-core"):
            self.runner.log(f"Leaving the existing hc ({shutil.which('hc') or hc}) alone; run herdr-core directly")

    def dependency_command_check_passes(self, config: dict[str, Any]) -> bool:
        version_command = config.get("version_command")
        verify_command = version_command or config.get("verify_command")
        if not verify_command:
            return True
        command = list(verify_command)
        resolved = config.get("_resolved_detect_command")
        # Skip an `env NAME=value` prefix to reach the probed command.
        index = 0
        if command and command[0] == "env":
            index = 1
            while index < len(command) and "=" in command[index]:
                index += 1
        if resolved and index < len(command) and command[index] in config.get("detect_commands", []):
            command[index] = str(resolved)
        elif index < len(command) and command[index].startswith("~/"):
            # A tool without a version flag (Posting) is asked through its managed environment's interpreter;
            # without that environment the command found is not the managed pin.
            interpreter = self.home / command[index][2:]
            if not interpreter.is_file():
                return False
            command[index] = str(interpreter)
        result = self.runner.run(command, capture_output=True, check=False, probe=True)
        if isinstance(result, RunResult):
            return True
        if result.returncode != 0:
            return False
        if not version_command:
            return True

        pattern = config.get("version_regex")
        pinned = config.get("pinned_version")
        minimum = config.get("minimum_version")
        if not pattern or not (pinned or minimum):
            return False
        output = f"{result.stdout}\n{result.stderr}"
        match = re.search(str(pattern), output)
        if not match:
            return False
        version = match.groupdict().get("version") or match.group(1)
        if resolved:
            self._dependency_versions[str(resolved)] = version
        try:
            if pinned:
                # A pin is for consistency across machines: older and newer are both wrong.
                if not re.fullmatch(r"[0-9.]+", str(pinned)):
                    return version == str(pinned)  # a pre-release pin (1.0.0b3) matches exactly
                return parse_version(version) == parse_version(str(pinned))
            return version_at_least(version, str(minimum))
        except ValueError:
            return False

    def install_az_extension(self, name: str, installer: dict[str, Any]) -> None:
        """az extension add --source <verified wheel>; another installed version is removed first."""
        az = self.resolved_dependency_command("az") or "az"
        extension, url = str(installer["extension"]), str(installer["url"])
        env = ["env", "AZURE_CORE_COLLECT_TELEMETRY=no", az]
        if self.runner.dry_run:
            self.runner.log(f"Would add az extension {extension} from {url} (SHA-256 verified)")
            return
        # az extension add runs pip inside az's own environment; uv tool environments ship without it.
        python = Path(os.path.realpath(az)).with_name("python")
        if python.exists() and self.runner.run([str(python), "-m", "pip", "--version"], capture_output=True,
                                               check=False, probe=True).returncode != 0:
            self.runner.log("az's environment has no pip (an older azure-cli install): reinstalling azure-cli with it")
            self.run_dependency_installer("azure-cli", "default", self.dependencies["azure-cli"]["installers"]["default"])
        with tempfile.TemporaryDirectory(prefix="bootstrap-az-extension-") as tempdir_str:
            wheel = Path(tempdir_str) / url.rsplit("/", 1)[-1]  # az reads name and version from the wheel name
            wheel.write_bytes(bootstrap_downloads.fetch(url, sha256=self.manifest_digest_for_url(url)))
            shown = self.runner.run([*env, "extension", "show", "--name", extension], capture_output=True, check=False,
                                    probe=True)
            if not isinstance(shown, RunResult) and shown.returncode == 0:
                self.runner.log(f"Replacing the installed az extension {extension} with the pinned {name}")
                self.runner.run([*env, "extension", "remove", "--name", extension])
            self.runner.run([*env, "extension", "add", "--source", str(wheel), "--yes"])

    def install_rust_analyzer(self) -> None:
        """rust-analyzer the same way on every platform: the rustup component of the active toolchain, so it matches
        the rustc and std it analyzes. Without rustup nothing is installed: Rust projects need it anyway."""
        rustup = shutil.which("rustup")
        if not rustup:
            if self.runner.dry_run:
                self.runner.log("Would run rustup component add rust-analyzer (rustup is missing)")
                return
            raise BootstrapError("lsp-rust installs rust-analyzer with rustup component add rust-analyzer, and rustup is "
                                 "not on PATH: install rustup first (https://rustup.rs, or brew install rustup on macOS)")
        self.runner.run([rustup, "component", "add", "rust-analyzer"])

    def install_go_tool(self, name: str, installer_config: dict[str, Any]) -> None:
        """go install <module>@v<version> into ~/.local/bin. Go verifies the module against its checksum database
        (sum.golang.org), so the exact module version is the pin; Go itself is the user's, never installed here."""
        package = str(installer_config["package"])
        go = shutil.which("go")
        if not go:
            if self.runner.dry_run:
                self.runner.log(f"Would run go install {package} (Go is missing)")
                return
            raise BootstrapError(f"{name} is built with go install {package}, and go is not on PATH: install Go first "
                                 "(brew install go on macOS, the distribution's golang package on Linux)")
        bin_dir = self.home / ".local/bin"
        self.ensure_directory(bin_dir)
        self.runner.run(["env", f"GOBIN={bin_dir}", go, "install", package])

    def fallback_dependency_installer(self, config: dict[str, Any]) -> tuple[str, dict[str, Any]] | None:
        fallback = config.get("fallback_installer")
        if isinstance(fallback, dict):
            fallback = fallback.get(self.platform.key) or fallback.get("default")
        if not fallback:
            return None
        installer_config = config.get("installers", {}).get(fallback)
        if not installer_config:
            raise BootstrapError(f"Configured fallback installer does not exist: {fallback}")
        return str(fallback), dict(installer_config)

    def cask_without_homebrew(self, name: str, installer_config: dict[str, Any]) -> bool:
        """A brew-cask installer with a `without_homebrew` hint, on a Mac without Homebrew: log how to install the
        app by hand and skip it instead of failing the install (rex-app, a default component's app). A cask
        without the hint still fails in run_dependency_installer."""
        hint = installer_config.get("without_homebrew")
        if (installer_config.get("method") != "brew-cask" or not hint or self.platform.key != "darwin"
                or shutil.which("brew")):
            return False
        self.runner.log(f"Warning: Homebrew is missing, so {name} is not installed: {hint}; "
                        "or install Homebrew (https://brew.sh) and rerun the install")
        return True

    def run_dependency_installer(
        self,
        name: str,
        installer_name: str,
        installer_config: dict[str, Any],
    ) -> None:
        method = installer_config.get("method")
        if method in ("package", "package-list"):
            packages = [installer_config["package"]] if method == "package" else list(installer_config["packages"])
            if self.defer_sudo_packages(name, installer_name, packages):
                return
            self.platform.prepare_installer(installer_name, self.runner.run, self.runner.dry_run)
            self.runner.run(self.platform.install_packages_command(installer_name, packages))
            return
        if method == "brew-cask":
            if self.platform.key != "darwin" or not shutil.which("brew"):
                raise BootstrapError(f"Homebrew on macOS is required for the {installer_config['package']} cask")
            # --adopt: an app already in /Applications (installed by hand) is taken over, not refused or reinstalled.
            adopt = ["--adopt"] if installer_config.get("adopt") else []
            self.runner.run(["brew", "install", "--cask", *adopt, installer_config["package"]])
            return
        if method == "herdr-core-release":
            self.install_herdr_core(installer_config)
            return
        if method == "nvm-install-script":
            self.install_nvm(
                version=installer_config["version"],
                revision=installer_config["revision"],
                url=installer_config["url"],
                sha256=installer_config["sha256"],
            )
            return
        if method == "gh-release":
            self.install_gh_local(installer_config)
            return
        if method == "download-binary":
            self.install_downloaded_binary(
                url=self.download_url_for_host(installer_config),
                binary=installer_config["binary"],
            )
            return
        if method == "download-file":
            self.install_downloaded_file(
                url=self.download_url_for_host(installer_config),
                target_path=installer_config["target"],
            )
            return
        if method == "archive-release":
            binary_path = installer_config.get("binary_path")
            if not binary_path:
                binary_path = self.value_for_host(installer_config.get("binary_paths", {}), description="archive binary path")
            self.install_archive_release(
                url=self.download_url_for_host(installer_config),
                name=installer_config["name"],
                version=installer_config["version"],
                binary_path=str(binary_path),
                command=installer_config["command"],
                ignore_detected_command=bool(installer_config.get("ignore_detected_command")),
                raw_binary=bool(installer_config.get("raw_binary")),
                exact=bool(self.dependencies.get(name, {}).get("pinned_version")),
            )
            return
        if method == "npm-global":
            packages = installer_config.get("packages") or [installer_config["package"]]
            config = self.dependencies.get(name, {})
            self.install_npm_global(packages, managed=config if config.get("managed_only") else None,
                                    before=installer_config.get("before"))
            return
        if method == "uv-tool":
            config = self.dependencies.get(name, {})
            if config.get("managed_only"):
                # uv --force would overwrite a foreign ~/.local/bin copy; keep it in the backup.
                self.backup_unmanaged_commands(config)
            uv = self.home / ".local/bin/uv"
            executable = str(uv) if uv.is_file() else shutil.which("uv") or "uv"
            exclude_newer = installer_config.get("exclude_newer")
            self.runner.run([
                "env", f"UV_TOOL_BIN_DIR={self.home / '.local/bin'}",
                f"UV_TOOL_DIR={self.home / '.local/share/uv/tools'}", executable,
                "tool", "install", "--force", "--no-progress", "--python", installer_config["python"],
                *(["--exclude-newer", str(exclude_newer)] if exclude_newer else []),
                *(arg for extra in installer_config.get("with", []) for arg in ("--with", str(extra))),
                installer_config["package"],
            ])
            return
        if method == "az-extension":
            self.install_az_extension(name, installer_config)
            return
        if method == "rust-analyzer":
            self.install_rust_analyzer()
            return
        if method == "go-install":
            self.install_go_tool(name, installer_config)
            return
        raise BootstrapError(f"Unsupported installer method for {name}: {method}")

    def retire_shadowing_archive_link(self, name: str, config: dict[str, Any]) -> None:
        """Drop our pinned ~/.local/bin link once Homebrew owns the command.

        The presence probe prefers ~/.local/bin, so an old pinned link would
        otherwise keep shadowing Homebrew's newer copy.
        """
        archive = config.get("installers", {}).get("default", {})
        preferred = self.select_dependency_installer(config)
        brew = shutil.which("brew")
        if archive.get("method") != "archive-release" or not preferred or preferred[0] != "brew" or not brew:
            return
        command = archive["command"]
        target = self.home / ".local/bin" / command
        managed_root = self.home / ".local/share" / archive["name"]
        if not target.is_symlink():
            return
        link = Path(os.readlink(target))
        try:
            binary_path = archive.get("binary_path") or self.value_for_host(archive.get("binary_paths", {}), description="archive binary path")
            version_dir = managed_root / link.relative_to(managed_root).parts[0]
        except (BootstrapError, ValueError, IndexError):
            return
        # Only the exact layout an archive install creates; anything else is local.
        if link != version_dir / binary_path:
            self.runner.log(f"Leaving unrecognized {target} -> {link} in place")
            return
        # Homebrew's own copy must exist and pass the version floor first.
        provider = Path(brew).parent / command
        probe = {**config, "_resolved_detect_command": str(provider)}
        installer_name, installer_config = preferred
        if not (provider.is_file() and self.dependency_command_check_passes(probe)):
            self.runner.log(f"Installing {name} with {installer_name} before retiring {target}")
            self.run_dependency_installer(name, installer_name, installer_config)
        if self.runner.dry_run:
            self.runner.log(f"Would retire {target} in favor of {provider}")
            return
        if not (provider.is_file() and self.dependency_command_check_passes(probe)):
            self.runner.log(f"Keeping {target}: {provider} is missing or below the version floor")
            return
        self.runner.log(f"Retiring {target}; {provider} now provides {command}. {version_dir} is left for manual removal")
        target.unlink()
        self.invalidate_dependency_probe(name)

    def install_dependency(self, name: str, installing: set[str] | None = None) -> None:
        installing = set() if installing is None else set(installing)
        if name in installing:
            raise BootstrapError(f"Dependency cycle detected while installing: {name}")
        installing.add(name)
        config = self.dependencies[name]
        platforms = config.get("platforms")
        if platforms and self.platform.key not in platforms:
            raise BootstrapError(f"{name} is installed on {', '.join(platforms)} only, not {self.platform.key}")
        self.retire_shadowing_archive_link(name, config)
        if self.is_dependency_present(name, config):
            self.runner.log(f"{name} already present")
            self.log_pin_state(name, before=False)
            return
        self.log_pin_state(name, before=True)

        for requirement in config.get("requires", []):
            if requirement not in self.dependencies:
                raise BootstrapError(f"Unknown prerequisite for {name}: {requirement}")
            self.install_dependency(requirement, installing)
        waiting = [requirement for requirement in config.get("requires", []) if requirement in self.pending_sudo]
        if waiting:
            self.pending_sudo[name] = ("", waiting)
            self.runner.log(f"Not installing {name} now: it needs {', '.join(waiting)}, left for an interactive run")
            return

        if config.get("skip_with_package_flag") and os.environ.get("SKIP_PACKAGE_INSTALL") == "1":
            self.runner.log(f"Skipping {name} installation because SKIP_PACKAGE_INSTALL=1")
            return
        # The cached negative answer is no longer valid once an installer is
        # about to mutate this dependency's available commands or paths.
        self.invalidate_dependency_probe(name)
        preferred = self.select_dependency_installer(config)
        if not preferred:
            raise BootstrapError(f"No supported installer is available for dependency: {name}")

        installer_name, installer_config = preferred
        if self.cask_without_homebrew(name, installer_config):
            return
        fallback = self.fallback_dependency_installer(config)
        if fallback and fallback[0] == installer_name:
            fallback = None
        packages = package_list(installer_config) if fallback else None
        if (fallback and packages is not None and package_list(fallback[1]) is None
                and self.sudo_blocks(installer_name, packages)):
            # The package step needs sudo this unattended run cannot use, and the dependency has a verified user-local
            # fallback that needs none (neovim's upstream archive, gh's release): install that instead of leaving it.
            self.runner.log(f"Not using {installer_name} for {name}: it needs sudo, which this unattended run cannot "
                            f"use; installing its verified user-local fallback {fallback[0]} instead")
        else:
            try:
                self.run_dependency_installer(name, installer_name, installer_config)
            except BootstrapError as error:
                if not fallback or packages is None or self.runner.dry_run:
                    raise
                # A package manager that fails (no such package, a broken repository) leaves the verified fallback.
                self.runner.log(f"{name}: {installer_name} failed ({error}); using verified fallback {fallback[0]}")
            else:
                self.invalidate_dependency_probe(name)
                if self.runner.dry_run or name in self.pending_sudo:
                    return
                if self.is_dependency_present(name, config):
                    self.log_pin_state(name, before=False)
                    return
                if fallback:
                    self.runner.log(f"{name} still fails its version probe; using verified fallback {fallback[0]}")

        if fallback:
            fallback_name, fallback_config = fallback
            self.run_dependency_installer(name, fallback_name, fallback_config)
            self.invalidate_dependency_probe(name)
            if self.runner.dry_run or name in self.pending_sudo or self.is_dependency_present(name, config):
                return

        pinned, minimum = config.get("pinned_version"), config.get("minimum_version")
        requirement = f" {pinned}" if pinned else f" >= {minimum}" if minimum else ""
        raise BootstrapError(f"{name}{requirement} is still unavailable after installation")

    def describe_dependency_method(self, name: str, config: dict[str, Any]) -> str:
        preferred = self.select_dependency_installer(config)
        if preferred:
            installer_name, installer_config = preferred
            method = installer_config.get("method")
            if method == "package":
                return f"{installer_name} install {installer_config['package']}"
            if method == "package-list":
                return f"{installer_name} install " + " ".join(installer_config["packages"])
            if method == "brew-cask":
                adopt = "--adopt " if installer_config.get("adopt") else ""
                return f"brew install --cask {adopt}{installer_config['package']}"
            if method == "herdr-core-release":
                return (f"herdr-core from the build {installer_config['manifest_url']} names (SHA-256 verified) "
                        "into ~/.local/bin, hc linked only when no hc exists")
            if method == "nvm-install-script":
                return f"official nvm install.sh {installer_config['version']} with PROFILE=/dev/null"
            if method == "gh-release":
                return f"verified gh {installer_config['version']} release archive"
            if method == "download-binary":
                return f"download {installer_config['binary']} from {self.download_url_for_host(installer_config)} into ~/.local/bin"
            if method == "archive-release":
                return (
                    f"download {installer_config['name']} {installer_config['version']} "
                    f"from {self.download_url_for_host(installer_config)} into ~/.local/share"
                )
            if method == "npm-global":
                packages = installer_config.get("packages") or [installer_config["package"]]
                prefix = "--prefix ~/.local " if config.get("managed_only") else ""
                if installer_config.get("before"):
                    prefix += f"--before {installer_config['before']} "
                node = f"nvm Node {config['node_version']}: " if config.get("node_version") else ""
                return f"{node}npm install -g {prefix}" + " ".join(packages)
            if method == "uv-tool":
                exclude_newer = installer_config.get("exclude_newer")
                cutoff = f" --exclude-newer {exclude_newer}" if exclude_newer else ""
                extras = "".join(f" --with {extra}" for extra in installer_config.get("with", []))
                return f"uv tool install --python {installer_config['python']}{cutoff}{extras} {installer_config['package']} (isolated)"
            if method == "az-extension":
                return f"az extension add --source {installer_config['url']} (SHA-256 verified)"
            if method == "rust-analyzer":
                return "rustup component add rust-analyzer (the active toolchain's; needs rustup)"
            if method == "go-install":
                return f"go install {installer_config['package']} into ~/.local/bin (needs Go)"
            return method or "custom installer"
        if name == "gh":
            return "download latest gh release to ~/.local/bin/gh"
        return "not supported on this host"
