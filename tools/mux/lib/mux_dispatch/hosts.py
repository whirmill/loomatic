"""`mux hosts [--json] [--timeout SECONDS]`: the machine registry, every backend's saved machines (docs/mux.md,
Machine registry).

It lists the Rex hosts and the Herdr machines through each provider's list_hosts (mux_provider.Provider: RexProvider
and HerdrProvider, for the tool "mux-hosts", whose CLI is found on env's PATH), both in parallel and each bounded at
--timeout. It never connects to
a machine and never starts a server, and it needs no backend choice: `backend` says this machine's (as `mux backend`
picks it), null when there is none or the choice is invalid (a warning on stderr). The hosts are in the fixed
BACKENDS order, each backend's as it lists them, never merged: a consumer that wants one entry per machine (forge-task
finish) merges them itself.

Exit status: 0; 1 when a listing failed; 69 when no backend CLI is installed, or the chosen backend's is not. Each
missing or failed listing is one line on stderr; with --json the JSON is printed whatever the status.
"""
from __future__ import annotations

import argparse
import dataclasses
import json
import math
import sys
from collections.abc import Mapping
from concurrent.futures import ThreadPoolExecutor

import mux_provider
import mux_shared

from .core import BACKENDS, EX_UNAVAILABLE, MuxError, select_backend

SCHEMA = 1
DEFAULT_TIMEOUT_S = 30.0
MAX_TIMEOUT_S = 86400.0  # a day: far past any listing, and well inside what select() can wait
TOOL = "mux-hosts"  # the providers' tool: no seam of its own, so each finds its CLI on env's PATH


def list_hosts(backend: str, env: Mapping[str, str], timeout: float) -> mux_shared.HostListing:
    """One provider's listing (Provider.list_hosts)."""
    return mux_provider.provider(backend, TOOL).list_hosts(timeout, env)


def registry(env: Mapping[str, str], timeout: float) -> tuple[str | None, str | None, list[mux_shared.HostListing]]:
    """(this machine's backend, why it is none despite a choice, each backend's listing in BACKENDS order)."""
    try:
        selection = select_backend(env)
        backend, warning = (selection.backend if selection else None), None
    except MuxError as error:
        backend, warning = None, f"no backend: {error}"
    with ThreadPoolExecutor(max_workers=len(BACKENDS)) as pool:
        listings = list(pool.map(lambda name: list_hosts(name, env, timeout), BACKENDS))
    return backend, warning, listings


def document(backend: str | None, listings: list[mux_shared.HostListing]) -> dict:
    """The `mux hosts --json` document (schema 1, docs/mux.md)."""
    return {
        "schema": SCHEMA,
        "backend": backend,
        "listings": {listing.backend: {"command": listing.command, "status": listing.status, "error": listing.error}
                     for listing in listings},
        "hosts": [dataclasses.asdict(host) for listing in listings for host in listing.hosts],
    }


def exit_status(backend: str | None, listings: list[mux_shared.HostListing]) -> int:
    missing = {listing.backend for listing in listings if listing.status == "missing"}
    if missing == set(BACKENDS) or backend in missing:
        return EX_UNAVAILABLE
    return 1 if any(listing.status == "failed" for listing in listings) else 0


def problems(backend: str | None, listings: list[mux_shared.HostListing]) -> list[str]:
    """One stderr line per missing or failed listing."""
    lines = []
    for listing in listings:
        if listing.status == "missing":
            chosen = " (this machine's backend)" if listing.backend == backend else ""
            lines.append(f"{listing.command}: not installed{chosen}: {listing.error}")
        elif listing.status == "failed":
            lines.append(f"{listing.command}: {listing.error}")
    if all(listing.status == "missing" for listing in listings):
        lines.append("neither rex nor herdr is installed: no saved machine can be listed")
    return lines


def table(listings: list[mux_shared.HostListing]) -> list[str]:
    hosts = [host for listing in listings for host in listing.hosts]
    if not hosts:
        return ["no saved Rex host or Herdr machine"]
    width = max(len(host.name) for host in hosts)
    lines = []
    for host in hosts:
        notes = [*([] if host.enabled else ["disabled"]), *([host.unusable] if host.unusable else [])]
        line = f"{host.backend:<5}  {host.name:<{width}}  {host.ssh_target or '-'}"
        lines.append(f"{line}  ({'; '.join(notes)})" if notes else line)
    return lines


def positive(value: str) -> float:
    try:
        seconds = float(value)
    except ValueError:
        seconds = 0.0
    if not (math.isfinite(seconds) and 0 < seconds <= MAX_TIMEOUT_S):  # never nan, inf or an overflowing wait
        raise argparse.ArgumentTypeError(f"not a positive number of seconds up to {MAX_TIMEOUT_S:g}: {value!r}")
    return seconds


def command(argv: list[str], env: Mapping[str, str]) -> int:
    parser = argparse.ArgumentParser(prog="mux hosts", description=(
        "List the saved machines of every backend (Rex hosts, Herdr machines) without connecting to any; "
        "docs/mux.md, Machine registry."))
    parser.add_argument("--json", action="store_true", help="print the registry as JSON (schema 1)")
    parser.add_argument("--timeout", type=positive, default=DEFAULT_TIMEOUT_S, metavar="SECONDS",
                        help=f"bound each backend's listing (default {DEFAULT_TIMEOUT_S:g})")
    args = parser.parse_args(argv)
    backend, warning, listings = registry(env, args.timeout)
    for line in ([warning] if warning else []) + problems(backend, listings):
        print(f"mux hosts: {line}", file=sys.stderr)
    if args.json:
        print(json.dumps(document(backend, listings), indent=2))
    else:
        print("\n".join(table(listings)))
    return exit_status(backend, listings)
