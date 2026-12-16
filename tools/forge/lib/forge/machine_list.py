"""The saved machines, whichever multiplexer saved them: Rex hosts and Herdr machines, this machine's backend first
(when it has one).

The list forge-task finish (forge/machines.py) runs on. It lives in this skill because forge-task is installed
on its own and must stay self-contained. Standard library only, and no import from the rest of forge.

- The machines come from the machine registry, `mux hosts --json --timeout=S` (docs/mux.md, Machine registry;
  forge declares `uses = ["mux"]`): mux lists the Rex hosts (`rex hosts`, never starting a Rex server; a host without
  an `ssh://` endpoint comes with `ssh_target` null and the reason, and is listed as skipped) and the Herdr machines
  (`herdr machine list`, the rows with an SSH target), and names this machine's backend (`backend`, as `mux backend`
  picks it; null with no choice or an invalid one).
- This machine's backend is listed first, and its entries are named by their label alone; the other source's
  entries name it. With no choice (there is no built-in backend) neither source comes first by preference: every
  entry names its source.
- Both: one entry per SSH target (resolved with `ssh -G`, which never connects); the entry of this machine's
  backend wins and records the other source (`also`, and the Herdr id when Herdr saved it). With no choice the
  entry is kept in BACKENDS order (`local` None).
- A missing CLI (mux's `missing` status) lists nothing from that source, silently; a failing one (`failed`) is an
  error for that source and the other source is still listed. No usable registry at all (mux missing, failing or
  hung) is one error and no machine.
- mux is checked at this boundary, not trusted: an exit status it never documents, output that is not its schema-1
  JSON or over MAX_REGISTRY_BYTES is no registry; a host's `ssh_target` passes the same usable-target check mux
  applies (usable_target) and its `enabled` must be a boolean, else the host is listed skipped with the reason.
- Bounded: mux runs both listings in parallel (LIST_TIMEOUT_S each), this waits LIST_TIMEOUT_S plus MUX_MARGIN_S for
  it; then the ssh -G lookups (RESOLVE_TIMEOUT_S).
"""
from __future__ import annotations

import json
import os
import re
import selectors
import subprocess
import time
from collections.abc import Mapping
from concurrent.futures import ThreadPoolExecutor
from dataclasses import dataclass, field, replace
from typing import Any
from urllib.parse import urlsplit

LIST_TIMEOUT_S = float(os.environ.get("MACHINE_LIST_TIMEOUT_S") or 30)
MUX_MARGIN_S = 15  # mux's own start and its two parallel listings' bookkeeping, beyond one listing's bound
RESOLVE_TIMEOUT_S = 10
MUX_HOSTS = ["mux", "hosts", "--json"]
MUX_HOSTS_STATUSES = (0, 1, 69)  # mux hosts' exit statuses with its document (docs/mux.md); any other is a failure
MAX_REGISTRY_BYTES = 16 << 20  # mux's output beyond this is a failure (each of its listings is bounded at 4 MiB)
STDERR_KEEP_BYTES = 4096  # the start of mux's stderr kept for the error; the rest is read and dropped
# The source's name in output lines, one entry and several.
KIND = {"rex": "Rex host", "herdr": "Herdr machine"}
LISTING = {"rex": "rex hosts", "herdr": "herdr machine list"}
BACKENDS = ("rex", "herdr")  # a fixed listing order, never a preference


@dataclass(frozen=True)
class SavedMachine:
    label: str
    source: str  # "rex" or "herdr"
    target: str | None  # the SSH target; None when it cannot be driven over SSH (see skipped)
    enabled: bool = True
    herdr_id: str | None = None  # the `herdr machine status` key, when Herdr saved it (too)
    skipped: str | None = None  # why it cannot be driven over SSH
    local: str | None = None  # this machine's backend (mux hosts' `backend`): its entries need no source in their name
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


class OutputTooLarge(Exception):
    """mux printed more than MAX_REGISTRY_BYTES (bounded_run)."""


def bounded_run(argv: list[str], timeout: float, env: Mapping[str, str] | None, limit: int) -> tuple[int, bytes, bytes]:
    """(exit status, stdout, the start of stderr) of argv, stdin closed. Raises subprocess.TimeoutExpired past
    `timeout` seconds and OutputTooLarge past `limit` bytes of stdout, the command killed either way (a copy of
    mux_shared.bounded_run: forge-task imports nothing from mux)."""
    process = subprocess.Popen(argv, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                               env=None if env is None else dict(env))
    deadline = time.monotonic() + timeout
    out, err = bytearray(), bytearray()
    with process, selectors.DefaultSelector() as selector:
        try:
            selector.register(process.stdout, selectors.EVENT_READ, out)  # type: ignore[arg-type]
            selector.register(process.stderr, selectors.EVENT_READ, err)  # type: ignore[arg-type]
            while selector.get_map():
                remaining = deadline - time.monotonic()
                if remaining <= 0:
                    raise subprocess.TimeoutExpired(argv, timeout)
                for key, _ in selector.select(remaining):
                    chunk = os.read(key.fd, 65536)
                    if not chunk:
                        selector.unregister(key.fileobj)
                    elif key.data is out:
                        out += chunk
                        if len(out) > limit:
                            raise OutputTooLarge(f"its output is over {limit} bytes")
                    else:
                        err += chunk[:max(0, STDERR_KEEP_BYTES - len(err))]
            status = process.wait(max(0.0, deadline - time.monotonic()))
        except BaseException:
            process.kill()  # never waits for the pipes: a child it left behind may still hold them
            process.wait()
            raise
    return status, bytes(out), bytes(err)


def registry(env: Mapping[str, str] | None = None) -> tuple[dict[str, Any] | None, str | None]:
    """(the `mux hosts --json` document, None) or (None, why there is none); bounded in time and size, never
    raises."""
    argv = [*MUX_HOSTS, f"--timeout={LIST_TIMEOUT_S:g}"]
    try:
        returncode, stdout, stderr = bounded_run(argv, LIST_TIMEOUT_S + MUX_MARGIN_S, env, MAX_REGISTRY_BYTES)
    except FileNotFoundError:
        return None, ("cannot list the saved machines: mux not found (forge-task reads them from `mux hosts --json`: "
                      "sync the mux component)")
    except subprocess.TimeoutExpired:
        return None, f"cannot list the saved machines: mux hosts timed out after {LIST_TIMEOUT_S + MUX_MARGIN_S:g} s"
    except OutputTooLarge as error:
        return None, f"mux hosts failed: {error}"
    except (OSError, subprocess.SubprocessError, ValueError) as error:
        return None, f"cannot list the saved machines: {error}"
    detail = " ".join(stderr.decode(errors="replace").split())[:200]
    if returncode not in MUX_HOSTS_STATUSES:
        return None, f"mux hosts failed: {detail or f'exit {returncode}'}"
    try:
        data = json.loads(stdout)
    except (ValueError, RecursionError):  # empty, not UTF-8, not JSON, or nested past the parser's depth
        return None, f"mux hosts failed: its output is not JSON{f' ({detail})' if detail else ''}"
    if (not isinstance(data, dict) or data.get("schema") != 1 or not isinstance(data.get("listings"), dict)
            or not isinstance(data.get("hosts"), list)):
        return None, "mux hosts failed: unexpected JSON"
    return data, None


def usable_target(target: object) -> str | None:
    """target when ssh can take it as its destination argument: a string, stripped, not blank, not option-like, without
    whitespace or a control character (a NUL would make subprocess refuse the whole argv); else None. mux checks this
    too; forge checks again, as it passes the target to ssh."""
    if not isinstance(target, str):
        return None
    target = target.strip()
    return target if target and not target.startswith("-") and not re.search(r"[\s\x00-\x1f\x7f]", target) else None


def source_machines(data: Mapping[str, Any], source: str) -> list[SavedMachine]:
    """The registry's hosts of one source, in its order. A host whose `ssh_target` is not a usable target, or whose
    `enabled` is not a JSON boolean, is listed with no target and the reason (skipped, never driven)."""
    machines = []
    for host in data["hosts"]:
        if not isinstance(host, dict) or host.get("backend") != source or not host.get("name"):
            continue
        raw = host.get("ssh_target")
        target = usable_target(raw)
        herdr_id = str(host["id"]) if source == "herdr" and host.get("id") is not None else None
        enabled = host.get("enabled")
        if not isinstance(enabled, bool):  # no target, so never driven; not called disabled, which it may not be
            target, enabled, skipped = None, True, (
                f"its `enabled` from mux hosts is not a boolean: {json.dumps(enabled)[:40]}")
        elif raw is None:
            skipped = str(host.get("unusable") or "no SSH target")
        elif target is None:
            skipped = f"its SSH target from mux hosts is not usable: {json.dumps(raw)[:80]}"
        else:
            skipped = None
        machines.append(SavedMachine(str(host["name"]), source, target, enabled, herdr_id, skipped))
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
    except (OSError, subprocess.SubprocessError, ValueError):  # ValueError: a target subprocess refuses (a NUL)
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
    """Every saved machine (the machine registry, `mux hosts --json`), this machine's backend first when it has one;
    never raises. env: the environment mux runs with (default this process's)."""
    data, error = registry(env)
    if data is None:
        return MachineList(errors={"mux": error or "mux hosts failed"})
    local = data.get("backend") if data.get("backend") in BACKENDS else None
    out = MachineList(local=local)
    found: dict[str, list[SavedMachine]] = {}
    for source in BACKENDS:
        listing = data["listings"].get(source)
        status = listing.get("status") if isinstance(listing, dict) else None
        if status == "missing":
            out.missing.add(source)
        elif status == "listed":
            found[source] = [replace(machine, local=local) for machine in source_machines(data, source)]
        else:
            reason = listing.get("error") if isinstance(listing, dict) else None
            out.errors[source] = str(reason or f"{LISTING[source]} failed: not in the mux hosts output")
    first, then = out.order()
    out.machines = merged(found.get(first, []), found.get(then, []))
    return out
