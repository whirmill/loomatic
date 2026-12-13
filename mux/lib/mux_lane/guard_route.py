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
from pathlib import Path

from .errors import LaneError

ROUTE_KEY = "multiplexer"
ROUTE_TIMEOUT_S = 10
# Loomatic's rex shim (rex/bin/rex, installed as ~/.local/bin/rex) carries this line; it picks the Rex CLI from
# REX_BIN_DIR, REX_APP and HOME, so a record never names it (rex_route resolves past it).
REX_SHIM_MARK = b"Managed by the loomatic rex component"
REX_SHIM_HEAD = 4096
REX_APP_CLI = "Contents/Helpers/Rex Server.rex/Contents/MacOS/rex"  # inside Rex.app (rex/bin/rex's $bundled)


def rex_shim(path: str) -> bool:
    """Whether `path` is Loomatic's rex shim (a script carrying REX_SHIM_MARK); a file this process cannot read
    is none (no shell can run it as a script)."""
    try:
        with open(path, "rb") as handle:
            head = handle.read(REX_SHIM_HEAD)
    except OSError:
        return False
    return head.startswith(b"#!") and REX_SHIM_MARK in head


def shim_target(shim: str) -> str | None:
    """The Rex CLI Loomatic's rex shim would run for this process, in its order (REX_BIN_DIR, REX_APP, the
    server's copy under HOME, ~/Applications and /Applications Rex.app), never the shim itself nor another copy
    of it; None when there is none (the record then binds nothing: fail closed)."""
    from mux_shared import REX_APP_BIN
    home = os.environ.get("HOME") or ""
    candidates: list[Path] = []
    if bin_dir := os.environ.get("REX_BIN_DIR"):
        candidates.append(Path(bin_dir) / "rex")
    if app := os.environ.get("REX_APP"):
        candidates.append(Path(app) / REX_APP_CLI)
    candidates += [Path(home + "/" + REX_APP_BIN), Path(home + "/Applications/Rex.app") / REX_APP_CLI,
                   Path("/Applications/Rex.app") / REX_APP_CLI]
    for candidate in candidates:
        try:
            usable = candidate.is_file() and os.access(candidate, os.X_OK) and not os.path.samefile(candidate, shim)
        except OSError:
            usable = False
        if usable and not rex_shim(str(candidate)):
            return os.path.abspath(candidate)
    return None


def rex_route() -> dict | None:
    """This process's Rex: the CLI the lane engine runs (rex_bin), past Loomatic's rex shim to the binary it would
    run (shim_target: the probe never runs a script that picks its CLI from variables), and the endpoint its server
    answers on."""
    from .backend_rex import rex_bin, rex_json
    try:
        program = rex_bin()
        endpoint = rex_json("whoami", "--json", timeout=ROUTE_TIMEOUT_S, local=True).get("endpoint")
    except LaneError:
        return None
    program = shutil.which(program) if os.sep not in program else program
    if program and rex_shim(program):
        program = shim_target(program)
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
