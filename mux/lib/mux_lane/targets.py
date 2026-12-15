"""The lane a target names here: a lane name (its start record, or a mirror record) or, for `send` and `wait`, a pane
ID (a local lane's, a mirrored lane's, or a moved Herdr lane's). Used by scope.check_scope."""
from __future__ import annotations

from .backend import named, pane_backend
from .config import LANE_NAME
from .errors import LaneError
from .state import lane_records, read_json, start_record, state_path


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
