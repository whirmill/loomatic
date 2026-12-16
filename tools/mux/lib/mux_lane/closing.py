"""`lane close`."""
from __future__ import annotations

import argparse
import contextlib
import time
from collections.abc import Callable

from mux_job import core as job_core

from . import autoprune, ctx, ledger
from .backend import current_name
from .api import close_pane_id, lane_agent, wait_state
from .api import panes as pane_rows
from .checkouts import job_rows
from .config import KNOWN_SETTLED, SETTLED_UNTIL
from .errors import LaneError
from .scope import children
from .state import (
    identity_fields, lane_claim, log, prune_state, records_locked, same_identity, use_record, start_record, state_path,
    write_json,
)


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


def unsettled(status: str | None) -> bool:
    """A live harness a close without --force refuses: working, `unknown` (it reports nothing and its screen
    told nothing: it may still work) or any state it does not know. None: no agent (its harness is gone)."""
    return status is not None and status not in KNOWN_SETTLED


def wait_to_close(name: str, recorded: str, timeout_ms: int, *, follow_moves: bool = True,
                  force: bool = False) -> None:
    """--wait: until a working lane settles and an `unknown` one reaches a known settled state; on the timeout
    a refusal, or with --force nothing (the close goes on and stops it)."""
    if not timeout_ms:
        return
    deadline = time.monotonic() + timeout_ms / 1000
    found, status = close_target(name, recorded, follow_moves=follow_moves)
    target = name if found else recorded
    if status == "working":
        status, error = wait_state(target, SETTLED_UNTIL, timeout_ms)
        if error == "timeout":
            if force:
                return
            raise LaneError(f"still working after {timeout_ms / 60_000:g} min; stop it before closing, "
                            f"or close it with {ctx.TOOL} close {name} --force")
    if status == "unknown":
        left = round((deadline - time.monotonic()) * 1000)
        _, error = wait_state(target, KNOWN_SETTLED, left) if left > 0 else (None, "timeout")
        if error == "timeout" and not force:
            raise LaneError(f"its state is still unknown after {timeout_ms / 60_000:g} min (its harness reports "
                            f"none): inspect it ({ctx.TOOL} read {name}), then close it with "
                            f"{ctx.TOOL} close {name} --force")


def close_pane(name: str, recorded: str, check: Callable[[], None], *, follow_moves: bool = True,
               force: bool = False) -> str:
    """Close a settled pane under its caller's name claim, checking identity before acting.
    `force`: a working or `unknown` lane closes too: closing its pane stops its harness."""
    found, status = close_target(name, recorded, follow_moves=follow_moves)
    if status == "working" and not force:
        raise LaneError(f"still working; stop it, or close it with {ctx.TOOL} close {name} --wait "
                        "(Claude Code: run_in_background), or with --force to stop it now")
    if unsettled(status) and not force:
        raise LaneError(f"its state is {status} (not idle, done or blocked: it may still work): inspect it "
                        f"({ctx.TOOL} read {name}), then close it with {ctx.TOOL} close {name} --wait (until a "
                        "known idle, done or blocked state) or --force (stops it now)")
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
               force: bool = False) -> tuple[bool, str]:
    """Route and close using one snapshot. Any caller may close a lane: its coordinator (the pane that started it,
    in the record) is shown by `status`, never a refusal. `force` (--force): a working or `unknown` lane closes
    too, its history event saying `forced`.

    Its mux-jobs are no part of it: a running one of this lane (its name and start, jobs_note) is listed with how to
    stop it and goes on; whatever the owner, it keeps its worktree from another writer (checkouts.cwd_taken)."""
    if snapshot is None:
        return False, f"{name}: not started by {ctx.TOOL} start; close it yourself only if your task created it"
    if not same_identity(snapshot, snapshot):
        return False, f"{name}: its start record is empty or unreadable; left untouched"
    if snapshot.get("machine"):  # a mirrored lane's record (before #220): its route is retired
        return False, (f"{name}: started on {snapshot['machine']} before remote lanes were forwarded (#220): close it "
                       f"there by hand, then remove its record here ({state_path(name, '.lane')})")
    with records_locked():
        if changed := record_changed(name, snapshot):
            return changed
    use_record(snapshot)
    recorded = snapshot["pane_id"]
    timeout_ms = round(wait_min * 60_000)

    def check() -> None:
        with records_locked():
            if changed := record_changed(name, snapshot):
                raise LaneError(changed[1])

    try:
        wait_to_close(name, recorded, timeout_ms, force=force)
        with contextlib.ExitStack() as claim:
            with records_locked():
                if changed := record_changed(name, snapshot):
                    return changed
                if not claim.enter_context(lane_claim(name)):
                    return False, f"{name}: another start or close owns this lane; left untouched"
            pane = close_pane(name, recorded, check, force=force)
            return finish_close(name, snapshot, pane, closed=True, released=True,
                                verified=bool(snapshot.get("generation")), note=jobs_note(name, snapshot),
                                forced=force)
    except LaneError:
        with records_locked():
            if changed := record_changed(name, snapshot):
                return changed
        raise


def jobs_note(name: str, snapshot: dict) -> str:
    """The close message's tail: the running mux-jobs of this lane instance here (its name, and its start's
    generation when both sides recorded one), from `mux-job status`, each with its stop command; "" when none."""
    try:
        rows = job_rows()
    except LaneError as error:
        return f"; its mux-jobs could not be listed ({error}): mux-job status"
    generation = snapshot.get("generation")
    running = [row for row in rows if row.get("owner_lane") == name and row.get("state") not in job_core.FINAL
               and not (generation and row.get("owner_generation") and row["owner_generation"] != generation)]
    if not running:
        return ""
    shown = "; ".join(f"{row['name']} ({row.get('state')} {job_core.seconds(float(row.get('duration_s') or 0))}"
                      + (f", {row['summary']}" if row.get("summary") else "")
                      + f"; stop: MUX_BACKEND={row['backend']} mux-job stop {row['name']})" for row in running)
    return f"; its mux-job{'s' if len(running) != 1 else ''} left running: {shown}"


def finish_close(name: str, snapshot: dict, pane: str, *, closed: bool, released: bool, verified: bool,
                 absent: bool = False, failure: str = "", note: str = "", forced: bool = False) -> tuple[bool, str]:
    machine = None
    where = ""
    with records_locked():
        if changed := record_changed(name, snapshot):
            return changed
        if closed:
            state_path(name, ".checkpoints").unlink(missing_ok=True)
        if closed or absent:
            ledger.acknowledge(name, via="close")  # accepted and closed: its result is handled
            try:
                state_path(name, ".lane").unlink()
            except FileNotFoundError:
                return True, f"{name}: its start record is already gone; no further release performed"
        if verified and not snapshot.get("starting"):
            try:
                write_json(state_path(name, ".released"), {"v": 1, "lane": name, "generation": snapshot["generation"],
                           "pane_id": snapshot["pane_id"], "machine": machine, "released_at": time.time()})
            except OSError as error:
                note += f" (release evidence could not be written: {error})"
        # Append while fenced against a later start. In an auto-close, result delivery is still staged.
        ledger.append(name, "close", pane=pane, recorded_pane=snapshot["pane_id"], machine=machine,
                      released=released, failure=failure or None, by=ledger.coordinator_pane(),
                      forced=True if forced else None, **identity_fields(snapshot))
        if closed:
            log(state_path(name, ".log"), f"closed pane {pane}{where}" + (f"; {failure}" if failure else ""))
        elif absent:
            log(state_path(name, ".log"), f"removed only its matching start record; {failure}")
    if released:
        autoprune.trigger()  # at most once a day, in the background: no scan here
    if failure:
        prefix = f"pane {pane}{where} closed; " if closed else "removed only its matching start record; " if absent else ""
        return False, f"{name}: {prefix}{failure}"
    return True, f"{name}: pane {pane}{where} closed and released{' (--force)' if forced else ''}{note}"


def cascade(name: str, snapshot: dict | None, args: argparse.Namespace,
            above: frozenset[str] = frozenset()) -> tuple[bool, str] | None:
    """A coordinator lane's own lanes before it: None when it has none; with --cascade each is closed first (a
    coordinator lane among them with its own lanes first, down the tree), a refusal otherwise. (False, why) stops
    its close. `above`: the lanes being cascaded above this one; records naming one of them again (a loop) are
    refused, never followed."""
    if not snapshot or snapshot.get("machine"):
        return None
    lanes = children(name, snapshot.get("pane_id"))
    if any(lane in above or lane == name for lane, _ in lanes):
        return False, f"{name}: its records' parent links loop back to {name} or above it; left open"
    if not lanes:
        return None
    names = ", ".join(lane for lane, _ in lanes)
    if not getattr(args, "cascade", False):
        return False, (f"{name}: coordinator lane with live lanes of its own ({names}): pass --cascade to close them "
                       f"first, or close them yourself; left open")
    failed = []
    for lane, record in lanes:
        if record.get("forwarded") and ctx.FORWARDED is not None:
            # A lane this machine forwarded on (its pointer here), in a close forwarded here: forwarding goes one hop.
            from .forwarding import this_machine
            print(f"{lane}: runs on {record.get('machine')}, started from {this_machine()}: a forwarded close goes one "
                  f"hop: close it on {this_machine()} ({ctx.TOOL} close {lane}), then {name}", flush=True)
            failed.append(lane)
            continue
        if record.get("forwarded"):
            from .forwarding import close as forward_close
            try:  # a lane it started on another machine (its pointer): closed there, with its own lanes there
                closed, why = forward_close(lane, record, args)
            except (LaneError, OSError) as error:
                closed, why = False, f"{lane}: {error}"
            if why:
                print(why, flush=True)
            if not closed:
                failed.append(lane)
            continue
        try:
            closed, message = cascade(lane, record, args, above | {name}) or close_lane(
                lane, record, args.timeout_min if args.wait else 0, force=getattr(args, "force", False))
        except (LaneError, OSError) as error:
            closed, message = False, f"{lane}: {error}"
        print(message, flush=True)
        if not closed:
            failed.append(lane)
    if failed:
        return False, f"{name}: left open: its lane(s) {', '.join(failed)} did not close"
    return None


def close(args: argparse.Namespace) -> int:
    from .forwarding import checked_lane
    from .forwarding import close as forward_close
    failed = 0
    for name in args.names:
        try:
            if ctx.FORWARDED is None and (record := checked_lane(name)) is not None:
                # A lane on another machine: closed there (its output relayed), then its pointer here dropped.
                closed, why = forward_close(name, record, args)
                if why:
                    print(why, flush=True)
                failed |= not closed
                continue
            snapshot = start_record(name)
            closed, message = cascade(name, snapshot, args) or close_lane(
                name, snapshot, args.timeout_min if args.wait else 0, force=getattr(args, "force", False))
        except (LaneError, OSError) as error:
            closed, message = False, f"{name}: {error}"
        print(message, flush=True)
        failed |= not closed
    prune_state()
    return failed
