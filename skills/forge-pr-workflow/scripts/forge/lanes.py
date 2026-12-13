"""What a delegated lane may run."""
from __future__ import annotations

import json
import math
import re
import time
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


GRANTS_DIR = "grants"  # lane_auth.grants.GRANTS_DIR
GRANT_ID = re.compile(r"G-[A-Za-z0-9][A-Za-z0-9-]{0,63}")  # lane_auth.grants.GRANT_ID


def timestamp(value: object) -> float | None:
    """A record's Unix time: a finite int or float, never a bool or a string (lane_auth.grants.timestamp)."""
    if type(value) not in (int, float):
        return None
    number = float(value)  # type: ignore[arg-type]
    return number if math.isfinite(number) else None


def record_allow(data: dict, *, mirror: bool, state: Path, now: float | None = None) -> set[str]:
    """What a lane record's `allow` grants now, as the lane authority guard reads it (mirror of record_allow in
    mux/lib/lane_auth/grants.py): nothing when its `expires` is not a number in the future, or when the grant it
    names has no record here that stands (present, readable, not revoked, not expired; a mirror's grant with no
    record here holds until the mirror's own `expires`); with an active grant, only what the grant carries too."""
    now = time.time() if now is None else now
    allowed = {str(item) for item in data.get("allow") or []}
    if "expires" in data:
        expires = timestamp(data.get("expires"))
        if expires is None or expires <= now:
            return set()
    if "grant" not in data:
        return allowed
    grant_id = data.get("grant")
    if not isinstance(grant_id, str) or not GRANT_ID.fullmatch(grant_id):
        return set()
    try:
        grant = json.loads((state / GRANTS_DIR / f"{grant_id}.json").read_text())
    except FileNotFoundError:
        return allowed if mirror and "expires" in data else set()
    except (OSError, UnicodeError, ValueError):
        return set()
    if not isinstance(grant, dict) or grant.get("id") not in (None, grant_id) or grant.get("revoked_at") is not None:
        return set()
    expires = timestamp(grant.get("expires_at"))
    caps = grant.get("capabilities")
    if expires is None or expires <= now or not isinstance(caps, list):
        return set()
    return allowed & {cap for cap in caps if isinstance(cap, str)}


def lane_records(lane: str, environ: dict[str, str]) -> tuple[list[set[str]], list[set[str]]]:
    """The allow lists of the lane's records on this machine, as (by pane, by name): the records naming the
    caller's HERDR_PANE_ID or REX_BLOCK, and the lane's own record by name, a record that is both being in both
    (a local start record or the mirror of a lane started elsewhere, never a remote lane's start record).

    Mirror of lane_records in mux/lib/lane_auth/lanes.py (this package is installed on its own, under each
    harness's skills); scripts/test_lane_authority.py keeps the two equal."""
    panes = {environ.get("HERDR_PANE_ID"), environ.get("REX_BLOCK")} - {None, ""}  # a Herdr pane, a Rex block
    state = Path(environ.get("XDG_STATE_HOME") or Path(environ.get("HOME") or Path.home()) / ".local/state") / "lane"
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
        allowed = record_allow(data, mirror=path.suffix == ".mirror", state=state)  # its grant and expiry
        if data.get("pane_id") in panes:
            by_pane.append(allowed)
        if path.stem == wanted:
            by_name.append(set(allowed))
    return by_pane, by_name


def recorded_lane_allow(lane: str, environ: dict[str, str]) -> set[str] | None:
    """The lane's capabilities from its records on this machine, like the lane authority guard: the records
    naming the caller's pane, else the lane's own record by name (lane_records); authoritative whether or not
    `lane allow` changed them, several give what all allow. None without a record: only then does the
    environment's list (env_allow) hold. Mirror of recorded_allow in mux/lib/lane_auth/lanes.py."""
    by_pane, by_name = lane_records(lane, environ)
    found = by_pane or by_name
    return set.intersection(*found) if found else None
