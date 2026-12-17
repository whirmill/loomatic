"""The Rex backend of a lane (docs/mux.md, "lane on Rex"): a Rex session is the workspace, a window the
tab, a block the pane.

Rex has no agent names: a lane's identity is the block ID its start record holds (a block keeps it when it
moves). The agent's state is what the harness reports with the program status protocol (OSC 7501), read
with the block's `program_status` method and followed on `rex events --all --json`:

- Claude Code reports blocked (with `kind` and the dialog text), working, done and idle; Pi working,
  error (the provider's message) and idle; Codex idle, working and done. Each writes the root record (no
  `id`); child records (an `id`: Claude's background tasks, Pi's lane and job waits) never decide a lane.
- error is a settled lane with a harness failure (the engine's `failed`), blocked carries the dialog text.
- With no root record, the block's processes and screen tell the rest: the lane runner's shell in front
  means the harness exited ("agent_not_found", as Herdr says of a pane whose agent is gone); Claude's trust
  dialog or a Codex startup dialog on screen means blocked (they come before any report); else unknown.

Stream rules (the Rex provider's RexStream, mux_rex/provider.py; RexStream here binds it to the lane): a root report is an event with its state and `updated_at`, judged as
it comes with no further rex call; a child record, or a removal naming only child ids, is no event; a
removal naming the root (`""`), no ids or an unknown shape, a process change, an exit, a closed block or a
destroyed session asks for a look (program_status, then the processes and screen). A report strictly older
than the block's last look is dropped (Rex writes nanoseconds, which datetime.fromisoformat truncates to the
microsecond: an equal one is kept). A follower that hears nothing looks again every FILE_BACKSTOP_S (60 s),
the submission check every SUBMIT_BACKSTOP_S (5 s).

The harness runs under mux_rex/lane_runner.py, started by `rex window new`: the runner waits for the start
record, runs the harness as the terminal's foreground job, and when it exits clears the program status
(Rex would keep the last report while the runner's pid lives on) and execs a login shell.

Every rex call runs through mux_rex/client.py (`spawn`, `bounded_call`) with --autostart=false (a lane never
starts a server) and is bounded like a herdr call; the errors it maps to are this module's (rex_run).
Calls naming an explicit block target (including -S HOST routes) strip REX_BLOCK and REX_SESSION so blocks in
other sessions (or moved across sessions) resolve cleanly; `whoami` and `own_pane` keep those variables.
`api call block.event` retries once after a cross-session `block inspect` when Rex reports NOT_FOUND (e.g. a
block moved to another session).

A lane on another machine (`start --machine HOST`) runs in that machine's own `lane` (forwarding.py): every rex call
here is this machine's server.
"""
from __future__ import annotations

import contextlib
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import time
from collections.abc import Iterable
from pathlib import Path
from typing import cast


import mux_shared
from mux_shared import Capability
from mux_rex import client
from mux_provider import EVENTS_UNAVAILABLE
from mux_rex import provider as rex_provider
from mux_rex.client import NOT_FOUND
from mux_rex.provider import RexProvider
# The Rex provider's status record rules and the stream's look times, re-exported for the engine and its tests.
from mux_rex.provider import (  # noqa: F401
    LOOKED, STREAM_READY_S, STREAM_REPROBE_S, looked, mapped, parse_stamp, root_status, stale, status_note,
)

from .backend import pick_workspace
from .config import (
    AGY_TRUST, CALL_S, CLAUDE_TRUST, CODEX_TRUST, FILE_BACKSTOP_S, SCREEN_TAIL, SETTLED_UNTIL, SHELLS, START_READY_S,
    SUBMIT_MS, TRUST_READY_MS,
)
from .ctx import CURRENT, stopped_with
from .errors import LaneError, StartupError
from .events import EventsUnavailable, provider_error
from .kinds import Submitted
from .state import lane_record, lane_records

# NOT_FOUND (3): rex's exit status for a target that does not exist (mux_rex.client).
REPORTED = ("working", "blocked", "idle", "done", "error")
# Between the paste of a prompt and its Enter: a TUI may still be taking in a large paste.
PASTE_SETTLE_S = mux_shared.constant("mux_lane.backend_rex.PASTE_SETTLE_S", 0.3)
# A harness that reports nothing at startup is ready once its screen has been still this long.
QUIET_READY_S = mux_shared.constant("mux_lane.backend_rex.QUIET_READY_S", 3.0)
# How long a submitted prompt has to show (a new report, or the harness exiting): SUBMIT_MS, as on Herdr.
SUBMIT_S = mux_shared.constant("mux_lane.backend_rex.SUBMIT_S", SUBMIT_MS / 1000)
READY_S = TRUST_READY_MS / 1000  # readiness, like `herdr agent start --timeout 90000`
# A submission check that hears nothing on the stream looks this often (the harness may report nothing new).
SUBMIT_BACKSTOP_S = 5.0
# The report time of each block's last look (look_time): set only when that look answered from the block's status
# report, dropped when it answered otherwise (its screen, a dialog, a harness error line, unknown, an error), so a
# state read off the screen never borrows an older report's time. LOOKED (the stream's dedup) never moves back.
LOOK_TIMES: dict[str, float] = {}
# A state wait that hears nothing on the stream looks this often (a transition the stream never carried).
LOOK_BACKSTOP_S = FILE_BACKSTOP_S
# A state wait without an event stream (rex events unavailable) looks this often.
NO_EVENTS_POLL_S = mux_shared.constant("mux_lane.backend_rex.NO_EVENTS_POLL_S", 1.0)
# What the submission of a prompt showed (the send marker's `submitted`): the harness reported
# work, stopped on a dialog or exited on it; or nothing showed within SUBMIT_S.
SUBMITTED = tuple(Submitted)
# Codex's own startup dialogs (before 0.174 they came before Codex reported any status): their headings.
CODEX_DIALOGS = (
    re.compile(r"^Trust this folder\?"),  # 0.174.0's folder trust (reported blocked too, id "startup/trust")
    re.compile(r"Do you trust the (?:contents|files) of this (?:directory|folder)\??", re.I),
    re.compile(r"\bHooks? need(?:s)? review\b", re.I),
    re.compile(r"allow Codex to work in this folder", re.I),
)
# agy (1.5.25) reports blocked kind=auth "Sign in required" at every start, about 0.2 s in, before it signs in
# with its saved login; its screen's last line is then its "Signing in..." spinner. The next report supersedes
# it: idle once signed in, or its next dialog (workspace trust, first-run setup). Seen as long as a token refresh.
AGY_SIGNING_IN = re.compile(r"\bSigning in\.\.\.")


class RexError(LaneError):
    def __init__(self, message: str, status: int = 1, code: str = "") -> None:
        super().__init__(message)
        self.status = status
        self.code = code or ("agent_not_found" if status == NOT_FOUND else f"exit {status}")


def rex_bin() -> str:
    """LANE_REX, else MUX_SERVICE_REX, else rex on PATH, else the one inside
    Rex.app."""
    found = client.find_rex(("LANE_REX", "MUX_SERVICE_REX"))
    if found:
        return found
    raise LaneError("rex not found: install Rex, or set LANE_REX to its CLI")


def rex_run(*args: str, timeout: float | None = None, keep_scope: bool = False,
            binary: str | None = None, extra: tuple[str, ...] = ()) -> str:
    """One bounded rex call to this machine's server: its stdout, or RexError (status 3: not found;
    rex_unresponsive past the bound). Strips REX_BLOCK/REX_SESSION on explicit block targets; `keep_scope=True`
    preserves them (used by `own_pane`). `binary`: this rex, not rex_bin()'s (a provider's seam); `extra`: global
    options (a provider call's own bound, `--timeout=3s`)."""
    route = list(extra)
    binary = binary or rex_bin()
    name = client.call_name(args)
    try:
        call, stdout, stderr = client.bounded_call(binary, *args, timeout=timeout or CALL_S, route=route,
                                                   keep_scope=keep_scope, running=CURRENT)
    except subprocess.TimeoutExpired:
        raise RexError(f"rex {name} failed (rex_unresponsive)", 1, "rex_unresponsive") from None
    except OSError as error:
        raise RexError(f"rex {name}: {error}", 1, str(error)) from None
    stopped_with(call)
    if call.returncode != 0:
        detail = client.first_line(stderr, call.returncode)[:200]
        code = "agent_not_found" if call.returncode == NOT_FOUND else detail
        raise RexError(f"rex {name} failed ({code})", call.returncode, code)
    return stdout


def rex_json(*args: str, timeout: float | None = None, keep_scope: bool = False) -> dict:
    text = rex_run(*args, timeout=timeout, keep_scope=keep_scope)
    return client.parse_object(
        text, lambda: RexError(f"rex {client.call_name(args)}: output is not JSON", 1, "bad_json"))


def collapse(text: str) -> list[str]:
    """Screen lines with runs of spaces collapsed (status lines are padded to the terminal width)."""
    return [" ".join(line.split()) for line in text.splitlines() if line.strip()]


def codex_dialog(lines: list[str]) -> str | None:
    """A Codex startup dialog on screen (folder trust, hook review): its heading line, else None."""
    for line in lines:
        if any(pattern.search(line) for pattern in CODEX_DIALOGS):
            return line
    return None


UNREAD = object()  # look(): no status record read yet

def sign_in_record(record: dict, kind: str | None) -> bool:
    """agy's root report that it has no session yet (blocked, kind auth): at startup, while it signs in."""
    return kind == "agy" and record.get("state") == "blocked" and record.get("kind") == "auth"


def signing_in(lines: list[str]) -> bool:
    """agy's sign-in spinner is the screen's last line: it is still signing in with its saved login."""
    tail = [line for line in lines[-SCREEN_TAIL:] if line.strip()]
    return bool(tail) and AGY_SIGNING_IN.search(tail[-1]) is not None


def gone_in(process: dict) -> bool:
    """The runner's shell is the block's foreground (its harness exited and the runner exec'd a login shell), or
    the block has no process left and a last exit (Rex keeps an exited block open with close_on_exit false)."""
    child, front = process.get("child") or {}, process.get("foreground") or {}
    if not child.get("pid") and process.get("last_exit") is not None:
        return True
    return bool(child.get("pid")) and child.get("pid") == front.get("pid") and front.get("name") in SHELLS


def runner_in(process: dict) -> bool:
    """The block's child is no longer a shell: Rex's --interactive login shell exec'd the runner."""
    child = process.get("child") or {}
    return bool(child.get("pid")) and child.get("name") not in SHELLS


def running_in(process: dict) -> bool:
    """Something other than the runner holds the terminal: the harness (the runner's foreground job)."""
    child, front = process.get("child") or {}, process.get("foreground") or {}
    return bool(front.get("pid")) and front.get("pid") != child.get("pid")


def runner_said(lines: list[str], name: str) -> bool:
    """The runner's own line after its harness exited (mux_rex/lane_runner.py) is among `lines`."""
    return any(line.startswith(f"lane {name}: ") and line.rstrip().endswith("this is the lane's shell")
               for line in lines)


def dialog_in(lines: list[str], kind: str | None) -> str | None:
    """A startup dialog on these screen lines when nothing reports: Claude's, agy's or Codex's trust dialog, a
    Codex dialog."""
    lines = lines[-SCREEN_TAIL:]  # the screen, not the scrollback above it
    if not lines:
        return None
    if kind in (None, "claude") and CLAUDE_TRUST.find(lines):
        return "Claude Code's workspace-trust dialog"
    if kind in (None, "agy") and AGY_TRUST.find(lines):
        return "Antigravity's workspace-trust dialog"
    if kind in (None, "codex") and CODEX_TRUST.find(lines):
        return "Codex's folder-trust dialog"
    if kind in (None, "codex") and (heading := codex_dialog(lines)):
        return heading
    return None


RUNNER = ""  # the lane runner to start, "" for the one beside this package (runner_path)


def runner_path() -> Path:
    """mux_rex/lane_runner.py: RUNNER (a module constant only the test kit sets), else next to this package
    (repository or installed)."""
    named = mux_shared.constant("mux_lane.backend_rex.RUNNER", RUNNER)
    if named:
        return Path(named)
    here = Path(__file__).resolve()
    candidate = here.parents[1] / "mux_rex/lane_runner.py"  # ~/.local/lib/mux or mux/lib, beside mux_lane
    if candidate.is_file():
        return candidate
    raise LaneError("mux_rex/lane_runner.py not found: sync the mux component (Loomatic bootstrap)")


class RexStream(rex_provider.RexStream):
    """The Rex provider's `rex events` stream (mux_rex.provider.RexStream: its rules) bound to the lane being worked
    on: rex_bin()'s rex (this machine's server), ctx.CURRENT (a stop
    signal ends it with its caller), a `whoami` through rex_run as its probe; its failures are EventsUnavailable."""

    error = staticmethod(provider_error)
    running = CURRENT

    def __init__(self, blocks: list[str], binary: str | None = None) -> None:
        """`binary`: the rex to run, else rex_bin()'s."""
        try:
            rex = binary or rex_bin()
        except LaneError as error:
            raise provider_error(f"rex events: {error}", EVENTS_UNAVAILABLE) from None
        super().__init__(blocks, rex, provider_error, route=(), running=CURRENT,
                         probe=lambda: rex_run("whoami", "--json", timeout=10, binary=binary))


class LaneClient(client.Client):
    """The Rex provider's client on the lane's transport (rex_run): the lane's route (`-S HOST` for a lane on a Rex
    host), ctx.CURRENT, the lane's bound and its errors (RexError, with rex's status), for the provider primitives
    RexBackend inherits from RexProvider."""

    def run(self, *args: str, timeout: float = client.DEFAULT_TIMEOUT_S, keep_scope: bool = False,
            route: Iterable[str] = ()) -> str:
        return rex_run(*args, timeout=timeout, keep_scope=keep_scope, extra=tuple(route))


class RexBackend(RexProvider):
    """The lane engine's Rex provider (mux_provider.LaneProvider): RexProvider's primitives on the lane's transport
    (LaneClient), and a lane's agent as this module's docstring describes it."""

    unresponsive = "rex_unresponsive"
    restores_identity = False  # the block ID is the identity: `send` needs no look before its own

    def __init__(self) -> None:
        super().__init__("lane", provider_error)
        self.client = LaneClient(self.client.names, self.client.missing, self._raise)

    def binary(self) -> str:
        return rex_bin()

    # identity ---------------------------------------------------------------------------------------

    def own_pane(self) -> dict:
        block = os.environ.get("REX_BLOCK")
        if not block:
            raise LaneError("cannot find your own Rex block: REX_BLOCK is unset (not in a Rex terminal). Pass "
                            "--workspace <session> from `rex ls`.")
        try:
            info = rex_json("block", "inspect", block, "--json", keep_scope=True)
        except LaneError as error:
            raise LaneError(f"cannot find your own Rex block: REX_BLOCK={block} ({error}). Pass --workspace "
                            "<session> from `rex ls`.") from None
        row = info.get("block") or {}
        return {"pane_id": row.get("block_id") or block, "tab_id": row.get("window_id"),
                "workspace_id": info.get("session_id"), "label": row.get("label")}

    def resolve_workspace(self, target: str) -> str:
        """`--workspace`: the ID of the Rex session with that ID or label (on the Rex host, if any): a label kept as
        the lane's workspace_id would fail every later call that needs a session ID."""
        rows = rex_json("ls", "--json").get("sessions") or []
        return pick_workspace(rows, target, "session_id", "Rex session", "rex ls")

    def panes(self, timeout: float | None = None) -> list[dict]:
        """Every block of every session (a lane's block may be moved to another session); `local`: this
        machine's server, not the lane's host. `timeout` bounds `rex ls` and every `block ls` together: each call
        gets what is left of it (CALL_S at most), and none is made once it is spent (rex_unresponsive)."""
        deadline = None if timeout is None else time.monotonic() + timeout

        def bound(call: str) -> float | None:
            if deadline is None:
                return None
            left = deadline - time.monotonic()
            if left <= 0.05:
                raise RexError(f"rex {call} failed (rex_unresponsive)", 1, "rex_unresponsive")
            return min(CALL_S, left)

        rows: list[dict] = []
        for session in rex_json("ls", "--json", timeout=bound("ls")).get("sessions") or []:
            if not isinstance(session, dict) or not session.get("session_id"):
                continue
            try:
                found = rex_json("block", "ls", "-s", str(session["session_id"]), "--json", "--short=false",
                                 timeout=bound("block ls"))
            except RexError as error:
                if error.status == NOT_FOUND:
                    continue  # the session ended meanwhile
                raise
            rows += [{"pane_id": row.get("block_id"), "label": row.get("label")}
                     for row in found.get("blocks") or [] if isinstance(row, dict)]
        return rows

    # blocks and records -----------------------------------------------------------------------------

    def block_of(self, target: str, record: dict | None = None) -> tuple[str | None, dict]:
        """The block a lane name or block ID stands for, with the lane's record (empty when none). A record
        the caller passes is the lane's: no record is read or listed again (for a block ID even an empty one,
        the answer of an earlier call for a block with no lane record)."""
        if target.startswith("block:"):
            if record is not None:
                return target, record
            return target, next((data for _, data in lane_records() if data.get("pane_id") == target), {})
        record = record if record else lane_record(target)
        if record.get("backend") == "rex" and isinstance(record.get("pane_id"), str):
            return record["pane_id"], record
        return None, record

    def status(self, block: str) -> dict | None:
        """The block's root status record now (one program_status call); its time is the block's last look."""
        found = root_status(rex_json("block", "call", "-b", block, "program_status"))
        looked(block, found)
        return found

    def process(self, block: str) -> dict:
        """The block's processes (one `process` call): its child (the runner) and foreground job."""
        return rex_json("block", "call", "-b", block, "process")

    def harness_gone(self, block: str) -> bool:
        """The block's harness exited (gone_in)."""
        return gone_in(self.process(block))

    def runner_up(self, block: str) -> bool:
        """The runner runs (runner_in). Until then a shell in front is Rex's login shell reading its startup
        files (a second or more with a heavy ~/.zshrc), not the runner's shell after its harness exited."""
        return runner_in(self.process(block))

    def runner_said_exit(self, block: str, name: str) -> bool:
        """The runner's own line after its harness exited (mux_rex/lane_runner.py) is on the screen."""
        return runner_said(self.capture_lines(block) or [], name)

    def harness_running(self, block: str) -> bool:
        return running_in(self.process(block))

    def capture_lines(self, block: str) -> list[str] | None:
        try:
            return collapse(rex_run("capture", "-b", block, "--trim", "--unwrap"))
        except LaneError:
            return None

    # agents -----------------------------------------------------------------------------------------

    def look(self, lane: str, *, restore: bool = True, record: dict | None = None,
             found: dict | None | object = UNREAD) -> tuple[str | None, str | None, str | None, str | None]:
        """(block, state, error, note) of the lane's harness now (note: its error message or dialog text).
        `found`: the block's root status record a caller has just read (status), not asked again."""
        block, record = self.block_of(lane, record)
        if not block:
            return None, None, "agent_not_found", None
        LOOK_TIMES.pop(block, None)  # until this look answers from a report
        try:
            if found is UNREAD:
                found = self.status(block)
            if found:
                state, note = mapped(cast(dict, found))
                if state:
                    stamp = parse_stamp(cast(dict, found).get("updated_at"))
                    if stamp is not None:
                        LOOK_TIMES[block] = stamp.timestamp()
                    return block, state, None, note
            if self.harness_gone(block):
                return None, None, "agent_not_found", None
            screen = self.capture_lines(block) or []
        except RexError as error:
            return None, None, error.code, None
        if dialog := dialog_in(screen, record.get("kind")):
            return block, "blocked", None, dialog
        from .engine import harness_error  # the engine imports the backends' api
        if failure := harness_error(screen):
            # A harness that reports nothing, settled on its own error line: idle with that failure, as Rex's error
            # report reads (mapped), so a wait judges it FAILED and a close takes it as settled (#221).
            return block, "idle", None, failure
        return block, "unknown", None, None

    def look_time(self, pane: str) -> float | None:
        """The `updated_at` of the root report the block's last look answered from, as a Unix epoch; None when that
        look answered otherwise (a harness error line on its screen is now, never a report from before the send)."""
        return LOOK_TIMES.get(pane)

    def restore_identity(self, lane: str, record: dict | None = None) -> bool:
        return False  # the block ID is the identity: nothing to give back

    def agent_name(self, pane: str) -> str | None:
        """The lane recorded in this block (Rex names no agents)."""
        return next((lane for lane, data in lane_records() if data.get("pane_id") == pane), None)

    def named_agent(self, name: str) -> str | None:
        return None  # no agent names on Rex: the start record is the only registry

    def wait_state(self, target: str, until: tuple[str, ...] | None, timeout_ms: int) -> tuple[str | None, str | None]:
        """Until the harness is in one of `until` (None: settled): (state, None, or the dialog text when
        blocked; "failed" with the harness error on a settled wait, as the engine judges it) or (None, error):
        timeout, pane_gone, rex_unresponsive.

        One look after subscribing; then each root report on the stream is judged as it comes (no rex call),
        a change that is no report (a root removal, a process change, an exit, a close) looks again, and so
        does LOOK_BACKSTOP_S of silence. Without the stream it looks every NO_EVENTS_POLL_S (1 s)."""
        settled = until is None
        until = until or SETTLED_UNTIL
        block, record = self.block_of(target)
        if not block:
            return None, "pane_gone"
        deadline = time.monotonic() + timeout_ms / 1000
        try:
            stream: RexStream | None = RexStream([block])
        except EventsUnavailable:
            stream = None
        try:
            look, backstop = True, 0.0
            state: str | None = None
            note: str | None = None
            while True:
                if look:
                    _, state, error, note = self.look(block, record=record)
                    if error:  # a gone harness or block is the wait's pane_gone, as a follower reports it
                        return None, "pane_gone" if error == "agent_not_found" else error
                    look, backstop = False, time.monotonic() + LOOK_BACKSTOP_S
                if state in until or (state == "blocked" and "working" in until):
                    # A wait for work ends on a dialog too: a blocked harness never resumes by itself.
                    if state == "blocked":
                        return state, note
                    if settled and note:  # a harness error (Pi's): settled, but failed (waiting.py)
                        return "failed", note
                    return state, None
                now = time.monotonic()
                left = deadline - now
                if left <= 0:
                    return None, "timeout"
                if stream is None:
                    time.sleep(min(NO_EVENTS_POLL_S, left))
                    look = True
                    continue
                try:
                    event = stream.next(min(left, max(0.0, backstop - now)))
                except EventsUnavailable:
                    stream.close()
                    stream, look = None, True
                    continue
                if event is None:
                    look = time.monotonic() >= backstop
                elif event.kind == "state" and event.state:
                    state, note = event.state, event.note
                else:
                    look = True
        finally:
            if stream is not None:
                stream.close()

    def paste(self, block: str, text: str, session: str | None) -> None:
        """Paste `text` into `block` via `api call block.event`. On NOT_FOUND (e.g. the block moved to
        another session), inspect the block cross-session and retry once with its current session."""
        payload = {"session_id": session, "block_id": block,
                   "event": {"type": "paste", "payload": {"text": text}}}
        try:
            rex_run("api", "call", "block.event", json.dumps(payload))
        except RexError as error:
            if error.status != NOT_FOUND:
                raise
            fresh = rex_json("block", "inspect", block, "--json").get("session_id")
            if not fresh or fresh == session:
                raise
            payload["session_id"] = fresh
            rex_run("api", "call", "block.event", json.dumps(payload))

    def submit(self, lane: str, text: str) -> tuple[str | None, str, str | None]:
        """Paste the prompt into the harness, press Enter, and see it start working (or stop on a dialog):
        (blocking message or None, note for the outcome, what the submission showed: SUBMITTED, None when
        nothing was sent; a failure from the paste on is unconfirmed: its text may have gone in)."""
        block, record = self.block_of(lane)
        if not block:
            return f"Rex lane {lane}: the prompt failed (agent_not_found). Inspect the lane and its pane.", "", None
        # One program_status call when the root record answers (the look's first step); no look before it (cli.py:
        # Rex restores no identity), the session from the start record.
        try:
            before = self.status(block)
        except RexError as failure:
            return f"Rex lane {lane}: the prompt failed ({failure.code}). Inspect the lane and its pane.", "", None
        state, note = mapped(before) if before else (None, None)
        if not state:  # the look goes on from that record (its processes, then its screen): no second status call
            _, state, error, note = self.look(block, record=record, found=before)
            if error:
                return f"Rex lane {lane}: the prompt failed ({error}). Inspect the lane and its pane.", "", None
        if state == "blocked":
            return (f"Rex lane {lane} is waiting on a dialog, nothing was sent. Read the dialog in full."
                    + (f" It says: {note[:300]!r}." if note else "")), "", None
        try:
            session = record.get("workspace_id") or rex_json("block", "inspect", block, "--json").get("session_id")
            stream: RexStream | None
            try:
                stream = RexStream([block])
            except EventsUnavailable:
                stream = None
        except RexError as failure:
            return f"Rex lane {lane}: the prompt failed ({failure.code}). Inspect the lane and its pane.", "", None
        try:
            self.paste(block, text, session)
            time.sleep(PASTE_SETTLE_S)
            rex_run("send-key", "-b", block, "enter")
            state = self.await_submitted(block, record, before, stream)
        except RexError as failure:  # from the paste on, its text may have gone in: unconfirmed, never "not sent"
            return (f"Rex lane {lane}: the prompt failed ({failure.code}) once its text was going in; it may still "
                    "have been delivered: inspect the lane before resending.", "", "unconfirmed")
        finally:
            if stream is not None:
                stream.close()
        if state:
            return None, "", state
        return (None, " The submission showed no activity (timeout); it may still have been delivered: inspect "
                "before resending.", "unconfirmed")

    def await_submitted(self, block: str, record: dict, before: dict | None, stream: RexStream | None) -> str | None:
        """What the submission showed within SUBMIT_S: "working" (a report of work, or any other root report
        made after the paste), "blocked" (a dialog) or "exited" (it took the prompt and ended); None when
        nothing showed.

        With the stream (subscribed before the paste) the stream rules apply: a root report decides at once
        with no rex call (one strictly older than the last look, `before`, is dropped), a change that is no
        report looks (program_status, then the processes), and so does SUBMIT_BACKSTOP_S of silence. Without
        it program_status is polled every half second. Both paths judge alike: working or blocked decides
        whatever its time; any other root report confirms only when strictly newer than `before` (an equal
        time is `before` itself, delivered after the subscription, as a look would read it again)."""
        deadline = time.monotonic() + SUBMIT_S
        stamp = (before or {}).get("updated_at")
        parsed = parse_stamp(stamp)
        look = stream is None
        while True:
            if look:
                look = False
                found = self.status(block)
                if found:
                    mine = parse_stamp(found.get("updated_at"))
                    newer = mine > parsed if mine and parsed else found.get("updated_at") != stamp
                    if found.get("state") == "blocked":
                        return "blocked"
                    if found.get("state") == "working" or newer:
                        return "working"
                elif self.harness_gone(block):
                    return "exited"  # it took the prompt and ended (its runner cleared the status)
            left = deadline - time.monotonic()
            if left <= 0:
                return None
            if stream is None:
                time.sleep(min(0.5, left))
                look = True
                continue
            try:
                event = stream.next(min(left, SUBMIT_BACKSTOP_S))
            except EventsUnavailable:
                stream.close()
                stream, look = None, True
                continue
            if event is not None and event.kind == "state" and event.state:
                if event.state in ("working", "blocked"):
                    return event.state
                if event.updated_at is None or parsed is None or event.updated_at > parsed:
                    return "working"  # another root report made after the paste
                continue  # `before` again (the same time): no news and no look
            look = True  # a change that is no report, or the backstop

    def screen_lines(self, name: str) -> list[str] | None:
        block, _ = self.block_of(name)
        return self.capture_lines(block) if block else None

    def screen_text(self, lane: str, lines: int | None) -> tuple[str | None, str | None]:
        block, _ = self.block_of(lane)
        if not block:
            return None, "agent_not_found"
        try:
            text = rex_run("capture", "-b", block, "--trim", "--unwrap")
        except RexError as error:
            return None, error.code
        if lines:
            text = "\n".join(text.splitlines()[-lines:]) + "\n"
        return text, None

    def send_keys(self, pane: str, *keys: str) -> None:
        """Press `keys` in the lane's block (`pane`: a block ID, or the lane's name)."""
        block, _ = self.block_of(pane)
        if not block:
            raise LaneError(f"rex send-key failed (agent_not_found): no Rex block recorded for {pane}")
        for key in keys:  # one key per call: rex send-key takes a single key
            rex_run("send-key", "-b", block, key)

    def shell_pid(self, pane: str) -> int:
        """The lane runner's pid (the block's child): the harness is its direct child, as below a Herdr pane shell."""
        return int((rex_json("block", "call", "-b", pane, "process").get("child") or {})["pid"])

    # lifecycle --------------------------------------------------------------------------------------

    def workspace_label(self, session: str | None) -> str | None:
        """The label of this machine's Rex session `session` (a forwarded start opens its lane in the session labeled
        so on the target), None when it has none or is not listed."""
        if not session:
            return None
        with contextlib.suppress(LaneError):
            return next((str(row.get("label")) for row in rex_json("ls", "--json").get("sessions") or []
                         if isinstance(row, dict) and row.get("session_id") == session and row.get("label")), None)
        return None

    def host_session(self, label: str | None) -> tuple[str, dict | None]:
        """This machine's session for a forwarded start (the coordinator's session label, else "lanes"): (its ID,
        None), or (its label, {"create_session": label}) when there is none, which open_lane creates with the lane's
        window as its first, without focus (no idle shell is left behind)."""
        project = label or "lanes"
        found = next((row["session_id"] for row in rex_json("ls", "--json").get("sessions") or []
                      if isinstance(row, dict) and row.get("label") == project and row.get("session_id")), None)
        return (str(found), None) if found else (project, {"create_session": project})

    def open_lane(self, name: str, workspace: str, cwd: str, created: dict | None, *, moved_cwd: bool,
                  env: dict[str, str], argv: list[str], generation: str) -> dict:
        """The lane's window (labeled after the lane) running the lane runner, which waits for the start record
        before it runs the harness. env reaches the harness through Rex (`--env`, stored with the terminal:
        never secrets).

        The runner, its Python and the harness are this machine's (a start forwarded here runs here too); the
        runner refuses to start the harness anywhere but cwd (Rex starts a terminal in the home directory when -c
        names no directory)."""
        env = {**env, **mux_shared.lane_marks({"_GENERATION": generation})}  # which start of that name this block is
        # The test kit's constants (its seam, mux_shared.constant: the runner's START_READY_S among them), only while
        # its marker is set: Rex starts the window with none of this environment.
        seam = (mux_shared.TEST_CONSTANTS, mux_shared.TEST_MARKER)
        forward = {key: os.environ.get(key) for key in seam} if all(os.environ.get(key) for key in seam) else {}
        if not Path(cwd).is_dir():
            raise LaneError(f"{cwd} is not a directory (Rex would start the lane in your home directory)")
        # The CLI the login check ran (this PATH), not whatever the login shell there finds first.
        python, runner, argv = sys.executable, str(runner_path()), [shutil.which(argv[0]) or argv[0], *argv[1:]]
        # where the runner finds the record
        forward = {"XDG_STATE_HOME": os.environ.get("XDG_STATE_HOME"), **forward}
        flags = [flag for key, value in env.items() for flag in ("--env", f"{key}={value}")]
        for key, value in forward.items():
            if value:
                flags += ["--env", f"{key}={value}"]
        # Isolated (-I), here and on a Rex host alike: no PYTHON* variable of the shell Rex starts (PYTHONPATH's
        # sitecustomize, PYTHONPYCACHEPREFIX, a user site) reaches the runner (issue #130).
        command = ["--", python, "-I", "-B", runner, name, "--generation", generation, "--cwd", cwd, "--", *argv]
        session = (created or {}).get("create_session")
        if session:
            made = rex_json("new", str(session), "--window", name, "-c", cwd, "--interactive", "--json", *flags, *command)
            first = (made.get("initial_windows") or [{}])[0]
            opened = {"window_id": first.get("window_id"), "block_ids": first.get("block_ids"),
                      "session_id": made.get("session_id")}
        else:
            opened = rex_json("window", "new", name, "-s", workspace, "-c", cwd, "--focus=false", "--interactive",
                              "--json", *flags, *command)
        block = str((opened.get("block_ids") or [""])[0])
        if not block:
            raise LaneError("rex window new returned no block")
        result = {"tab": {"tab_id": opened.get("window_id")}, "root_pane": {"pane_id": block},
                  **({"workspace_id": opened["session_id"]} if opened.get("session_id") else {})}
        try:
            rex_run("block", "rename", block, name)
        except LaneError:
            with contextlib.suppress(LaneError):
                rex_run("block", "close", block)
            raise
        return result

    def start_agent(self, name: str, kind: str, pane: str, env: dict[str, str], argv: list[str]) -> None:
        """The runner starts the harness once the record is there: wait until it reports (or, reporting
        nothing at startup, its screen is still), LaneError "agent_not_ready" on a startup dialog, "login_required"
        when agy stays signed out. agy's report that it is signing in (sign_in_record) is no dialog while its
        screen shows the sign-in (signing_in): the round waits for its next report. A report of `error`, or a screen
        it calls ready that ends on its harness's error line, is StartupError (the start judges it, #221).

        Each round asks program_status, and while nothing reports one `process` and one `capture`:
        the processes tell running, exited and the runner up, the one screen the runner's exit line, a startup
        dialog and the stillness. A round comes on each event of the block, at least every half second."""
        deadline = time.monotonic() + START_READY_S + READY_S
        try:
            stream: RexStream | None = RexStream([pane])
        except EventsUnavailable:
            stream = None
        seen_harness = False
        runner_seen = False  # a shell in front before the runner ran is the login shell starting, not an exit
        still: tuple[str, float] | None = None
        process: dict = {}
        screen: list[str] = []
        try:
            while True:
                signing = False
                try:
                    found = self.status(pane)
                    # Why a harness is blocked (agy's sign-in, kind auth) is a Rex capability (docs/mux.md).
                    if found and Capability.AGENT_BLOCKED_KIND in self.capabilities and sign_in_record(found, kind):
                        # agy's report before it signs in at startup: no dialog while its screen shows the sign-in.
                        # With the spinner gone the same report (read again: it may have just signed in) is a
                        # login blocker for the user; a newer report is judged as any other.
                        if signing_in(self.capture_lines(pane) or []):
                            signing = True
                        else:
                            again = self.status(pane)
                            if again and sign_in_record(again, kind):
                                if again.get("updated_at") == found.get("updated_at"):
                                    raise LaneError(f"{name}: agy is not signed in ({status_note(again)}) "
                                                    "(login_required)")
                                signing = True
                            found = again
                    if found and not signing:
                        state, note = mapped(found)
                        if state == "blocked":
                            raise LaneError(f"{name} stopped on a dialog ({note or 'blocked'}) (agent_not_ready)")
                        if found.get("state") == "error":  # no readiness: its error, for the start to judge (#221)
                            raise StartupError(name, note or "error")
                        if state:
                            self.startup_error(name, self.capture_lines(pane) or [])
                            return
                    process = self.process(pane)
                    screen = self.capture_lines(pane) or []
                    if running_in(process):
                        seen_harness = True
                    elif gone_in(process) and (runner_seen or seen_harness or runner_said(screen, name)):
                        # Before the harness runs the block's child is the runner (python), never a shell:
                        # a shell in front means the harness ran and exited, however quickly.
                        tail = (screen or ["(empty screen)"])[-1]
                        raise LaneError(f"{name}: its {kind} exited at startup; its screen ends with {tail[:200]!r}")
                    elif not runner_seen:
                        runner_seen = runner_in(process)
                    if dialog_in(screen, kind):
                        raise LaneError(f"{name} stopped on a startup dialog (agent_not_ready)")
                    if signing:
                        still = None  # a still screen is no readiness while agy signs in: its report tells
                    elif seen_harness:
                        digest = hashlib.sha256("\n".join(screen).encode()).hexdigest()
                        now = time.monotonic()
                        if not screen or still is None or still[0] != digest:
                            still = (digest, now)
                        elif now - still[1] >= QUIET_READY_S:
                            self.startup_error(name, screen)
                            return  # a harness that reports nothing until its first turn
                except RexError as error:
                    if error.status == NOT_FOUND:
                        raise LaneError(f"{name}: its block closed at startup (the runner found no start record, "
                                        "its working directory was not the lane's, or the window was closed)") from None
                    raise
                left = deadline - time.monotonic()
                if left <= 0:
                    if gone_in(process):  # it may have exited before the runner was ever seen (the last round's look)
                        tail = (screen or ["(empty screen)"])[-1]
                        raise LaneError(f"{name}: its {kind} exited at startup; its screen ends with {tail[:200]!r}")
                    if signing:
                        raise LaneError(f"{name}: agy was still signing in after {READY_S:g} s (timeout)")
                    raise LaneError(f"{name}: not ready within {READY_S:g} s (timeout)")
                if stream is not None:
                    try:
                        stream.next(min(left, 0.5))
                        continue
                    except EventsUnavailable:
                        stream.close()
                        stream = None
                time.sleep(min(0.5, left))
        finally:
            if stream is not None:
                stream.close()

    @staticmethod
    def startup_error(name: str, screen: list[str]) -> None:
        """StartupError when the screen a start called ready ends on its harness's error line (engine.harness_error),
        such as a quota banner drawn before any prompt (#221)."""
        from .engine import harness_error  # the engine imports the backends' api
        if failure := harness_error(screen):
            raise StartupError(name, failure)

    def close_lane(self, pane: str) -> None:
        """Close the lane's block, verified gone; "(pane_not_found)" for one already gone."""
        try:
            rex_json("block", "inspect", pane, "--json")
        except RexError as error:
            if error.status == NOT_FOUND:
                raise LaneError("rex block close failed (pane_not_found)") from None
            raise
        rex_run("block", "close", pane)
        try:
            rex_json("block", "inspect", pane, "--json")
        except RexError as error:
            if error.status == NOT_FOUND:
                return
            raise
        raise LaneError(f"rex block close {pane}: the block is still open")

    def notice(self, title: str, body: str, *, sound: bool = True, timeout: float | None = None) -> str | None:
        """Rex has no notification call: the notice is an OSC 9 notification on the caller's terminal (its Rex
        block, mux_shared.terminal_notice), and a line on stderr. None when a terminal took it, else why not (the
        stderr line is all there is; the retired lane guard's spool is gone)."""
        shown = mux_shared.terminal_notice(f"{title}: {body}")
        print(f"notice: {title}: {' '.join(body.split())[:500]}", file=sys.stderr)
        return None if shown else "no Rex terminal took it (stderr only)"

    # events -----------------------------------------------------------------------------------------

    def events_unavailable(self) -> str | None:
        try:
            rex_bin()
        except LaneError as error:
            return str(error)
        return None

    def check_events(self) -> None:
        if (reason := self.events_unavailable()) is not None:
            raise provider_error(reason, EVENTS_UNAVAILABLE)

    def events(self, panes: list[str]) -> RexStream:
        """The lane's `rex events` stream (RexStream: on its route, its failures EventsUnavailable)."""
        return RexStream(panes)

