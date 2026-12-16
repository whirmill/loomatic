from __future__ import annotations

import sys

from .base import BasePlatform


class MacOSPlatform(BasePlatform):
    key = "darwin"
    installer_priority = ("brew",)

    @staticmethod
    def matches_host() -> bool:
        return sys.platform == "darwin"
