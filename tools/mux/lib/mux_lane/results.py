"""Result files: their RESULT: line, freshness and next step."""
from __future__ import annotations

import contextlib
import os
import re
import sys
from pathlib import Path

from . import ctx, ledger
from .config import DONE_LINE, RESULT_LINE, RESULT_TEXT_MAX
from .errors import LaneError
from .state import digest, known_result_file, mark_seen, sent_marker, use_lane_record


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
    """The result file, here where the lane runs: its fresh and final RESULT: lines (and text)."""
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


def route_of(record: dict) -> dict | None:
    """A start record's or start event's `route` (starting.taken_record): the chain entry taken when not entry 1;
    a record from before the route chains (#221) keeps a `fallback` (the primary skipped and why), read as entry
    2 of 2. None for entry 1."""
    route = record.get("route")
    if isinstance(route, dict):
        return route
    legacy = record.get("fallback")
    if not isinstance(legacy, dict):
        return None
    primary = legacy.get("primary") if isinstance(legacy.get("primary"), dict) else {}
    reason = str(legacy.get("reason") or "?")
    if reason == "--fallback":
        return {"index": 2, "of": 2, "skipped": [], "by": reason}
    return {"index": 2, "of": 2, "skipped": [{"route": primary, "reason": reason}]}


def route_text(role: object, route: dict) -> str:
    """A record's route (route_of), as status, history and result say it."""
    skipped = [item for item in route.get("skipped") or [] if isinstance(item, dict)]
    how = ("skipped " + "; ".join(
        f"{' / '.join(str(value) for value in (item.get('route') or {}).values() if value) or '?'} "
        f"({item.get('reason') or '?'})" for item in skipped)) if skipped else str(route.get("by") or "?")
    return f"FALLBACK of role {role or '?'}: route {route.get('index', '?')}/{route.get('of', '?')}, {how}"


def archived_note(lane: str, path: Path | None) -> str:
    """Where a closed lane's files are (its newest archive here, pruning.archive), and its result file there when the
    path it had is in its old directory; "" for a lane with no archive here."""
    from .pruning import archived  # pruning imports state, as this module does
    from .state import lane_dir

    found = archived(lane)
    if not found:
        return ""
    note = f"lane {lane} is closed: its files are archived in {found[0]}"
    with contextlib.suppress(ValueError):
        moved = found[0] / path.relative_to(lane_dir(lane)) if path is not None else None
        if moved is not None and moved.is_file():
            return f"{note}; its result file: {ctx.TOOL} result {lane} --file {moved}"
    return f"{note} ({ctx.TOOL} result {lane} --file <a file there> reads one)"


def show_result(lane: str, path: Path | None, lines: int) -> int:
    """`lane result`: the lane's result file read on its machine, with whether it is complete."""
    record = use_lane_record(lane)
    marker = sent_marker(lane)
    # The start record's file, else the one its last delivery named (an agent `start` did not record).
    path = path or known_result_file(lane, marker)
    if not record and (path is None or not path.exists()) and (note := archived_note(lane, path)):
        raise LaneError(note)
    if path is None:
        raise LaneError(f"lane {lane} has no recorded result file (send --until-file or --new-result records "
                        "it): pass --file PATH")
    seen = lane_result(path, marker, text=True)
    where = f" on {record['machine_label']}" if record.get("coordinator_machine") and record.get("machine_label") else ""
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
    if (route := route_of(record)) is not None:  # the lane runs on a later entry of its role's chain
        print(f"route: {route_text(record.get('role'), route)}")
    rows = (seen.get("text") or "").splitlines()
    if len(rows) > lines:
        print(f"[... {len(rows) - lines} earlier lines; --lines N shows more]")
        rows = rows[-lines:]
    if rows:
        print("\n".join(rows))
    if seen.get("line"):  # read: laneguard need not announce it, and the coordinator has it (ledger)
        sha = digest(path)
        ledger.told(lane, "read", float(marker.get("time") or 0), via="result", pid=os.getpid(), line=seen["line"],
                    sha256=sha, file=str(path), machine=record.get("machine_label") if where else None,
                    delivered={"line": seen["line"], "sha256": sha}, only_undelivered=True)
        try:  # read: watch and wait arm again
            ledger.acknowledge(lane, via="result", sha256=sha, strict=True)
        except (OSError, LaneError) as error:
            print(f"{lane}: its result was read but not acknowledged ({error}): run {ctx.TOOL} result {lane} again.",
                  file=sys.stderr)
        mark_seen(lane, path)
    return 0
