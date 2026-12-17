"""What a wait or watch reads of a target's assignment record, and what it writes once its caller has the outcome
(stage 13 B4, #234).

The record (assignments.py) is the truth of a target's current assignment: its result path (new for each assignment
and never a file used before, so any RESULT: line in it is the assignment's), the time of its last send, that send's
checkpoint baseline and what its submission showed. Each caller (assignments.caller: its terminal, else --as NAME)
keeps its own cursor beside it, for the assignment the record holds now: the result digest, checkpoint counts and
once-per-send outcomes it was given for the last send, and the result it was given before it (`answered`: after an
addendum, that content is no result of the new send, whose wait judges the lane by its state until the file changes;
the record's `at_send` says the same of the file as any send found it, for every caller, the shared "default"
included). A wait judges by its caller's cursor, so two callers each get every outcome once. The shared "default" caller (no terminal, no --as: anyone may be
it) keeps none: its waits replay every outcome of the send rather than lose one to another "default" caller; a result
delivered before is given again, marked so.

Delivery is staged while the outcome is built (stage) and written only once the outcome was printed or queued
(commit): the record's `delivered` digest and `failure` (the last failed outcome, which `lane reroute` reads; any other
outcome clears it), then the caller's cursor, then a usage-log row. A Codex wake whose `codex queue` failed and that
showed a notification instead (processes.wake) writes only a result's `announced` digest: the caller was told nothing,
so its next wait returns the result.

A target with no record (no `lane send` reached it since records, or its pane is gone) is judged as one never sent
to: no send time, no result path, nothing delivered. A local send whose pane instance the provider cannot tell is
refused (sending.py), so no send goes without its record.

Forwarding (interface 2, stage 13 B7): the record lives on the target's machine and only there; the cursor lives on
the caller's machine and only there. A wait or watch another machine forwarded here judges by this machine's record and
the caller's cursor its envelope carries (shipped_cursor); once it printed the outcome to the caller (handed over) it
writes the record's `delivered` and `failure` here and sends the caller's new cursor back in its trailer
(`deliveries`), which the caller writes beside its pointer only once it delivered the outcome itself (keep_cursors). A
connection lost in between leaves the caller's cursor where it was: its next wait gets the result again, marked as
delivered before.
"""
from __future__ import annotations

import contextlib
import os
import time
from collections.abc import Mapping
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

import mux_shared

from . import assignments, ctx, usage
from .assignment import send_target
from .backend import record_backend, using
from .assignments import Instance
from .config import LANE_NAME
from .errors import LaneError, StateLockBusy
from .state import lock_timeout, records_locked, start_record, state_path

# The outcomes that are a lane's last outcome for `lane reroute` (rerouting.quota_failure): a failed one is kept in the
# record's `failure`, any other clears it. A checkpoint or a job notice is news on the way, no outcome of the send.
FINAL_KINDS = frozenset({"result", "failed", "settled", "quiet", "blocked", "gone"})
# What gives the caller the current result: a wait's or watch's result, and `lane result` reading a complete one
# (`read`: no outcome of the send, so it leaves `failure` as it is).
DELIVERS = frozenset({"result", "read"})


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
        """Whether the target has a record to judge by (else it is judged as never sent to)."""
        return self.record is not None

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
        """Whether the caller's cursor was written for the record's last send (an addendum since makes all of it stale
        but the result it was given, which the marker keeps as `answered`); never for the shared "default" caller."""
        return (self.who != assignments.DEFAULT_CALLER and bool(self.cursor)
                and self.cursor.get("sent") == self.record_sent())

    def record_sent(self) -> float | None:
        sent = (self.record or {}).get("sent")
        return float(sent) if isinstance(sent, (int, float)) else None

    def marker(self) -> dict:
        """What the engine (engine.Tracker, waiting) judges by, in the send marker's shape: the send's time, its
        checkpoint baseline (the cursor's, when current), the once-per-send outcomes reported, the result last
        delivered to this caller for that send (`delivered`), the one it was given before it (`answered`: a result
        file is judged by its content alone, so the content a caller was given before an addendum is no result of the
        addendum) and the file's digest as that send found it, whoever sent it (`at_send`: the record's, the same for
        every caller, a cursor or none). A target with no record: no send ({"time": 0.0})."""
        if not self.assigned or self.record is None:
            return {"time": 0.0}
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
        answered = cursor.get("answered") if current else cursor.get("result") or cursor.get("answered")
        if isinstance(answered, str) and answered:
            marker["answered"] = answered
        if (at_send := assignments.at_send_digest(record)) is not None:
            marker["at_send"] = at_send
        if current and isinstance(cursor.get("result"), str):
            marker["delivered"] = {"sha256": cursor["result"], "line": cursor.get("line"), "state": cursor.get("state")}
        return marker

    def delivered_elsewhere(self, sha: str | None) -> bool:
        """Whether this result was delivered before, though this caller's cursor does not hold it (another caller,
        the shared "default", or before an addendum)."""
        return (sha is not None and (self.record or {}).get("delivered") == sha
                and not (self.current_cursor() and self.cursor.get("result") == sha))

    def pid_path(self) -> Path:
        """Where this caller's armed wait on the target keeps its pid: wait-<caller>.pid beside the record, so another
        caller's wait never replaces it; the legacy <target>.pid without a record directory."""
        if self.directory is None or ctx.FORWARDED is not None:
            return state_path(self.target, ".pid")
        return assignments.wait_marker(self.directory, self.who)


def forwarded_here() -> bool:
    """Whether this process runs a command another machine forwarded here (not a watch's local group, which this
    machine runs in a child of its own): its caller's cursors are that machine's (shipped_cursor, keep_cursors)."""
    return ctx.FORWARDED is not None and not getattr(ctx.FORWARDED, "local", False)


def shipped_cursor(target: str, who: str, send_id: str | None) -> dict:
    """`who`'s cursor of `target` for the send `send_id`, as the forwarded command's envelope carries it from the
    caller's machine (forwarding.cursor); {} when it carries none, another caller's, or one for another send."""
    cursors = getattr(ctx.FORWARDED, "cursors", None)
    entry = cursors.get(target) if isinstance(cursors, dict) else None
    if not isinstance(entry, dict) or entry.get("who") != who or send_id is None:
        return {}
    data = entry.get("cursor")
    return dict(data) if isinstance(data, dict) and data.get("send_id") == send_id else {}


def caller_env() -> dict[str, str] | None:
    """The environment assignments.caller reads: this process's own, but none for a command forwarded here (its
    caller is the --as the forwarding machine named, never a pane variable this machine's process may hold)."""
    return {} if forwarded_here() else None


def caller(as_name: str | None = None) -> str:
    """This process's caller name (assignments.caller); "default" for one it cannot keep (never an error here)."""
    try:
        return assignments.caller(caller_env(), as_name=as_name)
    except LaneError:
        return assignments.DEFAULT_CALLER


def view(target: str, who: str, start: Mapping[str, Any] | None = None, *, ask: bool = True) -> View:
    """`target`'s assignment as `who` sees it now. A lane's record is found from its start record (`start`, read when
    not given) with no multiplexer call when the start recorded the pane's identity; a bare pane's asks the provider
    (assignment.send_target; `ask` False: never, no record instead, as `status` reads every lane). No record (no pane
    instance, the provider cannot tell: its `error`): a target never sent to. A command forwarded here judges by this machine's
    record too, with the caller's cursor from its envelope (reread)."""
    if start is None and LANE_NAME.fullmatch(target):
        start = start_record(target)
    if not ask and not (start and start.get("server") and start.get("instance")):
        return View(target, who)
    try:
        with using(record_backend(start or None)):  # a lane's own multiplexer (its start record's), else the launcher's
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
    cursor: dict = {}
    if record and found.who != assignments.DEFAULT_CALLER:  # a forwarded caller's is its machine's, from its envelope
        cursor = (shipped_cursor(found.target, found.who, record.get("send_id")) if forwarded_here()
                  else assignments.read_cursor(found.directory, found.who, record.get("send_id")))
    return View(found.target, found.who, found.directory, found.where, record, cursor)


def sent_time(target: str, start: Mapping[str, Any] | None = None) -> float:
    """When the target was last sent to: its record's `sent`, 0 without one (no provider call)."""
    return view(target, assignments.DEFAULT_CALLER, start, ask=False).sent()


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


def commit(delivered: bool, *, announced: bool = False) -> None:
    """The staged outcomes were printed (`delivered`) or not: write each one's record and cursor (best effort: a busy
    lock or an unwritable file only means the next wait gives it again), then the usage log's row. Nothing is written
    for an outcome that was not delivered, except that a result a notification `announced` instead (a Codex wake's
    fallback: processes.wake) is recorded `announced`: still unread, so the caller's next wait returns it. A command
    another machine forwarded here printed it to that machine: the record is written here, the caller's cursor goes
    back in the trailer (keep_cursors writes it there)."""
    staged, ctx.DELIVERY = list(ctx.DELIVERY), []
    if not delivered:
        if announced and ctx.FORWARDED is None:
            for item in staged:
                with contextlib.suppress(StateLockBusy, OSError, LaneError, ValueError):
                    announce(item)
        return
    # A child process: a watch's local group (printed to its parent, which writes record and cursor: apply) or a command
    # forwarded from another machine (the record is written here, the cursor goes back to that machine: keep_cursors).
    if ctx.FORWARDED is not None:
        if forwarded_here():
            for item in staged:
                with contextlib.suppress(StateLockBusy, OSError, LaneError, ValueError):
                    write_record(item)
        if isinstance(ctx.FORWARD_RESULT, dict):
            ctx.FORWARD_RESULT["deliveries"] = [exported(item) for item in staged]
        return
    for item in staged:
        with contextlib.suppress(StateLockBusy, OSError, LaneError, ValueError):
            write(item)


def read(found: View, sha: str, line: str, file: Path) -> bool:
    """`lane result` printed this complete result: the record's `delivered` and the caller's cursor (laneguard and
    status count it read; this caller's next wait does not give it again), with its usage-log row. Best effort: a busy
    lock or an unwritable file only means it stays unread. Whether the record took it."""
    if not found.assigned:
        return False
    with contextlib.suppress(StateLockBusy, OSError, LaneError, ValueError):
        if write_record(Staged(found, "read", {"sha256": sha, "line": line, "file": str(file), "via": "result"})):
            advance(found, **cursor_fields("read", {"sha256": sha, "line": line}))
            return True
    return False


# What write() reads of a staged outcome's fields; a child sends only these to its parent.
WRITTEN = ("sha256", "line", "state", "checkpoints", "reported", "quota", "via", "file", "kinds")


def exported(item: Staged) -> dict:
    """A staged outcome as a child sends it back in its trailer (JSON), a watch's local child to its parent or a
    command forwarded here to the machine it came from: its target, caller, pane instance, send and send time, kind and
    the fields write() reads."""
    found = item.view
    fields = {key: item.fields[key] for key in WRITTEN if item.fields.get(key) is not None}
    if "reported" in fields:
        fields["reported"] = sorted(str(kind) for kind in fields["reported"])
    where = found.where
    return {"target": found.target, "who": found.who, "send_id": found.send_id, "sent": found.record_sent(),
            "where": None if where is None else {"provider": where.provider, "server": where.server,
                                                 "pane": where.pane, "instance": where.instance},
            "kind": item.kind, "fields": fields}


def apply(rows: object, *, announced: bool = False) -> None:
    """Write the outcomes a watch's local child delivered (exported), once this process printed them: each target's
    directory is found here again from its name or pane instance (never taken from the child), and write() checks the
    record still holds that instance, send and time. `announced`: this process's Codex wake fell back to a
    notification instead, so only a result's `announced` is kept (announce)."""
    for row in rows if isinstance(rows, list) else []:
        with contextlib.suppress(StateLockBusy, OSError, LaneError, ValueError, TypeError, KeyError):
            where = Instance(**row["where"])
            target, who = str(row["target"]), str(row["who"])
            lane = LANE_NAME.fullmatch(target) and start_record(target)
            directory = assignments.lane_meta(target) if lane else assignments.pane_meta(where)
            record = {"send_id": str(row["send_id"]), "sent": row["sent"]}
            fields = row["fields"] if isinstance(row["fields"], dict) else {}
            item = Staged(View(target, assignments.caller({}, who), directory, where, record), str(row["kind"]),
                          {key: fields[key] for key in WRITTEN if key in fields})
            if announced:
                announce(item)
            else:
                write(item)


def write(item: Staged) -> None:
    """A delivered outcome here: the target's record (write_record), then the caller's cursor."""
    if write_record(item):
        advance(item.view, **cursor_fields(item.kind, item.fields))


def cursor_fields(kind: str, fields: Mapping[str, Any]) -> dict[str, Any]:
    """What a delivered outcome of `kind` sets in its caller's cursor: the outcome, the result it gave, the checkpoint
    counts it consumed and the once-per-send outcomes reported."""
    cursor: dict[str, Any] = {"kind": kind}
    sha = fields.get("sha256")
    if kind in DELIVERS and sha:
        cursor.update(result=sha, line=fields.get("line"))
        if kind == "result":  # the lane's state then (a `read` leaves the one its result was told in)
            cursor["state"] = fields.get("state")
    if isinstance(fields.get("checkpoints"), dict):
        cursor["checkpoints"] = fields["checkpoints"]
    if fields.get("reported") is not None:
        cursor["reported"] = sorted(str(kind) for kind in fields["reported"])
    return cursor


def write_record(item: Staged) -> bool:
    """A delivered outcome's change to the target's record on this machine (`delivered`, `failure`) and its usage-log
    row; whether the record names a send it could be written for."""
    found, kind, fields = item.view, item.kind, item.fields
    if found.directory is None or found.where is None or found.send_id is None:
        return False
    change: dict[str, Any] = {}
    sha = fields.get("sha256")
    if kind in DELIVERS and sha:
        change["delivered"] = sha
    if kind == "failed":
        change["failure"] = {"line": fields.get("line"), "quota": fields.get("quota"), "via": fields.get("via"),
                             "at": time.time()}
    elif kind in FINAL_KINDS:
        change["failure"] = None
    if change:
        assignments.deliver(found.directory, found.where, found.send_id, change, sent=found.record_sent())
    latency = None
    if kind in DELIVERS and isinstance(fields.get("file"), str):
        with contextlib.suppress(OSError):
            latency = round(max(0.0, time.time() - os.stat(fields["file"]).st_mtime), 3)
    kinds = fields.get("kinds") if isinstance(fields.get("kinds"), list) else []
    harness = (start_record(found.target) or {}).get("kind") if LANE_NAME.fullmatch(found.target) else None
    usage.record("deliver", target=found.target, send_id=found.send_id, caller=found.who, outcome=kind,
                 backend=found.where.provider if found.where else None, kind=harness,
                 checkpoint_kind=str(kinds[0]) if kind == "checkpoint" and kinds else None,
                 result_sha256=sha if kind in DELIVERS else None, latency_s=latency)
    return True


def announce(item: Staged) -> None:
    """A staged result a notification told the user of, its caller not given it: the record's `announced`
    (assignments.announce: never `delivered`, never the caller's cursor; nothing when the record already holds that
    digest either way) and the usage log's row."""
    found, sha = item.view, item.fields.get("sha256")
    if item.kind != "result" or not sha or found.directory is None or found.where is None or found.send_id is None:
        return
    if assignments.announce(found.directory, found.where, found.send_id, str(sha), sent=found.record_sent()) is None:
        return
    harness = (start_record(found.target) or {}).get("kind") if LANE_NAME.fullmatch(found.target) else None
    usage.record("announce", target=found.target, send_id=found.send_id, caller=found.who, outcome="result",
                 backend=found.where.provider, kind=harness, result_sha256=sha)


def assignment_part(kept: Mapping[str, Any]) -> dict[str, Any]:
    """What a cursor of an earlier send keeps across an addendum (a later send of the same assignment): the result it
    was given, as `answered` (View.marker); its checkpoint counts and once-per-send outcomes were the earlier send's."""
    answered = kept.get("result") or kept.get("answered")
    return {"answered": answered} if isinstance(answered, str) and answered else {}


def merged(kept: dict[str, Any], fields: dict[str, Any]) -> dict[str, Any]:
    """A cursor's fields after a delivery: the checkpoint counts never move back (each keeps the larger: the
    checkpoint logs only grow), so a wait and a watch of one caller committing out of order never give a checkpoint
    twice. The once-per-send outcomes reported are the latest commit's, not a union: they shrink when the lane works
    again (engine.Tracker), and a union would keep an outcome told before that stretch from being told after it."""
    out = {**kept, **fields}
    old, new = kept.get("checkpoints"), fields.get("checkpoints")
    if isinstance(old, dict) and isinstance(new, dict):
        out["checkpoints"] = {**old, **new}
        for key, value in old.items():
            if isinstance(value, int) and isinstance(new.get(key), int):
                out["checkpoints"][key] = max(value, new[key])
    return out


def advance(found: View, **fields: Any) -> bool:
    """The caller's cursor after a delivery: `fields` merged into its cursor for the same send (one for an earlier
    send of the same assignment, before an addendum, keeps only the result it was given: assignment_part). Written only while the record still holds the pane instance, send and send time the wait
    judged (under the lock): a later send, an addendum or a new pane instance holding the ID meanwhile keeps its own
    cursor, never overwritten by this older wait. Never for the shared "default" caller. Whether it wrote."""
    if found.directory is None or found.where is None or found.send_id is None:
        return False
    if found.who == assignments.DEFAULT_CALLER:
        return False
    sent = found.record_sent()
    with records_locked(timeout=lock_timeout()):
        record = assignments.current(found.directory, found.where)
        if record is None or record.get("send_id") != found.send_id or record.get("sent") != sent:
            return False
        held = assignments.read_cursor(found.directory, found.who, found.send_id)
        kept = {key: value for key, value in held.items() if key not in ("caller", "send_id", "updated")}
        if kept.get("sent") != sent:
            kept = assignment_part(kept)
        assignments.write_cursor(found.directory, found.who, found.send_id, **{**merged(kept, fields), "sent": sent})
        return True


def keep_cursors(rows: object, who: str, lanes: list[str]) -> int:
    """The outcomes a command forwarded to another machine delivered (its trailer's `deliveries`), once this process
    printed them: `who`'s cursor of each of `lanes` there, written here beside its pointer (the record is that
    machine's). Only `who`'s rows (never the shared "default": it keeps none); a cursor here of a later send is never
    overwritten by an older wait's. How many it wrote."""
    if who == assignments.DEFAULT_CALLER:
        return 0
    written = 0
    for row in rows if isinstance(rows, list) else []:
        with contextlib.suppress(StateLockBusy, OSError, LaneError, ValueError, TypeError, KeyError):
            target, send_id, sent = str(row["target"]), row["send_id"], row["sent"]
            if (target not in lanes or row["who"] != who or not isinstance(send_id, str) or not send_id
                    or not isinstance(sent, (int, float)) or isinstance(sent, bool)):
                continue
            fields = row["fields"] if isinstance(row["fields"], dict) else {}
            cursor = cursor_fields(str(row["kind"]), {key: fields[key] for key in WRITTEN if key in fields})
            directory = assignments.lane_meta(target)
            with records_locked(timeout=lock_timeout()):
                held = mux_shared.read_json(assignments.cursor_path(directory, who)) or {}
                if (isinstance(held.get("sent"), (int, float)) and not isinstance(held["sent"], bool)
                        and held["sent"] > sent):
                    continue  # a later send's cursor, kept here by a later wait
                kept = {key: value for key, value in held.items() if key not in ("caller", "send_id", "updated")}
                if held.get("send_id") != send_id:
                    kept = {}
                elif kept.get("sent") != sent:  # an addendum since: the result it was given stays
                    kept = assignment_part(kept)
                assignments.write_cursor(directory, who, send_id, **{**merged(kept, cursor), "sent": sent})
                written += 1
    return written


def drop_stale_cursors(lane: str, send_id: str | None = None) -> None:
    """Every caller's cursor of a lane on another machine, kept here: a send there, whoever sent it, made them stale (a
    cursor is current only for the record's last send), so laneguard here never counts an earlier send's result as
    this one's. One for the assignment the record there holds now (`send_id`: the send was an addendum) keeps the
    result it was given (assignment_part, with no send time: no delivery of this send), so its caller's next wait
    there does not take that result for news. The pointer beside them stays; under the records lock, as keep_cursors
    writes them."""
    with contextlib.suppress(StateLockBusy, LaneError, OSError):
        directory = assignments.lane_meta(lane)
        with records_locked(timeout=lock_timeout()):
            kept = []
            if send_id is not None:
                for path in sorted(directory.glob(f"{assignments.CURSOR_PREFIX}*")):
                    held = mux_shared.read_json(path)
                    if isinstance(held, dict) and held.get("send_id") == send_id and isinstance(held.get("caller"), str):
                        kept.append((held["caller"], assignment_part(held)))
            assignments.drop_cursors(directory)
            for who, fields in kept:
                if fields:
                    assignments.write_cursor(directory, who, send_id, **fields)


def drop_kept_cursors(lane: str) -> None:
    """Every caller's cursor of a lane on another machine, kept here (keep_cursors): its pointer is gone. Under the
    records lock, as keep_cursors writes them: a wait finishing meanwhile never leaves a cursor behind a removal."""
    with contextlib.suppress(StateLockBusy, LaneError, OSError):
        directory = assignments.lane_meta(lane)
        with records_locked(timeout=lock_timeout()):
            assignments.drop_cursors(directory)
            for path in (directory, directory.parent):  # only once empty: nothing else of this machine's is removed
                path.rmdir()
