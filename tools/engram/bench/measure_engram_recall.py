#!/usr/bin/env python3
"""Measure Engram recall: latency, bytes read and root-lock hold time on synthetic stores.

Runs the pinned Engram core (a copy of the installed binary, or --core PATH) in a
temporary memory home with synthetic project and personal stores of several sizes;
it never opens the real memory home's stores. Bytes read is the process's
/proc/self/io rchar delta (Linux; it includes the reaped core processes), so it
counts every read, cached or not. --compare also renders each recall through the
scoped core export and fails unless both outputs are identical.
"""
from __future__ import annotations

import argparse
import contextlib
import json
import shutil
import statistics
import subprocess
import sys
import tempfile
import time
from collections.abc import Iterator
from datetime import datetime, timedelta
from pathlib import Path
from typing import Any

# The CLI's modules as one namespace, from the test fixture beside this bench (tools/engram/tests).
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "tests"))
from engram_fixture import Memory  # noqa: E402

memory = Memory()
SIZES = {"small": 10, "100": 100, "5000": 5000}
BRANCH = "bench/recall"
START = datetime(2026, 1, 1)


def rchar() -> int | None:
    try:
        lines = Path("/proc/self/io").read_text().splitlines()
    except OSError:
        return None
    return next((int(line.split()[1]) for line in lines if line.startswith("rchar:")), None)


def install_core(root: Path, core: Path) -> None:
    memory.initialize(root)
    directory = memory.runtime_dir(root)
    directory.mkdir(parents=True)
    shutil.copyfile(core, directory / "engram")
    (directory / "engram").chmod(0o700)
    name, sha = memory.archive_spec()
    memory.atomic_json(directory / "receipt.json", {
        "version": memory.VERSION, "platform": name, "archive_sha256": sha,
        "binary_sha256": memory.digest((directory / "engram").read_bytes())})


def synthetic(info: dict[str, Any], count: int, checkpoint: bool) -> dict[str, Any]:
    """A core export: notes with shuffled and partly equal timestamps, a few soft-deleted."""
    session = f"bench-{info['scope']}"
    rows = []
    for index in range(count):
        stamp = (START + timedelta(minutes=(index * 7919) % max(count, 1) // 2)).strftime("%Y-%m-%d %H:%M:%S")
        row = {"sync_id": f"obs-bench-{info['scope']}-{index:06d}", "session_id": session,
               "type": memory.TYPES[index % len(memory.TYPES)], "title": f"Synthetic {info['scope']} note {index}",
               "content": f"Synthetic durable note {index} about area {index % 37}.\n" + "Body text. " * (40 + index % 60),
               "project": info["project"], "scope": info["scope"], "topic_key": f"bench/{info['scope']}/{index}",
               "revision_count": 1, "duplicate_count": 1, "created_at": stamp, "updated_at": stamp,
               "last_seen_at": stamp}
        if index % 50 == 49:
            row["deleted_at"] = stamp
        rows.append(row)
    if checkpoint:
        stamp = (START + timedelta(days=30)).strftime("%Y-%m-%d %H:%M:%S")
        rows.append({"sync_id": f"obs-bench-{info['scope']}-checkpoint", "session_id": session,
                     "type": memory.CHECKPOINT_TYPE, "title": f"Session checkpoint: {BRANCH}",
                     "content": "## Goal\nbench goal line\n## Progress\nbench progress line\n\n"
                                "Session checkpoint. Repository: bench\nCommit: unborn\nBranch: " + BRANCH,
                     "project": info["project"], "scope": info["scope"], "topic_key": memory.branch_topic(BRANCH),
                     "revision_count": 1, "duplicate_count": 1, "created_at": stamp, "updated_at": stamp,
                     "last_seen_at": stamp})
    return {"version": "0.2.0", "exported_at": "2026-01-01 00:00:00",
            "sessions": [{"id": session, "project": info["project"], "directory": "/bench",
                          "started_at": "2026-01-01 00:00:00"}],
            "observations": rows, "prompts": []}


def populate(root: Path, repo: dict[str, Any], count: int, work: Path) -> None:
    with memory.locked(root) as lock_fd:
        for scope, size in (("project", count), ("personal", max(5, count // 10))):
            info = memory.store_info(root, repo, scope)
            path = work / f"{scope}.json"
            path.write_text(json.dumps(synthetic(info, size, scope == "project")))
            memory.run_core(root, info, ["import", str(path)], lock_fd)
            path.unlink()


@contextlib.contextmanager
def instrumented(holds: list[float], cores: list[list[str]]) -> Iterator[None]:
    """Time every root-lock hold and record every core run."""
    original, run_core = memory.locked, memory.run_core

    @contextlib.contextmanager
    def timed(root: Path, *args: Any, **options: Any) -> Iterator[int]:
        with original(root, *args, **options) as fd:
            start = time.perf_counter()
            try:
                yield fd
            finally:
                holds.append(time.perf_counter() - start)

    def counted(root: Path, info: dict[str, Any], args: list[str], *rest: Any, **options: Any) -> str | None:
        cores.append(args[:1])
        return run_core(root, info, args, *rest, **options)

    with memory.patched("locked", timed), memory.patched("run_core", counted):
        yield


def leftovers(root: Path) -> list[str]:
    return sorted(str(path.relative_to(root)) for path in (root / "projects").rglob("*")
                  if path.name.startswith("read-") or path.name == "records.json")


def recall(root: Path, repo: dict[str, Any]) -> dict[str, Any]:
    # Like engram_app.commands.command: git runs before the root lock, then the locked recall.
    changed = memory.changed_files(repo)
    return memory.locked_command(argparse.Namespace(command="recall", source="startup"), root, repo, changed)


def measure(name: str, count: int, core: Path, runs: int, compare: bool) -> dict[str, Any]:
    with tempfile.TemporaryDirectory(prefix="engram-recall-") as raw:
        base = Path(raw).resolve()
        root, checkout = base / "memory", base / "bench"
        subprocess.run(["git", "init", "-q", "-b", BRANCH, str(checkout)], check=True, capture_output=True)
        memory.check_root(root)
        install_core(root, core)
        repo = memory.repository(checkout)
        populate(root, repo, count, base)
        recall(root, repo)  # warm the page cache and imports once
        latencies, reads, holds = [], [], []
        cores: list[list[str]] = []
        result: dict[str, Any] = {}
        with instrumented(holds, cores):
            for _ in range(runs):
                before, start = rchar(), time.perf_counter()
                result = recall(root, repo)
                latencies.append(time.perf_counter() - start)
                after = rchar()
                if before is not None and after is not None:
                    reads.append(after - before)
        row = {"store": name, "notes": result.get("notes"), "runs": runs,
               "latency_ms": round(statistics.median(latencies) * 1000, 1),
               "lock_hold_ms": round(statistics.median(holds) * 1000, 1),
               "bytes_read": int(statistics.median(reads)) if reads else None,
               "core_runs_per_recall": len(cores) / runs,
               "database_bytes": sum(path.stat().st_size for path in (root / "projects").rglob("engram.db*")),
               "output_sha256": memory.digest(json.dumps(result, sort_keys=True).encode()),
               "leftover_temp_files": leftovers(root)}
        if compare:
            with memory.patched("metadata_supported", return_value=False):
                exported = recall(root, repo)
            row["same_as_export"] = exported == result
        return row


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--core", type=Path, help="Engram core binary (default: the installed pinned core)")
    parser.add_argument("--sizes", default=",".join(SIZES), help="comma-separated: " + ",".join(SIZES))
    parser.add_argument("--runs", type=int, default=5)
    parser.add_argument("--compare", action="store_true", help="also render through the core export; fail on any difference")
    parser.add_argument("--json", action="store_true", help="print JSON instead of a table")
    args = parser.parse_args()
    core = args.core or memory.runtime_dir(memory.memory_root()) / "engram"
    if not core.is_file():
        print(f"No Engram core at {core}; pass --core", file=sys.stderr)
        return 2
    rows = [measure(name, SIZES[name], core, args.runs, args.compare) for name in args.sizes.split(",")]
    if args.json:
        print(json.dumps(rows, indent=2))
    else:
        print("| store | notes | latency ms | lock hold ms | bytes read | core runs | db bytes | temp left | same as export |")
        print("|---|---|---|---|---|---|---|---|---|")
        for row in rows:
            print(f"| {row['store']} | {row['notes']} | {row['latency_ms']} | {row['lock_hold_ms']} | "
                  f"{row['bytes_read']} | {row['core_runs_per_recall']:g} | {row['database_bytes']} | {len(row['leftover_temp_files'])} | "
                  f"{row.get('same_as_export', 'not run')} |")
        print("output sha256: " + ", ".join(f"{row['store']}={row['output_sha256'][:16]}" for row in rows))
    failed = any(row["leftover_temp_files"] or row.get("same_as_export") is False for row in rows)
    return 1 if failed else 0


if __name__ == "__main__":
    raise SystemExit(main())
