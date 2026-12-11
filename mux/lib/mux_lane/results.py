"""Result files: their RESULT: line, freshness and next step."""
from __future__ import annotations

import contextlib
import json
import os
import re
import sys
from pathlib import Path

from . import ctx, ledger
from .config import DONE_LINE, RESULT_LINE, RESULT_TEXT_MAX
from .errors import LaneError
from .remote import remote
from .state import digest, known_result_file, mark_seen, sent_marker, use_lane_machine


def result_line(path: Path, marker: dict) -> str | None:
    """The file's final RESULT: line, if the file was rewritten after the last send."""
    try:
        if path.stat().st_mtime < float(marker.get("time") or 0):
            return None
        text = path.read_text(encoding="utf-8-sig", errors="replace")
    except (OSError, ValueError):
        return None
    if marker.get("sha256") and marker.get("file") == str(path) and digest(path) == marker["sha256"]:
        return None  # touched, but still the content from before the send
    lines = [line.strip() for line in text.splitlines()]
    lines = [line for line in lines if line and not re.fullmatch(r"(```|~~~)\S*", line)]
    return lines[-1] if lines and RESULT_LINE.match(lines[-1]) else None


def lane_result(path: Path, marker: dict, text: bool = False) -> dict:
    """The result file seen from the lane's machine: its fresh and final RESULT: lines (and text)."""
    if ctx.MACHINE:
        return remote("result", "--file", str(path), "--marker", json.dumps(marker), *(["--text"] if text else []))
    return {"file": str(path), "exists": path.exists(), "line": result_line(path, marker),
            "final": result_line(path, {"time": 0.0}), **({"text": result_text(path)} if text else {})}


def result_text(path: Path) -> str | None:
    """The result file's text (at most RESULT_TEXT_MAX bytes), None when it is no file."""
    with contextlib.suppress(OSError):
        if path.is_file():
            with path.open("rb") as handle:
                return handle.read(RESULT_TEXT_MAX).decode("utf-8", "replace")
    return None


def result_step(lane: str, line: str, close_on_done: bool = False) -> str:
    """The commands that follow a final RESULT: line; how to judge it is the orchestration skill's."""
    read = f"Read it: {ctx.TOOL} result {lane}."
    if not DONE_LINE.match(line):
        return f"{read} Relay the answer: {ctx.TOOL} send {lane}."
    close = "" if close_on_done else f" Once accepted: {ctx.TOOL} close {lane}."
    return f"{read}{close} Open lanes: {ctx.TOOL} status."


def ack_results(lanes: list[str]) -> int:
    """`herdr-lane ack`: acknowledge each lane's delivered result without reading it again."""
    failed = 0
    for lane in lanes:
        try:
            owed = ledger.acknowledge(lane, via="ack", strict=True)
        except (OSError, LaneError) as error:
            print(f"{lane}: not acknowledged ({error}); run {ctx.TOOL} ack {lane} again.", file=sys.stderr)
            failed += 1
            continue
        if owed is None:
            print(f"{lane}: no unacknowledged result (nothing to do).")
        else:
            print(f"{lane}: acknowledged {str(owed.get('line') or 'RESULT:')[:160]!r} (told via "
                  f"{owed.get('via') or 'a wait or watch'}, event #{owed.get('event')}): watch and wait arm again.")
    return 1 if failed else 0


def fallback_text(role: object, fallback: dict) -> str:
    """A start record's or start event's `fallback` (starting.routed_check), as status, history and result say it."""
    primary = fallback.get("primary") if isinstance(fallback.get("primary"), dict) else {}
    shown = " / ".join(str(value) for value in primary.values() if value) or "?"
    return f"FALLBACK of role {role or '?'} (primary {shown} skipped: {fallback.get('reason') or '?'})"


def show_result(lane: str, path: Path | None, lines: int) -> int:
    """`herdr-lane result`: the lane's result file read on its machine, with whether it is complete."""
    record = use_lane_machine(lane)
    marker = sent_marker(lane)
    # The start record's file, else the one its last delivery named (an agent `start` did not record).
    path = path or known_result_file(lane, marker)
    if path is None:
        raise LaneError(f"lane {lane} has no recorded result file (send --until-file or --new-result records "
                        "it): pass --file PATH")
    seen = lane_result(path, marker, text=True)
    where = f" on {ctx.MACHINE['label']}" if ctx.MACHINE else ""
    if not seen.get("exists"):
        header = "missing (not written yet)"
    elif seen.get("line"):
        header = f"complete: ends with {seen['line'][:160]!r}, written after the last send"
    elif seen.get("final"):
        header = (f"stale: ends with {seen['final'][:160]!r} from before the last send; the current task has not "
                  "written its result yet")
    else:
        header = "in progress: no final RESULT: line yet"
    print(f"{path}{where}: {header}")
    if isinstance(record.get("fallback"), dict):  # the lane runs on its role's declared fallback route
        print(f"route: {fallback_text(record.get('role'), record['fallback'])}")
    rows = (seen.get("text") or "").splitlines()
    if len(rows) > lines:
        print(f"[... {len(rows) - lines} earlier lines; --lines N shows more]")
        rows = rows[-lines:]
    if rows:
        print("\n".join(rows))
    if seen.get("line"):  # read: laneguard need not announce it, and the coordinator has it (ledger)
        sha = None if ctx.MACHINE else digest(path)
        ledger.told(lane, "read", float(marker.get("time") or 0), via="result", pid=os.getpid(), line=seen["line"],
                    sha256=sha, file=str(path), machine=ctx.MACHINE["label"] if ctx.MACHINE else None,
                    delivered={"line": seen["line"], "sha256": sha}, only_undelivered=True)
        try:  # read: watch and wait arm again
            ledger.acknowledge(lane, via="result", sha256=sha, strict=True)
        except (OSError, LaneError) as error:
            print(f"{lane}: its result was read but not acknowledged ({error}): run {ctx.TOOL} ack {lane}.",
                  file=sys.stderr)
        if ctx.MACHINE:
            with contextlib.suppress(LaneError):
                remote("seen", "--lane", lane, "--file", str(path), timeout=60)
        else:
            mark_seen(lane, path)
    return 0
