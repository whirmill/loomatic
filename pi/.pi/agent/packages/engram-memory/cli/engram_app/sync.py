"""Sharing memory through the private Git repository."""
from __future__ import annotations

import fcntl
import gzip
import json
import os
import re
import socket
import subprocess
import sys
import tempfile
import time
from contextlib import contextmanager
from datetime import datetime, timezone
from pathlib import Path
from typing import Any, Iterator

from .base import atomic_json, digest, foreign, git, locked, normalize_remote, plain, read_json
from .config import CHUNK_LIMIT, PERSONAL_SYNC, SYNC_INTERVAL, SYNC_LOCK_WAIT, SYNC_REMOTE, SYNC_TIMEOUT
from .store import check_store, run_core, store_info
from .sync_state import PUSH_DEFERRED, clear_rekey_pending, rekey_pending, sync_ok, sync_pushed, write_sync_state


def sync_git(clone: Path, *args: str, timeout: int = SYNC_TIMEOUT) -> subprocess.CompletedProcess[str]:
    """git in the sync clone: noninteractive SSH, no inherited GIT_* state."""
    env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
    env.update(GIT_TERMINAL_PROMPT="0", GIT_SSH_COMMAND="ssh -o BatchMode=yes -o ConnectTimeout=10")
    try:
        return subprocess.run(["git", "-C", str(clone), *args], env=env, capture_output=True, text=True, timeout=timeout)
    except subprocess.TimeoutExpired:
        return subprocess.CompletedProcess(args, 124, "", "timed out")


def in_lane() -> bool:
    """Inside a delegated lane: its marker (LOOMATIC_LANE), or its git shims (LOOMATIC_LANE_SHIMS: they check
    whenever they are on PATH)."""
    return any(os.environ.get(key) for key in ("LOOMATIC_LANE", "LOOMATIC_LANE_SHIMS"))


def sync_config(root: Path) -> dict[str, Any] | None:
    path = root / "sync.json"
    if not path.exists():
        return None
    data = read_json(path)
    if not isinstance(data, dict) or data.get("format") != 1 or not SYNC_REMOTE.fullmatch(str(data.get("remote"))):
        raise ValueError("Invalid sync.json; run `agent-memory sync --setup <url> --confirm` again")
    return data


def sync_setup(root: Path, remote: str, confirm: bool) -> dict[str, Any]:
    if not SYNC_REMOTE.fullmatch(remote):
        raise ValueError("Use an SSH or HTTPS Git URL for the private memory repository")
    if not confirm:
        raise ValueError("This mutation requires --confirm and existing explicit user authority")
    clone = root / "sync"
    plain(clone)
    if clone.exists():
        current = sync_git(clone, "remote", "get-url", "origin").stdout.strip()
        if current != remote:
            raise ValueError(f"{clone} already tracks another remote; remove it deliberately first")
    else:
        result = sync_git(root, "clone", "--quiet", remote, str(clone))
        if result.returncode:
            raise ValueError("Cannot clone the memory repository (access, network or URL); nothing configured")
        if not sync_git(clone, "rev-parse", "--verify", "HEAD").stdout.strip():
            sync_git(clone, "symbolic-ref", "HEAD", "refs/heads/main")
    # Background commits have no harness or person to sign them: an unattended signer would
    # prompt (1Password) at random times. Only this data clone is unsigned.
    sync_git(clone, "config", "commit.gpgsign", "false")
    atomic_json(root / "sync.json", {"format": 1, "remote": remote})
    return {"configured": True, "remote": remote, "clone": str(clone)}


def identity(clone: Path) -> list[str]:
    """`-c` options naming agent-memory as author and committer when the machine has no Git identity: the data
    clone still commits its chunks and replays them in a rebase (it is unsigned and private)."""
    return [] if sync_git(clone, "config", "user.email").stdout.strip() else [
        "-c", "user.name=agent-memory", "-c", f"user.email=agent-memory@{socket.gethostname() or 'localhost'}"]


def union_manifest(clone: Path, path: str) -> bool:
    """Resolve a rebase conflict in an Engram manifest: the union of both chunk lists."""
    versions = []
    for stage in (":2:", ":3:"):
        shown = sync_git(clone, "show", stage + path)
        if shown.returncode:
            return False
        try:
            versions.append(json.loads(shown.stdout))
        except ValueError:
            return False
    chunks = {}
    for version in versions:
        for chunk in version.get("chunks") or []:
            if isinstance(chunk, dict) and chunk.get("id"):
                chunks.setdefault(chunk["id"], chunk)
    merged = {**versions[0], "chunks": sorted(chunks.values(), key=lambda c: (str(c.get("created_at")), c["id"]))}
    (clone / path).write_text(json.dumps(merged, indent=2) + "\n")
    return sync_git(clone, "add", path).returncode == 0


def pull(clone: Path) -> str:
    """Rebase on the remote; manifest conflicts are unioned. 'ok', 'offline' or 'conflict'."""
    if not sync_git(clone, "ls-remote", "--heads", "origin").stdout.strip():
        return "ok" if sync_git(clone, "ls-remote", "origin").returncode == 0 else "offline"  # empty remote
    result = sync_git(clone, *identity(clone), "pull", "--rebase", "--quiet", "origin", "main")
    for _ in range(20):
        if result.returncode == 0:
            return "ok"
        conflicted = sync_git(clone, "diff", "--name-only", "--diff-filter=U").stdout.split()
        if not conflicted:
            return "offline" if "rebase" not in result.stderr.lower() else "conflict"
        if not all(name.endswith("/.engram/manifest.json") and union_manifest(clone, name) for name in conflicted):
            sync_git(clone, "rebase", "--abort")
            return "conflict"
        result = sync_git(clone, *identity(clone), "-c", "core.editor=true", "rebase", "--continue")
    sync_git(clone, "rebase", "--abort")
    return "conflict"


def abort_stale_rebase(clone: Path) -> bool:
    """A rebase left by an interrupted sync (a git timeout mid-rebase) would make every pull fail as a
    conflict; the sync lock is held, so any rebase in progress is stale. True when one was aborted."""
    git_dir = clone / ".git"
    if not any((git_dir / name).exists() for name in ("rebase-merge", "rebase-apply")):
        return False
    sync_git(clone, "rebase", "--abort")
    return True


@contextmanager
def sync_lock(root: Path, wait: float = 0.0) -> Iterator[bool]:
    """One sync per machine at a time; yields False when another one still runs after `wait` seconds."""
    plain(root / "sync.lock")
    fd = os.open(root / "sync.lock", os.O_CREAT | os.O_RDWR | os.O_NOFOLLOW, 0o600)
    try:
        deadline = time.monotonic() + wait
        while True:
            try:
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
                acquired = True
                break
            except BlockingIOError:
                remaining = deadline - time.monotonic()
                if remaining <= 0:
                    acquired = False
                    break
                time.sleep(min(0.2, remaining))
        yield acquired
    finally:
        os.close(fd)


def throttle_path(root: Path, key: str) -> Path:
    """The background-sync stamp of one project origin, or of the personal store alone."""
    return root / "sync-throttle" / (re.sub(r"[^a-z0-9._-]+", "_", key.lower()) + ".stamp")


def throttle_key(root: Path, cwd: Path, repo: dict[str, Any] | None = None) -> str:
    """What a sync started from cwd covers, as sync() decides it: the project's origin store, or only the
    personal store (a repository whose memory stays local). The identity fields match base.repository,
    without its slower worktree and status calls; `repo`: cwd's base.repository, already known."""
    if repo is not None:
        return store_info(root, repo, "project")["origin"] or PERSONAL_SYNC
    common = Path(git(cwd, "rev-parse", "--path-format=absolute", "--git-common-dir") or "").resolve()
    repo = {"id": digest(str(common).encode()),
            "origin": normalize_remote(git(cwd, "config", "--get", "remote.origin.url", optional=True))}
    return store_info(root, repo, "project")["origin"] or PERSONAL_SYNC


def sync(root: Path, repo: dict[str, Any], project: dict[str, Any] | None = None) -> dict[str, Any]:
    """Pull, import new chunks, export new memories as chunks, commit and push this project and the
    personal store. A repository whose project memory stays local still syncs the personal store.
    `project`: an origin's store to sync instead of the repository's (rekey's target)."""
    config = sync_config(root)
    if not config:
        return {"synced": False, "reason": "not configured: agent-memory sync --setup <url> --confirm"}
    info: dict[str, Any] | None = project or store_info(root, repo, "project")
    reason = None
    if not info["origin"]:
        reason = ("path-keyed store: run agent-memory migrate --confirm first" if repo.get("origin")
                  else "no network origin remote: this repository's memory stays on this machine")
        info = None
    clone = root / "sync"
    folder = clone / "projects" / info["origin"] if info else None
    if folder:
        plain(folder)
    now = datetime.now(timezone.utc).isoformat(timespec="seconds")
    state: dict[str, Any] = {"time": now, "origin": info["origin"] if info else None}
    personal: dict[str, Any] = {"time": now, "origin": PERSONAL_SYNC}
    with sync_lock(root, SYNC_LOCK_WAIT) as mine:
        if not mine:
            # Not a silent skip: without its stamp, this project's next recall, save or checkpoint retries.
            stamp = throttle_path(root, info["origin"] if info else PERSONAL_SYNC)
            plain(stamp)
            stamp.unlink(missing_ok=True)
            return {"synced": False, "reason": "another sync is still running; the next recall, save or checkpoint retries"}
        try:
            sync_locked(root, info, store_info(root, repo, "personal"), clone, folder, state, personal)
        except Exception as error:
            # Engram failed or timed out, or the clone is broken: recorded, so a later success elsewhere hides
            # nothing. Only validation messages are kept; other errors may carry payloads.
            message = str(error)[:300] if type(error) is ValueError else f"{type(error).__name__}; details suppressed"
            for item in (state, personal) if info else (personal,):
                item["error"] = item.get("error") or message
                write_sync_state(root, item)
            raise
    view = {"synced": sync_ok(personal), **{k: personal.get(k) for k in ("exported", "error") if k in personal}}
    if not info:
        return {"synced": False, "reason": reason, "personal": view, **{k: personal[k] for k in ("time", "pull", "push")}}
    return {"synced": sync_ok(state), **state, "personal": view}


def personal_chunks_ok(folder: Path, info: dict[str, Any]) -> None:
    """Every chunk in the personal folder holds only this store's project and scope, checked before
    the core imports any of it: a foreign or corrupt chunk must never enter the isolated store."""
    manifest = read_json(folder / ".engram/manifest.json")
    chunks = manifest.get("chunks") if isinstance(manifest, dict) else None
    if not isinstance(chunks, list):
        raise ValueError("Invalid personal sync manifest; nothing imported")
    for chunk in chunks:
        name = chunk.get("id") if isinstance(chunk, dict) else None
        if not isinstance(name, str) or not re.fullmatch(r"[A-Za-z0-9_-]{1,64}", name):
            raise ValueError("Invalid personal chunk id in the manifest; nothing imported")
        path = folder / ".engram/chunks" / f"{name}.jsonl.gz"
        plain(path)
        try:
            with gzip.open(path) as stream:
                data = stream.read(CHUNK_LIMIT + 1)
            if len(data) > CHUNK_LIMIT:
                raise ValueError
            values = [json.loads(line) for line in data.decode().splitlines() if line.strip()]
        except (OSError, EOFError, ValueError):
            raise ValueError(f"Unreadable or oversized personal chunk {name}; nothing imported") from None
        for value in values:
            if foreign(value, info):
                raise ValueError(f"Personal chunk {name} holds foreign records; nothing imported")


def personal_store_ok(root: Path, info: dict[str, Any], lock_fd: int) -> None:
    """The personal store holds only personal rows, so exporting all of it exports nothing else."""
    with tempfile.TemporaryDirectory(dir=info["directory"] / "work", prefix="sync-") as raw:
        path = Path(raw) / "all.json"
        run_core(root, info, ["export", str(path), "--all"], lock_fd)
        if path.stat().st_size > CHUNK_LIMIT:
            raise ValueError("Personal store export exceeds the 16 MB limit; nothing exported")
        payload = read_json(path)
    if foreign(payload, info):
        raise ValueError("Foreign records in the personal store; nothing exported")


def sync_personal(root: Path, info: dict[str, Any], folder: Path, lock_fd: int) -> bool:
    """Import, then export, the personal store's chunks in their own folder; True when a chunk was created.
    The core's `sync --project` exports only project-scope rows, so the isolated personal store exports
    with `sync --all`, after checking that it holds nothing else."""
    plain(folder)
    manifest = folder / ".engram/manifest.json"
    if not info["directory"].exists() and not manifest.exists():
        return False  # never used on this machine and nothing to pull
    check_store(info, create=True)
    folder.mkdir(parents=True, exist_ok=True)
    if manifest.exists():
        personal_chunks_ok(folder, info)
        run_core(root, info, ["sync", "--import"], lock_fd, cwd=folder)
    if not (info["directory"] / "data/engram.db").exists():
        return False
    personal_store_ok(root, info, lock_fd)
    return "Created chunk" in (run_core(root, info, ["sync", "--all"], lock_fd, cwd=folder) or "")


def sync_locked(root: Path, info: dict[str, Any] | None, personal_info: dict[str, Any], clone: Path,
                folder: Path | None, state: dict[str, Any], personal: dict[str, Any]) -> None:
    if abort_stale_rebase(clone):
        state["recovered"] = "aborted a stale rebase"
    state["pull"] = pull(clone)
    changed: list[tuple[str, str]] = []  # (commit label, path in the clone)
    pending = None  # the rekey marker present when this sync exported the store (sync_state.rekey_pending)
    with locked(root) as lock_fd:
        if info and folder:
            pending = rekey_pending(root, info["origin"])
            folder.mkdir(parents=True, exist_ok=True)
            if (folder / ".engram/manifest.json").exists():
                run_core(root, info, ["sync", "--import"], lock_fd, cwd=folder)
            exported = run_core(root, info, ["sync", "--project", info["project"]], lock_fd, cwd=folder)
            state["exported"] = "Created chunk" in exported
            changed.append((info["origin"], str(folder.relative_to(clone))))
        # A personal failure is recorded on its own and never holds back the project's sync.
        try:
            personal["exported"] = sync_personal(root, personal_info, clone / PERSONAL_SYNC, lock_fd)
        except ValueError as error:
            personal["error"] = str(error)[:300]
        changed.append((PERSONAL_SYNC, PERSONAL_SYNC))
    labels = [label for label, relative in changed
              if sync_git(clone, "status", "--porcelain", "--", relative).stdout.strip()]
    if labels:
        relatives = [relative for label, relative in changed if label in labels]
        sync_git(clone, "add", "--", *relatives)
        committed = sync_git(clone, *identity(clone), "commit", "--quiet", "-m",
                             f"memory: {' + '.join(labels)} from {socket.gethostname()}")
        if committed.returncode:
            state["error"] = "git commit in the sync clone failed: " + (committed.stderr.strip().splitlines() or ["no output"])[-1][:200]
            personal["error"] = personal.get("error") or state["error"]
    state["push"] = "nothing"
    if sync_git(clone, "rev-parse", "--verify", "HEAD").returncode == 0:
        for _ in range(3):
            ahead = sync_git(clone, "rev-list", "--count", "origin/main..HEAD")
            if ahead.returncode == 0 and ahead.stdout.strip() == "0":
                break
            if in_lane():  # the lane's guard refuses a push to main (a merge): a sync outside a lane pushes it
                state["push"] = PUSH_DEFERRED
                break
            pushed = sync_git(clone, "push", "--quiet", "origin", "HEAD:main")
            if pushed.returncode == 0:
                state["push"] = "ok"
                sync_git(clone, "fetch", "--quiet", "origin")
                break
            state["push"] = "rejected"
            if pull(clone) != "ok":
                state["push"] = "offline or conflict"
                break
    personal.update({k: state[k] for k in ("pull", "push", "recovered") if k in state})
    if info and pending is not None and sync_pushed(state):  # the rekey's copy is on the remote
        with locked(root):
            clear_rekey_pending(root, info["origin"], pending)
    if info:
        write_sync_state(root, state)
    write_sync_state(root, personal)


def start_background_sync(root: Path, cwd: Path, repo: dict[str, Any] | None = None) -> None:
    """Start `sync --background` detached when configured and not started for this project (or, from a
    repository whose memory stays local, for the personal store) in the last minute; another project's
    sync never holds it back (PI_ENGRAM_SYNC=manual turns this off: `agent-memory sync` only)."""
    try:
        if not (root / "sync.json").exists() or os.environ.get("PI_ENGRAM_SYNC") == "manual":
            return
        legacy = root / "sync-started"  # the former machine-wide stamp
        plain(legacy)
        if legacy.is_file():
            legacy.unlink()
        stamp = throttle_path(root, throttle_key(root, cwd, repo))
        plain(stamp)
        if stamp.exists() and time.time() - stamp.stat().st_mtime < SYNC_INTERVAL:
            return
        stamp.parent.mkdir(mode=0o700, exist_ok=True)
        stamp.touch()
        subprocess.Popen([sys.executable, str(Path(__file__).resolve().parent.with_name("engram_memory.py")), "sync", "--background"], cwd=cwd,
                         stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                         start_new_session=True)
    except (OSError, ValueError):
        pass
