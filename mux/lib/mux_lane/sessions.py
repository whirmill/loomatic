"""A harness session a lane resumes (`lane start --resume SESSION`, the manual path): the per-kind resume
arguments.

The shared core of `mux handoff` (mux_dispatch/handoff.py, which builds a Herdr coordinator's resume command
with resume_argv) and of `lane start --resume`. A lane's other flags (model, effort, access) come from its
start record (starting.agent_args), so a resume never widens what the lane may do. The session ID is no secret,
but it is kept out of logs, the ledger and printed plans: only the start record holds it.
"""
from __future__ import annotations

import re

# How each harness resumes one session, by ID (Pi also takes a session file path). Never --last/--continue:
# they pick the newest session in the cwd and can resume the wrong one.
RESUME_ARGS = {"claude": ("--resume",), "codex": ("resume",), "pi": ("--session",), "agy": ("--conversation",)}
SESSION = re.compile(r"[A-Za-z0-9/~][A-Za-z0-9._:@+=/~-]{0,511}")


def valid_session(session: object) -> bool:
    """A session reference safe as one argv word: no option, no whitespace or control characters."""
    return isinstance(session, str) and bool(SESSION.fullmatch(session))


def hook_session_of(data: object, record: dict) -> str | None:
    """The session in a lane session hook's <lane>.session (mux/lib/lane_session.py, read by the caller) when it
    is of this lane's start (`record`: its generation and kind) and a safe argv word; None otherwise. Used by
    `remote session` (a mirror on the lane's machine)."""
    if not isinstance(data, dict) or data.get("generation") != record.get("generation") or \
            data.get("harness") != record.get("kind") or not valid_session(data.get("session")):
        return None
    return data["session"]


def resume_argv(kind: str, session: str) -> list[str]:
    """The harness arguments that resume `session` (after the program name, before the lane's own flags)."""
    if kind not in RESUME_ARGS:
        raise ValueError(f"no resume arguments for {kind!r}")
    if not valid_session(session):
        raise ValueError("not a session reference")
    return [*RESUME_ARGS[kind], session]
