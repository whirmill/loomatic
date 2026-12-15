"""A coordinator lane's lanes (a sub-coordinator, `lane start --role coordinator`): the tree its records hold.

Its record grants it (api.coordinator_grant) and the start bounds its depth (starting.depth_refusal, the setting
LANE_MAX_DEPTH); this module finds its lanes (their record names it as `parent` and its pane as `coordinator`),
coordinator lanes among them, for the status tree and close --cascade, and keeps its lanes' capabilities within
its own (delegation never broadens authority; that check goes with the lane authority guard). Records, never the
environment, decide each of these.
"""
from __future__ import annotations

from collections.abc import Iterable

from . import ctx
from .api import Sub
from .errors import LaneError
from .state import lane_records


def is_child(sub_name: str, sub_pane: object, record: dict) -> bool:
    """Whether a start record is a lane of coordinator lane `sub_name` (whose pane is `sub_pane`)."""
    return bool(sub_name) and record.get("parent") == sub_name and record.get("coordinator") == sub_pane


def children(sub_name: str, sub_pane: object) -> list[tuple[str, dict]]:
    """The start records here of the lanes coordinator lane `sub_name` started and still owns."""
    return [(name, record) for name, record in lane_records() if is_child(sub_name, sub_pane, record)]


def check_sub_allow(sub: Sub, lane: str, caps: Iterable[str]) -> None:
    """Capabilities a coordinator lane grants its lane are its own (its record's), never more."""
    beyond = [cap for cap in caps if cap not in sub.allow]
    if beyond:
        raise LaneError(f"{lane}: {','.join(beyond)} is beyond coordinator lane {sub.name}'s own capabilities "
                        f"({','.join(sub.allow) or 'none'}): delegation never broadens authority; a root grants it "
                        f"({ctx.TOOL} allow {sub.name} +CAP first)")
