"""`lane close`."""
from __future__ import annotations

import argparse
import contextlib
import json
import time
from collections.abc import Callable

from . import autoprune, ctx, lane_jobs, ledger
from .backend import LocalPanes, current_name, pane_backend
from .grants import revoke_subject, strip_remote_holders
from .api import close_pane_id, herdr_session, lane_agent, pinned_herdr, wait_state
from .api import panes as pane_rows
from .config import CALL_S, SETTLED_UNTIL
from .errors import LaneError
from .ownership import live_owner
from .remote import close_capabilities, machine, remote
from .scope import children
from .state import (
    identity_fields, lane_claim, log, prune_state, records_locked, same_identity, set_machine, start_record, state_path,
    write_json,
)
from .trust import trust_release
from .texts import engine


def record_changed(name: str, snapshot: dict) -> tuple[bool, str] | None:
    """Check the pinned start record under records_locked (also distinguish absence from invalid data)."""
    current = start_record(name)
    if current is None:
        return True, f"{name}: its start record is already gone; no further release performed"
    if not same_identity(current, snapshot):
        return False, f"{name}: its start record changed; the replacement was left alone"
    return None


def close_target(name: str, recorded: str, *, follow_moves: bool) -> tuple[str | None, str | None]:
    """Read the named agent, or check for a restarted agent in the recorded pane, without renaming."""
    found, status, error = lane_agent(name, restore=False)
    if found and found != recorded and not follow_moves:
        raise LaneError(f"the peer does not verify moved panes; agent is in {found}, not recorded pane {recorded}")
    if error == "agent_not_found":
        _, status, error = lane_agent(recorded, restore=False)
    if error and error != "agent_not_found":
        raise LaneError(f"cannot check its agent ({error})")
    return found, status


def wait_to_close(name: str, recorded: str, timeout_ms: int, *, follow_moves: bool = True) -> None:
    if not timeout_ms:
        return
    found, status = close_target(name, recorded, follow_moves=follow_moves)
    if status == "working":
        _, error = wait_state(name if found else recorded, SETTLED_UNTIL, timeout_ms)
        if error == "timeout":
            raise LaneError(f"still working after {timeout_ms / 60_000:g} min; stop it before closing")


def close_pane(name: str, recorded: str, check: Callable[[], None], *, follow_moves: bool = True,
               before: Callable[[], None] | None = None) -> str:
    """Close a settled pane under its caller's name claim, checking identity before acting. `before` runs once
    the lane is known settled, before anything is closed (the lane's mux-jobs: lane_jobs.close_gate)."""
    found, status = close_target(name, recorded, follow_moves=follow_moves)
    if status == "working":
        raise LaneError(f"still working; stop it, or close it with {ctx.TOOL} close {name} --wait "
                        "(Claude Code: run_in_background)")
    if before is not None:
        before()
    pane = found or recorded
    rows = pane_rows()
    panes = {item["pane_id"] for item in rows}
    check()
    if not found and pane not in panes:
        # A moved pane whose harness exited keeps only its label, which is no proof (autoname labels
        # any pane in the worktree).
        labeled = [item["pane_id"] for item in rows if item.get("label") == name]
        if labeled:
            closer = "rex block close <id>" if current_name() == "rex" else "herdr pane close <id>"
            raise LaneError(f"its recorded pane {recorded} is gone and no agent is named {name}, but pane(s) "
                            f"{', '.join(labeled)} carry its label: if one is the lane, close it yourself ({closer}); "
                            "the record stays until the lane's pane is gone")
    if pane in panes:
        try:
            close_pane_id(pane)
        except LaneError as error:
            if not str(error).endswith("(pane_not_found)"):
                raise
        panes = {item["pane_id"] for item in pane_rows()}
    check()
    if pane in panes:
        raise LaneError(f"pane {pane} is still open")
    # A pane ID can change in a layout move. Don't release the record if the named agent still exists.
    moved, _, error = lane_agent(name, restore=False)
    if moved:
        raise LaneError(f"its named agent is still open in pane {moved}; the record stays")
    if error != "agent_not_found":
        raise LaneError(f"cannot verify its agent is gone ({error or 'no pane ID'})")
    check()
    return pane


def close_lane(name: str, snapshot: dict | None, wait_min: float = 0, *,
               caller: LocalPanes | None, ack: bool = True, jobs: str | None = "close") -> tuple[bool, str]:
    """Authorize, route and close using one snapshot. `caller=None` is explicit --take-over. `ack=False`
    (`lane suspend` only): the close leaves a delivered, unread result owed, for `lane resume` to restore.

    `jobs`, the lane's mux-jobs on its machine (lane_jobs): "close" refuses while one runs, "stop"
    (--stop-jobs) stops them first; either then deletes its done jobs and moves the others into its directory
    before the release. None (`lane suspend`): its jobs are left as they are."""
    if snapshot is None:
        return False, f"{name}: not started by {ctx.TOOL} start; close it yourself only if your task created it"
    if not same_identity(snapshot, snapshot):
        return False, f"{name}: its start record is empty or unreadable; left untouched"
    if any(key in snapshot for key in ("machine", "target", "session")) and not all(
            isinstance(snapshot.get(key), str) and snapshot[key] for key in ("machine", "target")):
        return False, f"{name}: its remote route is incomplete; left untouched"
    if caller is not None and (refusal := close_refusal(name, snapshot, caller)):
        return False, refusal
    with records_locked():
        if changed := record_changed(name, snapshot):
            return changed
    set_machine(snapshot)
    recorded = snapshot["pane_id"]
    timeout_ms = round(wait_min * 60_000)

    def check() -> None:
        with records_locked():
            if changed := record_changed(name, snapshot):
                raise LaneError(changed[1])

    try:
        if not ctx.MACHINE:
            wait_to_close(name, recorded, timeout_ms)
        with contextlib.ExitStack() as claim:
            with records_locked():
                if changed := record_changed(name, snapshot):
                    return changed
                if not claim.enter_context(lane_claim(name)):
                    return False, f"{name}: another start or close owns this lane; left untouched"
            if ctx.MACHINE:
                return close_remote(name, snapshot, timeout_ms, check, ack=ack, jobs=jobs)
            stopped: list[str] = []
            pane = close_pane(name, recorded, check,
                              before=(lambda: stopped.append(lane_jobs.close_gate(name, jobs))) if jobs else None)
            # Its jobs' evidence into its directory while its record still names it (before the release).
            archived = lane_jobs.archive(name) if jobs else ""
            # Its agy or Codex is gone: forget the trust it saved while the lane ran.
            return finish_close(name, snapshot, pane, closed=True, released=True,
                                verified=bool(snapshot.get("generation")),
                                note=trust_release(snapshot) + jobs_note(*stopped, archived), ack=ack)
    except LaneError:
        with records_locked():
            if changed := record_changed(name, snapshot):
                return changed
        raise


def jobs_note(*parts: str) -> str:
    """The close message's tail about the lane's mux-jobs."""
    shown = [part for part in parts if part]
    return f"; {'; '.join(shown)}" if shown else ""


def remote_close_session(snapshot: dict) -> str:
    if "session" in snapshot:
        return herdr_session(snapshot["session"])
    # Pre-route records were not stamped. Only the unchanged saved default destination is usable;
    # never guess a non-default session or follow a changed target for one of these records.
    saved = machine(snapshot["machine"])
    if saved.get("target") != snapshot["target"] or saved.get("session") != "default":
        raise LaneError("legacy lane has no pinned session and saved route does not match the original target and default session")
    return "default"


def close_remote(name: str, snapshot: dict, timeout_ms: int, check: Callable[[], None], *,
                 ack: bool = True, jobs: str | None = "close") -> tuple[bool, str]:
    """Keep the local name through the RPC; only the guarded peer can give generation proof.

    The lane's mux-jobs are on its machine: the peer's close-mirror handles them (`jobs` in its payload) when
    its version says it can (lane_jobs); an older peer closes as before and its jobs stay as they are."""
    pane = snapshot["pane_id"]
    closed = released = verified = absent = False
    failure = note = left = ""
    # A lane on a Rex host: its block is on that host's Rex server, which only the guarded close there reaches
    # (the peer keeps Rex mirrors: its start checked rex_mirror); the wire names the route, not a Herdr session.
    rex = snapshot.get("backend") == "rex"
    try:
        session = None if rex else remote_close_session(snapshot)
        route = {"backend": "rex"} if rex else {"session": session}
        stamped = bool(snapshot.get("generation") and (rex or "session" in snapshot))
        args = ("--lane", name, "--pane", pane)
        # The peer writes release evidence only for a start this record attests was confirmed (as here, in
        # finish_close); an older peer ignores the field.
        payload = {**identity_fields(snapshot), **route, **({} if snapshot.get("starting") else {"confirmed": True}),
                   # its start stopped on a dialog: the peer's trust cleanup may run (an older peer ignores it)
                   **({"startup_dialog": True} if snapshot.get("startup_dialog") is True else {})}
        version = remote("version", timeout=60)
        _, routed = close_capabilities(version)
        if jobs and routed and version.get("lane_jobs") is True:
            payload["jobs"] = jobs
        elif jobs:
            left = (f"; its mux-jobs on {ctx.MACHINE['label']} were left as they are (its {engine(its=True)} predates "
                    "lane jobs: sync the mux component there)")
        if rex and not routed:
            raise LaneError("its peer cannot close a Rex lane's block (sync the mux component there)")
        check()
        if routed:
            if stamped:
                payload["recover_missing"] = True
            answer = remote("close-mirror", *args, "--data", json.dumps(payload), "--timeout-ms", str(timeout_ms),
                            timeout=timeout_ms / 1000 + 10 * CALL_S + 30
                            + (lane_jobs.STOP_TIMEOUT_S * 4 if jobs == "stop" else 0))
            if answer.get("jobs_running") is True and answer.get("closed") is False:
                # Refused there before its pane was touched: nothing to record here either.
                return False, f"{name}: {answer.get('error') or 'it still owns a running mux-job there'}"
            if answer.get("closed") is not True and answer.get("absent") is not True:
                raise LaneError(answer.get("error") or "peer did not confirm its pane closed")
            if (answer.get("backend") != "rex" if rex else answer.get("session") != session) or not same_identity(
                    {"pane_id": pane, **identity_fields(answer)}, snapshot):
                raise LaneError("peer did not confirm the requested identity and session")
            if answer.get("absent") is True:
                if (not stamped or answer.get("ok") is not True or answer.get("closed") is not False
                        or answer.get("released") is not False or answer.get("pane") != pane):
                    raise LaneError("invalid absence confirmation from peer")
                absent = True
                failure = (f"the mirror and lane pane are absent on {ctx.MACHINE['label']}, "
                           "but pane close and mirror release were not confirmed")
            else:
                if not isinstance(answer.get("pane"), str) or not answer["pane"]:
                    raise LaneError("peer did not confirm its pane closed")
                pane, closed = answer["pane"], True
                if answer.get("ok") is not True or answer.get("released") is not True:
                    raise LaneError(answer.get("error") or "peer did not confirm mirror removal")
                released, verified = True, stamped
                # The trust agy or Codex saved there, forgotten there: "trust", or "agy" from a
                # peer that knows only agy's.
                for key in ("trust", "agy"):
                    if isinstance(answer.get(key), str):
                        note = answer[key]
                        break
                if "jobs" in payload:
                    note += jobs_note(*(str(answer[key]) for key in ("jobs_stopped", "jobs")
                                        if isinstance(answer.get(key), str)))
        else:
            # Older protocol 2 peers require separate close and release. Target/session come from
            # the start, not from a fresh --machine lookup. Do not follow names or infer proof here.
            with pinned_herdr(session, target=snapshot["target"]):
                wait_to_close(name, pane, timeout_ms, follow_moves=False)
                pane = close_pane(name, pane, check, follow_moves=False)
            closed = True
            answer = remote("release", *args, "--data", json.dumps(payload), timeout=60)
            if answer.get("ok") is not True or answer.get("released") is not True:
                raise LaneError(answer.get("error") or "peer did not confirm mirror removal")
            if "generation" in answer and answer["generation"] != snapshot.get("generation"):
                raise LaneError("peer confirmed a different generation")
            released = True
            note = " (peer acknowledged release without verifying the generation during pane close)"
    except LaneError as error:
        action = "mirror release" if closed else "pane close and mirror release"
        failure = f"{action} not confirmed on {ctx.MACHINE['label']}: {error}"
    return finish_close(name, snapshot, pane, closed=closed, released=released, verified=verified,
                        absent=absent, failure=failure, note=note + (left if closed else ""), ack=ack)


def finish_close(name: str, snapshot: dict, pane: str, *, closed: bool, released: bool, verified: bool,
                 absent: bool = False, failure: str = "", note: str = "", ack: bool = True) -> tuple[bool, str]:
    machine = ctx.MACHINE["label"] if ctx.MACHINE else None
    where = f" on {machine}" if machine else ""
    revoked: list[str] = []
    with records_locked():
        if changed := record_changed(name, snapshot):
            return changed
        if closed and not machine:
            state_path(name, ".checkpoints").unlink(missing_ok=True)
        if closed or absent:
            if ack:  # accepted and closed: its result is handled; a suspend keeps it owed
                ledger.acknowledge(name, via="close")
            try:
                state_path(name, ".lane").unlink()
            except FileNotFoundError:
                return True, f"{name}: its start record is already gone; no further release performed"
            if snapshot.get("orchestrate") is True:  # a coordinator lane's delegated grants end with it
                if revoked := revoke_subject(name, snapshot.get("generation"), "its lane closed"):
                    note += f" (grants revoked: {', '.join(revoked)})"
        if verified and not snapshot.get("starting"):
            try:
                write_json(state_path(name, ".released"), {"v": 1, "lane": name, "generation": snapshot["generation"],
                           "pane_id": snapshot["pane_id"], "machine": machine, "released_at": time.time()})
            except OSError as error:
                note += f" (release evidence could not be written: {error})"
        # Append while fenced against a later start. In an auto-close, result delivery is still staged.
        ledger.append(name, "close", pane=pane, recorded_pane=snapshot["pane_id"], machine=machine,
                      released=released, failure=failure or None, by=ledger.coordinator_pane(), **identity_fields(snapshot))
        if closed:
            log(state_path(name, ".log"), f"closed pane {pane}{where}" + (f"; {failure}" if failure else ""))
        elif absent:
            log(state_path(name, ".log"), f"removed only its matching start record; {failure}")
    # The lanes on other machines still carrying a revoked grant (a lane a root took over keeps running): their
    # mirrors stripped too, outside the records lock (an SSH call); an unreachable one is named (PR #135 review F7).
    if problems := strip_remote_holders([grant for grant in revoked if " " not in grant]):
        note += (f" (unreachable mirror: {'; '.join(problems)}: those lanes keep the revoked grant's capabilities "
                 "there until their own expiry; run lane grant revoke again once it is reachable)")
    if released:
        autoprune.trigger()  # at most once a day, in the background: no scan here
    if failure:
        prefix = f"pane {pane}{where} closed; " if closed else "removed only its matching start record; " if absent else ""
        return False, f"{name}: {prefix}{failure}"
    return True, f"{name}: pane {pane}{where} closed and released{note}"


def close_caller() -> LocalPanes:
    """What close_refusal asks about this caller: its panes per local multiplexer, each asked once and only
    when a lane's coordinator lives there. Independent of the lane being worked on (ctx.BACKEND)."""
    return LocalPanes()


def close_refusal(name: str, snapshot: dict, caller: LocalPanes) -> str | None:
    """Why this caller may not close the lane: another coordinator pane that still lives started it.

    The coordinator is judged on its own multiplexer (pane_backend): a Rex coordinator closing a lane a
    live Herdr coordinator started (or the reverse) is refused like any other caller."""
    coordinator = live_owner(snapshot, caller)  # its coordinator pane gone: orphaned, anyone may release it
    if coordinator is None or ancestor(snapshot, coordinator, caller):
        return None
    return (f"{name}: started by coordinator pane {coordinator}, which is still open; close it from there, or "
            "pass --take-over")


def ancestor(snapshot: dict, coordinator: str, caller: LocalPanes) -> bool:
    """Whether the caller is the coordinator of the coordinator lane that started this lane (its `parent`, whose
    pane is the lane's coordinator): a root may close its sub-coordinator's lanes."""
    parent = snapshot.get("parent")
    record = start_record(parent) if isinstance(parent, str) and parent else None
    if not record or record.get("machine") or record.get("pane_id") != coordinator:
        return False
    above = record.get("coordinator")
    own = caller.own(pane_backend(above)) if isinstance(above, str) and above else None
    return bool(own) and own.get("pane_id") == above


def cascade(name: str, snapshot: dict | None, args: argparse.Namespace,
            caller: LocalPanes | None) -> tuple[bool, str] | None:
    """A coordinator lane's own lanes before it: None when it has none (or the caller may not close it, which
    close_lane says); with --cascade each is closed first, a refusal otherwise. (False, why) stops its close."""
    if not snapshot or snapshot.get("machine"):
        return None
    lanes = children(name, snapshot.get("pane_id"))
    if not lanes:
        return None
    if caller is not None and (refusal := close_refusal(name, snapshot, caller)):
        return False, refusal
    names = ", ".join(lane for lane, _ in lanes)
    if not getattr(args, "cascade", False):
        return False, (f"{name}: coordinator lane with live lanes of its own ({names}): pass --cascade to close them "
                       f"first, close them yourself, or take them over ({ctx.TOOL} send <lane> --take-over); "
                       "left open")
    failed = []
    for lane, record in lanes:
        try:
            closed, message = close_lane(lane, record, args.timeout_min if args.wait else 0, caller=None,
                                         jobs="stop" if getattr(args, "stop_jobs", False) else "close")
        except (LaneError, OSError) as error:
            closed, message = False, f"{lane}: {error}"
        print(message, flush=True)
        if not closed:
            failed.append(lane)
    if failed:
        return False, f"{name}: left open: its lane(s) {', '.join(failed)} did not close"
    return None


def close(args: argparse.Namespace) -> int:
    caller = None if args.take_over else close_caller()
    failed = 0
    for name in args.names:
        try:
            snapshot = start_record(name)
            closed, message = cascade(name, snapshot, args, caller) or close_lane(
                name, snapshot, args.timeout_min if args.wait else 0, caller=caller,
                jobs="stop" if getattr(args, "stop_jobs", False) else "close")
        except (LaneError, OSError) as error:
            closed, message = False, f"{name}: {error}"
        print(message, flush=True)
        failed |= not closed
    prune_state()
    return failed
