"""The assignment record store: what a target (a lane, or a bare pane) was last sent to do, and each caller's cursor.

One record per target on the target's machine, keyed by the provider, its server and the pane instance
(mux_provider.Provider.server_id and pane_instance: the pane ID plus the creation identity where the provider reuses
IDs), so a record left by a pane that is gone never speaks for the next pane given its ID (stale):

- a lane's: <state>/<lane>/.meta/assignment.json, in the lane's own directory;
- a bare pane's (a pane with no start record here): <state>/.pane/<provider>-<server hash>-<pane>/assignment.json.

Both are dot names: `lane put` cannot write one (config.PUT_NAME); prune never removes one (it removes only archives).
Beside the record, one cursor per caller (cursor-<caller>): the caller is the terminal it runs in (REX_BLOCK, or
HERDR_PANE_ID in a Herdr pane), else its --as NAME, else "default" (caller). A cursor belongs to one send: read for
another send, it is empty.

The record (RECORD_V): target, provider, server, pane, instance; send_id and result_path (the current assignment);
sent (when the last send's snapshot was written, before its submission) and submitted (what that submission showed:
kinds.Submitted, None until it returned); at_send (the result file as that send found it: {send_id, digest}, digest None
when there was no file; a RESULT: line whose file still has that digest is no result of that send, whoever waits:
an addendum keeps the result path, and the file may already end with the RESULT: line of the work before it);
checkpoints (the checkpoint baseline that send counted); announced and
delivered (the result digests a notice announced and a wait delivered); failure (the last failed outcome's detail, for
`lane reroute`; every send clears it, as does any later outcome); updated. A new assignment (rotate) clears both digests
and the failure and drops every cursor.

`lane send` writes the record for any target (assignment.Assigning: begin before the submission, then submitted, or
restore for a prompt that was definitely not sent); result-path allocation (assignment.new_result_file) reserves its
names in a lane's .meta/reserved. The wait engine reads it (delivery.py): the result path, the send's time and
baseline, and this caller's cursor; once a wait printed its outcome it writes `delivered` (deliver) and the caller's
cursor (advance). Each caller's armed wait keeps its pid marker beside them (wait_marker). The lane guard (guard.py)
reads it too: a fresh result whose digest is neither `announced` nor `delivered` is one nobody is waiting for, told to
the user once and written `announced` (announce, which decides and writes under the lock: a run racing another,
or a wait's delivery, stays silent); one that is not `delivered` is unread for its coordinator.
"""
from __future__ import annotations

import contextlib
import hashlib
import json
import os
import re
import secrets
import time
from collections.abc import Callable, Mapping
from dataclasses import dataclass
from pathlib import Path
from typing import Any, Protocol

import mux_shared
from mux_shared import read_json

from .config import LANE_NAME
from .errors import LaneError
from .state import digest, lane_dir, lock_timeout, records_locked, state_dir

RECORD_V = 1
RECORD = "assignment.json"
META = ".meta"  # a lane's metadata directory, in its lane directory
RESERVED = "reserved"  # a lane's reserved result file names, in its metadata directory
PANES = ".pane"  # the bare panes' metadata directories, in the state directory
CURSOR_PREFIX = "cursor-"
DEFAULT_CALLER = "default"
CALLER = re.compile(r"[A-Za-z0-9][A-Za-z0-9:_.-]{0,127}")  # a caller's name as a cursor file keeps it
SERVER_HASH_LEN = 12  # hex digits of the server's hash in a bare pane's directory name
WAIT_PREFIX = "wait-"  # a caller's armed wait: wait-<caller>.pid
WATCH_PREFIX = "watch-"  # a caller's armed watch: watch-<caller>.pid
FIELDS = frozenset({"v", "target", "provider", "server", "pane", "instance", "send_id", "result_path", "sent",
                    "submitted", "at_send", "checkpoints", "announced", "delivered", "failure", "updated"})
# Fields an older engine wrote, dropped on the record's next write: prior_result (the result file a send named and its
# digest then, the freshness marker retired with --until-file in #234 B9).
RETIRED_FIELDS = frozenset({"prior_result"})


class Identifies(Protocol):
    """What the store asks of a provider (mux_provider.Provider's identity members)."""

    name: str

    def server_id(self) -> str: ...

    def pane_instance(self, pane: str) -> str | None: ...


@dataclass(frozen=True)
class Instance:
    """One pane for its whole life: its provider, server, pane ID and instance (Provider.pane_instance)."""

    provider: str
    server: str
    pane: str
    instance: str

    def matches(self, record: Mapping[str, Any]) -> bool:
        """Whether `record` was written for this pane: the same provider, server and instance. The pane ID may
        differ (a Herdr pane herdr-layout moved keeps its instance under a new ID)."""
        return (record.get("provider"), record.get("server"), record.get("instance")) == (
            self.provider, self.server, self.instance)


def instance_of(provider: Identifies, pane: str) -> Instance | None:
    """The pane holding the ID `pane` now (None once it is gone); the provider's error when it cannot tell."""
    instance = provider.pane_instance(pane)
    return None if instance is None else Instance(provider.name, provider.server_id(), pane, instance)


# Where records live ------------------------------------------------------------------------------------------------

def safe_name(text: str) -> str:
    """`text` as one path component: what is not [A-Za-z0-9_.-] becomes `_` (`block:01ab` -> `block_01ab`)."""
    return re.sub(r"[^A-Za-z0-9_.-]", "_", text)


def lane_meta(lane: str) -> Path:
    """A lane's metadata directory: <state>/<lane>/.meta."""
    if not LANE_NAME.fullmatch(lane):
        raise LaneError(f"{lane!r} is no lane name")
    return lane_dir(lane) / META


def reserved_dir(lane: str) -> Path:
    """Where a lane's allocated result file names are reserved (assignment.new_result_file): <state>/<lane>/.meta/
    reserved, one empty file per name, so the result file itself stays missing until the lane writes it."""
    return lane_meta(lane) / RESERVED


def pane_meta(where: Instance) -> Path:
    """A bare pane's metadata directory: <state>/.pane/<provider>-<server hash>-<pane>. Its instance is in the record,
    not the name, so the pane that next holds the ID finds the record and judges it stale."""
    server = hashlib.sha256(where.server.encode()).hexdigest()[:SERVER_HASH_LEN]
    return state_dir() / PANES / f"{safe_name(where.provider)}-{server}-{safe_name(where.pane)}"


# The record --------------------------------------------------------------------------------------------------------

def read(directory: Path) -> dict | None:
    """The record in `directory` as written (None: none, unreadable, or not one this version writes)."""
    record = read_json(directory / RECORD)
    return record if record is not None and record.get("v") == RECORD_V else None


def stale(record: Mapping[str, Any], where: Instance) -> bool:
    """Whether `record` belongs to another pane than `where` (another provider, server or instance)."""
    return not where.matches(record)


def current(directory: Path, where: Instance) -> dict | None:
    """The record in `directory` when it is `where`'s; None when there is none or it is stale."""
    record = read(directory)
    return record if record is not None and not stale(record, where) else None


def write(directory: Path, record: Mapping[str, Any]) -> dict:
    """Write `record` (its known fields only, stamped with the version and the time) atomically, readable by this user
    only: what it wrote."""
    unknown = set(record) - FIELDS - RETIRED_FIELDS
    if unknown:
        raise ValueError(f"unknown assignment record fields: {sorted(unknown)}")
    data = {**{key: value for key, value in record.items() if key not in RETIRED_FIELDS}, "v": RECORD_V,
            "updated": time.time()}
    directory.mkdir(parents=True, exist_ok=True)
    mux_shared.write_private(directory / RECORD, json.dumps(data, sort_keys=True))
    return data


def update(directory: Path, where: Instance, change: Callable[[dict], None], target: str | None = None) -> dict:
    """Read, change and write `where`'s record under the state directory's lock (one read-modify-write); a stale or
    missing record starts empty, keyed to `where`, for `target` (a lane name; default the pane ID)."""
    with records_locked(timeout=lock_timeout()):
        record = current(directory, where) or blank(where, target)
        change(record)
        return write(directory, {**record, **keyed(where)})


def keyed(where: Instance) -> dict[str, str]:
    return {"provider": where.provider, "server": where.server, "pane": where.pane, "instance": where.instance}


def blank(where: Instance, target: str | None = None) -> dict:
    """A record with no assignment yet."""
    return {"target": target or where.pane, **keyed(where), "send_id": None, "result_path": None, "sent": None,
            "submitted": None, "at_send": None, "checkpoints": None, "announced": None, "delivered": None,
            "failure": None}


def new_send_id() -> str:
    """A send's ID: the time it was made and a random tail (sorts by time; never reused)."""
    return f"{time.strftime('%Y%m%dT%H%M%S', time.gmtime())}-{secrets.token_hex(6)}"


def rotate(directory: Path, where: Instance, target: str, result_path: str | None,
           send_id: str | None = None) -> dict:
    """A new assignment for `target` (a lane name or the pane ID): a new send_id and result path, both digests and
    the failure cleared, every caller's cursor dropped. The written record."""
    with records_locked(timeout=lock_timeout()):
        record = {**blank(where, target), "send_id": send_id or new_send_id(), "result_path": result_path}
        drop_cursors(directory)
        return write(directory, record)


# A send's snapshot ---------------------------------------------------------------------------------------------------

def begin(directory: Path, where: Instance, target: str, *, rotating: bool,
          result_path: str | None, checkpoints: Mapping[str, Any] | None = None,
          sent: float | None = None) -> tuple[dict | None, dict]:
    """A send's snapshot, written before its submission (one read-modify-write under the lock): a new assignment when
    `rotating` or when `where` has none yet (a new send_id and `result_path`, both digests cleared), else the current
    one kept as it is; either way `sent` is now (or the send's own time, `sent`), `submitted` None, `checkpoints` this
    send's baseline, the failure cleared (a send is a new outcome to wait for), and `at_send` the result file's digest
    now (read under the lock, before the submission: what the file holds is no result of this send; at_send_digest).
    The cursors are left: a new send's are dropped once its prompt went in (submitted), so a prompt that was never sent
    (restore) keeps them. (the current record before it, or None; the snapshot written)."""
    with records_locked(timeout=lock_timeout()):
        prior = current(directory, where)
        if rotating or prior is None:
            record = {**blank(where, target), "send_id": new_send_id(), "result_path": result_path}
        else:
            record = {**prior, **keyed(where)}
        path = record.get("result_path")
        record.update(sent=time.time() if sent is None else sent, submitted=None, failure=None,
                      checkpoints=dict(checkpoints) if checkpoints else None,
                      at_send={"send_id": record["send_id"],
                               "digest": digest(Path(path)) if isinstance(path, str) and path else None})
        return prior, write(directory, record)


def at_send_digest(record: Mapping[str, Any] | None) -> str | None:
    """The result file's digest as the record's last send found it (`at_send`, for the send it holds), None when that
    send found no file or the record keeps none (an older engine's)."""
    at = (record or {}).get("at_send")
    if not isinstance(at, dict) or at.get("send_id") != (record or {}).get("send_id"):
        return None
    found = at.get("digest")
    return found if isinstance(found, str) and found else None


def ours(record: Mapping[str, Any] | None, snapshot: Mapping[str, Any]) -> bool:
    """Whether `record` is still `snapshot` (no later send wrote its own since)."""
    return record is not None and (record.get("send_id"), record.get("sent")) == (snapshot.get("send_id"),
                                                                                  snapshot.get("sent"))


def submitted(directory: Path, where: Instance, snapshot: Mapping[str, Any], shown: str | None, *,
              rotated: bool) -> dict | None:
    """The submission of `snapshot`'s prompt returned with no failure (`shown`: kinds.Submitted's value, `unconfirmed`
    when nothing showed): note it in the record, and for a new assignment drop every cursor of an earlier send. The
    record written; None when a later send replaced the snapshot meanwhile (then only the cursors are judged: those of
    the send the record holds now are kept, never dropped as this one's earlier ones). A record of another pane
    instance there (the pane ID given to a new pane meanwhile: a bare pane's directory is the ID's) is that pane's, and
    so are its cursors: none is dropped."""
    with records_locked(timeout=lock_timeout()):
        record = current(directory, where)
        written = write(directory, {**record, "submitted": shown}) if record and ours(record, snapshot) else None
        if rotated and (record is not None or read(directory) is None):
            drop_cursors(directory, keep=(record or snapshot).get("send_id"))
        return written


def restore(directory: Path, where: Instance, prior: Mapping[str, Any] | None, snapshot: Mapping[str, Any]) -> bool:
    """`snapshot`'s prompt was definitely not sent (the submission failed before any input): put the record back as it
    was before it (`prior`; none: the record is removed). Whether it did: a later send's snapshot stays."""
    with records_locked(timeout=lock_timeout()):
        if not ours(current(directory, where), snapshot):
            return False
        if prior is None:
            (directory / RECORD).unlink(missing_ok=True)
        else:
            write(directory, prior)
        return True


# Cursors -----------------------------------------------------------------------------------------------------------

def caller(env: Mapping[str, str] | None = None, as_name: str | None = None) -> str:
    """Who reads a target's outcomes: the terminal it runs in (REX_BLOCK, unless it is a Herdr pane nested in a Rex
    terminal: HERDR_PANE_ID), else `as_name` (--as NAME), else "default". LaneError for a name a cursor cannot keep,
    an empty --as included (only None means no --as)."""
    env = os.environ if env is None else env
    rex, herdr = env.get("REX_BLOCK") or "", env.get("HERDR_PANE_ID") or ""
    terminal = herdr if env.get("HERDR_ENV") == "1" and herdr else rex or herdr
    found = terminal or (DEFAULT_CALLER if as_name is None else as_name)
    if not CALLER.fullmatch(found):
        raise LaneError(f"caller {found!r} must match {CALLER.pattern}")
    return found


def cursor_path(directory: Path, who: str) -> Path:
    if not CALLER.fullmatch(who):
        raise LaneError(f"caller {who!r} must match {CALLER.pattern}")
    return directory / f"{CURSOR_PREFIX}{who}"


def read_cursor(directory: Path, who: str, send_id: str | None) -> dict:
    """`who`'s cursor for the send `send_id`; {} when it has none, or one for another send."""
    data = read_json(cursor_path(directory, who))
    return data if data is not None and send_id is not None and data.get("send_id") == send_id else {}


def write_cursor(directory: Path, who: str, send_id: str, **fields: Any) -> dict:
    """Set `who`'s cursor for the send `send_id` to `fields` (atomic, this user only): what it wrote."""
    data = {**fields, "caller": who, "send_id": send_id, "updated": time.time()}
    directory.mkdir(parents=True, exist_ok=True)
    mux_shared.write_private(cursor_path(directory, who), json.dumps(data, sort_keys=True))
    return data


def drop_cursors(directory: Path, keep: str | None = None) -> int:
    """Remove every caller's cursor in `directory` (but those for the send `keep`): how many."""
    dropped, found = 0, []
    with contextlib.suppress(OSError):
        found = list(directory.glob(f"{CURSOR_PREFIX}*"))
    for path in found:
        if keep is not None and (read_json(path) or {}).get("send_id") == keep:
            continue
        with contextlib.suppress(OSError):
            path.unlink()
            dropped += 1
    return dropped


# The outcome a wait delivered ----------------------------------------------------------------------------------------

def deliver(directory: Path, where: Instance, send_id: str, change: Mapping[str, Any],
            sent: float | None = None) -> dict | None:
    """Apply `change` (delivered, failure) to `where`'s record when it still holds the send `send_id` (and, given,
    the send time `sent`: an addendum since is a later send, whose failure is not this one's): the record written,
    else None (a later send's record, or another pane instance's, is never touched). Written once the outcome was
    printed."""
    unknown = set(change) - {"delivered", "failure"}
    if unknown:
        raise ValueError(f"a delivery changes only delivered and failure, not {sorted(unknown)}")
    with records_locked(timeout=lock_timeout()):
        record = current(directory, where)
        if record is None or record.get("send_id") != send_id or (sent is not None and record.get("sent") != sent):
            return None
        return write(directory, {**record, **change})


def announce(directory: Path, where: Instance, send_id: str, digest: str, sent: float | None = None) -> dict | None:
    """Claim the notice that tells the user about the result `digest` of the send `send_id` (the lane guard's "a
    result nobody is waiting for"), deciding and writing under the records' lock in one step: keep it as `announced`
    while the record still holds that send (and, given, the send time `sent`) and neither digest holds it yet, never
    as `delivered`: the coordinator was told nothing, so its next wait still returns it. The record written, so the
    caller notifies; else None, and it stays silent: a later send's record, or another pane instance's, is never
    touched, a result a wait delivered meanwhile is no news, and one another run already announced is told once."""
    with records_locked(timeout=lock_timeout()):
        record = current(directory, where)
        if record is None or record.get("send_id") != send_id or (sent is not None and record.get("sent") != sent):
            return None
        if digest in (record.get("announced"), record.get("delivered")):
            return None
        return write(directory, {**record, "announced": digest})


# Armed waits -------------------------------------------------------------------------------------------------------

def wait_marker(directory: Path, who: str) -> Path:
    """Where `who`'s armed wait on this target keeps its pid: wait-<caller>.pid beside the record. One per caller: a
    new wait of the same caller replaces it (exit 5), another caller's leaves it running."""
    if not CALLER.fullmatch(who):
        raise LaneError(f"caller {who!r} must match {CALLER.pattern}")
    return directory / f"{WAIT_PREFIX}{who}.pid"


def wait_markers(directory: Path, prefix: str = WAIT_PREFIX) -> list[Path]:
    """Every caller's wait marker in `directory` (`prefix` WATCH_PREFIX: watch markers); stale ones included:
    processes.running_wait and running_watch judge them."""
    with contextlib.suppress(OSError):
        return sorted(directory.glob(f"{prefix}*.pid"))
    return []


def watch_marker(directory: Path, who: str) -> Path:
    """Where `who`'s armed `lane watch` keeps its pid for a lane it watches: watch-<caller>.pid in the lane's metadata
    directory. One per caller: another caller's watch keeps its own, and its own covering replacement only replaces
    it."""
    if not CALLER.fullmatch(who):
        raise LaneError(f"caller {who!r} must match {CALLER.pattern}")
    return directory / f"{WATCH_PREFIX}{who}.pid"
