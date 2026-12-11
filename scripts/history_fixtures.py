"""Former file versions read from Git history, for the retirement tests.

Retirement tests rebuild what bootstrap once installed from the commits that installed it. The public
repository starts from one snapshot commit, so that history exists only in a clone with pre-snapshot history;
where a commit is absent the test skips, saying so, instead of failing.
"""
from __future__ import annotations

import os
import subprocess
import unittest
from pathlib import Path

# Git reads this checkout only: never the user's global config (~/.gitconfig and its local include).
GIT_ENV = {**os.environ, "GIT_CONFIG_GLOBAL": "/dev/null"}
REASON = "needs pre-snapshot Git history ({what} is not in this clone)"


def has_commit(repo: Path, rev: str) -> bool:
    return subprocess.run(["git", "cat-file", "-e", f"{rev}^{{commit}}"], cwd=repo, env=GIT_ENV,
                          capture_output=True).returncode == 0


def require_commit(repo: Path, rev: str) -> None:
    """Skip the calling test when rev is not in this clone's history."""
    if not has_commit(repo, rev):
        raise unittest.SkipTest(REASON.format(what=f"commit {rev}"))


def former_blob(repo: Path, rev: str, path: str) -> bytes:
    """path as committed in rev; skips the calling test when rev is not in this clone's history."""
    require_commit(repo, rev)
    return subprocess.run(["git", "show", f"{rev}:{path}"], cwd=repo, env=GIT_ENV, capture_output=True,
                          check=True).stdout


def require_history(found: list[str], what: str) -> None:
    """Skip when a history walk found nothing at all (no pre-snapshot history), never when it found a few."""
    if not found:
        raise unittest.SkipTest(REASON.format(what=what))
