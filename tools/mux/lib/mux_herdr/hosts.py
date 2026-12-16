"""The Herdr machines of the machine registry (`mux hosts`, mux_dispatch/hosts.py): the Herdr provider's host lister.

`herdr machine list --json` lists the saved machines ([{"id", "label", "target", "enabled", ...}]); only the rows
with a `target` are machines to drive. A row's name is its label, else its id, else its target; a target ssh cannot
take as its destination (blank, option-like, with whitespace) is listed with `ssh_target` None and the reason in
`unusable`.
"""
from __future__ import annotations

import os
import re
import shutil
from collections.abc import Mapping
from typing import Any

import mux_shared

COMMAND = "herdr machine list"
ARGS = ("machine", "list", "--json")


def usable_target(target: object) -> str | None:
    """target when ssh can take it as its destination argument: no option-like or blank value."""
    if not isinstance(target, str):
        return None
    target = target.strip()
    return target if target and not target.startswith("-") and not re.search(r"\s", target) else None


def hosts_of(data: Any) -> list[mux_shared.Host] | None:
    """The saved machines of `herdr machine list --json`'s output; None when it is not that shape (a JSON null too)."""
    if not isinstance(data, list):
        return None
    hosts = []
    for row in data:
        if not isinstance(row, dict) or not row.get("target"):
            continue
        target = usable_target(row["target"])
        hosts.append(mux_shared.Host("herdr", str(row.get("label") or row.get("id") or row["target"]),
                                     str(row["id"]) if row.get("id") is not None else None,
                                     bool(row.get("enabled", True)), target,
                                     None if target else "its SSH target is not usable"))
    return hosts


def list_hosts(env: Mapping[str, str], timeout: float) -> mux_shared.HostListing:
    """The saved Herdr machines: herdr on env's PATH (os.defpath without one, as mux_rex's find_rex)."""
    binary = shutil.which("herdr", path=env.get("PATH", os.defpath))
    if binary is None:
        return mux_shared.HostListing("herdr", COMMAND, "missing", "herdr not found on PATH")
    data, failed = mux_shared.host_listing_json([binary, *ARGS], "herdr", COMMAND, timeout, env, empty=[])
    if failed is not None:
        return failed
    hosts = hosts_of(data)
    if hosts is None:
        return mux_shared.HostListing("herdr", COMMAND, "failed", f"{COMMAND} failed: unexpected JSON")
    return mux_shared.HostListing("herdr", COMMAND, "listed", None, tuple(hosts))
