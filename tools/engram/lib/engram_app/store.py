"""A repository's store and calls to the core."""
from __future__ import annotations

import json
import os
import sqlite3
import subprocess
import tempfile
from collections.abc import Callable, Iterator
from contextlib import contextmanager
from pathlib import Path
from typing import Any
from urllib.parse import quote_from_bytes

from .base import atomic_json, digest, plain, read_json
from .binary import verified_binary
from .config import VERSION


def origin_key(repo: dict[str, Any]) -> str | None:
    return digest(("origin:" + repo["origin"]).encode()) if repo.get("origin") else None


def store_info(root: Path, repo: dict[str, Any], scope: str, *, legacy: bool = False) -> dict[str, Any]:
    """The store for a scope. A repository with an origin uses the origin key, unless only
    its older path-keyed store exists (until `migrate --confirm` moves it)."""
    if scope == "personal":
        return {"key": "personal", "directory": root / "personal", "scope": scope, "project": "pi-personal",
                "origin": None}
    key = origin_key(repo)
    if legacy or not key or (not (root / "projects" / key).exists() and (root / "projects" / repo["id"]).exists()):
        key = repo["id"]
    return {"key": key, "directory": root / "projects" / key, "scope": scope, "project": "repo-" + key,
            "origin": repo["origin"] if key != repo["id"] else None}


def check_store(info: dict[str, Any], *, create: bool = False) -> None:
    directory = info["directory"]
    plain(directory)
    expected = {"format": 1, "core_version": VERSION, "scope": info["scope"], "project": info["project"]}
    if directory.exists():
        for path in directory.rglob("*"):
            plain(path)
        if not (directory / "store.json").exists() or read_json(directory / "store.json") != expected:
            raise ValueError("Store identity/core version mismatch; back up before any deliberate migration")
        if (directory / "data.replaced").exists():
            # A rekey interrupted between the two renames of its promotion (rekey.ASIDE): the notes are
            # aside, so a read would see none and a write would start an empty database beside them.
            # Only rekey itself puts them back (`agent-memory rekey ... --confirm` again, or a dry run),
            # and only when data/ is absent: with both, it refuses to choose.
            if (directory / "data").exists():
                raise ValueError(f"An interrupted rekey left data.replaced/ beside data/ in this store ({directory}); "
                                 "compare them with the store's backups by hand and remove one: rekey cannot "
                                 "choose between them")
            raise ValueError(f"An interrupted rekey left this store's notes in data.replaced/ ({directory}); "
                             "rerun a rekey naming this store (--from or --to; a dry run is enough) to put them back")
    elif create:
        directory.mkdir(mode=0o700)
        atomic_json(directory / "store.json", expected)
    if create:
        for name in ("data", "home", "work"):
            (directory / name).mkdir(mode=0o700, exist_ok=True)


def core_environment(info: dict[str, Any]) -> dict[str, str]:
    directory = info["directory"]
    env = {key: os.environ[key] for key in ("PATH", "TMPDIR", "LANG", "LC_ALL") if key in os.environ}
    env.update(HOME=str(directory / "home"), USERPROFILE=str(directory / "home"),
               XDG_CONFIG_HOME=str(directory / "home/.config"), XDG_DATA_HOME=str(directory / "home/.local/share"),
               ENGRAM_DATA_DIR=str(directory / "data"), ENGRAM_PROJECT=info["project"],
               ENGRAM_NO_UPDATE_CHECK="1", ENGRAM_CLOUD_AUTOSYNC="0")
    return env


def run_core(root: Path, info: dict[str, Any], args: list[str], lock_fd: int, cwd: Path | None = None,
             unknown_project_ok: bool = False) -> str | None:
    binary, _ = verified_binary(root)
    check_store(info, create=True)
    if not (info["directory"] / "data/engram.db").exists() and Path("/.engram/engram.db").exists():
        raise ValueError("Root-level orphan database exists; refusing Engram's automatic recovery")
    try:
        result = subprocess.run([str(binary), *args], cwd=cwd or info["directory"] / "work",
                                env=core_environment(info), capture_output=True, text=True,
                                timeout=30, pass_fds=(lock_fd,))
    except subprocess.TimeoutExpired:
        raise ValueError("Engram timed out; write outcome may be unknown. Search/read before retrying") from None
    if result.returncode:
        # A store whose engram.db exists (sync, checkpoint setup) but holds no row
        # for this project makes the core reject a scoped read; that is "no records".
        if unknown_project_ok and result.stderr.strip() == f"engram: unknown project: {info['project']}":
            return None
        raise ValueError(f"Engram failed (exit {result.returncode}); payload/diagnostics suppressed. Do not blindly retry writes")
    return result.stdout


def records(root: Path, info: dict[str, Any], lock_fd: int) -> list[dict[str, Any]]:
    check_store(info)
    if not (info["directory"] / "data/engram.db").exists():
        return []
    # Use the pinned core's supported scoped JSON export, not human output parsing.
    with tempfile.TemporaryDirectory(dir=info["directory"] / "work", prefix="read-") as raw:
        path = Path(raw) / "records.json"
        if run_core(root, info, ["export", str(path), "--project", info["project"]], lock_fd,
                    unknown_project_ok=True) is None:
            return []
        if path.stat().st_size > 16_000_000:
            raise ValueError("Scoped export exceeds the 16 MB read limit; no partial records returned")
        payload = read_json(path)
    values = payload.get("observations") if isinstance(payload, dict) else None
    if not isinstance(values, list):
        raise ValueError("Unsupported core export format")
    if any(not isinstance(row, dict) or row.get("project") != info["project"] or row.get("scope") != info["scope"] for row in values):
        raise ValueError("Foreign-scope records in isolated store; refusing disclosure")
    return [row for row in values if not row.get("deleted_at")]


# Recall's metadata read couples to the pinned core's (VERSION) SQLite schema: table
# `observations`, INTEGER PRIMARY KEY `id`, and these columns, with the export's
# semantics (`project`/`scope` ownership, soft delete in `deleted_at`, export order =
# id order). The core has no metadata-only command (its `export` is the full JSON,
# `search`/`context` are human text, `serve`/`mcp` are servers), so recall reads the
# file itself, read-only, and checks this schema first; any mismatch or SQLite error
# falls back to the scoped core export, which stays the reference behavior.
METADATA = ("id", "project", "scope", "type", "title", "topic_key", "updated_at", "deleted_at")
READ_TIMEOUT = 2.0  # seconds SQLite waits on a foreign lock before recall falls back


def metadata_supported(connection: sqlite3.Connection) -> bool:
    """True when `observations` has the INTEGER PRIMARY KEY id and the columns recall reads."""
    columns = {row[1]: (str(row[2]).upper(), row[5]) for row in connection.execute("PRAGMA table_info(observations)")}
    return columns.get("id") == ("INTEGER", 1) and {*METADATA, "content"} <= set(columns)


def read_only_safe(database: Path) -> bool:
    """True when a read-only open creates no file: a rollback-journal database, or a WAL
    database whose -wal and -shm files the core already left (SQLite creates them otherwise)."""
    with database.open("rb") as stream:
        header = stream.read(100)
    if len(header) < 100 or not header.startswith(b"SQLite format 3\0"):
        return False
    wal = header[18] == 2 or header[19] == 2
    return not wal or all(Path(f"{database}{suffix}").is_file() for suffix in ("-wal", "-shm"))


class Listing:
    """One store's active rows in export order; a row's content is read only when asked for."""

    def __init__(self, rows: list[dict[str, Any]], connection: sqlite3.Connection | None = None,
                 project: str = "", fallback: Callable[[], list[dict[str, Any]]] | None = None) -> None:
        self.rows, self._connection, self._project, self._fallback = rows, connection, project, fallback
        self._exported: dict[Any, str] | None = None
        self._read: dict[Any, str] = {}  # bodies already read, so a body is read once

    def content(self, row: dict[str, Any]) -> str:
        if self._connection is None or "content" in row:
            return str(row.get("content") or "")
        if self._exported is None and row["id"] not in self._read:
            try:
                found = self._connection.execute("SELECT content FROM observations WHERE id = ? AND project = ?",
                                                 (row["id"], self._project)).fetchone()
                self._read[row["id"]] = str(found[0] or "") if found else ""
            except sqlite3.Error:
                if self._fallback is None:
                    raise ValueError("Engram store read failed; payload/diagnostics suppressed") from None
                self._exported = {item["id"]: str(item.get("content") or "") for item in self._fallback()}
        if self._exported is not None:
            return self._exported.get(row["id"], "")
        return self._read[row["id"]]


def file_uri(path: Path) -> str:
    """`path.as_uri()` for an absolute path, without the urllib.request import it costs on Python 3.13+:
    every byte but unreserved ones and "/" percent-encoded, so a "?", "#" or "%" stays in the path.
    A relative path raises ValueError, as `as_uri()` does."""
    if not path.is_absolute():
        raise ValueError("relative path can't be expressed as a file URI")
    return "file://" + quote_from_bytes(os.fsencode(path), safe="/")


def metadata_rows(database: Path, info: dict[str, Any]) -> tuple[sqlite3.Connection, list[dict[str, Any]]] | None:
    """The store's rows (metadata columns only) and the open read-only connection, or None to fall back."""
    if not read_only_safe(database):
        return None
    connection = None
    try:
        # mode=ro: SQLite writes neither the database nor its journal/WAL, and cannot change the schema.
        connection = sqlite3.connect(file_uri(database) + "?mode=ro", uri=True, timeout=READ_TIMEOUT)
        if metadata_supported(connection):
            values = connection.execute(f"SELECT {', '.join(METADATA)} FROM observations WHERE project = ? "
                                        "ORDER BY id", (info["project"],)).fetchall()
            return connection, [dict(zip(METADATA, value)) for value in values]
    except sqlite3.Error:
        pass
    if connection is not None:
        connection.close()
    return None


@contextmanager
def listing(root: Path, info: dict[str, Any], lock_fd: int | None) -> Iterator[Listing]:
    """The store's active rows for recall: the rows `records` returns, in the same order.

    Under the caller's root lock it reads the metadata columns of every row and,
    later, the content of only the rows recall shows: no core process (so no 21 MB
    binary hash), no temporary export. Falls back to `records` (the scoped core
    export) when the schema check or any SQLite call fails.

    Without a lock (`lock_fd` None: the read-only doctor) there is no fallback: a
    store the read-only SQLite path cannot read raises ValueError instead of
    running the core, which would take write locks and create a temporary export."""
    check_store(info)
    database = info["directory"] / "data/engram.db"
    if not database.exists():
        yield Listing([])
        return
    found = metadata_rows(database, info)
    if found is None:
        if lock_fd is None:
            raise ValueError("Engram store cannot be read read-only (core schema mismatch, SQLite error or a WAL "
                             "database without its -wal/-shm files); nothing was read")
        yield Listing(records(root, info, lock_fd))
        return
    connection, rows = found
    try:
        if any(row["scope"] != info["scope"] for row in rows):
            raise ValueError("Foreign-scope records in isolated store; refusing disclosure")
        fd = lock_fd
        yield Listing([row for row in rows if not row.get("deleted_at")], connection, info["project"],
                      None if fd is None else lambda: records(root, info, fd))
    finally:
        connection.close()


def public_record(row: dict[str, Any], scope: str) -> dict[str, Any]:
    view = {key: row.get(key) for key in ("id", "title", "content", "type", "topic_key", "revision_count", "updated_at")}
    return {"ref": f"{scope}:{row['id']}", "hash": digest(json.dumps(view, sort_keys=True).encode()), "observation": view}
