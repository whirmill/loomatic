"""The lane's delivery record and its event log, on the coordinator's machine.

<lane>.sent is the one delivery record. As before it keeps the send marker the lane's machine judges a
result by (time, file, sha256), the checkpoint cursor (checkpoints: counts of the lane machine's
checkpoints already told) and the once-per-send outcomes already told (reported). Since v2 it also keeps
this send's event (send), the coordinator pane that sent it (by), the result told for this send
(delivered: its event, the wait or watch, pid, digest and RESULT: line) and the last outcome told (last).
A new send replaces the whole record, so `delivered` and `last` are always about the current send.
Readers that predate v2 ignore the new keys; their read-modify-writes keep them.

Delivered is not handled: a wait or watch printing a result sets `delivered` (with `ack`: it
awaits an acknowledgement); the coordinator acknowledges it with `result` (it read it), `close`, a new
`send` (or the removed `ack`, #138), which set `acked` (the delivered event and digest it covers) and log an `ack` event. A
`delivered` without `ack` predates acknowledgements and reads as acknowledged, so an upgrade blocks no
coordinator. `watch` and `wait` refuse to arm over an unacknowledged result (acks.refusal).

<lane>.events is the append-only history: one JSON object per line, numbered (seq) under the state
directory's lock. Written only by the lane process that tells the coordinator something (start,
send, wait, watch, result, close), never by the lane's machine. It keeps RESULT: lines, capped
checkpoint texts, digests, pids, panes and times: never a result body, brief or prompt.

A wait or watch stages what it tells (ctx.TOLD) and writes it once the coordinator has it (flush): a
foreground wait after printing its outcome, a detached one after the Codex wake was queued. An outcome
that never reached the coordinator is logged as not delivered and stays owed.

`flush()` acquires the state lock once for the whole staged batch with a shared bounded deadline
(FLUSH_LOCK_TIMEOUT_S, ~10 s). If the lock stays busy past that deadline, it writes a mode-0600 payload
to `<state_dir>/.claims/flush-<unique>.json` (`v: 1`, `by`, ordered `entries`) and spawns a detached
flusher (`start_new_session=True`, DEVNULL stdio, `close_fds=True`) so the caller exits promptly and its
stdout pipe reaches EOF while the flusher finishes independently (capped at FLUSHER_TIMEOUT_S).
"""
from __future__ import annotations

import contextlib
import json
import os
import re
import secrets
import signal
import stat
import subprocess
import sys
import tempfile
import time
from pathlib import Path
from typing import Any, assert_never

import mux_shared

from . import ctx
from .config import FLUSH_LOCK_TIMEOUT_S, FLUSH_SWEEP_AGE_S, FLUSHER_TIMEOUT_S
from .errors import StateLockBusy
from .kinds import Delivery
from .state import lock_timeout, records_locked, sent_marker, state_dir, state_path, try_locked, write_json

RECORD_VERSION = 2
FLUSH_PAYLOAD_VERSION = 1
FLUSH_PREFIX = "flush-"
FLUSH_SUFFIX = ".json"
TEXT_MAX = 1500  # checkpoint texts in one event (as checkpoint_text)
DETAIL_MAX = 300  # a RESULT: line, a harness error line, a screen line, a failure
TAIL_BYTES = 65_536  # the end of the log read for its last seq (an event is at most a few KiB)
EVENTS = ("start", "send", "send-failed", "armed", "result", "checkpoint", "blocked", "gone", "failed", "settled",
          "quiet", "job", "ended", "read", "ack", "close", "admission",
          "guard", "take-over")  # these two: written before #159 retired lane ownership; still read
_UNSET = object()
_STOP_SIGNALS = (signal.SIGTERM, signal.SIGINT, signal.SIGHUP)
FLUSHER_CHILD = (
    "import signal, sys; from pathlib import Path; "
    "signal.pthread_sigmask(signal.SIG_UNBLOCK, {signal.SIGTERM, signal.SIGINT, signal.SIGHUP}); "
    "sys.path.insert(0, sys.argv[1]); "
    "from mux_lane.ledger import run_flusher; "
    "sys.exit(run_flusher(Path(sys.argv[2])))"
)


def flush_timeout() -> float:
    """Shared bounded wait (seconds) for a post-outcome flush batch (LANE_FLUSH_TIMEOUT_S, else the state lock's
    config.LOCK_TIMEOUT_S, 10)."""
    raw = mux_shared.lane_env("FLUSH_TIMEOUT_S")
    return float(raw) if raw else mux_shared.constant("mux_lane.config.LOCK_TIMEOUT_S", FLUSH_LOCK_TIMEOUT_S)


def flusher_timeout() -> float:
    """Capped wait (seconds) for a detached flusher child (LANE_FLUSHER_TIMEOUT_S, default 120)."""
    raw = mux_shared.lane_env("FLUSHER_TIMEOUT_S")
    return float(raw) if raw else FLUSHER_TIMEOUT_S


def claims_dir() -> Path:
    return state_dir() / ".claims"


def _flush_caller() -> str:
    words = [ctx.TOOL or (Path(sys.argv[0]).name if sys.argv and sys.argv[0] else "lane")]
    if len(sys.argv) > 1 and re.fullmatch(r"[a-z][a-z-]{0,31}", sys.argv[1]):
        words.append(sys.argv[1])
    return " ".join(words)


def _log_flush(base_dir: Path, message: str) -> None:
    """Append one line to <state_dir>/.claims/flush.log (mode 0600); never creates a gone state_dir."""
    if not base_dir.is_dir():
        return
    with contextlib.suppress(OSError):
        claims = base_dir / ".claims"
        claims.mkdir(parents=True, exist_ok=True)
        fd = os.open(claims / "flush.log", os.O_WRONLY | os.O_APPEND | os.O_CREAT, 0o600)
        try:
            os.write(fd, f"{time.strftime('%Y-%m-%d %H:%M:%S')} {message}\n".encode("utf-8"))
        finally:
            os.close(fd)


def _json_value(value: object) -> Any:
    if isinstance(value, Path):
        return str(value)
    if isinstance(value, (set, frozenset)):
        return sorted(_json_value(item) for item in value)
    if isinstance(value, dict):
        return {str(key): _json_value(item) for key, item in value.items()}
    if isinstance(value, (list, tuple)):
        return [_json_value(item) for item in value]
    return value


def events_path(lane: str) -> Path:
    return state_path(lane, ".events")


def coordinator_pane() -> str | None:
    """The pane this lane process runs for (the coordinator's, inherited by its waits): the launcher's own
    multiplexer's pane variable first, else the other one's (a Rex coordinator running `lane` on Herdr, or a Herdr
    coordinator running `lane` on Rex), as a lane's coordinator may sit on either multiplexer."""
    from .forwarded import forwarded
    if (envelope := forwarded()) is not None:  # a command forwarded here: the coordinator its envelope names
        return envelope.coordinator
    names = ("HERDR_PANE_ID", "REX_BLOCK") if ctx.LAUNCHER_BACKEND == "herdr" else ("REX_BLOCK", "HERDR_PANE_ID")
    return next((os.environ[name] for name in names if os.environ.get(name)), None)


def last_seq(path: Path) -> int:
    """The seq of the log's last readable event, 0 for none."""
    try:
        with path.open("rb") as handle:
            handle.seek(0, os.SEEK_END)
            handle.seek(max(0, handle.tell() - TAIL_BYTES))
            chunk = handle.read()
    except OSError:
        return 0
    for raw in reversed(chunk.splitlines()):
        with contextlib.suppress(ValueError, UnicodeDecodeError):
            entry = json.loads(raw)
            if isinstance(entry, dict) and isinstance(entry.get("seq"), int):
                return entry["seq"]
    return 0


def capped(value: object, bound: int = DETAIL_MAX) -> object:
    """Strings flattened to one line and capped; lists of strings likewise; anything else as it is."""
    if isinstance(value, str):
        flat = " ".join(value.split())
        return flat if len(flat) <= bound else flat[:bound - 1] + "…"
    if isinstance(value, list) and all(isinstance(item, str) for item in value):
        texts, left = [], TEXT_MAX
        for item in value:
            if left <= 0:
                break
            texts.append(capped(item, min(500, left)))
            left -= len(texts[-1])
        return texts
    return value


def _write_event_locked(lane: str, ev: str, fields: dict[str, object]) -> int:
    path = events_path(lane)
    seq = last_seq(path) + 1
    entry = {"seq": seq, "t": round(time.time(), 3), "ev": ev,
             **{key: capped(value) for key, value in fields.items() if value is not None}}
    path.parent.mkdir(parents=True, exist_ok=True)
    with path.open("a", encoding="utf-8") as handle:
        handle.write(json.dumps(entry, ensure_ascii=False) + "\n")
    return seq


def append(lane: str, ev: str, *, timeout: float | None = None, best_effort: bool = False, **fields: object) -> int:
    """Append one event to the lane's log; its seq, 0 when it could not be written (never an error).

    When best_effort=True, uses try_locked() so pre-outcome events never block on a busy lock."""
    with contextlib.suppress(OSError, StateLockBusy):
        if best_effort:
            with try_locked() as locked:
                if not locked:
                    return 0
                return _write_event_locked(lane, ev, fields)
        with records_locked(timeout=timeout):
            return _write_event_locked(lane, ev, fields)
    return 0


def told(lane: str, kind: str, send_time: float, *, via: str, pid: int | None = None,
         reported: set[str] | list[str] | None = None, checkpoints: dict | None = None,
         delivered: dict | None = None, only_undelivered: bool = False, by: object = _UNSET,
         **fields: Any) -> int:
    """The coordinator was told `kind` about the lane's send at `send_time`: one event, and in the same
    lock the record's changes (reported outcomes, checkpoint cursor, delivered result, last). A record a
    newer send replaced is left as it is (the event says stale). `only_undelivered`: set `delivered` only
    when no result was told for this send yet (`result` read by the coordinator itself)."""
    who = coordinator_pane() if by is _UNSET else by
    with contextlib.suppress(OSError), records_locked():
        marker = sent_marker(lane)
        same = float(marker.get("time") or 0) == float(send_time or 0)
        seq = append(lane, kind, via=via, pid=pid, by=who,
                     send=marker.get("send") if same else None, stale=None if same else True, **fields)
        if not same or not seq:
            return seq
        if reported is not None:
            marker.pop("idle_reported", None)
            marker["reported"] = sorted(str(item) for item in reported)
        if checkpoints:
            marker["checkpoints"] = checkpoints
        if delivered is not None and not (only_undelivered and marker.get("delivered")):
            # `file` stays whole: `result` reads it when the lane has no start record (a bare agent).
            marker["delivered"] = {"event": seq, "via": via, "pid": pid, "ack": True,
                                   **{key: value if key == "file" else capped(value)
                                      for key, value in delivered.items() if value is not None}}
        marker["last"] = {"event": seq, "kind": kind, "via": via, "t": round(time.time(), 3)}
        write_json(state_path(lane, ".sent"), marker)
        return seq
    return 0


def tell(lane: str, kind: str, send_time: float, **options: Any) -> dict | None:
    """told() now, or once the coordinator has the outcome when this wait or watch stages (ctx.TOLD). Staged:
    the event's fields, which the caller may still complete before the flush (a watch's `held_s`); else None."""
    options.setdefault("by", coordinator_pane())
    if ctx.TOLD is None:
        told(lane, kind, send_time, **options)
        return None
    ctx.TOLD.append(("told", lane, kind, send_time, options))
    return options


def note(lane: str, ev: str, **fields: Any) -> None:
    """An event that tells nothing (ended, close): appended now, or in order at the flush when staging."""
    fields.setdefault("by", coordinator_pane())
    if ctx.TOLD is None:
        append(lane, ev, **fields)
    else:
        ctx.TOLD.append(("event", lane, ev, 0.0, fields))


def delivery(marker: dict) -> Delivery:
    """Where this send's result stands with the coordinator. A delivery without `ack` predates
    acknowledgements: acknowledged. `acked` covers the delivered event, or any delivery of the same digest (a
    result the coordinator read before a watch told it)."""
    delivered = marker.get("delivered")
    if not isinstance(delivered, dict) or not delivered:
        return Delivery.NONE
    if not delivered.get("ack"):
        return Delivery.PREDATES_ACK
    acked = marker.get("acked")
    if isinstance(acked, dict) and (acked.get("event") == delivered.get("event")
                                    or (delivered.get("sha256") and acked.get("sha256") == delivered.get("sha256"))):
        return Delivery.ACKED
    return Delivery.UNACKED


def unacked(marker: dict) -> dict | None:
    """This send's delivered result while the coordinator has not acknowledged it (its `delivered`), else None."""
    state = delivery(marker)
    match state:
        case Delivery.UNACKED:
            return marker["delivered"]
        case Delivery.NONE | Delivery.PREDATES_ACK | Delivery.ACKED:
            return None
        case _:
            assert_never(state)


def acknowledge(lane: str, *, via: str, sha256: str | None = None, strict: bool = False) -> dict | None:
    """The coordinator has this send's result (`via`: result, close or send; `via: "ack"` appears only in records written before #138): `acked` in the record and
    an `ack` event, in one lock. Returns the delivery it acknowledged, None when none was owed. `sha256`: the
    digest the coordinator read, when it differs from the delivered one (a later delivery of it is covered;
    read after an acknowledged delivery, it replaces the acknowledged digest: the rewrite is read too).

    The lock wait is bounded (lock_timeout). `strict`: a busy lock or an unwritable record raises
    (StateLockBusy, OSError) instead of reading as nothing owed. While this process stages what it tells
    (a wait closing its lane with --close-on-done), the acknowledgement is staged too, after the outcome."""
    if ctx.TOLD is not None:
        ctx.TOLD.append(("ack", lane, via, 0.0, {"sha256": sha256}))
    try:
        with records_locked(timeout=lock_timeout()):
            marker = sent_marker(lane)
            owed = unacked(marker)
            if owed is None:
                delivered, acked = marker.get("delivered"), marker.get("acked")
                if (sha256 and isinstance(delivered, dict) and delivered.get("ack") and isinstance(acked, dict)
                        and sha256 not in (delivered.get("sha256"), acked.get("sha256"))):
                    marker["acked"] = {**acked, "sha256": sha256, "t": round(time.time(), 3)}
                    write_json(state_path(lane, ".sent"), marker)
                return None
            seq = append(lane, "ack", via=via, pid=os.getpid(), by=coordinator_pane(), send=marker.get("send"),
                         line=owed.get("line"), of=owed.get("event"))
            marker["acked"] = {"event": owed.get("event"), "sha256": sha256 or owed.get("sha256"), "via": via,
                               "seq": seq or None, "t": round(time.time(), 3)}
            write_json(state_path(lane, ".sent"), marker)
            return owed
    except (OSError, StateLockBusy):
        if strict:
            raise
    return None


def closed_lane(lane: str) -> bool:
    """The lane's event log (its tail) holds a `close` since its last `start`, or its delivery was acknowledged
    by a close: what <lane>.sent still says is a closed lane's history, not a result a new wait on that name
    is held to. Fails open: an agent reusing a closed lane's name without `start` is not held either."""
    marker = sent_marker(lane)
    delivered = found if isinstance(found := marker.get("delivered"), dict) else {}
    acked = found if isinstance(found := marker.get("acked"), dict) else {}
    if acked.get("via") == "close" and acked.get("event") == delivered.get("event"):
        return True
    try:
        with events_path(lane).open("rb") as handle:
            handle.seek(0, os.SEEK_END)
            handle.seek(max(0, handle.tell() - TAIL_BYTES))
            chunk = handle.read()
    except OSError:
        return False
    for raw in reversed(chunk.splitlines()):
        with contextlib.suppress(ValueError, UnicodeDecodeError):
            entry = json.loads(raw)
            if isinstance(entry, dict) and entry.get("ev") in ("close", "start"):
                return entry["ev"] == "close"
    return False


def stage() -> None:
    """From here on, this process stages what it tells until flush()."""
    ctx.TOLD = []
    ctx.SEEN = []


def _serialize_entry(entry: tuple, delivered: bool) -> dict:
    what, lane, ev, send_time, options = entry
    if what == "ack":  # ev is its via; applied after the outcome before it, a no-op when nothing is owed
        return {"what": "ack", "lane": lane, "ev": ev, "fields": _json_value(dict(options))}
    if what == "event":
        return {"what": "event", "lane": lane, "ev": ev, "fields": _json_value(dict(options))}
    if delivered:
        return {"what": "told", "lane": lane, "ev": ev, "send_time": float(send_time or 0),
                "options": _json_value(dict(options))}
    return {"what": "event", "lane": lane, "ev": "ended",
            "fields": _json_value({"reason": "not_delivered", "kind": ev, "via": options.get("via"),
                                   "pid": options.get("pid"),
                                   "by": options["by"] if "by" in options else coordinator_pane()})}


def _apply_entries_locked(entries: list[dict]) -> None:
    """Apply serialized flush entries in order. Caller must hold records_locked()."""
    for item in entries:
        if not isinstance(item, dict):
            continue
        what, lane, ev = item.get("what"), item.get("lane"), item.get("ev")
        if not isinstance(lane, str) or not lane or not isinstance(ev, str) or not ev:
            continue
        if what == "event":
            fields = item.get("fields")
            if isinstance(fields, dict):
                append(lane, ev, **fields)
        elif what == "ack":
            fields = found if isinstance(found := item.get("fields"), dict) else {}
            sha = fields.get("sha256")
            acknowledge(lane, via=ev, sha256=sha if isinstance(sha, str) else None)
        elif what == "told":
            options = item.get("options")
            if isinstance(options, dict):
                opts = dict(options)
                via = str(opts.pop("via", "wait") or "wait")
                send_time = float(item.get("send_time") or 0)
                told(lane, ev, send_time, via=via, **opts)


def _write_flush_payload(payload: dict) -> Path | None:
    """Write a mode-0600 flush payload atomically into <state_dir>/.claims/flush-<unique>.json."""
    directory = claims_dir()
    try:
        directory.mkdir(parents=True, exist_ok=True)
        name = f"{FLUSH_PREFIX}{time.time_ns()}-{os.getpid()}-{secrets.token_hex(4)}{FLUSH_SUFFIX}"
        target = directory / name
        fd, scratch = tempfile.mkstemp(dir=directory, prefix=f".{name}.", suffix=".tmp")
        try:
            with os.fdopen(fd, "wb") as handle:
                handle.write(json.dumps(payload, ensure_ascii=False).encode("utf-8"))
                handle.flush()
                os.fsync(handle.fileno())
                os.fchmod(handle.fileno(), 0o600)
            os.replace(scratch, target)
        except BaseException:
            with contextlib.suppress(OSError):
                os.unlink(scratch)
            raise
        return target
    except OSError:
        return None


def _spawn_detached_flusher(payload_path: Path) -> bool:
    """Start an independent detached flusher process (own session, DEVNULL stdio, close_fds).

    Uses `/bin/sh -c '"$@" &'`, matching autoprune.trigger(), so the flusher is reparented at once
    (no zombie in a long-lived caller, no inherited stdio descriptors, and immune to killpg on the
    parent's process group)."""
    try:
        lib = Path(__file__).resolve().parents[1]  # mux/lib or ~/.local/lib/mux: mux_lane, mux_shared
        shell = subprocess.Popen(
            ["/bin/sh", "-c", '"$@" &', "sh", sys.executable, "-I", "-B", "-c", FLUSHER_CHILD, str(lib),
             str(payload_path)],
            cwd="/", close_fds=True, start_new_session=True,
            stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
        )
        shell.wait(timeout=10)
        return shell.returncode == 0
    except (OSError, ValueError, subprocess.SubprocessError):
        return False


def flush(delivered: bool, *, timeout: float | None = None, by: str | None = None,
          detach_on_busy: bool = True) -> bool:
    """Write what this wait or watch staged in one batched lock acquisition with one shared deadline.

    Outcomes are written as told when `delivered` is True, else as `ended` (`not_delivered`: still owed);
    other staged events are written in order. If the state lock stays busy past `timeout` (default
    FLUSH_LOCK_TIMEOUT_S, ~10 s), writes a mode-0600 payload to `.claims/flush-<unique>.json` and spawns
    a detached flusher so the caller exits promptly without losing the ledger update. Returns True if
    flushed inline, False if handed off to a detached flusher (or dropped when detach_on_busy=False)."""
    entries, ctx.TOLD = ctx.TOLD or [], None
    if not entries:
        return True
    payload = {
        "v": FLUSH_PAYLOAD_VERSION,
        "by": by or _flush_caller(),
        "created_at": round(time.time(), 3),
        "delivered": bool(delivered),
        "entries": [_serialize_entry(entry, delivered) for entry in entries],
    }
    wait_s = flush_timeout() if timeout is None else timeout
    try:
        with records_locked(timeout=wait_s):
            _apply_entries_locked(payload["entries"])
        return True
    except StateLockBusy:
        if not detach_on_busy:
            return False
        payload_path = _write_flush_payload(payload)
        if payload_path is not None:
            _spawn_detached_flusher(payload_path)
        return False
    except OSError:
        return False


def replay_flush_file(path: Path, *, timeout: float | None = None) -> tuple[str, str]:
    """Replay one `.claims/flush-*.json` payload under a bounded lock.

    Returns (status, detail) where status is one of:
      - "applied": entries written once in order and payload unlinked;
      - "missing": payload already gone (replayed elsewhere);
      - "gone": state directory no longer exists (nothing created);
      - "refused": unknown payload version `v` (logged, file left untouched);
      - "invalid": unreadable or malformed payload (logged, state untouched);
      - "busy": lock remained busy past the capped wait (logged, file kept)."""
    base_dir = path.parent.parent
    if not base_dir.is_dir() or not state_dir().is_dir():
        return "gone", "state directory is gone"
    try:
        raw = path.read_text(encoding="utf-8")
    except FileNotFoundError:
        return "missing", "already flushed"
    except (OSError, UnicodeDecodeError) as error:
        detail = f"unreadable {path.name}: {error}"
        _log_flush(base_dir, detail)
        return "invalid", detail
    try:
        data = json.loads(raw)
    except ValueError as error:
        detail = f"corrupt JSON in {path.name}: {error}"
        _log_flush(base_dir, detail)
        return "invalid", detail
    if not isinstance(data, dict):
        detail = f"invalid payload in {path.name}: expected JSON object"
        _log_flush(base_dir, detail)
        return "invalid", detail
    version = data.get("v")
    if type(version) is not int or version != FLUSH_PAYLOAD_VERSION:
        detail = f"refused {path.name}: unknown payload version {version!r} (expected {FLUSH_PAYLOAD_VERSION})"
        _log_flush(base_dir, detail)
        return "refused", detail
    by = data.get("by")
    entries = data.get("entries")
    if not isinstance(by, str) or not by.strip() or not isinstance(entries, list):
        detail = f"invalid payload in {path.name}: missing valid 'by' or 'entries'"
        _log_flush(base_dir, detail)
        return "invalid", detail
    wait_s = flusher_timeout() if timeout is None else timeout
    try:
        with records_locked(timeout=wait_s, create=False):
            if not path.exists():
                return "missing", "already flushed"
            _apply_entries_locked(entries)
            with contextlib.suppress(OSError):
                path.unlink()
        return "applied", f"{len(entries)} entries (by {by})"
    except FileNotFoundError:
        return "gone", "state directory is gone"
    except StateLockBusy:
        detail = f"busy {path.name}: state lock busy after {wait_s:g} s (by {by})"
        _log_flush(base_dir, detail)
        return "busy", detail
    except OSError as error:
        detail = f"failed {path.name}: {error}"
        _log_flush(base_dir, detail)
        return "invalid", detail


def run_flusher(path: Path) -> int:
    """Entry point for the detached flusher child: exits 0 on applied/missing/gone, 1 on refused/busy/invalid."""
    with contextlib.suppress(OSError, ValueError):
        signal.pthread_sigmask(signal.SIG_UNBLOCK, _STOP_SIGNALS)
    status, _ = replay_flush_file(path, timeout=flusher_timeout())
    return 0 if status in ("applied", "missing", "gone") else 1


def sweep_flush_payloads(max_age_s: float = FLUSH_SWEEP_AGE_S, *, now: float | None = None,
                         timeout: float = 10.0) -> tuple[dict[str, int], list[str]]:
    """Replay or sweep `.claims/flush-*.json` files older than `max_age_s` (default 1 day).

    Valid `v: 1` payloads are replayed (preserving newer sends as stale) and removed; corrupt non-versioned
    files older than `max_age_s` are swept; unknown-version payloads are refused, logged and left untouched."""
    counts = {"replayed": 0, "swept": 0, "refused": 0, "busy": 0}
    notes: list[str] = []
    directory = claims_dir()
    if not directory.is_dir():
        return counts, notes
    now = time.time() if now is None else now
    for path in sorted(directory.glob(f"{FLUSH_PREFIX}*{FLUSH_SUFFIX}")):
        try:
            info = path.lstat()
        except OSError:
            continue
        if not stat.S_ISREG(info.st_mode):
            continue
        if now - info.st_mtime < max_age_s:
            continue
        status, detail = replay_flush_file(path, timeout=timeout)
        if status == "applied":
            counts["replayed"] += 1
        elif status == "refused":
            counts["refused"] += 1
            notes.append(detail)
        elif status == "invalid":
            with contextlib.suppress(OSError):
                path.unlink()
                _log_flush(state_dir(), f"swept stale invalid payload {path.name}")
                counts["swept"] += 1
        elif status == "busy":
            counts["busy"] += 1
            notes.append(detail)
    return counts, notes


def events(lane: str) -> list[dict]:
    """The lane's events, oldest first (unreadable lines skipped)."""
    rows = []
    with contextlib.suppress(OSError):
        for raw in events_path(lane).read_text(encoding="utf-8", errors="replace").splitlines():
            with contextlib.suppress(ValueError):
                entry = json.loads(raw)
                if isinstance(entry, dict) and isinstance(entry.get("seq"), int):
                    rows.append(entry)
    return rows


def since_start(rows: list[dict]) -> list[dict]:
    """The events of the lane's current incarnation: from its last `start` on (all of them without one)."""
    starts = [index for index, row in enumerate(rows) if row.get("ev") == "start"]
    return rows[starts[-1]:] if starts else rows
