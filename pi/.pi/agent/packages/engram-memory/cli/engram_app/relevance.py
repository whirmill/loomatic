"""Which notes concern the files the current branch changes, and the paths notes cite."""
from __future__ import annotations

import os
import re
import subprocess
import time
from collections.abc import Iterable
from pathlib import Path
from typing import Any

RELEVANT_SLOTS = 2  # recall lines reserved, within the same budget, for notes on the changed files
MIN_SCORE = 2  # a slot needs more than a shared top-level directory or one shared word
CANDIDATE_BODIES = 24  # most note bodies relevance reads: topic or title matches first, then the newest unshown notes
CHANGED_LIMIT = 200  # changed paths considered
GIT_TIMEOUT = 3.0  # seconds for all of changed_files' read-only git calls; a failed or late call adds nothing
# Path parts too common to say what a note is about.
GENERIC = frozenset(("src", "lib", "libs", "bin", "scripts", "script", "docs", "doc", "test", "tests", "spec",
                     "cli", "app", "apps", "main", "index", "init", "readme", "config", "configs", "util", "utils",
                     "common", "core", "package", "packages", "py", "md", "ts", "js", "mjs", "json", "toml", "yaml",
                     "yml", "sh", "txt", "lock", "the", "and", "for"))
# A cited path: two or more slash-separated parts, or a file name with an extension.
CITED = re.compile(r"(?<![\w.:/@~$-])(?:\./)?(?:\.?[\w-][\w.-]*/)+[\w.-]*|(?<![\w./@~$-])[\w-][\w.-]*\.[A-Za-z][\w]{0,7}\b")


def read_git(worktree: str, *args: str, deadline: float | None = None) -> list[str] | None:
    """NUL-separated output of one read-only git call, or None on any failure or once
    `deadline` (a time.monotonic() value; default GIT_TIMEOUT from now) has passed."""
    remaining = (deadline if deadline is not None else time.monotonic() + GIT_TIMEOUT) - time.monotonic()
    if remaining <= 0:
        return None
    env = {key: value for key, value in os.environ.items() if not key.startswith("GIT_")}
    try:
        result = subprocess.run(["git", "--no-optional-locks", "-C", worktree, *args], env=env,
                                capture_output=True, timeout=remaining)
    except (OSError, subprocess.SubprocessError):
        return None
    if result.returncode:
        return None
    return [item for item in result.stdout.decode(errors="replace").split("\0") if item]


def default_branch(worktree: str, deadline: float | None = None) -> str | None:
    """origin's HEAD, else origin/main, origin/master, main or master: the first that resolves."""
    head = read_git(worktree, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD", deadline=deadline)
    candidates = [head[0].strip()] if head else []
    candidates += ["refs/remotes/origin/main", "refs/remotes/origin/master", "refs/heads/main", "refs/heads/master"]
    for name in candidates:
        if read_git(worktree, "rev-parse", "--verify", "--quiet", name + "^{commit}", deadline=deadline):
            return name
    return None


def changed_files(repo: dict[str, Any] | None) -> list[str]:
    """Paths the branch changes against its default branch, plus uncommitted and untracked
    ones: repository-relative, at most CHANGED_LIMIT, empty on any Git trouble. All its
    git calls share GIT_TIMEOUT seconds."""
    worktree = repo.get("worktree") if repo else None
    if not worktree:
        return []
    calls: list[tuple[str, ...]] = [("diff", "--name-only", "-z", "HEAD"),
                                    ("ls-files", "-z", "--others", "--exclude-standard", "--directory")]
    deadline = time.monotonic() + GIT_TIMEOUT
    base = default_branch(worktree, deadline)
    if base:
        calls.insert(0, ("diff", "--name-only", "-z", f"{base}...HEAD"))
    found: dict[str, None] = {}
    for call in calls:
        for path in read_git(worktree, *call, deadline=deadline) or []:
            found.setdefault(path.strip(), None)
            if len(found) >= CHANGED_LIMIT:
                return list(found)
    return list(found)


def words(text: str) -> set[str]:
    return {word for word in re.split(r"[-_.\s]+", text.lower()) if len(word) >= 3 and word not in GENERIC}


class Changes:
    """The changed paths in the forms notes refer to them by."""

    def __init__(self, paths: Iterable[str]) -> None:
        self.paths = {path.strip("/") for path in paths if path.strip("/")}
        # A top-level directory alone says little (every topic under `pi/` shares it); a
        # deeper directory or a file stem names the area.
        self.tops = {path.split("/")[0].lower() for path in self.paths if "/" in path} - GENERIC
        self.parts = ({part.lower() for path in self.paths for part in path.split("/")[1:]}
                      | {Path(path).stem.lower() for path in self.paths}) - GENERIC
        self.words = {word for path in self.paths for part in path.split("/") for word in words(part)}
        self.names = {Path(path).name for path in self.paths if Path(path).stem.lower() not in GENERIC}

    def __bool__(self) -> bool:
        return bool(self.paths)

    def topic_score(self, topic: str | None) -> int:
        """2 for each topic segment that names a changed directory below the top level or a
        file stem, 1 for one that names a top-level directory, 1 for each further shared word."""
        score, matched = 0, set()
        for segment in str(topic or "").lower().split("/"):
            if segment and (segment in self.parts or segment in self.tops):
                score, matched = score + (2 if segment in self.parts else 1), matched | words(segment)
        return score + len((words(str(topic or "").replace("/", " ")) - matched) & self.words)

    def title_score(self, title: str | None) -> int:
        """The title's words that are words of the changed paths: only picks which bodies to read."""
        return len(words(str(title or "")) & self.words)

    def cited_score(self, body: str) -> int:
        """4 for each changed path a body cites, 3 for a cited directory or suffix of one, 1 for a file name."""
        score = 0
        for cited in {clean(item) for item in CITED.findall(body)} - {""}:
            if cited in self.paths:
                score += 4
            elif any(path.startswith(cited + "/") or path.endswith("/" + cited) for path in self.paths) and "/" in cited:
                score += 3
            elif cited in self.names:
                score += 1
        return score


def clean(cited: str) -> str:
    """A cited path without a leading ./, a trailing :line or punctuation."""
    cited = re.sub(r":\d+(?::\d+)?$", "", trim(cited)).removeprefix("./")
    return cited.rstrip("/")


def trim(cited: str) -> str:
    return cited.strip().rstrip(".,;:)`'\"")


def cited_paths(body: str) -> dict[str, bool]:
    """Every path-like token a note body cites, cleaned, in order, once, each with
    whether it was written as a directory (a trailing slash)."""
    found: dict[str, bool] = {}
    for item in CITED.findall(body):
        cited = clean(item)
        if cited:
            found[cited] = found.get(cited, False) or trim(item).endswith("/")
    return found
