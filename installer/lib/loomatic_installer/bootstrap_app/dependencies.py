"""Dependency installers and their checks."""
from __future__ import annotations

import os
import re
import shutil
import sys
from pathlib import Path
from typing import Any

from runner import BootstrapError, RunResult, shlex_quote

from .core import parse_version, version_at_least

# An install that left package-manager steps for an interactive run (they need sudo, which an unattended run cannot
# use) ends with this status once everything else is synced: EX_TEMPFAIL, which forge-task finish reports as a
# pending post-merge, a warning, not a failure.
PENDING_EXIT = 75
# Package managers that call sudo themselves (an AUR helper asks for the password partway through).
SELF_SUDO_INSTALLERS = frozenset({"yay", "paru"})


def needs_sudo(command: list[str] | None) -> bool:
    return bool(command) and Path(command[0]).name in {"sudo", *SELF_SUDO_INSTALLERS}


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
        home = "" if self.is_own_home() else f" --home {shlex_quote(str(self.home))}"
        rerun = f"cd {shlex_quote(str(self.repo_root))} && python3 installer/sync.py install --yes{home}"
        also = f"; and after them {', '.join(waiting)}" if waiting else ""
        self.runner.log(f"PENDING (needs sudo in an interactive run): {commands}{also}. Everything else is synced; "
                        f"the install record does not count them as installed. Run in a terminal: {rerun}")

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
                return parse_version(version) == parse_version(str(pinned))
            return version_at_least(version, str(minimum))
        except ValueError:
            return False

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
        if method == "nvm-install-script":
            self.install_nvm(
                version=installer_config["version"],
                revision=installer_config["revision"],
                url=installer_config["url"],
                sha256=installer_config["sha256"],
            )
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
                exact=bool(self.dependencies.get(name, {}).get("pinned_version")),
            )
            return
        if method == "npm-global":
            packages = installer_config.get("packages") or [installer_config["package"]]
            config = self.dependencies.get(name, {})
            self.install_npm_global(packages, managed=config if config.get("managed_only") else None,
                                    before=installer_config.get("before"))
            return
        raise BootstrapError(f"Unsupported installer method for {name}: {method}")

    def install_dependency(self, name: str, installing: set[str] | None = None) -> None:
        installing = set() if installing is None else set(installing)
        if name in installing:
            raise BootstrapError(f"Dependency cycle detected while installing: {name}")
        installing.add(name)
        config = self.dependencies[name]
        platforms = config.get("platforms")
        if platforms and self.platform.key not in platforms:
            raise BootstrapError(f"{name} is installed on {', '.join(platforms)} only, not {self.platform.key}")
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
        self.run_dependency_installer(name, installer_name, installer_config)
        self.invalidate_dependency_probe(name)
        if self.runner.dry_run or name in self.pending_sudo:
            return
        if self.is_dependency_present(name, config):
            self.log_pin_state(name, before=False)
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
            if method == "nvm-install-script":
                return f"official nvm install.sh {installer_config['version']} with PROFILE=/dev/null"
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
            return method or "custom installer"
        return "not supported on this host"
