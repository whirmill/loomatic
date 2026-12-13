#!/usr/bin/env python3
"""Engram memory for Pi in every Git repository (opt-out). Python 3.11+, Git, macOS/Linux; no server, cloud or model calls.

A repository with an `origin` remote keys its store by that remote (the same on every
machine); without one, by its local Git directory. `sync` shares project memory and the
personal store between machines through Engram's own append-only chunks in a private Git
repository (`sync --setup <url> --confirm` once per machine; projects under
`projects/<origin>/`, personal memory under `personal/`); recall, save and checkpoint start
it in the background at most once a minute per project (PI_ENGRAM_SYNC=manual: only on request).
"""
from __future__ import annotations

import argparse
import json
import os
import sqlite3
import subprocess
import sys
from pathlib import Path

sys.dont_write_bytecode = True  # no __pycache__ in the repository or the installed copies

from engram_app.commands import execute  # noqa: E402
from engram_app.config import TYPES  # noqa: E402
from engram_app.doctor import STALE_DAYS  # noqa: E402


def parser() -> argparse.ArgumentParser:
    cli = argparse.ArgumentParser(description=__doc__)
    commands = cli.add_subparsers(dest="command", required=True)
    for name in ("install", "status", "checkpoint"):
        commands.add_parser(name)
    item = commands.add_parser("recall", help="the digest a session start injects")
    item.add_argument("--source", choices=("startup", "resume", "clear", "compact", "fork"), default="startup",
                      help="why the session starts: a resume or fork adds a checkpoint excerpt, a compaction "
                      "shows the checkpoint by reference only")
    for name in ("enable", "disable"):
        item = commands.add_parser(name)
        item.add_argument("--confirm", action="store_true")
    for name in ("search", "context"):
        item = commands.add_parser(name)
        if name == "search":
            item.add_argument("query")
            item.add_argument("--limit", type=int, choices=range(1, 21), default=5)
        item.add_argument("--scope", choices=("project", "personal", "both"), default="both")
    item = commands.add_parser("read", description="Read one note in full by ref or, the stable handle, by topic key: "
                               "a replacement gives a note a new ref.")
    item.add_argument("ref", nargs="?", help="project:ID or personal:ID; see search output")
    item.add_argument("--topic", help="the note's topic key instead of a ref")
    item.add_argument("--scope", choices=("project", "personal"), default="project", help="with --topic")
    item = commands.add_parser(
        "list", description="List the active notes of one scope (read-only), newest first, without bodies: ref, "
        "topic, type, title, updated_at and hash. Filters combine.")
    item.add_argument("--scope", choices=("project", "personal"), default="project")
    item.add_argument("--topic-prefix", metavar="P", help="topics starting with P")
    item.add_argument("--type", choices=TYPES, help="only notes of this type")
    item.add_argument("--title-contains", metavar="S", help="case-insensitive text in the title")
    item.add_argument("--include-checkpoints", action="store_true", help="also list sessions/* checkpoints")
    item = commands.add_parser(
        "save", description="Save one curated note. The note body is read from stdin (pipe it) "
        "or from --text-file; --evidence is only its source.",
        epilog="Limits: body 4000 UTF-8 bytes, --evidence 1000, --title and --topic 120. Example: "
        "printf '%s\\n' 'Decision and rationale' | agent-memory save --topic area/subject "
        "--title 'Short title' --evidence 'Issue #12' --confirm")
    item.add_argument("--scope", choices=("project", "personal"), default="project")
    item.add_argument("--title", required=True, help="short title (max 120 bytes)")
    item.add_argument("--type", choices=TYPES, default="discovery")
    item.add_argument("--topic", required=True, help="stable lowercase key, e.g. tools/package-manager")
    item.add_argument("--evidence", required=True,
                      help="where the note comes from (max 1000 bytes); not the note body")
    item.add_argument("--text-file", metavar="PATH",
                      help="read the note body from PATH ('-' for stdin) instead of piped stdin")
    item.add_argument("--replace-ref", action="append", metavar="REF",
                      help="the ref of a fresh read of the topic (repeat for each note a topic holds)")
    item.add_argument("--if-hash", action="append", metavar="HASH", help="that read's hash, one per --replace-ref")
    item.add_argument("--supersede-ref", action="append", metavar="REF",
                      help="a note of another topic (same scope, or project into a personal save) this note absorbs: "
                      "deleted once this note is saved (repeat for each)")
    item.add_argument("--supersede-hash", action="append", metavar="HASH",
                      help="that note's hash from a fresh read, one per --supersede-ref")
    item.add_argument("--confirm", action="store_true")
    item = commands.add_parser(
        "delete", description="Permanently delete one note, only at the user's explicit request; otherwise "
        "replace it (save --replace-ref). The deletion syncs to the other machines.")
    item.add_argument("ref", help="project:ID or personal:ID from a fresh read")
    item.add_argument("--if-hash", metavar="HASH", help="that read's hash (required)")
    item.add_argument("--confirm", action="store_true")
    item = commands.add_parser("doctor", help="read-only report: dead cited paths and commits, stale topics, "
                               "near-duplicate titles")
    item.add_argument("--scope", choices=("project", "personal", "both"), default="both")
    item.add_argument("--stale-days", type=int, default=STALE_DAYS, metavar="DAYS",
                      help=f"report topics not updated for DAYS days (default {STALE_DAYS})")
    item.add_argument("--json", action="store_true", help="the report as JSON instead of text")
    item = commands.add_parser("migrate", help="move a path-keyed project store to the origin key (a plan without --confirm)")
    item.add_argument("--confirm", action="store_true")
    item = commands.add_parser(
        "rekey", help="copy a project's store to another origin key (a plan without --confirm)",
        description="Copy the store of origin --from (notes, revisions, topics) to origin --to, for a renamed or "
        "moved repository. The --from store is only read and keeps working for the archive; a second run is a "
        "no-op. With sync set up, the copy is synced at once; other machines import it at their next sync from "
        "a checkout whose origin is --to; a failed sync exits 2 (the copy is then local only: rerun with --confirm to "
        "push it). Origins: a remote URL or host/owner/repo.")
    item.add_argument("--from", dest="source", required=True, metavar="ORIGIN")
    item.add_argument("--to", dest="target", required=True, metavar="ORIGIN")
    item.add_argument("--confirm", action="store_true")
    item = commands.add_parser("sync", help="share project and personal memory with other machines through the private memory repository")
    item.add_argument("--setup", metavar="URL", help="clone the private memory repository once (with --confirm)")
    item.add_argument("--confirm", action="store_true")
    item.add_argument("--background", action="store_true", help=argparse.SUPPRESS)
    for name in ("backup", "restore", "export-obsidian"):
        item = commands.add_parser(name)
        item.add_argument("--scope", choices=("project", "personal"), default="project")
        if name == "restore":
            item.add_argument("backup_id")
            item.add_argument("--confirm", action="store_true")
    return cli


def main() -> int:
    args = parser().parse_args()
    os.umask(0o077)
    try:
        result = execute(args, Path.cwd())
        print(result if isinstance(result, str) else json.dumps(result, indent=2, ensure_ascii=False))
        # An incomplete outcome (a rekey whose copy did not sync) is not a success for scripts.
        return 2 if isinstance(result, dict) and result.get("incomplete") else 0
    except Exception as error:
        # tarfile is imported only by install, the one command that can raise its errors.
        # A stub or negative sys.modules entry may lack TarError (or set it to None).
        tar_error = getattr(sys.modules.get("tarfile"), "TarError", None)
        if not isinstance(error, (ValueError, OSError, sqlite3.Error, subprocess.SubprocessError,
                                  *((tar_error,) if isinstance(tar_error, type) else ()))):
            raise
        # Known validation failures are safe to explain; subprocess/SQLite/file errors
        # may contain payloads or secrets. The command-specific validation raises ValueError.
        message = str(error) if type(error) is ValueError else "Operation failed; details suppressed. Check status before retrying writes."
        print(json.dumps({"error": message}), file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
