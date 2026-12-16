"""The in-memory fake provider whose panes really run their command: the generic job suite's end-to-end cases.

RunningProvider is FakeProvider (fake_provider.py) with its state (workspaces, panes, calls, notices, sidebar reports)
in one JSON file, so the processes a scenario starts share it: the test's own process (the CLI, in process) and each
pane's process. open_pane really runs the pane's argv (mux-job's runner, through fake_job_runner.py: JobCore over this
provider) in its own session, its output in a file, as a multiplexer runs a window's command; close_pane hangs that
session up, as closing a terminal does. No multiplexer CLI is faked: the Rex and Herdr providers' own forms are the
contract suite's (test_mux_provider_contract.py), over their subprocess fakes.

Every provider call loads the file under its lock, runs FakeProvider's own method and writes the file back; a call
made inside another (locate from close_own) reuses the loaded state.
"""
from __future__ import annotations

import contextlib
import dataclasses
import fcntl
import itertools
import json
import os
import signal
import subprocess
import sys
from collections.abc import Iterator, Mapping
from pathlib import Path
from typing import Any

from fake_provider import FakePane, FakeProvider
from mux_provider import ErrorFactory, Ids, Pane, ProviderError
from mux_shared import Capability

RUNNER = Path(__file__).resolve().parent / "fake_job_runner.py"  # mux-job's runner entry over this provider
# Starts the pane's process in its own session and exits: the pane's process is then nobody's child here (init reaps
# it), as a multiplexer's window command is not its caller's.
LAUNCH = ("import os, subprocess, sys\n"
          "out, cwd, argv = sys.argv[1], sys.argv[2], sys.argv[3:]\n"
          "with open(out, 'ab') as handle:\n"
          "    child = subprocess.Popen(argv, cwd=cwd, stdin=subprocess.DEVNULL, stdout=handle,\n"
          "                             stderr=subprocess.STDOUT, start_new_session=True)\n"
          "print(child.pid)\n")


class RunningProvider(FakeProvider):
    """FakeProvider over the shared state file `state` (create=True writes a new one with these settings)."""

    def __init__(self, state: Path, *, own: str | None = None, error: ErrorFactory = ProviderError,
                 capabilities: frozenset[Capability] = frozenset(), workspaces: Mapping[str, str] | None = None,
                 create: bool = False) -> None:
        super().__init__(capabilities, error=error, own=own, workspaces=workspaces)
        self.state = Path(state)
        self.procs: dict[str, dict[str, Any]] = {}  # pane -> {"pid": its process (its session), "out": its output}
        self.launched: list[dict[str, Any]] = []  # each pane opened: its ID, argv and the env open_pane gave it
        self.depth = 0
        if create:
            self.save()
        else:
            self.load()

    # the shared state ------------------------------------------------------------------------------------------
    def load(self) -> None:
        data = json.loads(self.state.read_text())
        self.capabilities = frozenset(Capability[name] for name in data["capabilities"])
        self.workspaces_by_id = dict(data["workspaces"])
        self.table = {pane: FakePane(**row) for pane, row in data["panes"].items()}
        self.procs = dict(data["procs"])
        self.launched = list(data["launched"])
        self.calls = [tuple(call) for call in data["calls"]]
        self.notices = [tuple(notice) for notice in data["notices"]]  # type: ignore[misc]
        self.sidebar = list(data["sidebar"])
        self.prepared = int(data["prepared"])
        self.serial = itertools.count(int(data["serial"]))

    def save(self) -> None:
        serial = next(self.serial)
        self.serial = itertools.count(serial)
        data = {"capabilities": sorted(capability.name for capability in self.capabilities),
                "workspaces": self.workspaces_by_id,
                "panes": {pane: dataclasses.asdict(row) for pane, row in self.table.items()},
                "procs": self.procs, "launched": self.launched, "calls": [list(call) for call in self.calls],
                "notices": [list(notice) for notice in self.notices], "sidebar": self.sidebar,
                "prepared": self.prepared, "serial": serial}
        scratch = self.state.with_name(self.state.name + ".tmp")
        scratch.write_text(json.dumps(data))
        os.replace(scratch, self.state)

    @contextlib.contextmanager
    def synced(self) -> Iterator[None]:
        """The state loaded under the file's lock for one call (and the calls it makes), written back after it."""
        if self.depth:
            self.depth += 1
            try:
                yield
            finally:
                self.depth -= 1
            return
        with self.state.with_suffix(".lock").open("a") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            self.load()
            self.depth = 1
            try:
                yield
            finally:
                self.depth = 0
                self.save()

    def refresh(self) -> RunningProvider:
        """What the other processes did so far (for the test's assertions)."""
        with self.synced():
            pass
        return self

    def output(self, pane: str) -> bytes:
        """The pane's terminal output so far, unchanged."""
        out = self.refresh().procs.get(pane, {}).get("out") or self.state.parent / f"{pane.replace(':', '_')}.out"
        path = Path(out)
        return path.read_bytes() if path.exists() else b""

    def pids(self) -> list[int]:
        return [int(proc["pid"]) for proc in self.refresh().procs.values()] + list(self.closed_pids())

    def closed_pids(self) -> list[int]:
        path = self.state.with_suffix(".pids")
        return [int(line) for line in path.read_text().split()] if path.exists() else []

    # the panes run their command -------------------------------------------------------------------------------
    def launch(self, pane: str, cwd: Path, argv: list[str], env: Mapping[str, str]) -> None:
        out = self.state.parent / f"{pane.replace(':', '_')}.out"
        inherited = dict(os.environ)
        if inherited.get("FAKE_FRESH_SHELL"):  # a pane that starts as a fresh shell: none of the caller's lane variables
            inherited = {key: value for key, value in inherited.items()
                         if not key.startswith(("LOOMATIC_LANE", "DOTFILES_LANE", "GIT_CONFIG_"))}
        child_env = {**inherited, **env, self.pane_env: pane, "FAKE_RUNNING_STATE": str(self.state)}
        started = subprocess.run([sys.executable, "-c", LAUNCH, str(out), str(cwd), *argv], env=child_env,
                                 capture_output=True, text=True, check=True, timeout=30)
        pid = int(started.stdout.strip())
        self.procs[pane] = {"pid": pid, "out": str(out)}
        self.launched.append({"pane": pane, "argv": list(argv), "env": dict(env)})
        self.table[pane].pid = pid
        with self.state.with_suffix(".pids").open("a") as handle:  # every process ever started, for the cleanup
            handle.write(f"{pid}\n")

    def open_pane(self, workspace: str, label: str, cwd: Path, argv: list[str], env: Mapping[str, str]) -> Ids:
        with self.synced():
            ids = super().open_pane(workspace, label, cwd, argv, env)
            self.launch(str(ids["pane_id"]), cwd, argv, env)
            return ids

    def close_pane(self, pane: str) -> None:
        with self.synced():
            proc = self.procs.pop(pane, None)
            super().close_pane(pane)
        if proc:
            with contextlib.suppress(ProcessLookupError, PermissionError):
                os.killpg(int(proc["pid"]), signal.SIGHUP)

    def hang_up(self, pane: str) -> None:
        """The user closes the pane (not through mux-job)."""
        self.close_pane(pane)

    def cleanup(self) -> None:
        for pid in self.closed_pids():
            with contextlib.suppress(ProcessLookupError, PermissionError):
                os.killpg(pid, signal.SIGKILL)

    # every other call, over the shared state -------------------------------------------------------------------
    def own_workspace(self) -> str:
        with self.synced():
            return super().own_workspace()

    def resolve_workspace(self, target: str) -> str:
        with self.synced():
            return super().resolve_workspace(target)

    def workspaces(self) -> dict[str, str]:
        with self.synced():
            return super().workspaces()

    def locate(self, ids: Mapping[str, Any], label: str) -> Ids | None:
        with self.synced():
            return super().locate(ids, label)

    def pane_alive(self, pane: str) -> bool:
        with self.synced():
            return super().pane_alive(pane)

    def pane_busy(self, pane: str) -> bool:
        with self.synced():
            return super().pane_busy(pane)

    def list_panes(self, workspace: str | None = None) -> list[Pane]:
        with self.synced():
            return super().list_panes(workspace)

    def describe(self, pane: str) -> tuple[str, str]:
        with self.synced():
            return super().describe(pane)

    def send_keys(self, pane: str, *keys: str) -> None:
        with self.synced():
            super().send_keys(pane, *keys)

    def notify(self, title: str, body: str, *, sound: str = "request", here: bool = False,
               whole: bool = False) -> None:
        with self.synced():
            super().notify(title, body, sound=sound, here=here, whole=whole)

    def sidebar_status(self, ids: Mapping[str, Any], label: str, source: str, state: str, text: str = "", *,
                       record: str | None = None, badge: str = "", title: str = "") -> None:
        with self.synced():
            super().sidebar_status(ids, label, source, state, text, record=record, badge=badge, title=title)

    def prepare_notify(self) -> None:
        with self.synced():
            super().prepare_notify()

    def move(self, pane: str) -> str:
        with self.synced():
            moved = super().move(pane)
            if pane in self.procs:
                self.procs[moved] = self.procs.pop(pane)
            return moved

    def add_pane(self, label: str, workspace: str = "ws1", **fields: Any) -> str:
        with self.synced():
            return super().add_pane(label, workspace, **fields)
