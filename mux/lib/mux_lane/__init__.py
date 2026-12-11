"""The lane engine (`herdr-lane`, and `lane` on either backend): `herdr/bin/herdr-lane` and mux_rex/lane.py run
cli.main.

Installed as ~/.local/lib/mux/mux_lane (mux component). Its neutral helpers (mux_shared) sit beside it; the Herdr
modules it imports (herdr_shared for the Herdr backend and remote lanes, herdr_events for event waits) live in
the sibling Herdr library, ~/.local/lib/herdr (installed, herdr component) or herdr/lib (repository), put on
sys.path here when present.
"""
from __future__ import annotations

import sys
from pathlib import Path


def _herdr_lib() -> None:
    """~/.local/lib/mux -> ~/.local/lib/herdr, mux/lib -> herdr/lib; appended, so it never shadows the mux library."""
    lib = Path(__file__).resolve().parents[1]
    for herdr in (lib.parent / "herdr", lib.parent.parent / "herdr/lib"):
        if (herdr / "herdr_shared.py").is_file():
            if str(herdr) not in sys.path:
                sys.path.append(str(herdr))
            return


_herdr_lib()
