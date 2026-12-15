from __future__ import annotations

import os
import sys

from .base import BasePlatform


def as_root(command: list[str]) -> list[str]:
    """command with sudo in front, or as it is when this already runs as root (a container often has no sudo)."""
    return command if os.geteuid() == 0 else ["sudo", *command]


class LinuxPlatform(BasePlatform):
    key = "linux"
    installer_priority = ("apt-get", "dnf", "yay", "pacman", "brew")

    @staticmethod
    def matches_host() -> bool:
        return sys.platform.startswith("linux")

    def update_command(self, installer: str) -> list[str] | None:
        if installer == "apt-get":
            return as_root(["apt-get", "update"])
        # Arch supports no partial upgrade: refreshing the databases (-Sy) and then installing against them leaves the
        # new package linked to libraries the system does not have yet, so the refresh upgrades the system too.
        if installer == "pacman":
            return as_root(["pacman", "-Syu", "--noconfirm"])
        if installer == "yay":
            return ["yay", "-Syu", "--noconfirm"]
        return None

    def install_packages_command(self, installer: str, packages: list[str]) -> list[str]:
        if installer == "apt-get":
            return as_root(["apt-get", "install", "-y", *packages])
        if installer == "dnf":
            return as_root(["dnf", "install", "-y", *packages])
        if installer == "pacman":
            return as_root(["pacman", "-S", "--noconfirm", *packages])
        if installer == "yay":
            return ["yay", "-S", "--noconfirm", *packages]
        if installer == "brew":
            return ["brew", "install", *packages]
        raise ValueError(f"Unsupported installer for Linux: {installer}")
