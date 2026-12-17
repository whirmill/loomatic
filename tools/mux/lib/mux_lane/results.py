"""Result files: their RESULT: line and next step.

A result file is judged by its content only: its final RESULT: line. Whether it is news is the assignment record's
(delivery.py): each assignment's result path is new (--new-result allocates one, a brief's is refused once used), the
content the file held when the last send went (the record's `at_send` digest: an addendum keeps the path) is no result
of that send, and the result a caller was given is no news to it again; no file time is compared."""
from __future__ import annotations

import contextlib
import hashlib
import re
from collections.abc import Mapping
from pathlib import Path

from . import ctx
from .config import DONE_LINE, RESULT_LINE, RESULT_TEXT_MAX
from .errors import LaneError
from .state import digest, use_lane_record


def result_line(path: Path) -> str | None:
    """The file's final RESULT: line, if it ends with one."""
    return read_result(path)[0]


def read_result(path: Path) -> tuple[str | None, str | None]:
    """The file's final RESULT: line (None: it ends with none) and the digest of the same bytes (None: no file), read
    once: a line and a digest from two reads may be of two writes."""
    try:
        data = path.read_bytes()
    except OSError:
        return None, None
    return line_of(data.decode("utf-8-sig", errors="replace")), hashlib.sha256(data).hexdigest()


def line_of(text: str) -> str | None:
    lines = [line.strip() for line in text.splitlines()]
    lines = [line for line in lines if line and not re.fullmatch(r"(```|~~~)\S*", line)]
    return lines[-1] if lines and RESULT_LINE.match(lines[-1]) else None


def before_send(marker: Mapping[str, object], sha: str | None) -> bool:
    """Whether the result file's content `sha` is no result of the marker's send (delivery.View.marker): the file as
    that send found it (`at_send`, any caller's send), or the result this caller was given before it (`answered`)."""
    return sha is not None and sha in (marker.get("at_send"), marker.get("answered"))


def lane_result(path: Path, text: bool = False) -> dict:
    """The result file, here where the lane runs: its final RESULT: line (and text)."""
    return {"file": str(path), "exists": path.exists(), "line": result_line(path),
            **({"text": result_text(path)} if text else {})}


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
    from . import delivery  # its record and this caller's cursor (delivery imports this module)

    record = use_lane_record(lane)
    found = delivery.view(lane, delivery.caller(), record or None)
    # The current assignment's result path.
    path = path or found.result_path()
    if not record and (path is None or not path.exists()) and (note := archived_note(lane, path)):
        raise LaneError(note)
    if path is None:
        raise LaneError(f"lane {lane} has no recorded result file (send --new-result or --brief records it): "
                        "pass --file PATH")
    seen = lane_result(path, text=True)
    where = f" on {record['machine_label']}" if record.get("coordinator_machine") and record.get("machine_label") else ""
    if not seen.get("exists"):
        header = "missing (not written yet)"
    elif seen.get("line"):
        header = f"complete: ends with {seen['line'][:160]!r}"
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
    if seen.get("line") and (sha := digest(path)) is not None:
        # Read: its record's `delivered` and this caller's cursor (laneguard need not announce it, status counts it
        # read, this caller's next wait does not give it again).
        delivery.read(found, sha, seen["line"], path)
    return 0
