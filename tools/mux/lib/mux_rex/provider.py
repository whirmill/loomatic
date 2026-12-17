"""The Rex provider (mux_provider.Provider): a thin adapter over the rex CLI (docs/mux.md, Providers).

A pane is a Rex block (`block:<id>`); open_pane opens a window labeled `label` with one block running the command
(`rex window new --interactive`, never focused), so list_panes lists a session's windows with their labels. Every call
runs `rex --autostart=false` (mux_rex.client: a provider never starts a Rex server), naming its block explicitly
without REX_BLOCK or REX_SESSION. Rex has no notification call: notify writes an OSC 9 notification (on the
runner's own terminal with `here`, else on the caller's remembered terminal: mux_shared.terminal_notice), and
sidebar_status an OSC 7501 program status report (the program-status capability: a root record on the program's own
terminal, or a child record on the caller's block). Standard library only.
"""
from __future__ import annotations

import base64
import contextlib
import json
import os
import queue
import re
import select
import signal
import subprocess
import sys
import threading
import time
from collections.abc import Callable, Mapping
from datetime import datetime, timezone
from pathlib import Path
from typing import Any, Self, cast

import mux_shared
from mux_provider import (EVENTS_UNAVAILABLE, WORKSPACE_GONE, ErrorFactory, code_of, coded_error, Event, EventStream,
                          Host, HostListing, Ids, Pane, ProviderError, host_listing_json, Wakeup, pick_workspace)
from mux_rex import client

CONTROL = re.compile(r"[\x00-\x1f\x7f-\x9f]")
DESCRIBE_S = 3.0  # describe()'s bound: a notice never waits on Rex
STATUS_MAX = 400  # characters of an OSC 7501 message
HOSTS_COMMAND = "rex hosts"
HOSTS_ARGS = ("hosts", "--json", "--autostart=false", "--timeout=10s")
SHIM_WITHOUT_APP = 127  # the managed rex shim's exit status without Rex.app: no Rex at all
# How long a new event stream waits for its first line (LANE_REX_STREAM_READY_S, docs/mux.md's lane settings).
STREAM_READY_S = float(mux_shared.lane_env("REX_STREAM_READY_S") or 3.0)
STREAM_REPROBE_S = 0.3  # ...before it connects a client again (the first may have come before the stream did)
_STOP_SIGNALS = (signal.SIGTERM, signal.SIGINT, signal.SIGHUP)


def rex_hosts_of(data: Any) -> list[Host] | None:
    """The saved hosts of `rex hosts --json`'s output; None when it is not that shape (a JSON null too).

    Rex 1.0.1 nests each host under "host" ({"home": ..., "hosts": [{"host": {"id", "label", "endpoints": [...]},
    "from": "home", "held": false}]}); a flat row ({"label", "endpoints"}) is read too. The `home` entry (and any row
    marked `this_machine`) is where the list comes from, not a saved host, and is not listed. A host is driven over SSH
    through its first usable `ssh://` endpoint (client.ssh_target); one without such an endpoint is listed with
    `ssh_target` None and the reason in `unusable`. Disabled: `enabled: false` or `disabled: true`."""
    if not isinstance(data, dict):
        return None
    rows = data.get("hosts")
    if rows is None:
        return []
    if not isinstance(rows, list):
        return None
    hosts = []
    for outer in rows:
        if not isinstance(outer, dict):
            continue
        row = outer["host"] if isinstance(outer.get("host"), dict) else outer
        if outer.get("this_machine") is True or row.get("this_machine") is True or not row.get("label"):
            continue
        endpoints = row.get("endpoints")
        endpoints = [item for item in endpoints if isinstance(item, str)] if isinstance(endpoints, list) else []
        target = next((found for found in map(client.ssh_target, endpoints) if found), None)
        unusable = None
        if not target:
            shown = ", ".join(endpoints)[:200] or "none"
            unusable = f"no ssh:// endpoint to drive it over SSH (endpoints: {shown})"
        hosts.append(Host("rex", str(row["label"]), str(row["id"]) if row.get("id") is not None else None,
                          bool(row.get("enabled", not row.get("disabled", False))), target, unusable))
    return hosts


def program_status(state: str, msg: str = "", app: str = "", record: str | None = None) -> str:
    """An OSC 7501 report: the root record, or the child record `record` (base64 msg, one line, within the
    protocol's limits)."""
    pairs = [f"state={state}"]
    if state != "clear":
        pairs.append(f"app={app}")
    if record:
        pairs.append(f"id={record}")
    if state != "clear":
        text = CONTROL.sub(" ", msg).strip()
        if text:
            if len(text) > STATUS_MAX:
                text = text[:STATUS_MAX - 3] + "..."
            pairs.append("msg=" + base64.b64encode(text.encode()).decode())
    return f"\x1b]7501;{':'.join(pairs)}\x1b\\"


def write_terminal(sequence: str) -> None:
    """Write an escape sequence to the caller's block's terminal (mux_shared.notice_terminal: a terminal device this
    user owns); silent on any failure."""
    path = mux_shared.notice_terminal()
    if not path or not path.startswith("/dev/"):
        return
    with contextlib.suppress(OSError):
        import stat

        seen = os.lstat(path)
        if not stat.S_ISCHR(seen.st_mode):
            return
        fd = os.open(path, os.O_WRONLY | os.O_NOCTTY | os.O_NONBLOCK)
        try:
            opened = os.fstat(fd)
            if os.isatty(fd) and opened.st_uid == os.getuid() and opened.st_rdev == seen.st_rdev:
                mux_shared.write_all(fd, sequence.encode())
        finally:
            os.close(fd)


def parse_stamp(value: object) -> datetime | None:
    """A status record's `updated_at` (RFC 3339) as an aware datetime, truncated to the microsecond as
    datetime.fromisoformat does with Rex's nanoseconds; None when absent or unreadable."""
    if not isinstance(value, str) or not value:
        return None
    try:
        stamp = datetime.fromisoformat(value)
    except ValueError:
        return None
    return stamp if stamp.tzinfo else stamp.replace(tzinfo=timezone.utc)


def stamp_key(record: dict[str, Any]) -> tuple[int, datetime | str]:
    """A program status record's `updated_at` (any fraction width or offset) as a sortable key: an unreadable one
    sorts before every readable one."""
    stamp = parse_stamp(record.get("updated_at"))
    return (1, stamp) if stamp else (0, str(record.get("updated_at") or ""))


def root_status(answer: dict[str, Any]) -> dict[str, Any] | None:
    """The block's root status record (no `id`) of a `program_status` answer, the latest by its time when there are
    several; None without one. Child records (background tasks, a Pi lane's waits) never stand for the program."""
    root = [record for record in answer.get("records") or [] if isinstance(record, dict) and not record.get("id")]
    return max(root, key=stamp_key) if root else None


# The `updated_at` of the root record each block's last look read (the lane engine's RexBackend.status): a stream
# report strictly older than it is stale (it was queued before the look) and is dropped.
LOOKED: dict[str, datetime] = {}


def looked(block: str, record: dict[str, Any] | None) -> None:
    """Remember the root record's time a look read for `block` (never moving back)."""
    stamp = parse_stamp((record or {}).get("updated_at"))
    if stamp and (block not in LOOKED or stamp > LOOKED[block]):
        LOOKED[block] = stamp


def stale(event: Event) -> bool:
    """A state event strictly older than its block's last look (an equal time is kept)."""
    if event.kind != "state" or event.updated_at is None or len(event.panes) != 1:
        return False
    seen = LOOKED.get(next(iter(event.panes)))
    return seen is not None and event.updated_at < seen


def status_note(record: dict[str, Any]) -> str | None:
    """What a blocked or error record says: its kind and message."""
    message = CONTROL.sub(" ", str(record.get("msg") or "")).strip()
    kind = str(record.get("kind") or "").strip()
    if record.get("state") == "error":
        return message or "error (no message)"
    if record.get("state") == "blocked":
        return f"{kind}: {message}" if kind and message else (message or kind or None)
    return None


def mapped(record: dict[str, Any]) -> tuple[str | None, str | None]:
    """(state, note) of a status record as an agent state: error is a settled agent with its failure."""
    state = record.get("state")
    if state == "error":
        return "idle", status_note(record)
    if state == "blocked":
        return "blocked", status_note(record)
    if state in ("working", "idle", "done"):
        return state, None
    return None, None


class RexStream:
    """`rex events --all --json` about some blocks, as Events (all sessions: a block may be moved to another session).
    Every line is queued as it comes, so a burst of reports is never lost; the stream rules decide which lines are
    events:

    a root report is an event with its state and `updated_at`, judged as it comes with no further rex call; a child
    record, or a removal naming only child ids, is no event; a removal naming the root (`""`), no ids or an unknown
    shape, a process change, an exit, a closed block or a destroyed session is a "changed" event (ask again). A report
    strictly older than the block's last look (LOOKED) is dropped (Rex writes nanoseconds, which
    datetime.fromisoformat truncates to the microsecond: an equal one is kept).

    A follower keeps one stream across its rounds: `follow` changes the blocks it is about (the lines still queued are
    judged by the new set), `wake_on` lets a Wakeup end a next() at once. The reader thread signals each queued line on
    its own pipe, so next() waits on both with one select. Its failures are `error(message, EVENTS_UNAVAILABLE)`.

    `binary`: the rex to run; `route`: global options before the command (`-S HOST --timeout=...`: a lane on a Rex
    host); `running`: a list that holds the `rex events` process while it runs (the lane's ctx.CURRENT, so a stop
    signal ends it with its caller); `probe`: a rex call that shows on the stream (a client connecting), made until
    the stream carries a first line within STREAM_READY_S."""

    waker: Wakeup | None = None
    proc: subprocess.Popen[str] | None = None
    _ready: tuple[int, int] | None = None  # the reader's pipe: a byte per queued line
    _reading = False  # the reader thread started: it closes the pipe's write end when the stream ends
    error: ErrorFactory = ProviderError
    route: tuple[str, ...] = ()
    running: list[subprocess.Popen[str]] | None = None

    def __init__(self, blocks: list[str], binary: str, error: ErrorFactory = ProviderError, *,
                 route: tuple[str, ...] = (), running: list[subprocess.Popen[str]] | None = None,
                 probe: Callable[[], object] | None = None) -> None:
        self.blocks: set[str] | None = set(blocks)
        self.error, self.route, self.running = error, tuple(route), running
        self.lines: queue.Queue[str | None] = queue.Queue()
        try:
            self._ready = os.pipe()
            for fd in self._ready:
                os.set_blocking(fd, False)
        except OSError as failure:  # no descriptor left: no stream either
            self.close()
            raise coded_error(self.error, f"rex events: {failure}", EVENTS_UNAVAILABLE) from None
        # Mask stop signals around Popen + running.append so SIGTERM during spawn never leaves an
        # orphan `rex events` process; restore old_mask in the child so terminate() kills it cleanly.
        old_mask = signal.pthread_sigmask(signal.SIG_BLOCK, _STOP_SIGNALS)
        try:
            try:
                self.proc = client.spawn(
                    binary, "events", "--all", "--json", route=self.route, stderr=subprocess.DEVNULL,
                    preexec_fn=lambda: signal.pthread_sigmask(signal.SIG_SETMASK, old_mask),
                )
            except OSError as failure:
                self.close()  # its pipe
                raise coded_error(self.error, f"rex events: {failure}", EVENTS_UNAVAILABLE) from None
            if self.running is not None:
                self.running.append(self.proc)
        finally:
            signal.pthread_sigmask(signal.SIG_SETMASK, old_mask)
        try:
            # The reader owns the pipe it is given (a close() before it runs still leaves it the write end).
            threading.Thread(target=self._read, args=(self._ready,), daemon=True).start()
            self._reading = True
            self.pending: list[str] = []
            # The stream is live once it carries something: a client connecting (any rex call) shows on it.
            # A first call that came before the stream connected shows nothing, so one more follows; a stream
            # that still carries nothing is not trusted (the caller polls instead).
            deadline = time.monotonic() + STREAM_READY_S
            for wait in (STREAM_REPROBE_S, STREAM_READY_S):
                if probe is not None:
                    with contextlib.suppress(Exception):  # the probe only has to show on the stream
                        probe()
                try:
                    line = self.lines.get(timeout=max(0.0, min(deadline, time.monotonic() + wait) - time.monotonic()))
                except queue.Empty:
                    continue
                if line is None:
                    self.close()
                    raise coded_error(self.error, "rex events ended at once (no server?)", EVENTS_UNAVAILABLE)
                self.pending.append(line)
                break
            if not self.pending:
                self.close()
                raise coded_error(self.error, f"rex events carried nothing within {STREAM_READY_S:g} s", EVENTS_UNAVAILABLE)
        except BaseException:
            self.close()
            raise

    def _read(self, ready: tuple[int, int] | None) -> None:
        proc = cast(subprocess.Popen, self.proc)  # started before its reader thread
        assert proc.stdout is not None
        with contextlib.suppress(OSError, ValueError):  # ValueError: closed by close() meanwhile
            for line in proc.stdout:
                self.lines.put(line)
                self._signal(ready)
        self.lines.put(None)
        self._signal(ready)
        if ready:  # the only writer: no other fd can take this number while it may still write
            with contextlib.suppress(OSError):
                os.close(ready[1])

    @staticmethod
    def _signal(ready: tuple[int, int] | None) -> None:
        if ready:
            with contextlib.suppress(OSError):  # full (already signalled) or its reader closed
                os.write(ready[1], b".")

    def follow(self, blocks: list[str]) -> bool:
        """Be about these blocks from now on (the lines still queued included): one stream for every round."""
        self.blocks = set(blocks)
        return True

    def wake_on(self, waker: Wakeup) -> None:
        """Let `waker` end a next() at once (with no event)."""
        self.waker = waker

    def __enter__(self) -> Self:
        return self

    def __exit__(self, *_: object) -> None:
        self.close()

    def close(self) -> None:
        if self.proc is None:  # it never started (no pipe for its reader)
            ready, self._ready = self._ready, None
            for fd in ready or ():
                with contextlib.suppress(OSError):
                    os.close(fd)
            return
        if self.proc.poll() is None:
            self.proc.terminate()
            with contextlib.suppress(subprocess.TimeoutExpired):
                self.proc.wait(timeout=5)
            if self.proc.poll() is None:
                self.proc.kill()
                self.proc.wait()
        if self.proc.stdout is not None:
            with contextlib.suppress(OSError):
                self.proc.stdout.close()
        if self.running is not None:
            with contextlib.suppress(ValueError):
                self.running.remove(self.proc)
        ready, self._ready = self._ready, None
        if ready:
            with contextlib.suppress(OSError):
                os.close(ready[0])
            if not self._reading:  # no reader thread to close its end
                with contextlib.suppress(OSError):
                    os.close(ready[1])

    def next(self, timeout: float) -> Event | None:
        """The next event about the blocks, or None at the timeout or when its waker is set; the stream's error
        (EVENTS_UNAVAILABLE) when the stream ends."""
        deadline = time.monotonic() + max(0.0, timeout)
        while True:
            if self.pending:
                line = self.pending.pop(0)
            elif self.waker is not None and self._ready is not None:
                try:
                    line = self.lines.get_nowait()
                except queue.Empty:
                    left = deadline - time.monotonic()
                    if left <= 0:
                        return None
                    ready = select.select([self._ready[0], self.waker.fileno()], [], [], left)[0]
                    if self.waker.fileno() in ready:
                        self.waker.clear()
                        return None  # woken: the follower looks at what woke it
                    if not ready:
                        return None
                    with contextlib.suppress(OSError):
                        os.read(self._ready[0], 65536)
                    continue
            else:
                try:
                    line = self.lines.get(timeout=max(0.0, deadline - time.monotonic()))
                except queue.Empty:
                    return None
            if line is None:
                raise coded_error(self.error, "rex events ended (the server went away?)", EVENTS_UNAVAILABLE)
            event = self.normalize(line)
            if event is not None and not stale(event):
                return event
            if time.monotonic() >= deadline and not self.pending and self.lines.empty():
                return None

    def normalize(self, line: str) -> Event | None:
        """One line of the stream as an event about the followed blocks, else None (the stream rules).

        A destroyed session is the close of every block in it (Rex sends no block_closed for a session kept
        for undo): it names every followed block, each looked at again (`destroyed` names the session)."""
        blocks = self.blocks or set()
        try:
            message = json.loads(line)
            if isinstance(message, dict) and message.get("type") == "session_destroyed":
                session = (message.get("payload") or {}).get("session_id")
                return Event("changed", set(blocks), destroyed=str(session or ""))
            event = message["payload"]["event"]
            kind, payload = event.get("type"), event.get("payload") or {}
        except (ValueError, KeyError, TypeError, AttributeError):
            return None
        block = payload.get("block_id") if isinstance(payload, dict) else None
        if not isinstance(block, str) or block not in blocks:
            return None
        if kind == "block_closed":
            return Event("changed", {block}, closed=True)
        if kind != "block_event":
            return None
        name, data = payload.get("name"), payload.get("payload")
        data = data if isinstance(data, dict) else {}
        if name == "program_status_changed":
            record = data.get("record")
            if data.get("id") or (isinstance(record, dict) and record.get("id")):
                return None  # a child record: a background task or a wait, never the harness's state
            if isinstance(record, dict):
                state, note = mapped(record)
                if state:
                    return Event("state", {block}, state=state, note=note,
                                 updated_at=parse_stamp(record.get("updated_at")))
            return Event("changed", {block})
        if name == "program_status_removed":
            ids = data.get("ids")
            if isinstance(ids, list) and ids and all(isinstance(item, str) and item for item in ids):
                return None  # only child records went: the root record stands
            return Event("changed", {block})  # the root (""), no ids or an unknown shape: look
        if name in ("process_changed", "child_exited"):
            return Event("changed", {block})
        return None


class RexProvider:
    """mux_provider.Provider over the rex CLI, for one tool's seam."""

    name = "rex"
    label = "Rex"
    place = "window"
    workspace_metavar = "SESSION"
    pane_env = "REX_BLOCK"
    pane_noun = "block"
    id_keys: tuple[str, ...] = ("block_id", "window_id", "session_id")
    capabilities: frozenset[mux_shared.Capability] = mux_shared.backend_capabilities("rex")

    def __init__(self, tool: str = "mux-job", error: ErrorFactory = ProviderError) -> None:
        self.tool = tool
        self.error = error
        names = mux_shared.SEAMS[tool]["rex"].cli_env if tool in mux_shared.SEAMS else ()
        self.cli_names = names
        hint = f"set {names[0]} to its CLI" if names else "put rex on PATH"
        self.client = client.Client(names, f"rex not found: install Rex, or {hint}", self._raise)

    def _raise(self, message: str, status: int | None) -> Exception:
        code = None if status is None else str(status)
        failure = coded_error(self.error, message, code)  # whatever the factory, the code is readable (code_of)
        failure.status = status  # type: ignore[attr-defined]  # client.block_window reads it
        return failure

    def rex(self, *args: str, timeout: float = client.DEFAULT_TIMEOUT_S, keep_scope: bool = False,
            route: tuple[str, ...] = ()) -> str:
        return self.client.run(*args, timeout=timeout, keep_scope=keep_scope, route=route)

    def rex_json(self, *args: str, keep_scope: bool = False) -> dict[str, Any]:
        return self.client.json(*args, keep_scope=keep_scope)

    def binary(self) -> str:
        return self.client.binary()

    # identity and workspaces ------------------------------------------------------------------------------

    def own_ids(self) -> Ids:
        block = os.environ.get("REX_BLOCK")
        return {"block_id": block} if block else {}

    def own_workspace(self) -> str:
        if not os.environ.get("REX_BLOCK"):
            raise self.error("not in a Rex terminal (REX_BLOCK is unset): pass --workspace SESSION", None)
        try:
            session = self.rex_json("whoami", "--json", keep_scope=True).get("session_id")
        except Exception as error:  # the tool's own error, from the client
            raise self.error(f"cannot tell your Rex session ({error}); pass --workspace SESSION", None) from None
        if not session:
            raise self.error("cannot tell your Rex session (rex whoami names none); pass --workspace SESSION", None)
        return str(session)

    def resolve_workspace(self, target: str) -> str:
        """A session by ID, else by its one label (`rex ls`), as the lane engine resolves one: its ID."""
        return pick_workspace(self.rex_json("ls", "--json").get("sessions"), target, "session_id", "Rex session",
                              "rex ls", self.error)

    def workspaces(self) -> dict[str, str]:
        """The sessions (`rex ls --json --short=false`, which works outside a Rex terminal)."""
        rows = self.rex_json("ls", "--json", "--short=false").get("sessions") or []
        return {str(row["session_id"]): str(row.get("label") or "") for row in rows
                if isinstance(row, dict) and row.get("session_id")}

    def server_id(self) -> str:
        """The server's host_id (`rex whoami --json`: the machine and account it runs as, the same across its
        restarts), else its instance_id (this run of the server) when it keeps no state directory."""
        try:
            info = self.rex_json("whoami", "--json", keep_scope=True)
        except Exception as error:  # the tool's own error, from the client
            raise coded_error(self.error, f"cannot tell the Rex server ({error})", code_of(error)) from None
        for key in ("host_id", "instance_id"):
            if isinstance(info.get(key), str) and info[key]:
                return f"{key}:{info[key]}"
        raise self.error("cannot tell the Rex server: rex whoami names no host_id or instance_id", None)

    def pane_instance(self, pane: str) -> str | None:
        """The block ID while the block is open, None once it is gone: Rex gives each new block a fresh time-ordered
        UUID (v7), so a later block never takes a closed one's ID (Rex's documentation does not state it; the format
        does)."""
        return pane if self.client.block_open(pane) else None

    # panes ------------------------------------------------------------------------------------------------

    @staticmethod
    def env_flags(env: Mapping[str, str]) -> list[str]:
        flags: list[str] = []
        for key, value in env.items():
            flags += ["--env", f"{key}={value}"]
        return flags

    def open_pane(self, workspace: str, label: str, cwd: Path, argv: list[str], env: Mapping[str, str]) -> Ids:
        try:
            created = self.rex_json("window", "new", "-s", workspace, label, "-c", str(cwd), "--focus=false",
                                    "--interactive", "--json", *self.env_flags(env), "--", *argv)
        except Exception as error:
            text = str(error).lower()
            if getattr(error, "status", None) == client.NOT_FOUND and "session" in text and "not found" in text:
                gone = coded_error(self.error, str(error), WORKSPACE_GONE)  # the documented code, whatever the factory
                gone.status = client.NOT_FOUND  # type: ignore[attr-defined]
                raise gone from None
            raise
        block = str((created.get("block_ids") or [""])[0])
        if not block:
            raise self.error("rex window new returned no block", None)
        return {"session_id": workspace, "block_id": block, "window_id": str(created.get("window_id") or "")}

    def open_workspace(self, workspace_label: str, label: str, cwd: Path, argv: list[str],
                       env: Mapping[str, str]) -> Ids:
        """`rex new` with the pane's window as the session's first (no idle shell window left behind)."""
        made = self.rex_json("new", workspace_label, "--window", label, "-c", str(cwd), "--interactive", "--json",
                             *self.env_flags(env), "--", *argv)
        session = str(made.get("session_id") or "")
        first = (made.get("initial_windows") or [{}])[0]
        block = str((first.get("block_ids") or [""])[0])
        if not session or not block:
            raise self.error("rex new returned no session or block", None)
        return {"session_id": session, "block_id": block, "window_id": str(first.get("window_id") or "")}

    def locate(self, ids: Mapping[str, Any], label: str) -> Ids | None:
        """A block keeps its ID wherever it moves: the record's IDs while it is open, None once it is gone."""
        block = ids.get("block_id")
        return dict(ids) if block and self.client.block_open(str(block)) else None

    def pane_alive(self, pane: str) -> bool:
        return self.client.block_open(pane)

    def pane_busy(self, pane: str) -> bool:
        """Whether the block runs a foreground program (`block call -b B process`)."""
        try:
            info = self.rex_json("block", "call", "-b", pane, "process")
        except Exception as error:
            if getattr(error, "status", None) == client.NOT_FOUND:
                return False
            raise
        return bool(info.get("foreground"))

    def list_panes(self, workspace: str | None = None) -> list[Pane]:
        """A session's windows (every session's, from `rex ls`, when `workspace` is None; one that ended meanwhile
        is skipped), each as its first block, labeled as the window."""
        if workspace is not None:
            return self.session_panes(workspace)
        rows: list[Pane] = []
        for session in self.rex_json("ls", "--json").get("sessions") or []:
            if not isinstance(session, dict) or not session.get("session_id"):
                continue
            try:
                rows += self.session_panes(str(session["session_id"]))
            except Exception as error:
                if getattr(error, "status", None) != client.NOT_FOUND:
                    raise
        return rows

    def session_panes(self, workspace: str) -> list[Pane]:
        try:
            windows = self.rex_json("window", "ls", "-s", workspace, "--json", "--short=false").get("windows") or []
        except Exception as error:
            if "no windows" in str(error).lower():  # a session whose windows all closed
                return []
            raise
        rows = []
        for row in windows:
            if not isinstance(row, dict):
                continue
            blocks = [str(item) for item in row.get("block_ids") or [] if item]
            rows.append(Pane(blocks[0] if blocks else None, row.get("label"), str(row.get("window_id") or "") or None,
                             workspace))
        return rows

    def close_pane(self, pane: str) -> None:
        try:
            self.rex("block", "close", pane)
        except Exception as error:
            if getattr(error, "status", None) != client.NOT_FOUND:
                raise

    def describe(self, pane: str) -> tuple[str, str]:
        """(session label, block label), ('', '') when Rex cannot say within DESCRIBE_S. The bound is a global
        option (a route), so `block inspect` still names its block explicitly, without REX_BLOCK and REX_SESSION:
        a block in another session is found too."""
        def call(*args: str) -> dict[str, Any]:
            try:
                return client.parse_object(self.rex(*args, timeout=DESCRIBE_S + 1,
                                                    route=(f"--timeout={DESCRIBE_S:g}s",)),
                                           lambda: ValueError("not JSON"))
            except Exception:  # noqa: BLE001 - a notice names what it can
                return {}
        info = call("block", "inspect", pane, "--json")
        label = str((info.get("block") or {}).get("label") or "")
        session = str(info.get("session_id") or "")
        name = ""
        if session:
            rows = call("ls", "--json").get("sessions") or []
            name = next((str(row.get("label") or "") for row in rows
                         if isinstance(row, dict) and row.get("session_id") == session), "")
        return name, label

    # input and screen -------------------------------------------------------------------------------------

    def send_text(self, pane: str, text: str) -> None:
        """Paste `text` into the block (`api call block.event` in its session, from `block inspect`). As the lane
        engine pastes (mux_lane.backend_rex.RexBackend.paste): when Rex no longer finds it there (it moved to another
        session meanwhile), the block is inspected again and the paste retried once in its current session."""
        session = self.rex_json("block", "inspect", pane, "--json").get("session_id")
        payload = {"session_id": session, "block_id": pane, "event": {"type": "paste", "payload": {"text": text}}}
        try:
            self.rex("api", "call", "block.event", json.dumps(payload))
        except Exception as error:
            if getattr(error, "status", None) != client.NOT_FOUND:
                raise
            fresh = self.rex_json("block", "inspect", pane, "--json").get("session_id")
            if not fresh or fresh == session:
                raise
            payload["session_id"] = fresh
            self.rex("api", "call", "block.event", json.dumps(payload))

    def send_keys(self, pane: str, *keys: str) -> None:
        for key in keys:  # one key per call: rex send-key takes a single key
            self.rex("send-key", "-b", pane, key)

    def capture(self, pane: str, lines: int | None = None) -> str:
        text = self.rex("capture", "-b", pane, "--trim", "--unwrap")
        return "\n".join(text.splitlines()[-lines:]) if lines else text.rstrip("\n")

    # agents and events ------------------------------------------------------------------------------------

    def agent_state(self, pane: str) -> str | None:
        """The state of the block's root program status record (the agent's; the latest by its time when there are
        several), None without one or once the block is gone."""
        try:
            answer = self.rex_json("block", "call", "-b", pane, "program_status")
        except Exception as error:
            if getattr(error, "status", None) == client.NOT_FOUND:
                return None
            raise
        latest = root_status(answer)
        state = (latest or {}).get("state")
        return str(state) if state else None

    def named_agent_state(self, name: str) -> str | None:
        """Rex names no agents (a lane's start record is the only registry): ask agent_state of its block."""
        return None

    def events(self, panes: list[str]) -> EventStream:
        """`rex events` (every session: a block may move) through this seam's rex (RexStream)."""
        return RexStream(panes, self.binary(), self.error,
                         probe=lambda: self.rex("whoami", "--json", timeout=10))

    # outputs ----------------------------------------------------------------------------------------------

    def notify(self, title: str, body: str, *, sound: str = "request", here: bool = False,
               whole: bool = False) -> None:
        """Rex has no notification call: OSC 9 on this program's own terminal (`here`: stdout, the body only), else
        on the caller's terminal (remembered before a wait detached: prepare_notify). `whole` changes nothing: OSC 9
        keeps its terminal limit (mux_shared.osc9)."""
        if here:
            with contextlib.suppress(OSError):
                sys.stdout.write(mux_shared.osc9(body))
                sys.stdout.flush()
            return
        mux_shared.terminal_notice(f"{title}: {body}")

    def sidebar_status(self, ids: Mapping[str, Any], label: str, source: str, state: str, text: str = "", *,
                       record: str | None = None, badge: str = "",
                       title: str = "") -> None:
        """OSC 7501: the root record on this program's own terminal (stdout), or the child record `record` on the
        caller's block's terminal (outside a Herdr pane nested in it). Rex shows the state itself (no badge) under the
        window's label (no title: `title` is for a provider whose status takes the label's place). The app is
        `source`'s last part (loomatic:mux-job: mux-job)."""
        sequence = program_status(state, text, source.rsplit(":", 1)[-1], record)
        if record is None:
            with contextlib.suppress(OSError):
                sys.stdout.write(sequence)
                sys.stdout.flush()
            return
        if os.environ.get("HERDR_ENV") == "1" or not os.environ.get("REX_BLOCK"):
            return
        write_terminal(sequence)

    def prepare_notify(self) -> None:
        mux_shared.remember_terminal()

    # layout -----------------------------------------------------------------------------------------------

    def layout(self, main: str) -> Any:
        """mux_rex.layout's RexLayout over the control API (`rex api call -s <main>`, the session main is in)."""
        from mux_rex.layout import Rex, RexLayout

        binary = client.find_rex(self.cli_names, executable=True)
        if not binary:
            raise self.error("rex not found on PATH or in Rex.app: install Rex or put rex on PATH", None)
        return RexLayout(Rex(binary, main))

    # machines ---------------------------------------------------------------------------------------------

    def list_hosts(self, timeout: float = 30.0, env: Mapping[str, str] | None = None) -> HostListing:
        """The saved Rex hosts (`rex hosts --json --autostart=false --timeout=10s`, never starting a server: rex_hosts_of
        reads them): the seam's rex, else rex on env's PATH, else the one inside Rex.app (client.find_rex)."""
        binary = client.find_rex(self.cli_names, env=env, executable=True)
        if binary is None:
            return HostListing("rex", HOSTS_COMMAND, "missing", "rex not found (PATH, Rex.app)")
        data, failed = host_listing_json([binary, *HOSTS_ARGS], "rex", HOSTS_COMMAND, timeout,
                                         os.environ if env is None else env, empty={},
                                         missing_status=SHIM_WITHOUT_APP)
        if failed is not None:
            return failed
        hosts = rex_hosts_of(data)
        if hosts is None:
            return HostListing("rex", HOSTS_COMMAND, "failed", f"{HOSTS_COMMAND} failed: unexpected JSON")
        return HostListing("rex", HOSTS_COMMAND, "listed", None, tuple(hosts))

    # presentation -----------------------------------------------------------------------------------------

    def where(self, label: str, ids: Mapping[str, Any]) -> str:
        return (f"window {label} ({ids.get('window_id')}, block {ids.get('block_id')}, "
                f"session {ids.get('session_id')})")

    def read_hint(self, pane: Pane, workspace: str) -> tuple[str, str]:
        return f"window {pane.window_id}", f"rex capture -w {pane.window_id} -s {pane.workspace_id or workspace}"

    def agent_read_hint(self, name: str, machine: str | None = None) -> str:
        """Rex names no agents: the lane tool's read, which finds the lane's block (on its machine too)."""
        return f"lane read {name}"

    def child_env(self) -> dict[str, str]:
        """The seam's variable naming this rex, for a process the provider starts (its runner calls rex too)."""
        return {self.cli_names[0]: self.binary()} if self.cli_names else {}
