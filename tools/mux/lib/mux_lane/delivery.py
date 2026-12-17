"""What a wait or watch reads of a target's assignment record, and what it writes once its caller has the outcome
(stage 13 B4, #234).

The record (assignments.py) is the truth of a target's current assignment: its result path, the time of its last send
(a result counts only when written after it), that send's checkpoint baseline and what its submission showed. Each
caller (assignments.caller: its terminal, else --as NAME, else "default") keeps its own cursor beside it: the result
digest, checkpoint counts and once-per-send outcomes it was given. A wait judges by its caller's cursor, so two callers
each get every outcome once, and a caller whose cursor is gone (the shared "default", a lost delivery) is given the
result again rather than never.

Delivery is staged while the outcome is built (stage) and written only once the outcome was printed or queued
(commit): the record's `delivered` digest and `failure` (the last failed outcome, which `lane reroute` reads; any other
outcome clears it), then the caller's cursor, then a usage-log row.

A target with no record (the provider could not tell its pane instance; a send from before records) and a command
another machine forwarded here keep the send marker (`.sent`, forwarded.py's scratch copy of the caller's cursors) until
the forwarding interface moves onto the record (stage 13 B7).
"""
from __future__ import annotations

import contextlib
import os
import time
from collections.abc import Mapping
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

from . import assignments, ctx, usage
from .assignment import send_target
from .assignments import Instance
from .config import LANE_NAME
from .errors import LaneError, StateLockBusy
from .state import lock_timeout, records_locked, sent_marker, start_record, state_path

# The outcomes that are a lane's last outcome for `lane reroute` (rerouting.quota_failure): a failed one is kept in the
# record's `failure`, any other clears it. A checkpoint or a job notice is news on the way, no outcome of the send.
FINAL_KINDS = frozenset({"result", "failed", "settled", "quiet", "blocked", "gone"})
RESULT_KEYS = ("result", "line", "state")  # what a cursor keeps of its delivered result across the assignment's sends


@dataclass
class View:
    """One target's assignment as one caller sees it: where its record lives (None: no record kept for it), the
    record (None: none, or a stale one of another pane instance) and the caller's cursor for its send."""

    target: str
    who: str
    directory: Path | None = None
    where: Instance | None = None
    record: dict | None = None
    cursor: dict = field(default_factory=dict)
    error: str | None = None  # why the provider could not tell the target's pane instance (then: no record)

    @property
    def assigned(self) -> bool:
        """Whether the engine judges by the record (else by the legacy send marker: no record, or a command another
        machine forwarded here, whose delivery records are its caller's until stage 13 B7)."""
        return self.record is not None and ctx.FORWARDED is None

    @property
    def send_id(self) -> str | None:
        return (self.record or {}).get("send_id")

    def sent(self) -> float:
        return float((self.record or {}).get("sent") or 0)

    def result_path(self) -> Path | None:
        """The current assignment's result path (None: it names none, or the record is not judged by)."""
        named = (self.record or {}).get("result_path") if self.assigned else None
        return Path(named) if isinstance(named, str) and named else None

    def current_cursor(self) -> bool:
        """Whether the caller's cursor was written since the last send (an addendum since makes its checkpoints and
        once-per-send outcomes stale; its result stays the assignment's)."""
        return bool(self.cursor) and self.cursor.get("sent") == self.record_sent()

    def record_sent(self) -> float | None:
        sent = (self.record or {}).get("sent")
        return float(sent) if isinstance(sent, (int, float)) else None

    def marker(self) -> dict:
        """What the engine (engine.Tracker, waiting) judges by, in the send marker's shape: the send's time, its
        checkpoint baseline (the cursor's, when current), the once-per-send outcomes reported and the result last
        delivered to this caller. The legacy `.sent` marker for a target not judged by its record."""
        if not self.assigned or self.record is None:
            return sent_marker(self.target)
        record, cursor = self.record, self.cursor
        current = self.current_cursor()
        marker: dict[str, Any] = {"time": self.sent(), "send": record.get("send_id"),
                                  "submitted": record.get("submitted"), "assigned": True}
        spec = cursor.get("checkpoints") if current else None
        spec = spec if isinstance(spec, dict) else record.get("checkpoints")
        if isinstance(spec, dict):
            marker["checkpoints"] = spec
        if current:
            marker["reported"] = [kind for kind in cursor.get("reported") or [] if isinstance(kind, str)]
            if isinstance(cursor.get("kind"), str):
                marker["last"] = {"kind": cursor["kind"]}
        if isinstance(cursor.get("result"), str):
            marker["delivered"] = {"sha256": cursor["result"], "line": cursor.get("line"), "state": cursor.get("state")}
        return marker

    def delivered_elsewhere(self, sha: str | None) -> bool:
        """Whether this result was delivered before, though not to this caller (its cursor has another or none)."""
        return (sha is not None and (self.record or {}).get("delivered") == sha
                and self.cursor.get("result") != sha)

    def pid_path(self) -> Path:
        """Where this caller's armed wait on the target keeps its pid: wait-<caller>.pid beside the record, so another
        caller's wait never replaces it; the legacy <target>.pid without a record directory."""
        if self.directory is None or ctx.FORWARDED is not None:
            return state_path(self.target, ".pid")
        return assignments.wait_marker(self.directory, self.who)


def caller(as_name: str | None = None) -> str:
    """This process's caller name (assignments.caller); "default" for one it cannot keep (never an error here)."""
    try:
        return assignments.caller(as_name=as_name)
    except LaneError:
        return assignments.DEFAULT_CALLER


def view(target: str, who: str, start: Mapping[str, Any] | None = None, *, ask: bool = True) -> View:
    """`target`'s assignment as `who` sees it now. A lane's record is found from its start record (`start`, read when
    not given) with no multiplexer call when the start recorded the pane's identity; a bare pane's asks the provider
    (assignment.send_target; `ask` False: never, the legacy view instead, as `status` reads every lane). No record
    (forwarded here, no pane instance, the provider cannot tell): the legacy view."""
    if start is None and LANE_NAME.fullmatch(target):
        start = start_record(target)
    if not ask and not (start and start.get("server") and start.get("instance")):
        return View(target, who)
    try:
        found = send_target(target, start or None)
    except (LaneError, OSError, ValueError) as error:
        return View(target, who, error=str(error))
    if found is None:
        return View(target, who)
    return reread(View(target, who, *found))


def reread(found: View) -> View:
    """The same target's record and the caller's cursor read again (a send wrote them meanwhile): no provider call."""
    if found.directory is None or found.where is None:
        return found
    record = assignments.current(found.directory, found.where)
    cursor = assignments.read_cursor(found.directory, found.who, record.get("send_id")) if record else {}
    return View(found.target, found.who, found.directory, found.where, record, cursor)


def sent_time(target: str, start: Mapping[str, Any] | None = None) -> float:
    """When the target was last sent to: its record's `sent`, else the legacy send marker's time (no provider call)."""
    found = view(target, assignments.DEFAULT_CALLER, start, ask=False)
    return found.sent() if found.assigned else float(sent_marker(target).get("time") or 0)


def record_file(target: str) -> Path | None:
    """The file a lane's record lives in (what a watch stats to see a send), None without one: no provider call."""
    if not LANE_NAME.fullmatch(target):
        return None
    return assignments.lane_meta(target) / assignments.RECORD


# Delivery ---------------------------------------------------------------------------------------------------------

@dataclass
class Staged:
    """One outcome a wait or watch is about to give its caller, written once it has (commit)."""

    view: View
    kind: str
    fields: dict


def stage(found: View, kind: str, **fields: Any) -> None:
    """Keep what this outcome delivers (the result's digest, line and state; the checkpoint counts it consumed; the
    once-per-send outcomes reported; a failure's detail) until it was printed (commit). Only for a target judged by its
    record."""
    if found.assigned:
        ctx.DELIVERY.append(Staged(found, kind, fields))


def commit(delivered: bool) -> None:
    """The staged outcomes were printed (`delivered`) or not: write each one's record and cursor (best effort: a busy
    lock or an unwritable file only means the next wait gives it again), then the usage log's row. Nothing is written
    for an outcome that was not delivered."""
    staged, ctx.DELIVERY = list(ctx.DELIVERY), []
    if not delivered:
        return
    for item in staged:
        with contextlib.suppress(StateLockBusy, OSError, LaneError, ValueError):
            write(item)


def write(item: Staged) -> None:
    found, kind, fields = item.view, item.kind, item.fields
    if found.directory is None or found.where is None or found.send_id is None:
        return
    change: dict[str, Any] = {}
    sha = fields.get("sha256")
    if kind == "result" and sha:
        change["delivered"] = sha
    if kind == "failed":
        change["failure"] = {"line": fields.get("line"), "quota": fields.get("quota"), "via": fields.get("via"),
                             "at": time.time()}
    elif kind in FINAL_KINDS:
        change["failure"] = None
    if change:
        assignments.deliver(found.directory, found.where, found.send_id, change)
    cursor: dict[str, Any] = {"kind": kind}
    if kind == "result" and sha:
        cursor.update(result=sha, line=fields.get("line"), state=fields.get("state"))
    if isinstance(fields.get("checkpoints"), dict):
        cursor["checkpoints"] = fields["checkpoints"]
    if fields.get("reported") is not None:
        cursor["reported"] = sorted(str(kind) for kind in fields["reported"])
    advance(found, **cursor)
    latency = None
    if kind == "result" and isinstance(fields.get("file"), str):
        with contextlib.suppress(OSError):
            latency = round(max(0.0, time.time() - os.stat(fields["file"]).st_mtime), 3)
    usage.record("deliver", target=found.target, send_id=found.send_id, caller=found.who, outcome=kind,
                 result_sha256=sha if kind == "result" else None, latency_s=latency)


def advance(found: View, **fields: Any) -> None:
    """The caller's cursor after a delivery: `fields` merged in; a cursor of an earlier send of the same assignment (an
    addendum since) keeps only its result."""
    if found.directory is None or found.send_id is None:
        return
    sent = found.record_sent()
    with records_locked(timeout=lock_timeout()):
        held = assignments.read_cursor(found.directory, found.who, found.send_id)
        kept = {key: value for key, value in held.items() if key not in ("caller", "send_id", "updated")}
        if kept.get("sent") != sent:
            kept = {key: kept[key] for key in RESULT_KEYS if key in kept}
        assignments.write_cursor(found.directory, found.who, found.send_id, **{**kept, **fields, "sent": sent})
