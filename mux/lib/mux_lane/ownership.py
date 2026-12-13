"""Who may drive a lane: its recorded coordinator pane, judged on that pane's own multiplexer.

`lane close` refuses another live coordinator's lane outright (closing.close_refusal). `lane send`, `allow`,
`brief` and `put` go through the gated guard `lane_ownership` (guards.guard_mode): off is silent, warn (the
default) proceeds with one line and a `guard` event in the lane's history, enforce refuses naming the owner
and --take-over. --take-over makes the caller's pane the lane's coordinator (a `take-over` event), whatever
the mode. An orphan (its coordinator pane gone) is anyone's. A remote lane is judged here, on its
coordinator's machine, before any call reaches the lane's machine. `wait` and `watch` send nothing: never
judged.

Each command judges once its own arguments and inputs are valid (judge: a refusal raises, nothing changed
yet), then applies the verdict (Drive.apply: the take-over, or the warning) before it changes anything, or,
for `allow` on a remote lane, once the lane's machine took the change. Only `send` takes a pane ID.

On the lane's machine a remote lane has only its mirror record (`<lane>.mirror`): `send` there (by name or pane
ID) is judged too, its coordinator always taken for another machine's live pane (its liveness cannot be asked
here, and a pane ID there may collide with one here). Warn: one line and a `guard` event in this machine's
history of the lane; enforce: refused, MUX_GUARD_LANE_OWNERSHIP=off the way through for one call. --take-over
is refused on a mirror (the start record it changes is on the coordinator's machine).
"""
from __future__ import annotations

import os
import sys
import time
from dataclasses import dataclass

from lane_auth.grants import record_allow, timestamp

from . import ctx, ledger
from .backend import LocalPanes, named, pane_backend
from .config import LANE_NAME
from .errors import LaneError
from .guards import guard_mode
from .state import (
    lane_records, log, read_json, records_locked, same_identity, start_record, state_path, update_record,
)

GUARD = "lane_ownership"
ENFORCE_HINT = (f"To refuse: [guards] {GUARD} = \"enforce\" in mux/config.toml or "
                f"MUX_GUARD_{GUARD.upper()}=enforce")


def inherited_rex_block() -> bool:
    """Whether REX_BLOCK is only inherited: a Herdr pane (HERDR_ENV=1) started inside a Rex terminal carries the
    Rex block it runs in, which is not the caller's pane (unless MUX_BACKEND=rex says Rex is its multiplexer)."""
    return os.environ.get("HERDR_ENV") == "1" and os.environ.get("MUX_BACKEND", "").strip() != "rex"


def own_pane(caller: LocalPanes, name: str, *, strict: bool) -> dict | None:
    """The caller's own pane on multiplexer `name`; `strict` drops an inherited Rex block (inherited_rex_block)."""
    if strict and name == "rex" and inherited_rex_block():
        return None
    return caller.own(name)


def live_owner(record: dict, caller: LocalPanes, *, strict: bool = False) -> str | None:
    """The lane's coordinator pane when it is not the caller's and may still be open (alive, or it cannot be
    asked: fail closed); None for the caller's own lane, a lane with no coordinator and an orphan. `strict`
    (the lane_ownership guard; close keeps its own judgment): an inherited REX_BLOCK is not the caller's pane."""
    coordinator = record.get("coordinator")
    if not coordinator:
        return None
    own = own_pane(caller, pane_backend(coordinator), strict=strict)
    if own and own.get("pane_id") == coordinator:
        return None
    if caller.alive(coordinator) is False:
        return None  # its coordinator pane is gone: the lane is orphaned
    return coordinator


def mirror_record(lane: str) -> dict | None:
    data = read_json(state_path(lane, ".mirror"))
    return data if isinstance(data, dict) else None


def moved_pane_lane(target: str) -> tuple[str, dict, bool] | None:
    """The lane whose agent sits in Herdr pane `target` now (a layout move changes a pane's ID; the agent keeps
    the lane's name): one Herdr call, only for a pane ID no record names."""
    try:
        name = named("herdr").agent_name(target, local=True)
    except (LaneError, KeyError, TypeError):
        return None
    if not isinstance(name, str) or not LANE_NAME.fullmatch(name):
        return None
    record = start_record(name)
    if record is not None:
        local = bool(record) and not record.get("machine") and (record.get("backend") or "herdr") == "herdr"
        return (name, record, False) if local else None
    mirror = mirror_record(name)
    return (name, mirror, True) if mirror and (mirror.get("backend") or "herdr") == "herdr" else None


def lane_of(target: str, *, pane_ids: bool = False) -> tuple[str, dict, bool] | None:
    """The lane `target` stands for here: (name, record, whether that record is a mirror). A lane name names
    its start record; with `pane_ids` (send only) also a mirror record and a pane ID (a local lane's, a mirrored
    lane's, or a moved Herdr lane's). None for a bare agent and a lane with no record here."""
    if LANE_NAME.fullmatch(target):
        record = start_record(target)
        if record is not None:
            return (target, record, False) if record else None  # an empty record: a start still running
        mirror = mirror_record(target) if pane_ids else None
        return (target, mirror, True) if mirror else None
    if not pane_ids:
        return None
    # A pane ID addresses a pane of this machine: only a local lane's record, or a mirror, can name it.
    found = next(((name, data, False) for name, data in lane_records(".lane")
                  if data.get("pane_id") == target and not data.get("machine")), None)
    found = found or next(((name, data, True) for name, data in lane_records(".mirror")
                           if data.get("pane_id") == target), None)
    if found is None and pane_backend(target) == "herdr":
        found = moved_pane_lane(target)
    return found


def caller_pane(caller: LocalPanes, prefer: str | None) -> dict | None:
    """The caller's own pane: on the launcher's multiplexer first, then the lane coordinator's, then the other."""
    for name in dict.fromkeys(item for item in (ctx.LAUNCHER_BACKEND, prefer, "rex", "herdr") if item):
        if (own := own_pane(caller, name, strict=True)) and own.get("pane_id"):
            return own
    return None


@dataclass
class Drive:
    """The guard's verdict on one command that may go on: a take-over to record (`new`, the caller's pane) or a
    warning about the live `owner`; apply() carries it out."""
    command: str
    lane: str
    record: dict
    mode: str
    owner: str | None = None
    new: dict | None = None
    mirror: bool = False
    by: str | None = None

    def apply(self) -> None:
        if self.new is not None:
            take_over(self.command, self.lane, self.record, self.new)
        elif self.owner is not None:
            warn(self)


def detached_fields(data: dict, now: float | None = None) -> tuple[set[str], dict]:
    """A coordinator lane's lane a root takes over leaves its delegated grant (#116, PR #135 review): (what its record
    still holds now, record_allow: nothing once the grant expired or was revoked, so nothing is resurrected; the grant
    fields to set: `grant` removed, `expires` kept only while ahead). Its record is then a root's lane like any other,
    which the root widens with `lane allow` (no grant to stay within)."""
    from .state import state_dir

    now = time.time() if now is None else now
    held = record_allow(data, mirror=False, state=state_dir(), now=now)
    expires = timestamp(data.get("expires"))
    return held, {"grant": None, "expires": expires if expires is not None and expires > now else None}


def detach_grant(data: dict) -> None:
    """detached_fields applied to a record being changed (take_over): its capabilities cut to what still holds."""
    if "grant" not in data and "expires" not in data:
        return
    held, fields = detached_fields(data)
    data["allow"] = [cap for cap in data.get("allow") or [] if cap in held]
    for key, value in fields.items():
        if value is None:
            data.pop(key, None)
        else:
            data[key] = value


def take_over(command: str, lane: str, record: dict, own: dict) -> None:
    """Make the caller's pane (`own`) the lane's coordinator in its start record, report it and record it. Never
    from inside a coordinator lane (ctx.SUB; scope.check_sub_take_over refuses it first): fail closed."""
    if ctx.SUB is not None:
        raise LaneError(f"{lane}: --take-over is refused inside coordinator lane {ctx.SUB.name}; nothing was changed")
    old = record.get("coordinator")
    new = own["pane_id"]
    if new == old:
        return

    def change(data: dict) -> bool:
        if not same_identity(data, record) or data.get("coordinator") != old:
            return False
        data["coordinator"] = new
        if data.get("parent"):  # a coordinator lane's lane, now a root's own: depth 1 (still never orchestrates)
            data.pop("parent")
            data["depth"] = 1
            detach_grant(data)  # and no longer under its coordinator lane's grant
        if own.get("workspace_id"):
            data["coordinator_workspace"] = own["workspace_id"]
        else:
            data.pop("coordinator_workspace", None)  # the old coordinator's: never kept for the new one
        return True

    with records_locked():  # the record and its take-over event, in one order for every writer
        if update_record(state_path(lane, ".lane"), change) is None:
            raise LaneError(f"{lane}: its start record changed or is gone; --take-over changed nothing")
        ledger.append(lane, "take-over", command=command, owner=old, to=new, by=new)
    log(state_path(lane, ".log"), f"{command} --take-over: coordinator {old or 'none'} -> {new}")
    print(f"{ctx.TOOL} {command}: {lane}: took over from coordinator pane {old or '(none)'}; your pane {new} is "
          "now its coordinator", file=sys.stderr, flush=True)


def warn(drive: Drive) -> None:
    """Warn mode: one line on stderr and a `guard` event in the lane's history (here, for a mirror)."""
    if drive.mirror:
        host = drive.record.get("coordinator_host") or "another machine"
        print(f"{ctx.TOOL} {drive.command}: warning: {drive.lane} belongs to coordinator pane {drive.owner} on {host} "
              f"(started from there); proceeding. {ENFORCE_HINT}", file=sys.stderr, flush=True)
        ledger.append(drive.lane, "guard", guard=GUARD, mode=drive.mode, command=drive.command, owner=drive.owner,
                      owner_host=drive.record.get("coordinator_host"), mirror=True, by=drive.by)
        return
    print(f"{ctx.TOOL} {drive.command}: warning: {drive.lane} belongs to coordinator pane {drive.owner}, still open; "
          f"proceeding. {ENFORCE_HINT}; --take-over makes your pane its coordinator", file=sys.stderr, flush=True)
    ledger.append(drive.lane, "guard", guard=GUARD, mode=drive.mode, command=drive.command, owner=drive.owner,
                  by=drive.by)


def judge_mirror(command: str, lane: str, record: dict, mode: str, take_over_lane: bool) -> Drive | None:
    """A remote lane's mirror, on the lane's machine: its coordinator is another machine's pane, taken as live."""
    coordinator = record.get("coordinator")
    if not coordinator:
        return None
    host = record.get("coordinator_host") or "another machine"
    if take_over_lane:
        raise LaneError(f"{lane}: coordinator pane {coordinator} on {host} owns this lane (started from there); "
                        "--take-over works only on that machine and changed nothing: drive it from there, or send "
                        f"from here without --take-over (MUX_GUARD_{GUARD.upper()}=off for one call when enforced)")
    if mode == "enforce":
        raise LaneError(f"{lane}: coordinator pane {coordinator} on {host} owns this lane (started from there); "
                        f"drive it from there, or pass MUX_GUARD_{GUARD.upper()}=off for this call ({GUARD} guard: "
                        "enforce; --take-over works only on its coordinator's machine)")
    return Drive(command, lane, record, mode, owner=coordinator, mirror=True, by=ledger.coordinator_pane())


def judge(command: str, target: str, *, take_over_lane: bool = False, here: LocalPanes | None = None) -> Drive | None:
    """The `lane_ownership` verdict on a command that drives the lane `target` (a lane name, or a pane ID for
    send), once the command's own arguments are valid: raises LaneError on a refusal (enforce, or a --take-over
    that cannot be done), changing nothing; else what Drive.apply records (None: nothing to record)."""
    mode = guard_mode(GUARD)
    if mode == "off" and not take_over_lane:
        return None
    found = lane_of(target, pane_ids=command == "send")
    if found is None:
        return None
    lane, record, mirror = found
    if mirror:
        return judge_mirror(command, lane, record, mode, take_over_lane)
    caller = here or LocalPanes()
    if take_over_lane:
        old = record.get("coordinator")
        own = caller_pane(caller, pane_backend(old) if old else None)
        if own is None:
            raise LaneError(f"{lane}: --take-over needs your own pane, and none was found on Rex or Herdr here; "
                            f"nothing was changed (outside a pane: MUX_GUARD_{GUARD.upper()}=off for one call, "
                            "without --take-over)")
        return Drive(command, lane, record, mode, new=own)
    owner = live_owner(record, caller, strict=True)
    if owner is None:
        return None
    if mode == "enforce":
        raise LaneError(f"{lane}: coordinator pane {owner} owns this lane and is still open; drive it from there, "
                        f"or pass --take-over to make your pane its coordinator ({GUARD} guard: enforce)")
    by = (own_pane(caller, pane_backend(owner), strict=True) or {}).get("pane_id") or ledger.coordinator_pane()
    return Drive(command, lane, record, mode, owner=owner, by=by)
