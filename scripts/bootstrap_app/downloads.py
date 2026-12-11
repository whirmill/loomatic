"""Downloaded binaries, archives and fonts."""
from __future__ import annotations

import contextlib
import gzip
import os
import secrets
import shutil
from collections.abc import Iterator
from pathlib import Path
from typing import Any

import bootstrap_downloads  # called through the module: one patch point for tests
from bootstrap_journal import BootstrapError
from bootstrap_sync import atomic_write_bytes

from .core import expand_user_path

# A staged install's temporary sibling: `.<final name>.bootstrap-staging-<random>`, a name nothing else uses.
STAGING_INFIX = ".bootstrap-staging-"


class DownloadsMixin:
    def host_selector_candidates(self) -> list[str]:
        machine = os.uname().machine.lower()
        arch_aliases = {
            "x86_64": ("x64", "amd64", "x86_64"),
            "amd64": ("x64", "amd64", "x86_64"),
            "aarch64": ("arm64", "aarch64"),
            "arm64": ("arm64", "aarch64"),
        }.get(machine, (machine,))
        candidates = [f"{self.platform.key}-{arch}" for arch in arch_aliases]
        candidates.extend(arch_aliases)
        candidates.extend((self.platform.key, "default"))
        return candidates

    def value_for_host(self, values: dict[str, Any], *, description: str) -> str:
        machine = os.uname().machine.lower()
        for candidate in self.host_selector_candidates():
            if candidate in values:
                return str(values[candidate])
        raise BootstrapError(f"No {description} configured for platform={self.platform.key} arch={machine}")

    def download_url_for_host(self, installer_config: dict[str, Any]) -> str:
        if "url" in installer_config:
            return str(installer_config["url"])

        urls = installer_config.get("urls", {})
        return self.value_for_host(urls, description="download URL")

    def manifest_digest_for_url(self, url: str) -> str:
        for config in self.dependencies.values():
            for installer in config.get("installers", {}).values():
                urls = [installer.get("url"), *installer.get("urls", {}).values()]
                if url in urls and installer.get("sha256"):
                    digest = installer["sha256"]
                    if isinstance(digest, dict):
                        return str(digest.get(url, ""))
                    return str(digest)
        raise BootstrapError(f"No authoritative SHA-256 configured for {url}")

    def link_user_command(self, *, source: Path, command: str, managed_root: Path | None = None,
                          replace: bool = False) -> None:
        target = self.home / ".local/bin" / command
        self.ensure_directory(target.parent)
        if self.runner.dry_run:
            self.runner.log(f"Would link {target} to {source}")
            return
        if target.exists() or target.is_symlink():
            try:
                if target.resolve() == source.resolve():
                    return
            except OSError:
                pass
            # A link into another version under the same managed root is ours:
            # upgrade it. Anything else stays untouched, unless the dependency
            # is pinned exactly: then it is the wrong version and is copied to
            # the bootstrap backup (never deleted) before the pin replaces it.
            if not (managed_root and target.is_symlink()
                    and Path(os.readlink(target)).is_relative_to(managed_root)):
                if not replace:
                    self.runner.log(f"Leaving existing command in place: {target}")
                    return
                self.runner.log(f"Replacing {target}, which is not the bootstrap-managed pinned copy")
                self.backup_before_replace(target)
            else:
                self.runner.log(f"Upgrading {target} to {source}")
            self.replace_with_link(target, source)
            return
        target.symlink_to(source)

    def replace_with_link(self, target: Path, source: Path) -> None:
        """Point target at source in one rename, so the command is never missing."""
        temporary = target.with_name(f".{target.name}.bootstrap-link")
        if temporary.is_symlink() or temporary.exists():
            temporary.unlink()
        temporary.symlink_to(source)
        os.replace(temporary, target)

    def install_downloaded_binary(self, *, url: str, binary: str) -> None:
        install_dir = self.home / ".local/bin"
        target = install_dir / binary
        if target.exists() or shutil.which(binary):
            self.runner.log(f"{binary} already present at {shutil.which(binary) or target}")
            return
        if self.runner.dry_run:
            self.runner.log(f"Would install {binary} from {url} into {target}")
            return

        self.ensure_directory(install_dir)
        # Written through a temporary sibling and one rename: the path is never a truncated executable.
        atomic_write_bytes(target, bootstrap_downloads.fetch(url, sha256=self.manifest_digest_for_url(url)), mode=0o755)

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

    def validate_archive_member_path(self, name: str) -> None:
        member_path = Path(name)
        if member_path.is_absolute() or ".." in member_path.parts:
            raise BootstrapError(f"Archive contains unsafe member path: {name}")

    def remove_stale_staging(self, parent: Path) -> None:
        """Remove the staging directories a killed install left in parent (installs hold the bootstrap lock)."""
        if not parent.is_dir() or parent.is_symlink():
            return
        for leftover in sorted(parent.glob(f".*{STAGING_INFIX}*")):
            if not leftover.is_dir() or leftover.is_symlink():
                continue
            if self.runner.dry_run:
                self.runner.log(f"Would remove {leftover}, left by an interrupted install")
                continue
            self.runner.log(f"Removing {leftover}, left by an interrupted install")
            shutil.rmtree(leftover)

    @contextlib.contextmanager
    def staged_directory(self, target: Path) -> Iterator[Path]:
        """Yield an empty temporary sibling of target; when the block completes, rename it to target.

        An exception or a stop (InstallTerminated is a SystemExit) removes the sibling, so target is
        either absent or complete. A target already there (a partial tree from an install made before
        staging) is moved to the bootstrap backup first.
        """
        self.ensure_directory(target.parent)
        while True:
            staging = target.with_name(f".{target.name}{STAGING_INFIX}{secrets.token_hex(4)}")
            try:
                staging.mkdir()
                break
            except FileExistsError:
                continue
        committed = False
        try:
            yield staging
            if target.exists() or target.is_symlink():
                self.runner.log(f"{target} is incomplete; replacing it")
                self.backup_path(target)
            os.rename(staging, target)
            committed = True
        finally:
            if not committed:
                shutil.rmtree(staging, ignore_errors=True)

    def install_archive_release(
        self,
        *,
        url: str,
        name: str,
        version: str,
        binary_path: str,
        command: str,
        ignore_detected_command: bool = False,
        raw_binary: bool = False,
        exact: bool = False,
    ) -> None:
        install_root = self.home / ".local/share" / name / version
        source = install_root / binary_path
        self.remove_stale_staging(install_root.parent)
        if exact and source.exists() and not self.runner.dry_run and not self.installed_pin_matches(command, source):
            # A self-updater rewrote the pinned directory in place; reinstall it. The directory is
            # moved, not copied: the pinned archive is extracted into this same path, and one rename
            # cannot swap a directory over a non-empty one.
            self.runner.log(f"{source} no longer reports {name} {version}; reinstalling the pinned artifact")
            self.backup_path(install_root)
        detected = shutil.which(command)
        if (detected and not (ignore_detected_command or exact)) or source.exists():
            self.runner.log(f"{command} already present at {shutil.which(command) or source}")
            if source.exists():
                self.link_user_command(source=source, command=command, managed_root=install_root.parent, replace=exact)
            return
        if self.runner.dry_run:
            self.runner.log(f"Would install {name} {version} from {url} into {install_root}")
            self.runner.log(f"Would link {self.home / '.local/bin' / command} to {source}")
            return

        self.validate_archive_member_path(binary_path)
        data = bootstrap_downloads.fetch(url, sha256=self.manifest_digest_for_url(url))
        # Unpacked beside the final directory and renamed into place only when complete: an interrupted
        # or failed install leaves no partial tree that a later run would take for "already present".
        with self.staged_directory(install_root) as staging:
            staged = staging / binary_path
            if raw_binary:
                # Upstream ships the executable itself, not an archive: as is, or gzip-compressed alone (a .gz that
                # is not a .tar.gz, as taplo ships). The digest is the download's, checked before decompression.
                if url.endswith(".gz") and not url.endswith(".tar.gz"):
                    try:
                        data = gzip.decompress(data)
                    except (OSError, EOFError) as error:
                        raise BootstrapError(f"{url} is not a gzip-compressed executable: {error}") from error
                atomic_write_bytes(staged, data, mode=0o755)
            else:
                bootstrap_downloads.extract_archive(data, staging, suffix=url)
            if not staged.is_file():
                raise BootstrapError(f"Installed archive did not contain expected command: {binary_path}")
            staged.chmod(staged.stat().st_mode | 0o755)
        self.link_user_command(source=source, command=command, managed_root=install_root.parent, replace=exact)

    def installed_pin_matches(self, command: str, source: Path) -> bool:
        """Whether an installed pinned executable still reports its pinned version."""
        for config in self.dependencies.values():
            if config.get("pinned_version") and command in config.get("detect_commands", []):
                return self.dependency_command_check_passes({**config, "_resolved_detect_command": str(source)})
        return True
