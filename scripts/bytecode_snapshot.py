"""The bytecode under source directories, for the tests that must not write any there.

A guard compares a snapshot taken before the test with one taken after: what the test itself wrote is the
difference. Caches left by something else (an ordinary run of a launcher, an interrupted older run) are not
the test's doing, so their mere presence never fails it.
"""
from __future__ import annotations

from pathlib import Path


def snapshot(*roots: Path) -> dict[Path, int]:
    """Every __pycache__ directory under the roots and every file in one, with the file's modification time
    (-1 for a directory, whose own time a sibling's write changes)."""
    found: dict[Path, int] = {}
    for root in roots:
        for cache in root.rglob("__pycache__"):
            for path in (cache, *cache.rglob("*")):
                try:
                    found[path] = -1 if path.is_dir() else path.stat().st_mtime_ns
                except FileNotFoundError:  # removed meanwhile: not written
                    continue
    return found


def written(before: dict[Path, int], *roots: Path) -> list[str]:
    """The bytecode paths under the roots created or rewritten since the before snapshot, sorted."""
    return sorted(str(path) for path, stamp in snapshot(*roots).items() if before.get(path) != stamp)
