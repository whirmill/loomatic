"""Verified downloads: one file (antigen), checked against the manifest's sha256 before it is written."""
from __future__ import annotations

from typing import Any

import bootstrap_downloads  # called through the module: one patch point for tests
from runner import BootstrapError
from bootstrap_sync import atomic_write_bytes

from .core import expand_user_path


class DownloadsMixin:
    def download_url_for_host(self, installer_config: dict[str, Any]) -> str:
        if "url" in installer_config:
            return str(installer_config["url"])
        raise BootstrapError(f"No download URL configured for platform={self.platform.key}")

    def manifest_digest_for_url(self, url: str) -> str:
        for config in self.dependencies.values():
            for installer in config.get("installers", {}).values():
                if url == installer.get("url") and installer.get("sha256"):
                    return str(installer["sha256"])
        raise BootstrapError(f"No authoritative SHA-256 configured for {url}")

    def install_downloaded_file(self, *, url: str, target_path: str) -> None:
        target = expand_user_path(target_path, self.home)
        if target.exists():
            self.runner.log(f"Verified download already present at {target}")
            return
        self.ensure_directory(target.parent)
        self.runner.log(f"Downloading verified file from {url} to {target}")
        if self.runner.dry_run:
            return
        atomic_write_bytes(target, bootstrap_downloads.fetch(url, sha256=self.manifest_digest_for_url(url)), mode=0o644)
