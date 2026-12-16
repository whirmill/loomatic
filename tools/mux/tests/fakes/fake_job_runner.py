#!/usr/bin/env python3
"""mux-job over the running fake provider (fake_running_provider.py), as an entry module runs it: the job pane's runner
(`runner <name> --token T`) and, for the cases that need the CLI as its own process (a wait's signals, a detaching wait,
a wait inside `... &`), any other subcommand. Its provider is the shared state file FAKE_RUNNING_STATE names, its own
pane FAKE_PANE_ID (unset: outside a pane)."""
from __future__ import annotations

import os
import sys
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.dont_write_bytecode = True
sys.path[:0] = [str(HERE), str(HERE.parents[1] / "lib")]

from fake_running_provider import RunningProvider  # noqa: E402
from mux_job import core  # noqa: E402


def main(argv: list[str]) -> int:
    provider = RunningProvider(Path(os.environ["FAKE_RUNNING_STATE"]), own=os.environ.get("FAKE_PANE_ID") or None,
                               error=core.job_error)
    return core.JobCore(provider, "mux-job over the running fake.\n\nIts tests.", Path(__file__).resolve()).main(argv)


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
