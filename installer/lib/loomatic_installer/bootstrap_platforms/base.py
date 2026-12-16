from __future__ import annotations

import shutil
from dataclasses import dataclass


@dataclass
class BasePlatform:
    key: str = "default"
    # The package managers looked for on PATH: informational (doctor, the selector's banner). The installer runs none
    # of their install or refresh steps (the package lists' steps are packages.py's).
    installer_priority: tuple[str, ...] = ()

    @staticmethod
    def matches_host() -> bool:
        return False

    def available_installers(self) -> list[str]:
        return [installer for installer in self.installer_priority if shutil.which(installer)]
