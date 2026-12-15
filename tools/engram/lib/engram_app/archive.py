"""Backup, restore and migration."""
from __future__ import annotations

import os
import re
import sqlite3
import tempfile
import uuid
from datetime import datetime, timezone
from pathlib import Path
from typing import Any

from .base import atomic_json, digest, plain, read_json
from .config import VERSION
from .store import check_store, origin_key, records, run_core, store_info


def backup(root: Path, info: dict[str, Any]) -> dict[str, Any]:
    check_store(info)
    source = info["directory"] / "data/engram.db"
    if not source.exists():
        raise ValueError("No database to back up")
    directory = root / "backups" / info["key"]
    plain(directory)
    directory.mkdir(mode=0o700, exist_ok=True)
    name = datetime.now(timezone.utc).strftime("%Y%m%dT%H%M%SZ-") + uuid.uuid4().hex
    target = directory / (name + ".sqlite")
    fd = os.open(target, os.O_CREAT | os.O_EXCL | os.O_RDWR | os.O_NOFOLLOW, 0o600)
    os.close(fd)
    src = sqlite3.connect(source.as_uri() + "?mode=ro", uri=True)
    dest = sqlite3.connect(target)
    try:
        src.backup(dest)
        if dest.execute("PRAGMA quick_check").fetchone() != ("ok",):
            raise ValueError("Backup integrity check failed")
    finally:
        dest.close()
        src.close()
    metadata = {"core_version": VERSION, "project": info["project"], "scope": info["scope"],
                "sha256": digest(target.read_bytes())}
    atomic_json(directory / (name + ".json"), metadata)
    return {"backup_id": name, "scope": info["scope"], "path": str(target), **metadata}


def restore(root: Path, info: dict[str, Any], name: str) -> dict[str, Any]:
    if not re.fullmatch(r"[0-9]{8}T[0-9]{6}Z-[a-f0-9]{32}", name):
        raise ValueError("Use the backup_id returned by backup, not an arbitrary file path")
    directory = root / "backups" / info["key"]
    path = directory / (name + ".sqlite")
    plain(path)
    metadata = read_json(directory / (name + ".json"))
    if (not isinstance(metadata, dict) or metadata.get("core_version") != VERSION or metadata.get("project") != info["project"]
            or metadata.get("scope") != info["scope"] or metadata.get("sha256") != digest(path.read_bytes())):
        raise ValueError("Backup scope/version/hash mismatch")
    check_store(info)
    destination = info["directory"] / "data/engram.db"
    if destination.exists() or any(Path(str(destination) + suffix).exists() for suffix in ("-wal", "-shm", "-journal")):
        raise ValueError("Restore only supports an empty destination; existing data/sidecars are never overwritten")
    src = sqlite3.connect(path.as_uri() + "?mode=ro", uri=True)
    try:
        if src.execute("PRAGMA quick_check").fetchone() != ("ok",):
            raise ValueError("Backup integrity check failed")
        foreign = src.execute("SELECT 1 FROM observations WHERE project IS NULL OR project != ? OR scope != ? LIMIT 1",
                              (info["project"], info["scope"])).fetchone()
        if foreign:
            raise ValueError("Backup contains foreign observations")
        check_store(info, create=True)
        fd = os.open(destination, os.O_CREAT | os.O_EXCL | os.O_RDWR | os.O_NOFOLLOW, 0o600)
        os.close(fd)
        dest = sqlite3.connect(destination)
        try:
            src.backup(dest)
        finally:
            dest.close()
    finally:
        src.close()
    return {"restored": name, "scope": info["scope"], "path": str(destination)}


def migrate(root: Path, repo: dict[str, Any], lock_fd: int, confirm: bool) -> dict[str, Any]:
    """Move a path-keyed project store to the origin key; a plan without --confirm."""
    if not repo.get("origin"):
        return {"migrated": False, "reason": "no network origin remote: the path-keyed store is this repository's identity"}
    old, new = store_info(root, repo, "project", legacy=True), dict(store_info(root, repo, "project"))
    new.update(key=origin_key(repo), directory=root / "projects" / origin_key(repo), project="repo-" + origin_key(repo),
               origin=repo["origin"])
    if new["directory"].exists():
        return {"migrated": False, "reason": "already on the origin identity", "origin": repo["origin"]}
    if not old["directory"].exists():
        return {"migrated": False, "reason": "no path-keyed store to migrate", "origin": repo["origin"]}
    count = len(records(root, old, lock_fd))
    plan = {"origin": repo["origin"], "from": old["project"], "to": new["project"], "notes": count}
    if not confirm:
        return {"dry_run": True, **plan, "next": "agent-memory migrate --confirm"}
    saved = backup(root, old) if (old["directory"] / "data/engram.db").exists() else None
    with tempfile.TemporaryDirectory(dir=old["directory"] / "work", prefix="migrate-") as raw:
        path = Path(raw) / "export.json"
        run_core(root, old, ["export", str(path), "--project", old["project"]], lock_fd)
        data = read_json(path)
        for section in data.values() if isinstance(data, dict) else ():
            for row in section if isinstance(section, list) else ():
                if isinstance(row, dict) and row.get("project") == old["project"]:
                    row["project"] = new["project"]
        atomic_json(path, data)
        check_store(new, create=True)
        run_core(root, new, ["import", str(path)], lock_fd)
    moved = len(records(root, new, lock_fd))
    if moved != count:
        raise ValueError(f"Migration copied {moved} of {count} notes; both stores kept, nothing renamed")
    kept = old["directory"].with_name(old["key"] + ".migrated-" + datetime.now(timezone.utc).strftime("%Y%m%dT%H%M%SZ"))
    os.rename(old["directory"], kept)
    return {"migrated": True, **plan, "backup_id": saved and saved["backup_id"], "legacy_kept": str(kept)}
