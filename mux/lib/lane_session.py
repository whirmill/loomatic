#!/usr/bin/env python3
"""Lane session hook: record the session a lane's Codex or agy runs, for `lane suspend` (docs/mux.md).

Codex (SessionStart: `session_id`) and agy (PreInvocation: `conversationId`) hand their session to a hook, and
nowhere else a lane can read it on Rex: they write no OSC 7577 Program Resume record, and their session stores
(sqlite, by cwd and time) cannot tell two sessions in one worktree apart. Herdr's own integration reads the same
fields from the same events. The harness runs this hook from its own process, in the lane's environment
(LOOMATIC_LANE, LOOMATIC_LANE_GENERATION), so the ID it writes is the lane's own, never guessed.

    lane_session.py codex|agy   (the hook payload, JSON, on stdin)

It writes ${XDG_STATE_HOME:-~/.local/state}/lane/<lane>.session, 0600 (atomic replace):
{"v": 1, "harness", "session", "cwd", "generation", "pane_id", "at"}, only when all of these hold:
- LOOMATIC_LANE names a lane whose record here (its start record <lane>.lane, or its mirror <lane>.mirror on the
  machine it runs on) has this generation (LOOMATIC_LANE_GENERATION) and this harness as its kind; a harness of
  another kind started inside the lane (a tool running `agy` in a Codex lane) writes nothing;
- the harness is the lane's own, not one nested in it: Codex passes CODEX_THREAD_ID and agy
  ANTIGRAVITY_CONVERSATION_ID to the commands it runs, so a harness started from a lane's tool shell inherits
  its parent's ID, which differs from its own (Herdr's Codex hook applies the same test);
- the session is safe as one argv word (no option, whitespace or control character).
A newer report replaces an older one (Codex's /clear or /new starts a new session; agy reports every turn).

Outside a lane it does nothing. It never fails the harness: every error is silent and the exit status is 0;
for agy, which expects a JSON object on stdout, it always prints `{}`.
"""
from __future__ import annotations

import contextlib
import json
import os
import re
import sys
import tempfile
import time
from pathlib import Path

VERSION = 1
# harness -> (the payload field naming its session, the variable it passes to the commands it runs)
FIELDS = {"codex": ("session_id", "CODEX_THREAD_ID"), "agy": ("conversationId", "ANTIGRAVITY_CONVERSATION_ID")}
SESSION = re.compile(r"[A-Za-z0-9/~][A-Za-z0-9._:@+=/~-]{0,511}")  # mux_lane.sessions.SESSION
LANE_NAME = re.compile(r"[a-z][a-z0-9_-]{0,31}")  # mux_lane.config.LANE_NAME


def state_dir() -> Path:
    """The lane state directory, as mux_shared.lane_state_dir names it (this hook imports nothing of the mux library)."""
    return Path(os.environ.get("XDG_STATE_HOME") or Path.home() / ".local/state") / "lane"


def lane_file(lane: str, suffix: str) -> Path:
    return state_dir() / (re.sub(r"[^A-Za-z0-9_.-]", "_", lane) + suffix)


def lane_record(lane: str, generation: str) -> dict | None:
    """The lane's start record (or mirror) on this machine with this generation; None when there is none."""
    for suffix in (".lane", ".mirror"):
        try:
            data = json.loads(lane_file(lane, suffix).read_text())
        except (OSError, ValueError):
            continue
        if isinstance(data, dict) and data.get("generation") == generation:
            return data
    return None


def session_of(harness: str, payload: object, env: dict[str, str]) -> str | None:
    """The session this harness reports, when it is the lane's own harness and a safe argv word."""
    field, inherited = FIELDS[harness]
    if not isinstance(payload, dict):
        return None
    if harness == "codex" and payload.get("hook_event_name") not in (None, "SessionStart"):
        return None
    session = payload.get(field)
    if not isinstance(session, str) or not SESSION.fullmatch(session):
        return None
    parent = env.get(inherited)
    if parent and parent != session:
        return None  # a harness nested in the lane (started from its tool shell): never the lane's session
    return session


def write_private(path: Path, data: dict) -> None:
    fd, scratch = tempfile.mkstemp(dir=path.parent, prefix=f".{path.name}.", suffix=".tmp")  # mkstemp: 0600
    try:
        with os.fdopen(fd, "w") as handle:
            json.dump(data, handle)
            handle.flush()
            os.fsync(handle.fileno())
        os.replace(scratch, path)
    except BaseException:
        with contextlib.suppress(OSError):
            os.unlink(scratch)
        raise


def record(harness: str, raw: str, env: dict[str, str]) -> Path | None:
    """Write the lane's session file; the path written, or None when nothing was."""
    lane, generation = env.get("LOOMATIC_LANE") or "", env.get("LOOMATIC_LANE_GENERATION") or ""
    if not LANE_NAME.fullmatch(lane) or not generation:
        return None
    try:
        payload = json.loads(raw) if raw.strip() else None
    except ValueError:
        return None
    session = session_of(harness, payload, env)
    if session is None:
        return None
    data = lane_record(lane, generation)
    if data is None or data.get("kind") != harness:
        return None
    cwd = payload.get("cwd") if isinstance(payload.get("cwd"), str) else None
    path = lane_file(lane, ".session")
    write_private(path, {"v": VERSION, "harness": harness, "session": session, "cwd": cwd or os.getcwd(),
                         "generation": generation, "pane_id": data.get("pane_id"), "at": time.time()})
    return path


def main(argv: list[str]) -> int:
    harness = argv[1] if len(argv) == 2 and argv[1] in FIELDS else None
    try:
        raw = sys.stdin.read()
        if harness:
            record(harness, raw, dict(os.environ))
    except Exception:  # noqa: BLE001 - a hook never fails its harness
        pass
    finally:
        if harness == "agy":
            print("{}", flush=True)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
