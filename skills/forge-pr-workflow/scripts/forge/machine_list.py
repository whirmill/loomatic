"""The saved machines, whichever multiplexer saved them: Rex hosts and Herdr machines, this machine's backend first
(when it has one).

One list for forge-task finish (forge/machines.py), the machine report (scripts/check_machines.py) and
`scripts/check_all.py --machine`. It lives in this skill because forge-task is installed on its own and
must stay self-contained; the repository scripts import it from here. Standard library only, and no
import from the rest of forge.

- Rex hosts: `rex hosts --json --autostart=false` (never starts a Rex server). Only an `ssh://` endpoint
  can be driven over SSH; a host without one (tailnet or socket only) is listed as skipped with the reason.
  The `home` entry is where the list comes from, not a saved host, and is not listed.
- Herdr machines: `herdr machine list --json`, the rows with an SSH target.
- This machine's backend (local_backend: MUX_BACKEND, else a Herdr pane, else a Rex terminal, else `backend` in
  ${XDG_CONFIG_HOME:-~/.config}/mux/config.toml, as `mux backend` picks it) is listed first, and its entries are
  named by their label alone; the other source's entries name it. With no choice (there is no built-in backend)
  neither source comes first by preference: every entry names its source.
- Both: one entry per SSH target (resolved with `ssh -G`, which never connects); the entry of this machine's
  backend wins and records the other source (`also`, and the Herdr id when Herdr saved it): the machine report
  judges it by the winning backend and notes the other one. With no choice the entry is kept in BACKENDS order
  and the machine report judges it by both backends alike (`local` None).
- A missing CLI (or the rex shim's exit 127: no Rex.app) lists nothing from that source, silently; a
  failing one is an error for that source and the other source is still listed.
- Bounded: both listings run in parallel (LIST_TIMEOUT_S each), then the ssh -G lookups (RESOLVE_TIMEOUT_S).
"""
from __future__ import annotations

import json
import os
import re
import subprocess
import tomllib
from collections.abc import Mapping
from concurrent.futures import ThreadPoolExecutor
from dataclasses import dataclass, field, replace
from typing import Any
from urllib.parse import urlsplit

LIST_TIMEOUT_S = float(os.environ.get("MACHINE_LIST_TIMEOUT_S") or 30)
RESOLVE_TIMEOUT_S = 10
REX_LIST = ["rex", "hosts", "--json", "--autostart=false", "--timeout=10s"]
HERDR_LIST = ["herdr", "machine", "list", "--json"]
# The source's name in output lines, one entry and several.
KIND = {"rex": "Rex host", "herdr": "Herdr machine"}
LISTING = {"rex": "rex hosts", "herdr": "herdr machine list"}
BACKENDS = ("rex", "herdr")  # a fixed listing order, never a preference


def local_backend(env: Mapping[str, str] | None = None) -> tuple[str | None, str | None]:
    """(backend, how it was chosen) for this machine, in mux_dispatch.select_backend's order; (None, None) when
    nothing chooses one (there is no built-in backend). Never raises: an invalid value counts as no choice
    (`mux backend` reports it)."""
    env = os.environ if env is None else env
    explicit = env.get("MUX_BACKEND", "").strip()
    if explicit in BACKENDS:
        return explicit, "MUX_BACKEND"
    if env.get("HERDR_ENV") == "1":
        return "herdr", "a Herdr pane"
    if env.get("REX_BLOCK"):
        return "rex", "a Rex terminal"
    base = env.get("XDG_CONFIG_HOME") or os.path.join(env.get("HOME") or os.path.expanduser("~"), ".config")
    path = os.path.join(base, "mux", "config.toml")
    try:
        with open(path, "rb") as handle:
            value = tomllib.load(handle).get("backend")
    except (OSError, ValueError):
        value = None
    if value in BACKENDS:
        return value, path
    return None, None


@dataclass(frozen=True)
class SavedMachine:
    label: str
    source: str  # "rex" or "herdr"
    target: str | None  # the SSH target; None when it cannot be driven over SSH (see skipped)
    enabled: bool = True
    herdr_id: str | None = None  # the `herdr machine status` key, when Herdr saved it (too)
    skipped: str | None = None  # why it cannot be driven over SSH
    local: str | None = None  # this machine's backend (local_backend): its entries need no source in their name
    also: str | None = None  # the other source, when it saved the same SSH target too

    @property
    def name(self) -> str:
        """The label in output lines, naming the source when it is not this machine's backend."""
        return self.label if self.source == self.local else f"{self.label} ({KIND[self.source]})"

    def matches(self, label: str) -> bool:
        return label in (self.label, self.herdr_id)


@dataclass
class MachineList:
    machines: list[SavedMachine] = field(default_factory=list)
    errors: dict[str, str] = field(default_factory=dict)  # source -> why its listing failed
    missing: set[str] = field(default_factory=set)  # sources whose CLI is not installed

    local: str | None = None  # this machine's backend: its source comes first; None: no choice, BACKENDS order

    def order(self) -> list[str]:
        return sorted(BACKENDS, key=lambda source: source != self.local)

    def kinds(self) -> str:
        """`Rex host or Herdr machine`, naming only the sources whose CLI is installed (both when neither is),
        this machine's backend first."""
        present = [KIND[source] for source in self.order() if source not in self.missing]
        return " or ".join(present or [KIND[source] for source in self.order()])

    def listings(self) -> str:
        present = [LISTING[source] for source in self.order() if source not in self.missing]
        return ", ".join(present or [LISTING[source] for source in self.order()])


def usable_target(target: object) -> str | None:
    """target when ssh can take it as its destination argument: no option-like or blank value."""
    if not isinstance(target, str):
        return None
    target = target.strip()
    return target if target and not target.startswith("-") and not re.search(r"\s", target) else None


def ssh_target(endpoint: str) -> str | None:
    """`user@host` for ssh://user@host, the URI itself when it has a port (ssh accepts it); else None."""
    if not endpoint.lower().startswith("ssh://"):
        return None
    try:
        parts = urlsplit(endpoint)
        port = parts.port
    except ValueError:
        return None
    if not parts.hostname:
        return None
    return usable_target(f"ssh://{parts.netloc}" if port else parts.netloc)


def listed(argv: list[str], source: str) -> tuple[Any, str | None, bool]:
    """(parsed JSON, error, missing) of one listing command, bounded."""
    try:
        result = subprocess.run(argv, stdin=subprocess.DEVNULL, capture_output=True, text=True,
                                timeout=LIST_TIMEOUT_S)
    except FileNotFoundError:
        return None, None, True
    except subprocess.TimeoutExpired:
        return None, f"cannot list the saved {KIND[source]}s: {LISTING[source]} timed out after {LIST_TIMEOUT_S:g} s", False
    except (OSError, subprocess.SubprocessError) as error:
        return None, f"cannot list the saved {KIND[source]}s: {error}", False
    if source == "rex" and result.returncode == 127:
        return None, None, True  # the managed rex shim without Rex.app
    detail = " ".join(result.stderr.split())[:200]
    if result.returncode != 0:
        return None, f"{LISTING[source]} failed: {detail or f'exit {result.returncode}'}", False
    try:
        return json.loads(result.stdout or ("{}" if source == "rex" else "[]")), None, False
    except ValueError:
        return None, f"{LISTING[source]} failed: its output is not JSON", False


def herdr_machines(data: Any) -> list[SavedMachine] | None:
    if not isinstance(data, list):
        return None
    machines = []
    for row in data:
        if not isinstance(row, dict) or not row.get("target"):
            continue
        label = str(row.get("label") or row.get("id") or row["target"])
        target = usable_target(row["target"])
        herdr_id = str(row["id"]) if row.get("id") is not None else None
        machines.append(SavedMachine(label, "herdr", target, bool(row.get("enabled", True)), herdr_id,
                                     None if target else "its SSH target is not usable"))
    return machines


def rex_hosts(data: Any) -> list[SavedMachine] | None:
    """The `hosts` of `rex hosts --json`. Rex 1.0.1 nests each host: {"home": ..., "hosts": [{"host": {"id",
    "label", "endpoints": [...], ...}, "from": "home", "held": false}, ...]}; a flat row ({"label",
    "endpoints"}) is read too."""
    if not isinstance(data, dict):
        return None
    rows = data.get("hosts")
    if rows is None:
        return []
    if not isinstance(rows, list):
        return None
    machines = []
    for outer in rows:
        if not isinstance(outer, dict):
            continue
        row = outer["host"] if isinstance(outer.get("host"), dict) else outer
        if outer.get("this_machine") is True or row.get("this_machine") is True or not row.get("label"):
            continue
        endpoints = row.get("endpoints")
        endpoints = [item for item in endpoints if isinstance(item, str)] if isinstance(endpoints, list) else []
        target = next((found for found in map(ssh_target, endpoints) if found), None)
        enabled = bool(row.get("enabled", not row.get("disabled", False)))
        skipped = None
        if not target:
            shown = ", ".join(endpoints)[:200] or "none"
            skipped = f"no ssh:// endpoint to drive it over SSH (endpoints: {shown})"
        machines.append(SavedMachine(str(row["label"]), "rex", target, enabled, skipped=skipped))
    return machines


def resolve(target: str) -> tuple[str, str, str]:
    """(user, hostname, port) ssh would use for target (`ssh -G`, no connection); the text when that fails."""
    try:
        result = subprocess.run(["ssh", "-G", target], stdin=subprocess.DEVNULL, capture_output=True, text=True,
                                timeout=RESOLVE_TIMEOUT_S)
        if result.returncode == 0:
            config = dict(line.partition(" ")[::2] for line in result.stdout.splitlines())
            if config.get("hostname"):
                return config.get("user", ""), config["hostname"].lower(), config.get("port", "22")
    except (OSError, subprocess.SubprocessError):
        pass
    parts = urlsplit(target if target.startswith("ssh://") else f"ssh://{target}")
    try:
        port = str(parts.port or 22)
    except ValueError:
        port = "22"
    return parts.username or "", (parts.hostname or target).lower(), port


def merged(first: list[SavedMachine], then: list[SavedMachine]) -> list[SavedMachine]:
    """The first source's machines (this machine's backend), then the other source's ones none of them already
    reaches (same resolved SSH target); a winner records the other source in `also`, and the Herdr id."""
    if not first or not then:
        return first + then
    targets = sorted({machine.target for machine in first + then if machine.target})
    with ThreadPoolExecutor(max_workers=min(8, len(targets))) as pool:
        keys = dict(zip(targets, pool.map(resolve, targets)))
    owner: dict[tuple[str, str, str], int] = {}
    out = list(first)
    for index, machine in enumerate(first):
        if machine.target:
            owner.setdefault(keys[machine.target], index)
    for machine in then:
        index = owner.get(keys[machine.target]) if machine.target else None
        if index is None:
            out.append(machine)
        else:
            out[index] = replace(out[index], also=machine.source, herdr_id=out[index].herdr_id or machine.herdr_id)
    return out


def saved_machines(env: Mapping[str, str] | None = None) -> MachineList:
    """Every saved machine, this machine's backend (local_backend) first when it has one; never raises."""
    with ThreadPoolExecutor(max_workers=2) as pool:
        rex_job = pool.submit(listed, REX_LIST, "rex")
        herdr_job = pool.submit(listed, HERDR_LIST, "herdr")
        results = {"rex": rex_job.result(), "herdr": herdr_job.result()}
    local = local_backend(env)[0]
    out = MachineList(local=local)
    found: dict[str, list[SavedMachine]] = {}
    for source, parse in (("rex", rex_hosts), ("herdr", herdr_machines)):
        data, error, missing = results[source]
        if missing:
            out.missing.add(source)
        elif error:
            out.errors[source] = error
        else:
            machines = parse(data)
            if machines is None:
                out.errors[source] = f"{LISTING[source]} failed: unexpected JSON"
            else:
                found[source] = [replace(machine, local=local) for machine in machines]
    first, then = out.order()
    out.machines = merged(found.get(first, []), found.get(then, []))
    return out
