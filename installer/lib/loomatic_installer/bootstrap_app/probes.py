"""What is installed: doctor, dependency detection, pins and shims."""
from __future__ import annotations

import os
import re
import shlex
import shutil
import subprocess
import sys
from collections.abc import Iterable
from pathlib import Path
from typing import Any

from runner import RunResult
from bootstrap_manifest import validate_manifest
from harness_config import hook_python_problem
from loomatic_paths import is_managed_shim
from render_codex_config import billing_notes as codex_billing_notes

from .core import CUSTOM_KINDS, expand_user_path, version_at_least


class ProbesMixin:
    def doctor(
        self,
        *,
        components: Iterable[str] | None = None,
        dependencies: Iterable[str] | None = None,
        probe_installers: bool = True,
    ) -> dict[str, Any]:
        issues: list[str] = []
        selected_components = set(self.components if components is None else components)
        selected_dependencies = set(self.dependencies if dependencies is None else dependencies)
        checks: dict[str, Any] = {
            "python": sys.version.split()[0],
            "platform": self.platform.key,
            "available_installers": self.platform.available_installers() if probe_installers else [],
            "components": {},
            "dependencies": {},
            "supply_chain": {"ok": True, "issues": []},
        }
        manifest_issues = validate_manifest(self.manifest)
        # The package lists a selected component installs from must agree with the manifest and mise.lock; the
        # configuration-only sync installs from none of them, so it does not check them (it reads them only to name
        # the entries it skips).
        if not self.skip_dependency_install:
            manifest_issues += self.package_list_problems(selected_components)
        checks["supply_chain"] = {"ok": not manifest_issues, "issues": manifest_issues}
        issues.extend(manifest_issues)

        if sys.version_info < (3, 11):
            issues.append("Python 3.11+ is required for tomllib.")
        elif selected_components and (problem := hook_python_problem(self.home)):
            # Every install records the hooks' interpreter before syncing a component: a conflict there
            # stops it before anything is written.
            issues.append(problem)

        for name, config in self.components.items():
            if name not in selected_components:
                continue
            component_checks: dict[str, Any] = {"kind": config.get("kind"), "ok": True, "missing": []}
            if config.get("kind") == "sync":
                for sync_root in self.sync_roots_for_platform(config):
                    source = self.repo_root / sync_root["source"]
                    if not source.exists():
                        component_checks["ok"] = False
                        component_checks["missing"].append(str(source))
            elif config.get("kind") in CUSTOM_KINDS:
                problems = self.custom_component_problems(CUSTOM_KINDS[config["kind"]])
                if problems:
                    component_checks["ok"] = False
                    component_checks["missing"].extend(problems)
            if config.get("kind") == "sync_codex":
                # Informational: the app-server daemon serves its own package copy, which the codex component pins.
                component_checks["daemon"] = self.codex_daemon_state()
            checks["components"][name] = component_checks
            if not component_checks["ok"]:
                issues.extend(component_checks["missing"])

        for name, config in self.dependencies.items():
            if name not in selected_dependencies:
                continue
            dependency_checks: dict[str, Any] = {
                "detected": self.is_dependency_present(name, config),
                "installable": bool(config.get("installers") or name == "gh"),
            }
            pin = self.pin_report(name)
            if pin:
                # Informational: a wrong version is replaced by install, not a preflight failure.
                dependency_checks["pin"] = pin
            checks["dependencies"][name] = dependency_checks

        checks["billing"] = self.billing_report(selected_components)
        checks["issues"] = issues
        checks["ok"] = not issues
        return checks

    def billing_report(self, selected_components: set[str]) -> list[str]:
        """The harness billing defaults this home overrides (billing_config), for the selected harness components.
        Informational: an override is the machine's decision; an invalid one is its component's issue above."""
        notes: list[str] = []
        for name, config in self.components.items():
            custom = CUSTOM_KINDS.get(config.get("kind")) if name in selected_components else None
            if custom is None:
                continue
            try:
                if custom.style == "codex":
                    notes += codex_billing_notes(self.repo_root, self.home)
                elif report := getattr(custom.module, "billing_notes", None):
                    notes += report(self.repo_root, self.home)
            except (ValueError, OSError):
                continue
        return notes

    def is_dependency_present(self, name: str, config: dict[str, Any]) -> bool:
        cached = self._dependency_probe_cache.get(name)
        if cached is not None:
            return cached
        present = False
        for command in config.get("detect_commands", []):
            resolved = self.resolved_dependency_command(command)
            if not resolved:
                continue
            node_ok = True
            if name == "pi-coding-agent":
                node = shutil.which("node")
                # A managed nvm shim may run a newer Node than the shell PATH.
                try:
                    prefix = Path(resolved).read_bytes()[:4096].decode("utf8")
                    if is_managed_shim(prefix, "Pi"):
                        line = next(line for line in prefix.splitlines() if line.startswith("exec "))
                        node = shlex.split(line)[1]
                except (OSError, UnicodeError, StopIteration, ValueError):
                    pass
                pinned_node = self.pinned_pi_node(config)
                probe = self.runner.run([node, "--version"], capture_output=True, check=False, probe=True) if node else None
                if pinned_node is not None:
                    # Only the shim onto the pinned nvm Node satisfies the pin; the version is still probed
                    # below so that doctor reports a right-version, wrong-copy Pi as such.
                    node_ok = node == str(pinned_node) and bool(probe) and (isinstance(probe, RunResult) or (
                        probe.returncode == 0 and probe.stdout.strip() == f"v{config['node_version']}"))
                elif not probe or (not isinstance(probe, RunResult) and (probe.returncode or not version_at_least(probe.stdout.strip().removeprefix("v"), "24.0.0"))):
                    continue
            probe_config = dict(config)
            probe_config["_resolved_detect_command"] = resolved
            if self.dependency_command_check_passes(probe_config):
                if config.get("managed_only") and not self.is_managed_command(config, resolved):
                    # Right version, wrong copy (Homebrew, hand-placed): the pin needs ours.
                    continue
                if name == "pi-coding-agent" and not node_ok:
                    continue  # the shim runs another Node than the pinned one: install rewrites it
                present = True
                break
        if not present:
            present = any(expand_user_path(path_str, self.home).exists() for path_str in config.get("detect_paths", []))
            if present and any(installer.get("method") == "nvm-install-script"
                               for installer in config.get("installers", {}).values()):
                # ~/.nvm/nvm.sh alone is not enough: an older, unreadable or broken nvm gets the pinned installer.
                present = self.nvm_meets_pin(config)
        self._dependency_probe_cache[name] = present
        return present

    def invalidate_dependency_probe(self, name: str) -> None:
        """Forget a presence probe after an installer may have changed it."""
        self._dependency_probe_cache.pop(name, None)

    def resolved_dependency_command(self, command: str) -> str | None:
        """The executable the presence probe checks: ~/.local/bin first, as on PATH."""
        local_command = self.home / ".local/bin" / command
        return str(local_command) if local_command.is_file() else shutil.which(command)

    def managed_command_root(self, config: dict[str, Any]) -> Path | None:
        """Where the default installer puts a managed_only dependency's pinned copy."""
        installer = config.get("installers", {}).get("default", {})
        if installer.get("method") == "archive-release":
            return self.home / ".local/share" / installer["name"] / installer["version"]
        if installer.get("method") == "uv-tool":
            package = str(installer["package"]).partition("==")[0]
            return self.home / ".local/share/uv/tools" / re.sub(r"[-_.]+", "-", package).lower()
        if installer.get("method") == "npm-global":
            # npm install -g --prefix ~/.local: the package under its lib, bins in ~/.local/bin.
            return self.home / ".local/lib/node_modules" / str(installer["package"]).rpartition("@")[0]
        return None

    @staticmethod
    def managed_shim_target(path: Path) -> Path | None:
        """The script a managed CLI shim (`exec <node> <cli> "$@"`) runs, or None for anything else."""
        try:
            if path.is_symlink() or not path.is_file():
                return None
            text = path.read_bytes()[:4096].decode("utf8")
            if not is_managed_shim(text):
                return None
            line = next(line for line in text.splitlines() if line.startswith("exec "))
            return Path(shlex.split(line)[2])
        except (OSError, UnicodeError, StopIteration, ValueError, IndexError):
            return None

    def is_managed_path(self, config: dict[str, Any], local: Path) -> bool:
        """Whether a ~/.local/bin entry links (or, as our shim, execs) into the managed pinned install."""
        root = self.managed_command_root(config)
        if root is None or not (local.exists() or local.is_symlink()):
            return False
        target = self.managed_shim_target(local) or local
        return Path(os.path.realpath(target)).is_relative_to(os.path.realpath(root))

    def is_managed_command(self, config: dict[str, Any], resolved: str) -> bool:
        """Whether resolved is ~/.local/bin/<command> pointing into the managed pinned install."""
        local = self.home / ".local/bin" / Path(resolved).name
        if local.name == "pi" and self.managed_shim_target(local) is None:
            return False  # npm's bare link runs on the PATH (project) Node; the managed Pi is the Node-pinning shim
        return resolved == str(local) and self.is_managed_path(config, local)

    def backup_unmanaged_commands(self, config: dict[str, Any]) -> None:
        """Move a foreign ~/.local/bin/<command> to the backup before an installer would overwrite it.

        A move, not a copy: the installer (npm, uv, a package manager) writes the path itself
        afterwards, and npm and uv refuse to overwrite an executable they do not own.
        """
        for command in config.get("detect_commands", []):
            local = self.home / ".local/bin" / command
            if (local.exists() or local.is_symlink()) and not self.is_managed_path(config, local):
                self.runner.log(f"{local} is not the bootstrap-managed copy")
                self.backup_path(local)

    def command_copies(self, command: str) -> list[str]:
        """Every executable named command on PATH (plus ~/.local/bin), in lookup order."""
        directories = [self.home / ".local/bin", *(Path(part) for part in os.environ.get("PATH", "").split(os.pathsep) if part)]
        copies: list[str] = []
        seen: set[str] = set()
        for directory in directories:
            candidate = directory / command
            real_directory = os.path.realpath(directory)  # one directory may appear under two spellings
            if candidate.is_file() and os.access(candidate, os.X_OK) and real_directory not in seen:
                seen.add(real_directory)
                copies.append(str(candidate))
        return copies

    def pin_report(self, name: str) -> dict[str, Any] | None:
        """Pinned version, the command the probe resolves, its version and shadowed copies."""
        config = self.dependencies[name]
        pinned = config.get("pinned_version")
        if not pinned:
            return None
        command = config.get("detect_commands", [name])[0]
        present = self.is_dependency_present(name, config)
        resolved = self.resolved_dependency_command(command)
        copies = self.command_copies(command)
        version = self._dependency_versions.get(str(resolved)) if resolved else None
        node = self.pi_shim_node(config) if config.get("node_version") else None
        # The managed Pi on another Node than its pin is the managed copy; only its shim is rewritten.
        wrong_node = bool(node and not node["exact"] and resolved and self.is_managed_command(config, resolved))
        return {
            "pinned": str(pinned),
            "command": resolved,
            "version": version,
            "exact": present,
            # managed_only: the pinned version, but not the bootstrap-managed copy.
            "unmanaged": bool(config.get("managed_only") and not present and version == str(pinned) and not wrong_node),
            # Package-manager copies (Homebrew cask/formula) stay installed behind ~/.local/bin.
            "shadowed": [copy for copy in copies if resolved and os.path.realpath(Path(copy).parent) != os.path.realpath(Path(resolved).parent)],
            **({"node": node} if node else {}),
        }

    def pi_shim_node(self, config: dict[str, Any]) -> dict[str, Any]:
        """The Node ~/.local/bin/pi runs, against the pinned one."""
        shim = self.home / ".local/bin/pi"
        path = version = None
        try:
            line = next(line for line in shim.read_text().splitlines() if line.startswith("exec "))
            path = shlex.split(line)[1]
            probe = subprocess.run([path, "--version"], capture_output=True, text=True, timeout=30,
                                   stdin=subprocess.DEVNULL)
            version = probe.stdout.strip().removeprefix("v") or None if probe.returncode == 0 else None
        except (OSError, UnicodeError, StopIteration, ValueError, IndexError, subprocess.SubprocessError):
            pass
        pinned = str(config["node_version"])
        expected = str(self.pinned_pi_node(config))
        return {"pinned": pinned, "path": path, "version": version, "exact": path == expected and version == pinned}

    def log_pin_state(self, name: str, *, before: bool) -> None:
        report = self.pin_report(name)
        if not report:
            return
        command = report["command"] or self.dependencies[name].get("detect_commands", [name])[0]
        if before and not report["exact"]:
            found = f"{report['version']} at {command}" if report["version"] else f"no usable {command}"
            if report.get("unmanaged"):
                found += ", not the managed copy"
            self.runner.log(f"{name}: pinned {report['pinned']}, found {found}; installing the pinned artifact")
        if not before:
            for copy in report["shadowed"]:
                self.runner.log(f"{name}: {copy} stays installed, shadowed by {command}; it is not used or removed")
            path_first = shutil.which(Path(command).name)
            if report["command"] and path_first and os.path.realpath(path_first) != os.path.realpath(report["command"]):
                self.runner.log(f"{name}: PATH resolves {path_first} before {report['command']}; put ~/.local/bin first on PATH")

    def select_dependency_installer(self, config: dict[str, Any]) -> tuple[str, dict[str, Any]] | None:
        installers = config.get("installers", {})
        preferred = self.platform.preferred_installer(installers)
        if preferred:
            installer_name, installer_config = preferred
            return installer_name, dict(installer_config)

        for key in (self.platform.key, "default"):
            installer_config = installers.get(key)
            if installer_config:
                return key, dict(installer_config)
        return None
