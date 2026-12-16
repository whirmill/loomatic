"""The manifest's dependencies: detected, never installed. Every installer method retired (#171): the package-manager,
cask, archive and sudo steps in 8d, antigen's verified download in 8f; a tool comes from the package lists
(packages.py) or is a manual step."""
from __future__ import annotations

from typing import Any

from runner import BootstrapError


class DependenciesMixin:
    def install_dependency(self, name: str, installing: set[str] | None = None) -> None:
        installing = set() if installing is None else set(installing)
        if name in installing:
            raise BootstrapError(f"Dependency cycle detected while installing: {name}")
        installing.add(name)
        config = self.dependencies[name]
        if self.is_dependency_present(name, config):
            self.runner.log(f"{name} already present")
            return

        for requirement in config.get("requires", []):
            if requirement not in self.dependencies:
                raise BootstrapError(f"Unknown prerequisite for {name}: {requirement}")
            self.install_dependency(requirement, installing)
        raise BootstrapError(f"No supported installer is available for dependency: {name}")

    def describe_dependency_method(self, name: str, config: dict[str, Any]) -> str:
        return "not supported on this host"
