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


# One rev-parse for the common dir, the worktree, the HEAD commit, origin's HEAD and the branch.
# --symbolic-full-name prints the glob's match as the ref origin/HEAD points to (none if it does not
# exist or dangles); --is-inside-work-tree prints a fixed "true" separator; --abbrev-ref=loose
# shortens HEAD as `symbolic-ref --short` does ("HEAD" when detached). An ambiguous HEAD (a
# refs/heads/HEAD or refs/HEAD) makes --abbrev-ref print nothing, so the separator ends the output
# and the glob's line is never read as the branch. It fails outside a worktree and on an unborn
# branch (then: one call per value).
HEAD_QUERY = ("rev-parse", "--path-format=absolute", "--git-common-dir", "--show-toplevel", "HEAD",
              "--symbolic-full-name", "--glob=refs/remotes/origin/HEA[D]", "--is-inside-work-tree",
              "--abbrev-ref=loose", "HEAD")
HEAD_SEPARATOR = "true"
ORIGIN_HEAD = "refs/remotes/origin/HEAD"


def head_query(cwd: Path) -> tuple[str, str, str, str | None, str | None] | None:
    """(common dir, worktree, commit, origin/HEAD's target, branch) from one git call, or None to ask
    one value at a time (an unborn branch, no worktree, an ambiguous HEAD, output that does not parse)."""
    lines = (git(cwd, *HEAD_QUERY, optional=True) or "").split("\n")
    # A path with a newline would shift the lines, and a missing branch line (an ambiguous HEAD) moves
    # the separator to the end: then the values come one call at a time.
    if (len(lines) not in (5, 6) or lines[-2] != HEAD_SEPARATOR or not lines[0].startswith("/")
            or not lines[1].startswith("/") or not re.fullmatch(r"[0-9a-f]{40}|[0-9a-f]{64}", lines[2])):
        return None
    target = lines[3] if len(lines) == 6 else None
    if target is not None and not target.startswith("refs/"):
        return None
    # A non-symbolic origin/HEAD names itself: no default-branch hint, as `symbolic-ref` gives none.
    return (lines[0], lines[1], lines[2], None if target == ORIGIN_HEAD else target,
            None if lines[-1] == "HEAD" else lines[-1])


def repository(cwd: Path, *, recall: bool = False) -> dict[str, Any]:
    """The current repository's identity and state. `recall`: what recall reads, without the dirty
    check (a `git status` that only save records) and with `origin_head`, origin/HEAD's target (None
    when there is none), which relevance.changed_files takes as the default branch."""
    batch = head_query(cwd)
    if batch:
        common_dir, worktree, commit, origin_head, branch = batch
    else:
        common_dir = git(cwd, "rev-parse", "--path-format=absolute", "--git-common-dir") or ""
        worktree = git(cwd, "rev-parse", "--show-toplevel") or ""
        commit = git(cwd, "rev-parse", "--verify", "HEAD", optional=True)
        branch = git(cwd, "symbolic-ref", "--quiet", "--short", "HEAD", optional=True)
        origin_head = None
    common = Path(common_dir).resolve()
    trees = git(cwd, "worktree", "list", "--porcelain", "-z") or ""
    repo = {"id": digest(str(common).encode()), "common_dir": str(common), "worktree": worktree,
            "origin": normalize_remote(git(cwd, "config", "--get", "remote.origin.url", optional=True)),
            "name": Path(worktree or "").name,
            "worktrees": [field[9:] for field in trees.split("\0") if field.startswith("worktree ")],
            "commit": commit, "branch": branch}
    if recall:
        # Without a batch (an unborn branch) changed_files resolves the default branch itself.
        if batch:
            repo["origin_head"] = origin_head
    else:
        repo["dirty"] = bool(git(cwd, "status", "--porcelain", "--untracked-files=no"))
    return repo


def memory_root() -> Path:
    value = os.environ.get("PI_ENGRAM_HOME", str(Path.home() / ".local/share/pi-engram-memory"))
    if not value or not Path(value).is_absolute():
        raise ValueError("PI_ENGRAM_HOME must be a nonempty absolute path")
    return Path(os.path.abspath(value))


def git_marked(directory: Path) -> bool:
    """Whether Git could find a repository from `directory`: it or a parent holds a `.git` entry (a
    checkout) or a `HEAD` (a bare repository or Git metadata directory, which Git requires besides
    objects/ and refs/). False is certain, so the git call that decides is skipped; an entry that
    cannot be checked counts as present. Git walks up the physical path, so the resolved one is walked."""
    physical = directory.resolve()
    for candidate in (physical, *physical.parents):
        for name in (".git", "HEAD"):
            try:
                os.lstat(candidate / name)
                return True
            except (FileNotFoundError, NotADirectoryError):
                continue
            except OSError:
                return True
    return False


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
    if git_marked(parent) and git(parent, "rev-parse", "--absolute-git-dir", optional=True):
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
