"""The manifest's dependency installer: a verified file download (antigen). Every other former dependency comes from the
package lists (packages.py, #171): the package-manager, cask, archive and sudo steps retired with their last caller."""
from __future__ import annotations

from typing import Any

from runner import BootstrapError


class DependenciesMixin:
    def run_dependency_installer(
        self,
        name: str,
        installer_name: str,
        installer_config: dict[str, Any],
    ) -> None:
        method = installer_config.get("method")
        if method == "download-file":
            self.install_downloaded_file(
                url=self.download_url_for_host(installer_config),
                target_path=installer_config["target"],
            )
            return
        raise BootstrapError(f"Unsupported installer method for {name}: {method}")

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

        # The cached negative answer is no longer valid once an installer is
        # about to mutate this dependency's available commands or paths.
        self.invalidate_dependency_probe(name)
        preferred = self.select_dependency_installer(config)
        if not preferred:
            raise BootstrapError(f"No supported installer is available for dependency: {name}")

        installer_name, installer_config = preferred
        self.run_dependency_installer(name, installer_name, installer_config)
        self.invalidate_dependency_probe(name)
        if self.runner.dry_run or self.is_dependency_present(name, config):
            return
        raise BootstrapError(f"{name} is still unavailable after installation")

    def describe_dependency_method(self, name: str, config: dict[str, Any]) -> str:
        preferred = self.select_dependency_installer(config)
        if preferred:
            return preferred[1].get("method") or "custom installer"
        return "not supported on this host"
