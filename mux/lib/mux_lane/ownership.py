"""Who may drive a lane: its recorded coordinator pane, judged on that pane's own multiplexer.

`lane close` refuses another live coordinator's lane outright (closing.close_refusal). `lane send`, `allow`,
`brief` and `put` go through the gated guard `lane_ownership` (guards.guard_mode): off is silent, warn (the
default) proceeds with one line and a `guard` event in the lane's history, enforce refuses naming the owner
and --take-over. --take-over makes the caller's pane the lane's coordinator (a `take-over` event), whatever
the mode. An orphan (its coordinator pane gone) is anyone's. A remote lane is judged here, on its
coordinator's machine, before any call reaches the lane's machine. `wait` and `watch` send nothing: never
judged.
"""
from __future__ import annotations

import sys

from . import ctx, ledger
from .backend import LocalPanes, pane_backend
from .config import LANE_NAME
from .errors import LaneError
from .guards import guard_mode
from .state import lane_records, log, start_record, state_path, update_record

GUARD = "lane_ownership"
DRIVING = ("send", "allow", "brief", "put")


def live_owner(record: dict, caller: LocalPanes) -> str | None:
    """The lane's coordinator pane when it is not the caller's and may still be open (alive, or it cannot be
    asked: fail closed); None for the caller's own lane, a lane with no coordinator and an orphan."""
    coordinator = record.get("coordinator")
    if not coordinator:
        return None
    own = caller.own(pane_backend(coordinator))
    if own and own.get("pane_id") == coordinator:
        return None
    if caller.alive(coordinator) is False:
        return None  # its coordinator pane is gone: the lane is orphaned
    return coordinator


def lane_of(target: str) -> tuple[str, dict] | None:
    """The lane a `send` target (a lane name or a pane ID) stands for, with its start record here; None for
    a pane no local start record names (a bare agent) and a lane started from another machine."""
    record = start_record(target) if LANE_NAME.fullmatch(target) else None
    if record:
        return target, record
    if LANE_NAME.fullmatch(target):
        return None
    # A pane ID addresses a pane of this machine: only a local lane's record can name it.
    return next(((name, data) for name, data in lane_records(".lane")
                 if data.get("pane_id") == target and not data.get("machine")), None)


def caller_pane(caller: LocalPanes, prefer: str | None) -> dict | None:
    """The caller's own pane: on the launcher's multiplexer first, then the lane coordinator's, then the other."""
    for name in dict.fromkeys(item for item in (ctx.LAUNCHER_BACKEND, prefer, "rex", "herdr") if item):
        if (own := caller.own(name)) and own.get("pane_id"):
            return own
    return None


def take_over(command: str, lane: str, record: dict, caller: LocalPanes) -> None:
    """Make the caller's pane the lane's coordinator (its start record), report it and record it."""
    old = record.get("coordinator")
    own = caller_pane(caller, pane_backend(old) if old else None)
    if own is None:
        raise LaneError(f"{lane}: --take-over needs your own pane, and none was found on Rex or Herdr here; "
                        "nothing was changed")
    new = own["pane_id"]
    if new == old:
        return

    def change(data: dict) -> bool:
        if data.get("pane_id") != record.get("pane_id") or data.get("coordinator") != old:
            return False
        data["coordinator"] = new
        if own.get("workspace_id"):
            data["coordinator_workspace"] = own["workspace_id"]
        return True

    if update_record(state_path(lane, ".lane"), change) is None:
        raise LaneError(f"{lane}: its start record changed or is gone; --take-over changed nothing")
    ledger.append(lane, "take-over", command=command, owner=old, to=new, by=new)
    log(state_path(lane, ".log"), f"{command} --take-over: coordinator {old or 'none'} -> {new}")
    print(f"{ctx.TOOL} {command}: {lane}: took over from coordinator pane {old or '(none)'}; your pane {new} is "
          "now its coordinator", file=sys.stderr, flush=True)


def check(command: str, target: str, *, take_over_lane: bool = False, here: LocalPanes | None = None) -> None:
    """The `lane_ownership` guard of a command that drives the lane `target` (a lane name, or a pane ID for
    send); raises LaneError when enforced, before anything is read on or sent to the lane's machine."""
    mode = guard_mode(GUARD)
    if mode == "off" and not take_over_lane:
        return
    found = lane_of(target)
    if found is None:
        return
    lane, record = found
    caller = here or LocalPanes()
    if take_over_lane:
        take_over(command, lane, record, caller)
        return
    owner = live_owner(record, caller)
    if owner is None:
        return
    if mode == "enforce":
        raise LaneError(f"{lane}: coordinator pane {owner} owns this lane and is still open; drive it from there, "
                        f"or pass --take-over to make your pane its coordinator ({GUARD} guard: enforce)")
    print(f"{ctx.TOOL} {command}: warning: {lane} belongs to coordinator pane {owner}, still open; proceeding. "
          f"To refuse: [guards] {GUARD} = \"enforce\" in mux/config.toml or MUX_GUARD_{GUARD.upper()}=enforce; "
          "--take-over makes your pane its coordinator", file=sys.stderr, flush=True)
    ledger.append(lane, "guard", guard=GUARD, mode=mode, command=command, owner=owner,
                  by=ledger.coordinator_pane())
