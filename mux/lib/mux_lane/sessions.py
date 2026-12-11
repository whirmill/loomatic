"""A harness session a lane resumes (`lane start --resume`, `lane suspend`/`lane resume`): the
per-kind resume arguments, and the session ID read back from a resume command.

The shared core of `mux handoff` (mux_dispatch/handoff.py, which builds a Herdr coordinator's resume command
with resume_argv) and of lane suspend/resume (suspend.py). A lane's other flags (model, effort, access) never
come from a reported command: they come from its start record (starting.agent_args), so a resume never widens
what the lane may do. The session ID is no secret, but it is kept out of logs, the ledger and printed plans:
only the start record (and the suspend snapshot, 0600) hold it.
"""
from __future__ import annotations

import re
from pathlib import Path

# How each harness resumes one session, by ID (Pi also takes a session file path). Never --last/--continue:
# they pick the newest session in the cwd and can resume the wrong one.
RESUME_ARGS = {"claude": ("--resume",), "codex": ("resume",), "pi": ("--session",), "agy": ("--conversation",)}
# The flags a reported command may carry the session under, per kind (Claude's -r, agy's --resume alias).
SESSION_FLAGS = {"claude": ("--resume", "-r"), "pi": ("--session",), "agy": ("--conversation", "--resume", "-r")}
SESSION = re.compile(r"[A-Za-z0-9/~][A-Za-z0-9._:@+=/~-]{0,511}")
ALIASES = {"claude": "claude", "claude-code": "claude", "codex": "codex", "pi": "pi", "agy": "agy",
           "antigravity": "agy", "antigravity-cli": "agy", "antigravity_cli": "agy"}


def valid_session(session: object) -> bool:
    """A session reference safe as one argv word: no option, no whitespace or control characters."""
    return isinstance(session, str) and bool(SESSION.fullmatch(session))


def hook_session_of(data: object, record: dict) -> str | None:
    """The session in a lane session hook's <lane>.session (mux/lib/lane_session.py, read by the caller) when it
    is of this lane's start (`record`: its generation and kind) and a safe argv word; None otherwise. Shared by
    suspend (a lane here) and `remote session` (a mirror on the lane's machine)."""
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


def harness_kind(program: object) -> str | None:
    """A program name or path (`claude`, `/opt/.../codex`, `antigravity-cli`) as a lane kind; None if none."""
    if not isinstance(program, str) or not program.strip():
        return None
    return ALIASES.get(Path(program.strip()).name.lower())


def session_from_command(kind: str, command: object) -> str | None:
    """The session ID in a reported resume command (Rex's program_resume_records `command`), for `kind`.

    Works on a lane's `wrapped` record too: Rex marks a harness under the lane runner untrusted
    (untrusted_reason "wrapped") and keeps its command, which still names the session. Only the ID is
    taken; every other word of the command is ignored."""
    if not isinstance(command, list) or not command or not all(isinstance(word, str) for word in command):
        return None
    words = command[1:]
    if kind == "codex":  # `codex resume [OPTIONS] [SESSION_ID]`: past its boolean --all; --last or another
        rest = words[words.index("resume") + 1:] if "resume" in words else []  # option: no ID read
        while rest[:1] == ["--all"]:
            rest = rest[1:]
        found = rest[0] if rest else None
        return found if valid_session(found) else None
    flags = SESSION_FLAGS.get(kind, ())
    for at, word in enumerate(words):
        if word == "--":
            break
        if word in flags and at + 1 < len(words):
            return words[at + 1] if valid_session(words[at + 1]) else None
        flag, eq, value = word.partition("=")
        if eq and flag in flags:
            return value if valid_session(value) else None
    return None


def session_from_records(kind: str, records: object) -> str | None:
    """The session of `kind` in a block's program_resume_records: the chosen record first, then any record of
    that program. Untrusted (wrapped) records count: the flags are rebuilt from the start record anyway."""
    rows = [row for row in records if isinstance(row, dict)] if isinstance(records, list) else []
    rows.sort(key=lambda row: row.get("chosen") is not True)
    for row in rows:
        program = harness_kind(row.get("program")) or harness_kind((row.get("command") or [None])[0]
                                                                   if isinstance(row.get("command"), list) else None)
        if program == kind and (found := session_from_command(kind, row.get("command"))):
            return found
    return None


def manual_resume(kind: str, cwd: str | None) -> str:
    """The command a person runs to resume a lane's session by hand."""
    where = f"in {cwd}: " if cwd else ""
    return where + {"claude": "claude --resume <session-id>", "pi": "pi --session <session-id-or-path>",
                    "codex": "codex resume <session-id> (or `codex resume` for the picker)",
                    "agy": "agy --conversation <conversation-id>"}.get(kind, f"{kind}: its own resume command")
