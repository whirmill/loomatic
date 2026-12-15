#!/usr/bin/env python3
"""After the fake-rex suites: no process of this run is left (tools/mux/tests/fakes/fake_rex_hygiene.py).

A process belongs to the run when its command line carries the run's temporary prefix, `fakerex-<run>-`, with
<run> from --run or FAKE_REX_RUN (tools/mux/tests/conftest.py sets one per pytest run and runs this when the session ends).
Processes outside the prefix (another run's, a long-lived orphan of an older suite) are never counted or touched.
It waits up to --grace seconds for the run's fakes to end on their own, then lists what is left and fails; it
never signals anything.
"""
from __future__ import annotations

import argparse
import os
import sys
import time
from pathlib import Path

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))
from fake_rex_hygiene import carrying  # noqa: E402


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    parser.add_argument("--run", default=os.environ.get("FAKE_REX_RUN"),
                        help="the run id the suites ran with (default: FAKE_REX_RUN)")
    parser.add_argument("--grace", type=float, default=5.0, help="seconds to let the run's fakes end (default 5)")
    args = parser.parse_args()
    if not args.run:
        parser.error("no run id: pass --run RUN or set FAKE_REX_RUN (tools/mux/tests/conftest.py sets it for the suite)")
    prefix = f"fakerex-{args.run}-"
    deadline = time.monotonic() + max(0.0, args.grace)
    while True:
        left = carrying(prefix)
        if not left or time.monotonic() >= deadline:
            break
        time.sleep(0.2)
    if left:
        print(f"[fake-rex] {len(left)} process(es) of run {args.run} left after {args.grace:g} s:")
        for pid, command in sorted(left.items()):
            print(f"  {pid} {command[:200]}")
        return 1
    print(f"[fake-rex] no process of run {args.run} left")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
