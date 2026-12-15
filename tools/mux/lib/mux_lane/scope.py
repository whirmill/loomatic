"""A coordinator lane's lanes (a sub-coordinator, `lane start --role coordinator`): the tree its records hold.

Its record names its role (api.coordinator_lane) and the start bounds its depth (starting.depth_refusal, the
setting LANE_MAX_DEPTH); this module finds its lanes (their record names it as `parent` and its pane as
`coordinator`), coordinator lanes among them, for the status tree and close --cascade. Records, never the
environment, decide each of these.
"""
from __future__ import annotations

from .state import lane_records


def is_child(sub_name: str, sub_pane: object, record: dict) -> bool:
    """Whether a start record is a lane of coordinator lane `sub_name` (whose pane is `sub_pane`)."""
    return bool(sub_name) and record.get("parent") == sub_name and record.get("coordinator") == sub_pane


def children(sub_name: str, sub_pane: object) -> list[tuple[str, dict]]:
    """The start records here of the lanes coordinator lane `sub_name` started and still owns."""
    return [(name, record) for name, record in lane_records() if is_child(sub_name, sub_pane, record)]
