"""Files in the home: backups, repository-backed links, file and directory sync."""
from __future__ import annotations

import filecmp
import os
import shutil
import tempfile
from pathlib import Path

from bootstrap_journal import BootstrapError
from bootstrap_sync import (
    apply_directory_sync_plan,
    atomic_write_bytes,
    is_transient_python_cache,
    plan_directory_sync,
)
from harness_config import installed_launcher
from pi_config import source_roots as pi_source_roots

from .core import path_relative_to_home, unique_backup_destination


class FilesMixin:
    def backup_path(self, path: Path, *, keep: bool = False) -> None:
        """Move path into this run's backup; with keep, copy it there and leave it in place.

        A copy keeps permissions and copies a symlink as a link, never its target.
        """
        if not path.exists() and not path.is_symlink():
            return
        if self.path_resolves_within_repo(path):
            raise BootstrapError(
                f"Refusing to move {path} because it resolves inside {self.repo_root}. Bootstrap would mutate tracked dotfiles."
            )

        relative_path = path_relative_to_home(path, self.home)
        destination = unique_backup_destination(self.backup_dir / relative_path)
        self.ensure_directory(destination.parent)
        self.runner.log(f"Backing up {path} to {destination}")
        if self.runner.dry_run:
            return
        if keep:
            if path.is_dir() and not path.is_symlink():
                shutil.copytree(path, destination, symlinks=True)
            else:
                shutil.copy2(path, destination, follow_symlinks=False)
            return
        shutil.move(str(path), str(destination))
        if self._configuration_journal is not None:
            self._configuration_journal.note_delete(path)

    def backup_before_replace(self, path: Path) -> None:
        """Back up a file the caller then replaces with os.replace, so the path is never absent.

        A real directory cannot be replaced by a file in one rename; it is still moved away.
        """
        self.backup_path(path, keep=not (path.is_dir() and not path.is_symlink()))

    def backup_directory_copy(self, path: Path) -> None:
        """Record a directory/file collision without changing the live root.

        Directory plans are committed by replacing their root, so moving a
        colliding path during planning would break failure atomicity.  A copy
        retains the established backup artifact while the live tree remains a
        rollback candidate until commit succeeds.
        """
        if self.path_resolves_within_repo(path):
            raise BootstrapError(
                f"Refusing to back up {path} because it resolves inside {self.repo_root}. Bootstrap would mutate tracked dotfiles."
            )
        self.copy_into_backup(path, "Backing up {path} to {destination}")

    def copy_into_backup(self, path: Path, message: str) -> None:
        """Copy path into this run's backup, laid out like the home, logging message.

        Symlinks are copied as links, never followed; a dry run only logs.
        """
        destination = unique_backup_destination(self.backup_dir / path_relative_to_home(path, self.home))
        self.ensure_directory(destination.parent)
        self.runner.log(message.format(path=path, destination=destination))
        if self.runner.dry_run:
            return
        if path.is_dir() and not path.is_symlink():
            shutil.copytree(path, destination, symlinks=True)
        else:
            shutil.copy2(path, destination, follow_symlinks=False)

    def backup_directory_removals(self, target: Path, removals: tuple[Path, ...]) -> None:
        """Copy the unmanaged paths a directory plan removes into this run's backup.

        Only the topmost removed paths are copied (a removed directory carries its
        contents).  The live root is left untouched: the root swap removes them, so a
        failure before it loses nothing, and the journal restores the root on rollback.
        A transient Python cache (__pycache__, .pyc) is not the user's: the bootstrap
        compiles it after the swap (bootstrap_app/bytecode.py), so it is dropped unsaved.
        """
        removed = set(removals)
        for relative in sorted(removals, key=lambda item: (len(item.parts), item.as_posix())):
            if any(parent in removed for parent in relative.parents if parent != Path(".")):
                continue
            if is_transient_python_cache(relative.as_posix()):
                continue
            self.copy_into_backup(target / relative, "Moving unmanaged path {path} to the backup {destination}")

    def path_resolves_within_repo(self, path: Path) -> bool:
        if not path.exists() and not path.is_symlink():
            return False
        try:
            resolved = path.resolve(strict=False)
        except OSError:
            return False
        return resolved == self.repo_root or self.repo_root in resolved.parents

    def materialize_repo_backed_symlink(self, path: Path) -> None:
        if not path.is_symlink():
            return
        if not self.path_resolves_within_repo(path):
            return

        if path.is_dir():
            self.runner.log(f"Replaced repo-backed directory symlink {path} with a real directory")
            if self.runner.dry_run:
                return
            temp_dir = Path(tempfile.mkdtemp(prefix="bootstrap-dir-"))
            try:
                package_root = self.home / ".pi/agent/packages"
                if path == package_root or path in package_root.parents or package_root in path.parents:
                    # Legacy Pi directory links must not bypass the package file
                    # allowlist by importing checkout node_modules/caches. Keep
                    # unrelated packages and non-package paths as before.
                    allowed = {target for _, target, _ in pi_source_roots(self.repo_root, self.home)
                               if target.is_relative_to(package_root)}
                    managed = {package_root / target.relative_to(package_root).parts[0] for target in allowed}
                    def ignore_package_extras(directory: str, names: list[str]) -> set[str]:
                        ignored = set()
                        for name in names:
                            candidate = Path(directory) / name
                            if (any(candidate.is_relative_to(root) for root in managed)
                                    and candidate not in allowed
                                    and not any(candidate in target.parents for target in allowed)):
                                ignored.add(name)
                        return ignored
                    shutil.copytree(path, temp_dir, dirs_exist_ok=True, ignore=ignore_package_extras)
                else:
                    self.copy_directory_contents(path, temp_dir)
                path.unlink()
                self.ensure_directory(path)
                self.copy_directory_contents(temp_dir, path)
            finally:
                shutil.rmtree(temp_dir, ignore_errors=True)
            return

        self.runner.log(f"Replaced repo-backed file symlink {path} with a real file")
        if self.runner.dry_run:
            return
        resolved_target = path.resolve(strict=False)
        if not resolved_target.exists():
            path.unlink()
            return
        with tempfile.NamedTemporaryFile(delete=False) as handle:
            temp_path = Path(handle.name)
        try:
            shutil.copy2(resolved_target, temp_path)
            path.unlink()
            self.ensure_directory(path.parent)
            shutil.move(str(temp_path), str(path))
        finally:
            if temp_path.exists():
                temp_path.unlink()

    def materialize_repo_backed_target_path(self, path: Path) -> None:
        if path == self.home:
            return
        try:
            relative = path.relative_to(self.home)
        except ValueError:
            return

        current = self.home
        for segment in relative.parts:
            current = current / segment
            self.materialize_repo_backed_symlink(current)

    def materialize_repo_backed_paths_under(self, root_path: Path) -> None:
        if not root_path.exists():
            return
        if self.runner.dry_run:
            return
        root_path = root_path.resolve(strict=False)
        if root_path in self._materialized_root_inventory:
            return
        # Inventory once, in deterministic shallow-to-deep order.  A parent
        # directory materialization can replace descendants, so re-check each
        # candidate before acting rather than traversing the root again.
        candidates = sorted(root_path.rglob("*"), key=lambda path: (len(path.parts), path.as_posix()))
        for path in candidates:
            if path.is_symlink() and self.path_resolves_within_repo(path):
                self.materialize_repo_backed_symlink(path)
        self._materialized_root_inventory.add(root_path)

    def copy_directory_contents(self, source: Path, destination: Path) -> None:
        self.ensure_directory(destination)
        for item in source.iterdir():
            target = destination / item.name
            if item.is_dir():
                shutil.copytree(item, target, dirs_exist_ok=True)
            else:
                shutil.copy2(item, target)

    def installed_content(self, source: Path, target: Path) -> bytes | None:
        """The bytes sync_file writes at target when they are not the source's own: a Python launcher installed into
        ~/.local/bin starts on the hooks' interpreter link (harness_config.installed_launcher); None for a copy."""
        if target.parent != self.home / ".local/bin" or not source.is_file():
            return None
        content = source.read_bytes()
        installed = installed_launcher(content, self.home)
        return None if installed == content else installed

    def files_match(self, source: Path, target: Path) -> bool:
        """Whether target already holds what sync_file installs from source (installed_content, else a copy)."""
        if not target.exists() or target.is_symlink() or target.is_dir():
            return False
        try:
            installed = self.installed_content(source, target)
            if installed is not None:
                return target.read_bytes() == installed
            return filecmp.cmp(source, target, shallow=False)
        except OSError:
            return False

    def sync_file(self, source: Path, target: Path, *, backup: bool) -> None:
        self.materialize_repo_backed_target_path(target)
        self.ensure_directory(target.parent)

        if target.is_symlink() and self.path_resolves_within_repo(target):
            self.materialize_repo_backed_symlink(target)

        if backup and (target.exists() or target.is_symlink()) and not self.files_match(source, target):
            self.backup_before_replace(target)
        elif target.is_dir():
            self.backup_path(target)

        self.runner.log(f"Syncing file {target} from {source}")
        if self.runner.dry_run:
            return

        installed = self.installed_content(source, target)
        with tempfile.NamedTemporaryFile(delete=False, dir=str(target.parent)) as handle:
            temp_path = Path(handle.name)
        try:
            if installed is None:
                shutil.copy2(source, temp_path)
            else:
                temp_path.write_bytes(installed)
                shutil.copystat(source, temp_path)
            # One rename: the old file (or link) stays at target until the new one replaces it.
            os.replace(temp_path, target)
            if self._configuration_journal is not None:
                self._configuration_journal.note_write(target, source.read_bytes() if installed is None else installed,
                                                       source.stat().st_mode & 0o777)
        finally:
            if temp_path.exists():
                temp_path.unlink()

    def sync_rendered(self, content: bytes, target: Path, *, source: Path, backup: bool) -> None:
        """sync_file for a file rendered at install time (a root contract with this home's profile): `source` names
        the template it comes from in the log; the write is one rename, journaled like a copy."""
        self.materialize_repo_backed_target_path(target)
        self.ensure_directory(target.parent)
        if target.is_symlink() and self.path_resolves_within_repo(target):
            self.materialize_repo_backed_symlink(target)
        current = target.read_bytes() if target.is_file() and not target.is_symlink() else None
        if backup and (target.exists() or target.is_symlink()) and current != content:
            self.backup_before_replace(target)
        elif target.is_dir():
            self.backup_path(target)
        self.runner.log(f"Syncing file {target} rendered from {source}")
        if self.runner.dry_run:
            return
        atomic_write_bytes(target, content, mode=0o644)
        if self._configuration_journal is not None:
            self._configuration_journal.note_write(target, content, 0o644)

    def sync_directory(self, source: Path, target: Path, *, delete: bool, exclude: list[str]) -> None:
        """Synchronize a directory from a precomputed plan in one root swap."""
        self.materialize_repo_backed_target_path(target)
        if target.exists() and not target.is_dir():
            self.backup_path(target)
        self.materialize_repo_backed_paths_under(target)
        plan = plan_directory_sync(source, target, delete=delete, exclude=exclude)
        for relative in plan.files:
            collision = target / relative
            if collision.is_dir() and not collision.is_symlink():
                self.backup_directory_copy(collision)
        for relative in plan.files:
            self.runner.log(f"Syncing file {target / relative} from {source / relative}")
        self.backup_directory_removals(target, plan.removals)
        if not self.runner.dry_run:
            apply_directory_sync_plan(plan)
