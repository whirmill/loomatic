from __future__ import annotations

import sys

from .base import BasePlatform


class MacOSPlatform(BasePlatform):
    key = "darwin"
    installer_priority = ("brew",)

    @staticmethod
    def matches_host() -> bool:
        return sys.platform == "darwin"

    def install_packages_command(self, installer: str, packages: list[str]) -> list[str]:
        if installer == "brew":
            return ["brew", "install", *packages]
        raise ValueError(f"Unsupported installer for macOS: {installer}")
