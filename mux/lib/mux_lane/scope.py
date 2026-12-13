"""What a coordinator lane (a sub-coordinator, `lane start --role coordinator` from a root) may orchestrate.

Its record grants it (api.coordinator_grant); this module bounds it: it drives only the lanes it started (their
record names it as `parent` and its pane as `coordinator`), whatever the lane_ownership guard's mode, and never
with --take-over; it never starts another coordinator lane (delegation nests at most one coordinator level); and its
lanes' capabilities stay within its own (delegation never broadens authority). Records, never the environment,
decide each of these.
"""
from __future__ import annotations

import argparse
from collections.abc import Iterable

from . import ctx
from .api import Sub
from .config import MAX_DEPTH
from .errors import LaneError
from .grants import check_delegation
from .ownership import lane_of
from .state import lane_records


def is_child(sub_name: str, sub_pane: object, record: dict) -> bool:
    """Whether a start record is a lane of coordinator lane `sub_name` (whose pane is `sub_pane`)."""
    return (bool(sub_name) and record.get("parent") == sub_name and record.get("coordinator") == sub_pane
            and record.get("orchestrate") is not True)


def children(sub_name: str, sub_pane: object) -> list[tuple[str, dict]]:
    """The start records here of the lanes coordinator lane `sub_name` started and still owns."""
    return [(name, record) for name, record in lane_records() if is_child(sub_name, sub_pane, record)]


def check_scope(sub: Sub, command: str, targets: Iterable[str]) -> None:
    """Refuse, before anything changes, a target that is not one of the sub's own lanes here."""
    for target in targets:
        found = lane_of(target, pane_ids=command in ("send", "wait"))
        if found is None or found[2] or not is_child(sub.name, sub.pane, found[1]):
            raise LaneError(f"{target}: not a lane of coordinator lane {sub.name}, which drives only the lanes it "
                            f"started (--take-over included); its own coordinator or a root drives it")


def check_sub_take_over(sub: Sub, take_over: bool) -> None:
    """A coordinator lane never takes a lane over: its own lanes already name its pane, and a take-over from it
    would move one to whichever pane its multiplexer variables name (detaching it from the sub's tree)."""
    if take_over:
        raise LaneError(f"--take-over is refused inside coordinator lane {sub.name}: its lanes already name its pane "
                        "as their coordinator; drive them without it (a root takes a lane over)")


def check_sub_start(sub: Sub, args: argparse.Namespace) -> None:
    """A coordinator lane starts plain lanes only, never another coordinator lane."""
    if getattr(args, "role", None) == "coordinator":
        raise LaneError(f"coordinator lane {sub.name} cannot start another coordinator lane (max depth {MAX_DEPTH}): "
                        f"start {args.name} from a root coordinator")


def check_sub_allow(sub: Sub, lane: str, caps: Iterable[str], *, cwd: str | None = None,
                    remote: bool = False) -> dict:
    """Capabilities a coordinator lane grants its lane are its own (its record's), never more, never a
    never-grantable one, within its delegated grant while that stands and never one the lane's repository keeps
    (mux_lane/grants.py check_delegation). Returns the grant fields the lane's record carries."""
    caps = list(caps)
    beyond = [cap for cap in caps if cap not in sub.allow]
    if beyond:
        raise LaneError(f"{lane}: {','.join(beyond)} is beyond coordinator lane {sub.name}'s own capabilities "
                        f"({','.join(sub.allow) or 'none'}): delegation never broadens authority; a root grants it "
                        f"({ctx.TOOL} grant add {sub.name} ... after the owner's answer, or {ctx.TOOL} allow "
                        f"{sub.name} +CAP)")
    return check_delegation(sub, lane, caps, cwd=cwd, remote=remote)
