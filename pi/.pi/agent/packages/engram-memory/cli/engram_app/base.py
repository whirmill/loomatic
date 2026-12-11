"""Files, Git and the memory root: locking, registration and repository identity."""
from __future__ import annotations

import fcntl
import hashlib
import json
import os
import re
import subprocess
import tempfile
import time
from contextlib import contextmanager
from pathlib import Path
from typing import Any, Iterator

LOCK_WAIT = 10.0
MARKER = {"format": 1, "application": "pi-engram-memory"}


def digest(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def plain(path: Path) -> None:
    if any(p.is_symlink() for p in (path, *path.parents)):
        raise ValueError("Memory paths must not contain symlinks")


def read_json(path: Path) -> Any:
    plain(path)
    return json.loads(path.read_text())


def atomic_json(path: Path, value: Any) -> None:
    plain(path)
    with tempfile.NamedTemporaryFile(dir=path.parent, prefix=".write-", delete=False) as stream:
        temp = Path(stream.name)
        try:
            stream.write((json.dumps(value, indent=2, ensure_ascii=False) + "\n").encode())
            stream.flush()
            os.fsync(stream.fileno())
            os.replace(temp, path)
        finally:
            temp.unlink(missing_ok=True)


def git(cwd: Path, *args: str, optional: bool = False) -> str | None:
    env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
    result = subprocess.run(["git", "--no-optional-locks", "-C", str(cwd), *args],
                            env=env, capture_output=True, text=True, timeout=10)
    if result.returncode:
        if optional:
            return None
        raise ValueError("Cannot establish the current Git repository; no memory operation performed")
    return result.stdout.rstrip("\n")


def normalize_remote(url: str | None) -> str | None:
    """`host/owner/repo`, lowercase, for a network remote; None for a local path or file URL.

    git@github.com:Owner/Repo.git, ssh://git@github.com:22/owner/repo and
    https://github.com/owner/repo all give github.com/owner/repo.
    """
    raw = (url or "").strip()
    if not raw or raw.lower().startswith(("file:", "/", ".")):
        return None
    match = re.fullmatch(r"(?:[a-z][a-z0-9+.-]*://)?(?:[^@/\s]+@)?([^/:\s]+)(?::\d+)?[:/](.+?)(?:\.git)?/*", raw, re.I)
    if not match:
        return None
    name = f"{match[1]}/{match[2]}".lower()
    return (name if re.fullmatch(r"[a-z0-9._-]+(/[a-z0-9._-]+)+", name) and ".." not in name
            and "." not in name.split("/") else None)


def repository(cwd: Path) -> dict[str, Any]:
    common = Path(git(cwd, "rev-parse", "--path-format=absolute", "--git-common-dir") or "").resolve()
    worktree = git(cwd, "rev-parse", "--show-toplevel")
    trees = git(cwd, "worktree", "list", "--porcelain", "-z") or ""
    return {"id": digest(str(common).encode()), "common_dir": str(common), "worktree": worktree,
            "origin": normalize_remote(git(cwd, "config", "--get", "remote.origin.url", optional=True)),
            "name": Path(worktree or "").name,
            "worktrees": [field[9:] for field in trees.split("\0") if field.startswith("worktree ")],
            "commit": git(cwd, "rev-parse", "--verify", "HEAD", optional=True),
            "branch": git(cwd, "symbolic-ref", "--quiet", "--short", "HEAD", optional=True),
            "dirty": bool(git(cwd, "status", "--porcelain", "--untracked-files=no"))}


def memory_root() -> Path:
    value = os.environ.get("PI_ENGRAM_HOME", str(Path.home() / ".local/share/pi-engram-memory"))
    if not value or not Path(value).is_absolute():
        raise ValueError("PI_ENGRAM_HOME must be a nonempty absolute path")
    return Path(os.path.abspath(value))


def check_root(root: Path, repo: dict[str, Any] | None = None) -> None:
    plain(root)
    if repo:
        for location in [repo["common_dir"], *repo["worktrees"]]:
            if root.is_relative_to(Path(location).resolve()):
                raise ValueError("Memory storage must be outside Git metadata and worktrees")
    parent = root
    while not parent.exists():
        parent = parent.parent
    # --show-toplevel fails inside .git/bare repositories, so it is not a
    # sufficient negative test for external storage.
    if git(parent, "rev-parse", "--absolute-git-dir", optional=True):
        raise ValueError("Memory storage must be outside every Git checkout and metadata directory")
    if root.exists() and (not root.is_dir() or not (root / "memory.json").exists()
                          or read_json(root / "memory.json") != MARKER):
        raise ValueError("Unrecognized memory home; choose a fresh directory, never an existing Engram store")


def initialize(root: Path) -> None:
    if not root.exists():
        root.mkdir(mode=0o700, parents=True)
        atomic_json(root / "memory.json", MARKER)
    for name in ("runtime", "projects", "backups"):
        plain(root / name)
        (root / name).mkdir(mode=0o700, exist_ok=True)


@contextmanager
def locked(root: Path, wait: float = LOCK_WAIT) -> Iterator[int]:
    # One root-wide lock protects the registry, shared personal store and exporter.
    plain(root / "operation.lock")
    fd = os.open(root / "operation.lock", os.O_CREAT | os.O_RDWR | os.O_NOFOLLOW, 0o600)
    try:
        # Concurrent sessions recall/checkpoint at once: wait briefly, never forever.
        deadline = time.monotonic() + wait
        while True:
            try:
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
                break
            except BlockingIOError:
                if time.monotonic() >= deadline:
                    raise ValueError("Memory is busy in another process; no operation was dispatched") from None
                time.sleep(0.1)
        yield fd
    finally:
        os.close(fd)


def registry(root: Path) -> dict[str, Any]:
    path = root / "repositories.json"
    if not path.exists():
        return {"format": 1, "repositories": {}}
    data = read_json(path)
    if not isinstance(data, dict) or data.get("format") != 1 or not isinstance(data.get("repositories"), dict):
        raise ValueError("Invalid repository registry; refusing memory access")
    for key, entry in data["repositories"].items():
        if (not isinstance(entry, dict) or set(entry) != {"common_dir", "enabled"}
                or not isinstance(entry["common_dir"], str) or not Path(entry["common_dir"]).is_absolute()
                or not isinstance(entry["enabled"], bool) or key != digest(entry["common_dir"].encode())):
            raise ValueError("Invalid repository registry entry; refusing memory access")
    return data


def enabled(root: Path, repo: dict[str, Any]) -> bool:
    """Memory is on in every Git repository unless explicitly disabled there."""
    entry = registry(root)["repositories"].get(repo["id"])
    if entry is None:
        return True
    if entry["common_dir"] != repo["common_dir"]:
        raise ValueError("Repository registry identity mismatch; refusing memory access")
    return entry["enabled"]


def toggle(root: Path, repo: dict[str, Any], value: bool) -> dict[str, Any]:
    data = registry(root)
    data["repositories"][repo["id"]] = {"common_dir": repo["common_dir"], "enabled": value}
    atomic_json(root / "repositories.json", data)
    return {"enabled": value, "repository": repo["name"], "id": repo["id"], "data_deleted": False}


def foreign(payload: Any, info: dict[str, Any]) -> bool:
    """True unless an Engram export or chunk holds only this store's project (and its scope)."""
    sections = [payload.get(key) or [] for key in ("sessions", "observations", "prompts")] if isinstance(payload, dict) else None
    return (sections is None or any(not isinstance(rows, list) for rows in sections)
            or any(not isinstance(row, dict) or row.get("project") != info["project"] for rows in sections for row in rows)
            or any(row.get("scope") != info["scope"] for row in sections[1]))
