from __future__ import annotations

import sys

from .base import BasePlatform


class LinuxPlatform(BasePlatform):
    key = "linux"
    installer_priority = ("apt-get", "dnf", "yay", "pacman", "brew")

    @staticmethod
    def matches_host() -> bool:
        return sys.platform.startswith("linux")
