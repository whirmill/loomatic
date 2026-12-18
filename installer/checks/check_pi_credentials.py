#!/usr/bin/env python3
"""`installer/sync.py verify --live`'s Pi credential check (stage 15, VL-2): does Pi have a local credential?

  check_pi_credentials.py

Local and offline: it reads Pi's auth.json ($PI_CODING_AGENT_DIR, else ~/.pi/agent) and checks that it is a JSON
object with at least one provider entry. It never runs pi, contacts a provider, refreshes a token or logs in, and it
prints only the number of providers, never their names or tokens. Whether the credential still works is the
user's to see in pi. Exit: 0 present, 1 missing or unreadable.
"""
from __future__ import annotations

import json
import os
import sys
from pathlib import Path

NAME = "[check_pi_credentials]"


def auth_file() -> Path:
    agent = os.environ.get("PI_CODING_AGENT_DIR")
    return (Path(agent) if agent else Path.home() / ".pi/agent") / "auth.json"


def presence(path: Path) -> tuple[bool, str]:
    """(present, the category line) for Pi's auth.json at `path`."""
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
    except FileNotFoundError:
        return False, f"not signed in: no {path.name} in Pi's agent directory (run /login in pi yourself)"
    except (OSError, ValueError) as error:
        return False, f"failed: Pi's {path.name} is unreadable ({type(error).__name__})"
    if not isinstance(data, dict):
        return False, f"failed: Pi's {path.name} is not a JSON object"
    providers = [value for value in data.values() if isinstance(value, dict) and value]
    if not providers:
        return False, f"not signed in: Pi's {path.name} holds no provider credential (run /login in pi yourself)"
    return True, f"{len(providers)} provider credential{'s' if len(providers) != 1 else ''} present (local, not validated)"


def main() -> int:
    ok, line = presence(auth_file())
    print(f"{NAME} {line}", file=sys.stdout if ok else sys.stderr)
    return 0 if ok else 1


if __name__ == "__main__":
    raise SystemExit(main())
