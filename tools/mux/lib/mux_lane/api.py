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
from dataclasses import dataclass

import herdr_shared
import mux_heavy
import mux_shared

from . import ctx
from .backend import LocalPanes, chosen_name, current, record_backend
from .backend_herdr import (  # noqa: F401  (Herdr's transport, re-exported for its callers)
    call_bound, herdr, herdr_argv, herdr_json, pane_run,
)
from .config import LANE_NAME
from .errors import LaneError
from .state import lane_records, state_path

UNNAMED_LANE = mux_shared.UNNAMED_LANE  # a lane whose name is gone


def submit(lane: str, text: str) -> tuple[str | None, str, str | None]:
    """Submit; return (blocking message or None, note for the outcome, what the submission showed:
    working, blocked, exited or unconfirmed; None only when nothing was sent). A blocking message with
    `unconfirmed`: the call failed once the prompt may have gone in."""
    return current().submit(lane, text)


def lane_look(lane: str, *, restore: bool = True,
              record: dict | None = None) -> tuple[str | None, str | None, str | None, str | None]:
    """(pane, state, error, note) of the lane's agent now; note is a harness error (settled) or the dialog
    text (blocked) when the backend knows it (Rex), else None."""
    return current().look(lane, restore=restore, record=record)


def look_time(pane: str | None) -> float | None:
    """When the report the pane's last look read was made (the backend's look_time); None without one."""
    return current().look_time(pane) if pane else None


def lane_agent(lane: str, *, restore: bool = True, record: dict | None = None) -> tuple[str | None, str | None, str | None]:
    """(pane, state, error) of the lane's agent now; the lane may be an agent name or a pane ID."""
    return lane_look(lane, restore=restore, record=record)[:3]


def restore_identity(lane: str, record: dict | None = None) -> bool:
    return current().restore_identity(lane, record)


def own_pane() -> dict:
    """The caller's own pane: {pane_id, tab_id, workspace_id, label}, or LaneError with the recovery."""
    return current().own_pane()


def own_pane_env() -> str | None:
    """The caller's pane ID from its environment (the provider's pane_env: HERDR_PANE_ID, REX_BLOCK on Rex)."""
    return os.environ.get(current().pane_env) or None


def panes() -> list[dict]:
    """The live panes ({pane_id, label, ...}) of the lane's server; LaneError when it cannot be asked."""
    return current().panes()


def live_panes() -> set[str]:
    return {item["pane_id"] for item in panes()}


def live_lanes(skip: str, here: LocalPanes | None = None) -> list[tuple[str, dict]]:
    """The start records here of the other live lanes of this machine, each asked on the multiplexer its record
    names (a Herdr lane counts when a Rex lane starts, and the reverse), on `here` when the caller already listed
    them. A multiplexer that cannot be asked counts as having no live lane. (A lane this machine forwarded to
    another is that machine's: it is counted there.)"""
    records = [(lane, record) for lane, record in lane_records() if lane != skip and not record.get("machine")]
    here = here or LocalPanes()
    return [row for row in records if row[1].get("pane_id") in (here.live(record_backend(row[1]) or "herdr") or ())]


def wait_state(target: str, until: tuple[str, ...] | None, timeout_ms: int) -> tuple[str | None, str | None]:
    """Until the lane's agent is in one of `until` (None: settled): (state, None) or (None, error code)."""
    return current().wait_state(target, until, timeout_ms)


def agent_name(pane: str) -> str | None:
    return current().agent_name(pane)


def named_agent(name: str) -> str | None:
    return current().named_agent(name)


def send_keys(target: str, *keys: str) -> None:
    current().send_keys(target, *keys)


def shell_pid(pane: str) -> int:
    return current().shell_pid(pane)


def close_pane_id(pane: str) -> None:
    """Close a lane's pane: the error, ending "(pane_not_found)", for one already gone (LaneProvider.close_lane)."""
    current().close_lane(pane)


def notify_failure(title: str, body: str, *, sound: bool = True, timeout: float | None = None) -> str | None:
    """A notification on this machine's multiplexer: None when shown, else why not."""
    return current().notice(title, body, sound=sound, timeout=timeout)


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
    here naming the caller's own pane, labeled like that lane. None for a coordinator. The shims' variable alone,
    or a lane started before the rename (only its former variables set), is a lane whose name is gone
    (UNNAMED_LANE).

    The caller's pane is looked for on the process's multiplexer, then on any other whose terminal
    variables it carries (a Rex lane running `lane` on Herdr, a Herdr lane running `lane` on Rex); with no backend
    chosen (`lane` outside any session) only on those."""
    named = mux_shared.lane_var()
    if named:
        return named
    # A lane started before the rename, or the shims of a lane started before the guard's retirement (#167).
    if mux_shared.in_lane_env() or mux_shared.lane_var("_SHIMS"):
        return UNNAMED_LANE
    # Records whose pane lives on this machine's server (a remote lane's start record does not).
    local = [(name, record) for name, record in lane_records() if not record.get("machine")]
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
        found = next((name for name, record in local
                      if record.get("pane_id") == own.get("pane_id") and own.get("label") == name), None)
        if found:
            return found
    return None


@dataclass(frozen=True)
class Sub:
    """A coordinator lane (a sub-coordinator) the caller runs in, as its own record names it: its name, its pane
    (its lanes' `coordinator`), whether its coordinator is on another machine (a sub forwarded here), its pane's
    workspace (its lanes' `coordinator_workspace`) and its depth (1 for a root's lane; its lanes are one deeper,
    starting.depth_refusal bounds them)."""
    name: str
    pane: str
    remote: bool  # its coordinator is on another machine (a sub forwarded here)
    workspace: str | None = None
    depth: int = 1


def role_record(lane: str) -> tuple[dict | None, bool, str | None]:
    """Lane `lane`'s start record on this machine (a lane started here, or forwarded here by another machine):
    (record, its coordinator is on another machine, None) or (None, False, why not)."""
    try:
        start = json.loads(state_path(lane, ".lane").read_text())
    except FileNotFoundError:
        start = None
    except (OSError, ValueError):
        return None, False, "its start record is unreadable"
    if start is not None and not isinstance(start, dict):
        return None, False, "its start record is unreadable"
    if start is None:
        return None, False, "it has no record here"
    if start.get("machine"):
        return None, False, f"it runs on {start['machine']} (mirrored there before #220)"
    return start, bool(start.get("coordinator_machine")), None


def coordinator_lane(lane: str) -> tuple[Sub | None, str]:
    """Whether lane `lane` (the caller's) is a coordinator lane: (Sub, "") when `lane` is a valid lane name and its
    own record here names role coordinator, orchestrate true and a depth (a whole number >= 1; how deep it may start
    lanes is the start's check, starting.depth_refusal); else (None, the first condition that failed). A plain role
    check (#167): the record decides, the caller's environment only names the lane."""
    if lane == UNNAMED_LANE:
        return None, "its name is gone"
    if not isinstance(lane, str) or not LANE_NAME.fullmatch(lane):
        return None, "LOOMATIC_LANE is not a valid lane name"
    record, remote, error = role_record(lane)
    if record is None:
        return None, str(error)
    depth = record.get("depth")
    if record.get("role") != "coordinator" or record.get("orchestrate") is not True:
        return None, "it is not a coordinator lane"
    if type(depth) is not int or depth < 1:
        return None, f"its record has depth {depth!r}, not a whole number >= 1"
    pane = record.get("pane_id")
    if not isinstance(pane, str) or not pane:
        return None, "its record names no pane"
    workspace = record.get("workspace_id")
    return Sub(lane, pane, remote, workspace if isinstance(workspace, str) and workspace else None, depth), ""


def start_role(here: LocalPanes | None = None, *, action: str = "starts lanes") -> Sub | None:
    """Only the root and coordinator lanes start lanes: None for a root (no lane), the caller's coordinator lane
    (also as ctx.SUB) for one whose record says so (coordinator_lane); any other lane is refused before anything is
    created. Every other lane command works from any lane. `here`: the caller's panes (caller_lane); `action`: what
    the refusal says only they do (`lane remote pause` and `resume` are theirs too)."""
    lane = caller_lane(here)
    if not lane:
        return None
    sub, why = coordinator_lane(lane)
    if sub is not None:
        ctx.SUB = sub
        return sub
    raise LaneError(f"refused inside lane {lane} ({why}): only a root coordinator, or a coordinator lane a root "
                    f"started ({ctx.TOOL} start --role coordinator), {action}; ask a root for it. Put what you "
                    f"need in your result file (RESULT: BLOCKED <question>) or record it with {ctx.TOOL} checkpoint.")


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
        workspace, created = herdr_shared.project_workspace(herdr_json, "this machine", label, cwd, lane)
    except herdr_shared.HerdrError as error:
        raise LaneError(str(error)) from None
    return workspace, {"tab": created["tab"], "root_pane": created["root_pane"]} if created else None


HEAVY_BIN = ""  # a lane-heavy script whose `status --json` stands in for the in-process report (tests only)


def heavy_report(*, live: bool = False) -> dict | None:
    """Slot, load and lane-budget report: in-process via mux_heavy, or a subprocess when the HEAVY_BIN constant
    names a script (mux_shared.constant). `live`: with this machine's live count (`live`, mux_heavy.live_count), as
    `lane-heavy status --json` always reports it.

    Returns None when the report fails (for example, an unusable slot directory or a failing HEAVY_BIN): in-process,
    any exception degrades to None, as a failing subprocess did.
    """
    if override := mux_shared.constant("mux_lane.api.HEAVY_BIN", HEAVY_BIN):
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
    """The lane's recent screen from its multiplexer here: (text, None) or (None, error)."""
    return current().screen_text(lane, lines)


def recorded_lane(pane: str) -> str | None:
    """The lane whose start record here names this pane (a lane started here, or forwarded here)."""
    return next((lane for lane, data in lane_records() if data.get("pane_id") == pane), None)
