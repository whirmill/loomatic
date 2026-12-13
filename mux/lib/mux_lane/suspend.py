"""`lane suspend` and `lane resume`: stop every lane and coordinator for maintenance (a harness or
Rex upgrade, a server restart, a reboot) and bring them back afterwards, on the same multiplexer or the other.

There is no "suspended" record state: suspend settles the lanes, stops the waits and watches armed on them,
writes a snapshot and closes each lane the normal way (`close`: its record released, so no guard notice
fires), except that the close acknowledges nothing, then stops the coordinators, last. Resume starts each lane
again with `start --resume <session>` (through the lane runner on Rex: LOOMATIC_LANE*, a new generation, one
start record each), writes back a result a wait or watch printed and nobody read, and prints the
`watch` commands to re-arm; it never types into a coordinator's pane.

Sources, per harness and backend (docs/mux.md, "Suspend and resume"):
- a lane's session: on Rex its block's program_resume_records (a lane's record is untrusted, `wrapped` by the
  lane runner, and still names the session); for Codex and agy, which report none to Rex, the session file
  their lane session hook wrote (<lane>.session, mux/lib/lane_session.py: the ID the harness itself handed
  to its SessionStart / PreInvocation hook, for this generation); on Herdr its agent's agent_session (`herdr
  agent get`, the session Herdr learned from the harness's hook or report, of the lane's kind); else the
  session its start resumed;
- its flags (kind, model, effort, capabilities, cwd, branch, machine): its start record, never a reported
  command, so a resumed lane may do no more than it could;
- a coordinator: the `mux handoff` core (mux_dispatch/handoff.py): its chosen and trusted resume record on Rex
  or its agent_session on Herdr, its graceful stop, its start on the target multiplexer.
Each lane and coordinator resumes on its own multiplexer unless `resume --to` names one.

The snapshot is state_dir()/.suspend/snapshot.json, 0600 in a 0700 directory: start-record fields, session
IDs, the coordinators' resume commands with only allowlisted flags (handoff.redact_command) and no environment,
and per lane the delivery record (<lane>.sent) of a result still owed (`pending`: no session ID).
Its dot-name keeps it out of the record globs and of prune.
"""
from __future__ import annotations

import argparse
import contextlib
import json
import os
import shlex
import sys
import tempfile
import time
from pathlib import Path

import mux_shared

from . import acks, ctx, ledger
from .api import lane_agent, send_keys, wait_state
from .backend import pane_backend, record_backend, using
from .closing import close_lane
from .config import SETTLED_UNTIL
from .errors import LaneError
from .processes import replace_running, replace_watch, running_wait, running_watch
from .sessions import (harness_kind, hook_session_of, manual_resume, resume_argv, session_from_command,
                       session_from_records, valid_session)
from .state import (lane_records, prune_state, recorded_result_file, records_locked, sent_marker, set_machine,
                    start_record, state_dir, state_path, update_record, write_json)

SNAPSHOT_VERSION = 1
# No OSC 7577 report: Rex keeps no session reference for them; their lane session hook writes <lane>.session.
HOOK_SESSION = ("codex", "agy")
# How long an interrupted lane has to settle (LANE_SUSPEND_INTERRUPT_S).
INTERRUPT_SETTLE_S = float(mux_shared.lane_env("SUSPEND_INTERRUPT_S") or 30)
# The start-record fields a lane is rebuilt from: never `env`, never a reported command.
# `grant` and `expires` (a delegated grant's, #116): kept, so a resumed lane's capabilities still stop with them and a
# revoked or expired grant is never resurrected as a plain, unexpiring capability (PR #135 review F5).
LANE_FIELDS = ("kind", "cwd", "model", "effort", "allow", "branch", "machine", "target", "backend", "pane_id",
               "tab_id", "workspace_id", "coordinator", "coordinator_workspace", "generation", "role", "fallback",
               "vendors", "grant", "expires")
BY = "lane suspend"


def snapshot_path() -> Path:
    return state_dir() / ".suspend" / "snapshot.json"


def write_private(path: Path, data: dict) -> None:
    """Replace `path` atomically with `data` as JSON, 0600 in a 0700 directory (never 0644 as records are)."""
    path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    os.chmod(path.parent, 0o700)
    fd, scratch = tempfile.mkstemp(dir=path.parent, prefix=f".{path.name}.", suffix=".tmp")  # mkstemp: 0600
    try:
        with os.fdopen(fd, "w") as handle:
            json.dump(data, handle, indent=1)
            handle.flush()
            os.fsync(handle.fileno())
        os.replace(scratch, path)
    except BaseException:
        with contextlib.suppress(OSError):
            os.unlink(scratch)
        raise


def read_snapshot(path: Path) -> dict:
    try:
        data = json.loads(path.read_text())
    except FileNotFoundError:
        raise LaneError(f"no suspend snapshot at {path}: nothing to resume (not a lane result)") from None
    except (OSError, ValueError) as error:
        raise LaneError(f"cannot read the suspend snapshot {path}: {error} (not a lane result)") from None
    if not isinstance(data, dict) or data.get("v") != SNAPSHOT_VERSION:
        raise LaneError(f"{path} is no suspend snapshot of version {SNAPSHOT_VERSION} (not a lane result)")
    return data


def handoff():
    """The `mux handoff` core (mux_dispatch, beside mux_lane in mux/lib or ~/.local/lib/mux)."""
    from mux_dispatch import handoff as core
    return core


def own_panes() -> set[str]:
    """The caller's own pane on each local multiplexer, from its environment."""
    return {value for value in (os.environ.get("REX_BLOCK"), os.environ.get("HERDR_PANE_ID")) if value}


# suspend ------------------------------------------------------------------------------------------------

def pending_delivery(name: str) -> dict | None:
    """The lane's delivery record (<lane>.sent, as acks.py reads it) while it holds a result a wait or watch
    printed and nobody acknowledged; None when nothing is owed. Resume writes it back as it is. Read under
    the records lock: never half of a wait's flush."""
    with records_locked():
        marker = sent_marker(name)
    return marker if ledger.unacked(marker) is not None else None


def still_owed(name: str, pending: object) -> bool:
    """The delivery a suspend kept is still owed now: neither the lane's <lane>.sent (as `lane ack` or `lane
    result` left it while the lane was suspended) nor an `ack` event after that delivery in its ledger
    acknowledges it. A snapshot `pending` that is no delivery record owes nothing."""
    delivered = ledger.unacked(pending) if isinstance(pending, dict) else None
    if delivered is None:
        return False
    marker = sent_marker(name)
    now = marker.get("delivered") if isinstance(marker.get("delivered"), dict) else {}
    if (now and marker.get("send") == pending.get("send") and now.get("event") == delivered.get("event")
            and ledger.unacked(marker) is None):
        return False
    event = delivered.get("event")
    if not isinstance(event, int):
        return True
    rows = ledger.events(name)
    at = next((index for index, row in enumerate(rows) if row.get("seq") == event), None)
    return at is None or not any(row.get("ev") == "ack" and row.get("of") == event for row in rows[at + 1:])


def lane_entry(name: str, record: dict) -> tuple[dict, tuple[str, str] | None]:
    """A lane's snapshot entry, and why it cannot be resumed here ((key, text)) or None."""
    entry = {key: record[key] for key in LANE_FIELDS if key in record}
    entry["name"] = name
    kind, backend = record.get("kind"), record_backend(record)
    entry["backend"] = backend
    if backend != "rex":
        return herdr_entry(name, record, entry)
    from .backend_rex import rex_json
    block = record.get("pane_id")
    session = None
    set_machine(record)
    if kind in HOOK_SESSION:
        if record.get("machine"):  # its hook wrote the file on that machine: its peer reads it (`session` op)
            session = remote_hook_session(name)
            if session is False:
                return entry, ("none", f"lane {name} ({kind}) runs on {record['machine']}, where its session file "
                                       f"is, and the lane engine there cannot read it (sync the mux component "
                                       f"there): resume it by hand {manual_resume(kind, record.get('cwd'))}")
        else:
            session = hook_session(name, record)
    else:
        try:
            session = session_from_records(kind, rex_json("block", "call", "-b", str(block),
                                                          "program_resume_records").get("records"))
        except LaneError as error:
            return entry, ("none", f"lane {name}: cannot read its block {block} ({error})")
    session = session or record.get("resume")  # the session its start resumed, before any report
    if not session:
        why = (f"its lane session hook recorded no session ({SESSION_HOOK_HINT[kind]})" if kind in HOOK_SESSION
               else f"its block {block} reports no session yet")
        return entry, ("none", f"lane {name} ({kind}): {why}; resume it by hand "
                               f"{manual_resume(kind, record.get('cwd'))}")
    entry["session"] = session
    with contextlib.suppress(LaneError):  # its session by label too: a session ID may not survive a Rex restart
        entry["session_label"] = next((str(row["label"]) for row in rex_json("ls", "--json").get("sessions") or []
                                       if isinstance(row, dict) and row.get("label")
                                       and row.get("session_id") == record.get("workspace_id")), None)
    return owed_entry(name, entry), None


def owed_entry(name: str, entry: dict) -> dict:
    """The entry with the lane's result file and the delivery it still owes, if any."""
    with contextlib.suppress(LaneError, OSError):
        if (file := recorded_result_file(name)) is not None:
            entry["result_file"] = str(file)
    if (pending := pending_delivery(name)) is not None:
        entry["pending"] = pending
    return entry


def herdr_agent_session(agent: dict, kind: object) -> str | None:
    """The session in a Herdr agent's agent_session ({agent, kind, source, value}) when it is one of `kind`'s and
    safe as one argv word; None otherwise (another harness's, no session yet, a bad value)."""
    session = agent.get("agent_session")
    if not isinstance(session, dict) or session.get("kind") not in ("id", "path"):
        return None
    if harness_kind(session.get("agent")) != kind or not valid_session(session.get("value")):
        return None
    return session["value"]


def herdr_entry(name: str, record: dict, entry: dict) -> tuple[dict, tuple[str, str] | None]:
    """A Herdr lane's entry: its session from its agent's agent_session (by its name, else in its recorded pane
    while no other agent is named there), else the session its start resumed."""
    from .backend_herdr import herdr_json
    kind, pane = record.get("kind"), record.get("pane_id")
    set_machine(record)
    session, failed = None, None
    for target in dict.fromkeys(t for t in (name, pane) if t):
        try:
            agent = herdr_json("agent", "get", str(target))["agent"]
        except LaneError as error:
            if not str(error).endswith("(agent_not_found)"):
                failed = failed or str(error)
            continue
        except (KeyError, TypeError):
            continue
        if not isinstance(agent, dict) or (target != name and agent.get("name") not in (None, "", name)):
            continue  # another agent in its old pane: never its session
        session = herdr_agent_session(agent, kind)
        failed = None
        break
    if failed:
        return entry, ("none", f"lane {name}: cannot read its pane {pane} ({failed})")
    session = session or record.get("resume")  # the session its start resumed, before any report
    if not session:
        return entry, ("none", f"lane {name} ({kind}): its pane {pane} reports no session yet; resume it by hand "
                               f"{manual_resume(kind, record.get('cwd'))}")
    entry["session"] = session
    if not record.get("machine"):  # its workspace by label too: a workspace ID may not survive a server restart
        with contextlib.suppress(LaneError):
            entry["session_label"] = next((str(row["label"]) for row in herdr_json("workspace", "list")
                                           .get("workspaces") or [] if isinstance(row, dict) and row.get("label")
                                           and row.get("workspace_id") == record.get("workspace_id")), None)
    return owed_entry(name, entry), None


# Why a Codex or agy lane may have no session file yet (docs/mux.md, "Suspend and resume").
SESSION_HOOK_HINT = {
    "codex": "Codex writes it at SessionStart through the orchestration component's hook in ~/.codex/hooks.json",
    "agy": "agy writes it before its first model call through the antigravity component's hook in "
           "~/.gemini/config/hooks.json: a lane that never ran a turn has none",
}


def remote_hook_session(name: str) -> str | None | bool:
    """A lane on another machine (ctx.MACHINE): the session its hook wrote there, as its peer reads it against
    the mirror's generation and kind (`remote session`); None when there is none, False when the peer cannot
    answer (SSH down, an error there). A session is taken only as a safe argv word."""
    from .remote import remote
    try:
        answer = remote("session", "--lane", name, timeout=60)
    except LaneError:
        return False
    if "session" not in answer:
        return False
    session = answer.get("session")
    return session if valid_session(session) else None


def hook_session(name: str, record: dict) -> str | None:
    """The session a Codex or agy lane's own harness handed to its lane session hook (mux/lib/lane_session.py):
    <lane>.session, of this lane's generation and kind, a safe argv word; None otherwise. Never read from the
    harness's session store (by cwd and time it cannot tell two sessions in one worktree apart)."""
    try:
        data = json.loads(state_path(name, ".session").read_text())
    except (OSError, ValueError):
        return None
    return hook_session_of(data, record)


def coordinator_entry(block: str, env: dict) -> tuple[dict | None, str | None]:
    """A coordinator's snapshot entry (None when its block or pane is gone), or why it cannot be stopped and
    resumed."""
    if pane_backend(block) != "rex":
        return herdr_coordinator_entry(block, env)
    core = handoff()
    code, _, _ = core.rex_run(("block", "inspect", block, "--json"), env)
    if code == core.REX_NOT_FOUND:
        return None, None
    try:
        source = core.inspect_rex_source(block, env)
    except core.HandoffError as error:
        return {"id": block}, f"coordinator {block}: {error}"
    kind = harness_kind(source.program) or harness_kind(source.command[0])
    session = session_from_command(kind, source.command) if kind else None
    if not session:
        return {"id": block}, (f"coordinator {block}: its resume record names no session "
                               f"({core.manual_resume_hint(source.program)}; not a lane result)")
    return {"id": block, "backend": "rex", "workspace_id": source.workspace_id,
            "session_label": source.workspace_label, "label": source.label, "program": source.program, "kind": kind,
            "cwd": source.cwd, "command": core.redact_command(source.command), "session": session}, None


def herdr_coordinator_entry(pane: str, env: dict) -> tuple[dict | None, str | None]:
    """A Herdr coordinator's entry, from its agent_session as `mux handoff` reads it (None when its pane is gone)."""
    core = handoff()
    try:
        code, payload, _ = core.herdr_run(("pane", "get", pane), env)
        if code != 0 and core.herdr_error_code(payload, code) == "pane_not_found":
            return None, None
        source = core.inspect_herdr_source(pane, env)
    except core.HandoffError as error:
        return {"id": pane, "backend": "herdr"}, f"coordinator {pane}: {error}"
    session = session_from_command(source.program, source.command)
    if not session:
        return {"id": pane, "backend": "herdr"}, (f"coordinator {pane}: its agent_session names no session "
                                                  f"({core.manual_resume_hint(source.program)}; not a lane result)")
    return {"id": pane, "backend": "herdr", "workspace_id": source.workspace_id,
            "session_label": source.workspace_label, "label": source.label, "program": source.program,
            "kind": source.program, "cwd": source.cwd, "command": core.redact_command(source.command),
            "session": session}, None


def inspect_source(entry: dict, env: dict):
    """The coordinator's handoff source now (its agent processes read again), on its own multiplexer."""
    core = handoff()
    if entry_backend(entry) == "herdr":
        return core.inspect_herdr_source(entry["id"], env)
    return core.inspect_rex_source(entry["id"], env)


def entry_backend(entry: dict, default: str | None = "rex") -> str:
    """The multiplexer a snapshot entry ran on (an older snapshot's coordinators name none: Rex)."""
    return entry.get("backend") or (pane_backend(entry["id"]) if entry.get("id") else None) or default or "rex"


def armed(names: list[str]) -> tuple[list[dict], list[dict]]:
    """The waits (one per lane) and watches (one per process) armed on these lanes now."""
    waits, watches, seen = [], [], set()
    for name in names:
        if running := running_wait(state_path(name, ".pid"), name):
            waits.append({"lane": name, "pid": running[0], "until_file": running[1]})
        if (watch := running_watch(state_path(name, ".watch"), name)) and watch["pid"] not in seen:
            seen.add(watch["pid"])
            watches.append(watch)
    return waits, watches


def settle(lanes: list[dict], bound_s: float, interrupt: bool) -> list[str]:
    """Wait until no lane works (up to bound_s); with `interrupt`, interrupt the ones still working then.
    Returns the interrupted lanes; LaneError (nothing stopped) when one still works."""
    deadline = time.monotonic() + max(0.0, bound_s)
    working = []
    for entry in lanes:
        set_machine(start_record(entry["name"]) or {})
        _, state, _ = lane_agent(entry["name"], restore=False)
        left = deadline - time.monotonic()
        if state == "working" and left > 0:
            state = settled_within(entry["name"], left)
        if state == "working":
            working.append(entry)
    if working and not interrupt:
        raise LaneError(f"refused: {', '.join(e['name'] for e in working)} still working after {bound_s:g} s; "
                        "nothing was stopped: wait for its turn (--wait-settled SECONDS), or pass --interrupt to "
                        "interrupt it (its resume then needs a continue prompt) (not a lane result)")
    for entry in working:
        set_machine(start_record(entry["name"]) or {})
        send_keys(entry["name"], "escape")  # Claude Code and Pi end a turn on Escape
        if settled_within(entry["name"], INTERRUPT_SETTLE_S) == "working":
            raise LaneError(f"refused: {entry['name']} still works after an interrupt; nothing was closed "
                            "(not a lane result)")
        entry["interrupted"] = True
    return [e["name"] for e in working]


def settled_within(name: str, seconds: float) -> str | None:
    """The lane's state once it settled within `seconds`; "working" when it did not (a timeout or an error of
    the wait is read again, never taken as settled)."""
    state, error = wait_state(name, SETTLED_UNTIL, max(1, round(seconds * 1000)))
    if error or state is None:
        _, state, _ = lane_agent(name, restore=False)
    return state


def as_lane_error(error: Exception) -> LaneError:
    """A `mux handoff` core error (or a bad value) as a clean LaneError: never a traceback."""
    text = str(error)
    return LaneError(text if "not a lane result" in text else f"{text} (not a lane result)")


def suspend_main(args: argparse.Namespace) -> int:
    try:
        return suspend(args)
    except handoff().HandoffError as error:
        raise as_lane_error(error) from None


def suspend(args: argparse.Namespace) -> int:
    env = dict(os.environ)
    path = snapshot_path()
    if path.exists():
        raise LaneError(f"a suspend snapshot is pending ({path}): run {ctx.TOOL} resume first, or move it away "
                        "(not a lane result)")
    records = dict(lane_records())
    names = sorted(records) if args.all else list(dict.fromkeys(args.names))
    if not names:
        raise LaneError("no lane recorded here: nothing to suspend (not a lane result)")
    if missing := [name for name in names if name not in records]:
        raise LaneError(f"no start record for {', '.join(missing)} (not a lane result)")
    lanes, skipped, problems = [], [], []
    for name in names:
        entry, problem = lane_entry(name, records[name])
        if problem:
            problems.append(problem)
            skipped.append({"name": name, "reason": problem[1]})
        else:
            lanes.append(entry)
    ctx.MACHINE, ctx.BACKEND = None, None
    suspended = {entry["name"] for entry in lanes}
    # Coordinators: of the lanes suspended here; stopped only when every lane they started here is suspended.
    coordinators, kept, own = [], [], own_panes()
    for block in dict.fromkeys(e.get("coordinator") for e in lanes if e.get("coordinator")):
        others = sorted(n for n, r in records.items() if r.get("coordinator") == block and n not in suspended)
        if others:
            kept.append(f"coordinator {block} keeps running: its lanes {', '.join(others)} are not suspended")
            continue
        entry, problem = coordinator_entry(block, env)
        if entry is None:
            kept.append(f"coordinator {block}: its {'block' if pane_backend(block) == 'rex' else 'pane'} is gone "
                        "(nothing to stop)")
            continue
        if problem:
            problems.append(("none", problem))
            skipped.append({"id": block, "reason": problem})
            continue
        if block in own:
            if not args.exclude_self:
                raise LaneError(f"refused: you run in coordinator {block}, which this suspend would stop (it would "
                                "end itself halfway); run it from another terminal (a plain shell, SSH), or pass "
                                "--exclude-self to leave this one running (not a lane result)")
            entry["excluded"] = True
        coordinators.append(entry)
    if problems:
        for _, text in problems:
            print(f"unresumable: {text}", file=sys.stderr)
        if not args.skip_unresumable:
            raise LaneError("refused: the lanes or coordinators above cannot be resumed automatically; nothing was "
                            "stopped. Pass --skip-unresumable to suspend the rest and leave them running "
                            "(not a lane result)")
    if not lanes:
        raise LaneError("nothing left to suspend once the unresumable ones are skipped (not a lane result)")
    waits, watches = armed([e["name"] for e in lanes])
    print_plan(lanes, coordinators, kept, waits, watches, skipped, suspended, dry=not args.yes)
    if owed := [entry["name"] for entry in lanes if entry.get("pending")]:  # a note: never a refusal
        print(f"note: {len(owed)} result(s) not acknowledged yet: they stay pending after resume: {', '.join(owed)}")
    if not args.yes:
        print(f"dry run: nothing was stopped; pass --yes to suspend (then {ctx.TOOL} resume --yes afterwards)")
        return 0
    interrupted = settle(lanes, args.wait_settled, args.interrupt)
    ctx.MACHINE, ctx.BACKEND = None, None
    waits, watches = armed([e["name"] for e in lanes])  # again: one armed while settle waited is stopped too
    for wait in waits:  # each prints "replaced by a newer `lane suspend`" (exit 5: not an event) and exits
        # each waited for (bounded): one printing a result flushes its delivery before pending is read again
        replace_running(state_path(wait["lane"], ".pid"), (wait["pid"], wait["until_file"]), BY, wait_s=5.0)
    for watch in watches:  # a watch left running would report a closed lane as gone: each is stopped, and
        replace_watch(watch["pid"], watch["lanes"], BY)  # the lanes it also covers that keep running are named
        if rest := [lane for lane in watch["lanes"] if lane not in suspended]:
            print(f"re-arm now in {watch.get('by') or 'its coordinator'}: {ctx.TOOL} watch {' '.join(rest)} "
                  f"(still running; its watch also covered {' '.join(l for l in watch['lanes'] if l in suspended)})")
    for entry in lanes:  # read again once the waits stopped: one may have printed a result meanwhile
        entry.pop("pending", None)
        if (pending := pending_delivery(entry["name"])) is not None:
            entry["pending"] = pending
    backends = {e["backend"] for e in lanes} | {e["backend"] for e in coordinators}
    # `backend`: the one multiplexer everything ran on (None when mixed: each entry names its own).
    snapshot = {"v": SNAPSHOT_VERSION, "created": time.time(), "by": sorted(own) or None,
                "backend": next(iter(backends)) if len(backends) == 1 else None,
                "lanes": lanes, "coordinators": coordinators, "skipped": skipped,
                "waits": [{"lane": w["lane"], "until_file": w["until_file"]} for w in waits],
                "watches": [{"lanes": w["lanes"], "by": w.get("by")} for w in watches]}
    write_private(path, snapshot)  # before anything closes: a crash leaves what to resume
    failed = 0
    try:
        for entry in lanes:
            try:
                # ack=False: a result owed stays owed, for resume to write back
                closed, message = close_lane(entry["name"], start_record(entry["name"]), 0, caller=None, ack=False,
                                             jobs=None)
            except (LaneError, OSError) as error:
                closed, message = False, f"{entry['name']}: {error}"
            entry["closed"] = closed
            print(message, flush=True)
            failed |= not closed
        ctx.MACHINE, ctx.BACKEND = None, None
        core = handoff()
        open_lanes = {e.get("coordinator") for e in lanes if not e.get("closed")}
        for entry in coordinators:  # last: a lane never loses its coordinator while it runs
            if entry.get("excluded"):
                print(f"coordinator {entry['id']}: left running (--exclude-self)")
                continue
            if entry["id"] in open_lanes:
                print(f"coordinator {entry['id']}: left running: a lane of it did not close")
                continue
            try:
                core.stop_source_and_verify(inspect_source(entry, env), args.grace, env)
                entry["stopped"] = True
                print(f"coordinator {entry['id']}: stopped ({entry.get('program')})", flush=True)
            except core.HandoffError as error:
                entry["stopped"] = False
                failed = 1
                print(f"coordinator {entry['id']}: not stopped: {error}", flush=True)
    finally:  # what was closed and stopped, even when something above raised
        write_private(path, snapshot)
    prune_state()
    if interrupted:
        print(f"interrupted mid-turn: {', '.join(interrupted)} (resume prints the continue prompt to send)")
    if failed:
        print("suspend incomplete: see the lines above; what did stop is in the snapshot (not a lane result)")
    print(f"snapshot: {path} (0600). After the maintenance: {ctx.TOOL} resume --yes [--to rex|herdr]")
    return failed


def print_plan(lanes: list[dict], coordinators: list[dict], kept: list[str], waits: list[dict], watches: list[dict],
               skipped: list[dict], suspended: set[str], *, dry: bool) -> None:
    """The plan, with no session ID and no command (only the start record and the 0600 snapshot hold them)."""
    verb = "would suspend" if dry else "suspending"
    for entry in lanes:
        where = f" on {entry['machine']}" if entry.get("machine") else ""
        unit = "block" if entry.get("backend") == "rex" else "pane"
        print(f"{verb} lane {entry['name']}: {entry.get('kind')} in {entry.get('cwd')}{where}, {unit} "
              f"{entry.get('pane_id')}, session found")
    for entry in coordinators:
        what = "left running (--exclude-self)" if entry.get("excluded") else "stopped last"
        print(f"{verb} coordinator {entry['id']}: {entry.get('program')} in {entry.get('cwd')}, {what}")
    for line in kept:
        print(line)
    for wait in waits:
        print(f"armed wait on {wait['lane']} (pid {wait['pid']}): stopped first")
    for watch in watches:
        rest = [lane for lane in watch["lanes"] if lane not in suspended]
        print(f"armed watch on {' '.join(watch['lanes'])} (pid {watch['pid']}): stopped first"
              + (f" (re-arm it then for {' '.join(rest)}, which keep running)" if rest else ""))
    for item in skipped:
        print(f"skipped {item.get('name') or item.get('id')}: left running")


# resume -------------------------------------------------------------------------------------------------

def rex_blocks(env: dict) -> list[dict]:
    """Every block of this machine's Rex server: {block_id, label, session_id, session_label}."""
    core = handoff()
    rows = []
    for session in core.rex_sessions(env):
        sid = str(session["session_id"])
        code, stdout, _ = core.rex_run(("block", "ls", "-s", sid, "--json", "--short=false"), env)
        if code != 0:
            continue
        with contextlib.suppress(ValueError):
            for row in json.loads(stdout or "{}").get("blocks") or ():
                if isinstance(row, dict) and row.get("block_id"):
                    rows.append({**row, "session_id": sid, "session_label": session.get("label")})
    return rows


def resume_records(block: str, env: dict) -> list[dict]:
    core = handoff()
    code, stdout, _ = core.rex_run(("block", "call", "-b", block, "program_resume_records"), env)
    if code != 0:
        return []
    try:
        rows = json.loads(stdout or "{}").get("records") or []
    except ValueError:
        return []
    return [row for row in rows if isinstance(row, dict)]


def plain_shell(block: str, env: dict) -> bool:
    """Nothing but a shell runs in the block, or its program exited: what Rex restores for a block whose program
    did not resume (a lane runs under the runner, which Rex never resumes), and no resume record. A block that
    reports no process and no exit yet (still starting) is not one."""
    core = handoff()
    code, stdout, _ = core.rex_run(("block", "call", "-b", block, "process"), env)
    if code != 0:
        return False
    try:
        process = json.loads(stdout or "{}")
    except ValueError:
        return False
    if not isinstance(process, dict):
        return False
    front, child = process.get("foreground") or {}, process.get("child") or {}
    names = [core._norm_proc_name(item.get("name")) for item in (front, child) if item.get("pid")]
    if not names and process.get("last_exit") is None:
        return False
    return all(name in core.SHELLS for name in names) and not resume_records(block, env)


def block_cwd(block: str, env: dict) -> str | None:
    """The block's working directory now (its shell's), resolved; None when Rex does not say."""
    core = handoff()
    code, stdout, _ = core.rex_run(("block", "call", "-b", block, "pwd"), env)
    if code != 0:
        return None
    try:
        found = core.decode_pwd((json.loads(stdout or "{}") or {}).get("pwd"))
    except (ValueError, AttributeError):
        return None
    return os.path.realpath(found) if found else None


def candidates(blocks: list[dict], old: str | None, label: str | None, session_label: str | None) -> list[dict]:
    """The blocks that may now be this one: its old ID (kept across a restart or not), then by label in its
    session (by label; any session when its session label is unknown)."""
    found = [row for row in blocks if old and row["block_id"] == old]
    found += [row for row in blocks if label and row.get("label") == label and row not in found
              and (not session_label or row.get("session_label") == session_label)]
    return found


def resume_coordinator(entry: dict, dst: str, blocks: list[dict] | None, env: dict,
                       dry: bool) -> tuple[str | None, str | None, str, str]:
    """(its block or pane now, its workspace, its multiplexer, what was done).

    An instance already running on Rex is adopted, never started twice: one Rex restored (its resume record
    names the session), or one the suspend never stopped (--exclude-self, a lane of it left open, a failed
    stop), even with --to herdr. One never stopped whose block is gone is not started again either (pane None:
    left to its owner). Else exactly one is started on `dst`. `blocks` None: Rex cannot be asked. A dry run
    names the workspace (or session) a start would create, so its lanes are planned there as the real run puts
    them."""
    core = handoff()
    if entry_backend(entry) == "herdr":
        return resume_herdr_coordinator(entry, dst, env, dry)
    kind, session = entry.get("kind"), entry.get("session")
    stopped = was_stopped(entry)
    adopt = "would adopt" if dry else "adopted"
    for row in candidates(blocks or [], entry.get("id"), entry.get("label"), entry.get("session_label")):
        if (not stopped and row["block_id"] == entry["id"]) or \
                session_from_records(kind, resume_records(row["block_id"], env)) == session:
            where = "" if dst == "rex" else "; on rex, not moved"
            return row["block_id"], row.get("session_id"), "rex", f"{adopt} {row['block_id']} (already running{where})"
    if not stopped:
        if blocks is None:
            raise LaneError("the suspend did not stop it and Rex cannot be asked whether it still runs: not "
                            "started again (not a lane result)")
        return None, None, dst, (f"the suspend did not stop it and its block is gone: not started again "
                                 f"({core.manual_resume_hint(entry.get('program'))})")
    return start_coordinator(entry, dst, env, dry)


def start_coordinator(entry: dict, dst: str, env: dict, dry: bool) -> tuple[str | None, str | None, str, str]:
    """Start exactly one instance of a stopped coordinator on `dst`, resuming its session (the handoff core)."""
    core = handoff()
    kind, session = entry.get("kind"), entry.get("session")
    argv = [word for word in entry.get("command") or [] if word != "<redacted>"]
    if not argv or session_from_command(kind, argv) != session:
        argv = [kind, *resume_argv(kind, session)]
    source = core.SourceSpec(backend=entry_backend(entry), id=entry["id"], workspace_id=None,
                             workspace_label=entry.get("session_label"), label=entry.get("label"), agent_name=None,
                             program=entry.get("program"), cwd=entry["cwd"], command=argv, env_vars=[],
                             owner_pid=None, owner_name=None, agent_pids=frozenset())
    workspace, label = core.resolve_target_workspace(dst, None, source, env)
    if dry:
        made = "" if workspace else f", in a new {'Rex session' if dst == 'rex' else 'Herdr workspace'} {label!r}"
        return (None, workspace or f"<its new {dst} workspace {label}>", dst,
                f"would start {entry.get('program')} on {dst} in {entry['cwd']}{made}")
    if not Path(entry["cwd"]).is_dir():
        raise core.HandoffError(f"its cwd {entry['cwd']} does not exist here (not a lane result)")
    new, workspace = core.start_on_target(dst, workspace, label, source, env)
    return new, workspace, dst, f"started {new} on {dst}"


def herdr_pane_alive(pane: str, env: dict) -> bool | None:
    """Whether a Herdr pane of this machine lives; None when Herdr cannot be asked."""
    core = handoff()
    try:
        code, payload, _ = core.herdr_run(("pane", "get", pane), env)
    except core.HandoffError:
        return None
    if code == 0:
        return True
    return False if core.herdr_error_code(payload, code) == "pane_not_found" else None


def resume_herdr_coordinator(entry: dict, dst: str, env: dict, dry: bool) -> tuple[str | None, str | None, str, str]:
    """resume_coordinator for one that ran on Herdr. Adopted, never started twice: the one the suspend never
    stopped while its pane lives, or a Herdr pane whose agent_session is its session now (resumed by hand).
    Else exactly one is started on `dst`."""
    core = handoff()
    adopt = "would adopt" if dry else "adopted"
    where = "" if dst == "herdr" else "; on herdr, not moved"
    if not was_stopped(entry):
        alive = herdr_pane_alive(entry["id"], env)
        if alive:
            return entry["id"], entry.get("workspace_id"), "herdr", f"{adopt} {entry['id']} (already running{where})"
        if alive is None:
            raise LaneError("the suspend did not stop it and Herdr cannot be asked whether it still runs: not "
                            "started again (not a lane result)")
        return None, None, dst, (f"the suspend did not stop it and its pane is gone: not started again "
                                 f"({core.manual_resume_hint(entry.get('program'))})")
    try:
        rows = [row for row in core.herdr_json(("pane", "list"), env).get("panes") or () if isinstance(row, dict)]
    except core.HandoffError:
        if dst == "herdr":
            raise
        rows = []  # Herdr is down: nothing of it runs there
    for row in rows:
        if row.get("pane_id") and herdr_agent_session(row, entry.get("kind")) == entry.get("session"):
            return (str(row["pane_id"]), str(row.get("workspace_id") or "") or None, "herdr",
                    f"{adopt} {row['pane_id']} (already running{where})")
    return start_coordinator(entry, dst, env, dry)


def herdr_plain_shell(pane: str, env: dict) -> bool:
    """A live Herdr pane with no agent and nothing but its shell in the foreground (what a stopped coordinator
    leaves)."""
    core = handoff()
    if not herdr_pane_alive(pane, env):
        return False
    probe = core.SourceSpec(backend="herdr", id=pane, workspace_id=None, workspace_label=None, label=None,
                            agent_name=None, program=None, cwd="", command=[], env_vars=[], owner_pid=None,
                            owner_name=None, agent_pids=frozenset())
    return core.herdr_source_stopped(probe, env)


def was_stopped(entry: dict) -> bool:
    """The suspend stopped this coordinator (not --exclude-self, not left for an open lane, no failed stop)."""
    return entry.get("stopped") is True and not entry.get("excluded")


def lane_args(entry: dict, dst: str, workspace: str | None, coordinator: tuple[str, str | None] | None,
              force: bool, said: list[str] | None = None) -> argparse.Namespace:
    """`start <name> --resume <session>` with the flags of its start record (its branch recorded again, its
    worktree never switched); with a pending delivery, `restore` makes it owed again inside the start (its
    lines in `said`)."""
    return argparse.Namespace(
        command="start", name=entry["name"], kind=entry["kind"], cwd=entry["cwd"], model=entry.get("model"),
        effort=entry.get("effort"), workspace=None if entry.get("machine") else workspace,
        machine=entry.get("machine"), allow=list(entry.get("allow") or []), force=force, wt_branch=None,
        grant_fields={key: entry[key] for key in ("grant", "expires") if key in entry},
        base=None, share_cwd=False, resume=entry["session"], for_coordinator=coordinator,
        recorded_branch=entry.get("branch"),
        # The route it ran on, kept as recorded: a resume never plans a route (no route_plan) nor switches harness.
        role=entry.get("role"), fallback_from=entry.get("fallback"), vendor_pair=entry.get("vendors"),
        restore=(lambda: restore_pending(entry, said if said is not None else [])) if entry.get("pending") else None)


def resume_main(args: argparse.Namespace) -> int:
    try:
        return resume(args)
    except (handoff().HandoffError, ValueError) as error:
        raise as_lane_error(error) from None


def kept_coordinator(old: str, workspace: str | None, blocks: list[dict] | None,
                     env: dict) -> tuple[str, str | None, str] | None:
    """A coordinator this suspend left running (a lane of it not suspended, or skipped), still there now:
    (its pane, its workspace, its multiplexer); None when it is gone or cannot be seen. A Herdr one Herdr cannot
    be asked about is taken as still running."""
    if not old:
        return None
    if pane_backend(old) != "rex":
        return None if herdr_pane_alive(old, env) is False else (old, workspace, "herdr")
    row = next((row for row in blocks or [] if row["block_id"] == old), None)
    return (old, row.get("session_id"), "rex") if row else None


def resume(args: argparse.Namespace) -> int:
    from .starting import start
    env = dict(os.environ)
    path = args.snapshot or snapshot_path()
    snapshot = read_snapshot(path)
    dry = not args.yes
    core = handoff()
    own = own_panes()
    coordinators = snapshot.get("coordinators") or []

    def origin(entry: dict) -> str:  # the multiplexer it ran on
        return entry_backend(entry, snapshot.get("backend"))

    def target(entry: dict) -> str:  # where it resumes: --to, else its own multiplexer
        return args.to or origin(entry)

    if any(target(entry) == "rex" for entry in [*coordinators, *(snapshot.get("lanes") or [])]):
        blocks: list[dict] | None = rex_blocks(env)
    else:  # Rex may be down (after a reboot): nothing runs there then, but a coordinator never stopped is not known
        try:
            blocks = rex_blocks(env)
        except core.HandoffError:
            blocks = None

    def save() -> None:  # after each start: a retry never starts one twice
        if not dry:
            write_private(path, snapshot)

    failed = 0
    moved: dict[str, tuple[str, str | None, str]] = {}  # old coordinator -> (its pane now, its workspace, mux)
    waiting: set[str] = set()  # coordinators not resumed (yet): their lanes wait for them
    for entry in coordinators:  # first: the lanes are started for them
        if entry.get("resumed"):
            moved[entry["id"]] = (entry["now"], entry.get("now_workspace"),
                                  entry.get("now_backend") or pane_backend(entry["now"]))
            continue
        if entry.get("left"):
            continue
        dst = target(entry)
        try:
            new, workspace, backend, what = resume_coordinator(entry, dst, blocks, env, dry)
        except (core.HandoffError, ValueError, LaneError) as error:
            failed = 1
            waiting.add(entry["id"])
            print(f"coordinator {entry['id']}: not resumed: {error}")
            continue
        print(f"coordinator {entry['id']}: {what}", flush=True)
        if new:
            moved[entry["id"]] = (new, workspace, backend)
            if not dry:
                entry.update(resumed=True, now=new, now_workspace=workspace, now_backend=backend)
                save()  # before the best-effort cleanup below: a retry never starts this coordinator twice
            if origin(entry) == dst and entry.get("stopped") and entry["id"] != new and entry["id"] not in own:
                try:
                    if dst == "rex":
                        if any(r["block_id"] == entry["id"] for r in blocks or []) and plain_shell(entry["id"], env):
                            what = f"coordinator {entry['id']}'s old block (a plain shell)"
                            if dry:
                                print(f"would close {what}")
                            else:
                                close_block(entry["id"], env, what)
                    elif herdr_plain_shell(entry["id"], env):  # the shell its stop left in its old pane
                        what = f"coordinator {entry['id']}'s old pane (a plain shell)"
                        if dry:
                            print(f"would close {what}")
                        else:
                            close_herdr_pane(entry["id"], env, what)
                except core.HandoffError as error:
                    unit = "block" if dst == "rex" else "pane"
                    print(f"coordinator {entry['id']}: its old {unit} was not cleaned up: {error}")
        elif dry and was_stopped(entry):  # it would be started: its lanes would be started for it
            moved[entry["id"]] = (f"<its new {dst} pane>", workspace, dst)
        elif not dry:
            entry["left"] = True  # never stopped, now gone: left to its owner
        save()
    resumed: dict[str, list[str]] = {}
    for entry in snapshot.get("lanes") or []:
        name = entry["name"]
        if entry.get("resumed") or not entry.get("closed", True):
            continue
        if start_record(name) is not None:
            print(f"{name}: a lane of that name is recorded again; left alone")
            continue
        old = entry.get("coordinator") or ""
        dst = target(entry)
        if old in waiting:
            failed = 1
            print(f"{name}: not resumed: its coordinator {old} was not resumed"
                  + ("" if dry else f" (run {ctx.TOOL} resume --yes again)"))
            continue
        if origin(entry) == dst == "rex" and not entry.get("machine"):
            try:
                cleanup_lane_blocks(entry, blocks or [], own, env, dry)
            except core.HandoffError as error:  # best effort: the lane still resumes
                print(f"{name}: its old block was not cleaned up: {error}")
        coordinator = moved.get(old) or kept_coordinator(old, entry.get("coordinator_workspace"), blocks, env)
        on_dst = bool(coordinator) and coordinator[2] == dst  # a workspace is reused on its own multiplexer only
        workspace = (coordinator[1] if on_dst and entry.get("workspace_id") == entry.get("coordinator_workspace")
                     else None)
        if not workspace and not entry.get("machine"):
            try:
                workspace = lane_workspace(entry, dst, env) or (coordinator[1] if on_dst else None)
            except LaneError as error:
                failed = 1
                print(f"{name}: not resumed: {error}")
                continue
        if dry:
            print(f"would start {name} on {dst}: {entry['kind']} in {entry['cwd']}, resuming its session"
                  + (f", for coordinator {coordinator[0]}" if coordinator else "")
                  + (f", in {workspace}" if workspace and workspace.startswith("<") else "")
                  + (", its unacknowledged result pending again" if still_owed(name, entry.get("pending")) else ""))
            continue
        ctx.MACHINE, ctx.BACKEND = None, dst
        said: list[str] = []  # what restore_pending did, inside the start
        try:
            with using(dst):
                code = start(lane_args(entry, dst, workspace, coordinator[:2] if coordinator else None, args.force,
                                       said))
        except LaneError as error:
            code = error.code or 1
            if code == 3:
                print(f"{name}: resumed, on a dialog its coordinator answers: {error}", flush=True)
            else:
                print(f"{name}: not resumed: {error}", flush=True)
        except (core.HandoffError, ValueError) as error:
            code = 1
            print(f"{name}: not resumed: {as_lane_error(error)}", flush=True)
        finally:
            ctx.MACHINE, ctx.BACKEND = None, None
        for line in said:
            print(line, flush=True)
        if code == 0 or code == 3:  # 3: it runs, on a dialog its coordinator answers
            entry["resumed"] = True  # a coordinator gone (left to its owner): the lane now reports to the caller
            resumed.setdefault((coordinator[0], None) if coordinator else ("your pane", old or None), []).append(name)
        else:
            failed = 1
        save()
    if dry:
        print("dry run: nothing was started or closed; pass --yes to resume")
        return 0
    for (who, gone), names in resumed.items():  # printed, never typed into a coordinator's pane
        print(f"re-arm in {who}: {ctx.TOOL} watch {' '.join(names)}"
              # A Herdr coordinator is seen gone on Herdr (kept_coordinator): never for want of Rex.
              + (f" (their coordinator {gone} is "
                 f"{'gone' if blocks is not None or pane_backend(gone) != 'rex' else 'not seen: Rex cannot be asked'}; "
                 "they report to you now)" if gone else ""))
    for wait in snapshot.get("waits") or []:
        if wait.get("until_file") and any(e["name"] == wait["lane"] and e.get("resumed") for e in snapshot["lanes"]):
            print(f"re-arm its result wait: {ctx.TOOL} wait {wait['lane']} --until-file {shlex.quote(wait['until_file'])}")
    for entry in snapshot.get("lanes") or []:
        if entry.get("interrupted") and entry.get("resumed"):
            until = f" --until-file {shlex.quote(entry['result_file'])}" if entry.get("result_file") else ""
            print(f"{entry['name']} was interrupted mid-turn: {ctx.TOOL} send {entry['name']} 'continue'{until}")
    done = all(e.get("resumed") or not e.get("closed", True) for e in snapshot.get("lanes") or []) and all(
        e.get("resumed") or e.get("left") for e in coordinators)
    if done and not failed:
        archived = path.with_name(f"resumed-{time.strftime('%Y%m%d-%H%M%S')}.json")
        write_private(archived, snapshot)
        path.unlink(missing_ok=True)
        print(f"snapshot archived: {archived}")
    else:
        write_private(path, snapshot)
        print(f"resume incomplete: see the lines above (not a lane result). Snapshot kept: {path} "
              f"(run {ctx.TOOL} resume --yes again for the rest)")
    return failed


def restore_pending(entry: dict, said: list[str]) -> bool:
    """Make the lane's owed delivery owed again: called by `start` under the records lock, once it checked that
    the start record is the one it just published and before the lane runs, in place of removing <lane>.sent.
    Writes the record the suspend kept, as it was (its send time, digest, delivered event), and
    its result file into the new start record: `status` marks it [RESULT UNACKED] again, `watch` and `wait`
    refuse to arm until `result` reads it or `ack` acknowledges it. Nothing when it was acknowledged while the
    lane was suspended. True when <lane>.sent now holds it (False: `start` removes it as for any new lane)."""
    name, pending = entry["name"], entry.get("pending")
    if not isinstance(pending, dict) or ledger.unacked(pending) is None:
        return False
    if not still_owed(name, pending):
        said.append(f"{name}: its result was acknowledged while it was suspended: nothing pending")
        return False
    delivered = pending["delivered"]
    file = next((f for f in (delivered.get("file"), entry.get("result_file")) if isinstance(f, str) and f), None)
    try:
        write_json(state_path(name, ".sent"), pending)
    except OSError as error:  # the lane runs: say so, never a traceback
        said.append(f"{name}: its unacknowledged result could not be made pending again ({error}): read it in "
                    f"{file or 'its result file'}")
        return False
    unnoted = ""
    if file:
        try:  # in this lock, never best-effort: `status` reads the record's result_file
            update_record(state_path(name, ".lane"), lambda data: data.update(result_file=file))
        except OSError as error:
            unnoted = f" (its result file {file} is not noted in the new record: {error})"
    said.append(f"{name}: its unacknowledged result is pending again: read it with "
                f"{acks.read_command(name, pending)}{unnoted}")
    return True


def cleanup_lane_blocks(entry: dict, blocks: list[dict], own: set[str], env: dict, dry: bool) -> None:
    """Close what is left of the lane's old block after a Rex restart: a plain shell (or an exited block) that
    is its old block, or carries its label in its own session and sits in its cwd. Never a recorded lane's
    block, the caller's own, a block still starting, or a same-label shell elsewhere."""
    recorded = {r.get("pane_id") for _, r in lane_records()} | {r.get("pane_id") for _, r in lane_records(".mirror")}
    cwd = os.path.realpath(entry["cwd"]) if entry.get("cwd") else None
    label = entry.get("session_label")
    for row in candidates(blocks, entry.get("pane_id"), entry["name"], label):
        block = row["block_id"]
        if block in recorded or block in own:
            continue
        if block != entry.get("pane_id") and (not label or not cwd or block_cwd(block, env) != cwd):
            continue
        if not plain_shell(block, env):
            continue
        what = f"{entry['name']}'s old block (a plain shell)"
        if dry:
            print(f"would close {block}: {what}")
        else:
            close_block(block, env, what)


def lane_workspace(entry: dict, dst: str, env: dict) -> str | None:
    """The lane's workspace on `dst`: on Rex its old session now, by its label (an ID may not survive a restart),
    else by its old ID; on Herdr the workspace labeled like its Rex session (or its cwd), else the caller's
    (LaneError when there is none and the caller runs outside Herdr)."""
    if entry.get("machine"):
        return None
    core = handoff()
    if dst != "rex":
        label = entry.get("session_label") or Path(entry.get("cwd") or "").name
        rows = [w for w in core.herdr_json(("workspace", "list"), env).get("workspaces") or ()
                if isinstance(w, dict) and w.get("workspace_id")]
        own = next((w for w in rows if entry.get("backend") == "herdr"
                    and w["workspace_id"] == entry.get("workspace_id")), None)
        if own and (not entry.get("session_label") or own.get("label") == entry["session_label"]):
            return str(own["workspace_id"])  # a Herdr lane's own workspace, still there
        if found := next((w for w in rows if label and w.get("label") in (label, core.sanitize_label(label))), None):
            return str(found["workspace_id"])
        if os.environ.get("HERDR_PANE_ID"):
            return None  # the caller's own workspace
        raise LaneError(f"no Herdr workspace labeled {label!r} and you run outside Herdr: create it "
                        f"(herdr workspace create --label {shlex.quote(label or 'lanes')}) or run {ctx.TOOL} resume "
                        "from a Herdr pane (not a lane result)")
    with contextlib.suppress(core.HandoffError):
        sessions = core.rex_sessions(env)
        for key, value in (("label", entry.get("session_label")), ("session_id", entry.get("workspace_id"))):
            if value and (found := next((row for row in sessions if row.get(key) == value), None)):
                return str(found["session_id"])
    return None


def close_herdr_pane(pane: str, env: dict, what: str) -> None:
    core = handoff()
    code, payload, _ = core.herdr_run(("pane", "close", pane), env)
    print(f"closed {what}" if code == 0 else f"could not close {what}: {core.herdr_error_code(payload, code)}",
          flush=True)


def close_block(block: str, env: dict, what: str) -> None:
    core = handoff()
    code, _, stderr = core.rex_run(("block", "close", block), env)
    print(f"closed {what}" if code == 0 else f"could not close {what}: {stderr.strip()[:200]}", flush=True)
