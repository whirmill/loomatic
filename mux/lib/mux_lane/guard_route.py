"""The multiplexer route a lane record carries for the exec-time lane guard.

The guard binds a lane's identity by asking the multiplexer that runs the lane's pane for that pane's root
process (lane_authority.pane_root). Asked through the caller's PATH and REX_SERVER / HERDR_SOCKET_PATH, a lane
could stand up a fake multiplexer that vouches for a sibling's record; so the writer of the record (lane start for
a local lane, the peer's `record` op for a mirror) stores here how it reaches the multiplexer itself, and the guard
asks only that: `{"program": <absolute rex/herdr path>, "server": <Rex endpoint or Herdr socket>, "session":
<Herdr session>}`, nested so no routing key of the record (a top-level `session` means a remote route) changes.
A coordinator sends none on the wire: the peer's `record` op resolves its own and replaces any it is given, and an
older peer writes a mirror without the key (the legacy path), so the remote protocol is unchanged.
"""
from __future__ import annotations

import json
import os
import shutil
import subprocess

from .errors import LaneError

ROUTE_KEY = "multiplexer"
ROUTE_TIMEOUT_S = 10


def rex_route() -> dict | None:
    """This process's Rex: the CLI the lane engine runs (rex_bin) and the endpoint its server answers on."""
    from .backend_rex import rex_bin, rex_json
    try:
        program = rex_bin()
        endpoint = rex_json("whoami", "--json", timeout=ROUTE_TIMEOUT_S, local=True).get("endpoint")
    except LaneError:
        return None
    program = shutil.which(program) if os.sep not in program else program
    if not program or not isinstance(endpoint, str) or not endpoint:
        return None
    return {"program": os.path.abspath(program), "server": endpoint}


def herdr_route(session: str | None) -> dict | None:
    """This process's Herdr: the CLI on its PATH and the socket of `session` (a mirror's pinned session), else the
    one a plain `herdr` call reaches here (HERDR_SOCKET_PATH, else the default session), with its session name."""
    program = shutil.which("herdr")
    if not program:
        return None
    try:
        done = subprocess.run([program, "session", "list", "--json"], capture_output=True, text=True,
                              timeout=ROUTE_TIMEOUT_S, check=False, stdin=subprocess.DEVNULL)
        rows = json.loads(done.stdout).get("sessions") if done.returncode == 0 else None
    except (OSError, subprocess.SubprocessError, ValueError, AttributeError):
        return None
    rows = [row for row in rows or [] if isinstance(row, dict) and isinstance(row.get("name"), str)
            and isinstance(row.get("socket_path"), str) and os.path.isabs(row["socket_path"])]
    named = os.environ.get("HERDR_SOCKET_PATH") if session is None else None
    if session is not None:
        found = [row for row in rows if row["name"] == session]
    elif named:
        found = [row for row in rows if os.path.realpath(row["socket_path"]) == os.path.realpath(named)]
        if not found and os.path.isabs(named):
            return {"program": os.path.abspath(program), "server": named}  # a socket outside the named sessions
    else:
        found = [row for row in rows if row.get("default") is True]
    if len(found) != 1:
        return None
    return {"program": os.path.abspath(program), "server": found[0]["socket_path"], "session": found[0]["name"]}


def guard_route(backend: str, session: str | None = None) -> dict | None:
    """The record's ROUTE_KEY value for a lane on `backend` run by this machine's multiplexer; None when this
    process cannot say. The record keeps the key either way: null binds no pane, so its lane holds no capability at
    exec time, while a legacy record without the key keeps the former route (pane_root's legacy
    path)."""
    return rex_route() if backend == "rex" else herdr_route(session)
