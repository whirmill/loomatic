"""The lane's multiplexer calls, through its backend (backend.py): Herdr's or Rex's.

The names here are what the rest of mux_lane uses; each asks the backend of the lane being worked on
(its start record's, else the launcher's). herdr, herdr_json and the route helpers are Herdr's own
(backend_herdr.py), kept here for the Herdr machine route (a lane on a Rex host goes through the Rex backend's
own route, `rex -S HOST`).
"""
from __future__ import annotations

import json
import os
import subprocess
import sys
from collections.abc import Callable
from dataclasses import dataclass
from typing import cast

import herdr_shared
import mux_heavy
import mux_shared
from lane_auth.lanes import MUX_ROUTE_KEY, pane_root, process_ancestors

from . import ctx
from .backend import LocalPanes, chosen_name, current, current_name, pane_backend, record_backend
from .backend_herdr import (  # noqa: F401  (Herdr's transport, re-exported for its callers)
    call_bound, herdr, herdr_argv, herdr_json, herdr_session, mirror_route, pane_run, pinned_herdr,
)
from .config import LANE_NAME, MAX_DEPTH, ORCHESTRATING_DEPTH
from .errors import LaneError
from .state import lane_records, state_path

UNNAMED_LANE = "(unnamed)"  # a lane whose name is gone (lane_authority.UNNAMED_LANE)


def submit(lane: str, text: str) -> tuple[str | None, str, str | None]:
    """Submit; return (blocking message or None, note for the outcome, what the submission showed:
    working, blocked, exited or unconfirmed; None when nothing was sent)."""
    return current().submit(lane, text)


def lane_look(lane: str, *, restore: bool = True,
              record: dict | None = None) -> tuple[str | None, str | None, str | None, str | None]:
    """(pane, state, error, note) of the lane's agent now; note is a harness error (settled) or the dialog
    text (blocked) when the backend knows it (Rex), else None."""
    return current().look(lane, restore=restore, record=record)


def lane_agent(lane: str, *, restore: bool = True, record: dict | None = None) -> tuple[str | None, str | None, str | None]:
    """(pane, state, error) of the lane's agent now; the lane may be an agent name or a pane ID."""
    return lane_look(lane, restore=restore, record=record)[:3]


def restore_identity(lane: str, record: dict | None = None) -> bool:
    return current().restore_identity(lane, record)


def own_pane() -> dict:
    """The caller's own pane: {pane_id, tab_id, workspace_id, label}, or LaneError with the recovery."""
    return current().own_pane()


def own_pane_env() -> str | None:
    """The caller's pane ID from its environment (HERDR_PANE_ID, REX_BLOCK on Rex)."""
    return current().own_pane_env()


def panes(local: bool = False) -> list[dict]:
    """The live panes ({pane_id, label, ...}) of the lane's server; LaneError when it cannot be asked."""
    return current().panes(local)


def live_panes(local: bool = False) -> set[str]:
    return {item["pane_id"] for item in panes(local)}


def live_lanes(label: str | None, skip: str, here: LocalPanes | None = None) -> list[tuple[str, dict]]:
    """The start records here of the other live lanes on machine `label` (None: this one).

    A remote machine's lanes are asked there, those of the multiplexer being started on (a Herdr machine's,
    or a Rex host's); this machine's are each asked on the multiplexer their record names (a Herdr lane counts
    when a Rex lane starts, and the reverse), on `here` when the caller already listed them. A multiplexer that
    cannot be asked counts as having no live lane."""
    records = [(lane, record) for lane, record in lane_records() if lane != skip and record.get("machine") == label]
    if label:
        records = [row for row in records if (record_backend(row[1]) or "herdr") == current_name()]
        if not records:  # none to find there: no pane list over SSH
            return []
        try:
            found = live_panes()
        except LaneError:
            return []
        return [row for row in records if row[1].get("pane_id") in found]
    here = here or LocalPanes()
    return [row for row in records if row[1].get("pane_id") in (here.live(record_backend(row[1]) or "herdr") or ())]


def wait_state(target: str, until: tuple[str, ...] | None, timeout_ms: int) -> tuple[str | None, str | None]:
    """Until the lane's agent is in one of `until` (None: settled): (state, None) or (None, error code)."""
    return current().wait_state(target, until, timeout_ms)


def agent_name(pane: str, local: bool = False) -> str | None:
    return current().agent_name(pane, local)


def named_agent(name: str) -> str | None:
    return current().named_agent(name)


def send_keys(target: str, *keys: str) -> None:
    current().send_keys(target, *keys)


def shell_pid(pane: str) -> int:
    return current().shell_pid(pane)


def close_pane_id(pane: str) -> None:
    current().close_pane(pane)


def notify_failure(title: str, body: str, *, sound: bool = True, timeout: float | None = None) -> str | None:
    """A notification on this machine's multiplexer: None when shown, else why not."""
    return current().notify(title, body, sound=sound, timeout=timeout)


def mux_label() -> str:
    """"Herdr" or "Rex": the lane's multiplexer, in messages."""
    return current().label


def server_status_command(label: str | None) -> str:
    """How the user checks the lane's multiplexer server: the server on its machine `label`, else this machine's."""
    if current().name == "herdr":
        return f"herdr machine status {label}" if label else "herdr status"
    return f"rex -S {label} whoami" if label else "rex whoami"


# Which local multiplexer's terminal the caller may sit in, by the variables each exports there.
PANE_ENV = {"rex": ("REX_BLOCK",), "herdr": ("HERDR_PANE_ID", "HERDR_ENV")}


def caller_lane(here: LocalPanes | None = None) -> str | None:
    """The lane the caller runs in: LOOMATIC_LANE (exported in every lane's pane by `start`), else a lane record
    here naming the caller's own pane, labeled like that lane (an adopted lane's, whatever its label: it has no
    lane variable, and its process may rename its pane). None for a coordinator. The shims' variable alone,
    or a lane started before the rename (only its former variables set), is a lane whose name is gone
    (UNNAMED_LANE).

    The caller's pane is looked for on the process's multiplexer, then on any other whose terminal
    variables it carries (a Rex lane running `lane` on Herdr, a Herdr lane running `lane` on Rex); with no backend
    chosen (`lane` outside any session) only on those."""
    named = mux_shared.lane_var()
    if named:
        return named
    # A lane started before the rename, or the lane's exec-time guard (which only lane start sets) alone.
    if mux_shared.in_lane_env() or mux_shared.lane_var("_SHIMS"):
        return UNNAMED_LANE
    # Records whose pane lives on this machine's server (a remote lane's start record does not).
    local = [(name, record) for name, record in lane_records() if not record.get("machine")] + lane_records(".mirror")
    if not local:
        return None
    here = here or LocalPanes()
    first = chosen_name()
    order = ([first] if first else []) + [name for name, keys in PANE_ENV.items()
                                          if name != first and any(os.environ.get(key) for key in keys)]
    for backend in order:
        own = here.own(backend)
        if own is None:
            continue
        # An adopted lane carries no lane variable (nothing could set them in its running process): its record
        # naming the caller's pane is enough, whatever its label (the pane's process may rename it).
        found = next((name for name, record in local
                      if record.get("pane_id") == own.get("pane_id")
                      and (own.get("label") == name or record.get("adopted") is True)), None)
        if found:
            return found
    return None


@dataclass(frozen=True)
class Sub:
    """A coordinator lane (a sub-coordinator) the caller runs in, as its own record grants it: its name, its pane
    (its lanes' `coordinator`), its capabilities (a ceiling for its lanes'), whether that record is a mirror
    (a sub started from another machine) and its pane's workspace (its lanes' `coordinator_workspace`)."""
    name: str
    pane: str
    allow: tuple[str, ...]
    mirror: bool
    workspace: str | None = None


def grant_record(lane: str) -> tuple[dict | None, bool, str | None]:
    """The record that may grant lane `lane` orchestration on this machine: its start record when it runs here,
    else its mirror (a lane started from another machine). (record, is mirror, None) or (None, False, why not)."""
    try:
        start = json.loads(state_path(lane, ".lane").read_text())
    except FileNotFoundError:
        start = None
    except (OSError, ValueError):
        return None, False, "its start record is unreadable"
    if start is not None and not isinstance(start, dict):
        return None, False, "its start record is unreadable"
    if start is not None and not start.get("machine"):
        return start, False, None
    try:
        mirror = json.loads(state_path(lane, ".mirror").read_text())
    except FileNotFoundError:
        return None, False, "it has no record here"
    except (OSError, ValueError):
        return None, False, "its mirror record is unreadable"
    return (mirror, True, None) if isinstance(mirror, dict) else (None, False, "its mirror record is unreadable")


def bound_to_caller(record: dict, *, root_of: Callable[[dict, dict[str, str]], int | None] = pane_root,
                    ancestors: Callable[[], set[int]] = process_ancestors) -> bool:
    """Whether the caller runs inside the record's own pane, as the exec-time guard binds a lane (lane_auth.lanes
    exec_lane): the multiplexer running that pane, asked only through the route the record names (its absolute
    program and server, never the caller's PATH, LANE_REX, REX_*/HERDR_* or MUX_BACKEND), reports that pane's root
    process as this process or one of its ancestors. A record without a route, or no answer: not bound (fail
    closed); a process can leave its pane's tree, never join another's."""
    if not isinstance(record.get(MUX_ROUTE_KEY), dict):
        return False
    root = root_of(record, dict(os.environ))
    return root is not None and root in ancestors()


def coordinator_grant(lane: str, here: LocalPanes | None = None, *,
                      root_of: Callable[[dict, dict[str, str]], int | None] = pane_root,
                      ancestors: Callable[[], set[int]] = process_ancestors) -> tuple[Sub | None, str]:
    """Whether lane `lane` (the caller's) may orchestrate: (Sub, "") only when `lane` is a valid lane name, its own
    record here names role coordinator, orchestrate true and depth 1, its generation is the caller's
    LOOMATIC_LANE_GENERATION, its pane is the caller's own and the caller runs inside that pane's process tree
    (bound_to_caller, through the record's own multiplexer route); else (None, the first condition that failed).
    Fail closed: records and the process tree, never the environment, grant it (the variables only pick the record
    to try). `root_of`/`ancestors`: bound_to_caller's seams."""
    if lane == UNNAMED_LANE:
        return None, "its name is gone"
    if not isinstance(lane, str) or not LANE_NAME.fullmatch(lane):
        return None, "LOOMATIC_LANE is not a valid lane name"
    record, mirror, error = grant_record(lane)
    if record is None:
        return None, str(error)
    depth = record.get("depth")
    if record.get("role") != "coordinator" or record.get("orchestrate") is not True:
        if type(depth) is int and depth >= MAX_DEPTH:
            return None, f"it is a lane of coordinator lane {record.get('parent') or '?'} (depth {depth}, max {MAX_DEPTH})"
        return None, "it is not a coordinator lane"
    if type(depth) is not int or depth != ORCHESTRATING_DEPTH:
        return None, f"its record has depth {depth!r}, not {ORCHESTRATING_DEPTH}"
    generation = mux_shared.lane_var("_GENERATION")
    if not generation or record.get("generation") != generation:
        return None, "its LOOMATIC_LANE_GENERATION does not match its record"
    pane = record.get("pane_id")
    if not isinstance(pane, str) or not pane:
        return None, "its record names no pane"
    own = (here or LocalPanes()).own(pane_backend(pane))
    if not own or own.get("pane_id") != pane:
        return None, "the caller's pane is not the one its record names"
    if not bound_to_caller(record, root_of=root_of, ancestors=ancestors):
        return None, "the caller does not run inside its record's pane (process tree, through its recorded multiplexer)"
    allow = record.get("allow")
    caps = tuple(cap for cap in allow if isinstance(cap, str)) if isinstance(allow, list) else ()
    workspace = record.get("workspace_id")
    return Sub(lane, pane, caps, mirror, workspace if isinstance(workspace, str) and workspace else None), ""


def refuse_in_lane(command: str, *, env_only: bool = False, here: LocalPanes | None = None,
                   coordinator_ok: bool = False) -> Sub | None:
    """Only a root coordinator orchestrates: start, send, wait, close and ack are a lane's coordinator's.
    `coordinator_ok`: a coordinator lane (lane start --role coordinator, from a root) may run this command too,
    when coordinator_grant says so; it is returned (also as ctx.SUB) and None for a root. `env_only`: judge by
    the lane variables alone (LOOMATIC_LANE, its _SHIMS, a lane started before the rename; no multiplexer call).
    `here`: the caller's panes, shared with a later check of the same command (ownership.judge)."""
    if env_only:
        lane = mux_shared.lane_var() or (UNNAMED_LANE if mux_shared.in_lane_env() or mux_shared.lane_var("_SHIMS")
                                         else None)
    else:
        lane = caller_lane(here)
    if not lane:
        return None
    why = "this command is a root coordinator's only"
    if coordinator_ok and not env_only:
        sub, why = coordinator_grant(lane, here)
        if sub is not None:
            ctx.SUB = sub
            return sub
    raise LaneError(f"refused inside lane {lane} ({why}): only a root coordinator, or a coordinator lane a root "
                    f"started ({ctx.TOOL} start --role coordinator), starts, prompts, waits on, acknowledges or "
                    "closes lanes; ask a root for it. Put what you need in your result file (RESULT: BLOCKED "
                    f"<question>) or record it with {ctx.TOOL} checkpoint; whoami, status and checkpoint stay "
                    "available.")


def lane_screen(name: str) -> list[str] | None:
    """The lane's screen (on its machine), lines with runs of spaces collapsed; None if unreadable."""
    return current().screen_lines(name)


def project_workspace(label: str | None, cwd: str, lane: str) -> tuple[str, dict | None]:
    """The lane machine's workspace for the coordinator's project: (its ID, the created root pane or None).

    It is the one labeled like the coordinator's own workspace, created without focus
    when missing (its first tab then hosts the lane, so no idle shell is left behind; that shell starts
    with the lane's marker).
    """
    try:
        machine = cast(dict, ctx.MACHINE)  # a start on another machine: its route is set
        workspace, created = herdr_shared.project_workspace(herdr_json, machine["label"], label, cwd, lane)
    except herdr_shared.HerdrError as error:
        raise LaneError(str(error)) from None
    return workspace, {"tab": created["tab"], "root_pane": created["root_pane"]} if created else None


def heavy_report(*, live: bool = False) -> dict | None:
    """Slot, load and lane-budget report: in-process via mux_heavy, or subprocess when LANE_HEAVY_BIN is set
    (mux_heavy.heavy_env). `live`: with this machine's live count (`live`, mux_heavy.live_count), as
    `lane-heavy status --json` always reports it.

    Returns None when the report fails (for example, LANE_HEAVY_DIR_REQUIRED without LANE_HEAVY_DIR or a
    failing LANE_HEAVY_BIN): in-process, any exception degrades to None, as a failing subprocess did.
    """
    if (found := mux_heavy.heavy_env("BIN")) is not None:
        override = found[1]
        try:
            result = subprocess.run([sys.executable, override, "status", "--json"], capture_output=True, text=True,
                                    timeout=30)
            return json.loads(result.stdout) if result.returncode == 0 else None
        except (OSError, ValueError, subprocess.SubprocessError):
            return None
    try:
        return mux_heavy.status_report(live=live)
    except Exception:  # noqa: BLE001 - the report is advisory; lane status and start must never fail on it
        return None


def screen_text(lane: str, lines: int | None) -> tuple[str | None, str | None]:
    """The lane's recent screen from its multiplexer (Herdr: this machine's, or the lane machine's through
    `herdr --machine` when MACHINE is set): (text, None) or (None, error)."""
    return current().screen_text(lane, lines)


def recorded_lane(pane: str) -> str | None:
    """The lane whose record here names this pane: its start record (a local lane; a remote lane's names a pane of
    another machine, whose ID may collide with one here), else its mirror record (a lane started from another
    machine runs here, its start record on the coordinator's machine)."""
    return next((lane for suffix in (".lane", ".mirror") for lane, data in lane_records(suffix)
                 if data.get("pane_id") == pane and (suffix == ".mirror" or not data.get("machine"))), None)
