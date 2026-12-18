#!/usr/bin/env python3
"""`installer/sync.py verify --live`'s Claude Code account check (stage 15, VL-2): is the installed claude signed in?

  check_claude_auth.py

It runs `claude auth status --json` and nothing else: no login, no token refresh, no model prompt or inference. It
prints only the category (signed in, not signed in, unavailable, failed), never the account, organization or e-mail
the status holds. Exit: 0 signed in, 1 otherwise.
"""
from __future__ import annotations

import json
import shutil
import subprocess
import sys

NAME = "[check_claude_auth]"


def status() -> tuple[bool, str]:
    """(signed in, the category line): from `claude auth status --json`'s loggedIn only."""
    claude = shutil.which("claude")
    if not claude:
        return False, "unavailable: claude is not on PATH"
    try:
        done = subprocess.run([claude, "auth", "status", "--json"], capture_output=True, text=True, timeout=30,
                              stdin=subprocess.DEVNULL, check=False)
    except (OSError, subprocess.SubprocessError) as error:
        return False, f"failed: claude auth status could not run ({type(error).__name__})"
    if done.returncode:
        return False, f"failed: claude auth status exited {done.returncode}"
    try:
        report = json.loads(done.stdout)
    except ValueError:
        return False, f"failed: claude auth status --json printed no JSON (exit {done.returncode})"
    if not isinstance(report, dict) or not isinstance(report.get("loggedIn"), bool):
        return False, "failed: claude auth status --json has no loggedIn field"
    if not report["loggedIn"]:
        return False, "not signed in: sign in to Claude Code yourself (claude auth login), then rerun"
    return True, "signed in (claude auth status)"


def main() -> int:
    ok, line = status()
    print(f"{NAME} {line}", file=sys.stdout if ok else sys.stderr)
    return 0 if ok else 1


if __name__ == "__main__":
    raise SystemExit(main())
