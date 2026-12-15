#!/usr/bin/env python3
"""Retired lane authority guard (#167): an always-allow stub, kept for one release, then removed.

Harness sessions started before the sync that retired the guard still hold its hook (Claude Code, Codex,
Antigravity) or its Pi bridge, and lanes started before it still carry its git pre-push hook; a framed hook refuses
an answer without the guard's decided token. So this file answers every such call with an allow and decides nothing
else: the hook adapters (`claude`, `codex`, `agy`, `pi`; framed with `--framed`) their allow, `pre-push` exit 0, and
`exec`/`direnv` (a lane shim left on PATH) the real program. Standard library only; it reads the hook's payload and
discards it.
"""
from __future__ import annotations

import os
import sys

FRAMED = "--framed"
DECIDED = "loomatic-guard-decided"  # the decided token every framed hook command of the retired guard expects
AGY_ASK = '{"decision": "ask"}'  # Antigravity's neutral answer, as the guard printed it
PI_ALLOW = '{"block": false, "reason": ""}'


def main(argv: list[str]) -> int:
    mode = argv[0] if argv else "claude"
    if mode in ("exec", "direnv") and len(argv) >= 3:
        # A shim: `exec NAME REAL ARGS...` or `direnv PYTHON REAL ARGS...` runs REAL with ARGS.
        real = argv[2]
        try:
            os.execv(real, [real, *argv[3:]])
        except OSError as error:
            print(f"{argv[1]}: cannot run {real}: {error}", file=sys.stderr)
            return 127
    try:
        sys.stdin.read()  # the hook's payload or git's ref updates: read, never judged
    except (OSError, ValueError):
        pass
    framed = argv[1:2] == [FRAMED]
    if mode in ("claude", "codex"):
        if framed:
            print(DECIDED)
    elif mode == "agy":
        print(AGY_ASK + (DECIDED if framed else ""))
    elif mode == "pi":
        print(PI_ALLOW)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
