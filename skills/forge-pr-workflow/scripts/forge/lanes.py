"""What a delegated lane may run."""
from __future__ import annotations

import json
import re
from pathlib import Path

LANE_STEPS = {"ready": "forge-ready", "finish": "forge-finish"}


UNNAMED_LANE = "(unnamed)"  # a lane whose name is gone (mux/lib/lane_authority.py)
LANE_VAR = "LOOMATIC_LANE"  # every lane variable: LOOMATIC_LANE<suffix> (mux/lib/lane_auth/lanes.py LANE_VAR)
# What a lane started before the rename to Loomatic carries instead: never read for its name or capabilities, only
# counted as a lane whose name is gone, which holds no capability (fail closed; lane_auth.lanes.FORMER_LANE_VAR).
FORMER_LANE_VAR = "DOTFILES_LANE"


def former_lane(environ: dict[str, str]) -> bool:
    """Whether a variable of a lane started before the rename (FORMER_LANE_VAR, FORMER_LANE_VAR_*) is set."""
    return any(value for key, value in environ.items()
               if key == FORMER_LANE_VAR or key.startswith(FORMER_LANE_VAR + "_"))


def env_allow(environ: dict[str, str]) -> set[str]:
    """The capabilities the environment says, as the lane authority guard reads them (lane_auth.lanes.env_allow):
    LOOMATIC_LANE_ALLOW."""
    return {item.strip() for item in (environ.get(LANE_VAR + "_ALLOW") or "").split(",") if item.strip()}


def lane_refusal(command: str, environ: dict[str, str]) -> str | None:
    """Why a delegated lane may not run this command, or None (outside a lane, or granted). A lane is LOOMATIC_LANE,
    else LOOMATIC_LANE_SHIMS (the lane's exec-time guard, which only lane start sets) or the former variables of a
    lane started before the rename: one whose name is gone holds no capability. A service window a lane started
    (LOOMATIC_LANE_SERVICE) holds none either."""
    name, capability = environ.get(LANE_VAR) or "", LANE_STEPS.get(command)
    lane = name or (UNNAMED_LANE if environ.get(LANE_VAR + "_SHIMS") or former_lane(environ) else None)
    if not lane or not capability:
        return None
    if environ.get(LANE_VAR + "_SERVICE"):
        return (f"lane {lane} cannot run forge-task {command} from a service window, which holds no capability; ask "
                f"the coordinator, who runs it itself")
    # A lane whose name is gone holds nothing; a named one, its records here, else the environment's list.
    recorded = recorded_lane_allow(name, environ) if name else set()
    if capability in (env_allow(environ) if recorded is None else recorded):
        return None
    return (f"lane {lane} lacks the {capability} capability; ask the coordinator, who runs forge-task "
            f"{command} itself or grants it with lane allow {lane} +{capability}")


def lane_records(lane: str, environ: dict[str, str]) -> tuple[list[set[str]], list[set[str]]]:
    """The allow lists of the lane's records on this machine, as (by pane, by name): the records naming the
    caller's HERDR_PANE_ID or REX_BLOCK, and the lane's own record by name, a record that is both being in both
    (a local start record or the mirror of a lane started elsewhere, never a remote lane's start record).

    Mirror of lane_records in mux/lib/lane_auth/lanes.py (this package is installed on its own, under each
    harness's skills); scripts/test_lane_authority.py keeps the two equal."""
    panes = {environ.get("HERDR_PANE_ID"), environ.get("REX_BLOCK")} - {None, ""}  # a Herdr pane, a Rex block
    state = Path(environ.get("XDG_STATE_HOME") or Path(environ.get("HOME") or Path.home()) / ".local/state") / "herdr-lane"
    wanted = re.sub(r"[^A-Za-z0-9_.-]", "_", lane)
    try:
        paths = sorted(state.glob("*.lane")) + sorted(state.glob("*.mirror"))
    except OSError:
        paths = []
    by_pane: list[set[str]] = []
    by_name: list[set[str]] = []
    for path in paths:
        if not panes and path.stem != wanted:
            continue
        try:
            data = json.loads(path.read_text())
        except (OSError, ValueError):
            continue
        if not isinstance(data, dict) or not isinstance(data.get("allow"), list) or (
                path.suffix == ".lane" and data.get("machine")):
            continue  # unreadable, or a remote lane's start record (its pane lives on another machine)
        if data.get("pane_id") in panes:
            by_pane.append({str(item) for item in data["allow"]})
        if path.stem == wanted:
            by_name.append({str(item) for item in data["allow"]})
    return by_pane, by_name


def recorded_lane_allow(lane: str, environ: dict[str, str]) -> set[str] | None:
    """The lane's capabilities from its records on this machine, like the lane authority guard: the records
    naming the caller's pane, else the lane's own record by name (lane_records); authoritative whether or not
    `lane allow` changed them, several give what all allow. None without a record: only then does the
    environment's list (env_allow) hold. Mirror of recorded_allow in mux/lib/lane_auth/lanes.py."""
    by_pane, by_name = lane_records(lane, environ)
    found = by_pane or by_name
    return set.intersection(*found) if found else None
