#!/usr/bin/env python3
"""`installer/sync.py verify --live`'s Codex plugins diagnostic (stage 15, GF-1): an adapter that runs the repository
CLI tests/repo/check_codex_plugins.py, live part included, against this home's installed Codex, with the arguments it is
given. verify dispatches it only when the install record selects the codex component and codex is on PATH.
"""
from __future__ import annotations

import sys

sys.dont_write_bytecode = True

from codex_live import forward  # noqa: E402  (beside this file)

if __name__ == "__main__":
    raise SystemExit(forward("check_codex_plugins.py", sys.argv[1:]))
