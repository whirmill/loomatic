#!/usr/bin/env python3
"""Where the bootstrap moves conflicting files aside, and how many runs of them it keeps.

Each run backs up under ~/.local/state/loomatic/backups/<YYYYmmdd-HHMMSS>[-<label>]/, the layout
beneath it mirroring the home; the directory appears only when the run backs something up.
After a successful run only the KEEP_RUNS most recent run directories stay. Retention removes
nothing but real run directories directly under the root, never follows a symlink, and leaves
the root alone when it is itself a symlink. bootstrap.py (beside it) re-exports every name here.
"""
from __future__ import annotations

import os
import shutil
import stat
from collections.abc import Callable
from datetime import datetime
from pathlib import Path

from loomatic_paths import BACKUPS, RUN_NAME, STATE

BACKUP_ROOT = f"{STATE}/{BACKUPS}"
KEEP_RUNS = 10


def backup_root(home: Path) -> Path:
    return home / BACKUP_ROOT


def run_backup_dir(home: Path, now: datetime | None = None, label: str | None = None) -> Path:
    """This run's directory (not created): a timestamp, an optional label, and a counter on a clash."""
    root = backup_root(home)
    name = f"{(now or datetime.now()):%Y%m%d-%H%M%S}" + (f"-{label}" if label else "")
    if not RUN_NAME.match(name):
        raise ValueError(f"invalid backup label: {label!r}")
    candidate, counter = root / name, 1
    while candidate.exists() or candidate.is_symlink():
        counter += 1
        candidate = root / f"{name}-{counter}"
    return candidate


def run_directories(root: Path) -> list[Path]:
    """The run directories under root, oldest first: real directories with a run name, never symlinks."""
    try:
        entries = list(os.scandir(root))
    except OSError:
        return []
    runs = [Path(entry.path) for entry in entries
            if RUN_NAME.match(entry.name) and entry.is_dir(follow_symlinks=False)]
    return sorted(runs, key=lambda path: path.name)


def prune_backups(
    home: Path,
    *,
    keep: int = KEEP_RUNS,
    current: Path | None = None,
    dry_run: bool = False,
    log: Callable[[str], None] = print,
) -> list[str]:
    """Remove all but the `keep` most recent run directories; the names removed (or that would be)."""
    root = backup_root(home)
    try:
        mode = os.lstat(root).st_mode
    except OSError:
        return []
    if not stat.S_ISDIR(mode):
        log(f"WARNING: {root} is not a real directory (a symlink?); old backups are not pruned")
        return []
    runs = run_directories(root)
    doomed = [path for path in runs[:max(len(runs) - keep, 0)] if path != current]
    removed: list[str] = []
    failed: list[str] = []
    for path in doomed:
        if dry_run:
            removed.append(path.name)
            continue
        try:
            # Re-check right before removing: a real directory still, never a link to elsewhere.
            if not stat.S_ISDIR(os.lstat(path).st_mode):
                continue
            shutil.rmtree(path)  # unlinks symlinks inside, never follows them
            removed.append(path.name)
        except OSError as error:
            failed.append(f"{path.name} ({error.strerror or error})")
    if removed:
        verb = "Would remove" if dry_run else "Removed"
        log(f"{verb} {len(removed)} old backup run(s) from {root}, keeping the {keep} most recent: {', '.join(removed)}")
    if failed:
        log(f"WARNING: could not remove old backup run(s) from {root}: {', '.join(failed)}")
    return removed

