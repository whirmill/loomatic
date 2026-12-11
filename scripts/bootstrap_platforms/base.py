from __future__ import annotations

import shutil
from dataclasses import dataclass, field


@dataclass
class BasePlatform:
    key: str = "default"
    installer_priority: tuple[str, ...] = ()
    _prepared_installers: set[str] = field(default_factory=set, init=False)

    @staticmethod
    def matches_host() -> bool:
        return False

    def available_installers(self) -> list[str]:
        return [installer for installer in self.installer_priority if shutil.which(installer)]

    def preferred_installer(self, installers: dict[str, dict]) -> tuple[str, dict] | None:
        for installer in self.available_installers():
            config = installers.get(installer)
            if config:
                return installer, config
        return None

    def prepare_installer(self, installer: str, run_command, dry_run: bool) -> None:
        if installer in self._prepared_installers:
            return
        command = self.update_command(installer)
        if command:
            run_command(command, dry_run=dry_run)
        self._prepared_installers.add(installer)

    def update_command(self, installer: str) -> list[str] | None:
        return None

    def install_command(self, installer: str, package: str) -> list[str]:
        return self.install_packages_command(installer, [package])

    def install_packages_command(self, installer: str, packages: list[str]) -> list[str]:
        raise NotImplementedError
