"""Herdr backends of the multiplexer-neutral commands that live in the mux library (docs/mux.md): mux-job (job.py).

lane, mux-layout and mux-service run the herdr component's herdr-lane, herdr-layout and herdr-service on Herdr;
mux-job's Herdr backend shares mux_job's core with the Rex one, so it lives here and herdr/bin/herdr-job runs it.
The Herdr modules it imports (herdr_events) live in the sibling Herdr library, ~/.local/lib/herdr (installed,
herdr component) or herdr/lib (repository), appended to sys.path here when present.
"""
from __future__ import annotations

import sys
from pathlib import Path


def _herdr_lib() -> None:
    """~/.local/lib/mux -> ~/.local/lib/herdr, mux/lib -> herdr/lib; appended, so it never shadows the mux library."""
    lib = Path(__file__).resolve().parents[1]
    for herdr in (lib.parent / "herdr", lib.parent.parent / "herdr/lib"):
        if (herdr / "herdr_events.py").is_file():
            if str(herdr) not in sys.path:
                sys.path.append(str(herdr))
            return


_herdr_lib()
