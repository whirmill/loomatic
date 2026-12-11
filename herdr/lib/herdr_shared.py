"""What the Herdr helpers share: saved Herdr machines and a project's workspace on another machine, plus the
lane tooling's neutral helpers (mux_shared: atomic state files, SSH to a saved machine, a remote's
`host/owner/repo` key, a service's lane and its exec-time guard), re-exported here so herdr-service keeps
importing them from herdr_shared (the laneguard plugin and herdr-heavy, through mux_heavy, import mux_shared
directly).

Imported by the lane engine (mux_lane: the Herdr backend, remote lanes), herdr-service, the
laneguard plugin (when the engine is installed) and scripts/check_machines.py; standard library only. mux_shared
lives in the sibling mux library, ~/.local/lib/mux (installed, mux component) or mux/lib (repository), put on
sys.path here when it is not importable already.
"""
from __future__ import annotations

import json
import subprocess
import sys
from collections.abc import Callable
from pathlib import Path


def _mux_lib() -> None:
    """Put the mux library (mux_shared) on sys.path: ~/.local/lib/herdr -> ~/.local/lib/mux, herdr/lib -> mux/lib."""
    here = Path(__file__).resolve().parent
    for lib in (here.parent / "mux", here.parent.parent / "mux/lib"):
        if (lib / "mux_shared.py").is_file():
            if str(lib) not in sys.path:
                sys.path.append(str(lib))
            return


_mux_lib()
try:
    from mux_shared import (  # noqa: E402
        UNNAMED_LANE, lane_caller, normalize_remote, read_json, replace_file, service_guard_env, service_lane, ssh_argv,
        write_json)
except ImportError as error:  # herdr synced without mux: name the component that is missing
    raise ImportError("its mux_shared module is missing: sync the mux component (Loomatic bootstrap)",
                      name="mux_shared") from error

__all__ = ["UNNAMED_LANE", "HerdrError", "lane_caller", "normalize_remote", "project_workspace", "read_json",
           "replace_file", "saved_machine", "service_guard_env", "service_lane", "ssh_argv", "write_json"]


class HerdrError(Exception):
    """Shown to the user by the calling tool."""


def saved_machine(label: str) -> dict:
    """A saved Herdr machine's label, SSH target and session; saving one is the user's."""
    try:
        rows = json.loads(subprocess.run(["herdr", "machine", "list", "--json"], capture_output=True, text=True,
                                         timeout=30).stdout or "[]")
    except (OSError, ValueError, subprocess.SubprocessError) as error:
        raise HerdrError(f"cannot list the saved Herdr machines: {error}") from None
    row = next((row for row in rows if isinstance(row, dict) and label in (row.get("label"), row.get("id"))), None)
    if not row:
        raise HerdrError(f"no saved Herdr machine {label!r} (herdr machine list); saving one is the user's: "
                         f"herdr machine add <ssh-target> --label {label}")
    if not row.get("enabled", True):
        raise HerdrError(f"the Herdr machine {label} is disabled (herdr machine enable {label} is the user's)")
    return {"label": row.get("label") or label, "target": row["target"],
            **({"session": row["session"]} if "session" in row else {})}


def project_workspace(call: Callable[..., dict], machine: str, project: str | None, cwd: str,
                      lane: str | None = None) -> tuple[str, dict | None]:
    """On `machine` (reached through `call`): the workspace labeled `project`, and what creating it returned.

    Created without focus when missing; without a known label, the server's first workspace. `lane`: the lane
    its first tab will host, whose marker (LOOMATIC_LANE) that tab's shell gets when it is created.
    """
    rows = call("workspace", "list").get("workspaces") or []
    if project:
        found = next((row for row in rows if row.get("label") == project), None)
        if found:
            return found["workspace_id"], None
        created = call("workspace", "create", "--label", project, "--cwd", cwd,
                       *(["--env", f"LOOMATIC_LANE={lane}"] if lane else []), "--no-focus")
        return created["workspace"]["workspace_id"], created
    if not rows:
        raise HerdrError(f"the Herdr server on {machine} has no workspace; pass --workspace")
    return min(rows, key=lambda row: row.get("number") or 0)["workspace_id"], None
