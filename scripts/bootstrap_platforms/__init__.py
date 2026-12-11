from __future__ import annotations

from .base import BasePlatform
from .linux import LinuxPlatform
from .macos import MacOSPlatform


def detect_platform() -> BasePlatform:
    platform = MacOSPlatform() if MacOSPlatform.matches_host() else LinuxPlatform()
    if isinstance(platform, MacOSPlatform):
        platform.key = "darwin"
        platform.installer_priority = ("brew",)
    else:
        platform.key = "linux"
        platform.installer_priority = ("apt-get", "dnf", "yay", "pacman", "brew")
    return platform
