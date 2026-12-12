"""`lane guard`'s retirement text (docs/mux.md, "lane on Rex").

The lane tooling is one package, mux_lane (beside this one, in ~/.local/lib/mux or mux/lib), with a backend seam:
a lane's start record names its backend, so a lane started on Rex is driven through Rex and a Herdr lane through
Herdr. mux_dispatch.core.run_lane runs the lane engine in-process on both backends. `lane guard` is retired (the
Rex lane guard supervisor is gone): it says so, names how to stop a leftover one and exits 2.
"""
from __future__ import annotations

import sys

GUARD_RETIRED = ("lane: `lane guard` is retired: Rex has no lane guard any more (docs/mux.md). "
                 "Stop a leftover one with: mux-service stop lane-guard")


def main(argv: list[str]) -> int:
    if argv[:1] == ["guard"]:
        print(GUARD_RETIRED, file=sys.stderr)
        return 2
    from mux_dispatch.core import run_lane

    return run_lane(argv, "rex")
