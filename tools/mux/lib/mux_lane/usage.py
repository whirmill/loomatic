"""The per-machine usage log: <state>/events.jsonl, one JSON object a line, append only (stage 13, #234).

Evidence for counting (the stage 13 canary's tally), never authority: nothing decides from it. A row says what
happened to a send, never what was said: no body, prompt, brief or result text, only the fields in FIELDS:

- ts (UTC, ISO 8601), machine, ev (one of EVENTS), v;
- backend, kind (the harness), target (a lane name or a pane instance key), send_id, caller;
- outcome (the Outcome value; a send's submission, `read` for `lane result`, a close's release), result_sha256 (for a
  result), checkpoint_kind, armed (a wait was armed at send time), latency_s (from the result file's mtime to its
  delivery), forced (a start over the lane cap, a close with --force).

`lane history` prints a lane's rows (reporting.history); the per-lane event logs (<lane>.events) are no longer written.

Bounded with one rotation: once the log reaches MAX_BYTES, the next writer moves it to events.jsonl.1 (replacing the
previous one) and starts a new log. Every row is one write on an O_APPEND descriptor, so concurrent writers never
interleave inside a line; the rotation is taken under ROTATE_LOCK (bounded: past ROTATE_WAIT_S the row is appended
without rotating). A log that cannot be written never stops a lane command (record returns False). `lane prune` and
close's prune remove only archived lane directories (pruning.py), never the log nor its rotation.
"""
from __future__ import annotations

import contextlib
import fcntl
import json
import os
import time
from collections.abc import Iterator
from datetime import datetime, timezone
from pathlib import Path
from typing import Any

from .state import USAGE_LOG, state_dir

USAGE_V = 1
ROTATED = f"{USAGE_LOG}.1"
ROTATE_LOCK = f".{USAGE_LOG}.lock"
MAX_BYTES = 8 * 1024 * 1024  # the log's size bound: past it the next row rotates it (decision Q9)
ROTATE_WAIT_S = 2.0  # how long a writer waits for another's rotation before appending without one
EVENTS = frozenset({"send", "arm", "outcome", "deliver", "announce", "close", "start"})
FIELDS = frozenset({"backend", "kind", "target", "send_id", "caller", "outcome", "result_sha256", "checkpoint_kind",
                    "armed", "latency_s", "forced"})


def path() -> Path:
    """This machine's usage log."""
    return state_dir() / USAGE_LOG


def machine() -> str:
    """This machine's name in a row (forwarding.this_machine)."""
    from .forwarding import this_machine

    return this_machine()


def row(ev: str, **fields: Any) -> dict[str, Any]:
    """One row: `ev` (one of EVENTS) and `fields` (FIELDS only; None values left out). ValueError for anything
    else, so a body never slips in under a new name."""
    if ev not in EVENTS:
        raise ValueError(f"unknown usage event {ev!r}")
    unknown = set(fields) - FIELDS
    if unknown:
        raise ValueError(f"unknown usage fields: {sorted(unknown)}")
    stamp = datetime.now(timezone.utc).isoformat(timespec="milliseconds").replace("+00:00", "Z")
    return {"v": USAGE_V, "ts": stamp, "machine": machine(), "ev": ev,
            **{key: value for key, value in fields.items() if value is not None}}


@contextlib.contextmanager
def rotation_lock(directory: Path) -> Iterator[bool]:
    """Hold the rotation lock (True), or give up after ROTATE_WAIT_S (False)."""
    try:
        handle = os.fdopen(os.open(directory / ROTATE_LOCK, os.O_WRONLY | os.O_CREAT | os.O_APPEND | os.O_CLOEXEC,
                                   0o600), "a")
    except OSError:
        yield False
        return
    with handle:
        deadline = time.monotonic() + ROTATE_WAIT_S
        while True:
            try:
                fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
                break
            except BlockingIOError:
                if time.monotonic() >= deadline:
                    yield False
                    return
                time.sleep(0.01)
        try:
            yield True
        finally:
            fcntl.flock(handle, fcntl.LOCK_UN)


def rotate_if_full(log: Path) -> None:
    """Move a log that reached MAX_BYTES to events.jsonl.1 (under the rotation lock, checked again there)."""
    try:
        if log.stat().st_size < MAX_BYTES:
            return
    except OSError:
        return  # no log yet
    with rotation_lock(log.parent) as held:
        if held:
            with contextlib.suppress(OSError):
                if log.stat().st_size >= MAX_BYTES:
                    os.replace(log, log.with_name(ROTATED))


def append(log: Path, line: bytes) -> None:
    """`line` at the end of `log`, in one write on an O_APPEND descriptor (created 0600)."""
    fd = os.open(log, os.O_WRONLY | os.O_APPEND | os.O_CREAT | os.O_CLOEXEC, 0o600)
    try:
        view = memoryview(line)
        while view:
            written = os.write(fd, view)
            view = view[written:]
    finally:
        os.close(fd)


def record(ev: str, **fields: Any) -> bool:
    """Append one row (row) to this machine's usage log, rotating it first when full: whether it was written. A
    log that cannot be written is no error (False); a row with an unknown event or field is (ValueError)."""
    data = row(ev, **fields)
    line = (json.dumps(data, sort_keys=True, separators=(",", ":")) + "\n").encode()
    log = path()
    try:
        log.parent.mkdir(parents=True, exist_ok=True)
        rotate_if_full(log)
        append(log, line)
    except OSError:
        return False
    return True


def rows(log: Path | None = None) -> list[dict[str, Any]]:
    """The rows of the usage log (the rotated one's first), skipping a line that is not a JSON object."""
    log = log or path()
    found: list[dict[str, Any]] = []
    for part in (log.with_name(ROTATED), log):
        with contextlib.suppress(OSError):
            for line in part.read_text(encoding="utf-8", errors="replace").splitlines():
                with contextlib.suppress(ValueError):
                    data = json.loads(line)
                    if isinstance(data, dict):
                        found.append(data)
    return found
