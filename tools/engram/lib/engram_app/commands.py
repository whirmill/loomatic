"""Running one command."""
from __future__ import annotations

import argparse
import re
import sqlite3
import subprocess
import sys
from pathlib import Path
from typing import Any

from .archive import backup, migrate, restore
from .base import check_root, enabled, initialize, locked, memory_root, repository, toggle
from .binary import install, runtime_dir, verified_binary
from .config import CHECKPOINT_PREFIX, PERSONAL_SYNC, VERSION
from .doctor import doctor, report
from .notes import checkpoint, recall, save
from .rekey import origin_store, rekey
from .relevance import changed_files
from .store import public_record, records, run_core, store_info
from .sync import start_background_sync, sync, sync_config, sync_setup
from .sync_state import mark_rekey_pending, read_sync_state, rekey_pending, sync_ok
from .text import bounded, reject_secrets, save_text


def execute(args: argparse.Namespace, cwd: Path) -> Any:
    root = memory_root()
    try:
        # Recall skips the dirty check (a git status) it never reads.
        repo = repository(cwd, recall=args.command == "recall")
    except ValueError:
        if args.command not in ("install", "status", "recall", "checkpoint", "doctor", "rekey"):
            raise
        repo = None
    check_root(root, repo)
    if args.command == "doctor":
        # Strictly read-only: no initialize, no root lock (it creates operation.lock), no core run.
        result = doctor(root, repo, args.scope, args.stale_days)
        return result if args.json else report(result)
    if args.command == "status":
        binary = verified_binary(root)[1] if runtime_dir(root).exists() else None
        config = sync_config(root) if root.exists() else None
        store = store_info(root, repo, "project") if repo and root.exists() else None
        state = read_sync_state(root, store["origin"]) if store and config else None
        personal_state = read_sync_state(root, PERSONAL_SYNC) if config else None
        return {"home": str(root), "core_version": VERSION, "installed": binary is not None, "binary": binary,
                "repository": repo, "enabled": bool(repo and root.exists() and enabled(root, repo)),
                "identity": ("origin " + store["origin"]) if store and store["origin"] else "local path",
                "sync": {"remote": config["remote"], "last": state, "personal": personal_state} if config else None,
                "automatic_capture": "compaction-checkpoints", "extension": True, "server": False, "cloud": False}
    if args.command in ("recall", "checkpoint"):
        # Called by the extension on every session: silent outside Git, before
        # installation and in repositories explicitly disabled.
        if repo is None or not root.exists() or not runtime_dir(root).exists() or not enabled(root, repo):
            return {"enabled": False}
    if args.command == "save":
        # Validate the body before the authority gate so a missing or oversized
        # note is reported as such, not as a --confirm problem.
        args.text = save_text(args)
    if args.command in ("enable", "disable", "save", "restore", "delete") and not args.confirm:
        raise ValueError("This mutation requires --confirm and existing explicit user authority")
    if args.command == "install":
        initialize(root)
        with locked(root):
            return install(root)
    if args.command == "sync" and args.setup:
        initialize(root)
        return sync_setup(root, args.setup, args.confirm)
    if not root.exists() or not runtime_dir(root).exists():
        raise ValueError("Engram core not installed; run `agent-memory install` once")
    if args.command == "rekey":
        return rekey_command(args, root, repo)
    assert repo is not None
    if args.command == "sync":
        if not enabled(root, repo):
            return {"synced": False, "reason": "memory is disabled for this repository"}
        try:
            return sync(root, repo)
        except ValueError:
            if args.background:
                return {"synced": False}
            raise
    # Git runs before the root lock is taken, so it never extends the lock's hold.
    changed = changed_files(repo) if args.command == "recall" else []
    result = locked_command(args, root, repo, changed)
    if args.command in ("recall", "save", "checkpoint", "delete"):
        start_background_sync(root, cwd, repo)
    return result


def rekey_command(args: argparse.Namespace, root: Path, repo: dict[str, Any] | None) -> dict[str, Any]:
    """Copy one origin's store to another, then sync the copy when sync is set up. A store-level
    operation: it runs from any directory, the current repository's own memory switch aside. The push
    the copy owes is recorded with the promotion (sync_state.rekey_pending) and cleared only by a sync
    that exported it, so with --confirm a store already rekeyed whose copy has not synced yet is synced
    again (a no-op once synced); a failed or interrupted sync is an incomplete outcome (exit 2) whose
    `next` says to push first."""
    with locked(root) as lock_fd:
        result = rekey(root, args.source, args.target, lock_fd, args.confirm)
        configured = (root / "sync.json").exists()  # validated by the sync below, after the outcome is kept
        if result.get("rekeyed") and configured:
            mark_rekey_pending(root, result["to"], result["from"])
    retry = (args.confirm and not result.get("rekeyed") and result.get("rows") and result.get("to_copy") == 0
             and (rekey_pending(root, result["to"]) is not None  # already copied, not yet pushed
                  or not sync_ok(read_sync_state(root, result["to"]) or {})))
    if not (result.get("rekeyed") or retry):
        return result
    switch = (f"point each machine's checkout at {result['to']} (git remote set-url origin <url>) and run "
              "`agent-memory sync` there; `agent-memory doctor` in it lists cited paths and commits to review")
    if not configured:
        if result.get("rekeyed"):
            result["next"] = switch
        return result
    # After the root lock is released: the sync takes it (and the sync lock) itself. An invalid sync.json
    # fails here too, so the copy's outcome (rekeyed, backup_id) is still reported.
    try:
        result["sync"] = sync(root, repo or {}, project=origin_store(root, result["to"]))
    except (ValueError, OSError, sqlite3.Error, subprocess.SubprocessError) as error:
        result["sync"] = {"synced": False, "error": str(error)[:300] if type(error) is ValueError
                          else f"{type(error).__name__}; details suppressed"}
    if result["sync"].get("synced") and rekey_pending(root, result["to"]) is None:
        result["next"] = switch
        return result
    result["incomplete"] = "sync"
    result["next"] = (f"the copy under {result['to']} is local to this machine only: push it before switching other "
                      f"machines, by running `agent-memory rekey --from {result['from']} --to {result['to']} "
                      "--confirm` again here once the sync can run (it then only syncs); then " + switch)
    return result


def locked_command(args: argparse.Namespace, root: Path, repo: dict[str, Any], changed: list[str]) -> Any:
    with locked(root) as lock_fd:
        if args.command in ("enable", "disable"):
            return toggle(root, repo, args.command == "enable")
        if not enabled(root, repo):
            raise ValueError("Memory is disabled for this repository (`agent-memory enable --confirm` re-enables it)")
        if args.command == "migrate":
            return migrate(root, repo, lock_fd, args.confirm)
        scope = getattr(args, "scope", "project")
        info = store_info(root, repo, scope)
        if args.command == "recall":
            return recall(root, repo, lock_fd, args.source, changed=changed)
        if args.command == "checkpoint":
            if sys.stdin.isatty():
                raise ValueError("Supply the compaction summary on stdin")
            return {"enabled": True, **checkpoint(root, info, repo, sys.stdin.buffer.read(200_000).decode(errors="ignore"), lock_fd)}
        if args.command == "save":
            return {"scope": scope, **save(root, info, repo, args, args.text, lock_fd)}
        if args.command == "read":
            if args.topic is not None:
                # Topic keys are the stable handle: a replacement gives the note a new ref.
                if args.ref is not None:
                    raise ValueError("Pass a ref or --topic, not both")
                info = store_info(root, repo, args.scope)
                rows = [r for r in records(root, info, lock_fd) if r.get("topic_key") == args.topic]
                if not rows:
                    raise ValueError(f"No {args.scope} note has topic {args.topic}")
                if len(rows) == 1:
                    return public_record(rows[0], args.scope)
                return {"topic": args.topic, "notes": [public_record(r, args.scope) for r in rows],
                        "several": "an interrupted replacement or saves on two machines: replace them all "
                                   "with one save naming every ref and hash"}
            match = re.fullmatch(r"(project|personal):([1-9][0-9]{0,17})", args.ref or "")
            if not match:
                raise ValueError("Use a scoped reference (project:ID or personal:ID) or --topic KEY")
            info = store_info(root, repo, match[1])
            row = next((r for r in records(root, info, lock_fd) if r["id"] == int(match[2])), None)
            if row is None:
                raise ValueError(f"No active note {args.ref}: refs change when a note is replaced; "
                                 "read it by topic (`agent-memory read --topic KEY`) or search again")
            return public_record(row, match[1])
        if args.command == "list":
            return list_notes(root, info, scope, args, lock_fd)
        if args.command == "delete":
            match = re.fullmatch(r"(project|personal):([1-9][0-9]{0,17})", args.ref or "")
            if not match:
                raise ValueError("Use a scoped reference (project:ID or personal:ID)")
            if not args.if_hash:
                raise ValueError("Pass --if-hash with the hash of a fresh read of the note; nothing deleted")
            info = store_info(root, repo, match[1])
            row = next((r for r in records(root, info, lock_fd) if r["id"] == int(match[2])), None)
            if row is None:
                raise ValueError(f"No active note {args.ref}: refs change when a note is replaced; nothing deleted. "
                                 "Read it again (by topic) for its current ref and hash")
            current = public_record(row, match[1])
            if current["hash"] != args.if_hash:
                raise ValueError(f"--if-hash does not match {args.ref}: changed since your read; nothing deleted. "
                                 "Read it again")
            # A hard delete travels to the other machines as a tombstone (as a replacement's does, notes.supersede).
            run_core(root, info, ["delete", str(row["id"]), "--hard"], lock_fd)
            return {"deleted": args.ref, "topic": row.get("topic_key"), "title": row.get("title")}
        if args.command == "backup":
            return backup(root, info)
        if args.command == "restore":
            return restore(root, info, args.backup_id)
        if args.command == "export-obsidian":
            if not records(root, info, lock_fd):
                return {"scope": scope, "empty": True}
            output = run_core(root, info, ["obsidian-export", "--project", info["project"],
                              "--vault", str(info["directory"] / "obsidian"), "--graph-config", "skip"], lock_fd)
            return {"scope": scope, "vault": str(info["directory"] / "obsidian"), "result": output[:2000]}
        if args.command == "search":
            bounded(args.query, "query", 300)
            if args.query.startswith("-"):
                raise ValueError("Query must not start with '-' (no native flag injection)")
            reject_secrets(args.query)
        sources = []
        budget = 12000
        for selected in (("project", "personal") if scope == "both" else (scope,)):
            item = store_info(root, repo, selected)
            if not records(root, item, lock_fd):
                sources.append({"scope": selected, "empty": True})
                continue
            if args.command == "context":
                command = ["context", "--project", item["project"], "--scope", selected]
            else:
                command = ["search", args.query, "--project", item["project"], "--scope", selected, "--limit", str(args.limit)]
            text = run_core(root, item, command, lock_fd)
            sources.append({"scope": selected, "read_ref_format": selected + ":ID", "preview": text[:budget],
                            "truncated": len(text) > budget, "native_snippets_may_be_truncated": True})
            budget = max(0, budget - min(len(text), budget))
        return {"sources": sources, "memory_is_authority": False}


def list_notes(root: Path, info: dict[str, Any], scope: str, args: argparse.Namespace, lock_fd: int) -> dict[str, Any]:
    """The scope's active notes without bodies, newest first (ties: higher id first), filtered. Read-only: a store
    that does not exist yet lists nothing and is not created."""
    rows = records(root, info, lock_fd) if info["directory"].exists() else []
    prefix, kind = args.topic_prefix or "", args.type
    needle = (args.title_contains or "").casefold()
    notes = []
    for row in rows:
        topic = str(row.get("topic_key") or "")
        if topic.startswith(CHECKPOINT_PREFIX) and not args.include_checkpoints:
            continue
        if (prefix and not topic.startswith(prefix)) or (kind and row.get("type") != kind) \
                or (needle and needle not in str(row.get("title") or "").casefold()):
            continue
        record = public_record(row, scope)
        notes.append({"ref": record["ref"], "topic": topic, "type": row.get("type"), "title": row.get("title"),
                      "updated_at": str(row.get("updated_at") or ""), "hash": record["hash"], "_id": int(row["id"])})
    notes.sort(key=lambda note: (note["updated_at"], note["_id"]), reverse=True)
    for note in notes:
        del note["_id"]
    return {"scope": scope, "notes": notes, "count": len(notes)}
