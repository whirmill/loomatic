"""Planning and failure-atomic primitives used by the bootstrap synchronizer.

The planner deliberately inventories each side of a directory root once.  The
applier builds the new tree beside the live target and only swaps it in after
every copy and deletion has succeeded.  The previous tree is retained until
the swap has completed, which gives a useful rollback path when a rename
fails.
"""
from __future__ import annotations

import fnmatch
import os
import shutil
import tempfile
import uuid
from dataclasses import dataclass
from pathlib import Path
from typing import Callable


def is_transient_python_cache(relative_path: str) -> bool:
    path = Path(relative_path)
    return "__pycache__" in path.parts or path.suffix == ".pyc"


def is_excluded(relative_path: str, patterns: list[str]) -> bool:
    relative_path = relative_path.strip("/")
    for pattern in patterns:
        normalized = pattern.strip("/")
        if normalized.endswith("/***"):
            prefix = normalized[:-4].rstrip("/")
            if relative_path == prefix or relative_path.startswith(prefix + "/"):
                return True
        if fnmatch.fnmatch(relative_path, normalized):
            return True
    return False


@dataclass(frozen=True)
class DirectorySyncPlan:
    source: Path
    target: Path
    directories: tuple[Path, ...]
    files: tuple[Path, ...]
    removals: tuple[Path, ...]


def plan_directory_sync(source: Path, target: Path, *, delete: bool, exclude: list[str]) -> DirectorySyncPlan:
    """Return a complete, deterministic sync plan without changing either tree."""
    directories: set[Path] = {Path(".")}
    files: set[Path] = set()
    for root, dirnames, filenames in os.walk(source):
        root_path = Path(root)
        rel_root = root_path.relative_to(source)
        dirnames[:] = sorted(
            name for name in dirnames
            if not is_excluded((rel_root / name).as_posix(), exclude)
            and not is_transient_python_cache((rel_root / name).as_posix())
        )
        for dirname in dirnames:
            directories.add(rel_root / dirname)
        for filename in sorted(filenames):
            relative = rel_root / filename
            if not is_excluded(relative.as_posix(), exclude) and not is_transient_python_cache(
                relative.as_posix()
            ):
                files.add(relative)

    removals: list[Path] = []
    if delete and target.exists():
        # A single target walk is both cheaper and avoids decisions changing
        # while files are being copied.
        for candidate in target.rglob("*"):
            relative = candidate.relative_to(target)
            if is_excluded(relative.as_posix(), exclude):
                continue
            if candidate.is_dir():
                if relative not in directories:
                    removals.append(relative)
            elif relative not in files:
                removals.append(relative)
    return DirectorySyncPlan(
        source=source,
        target=target,
        directories=tuple(sorted(directories, key=lambda item: item.as_posix())),
        files=tuple(sorted(files, key=lambda item: item.as_posix())),
        removals=tuple(sorted(removals, key=lambda item: (len(item.parts), item.as_posix()), reverse=True)),
    )


def atomic_write_bytes(path: Path, data: bytes, *, mode: int | None = None) -> None:
    """Write a file through a sibling temporary file, leaving the old file intact on failure."""
    path.parent.mkdir(parents=True, exist_ok=True)
    temporary: Path | None = None
    try:
        with tempfile.NamedTemporaryFile(delete=False, dir=path.parent) as handle:
            temporary = Path(handle.name)
            handle.write(data)
            handle.flush()
            os.fsync(handle.fileno())
        if mode is not None:
            temporary.chmod(mode)
        os.replace(temporary, path)
        temporary = None
    finally:
        if temporary is not None and (temporary.exists() or temporary.is_symlink()):
            temporary.unlink()


def apply_directory_sync_plan(plan: DirectorySyncPlan, *, copy_file: Callable[[Path, Path], None] = shutil.copy2) -> None:
    """Apply *plan* all-or-nothing at the target-root level.

    Cleanup of the old tree intentionally happens only after the new tree is
    live.  If either rename fails, the old target is restored before raising.
    """
    target = plan.target
    target.parent.mkdir(parents=True, exist_ok=True)
    staging = Path(tempfile.mkdtemp(prefix=f".{target.name}.bootstrap-", dir=target.parent))
    old_target: Path | None = None
    installed = False
    try:
        if target.exists() or target.is_symlink():
            if target.is_dir() and not target.is_symlink():
                shutil.copytree(target, staging, dirs_exist_ok=True, symlinks=True)
            else:
                # A file target is represented as an empty root; callers that
                # require collision backups handle that before committing.
                shutil.rmtree(staging)
                staging.mkdir()
        for directory in plan.directories:
            managed = staging / directory
            # Never traverse a copied target symlink on a managed write path.
            if managed.is_symlink():
                managed.unlink()
            elif managed.exists() and not managed.is_dir():
                managed.unlink()
            managed.mkdir(parents=True, exist_ok=True)
        for relative in plan.files:
            destination = staging / relative
            destination.parent.mkdir(parents=True, exist_ok=True)
            if destination.is_symlink():
                destination.unlink()
            elif destination.is_dir():
                shutil.rmtree(destination)
            copy_file(plan.source / relative, destination)
        for relative in plan.removals:
            stale = staging / relative
            if stale.is_dir() and not stale.is_symlink():
                shutil.rmtree(stale)
            elif stale.exists() or stale.is_symlink():
                stale.unlink()

        if target.exists() or target.is_symlink():
            old_target = target.with_name(f".{target.name}.bootstrap-rollback-{uuid.uuid4().hex}")
            os.replace(target, old_target)
        try:
            os.replace(staging, target)
            installed = True
        except BaseException:
            if old_target is not None and (old_target.exists() or old_target.is_symlink()):
                os.replace(old_target, target)
                old_target = None
            raise
        # Delayed cleanup: never discard the rollback evidence before the new
        # tree is live.
        if old_target is not None:
            if old_target.is_dir() and not old_target.is_symlink():
                shutil.rmtree(old_target)
            else:
                old_target.unlink()
            old_target = None
    finally:
        if not installed and old_target is not None and (old_target.exists() or old_target.is_symlink()) and not target.exists():
            os.replace(old_target, target)
        if staging.exists() or staging.is_symlink():
            if staging.is_dir() and not staging.is_symlink():
                shutil.rmtree(staging, ignore_errors=True)
            else:
                staging.unlink(missing_ok=True)
