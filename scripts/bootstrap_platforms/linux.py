from __future__ import annotations

import sys

from .base import BasePlatform


class LinuxPlatform(BasePlatform):
    key = "linux"
    installer_priority = ("apt-get", "dnf", "yay", "pacman", "brew")

    @staticmethod
    def matches_host() -> bool:
        return sys.platform.startswith("linux")

    def update_command(self, installer: str) -> list[str] | None:
        if installer == "apt-get":
            return ["sudo", "apt-get", "update"]
        if installer == "pacman":
            return ["sudo", "pacman", "-Sy", "--noconfirm"]
        if installer == "yay":
            return ["yay", "-Sy", "--noconfirm"]
        return None

    def install_packages_command(self, installer: str, packages: list[str]) -> list[str]:
        if installer == "apt-get":
            return ["sudo", "apt-get", "install", "-y", *packages]
        if installer == "dnf":
            return ["sudo", "dnf", "install", "-y", *packages]
        if installer == "pacman":
            return ["sudo", "pacman", "-S", "--noconfirm", *packages]
        if installer == "yay":
            return ["yay", "-S", "--noconfirm", *packages]
        if installer == "brew":
            return ["brew", "install", *packages]
        raise ValueError(f"Unsupported installer for Linux: {installer}")
