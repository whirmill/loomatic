"""Copying a project's store to another origin key (a renamed or moved repository).

The source store is only read (the core's scoped export; an interrupted promotion's data is put back
first, see recover); its notes, revisions and topics are imported into the target key's store with
their project rewritten, as `migrate` does.
The core's import upserts by sync id and skips rows whose revision is not newer, so a
copy into a store that already holds some of them (a second run, or the chunks another
machine pushed) adds nothing twice.

The import runs in a staged copy of the target store (a sibling directory under projects/, with the
exports), which is checked complete and only then promoted, under the root lock: the target store is
never left half-written or empty by a failed, timed-out, killed or partial import."""
from __future__ import annotations

import json
import os
import shutil
import sqlite3
import tempfile
from pathlib import Path
from typing import Any

from .archive import backup
from .base import atomic_json, digest, foreign, normalize_remote, plain, read_json
from .config import CHUNK_LIMIT
from .store import check_store, run_core

STAGING = ".rekey-"  # rekey's workspace under projects/; a store key is a hex digest, never this
ASIDE = "data.replaced"  # a target store's data set aside between the two renames of a promotion
DATABASE_FILES = ("engram.db", "engram.db-wal", "engram.db-shm", "engram.db-journal")  # seeded from the backup


def origin_store(root: Path, origin: str) -> dict[str, Any]:
    """The project store of a normalized origin, as store_info names it for a repository with that origin."""
    key = digest(("origin:" + origin).encode())
    return {"key": key, "directory": root / "projects" / key, "scope": "project", "project": "repo-" + key,
            "origin": origin}


def parse_origin(value: str, option: str) -> str:
    origin = normalize_remote(value)
    if not origin:
        raise ValueError(f"{option} must be a network origin: a remote URL or host/owner/repo")
    return origin


def export_payload(root: Path, info: dict[str, Any], lock_fd: int, path: Path) -> dict[str, Any]:
    """The store's scoped core export (sessions, observations with soft-deleted ones, prompts); {} when empty."""
    if not (info["directory"] / "data/engram.db").exists():
        return {}
    if run_core(root, info, ["export", str(path), "--project", info["project"]], lock_fd,
                unknown_project_ok=True) is None:
        return {}
    if path.stat().st_size > CHUNK_LIMIT:
        raise ValueError("Scoped export exceeds the 16 MB limit; nothing copied")
    payload = read_json(path)
    if not isinstance(payload, dict) or not isinstance(payload.get("observations") or [], list):
        raise ValueError("Unsupported core export format; nothing copied")
    if foreign(payload, info):
        raise ValueError("Foreign records in an isolated store; nothing copied")
    return payload


def identity(row: dict[str, Any]) -> str:
    """A note across stores: its sync id (the core's own, kept by export and import), else its content."""
    return str(row.get("sync_id") or json.dumps([row.get(k) for k in ("type", "topic_key", "title", "content")]))


def missing(rows: list[dict[str, Any]], present: list[dict[str, Any]]) -> list[dict[str, Any]]:
    """The rows `present` lacks, or holds at an older revision."""
    revisions = {identity(row): int(row.get("revision_count") or 0) for row in present}
    return [row for row in rows if identity(row) not in revisions
            or int(row.get("revision_count") or 0) > revisions[identity(row)]]


def topic_collisions(rows: list[dict[str, Any]], present: list[dict[str, Any]]) -> list[str]:
    """Topics active on both sides under different notes (saved under --to before the rekey, or on two
    machines at once): after the copy --to holds both notes, and a save to such a topic is ambiguous."""
    held: dict[str, set[str]] = {}
    for row in present:
        if row.get("topic_key") and not row.get("deleted_at"):
            held.setdefault(str(row["topic_key"]), set()).add(identity(row))
    return sorted({str(row["topic_key"]) for row in rows if row.get("topic_key") and not row.get("deleted_at")
                   and str(row["topic_key"]) in held and identity(row) not in held[str(row["topic_key"])]})


def clear_staging(root: Path) -> None:
    """Remove the workspaces an interrupted rekey left (under the root lock, so none is in use): exports
    and unpromoted staged stores, never a live store."""
    for path in (root / "projects").glob(STAGING + "*"):
        plain(path)
        shutil.rmtree(path)


def recover(info: dict[str, Any]) -> bool:
    """Put back the data a rekey interrupted between its two renames left aside (under the root lock; every
    other command refuses such a store, see store.check_store), restoring the store exactly as it was.
    True when it did."""
    aside, data = info["directory"] / ASIDE, info["directory"] / "data"
    plain(aside)
    plain(data)
    if not aside.exists():
        return False
    if data.exists():
        raise ValueError(f"An interrupted rekey left {ASIDE}/ beside data/ in a store ({info['directory']}); "
                         "compare them with its backups by hand and remove one before rekeying again")
    os.rename(aside, data)
    return True


def seed(stage: dict[str, Any], info: dict[str, Any], saved: dict[str, Any] | None) -> None:
    """Start the staged store as a copy of the target's data: its database from the consistent backup
    just taken under the lock, the data directory's other files as they are."""
    source, target = info["directory"] / "data", stage["directory"] / "data"
    if source.exists():
        for item in source.iterdir():
            if item.name in DATABASE_FILES:
                continue
            plain(item)
            if item.is_dir():
                shutil.copytree(item, target / item.name)
            else:
                shutil.copy2(item, target / item.name)
    if saved:
        src = sqlite3.connect(Path(saved["path"]).as_uri() + "?mode=ro", uri=True)
        dest = sqlite3.connect(target / "engram.db")
        try:
            src.backup(dest)
        finally:
            dest.close()
            src.close()


def promote(stage: dict[str, Any], info: dict[str, Any], existed: bool, workspace: Path) -> None:
    """Make the staged, verified store the target: one rename for a new store; for an existing one its
    data directory swapped for the staged one (rolled back if the second rename fails or is interrupted,
    Ctrl-C included), its home kept. Killed between the renames, the next rekey puts the data back (recover)."""
    if not existed:
        if info["directory"].exists():
            raise ValueError("The --to store appeared during the rekey; nothing promoted")
        os.rename(stage["directory"], info["directory"])
        return
    data, aside = info["directory"] / "data", info["directory"] / ASIDE
    if data.exists():
        os.rename(data, aside)
    try:
        os.rename(stage["directory"] / "data", data)
    except BaseException:
        if aside.exists() and not data.exists():
            os.rename(aside, data)
        raise
    if aside.exists():
        os.rename(aside, workspace / "replaced")  # out of the store; removed with the workspace


def rekey(root: Path, source: str, target: str, lock_fd: int, confirm: bool) -> dict[str, Any]:
    """Copy the store of origin `source` to origin `target`; a plan without --confirm, a no-op once done."""
    old = origin_store(root, parse_origin(source, "--from"))
    new = origin_store(root, parse_origin(target, "--to"))
    if old["origin"] == new["origin"]:
        raise ValueError("--from and --to name the same origin")
    plan: dict[str, Any] = {"from": old["origin"], "to": new["origin"], "from_project": old["project"],
                            "to_project": new["project"]}
    clear_staging(root)
    # An interrupted promotion into --to: its notes put back first, whatever --from names (absent or mistyped
    # included), as check_store's message promises.
    recovered = recover(new)
    if recovered:
        plan["recovered"] = f"put back the notes an interrupted rekey left in {ASIDE}/ of the --to store"
    if not old["directory"].exists():
        return {"rekeyed": False, **plan, "reason": "no store for --from on this machine (a path-keyed store: "
                "agent-memory migrate --confirm in its checkout first; notes from another machine: sync there first)"}
    recover(old)  # an interrupted promotion into --from as an earlier --to: its notes put back, nothing else
    check_store(old)
    existed = new["directory"].exists()
    if existed:
        check_store(new)
    # The workspace (exports of both stores, the staged store) lives under the memory root, never in --from.
    workspace = Path(tempfile.mkdtemp(dir=root / "projects", prefix=STAGING))
    try:
        return copy_store(root, old, new, plan, existed, workspace, lock_fd, confirm)
    finally:
        shutil.rmtree(workspace, ignore_errors=True)


def copy_store(root: Path, old: dict[str, Any], new: dict[str, Any], plan: dict[str, Any], existed: bool,
               workspace: Path, lock_fd: int, confirm: bool) -> dict[str, Any]:
    """The plan, or the copy: staged in `workspace`, verified, then promoted."""
    work = workspace / "work"
    work.mkdir(mode=0o700)
    payload = export_payload(root, old, lock_fd, work / "from.json")
    rows = payload.get("observations") or []
    present = (export_payload(root, new, lock_fd, work / "to.json").get("observations") or []) if existed else []
    todo = missing(rows, present)
    plan.update(notes=sum(not row.get("deleted_at") for row in rows), rows=len(rows), to_copy=len(todo),
                target_existed=existed, topic_collisions=topic_collisions(todo, present))
    if not rows:
        return {"rekeyed": False, **plan, "reason": "the --from store holds no notes"}
    if not todo:
        return {"rekeyed": False, **plan, "reason": "already rekeyed: every note and revision of --from is under --to"}
    if plan["topic_collisions"]:
        plan["warning"] = (f"{len(plan['topic_collisions'])} topic(s) are active in both stores under different notes "
                           "(listed in topic_collisions): --to will hold both, and a save to such a topic is "
                           "refused as ambiguous until one note is gone")
    if not confirm:
        return {"dry_run": True, **plan,
                "next": f"agent-memory rekey --from {old['origin']} --to {new['origin']} --confirm"}
    saved = backup(root, new) if (new["directory"] / "data/engram.db").exists() else None
    promoting = False
    try:
        stage = {**new, "directory": workspace / "store"}
        check_store(stage, create=True)
        seed(stage, new, saved)
        for section in ("sessions", "observations", "prompts"):
            for row in payload.get(section) or []:
                row["project"] = new["project"]  # export_payload refused any row of another project
        path = work / "import.json"
        atomic_json(path, payload)
        run_core(root, stage, ["import", str(path)], lock_fd)
        after = export_payload(root, stage, lock_fd, work / "after.json").get("observations") or []
        left, lost = missing(rows, after), missing(present, after)
        if left or lost:
            raise ValueError(f"the import copied {len(rows) - len(left)} of {len(rows)} rows"
                             + (f" and lost or downgraded {len(lost)} rows of --to" if lost else ""))
        promoting = True
        promote(stage, new, existed, workspace)
    except Exception as error:
        # Only validation messages are kept; other errors may carry payloads.
        message = str(error)[:300] if type(error) is ValueError else f"{type(error).__name__}; details suppressed"
        raise ValueError(f"Rekey failed ({message}); the --from store is unchanged"
                         + ("" if promoting else ", nothing was promoted to --to")
                         + (f"; the --to store was backed up first ({saved['backup_id']})" if saved else "")) from None
    return {"rekeyed": True, **plan, "backup_id": saved and saved["backup_id"]}
