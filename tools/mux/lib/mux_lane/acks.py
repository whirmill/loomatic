"""Results delivered but not acknowledged: what `watch` and `wait` check before arming, and the
pending list a watch ends with.

A wait or watch that printed a result only delivered it; the coordinator acknowledges it (`result`,
`close` or a new `send`, see ledger.acknowledge). Everything here reads the delivery records on this machine
(its start record and <lane>.sent): no multiplexer and no SSH call, so the check costs nothing before a re-arm.
"""
from __future__ import annotations

import time
from collections.abc import Callable
from pathlib import Path

from . import ctx, ledger
from .engine import SETTLED_STATES, reported_of
from .state import digest, known_result_file, lane_record, lane_records, sent_marker, state_path


def age(moment: object) -> str:
    """How long ago a time of this machine was, roughly."""
    if not isinstance(moment, (int, float)):
        return "at an unknown time"
    seconds = max(0.0, time.time() - moment)
    return (f"{seconds:.0f} s ago" if seconds < 90 else f"{seconds / 60:.0f} min ago" if seconds < 5400
            else f"{seconds / 3600:.1f} h ago")


def recorded(lane: str) -> bool:
    """The lane has a start record here (a closed lane has none)."""
    return state_path(lane, ".lane").exists()


def finished(lane: str, marker: dict, file: Path | None = None) -> bool:
    """This send's result was told and the lane was then settled (told idle or done with it, or a settled told
    after it), and its result file still holds a digest delivered or acknowledged: nothing ends a watch on it
    before a new send. `file`: the result file this wait names (--until-file), else the recorded one.

    Only what is proven counts: a result file rewritten since, deleted or unreadable, or a delivery without a
    digest (or without a known file) is not finished, so a wait or watch arms and follows it. A lane on another
    machine is never finished here: its file is not read (no SSH), so a rewrite there stays watchable."""
    delivered = marker.get("delivered")
    if not isinstance(delivered, dict):
        return False
    if not (delivered.get("state") in SETTLED_STATES or "settled" in reported_of(marker)):
        return False
    if lane_record(lane).get("machine"):
        return False
    path = file or known_result_file(lane, marker)
    acked = marker.get("acked") if isinstance(marker.get("acked"), dict) else {}
    known = {sha for sha in (delivered.get("sha256"), acked.get("sha256")) if isinstance(sha, str) and sha}
    if path is None or not known:
        return False
    current = digest(path)
    return current is not None and current in known


def read_command(lane: str, marker: dict) -> str:
    """The command that reads (and so acknowledges) the lane's delivered result, one that works for it."""
    if known_result_file(lane, marker) or lane_record(lane).get("machine"):
        return f"{ctx.TOOL} result {lane}"
    return (f"{ctx.TOOL} close {lane} once accepted, or {ctx.TOOL} send {lane} for a new task "
            "(no result file is recorded here: you have its line above)")


def owed_line(lane: str, delivered: dict, marker: dict | None = None) -> str:
    """One unacknowledged result: its line, when and how it was told, and the command that reads it."""
    via = delivered.get("via") or "a wait or watch"
    told = next((row.get("t") for row in reversed(ledger.events(lane)) if row.get("seq") == delivered.get("event")),
                None) if delivered.get("event") else None
    return (f"{lane}: {str(delivered.get('line') or 'RESULT:')[:160]!r} told {age(told)} via {via}"
            + (f" (event #{delivered['event']})" if delivered.get("event") else "")
            + f": read it with {read_command(lane, sent_marker(lane) if marker is None else marker)}")


def pending(exclude: set[str]) -> list[str]:
    """The coordinator's other open lanes holding an unacknowledged result, one line each (its own lanes when
    its pane is known, else every start record here)."""
    pane = ledger.coordinator_pane()
    lines = []
    for lane, record in lane_records():
        if lane in exclude or (pane and record.get("coordinator") and record.get("coordinator") != pane):
            continue
        if (delivered := ledger.unacked(marker := sent_marker(lane))) is not None:
            lines.append(owed_line(lane, delivered, marker))
    return lines


def next_step(lanes: list[str]) -> str:
    """What to do with lanes that settled with their result: close the started ones once accepted, or send a
    new task (an agent `start` did not record has no lane to close)."""
    if all(recorded(lane) for lane in lanes):
        return f"Close the accepted lanes ({ctx.TOOL} close <lane>) or send a new task ({ctx.TOOL} send <lane>)."
    return (f"Send it a new task ({ctx.TOOL} send <lane>), or wait on another result file ({ctx.TOOL} wait <lane> "
            "--until-file <path>).")


def refusal(lanes: list[str], what: str, rearm: Callable[[list[str]], str], *, started: bool = True,
            files: dict[str, Path] | None = None) -> str | None:
    """Why `watch` or `wait` (`what`) must not arm on these lanes, None when it may: a lane holding a delivered
    result not acknowledged yet, or every lane settled with its result acknowledged. `rearm` turns the lanes
    still worth following into the command to run once they are read. `started`: only lanes with a start
    record here count (a watch drops the others; a wait also follows an agent `start` did not record, but not
    the delivery record a closed lane left behind). `files`: the result file a wait names, per lane (judged
    instead of the recorded one)."""
    present = [lane for lane in lanes if recorded(lane)
               or (not started and not ledger.closed_lane(lane))]
    markers = {lane: sent_marker(lane) for lane in present}
    owed = [(lane, delivered) for lane in present if (delivered := ledger.unacked(markers[lane])) is not None]
    active = [lane for lane in present if not finished(lane, markers[lane], (files or {}).get(lane))]
    name = f"{ctx.TOOL} {what}"
    if owed:
        lines = [f"{name}: not armed (not a lane result): {len(owed)} result(s) printed by an earlier wait or watch "
                 "and not acknowledged yet. Read each one (that acknowledges it):"]
        lines += [f"  {owed_line(lane, delivered, markers[lane])}" for lane, delivered in owed]
        lines.append(f"Then re-arm: {rearm(active)}" if active else
                     f"Then nothing is left to {what}: every lane named settled with its result. {next_step(present)}")
        lines.append(f"Your running {what}, if any, was left as it is.")
        return "\n".join(lines)
    if present and not active:
        return (f"{name}: not armed (not a lane result): {', '.join(present)} settled with a result you "
                f"acknowledged, so nothing can end this {what} before a new send. {next_step(present)}")
    return None
