"""The Rex hosts of the machine registry (`mux hosts`, mux_dispatch/hosts.py): the Rex provider's host lister.

`rex hosts --json --autostart=false --timeout=10s` never starts a Rex server. Rex 1.0.1 nests each host under
"host" ({"home": ..., "hosts": [{"host": {"id", "label", "endpoints": [...]}, "from": "home", "held": false}]}); a
flat row ({"label", "endpoints"}) is read too. The `home` entry (and any row marked `this_machine`) is where the list
comes from, not a saved host, and is not listed. A host is driven over SSH through its first usable `ssh://` endpoint
(client.ssh_target); one without such an endpoint is listed with `ssh_target` None and the reason in `unusable`.
Disabled: `enabled: false` or `disabled: true`.
"""
from __future__ import annotations

from collections.abc import Mapping
from typing import Any

import mux_shared
from mux_rex import client

COMMAND = "rex hosts"
ARGS = ("hosts", "--json", "--autostart=false", "--timeout=10s")
SHIM_WITHOUT_APP = 127  # the managed rex shim's exit status without Rex.app: no Rex at all


def hosts_of(data: Any) -> list[mux_shared.Host] | None:
    """The saved hosts of `rex hosts --json`'s output; None when it is not that shape."""
    if data is None:
        return []
    if not isinstance(data, dict):
        return None
    rows = data.get("hosts")
    if rows is None:
        return []
    if not isinstance(rows, list):
        return None
    hosts = []
    for outer in rows:
        if not isinstance(outer, dict):
            continue
        row = outer["host"] if isinstance(outer.get("host"), dict) else outer
        if outer.get("this_machine") is True or row.get("this_machine") is True or not row.get("label"):
            continue
        endpoints = row.get("endpoints")
        endpoints = [item for item in endpoints if isinstance(item, str)] if isinstance(endpoints, list) else []
        target = next((found for found in map(client.ssh_target, endpoints) if found), None)
        unusable = None
        if not target:
            shown = ", ".join(endpoints)[:200] or "none"
            unusable = f"no ssh:// endpoint to drive it over SSH (endpoints: {shown})"
        hosts.append(mux_shared.Host("rex", str(row["label"]), str(row["id"]) if row.get("id") is not None else None,
                                     bool(row.get("enabled", not row.get("disabled", False))), target, unusable))
    return hosts


def list_hosts(env: Mapping[str, str], timeout: float) -> mux_shared.HostListing:
    """The saved Rex hosts: rex on env's PATH, else the one inside Rex.app (client.find_rex)."""
    binary = client.find_rex(env=env, executable=True)
    if binary is None:
        return mux_shared.HostListing("rex", COMMAND, "missing", "rex not found (PATH, Rex.app)")
    data, failed = mux_shared.host_listing_json([binary, *ARGS], "rex", COMMAND, timeout, env,
                                                missing_status=SHIM_WITHOUT_APP)
    if failed is not None:
        return failed
    hosts = hosts_of(data)
    if hosts is None:
        return mux_shared.HostListing("rex", COMMAND, "failed", f"{COMMAND} failed: unexpected JSON")
    return mux_shared.HostListing("rex", COMMAND, "listed", None, tuple(hosts))
