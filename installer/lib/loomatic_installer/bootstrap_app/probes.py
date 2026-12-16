"""What is installed: doctor, dependency detection and shims."""
from __future__ import annotations

import os
import shutil
import sys
from collections.abc import Iterable
from pathlib import Path
from typing import Any

from bootstrap_manifest import validate_manifest
from harness_config import hook_python_problem
from render_codex_config import billing_notes as codex_billing_notes

from .core import CUSTOM_KINDS, expand_user_path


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
            checks["dependencies"][name] = {
                "detected": self.is_dependency_present(name, config),
                "installable": bool(config.get("installers")),
            }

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
        present = any(self.resolved_dependency_command(command) for command in config.get("detect_commands", []))
        if not present:
            present = any(expand_user_path(path_str, self.home).exists() for path_str in config.get("detect_paths", []))
        self._dependency_probe_cache[name] = present
        return present

    def invalidate_dependency_probe(self, name: str) -> None:
        """Forget a presence probe after an installer may have changed it."""
        self._dependency_probe_cache.pop(name, None)

    def resolved_dependency_command(self, command: str) -> str | None:
        """The executable the presence probe checks: ~/.local/bin first, as on PATH."""
        local_command = self.home / ".local/bin" / command
        return str(local_command) if local_command.is_file() else shutil.which(command)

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

    def select_dependency_installer(self, config: dict[str, Any]) -> tuple[str, dict[str, Any]] | None:
        installers = config.get("installers", {})
        for key in (self.platform.key, "default"):
            installer_config = installers.get(key)
            if installer_config:
                return key, dict(installer_config)
        return None
